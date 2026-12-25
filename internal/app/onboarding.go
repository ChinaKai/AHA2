package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

var (
	ErrOnboardingDirectory   = errors.New("onboarding_directory_unavailable")
	ErrOnboardingWorkspace   = errors.New("onboarding_workspace_unavailable")
	ErrOnboardingModel       = errors.New("onboarding_model_unavailable")
	ErrOnboardingCLI         = errors.New("onboarding_cli_missing")
	ErrOnboardingPermissions = errors.New("onboarding_permissions_mismatch")
	ErrOnboardingPet         = errors.New("onboarding_pet_unavailable")
	// ErrOnboardingAgyGit refuses an agy first task in a folder its read-only
	// pre-Turn check would reject (no Git checkout or no commit).
	ErrOnboardingAgyGit = errors.New("onboarding_agy_needs_git")
)

// OnboardingDirectoryError keeps the stable ErrOnboardingDirectory code and
// adds why the folder was refused, so the guide can say what to fix.
type OnboardingDirectoryError struct {
	Reason string // relative | missing | not_directory | permission
	Err    error
}

func (err *OnboardingDirectoryError) Error() string {
	if err.Err != nil {
		return ErrOnboardingDirectory.Error() + ": " + err.Reason + ": " + err.Err.Error()
	}
	return ErrOnboardingDirectory.Error() + ": " + err.Reason
}

func (err *OnboardingDirectoryError) Unwrap() error { return ErrOnboardingDirectory }

// onboardingBackends is the display order of the four backends.
var onboardingBackends = []struct{ id, name string }{
	{"claude", "Claude Code"}, {"codex", "Codex"}, {"agy", "Antigravity (agy)"}, {"dsh", "DSH"},
}

type OnboardingModel struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Backend   string    `json:"backend"`
	UpdatedAt time.Time `json:"updated_at"`
}

// OnboardingSource is one runnable model choice: a Workspace login, a managed
// official account or a Provider model. Its fields are exactly what
// CreateOnboardingTask and ActivateOnboardingPet accept.
type OnboardingSource struct {
	Key             string `json:"key"`
	Kind            string `json:"kind"` // workspace_login | managed_account | provider
	Backend         string `json:"backend"`
	ModelSource     string `json:"model_source"`
	ModelID         string `json:"model_id,omitempty"`
	WireModel       string `json:"wire_model,omitempty"`
	AccountMode     string `json:"account_mode,omitempty"`
	CodexAccountID  string `json:"codex_account_id,omitempty"`
	ClaudeAccountID string `json:"claude_account_id,omitempty"`
	AgyAccountID    string `json:"agy_account_id,omitempty"`
	Label           string `json:"label"`
	Ready           bool   `json:"ready"`
	Reason          string `json:"reason,omitempty"`
	// PetSupported marks a ready source the pet runtime accepts as is; the
	// pet needs a managed account for official Codex, so a Codex host login
	// is ready for tasks but not for the pet (PetReason says why).
	PetSupported bool       `json:"pet_supported"`
	PetReason    string     `json:"pet_reason,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
	// configured is Ready without the local CLI requirement: the account,
	// model or host login itself is usable.
	configured bool
}

type OnboardingBackend struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	CLIInstalled bool   `json:"cli_installed"`
	CLIPath      string `json:"cli_path,omitempty"`
	CLIVersion   string `json:"cli_version,omitempty"`
	// WorkspaceLogin is the AHA host's own CLI login as last detected:
	// logged_in | not_logged_in | unknown | unsupported.
	WorkspaceLogin string             `json:"workspace_login"`
	Sources        []OnboardingSource `json:"sources"`
	Ready          bool               `json:"ready"`
}

// OnboardingProxy never carries credentials: only the mode and host:port.
type OnboardingProxy struct {
	Mode    string `json:"mode"`
	Enabled bool   `json:"enabled"`
	Address string `json:"address,omitempty"`
}

type OnboardingPet struct {
	Enabled         bool   `json:"enabled"`
	ModelConfigured bool   `json:"model_configured"`
	ModelAvailable  bool   `json:"model_available"`
	ModelLabel      string `json:"model_label,omitempty"`
	Reason          string `json:"reason,omitempty"`
	Activated       bool   `json:"activated"`
	Name            string `json:"name,omitempty"`
	TaskID          string `json:"task_id,omitempty"`
	// Intro* describe the newest self-introduction request in the pet Task:
	// the first wake's, or the explicit retry after it failed. IntroStatus is
	// "" (never asked), "pending" (queued or running), "done" or "failed".
	// Intro is the reply of the Turn that answered that request and never an
	// older one; IntroTurnID lets the settings page tell a new introduction
	// from one made before it woke the pet.
	IntroStatus string `json:"intro_status,omitempty"`
	Intro       string `json:"intro,omitempty"`
	IntroError  string `json:"intro_error,omitempty"`
	IntroTurnID string `json:"intro_turn_id,omitempty"`
	// AlreadyAwake is set on an activation that found the pet already awake
	// (another tab or the guide woke it first): nothing was saved and the
	// rest of this answer is the wake that is already in effect.
	AlreadyAwake bool `json:"already_awake,omitempty"`
}

// OnboardingProject is one of the owner's own projects (no system, channel or
// knowledge project) with the number of its workspaces the first task could
// use, so the guide can send an owner with a project but no workspace straight
// to the missing step.
type OnboardingProject struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	ProjectType    string    `json:"project_type"`
	WorkspaceCount int       `json:"workspace_count"`
	CreatedAt      time.Time `json:"created_at"`
}

type OnboardingView struct {
	DismissedAt       *time.Time `json:"onboarding_dismissed_at"`
	ShowAutomatically bool       `json:"show_automatically"`
	// BackendCLI and Models keep the shape older clients read.
	BackendCLI  map[string]bool     `json:"backend_cli"`
	Models      []OnboardingModel   `json:"models"`
	Backends    []OnboardingBackend `json:"backends"`
	Recommended *OnboardingSource   `json:"recommended,omitempty"`
	// RecommendedPet is the first source the pet runtime accepts.
	RecommendedPet *OnboardingSource `json:"recommended_pet,omitempty"`
	// HostOS is the AHA host's GOOS; install commands follow it.
	HostOS string          `json:"host_os"`
	Proxy  OnboardingProxy `json:"proxy"`
	Pet    OnboardingPet   `json:"pet"`
	// Projects lists the owner's own projects, newest first.
	Projects []OnboardingProject `json:"projects"`
	// Workspaces lists folders the first task may use: local folders on the
	// AHA host and existing WSL/SSH workspaces.
	Workspaces []domain.Workspace `json:"workspaces"`
	// WorkspaceSources lists, per workspace, the source keys whose CLI and
	// login are available there: the live local CLI for local folders and the
	// workspace's own probe for WSL/SSH.
	WorkspaceSources map[string][]string `json:"workspace_sources"`
	// WorkspaceGit marks workspaces that are Git checkouts (agy needs one).
	WorkspaceGit map[string]bool `json:"workspace_git"`
	// WorkspaceChecks names, for a WSL/SSH workspace no source can run in
	// yet, what is missing: "unprobed" (never detected, so nothing is known
	// about its CLIs) or "failed" (the last detection failed, or found no
	// ready CLI). The guide sends the owner to detect or fix it.
	WorkspaceChecks map[string]string `json:"workspace_checks,omitempty"`
	// StarterGit reports whether a new starter folder becomes a Git
	// repository (git is installed on the AHA host).
	StarterGit      bool   `json:"starter_git"`
	TaskID          string `json:"task_id,omitempty"`
	TaskWorkspaceID string `json:"task_workspace_id,omitempty"`
	TaskStatus      string `json:"task_status,omitempty"`
	TaskError       string `json:"task_error,omitempty"`
	// FirstTask* name the owner's first Task however it was made: the guide
	// now sends the owner through the Projects and Tasks pages, so the first
	// Task is usually not the template Task above. The template Task wins
	// when it exists.
	FirstTaskID     string `json:"first_task_id,omitempty"`
	FirstTaskTitle  string `json:"first_task_title,omitempty"`
	FirstTaskStatus string `json:"first_task_status,omitempty"`
	// FirstTaskWorkspaceID lets the last step name the first Task's project
	// and workspace.
	FirstTaskWorkspaceID string `json:"first_task_workspace_id,omitempty"`
}

// onboardingCLI is one live lookup. A missing CLI is never cached.
type onboardingCLI struct {
	path, version string
}

type onboardingVersionKey struct {
	path    string
	size    int64
	modTime time.Time
}

// onboardingCLIVersions remembers versions of binaries that exist, keyed by the
// file identity, so a refresh does not run every CLI again. Replacing the file
// (an upgrade) changes the key.
var onboardingCLIVersions sync.Map

func (s *Service) onboardingLookPath(backend string) (string, error) {
	binary := s.backendBinary(backend)
	if binary == "" {
		binary = backend
	}
	return s.onboardingLookPathBinary(binary)
}

func (s *Service) onboardingLookPathBinary(binary string) (string, error) {
	if s.onboardingLookPathFn != nil {
		return s.onboardingLookPathFn(binary)
	}
	return workspacepkg.LookPathLive(binary)
}

func (s *Service) onboardingCLIFound(backend string) bool {
	_, err := s.onboardingLookPath(backend)
	return err == nil
}

func (s *Service) probeOnboardingCLI(ctx context.Context, backend string) onboardingCLI {
	path, err := s.onboardingLookPath(backend)
	if err != nil {
		return onboardingCLI{}
	}
	info, statErr := os.Stat(path)
	if statErr != nil {
		return onboardingCLI{path: path}
	}
	key := onboardingVersionKey{path: path, size: info.Size(), modTime: info.ModTime()}
	if cached, ok := onboardingCLIVersions.Load(key); ok {
		return onboardingCLI{path: path, version: cached.(string)}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	result, runErr := (workspacepkg.LocalRunner{}).Run(probeCtx, workspacepkg.Command{
		Executable: path, Args: []string{"--version"}, Timeout: 4 * time.Second,
		OutputLimit: 512, KillTree: true,
	}, nil)
	version := ""
	if runErr == nil && result.ExitCode == 0 {
		version = firstLine(result.Stdout)
		if version == "" {
			version = firstLine(result.Stderr)
		}
		if len(version) > 80 {
			version = version[:80]
		}
		onboardingCLIVersions.Store(key, version)
	}
	return onboardingCLI{path: path, version: version}
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(line)
}

// onboardingPathSummary shortens the home directory to ~.
func onboardingPathSummary(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, err := filepath.Rel(home, path); err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			return filepath.Join("~", rel)
		}
	}
	return path
}

// Onboarding reads the guide state. refresh re-runs Workspace detection on the
// AHA host's own workspaces whose saved probe no longer matches the live CLI
// lookup (for example a CLI installed or logged in after AHA started), so the
// next pet save or Turn sees the new state without a restart.
func (s *Service) Onboarding(ctx context.Context, refresh ...bool) (OnboardingView, error) {
	started := time.Now()
	dismissedAt, automatic, err := s.store.OnboardingVisibility(ctx)
	if err != nil {
		return OnboardingView{}, err
	}
	view := OnboardingView{
		DismissedAt: dismissedAt, ShowAutomatically: automatic,
		BackendCLI: map[string]bool{}, Models: []OnboardingModel{}, Workspaces: []domain.Workspace{}, Projects: []OnboardingProject{},
	}
	probeStart := time.Now()
	clis := make([]onboardingCLI, len(onboardingBackends))
	var wait sync.WaitGroup
	for index, backend := range onboardingBackends {
		wait.Add(1)
		go func() {
			defer wait.Done()
			clis[index] = s.probeOnboardingCLI(ctx, backend.id)
		}()
	}
	wait.Wait()
	probesDone := time.Now()
	defer func() {
		if time.Since(started) >= time.Second {
			log.Printf("slow onboarding: visibility_ms=%d cli_ms=%d remaining_ms=%d recheck=%t", probeStart.Sub(started).Milliseconds(), probesDone.Sub(probeStart).Milliseconds(), time.Since(probesDone).Milliseconds(), len(refresh) > 0 && refresh[0])
		}
	}()
	installed := map[string]bool{}
	for index, backend := range onboardingBackends {
		installed[backend.id] = clis[index].path != ""
		view.BackendCLI[backend.id] = installed[backend.id]
	}
	if len(refresh) > 0 && refresh[0] {
		s.refreshOnboardingProbes(ctx, installed)
	}
	// Read once after any explicit recheck. Host selection, project type
	// and workspace eligibility must describe the same set of rows.
	workspaces, err := s.store.ListWorkspaces(ctx, "")
	if err != nil {
		return OnboardingView{}, err
	}
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return OnboardingView{}, err
	}
	models, err := s.store.ListModels(ctx)
	if err != nil {
		return OnboardingView{}, err
	}
	host := onboardingHostWorkspace(workspaces)
	sources, err := s.onboardingSources(ctx, host, installed, models)
	if err != nil {
		return OnboardingView{}, err
	}
	for index, backend := range onboardingBackends {
		item := OnboardingBackend{
			ID: backend.id, Name: backend.name, CLIInstalled: installed[backend.id],
			CLIVersion: clis[index].version, WorkspaceLogin: onboardingWorkspaceLogin(host, backend.id),
			Sources: []OnboardingSource{},
		}
		if item.CLIInstalled {
			item.CLIPath = onboardingPathSummary(clis[index].path)
		}
		for _, source := range sources {
			if source.Backend == backend.id {
				item.Sources = append(item.Sources, source)
				item.Ready = item.Ready || source.Ready
			}
		}
		view.Backends = append(view.Backends, item)
	}
	view.Recommended = recommendOnboardingSource(sources, func(source OnboardingSource) bool { return source.Ready })
	// The pet may run on another host (its SSH workspace): its sources are
	// usable when pet_supported, whatever the AHA host has installed.
	view.RecommendedPet = recommendOnboardingSource(sources, func(source OnboardingSource) bool { return source.PetSupported })
	view.HostOS = runtime.GOOS
	for _, model := range models {
		switch model.Backend {
		case "codex", "claude", "dsh":
			if onboardingProviderModel(model) {
				view.Models = append(view.Models, OnboardingModel{ID: model.ID, Name: model.DisplayName, Backend: model.Backend, UpdatedAt: model.UpdatedAt})
			}
		}
	}
	view.Workspaces, view.Projects = onboardingWorkspaces(workspaces, projects)
	view.WorkspaceSources, view.WorkspaceGit, view.WorkspaceChecks = onboardingWorkspaceSources(view.Workspaces, view.Projects, sources, installed)
	_, gitErr := s.onboardingLookPathBinary("git")
	view.StarterGit = gitErr == nil
	view.Proxy = s.onboardingProxy(ctx)
	view.Pet = s.onboardingPet(ctx)
	// One read gives both: the guide's template Task from older versions
	// and the owner's first Task, usually made on the Tasks page.
	task, first, err := s.store.OnboardingTasks(ctx)
	if err != nil {
		return OnboardingView{}, err
	}
	if task.ID != "" {
		if _, err := s.checkOnboardingTask(ctx, task); err != nil {
			view.TaskError = ErrOnboardingPermissions.Error()
		} else {
			view.TaskID, view.TaskWorkspaceID, view.TaskStatus = task.ID, task.WorkspaceID, string(task.Status)
			first = task
		}
	}
	if task = first; task.ID != "" {
		view.FirstTaskID, view.FirstTaskTitle, view.FirstTaskStatus = task.ID, task.Title, string(task.Status)
		view.FirstTaskWorkspaceID = task.WorkspaceID
	}
	return view, nil
}

func onboardingProviderModel(model domain.Model) bool {
	return model.Source == "" || model.Source == domain.ModelSourceProvider
}

// onboardingHostWorkspace is the Workspace whose saved probe describes the AHA
// host's own CLI logins: the pet workspace when present, otherwise the most
// recently detected local folder.
func onboardingHostWorkspace(workspaces []domain.Workspace) domain.Workspace {
	var best domain.Workspace
	for _, workspace := range workspaces {
		if workspace.ID == petWorkspaceID && workspace.LastDetectedAt.After(time.Time{}) {
			return workspace
		}
		if onboardingLocalWorkspace(workspace) && workspace.LastDetectedAt.After(best.LastDetectedAt) {
			best = workspace
		}
	}
	return best
}

func onboardingWorkspaceLogin(host domain.Workspace, backend string) string {
	switch backend {
	case "claude":
		if ok, state, _ := claudeProbeAuthState(host); ok {
			return state
		}
	case "codex":
		if status, _ := workspacepkg.CodexAuthStatusFromCapabilities(host.Capabilities); status != "" {
			return status
		}
	case "agy":
		if probe, _ := host.Capabilities["agy"].(map[string]any); probe != nil {
			switch probe["status"] {
			case "ready":
				return claudeAuthLoggedIn
			case "execution_failed":
				return claudeAuthNotLoggedIn
			}
		}
	default:
		return "unsupported"
	}
	return claudeAuthUnknown
}

// onboardingPetRuntimeWorkspace is the workspace the pet would run in, read
// the way ActivateOnboardingPet resolves it: the owner's chosen pet workspace
// (for example a WSL/SSH host), else the built-in one. A fresh install has no
// built-in pet workspace yet; activation creates it, so check that one. A
// chosen workspace that is gone cannot run the pet.
func (s *Service) onboardingPetRuntimeWorkspace(ctx context.Context) (domain.Workspace, error) {
	runtimeWorkspaceID := petWorkspaceID
	if assistant, err := s.store.OwnerAssistant(ctx, ownerAssistantID); err == nil {
		runtimeWorkspaceID = emptyAs(strings.TrimSpace(assistant.PetWorkspaceID), petWorkspaceID)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.Workspace{}, err
	}
	workspace, err := s.store.Workspace(ctx, runtimeWorkspaceID)
	if errors.Is(err, sql.ErrNoRows) && runtimeWorkspaceID == petWorkspaceID {
		return domain.Workspace{ID: petWorkspaceID, Locality: "local", Transport: "native"}, nil
	}
	return workspace, err
}

func (s *Service) onboardingSources(ctx context.Context, host domain.Workspace, installed map[string]bool, models []domain.Model) ([]OnboardingSource, error) {
	sources := []OnboardingSource{}
	// The pet runs agy in its own workspace and checks the model against that
	// workspace's probe (resolvePetRuntimeSelection → checkPetAgyModel). A
	// fresh install has no pet workspace yet: check the one activation creates.
	petWorkspace, petWorkspaceErr := s.onboardingPetRuntimeWorkspace(ctx)
	// On a WSL/SSH pet workspace the pet's CLI and host login are that host's,
	// as activation checks them (assistantModelAvailability uses the
	// workspace's probe), not the AHA host's.
	petRemote := petWorkspaceErr == nil && !onboardingLocalWorkspace(petWorkspace)
	petAgy := map[string]error{}
	add := func(source OnboardingSource, usable bool, reason string) {
		source.configured = usable
		source.Ready = usable && installed[source.Backend]
		if !installed[source.Backend] {
			source.Reason = "cli_missing"
		} else if !source.Ready {
			source.Reason = reason
		}
		source.PetSupported = source.Ready
		switch {
		case petWorkspaceErr != nil:
			source.PetSupported, source.PetReason = false, "pet_workspace_unavailable"
		case petRemote:
			configured := usable
			if source.Kind == "workspace_login" {
				login := onboardingWorkspaceLogin(petWorkspace, source.Backend)
				configured, reason = login == claudeAuthLoggedIn, "login_"+login
			}
			if workspacepkg.CheckBackendProbe(petWorkspace, source.Backend) != nil {
				source.PetSupported, source.PetReason = false, "pet_cli_missing"
			} else if !configured {
				source.PetSupported, source.PetReason = false, "pet_"+reason
			} else {
				source.PetSupported, source.PetReason = true, ""
			}
		}
		if source.Kind == "workspace_login" && source.ModelSource == domain.ModelSourceOfficial {
			// resolvePetRuntimeSelection requires a managed Codex account for
			// the official source; a host login cannot run the pet.
			source.PetSupported, source.PetReason = false, "pet_needs_codex_account"
		}
		if source.PetSupported && source.ModelSource == domain.ModelSourceAgyNative {
			wire := emptyAs(source.WireModel, "default")
			checked, seen := petAgy[wire]
			if !seen {
				checked = petWorkspaceErr
				if checked == nil {
					checked = s.checkPetAgyModelIn(ctx, petWorkspace, wire)
				}
				petAgy[wire] = checked
			}
			if checked != nil {
				source.PetSupported, source.PetReason = false, "pet_agy_model_unavailable"
			}
		}
		sources = append(sources, source)
	}
	for _, backend := range []string{"claude", "codex", "agy"} {
		login := onboardingWorkspaceLogin(host, backend)
		source := OnboardingSource{Key: "workspace:" + backend, Kind: "workspace_login", Backend: backend, WireModel: "default", Label: "workspace_login"}
		switch backend {
		case "claude":
			source.ModelSource = domain.ModelSourceClaudeNative
		case "codex":
			source.ModelSource, source.AccountMode = domain.ModelSourceOfficial, domain.AccountModeWorkspace
		case "agy":
			source.ModelSource = domain.ModelSourceAgyNative
		}
		add(source, login == claudeAuthLoggedIn, "login_"+login)
	}
	codexAccounts, err := s.store.ListCodexAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, account := range codexAccounts {
		if !account.CredentialConfigured || len(account.AvailableModels) == 0 {
			continue
		}
		status := strings.TrimSpace(account.Status)
		add(OnboardingSource{
			Key: "codex_account:" + account.ID, Kind: "managed_account", Backend: "codex",
			ModelSource: domain.ModelSourceOfficial, AccountMode: domain.AccountModeManaged,
			CodexAccountID: account.ID, WireModel: account.AvailableModels[0].WireModel,
			Label: emptyAs(strings.TrimSpace(account.Label), account.Email),
		}, status == "" || status == "ready", "account_"+status)
	}
	claudeAccounts, err := s.store.ListClaudeAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, account := range claudeAccounts {
		if !account.CredentialConfigured || account.DeletionPending || account.Status == domain.ClaudeAccountDeleted {
			continue
		}
		add(OnboardingSource{
			Key: "claude_account:" + account.ID, Kind: "managed_account", Backend: "claude",
			ModelSource: domain.ModelSourceClaudeNative, AccountMode: domain.AccountModeManaged,
			ClaudeAccountID: account.ID, WireModel: "default",
			Label: emptyAs(strings.TrimSpace(account.Label), account.Email),
		}, account.Status == "ready" && s.claudeAccounts != nil, "account_"+emptyAs(account.Status, "unknown"))
	}
	agyAccounts, err := s.store.ListAgyAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, account := range agyAccounts {
		if !account.CredentialConfigured || account.DeletionPending || account.Status != domain.AgyAccountActive {
			continue
		}
		add(OnboardingSource{
			Key: "agy_account:" + account.ID, Kind: "managed_account", Backend: "agy",
			ModelSource: domain.ModelSourceAgyNative, AccountMode: domain.AccountModeManaged,
			AgyAccountID: account.ID, WireModel: "default",
			Label: emptyAs(strings.TrimSpace(account.Label), account.Email),
		}, s.agyAccountAvailable(ctx, account.ID) == nil, "account_unavailable")
	}
	for _, model := range models {
		if !onboardingProviderModel(model) || strings.TrimSpace(model.ProviderID) == "" {
			continue
		}
		switch model.Backend {
		case "codex", "claude", "dsh":
		default:
			continue
		}
		updatedAt := model.UpdatedAt
		label := strings.TrimSpace(model.DisplayName)
		if provider := strings.TrimSpace(model.ProviderName); provider != "" {
			label = provider + " / " + emptyAs(label, model.WireModel)
		}
		add(OnboardingSource{
			Key: "provider:" + model.ID, Kind: "provider", Backend: model.Backend,
			ModelSource: domain.ModelSourceProvider, ModelID: model.ID, Label: emptyAs(label, model.ID),
			UpdatedAt: &updatedAt,
		}, true, "")
	}
	return sources, nil
}

// recommendOnboardingSource prefers what needs no further setup: a host login,
// then a managed account, then a Provider model, in backend display order.
func recommendOnboardingSource(sources []OnboardingSource, usable func(OnboardingSource) bool) *OnboardingSource {
	for _, kind := range []string{"workspace_login", "managed_account", "provider"} {
		for _, backend := range onboardingBackends {
			for _, source := range sources {
				if usable(source) && source.Kind == kind && source.Backend == backend.id {
					recommended := source
					return &recommended
				}
			}
		}
	}
	return nil
}

func (s *Service) onboardingProxy(ctx context.Context) OnboardingProxy {
	settings, err := s.store.ProxySettings(ctx)
	if err != nil {
		return OnboardingProxy{Mode: "off"}
	}
	return SummarizeOnboardingProxy(settings)
}

// SummarizeOnboardingProxy is the credential-free proxy summary the guide
// shows: the mode and, for an external proxy, scheme://host[:port] only.
func SummarizeOnboardingProxy(settings domain.ProxySettings) OnboardingProxy {
	proxy := OnboardingProxy{Mode: emptyAs(strings.TrimSpace(settings.Mode), "off")}
	proxy.Enabled = proxy.Mode != "off"
	if proxy.Mode == "external" {
		for _, value := range []string{settings.HTTPSProxy, settings.HTTPProxy} {
			if parsed, err := url.Parse(strings.TrimSpace(value)); err == nil && parsed.Host != "" {
				// Only scheme and host:port; never userinfo, path or query.
				proxy.Address = parsed.Scheme + "://" + parsed.Host
				break
			}
		}
	}
	return proxy
}

func (s *Service) onboardingPet(ctx context.Context) OnboardingPet {
	assistant, err := s.store.EnsureOwnerAssistant(ctx, s.now().UTC())
	if err != nil {
		return OnboardingPet{}
	}
	view := OwnerAssistantView{Assistant: assistant}
	s.fillAssistantModelReadback(ctx, &view)
	pet := OnboardingPet{
		Enabled: assistant.PetEnabled, ModelConfigured: view.PetModelID != "",
		ModelAvailable: view.PetModelAvailable, Name: s.onboardingPetName(ctx),
	}
	if pet.ModelConfigured {
		pet.ModelLabel = view.PetModelLabel
		if !pet.ModelAvailable {
			pet.Reason = view.PetModelUnavailableReason
		}
	}
	for _, id := range []string{assistant.PetTaskID, petTaskID} {
		if id == "" {
			continue
		}
		if task, err := s.store.Task(ctx, id); err == nil {
			pet.TaskID = task.ID
			turns, _ := s.store.TaskTurnCount(ctx, task.ID)
			asked := s.fillOnboardingPetIntro(ctx, &pet, turns > 0)
			// Awake: enabled, and the first wake really reached the Task (its
			// introduction is queued or ran). An activation finding this
			// returns it instead of saving again.
			pet.Activated = assistant.PetEnabled && (turns > 0 || asked)
			break
		}
	}
	return pet
}

// onboardingPetIntroRunes caps the introduction the settings page shows.
const onboardingPetIntroRunes = 600

// fillOnboardingPetIntro reports the newest self-introduction request in the
// pet Task (the first wake's, or a retry's) and the Turn that answered it. A
// Task from before requests were looked up this way falls back to its first
// main Turn. It reports whether a live (not cancelled) request exists.
func (s *Service) fillOnboardingPetIntro(ctx context.Context, pet *OnboardingPet, hasTurns bool) bool {
	status, turn, found, err := s.store.LatestInboxRequestTurn(ctx, pet.TaskID, domain.PetWakeSourceKind, petTaskIntro)
	if err != nil {
		return false
	}
	if found && turn.ID == "" {
		if status == "cancelled" {
			// Switched off before it ran: nothing will answer it.
			pet.IntroStatus, pet.IntroError = "failed", "cancelled"
			return false
		}
		pet.IntroStatus = "pending"
		return true
	}
	if !found {
		if !hasTurns {
			return false
		}
		if turn, err = s.store.FirstMainTurn(ctx, pet.TaskID); err != nil {
			return false
		}
	}
	pet.IntroTurnID = turn.ID
	switch turn.Status {
	case domain.TurnSucceeded:
		if text := strings.TrimSpace(turn.Result); text != "" {
			pet.IntroStatus, pet.Intro = "done", truncateAssistantText(text, onboardingPetIntroRunes)
		} else {
			pet.IntroStatus, pet.IntroError = "failed", "empty_reply"
		}
	case domain.TurnFailed, domain.TurnInterrupted, domain.TurnBlocked:
		pet.IntroStatus = "failed"
		pet.IntroError = truncateAssistantText(strings.TrimSpace(firstLine(turn.Error)), 200)
	default:
		pet.IntroStatus = "pending"
	}
	return found
}

// OnboardingPetStatus is the pet part of the guide alone, without the CLI
// probes: the pet settings page polls it while the introduction is written.
func (s *Service) OnboardingPetStatus(ctx context.Context) OnboardingPet {
	return s.onboardingPet(ctx)
}

// onboardingPetName reads the name line of the pet's identity document.
func (s *Service) onboardingPetName(ctx context.Context) string {
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	if root == "" {
		return ""
	}
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(petCoreIdentityPath)))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-"))
		for _, prefix := range []string{"名字：", "名字:", "Name:"} {
			if value, ok := strings.CutPrefix(line, prefix); ok {
				value = strings.TrimSpace(value)
				if len([]rune(value)) > 40 {
					value = string([]rune(value)[:40])
				}
				return value
			}
		}
	}
	return ""
}

// refreshOnboardingProbes re-detects the host's own workspaces whose saved
// probe disagrees with the live lookup or has never run. The pet workspace is
// created first so the guide always has one host probe to read logins from.
func (s *Service) refreshOnboardingProbes(ctx context.Context, installed map[string]bool) {
	if _, err := s.ensurePetWorkspace(ctx); err != nil {
		return
	}
	workspaces, err := s.store.ListWorkspaces(ctx, "")
	if err != nil {
		return
	}
	var stale []domain.Workspace
	for _, workspace := range workspaces {
		if !onboardingLocalWorkspace(workspace) || workspace.ChannelRetired {
			continue
		}
		if workspace.ID == petWorkspaceID || onboardingProbeStale(workspace, installed) {
			stale = append(stale, workspace)
		}
		if len(stale) >= 6 {
			break
		}
	}
	refreshCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	limit := make(chan struct{}, 2)
	var wait sync.WaitGroup
	for _, workspace := range stale {
		wait.Add(1)
		limit <- struct{}{}
		go func() {
			defer func() { <-limit; wait.Done() }()
			s.redetectOnboardingWorkspace(refreshCtx, workspace)
		}()
	}
	wait.Wait()
}

// onboardingProbeStale reports a saved probe that contradicts the live lookup:
// never detected, or saying "not installed" for a CLI that is now found.
func onboardingProbeStale(workspace domain.Workspace, installed map[string]bool) bool {
	if workspace.LastDetectedAt.IsZero() || len(workspace.Capabilities) == 0 {
		return true
	}
	for backend, found := range installed {
		probe, _ := workspace.Capabilities[backend].(map[string]any)
		status, _ := probe["status"].(string)
		if found && (status == "" || status == "not_installed") {
			return true
		}
		if !found && status == "ready" {
			return true
		}
	}
	return false
}

func (s *Service) redetectOnboardingWorkspace(ctx context.Context, workspace domain.Workspace) domain.Workspace {
	if s.workspaceDetector == nil {
		return workspace
	}
	detected, _ := s.workspaceDetector(ctx, workspace)
	if detected.ID == "" {
		return workspace
	}
	if err := s.store.UpdateWorkspaceDetection(context.WithoutCancel(ctx), detected); err != nil {
		return workspace
	}
	return detected
}

func onboardingWorkspaces(workspaces []domain.Workspace, projects []domain.Project) ([]domain.Workspace, []OnboardingProject) {
	userProjects := make(map[string]bool, len(projects))
	for _, project := range projects {
		userProjects[project.ID] = !domain.IsSystemManagedProject(project) && project.ProjectType != "knowledge" &&
			project.ID != petProjectID && !project.ChannelRetired
	}
	local, remote := []domain.Workspace{}, []domain.Workspace{}
	counts := map[string]int{}
	for _, workspace := range workspaces {
		if !userProjects[workspace.ProjectID] || workspace.ID == petWorkspaceID {
			continue
		}
		if onboardingLocalWorkspace(workspace) && onboardingCheckDirectory(workspace.RootPath) == nil {
			local = append(local, workspace)
			counts[workspace.ProjectID]++
		} else if onboardingRemoteWorkspace(workspace) {
			workspace.SSHPassword = ""
			remote = append(remote, workspace)
			counts[workspace.ProjectID]++
		}
	}
	owned := []OnboardingProject{}
	for _, project := range projects {
		if userProjects[project.ID] {
			owned = append(owned, OnboardingProject{ID: project.ID, Name: project.Name, ProjectType: project.ProjectType,
				WorkspaceCount: counts[project.ID], CreatedAt: project.CreatedAt})
		}
	}
	slices.SortStableFunc(owned, func(a, b OnboardingProject) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return append(local, remote...), owned
}

// onboardingWorkspaceSources decides per workspace which sources can run
// there. A local folder uses the live CLI lookup and the host login; a WSL or
// SSH workspace runs the CLI on its own host, so its saved probe decides both
// the CLI and a host-login source. Only a probe that ran and found the CLI
// ready counts: a workspace never detected (health unknown, no probe) is
// not usable yet, and checks says what to do about it.
func onboardingWorkspaceSources(workspaces []domain.Workspace, projects []OnboardingProject, sources []OnboardingSource, installed map[string]bool) (map[string][]string, map[string]bool, map[string]string) {
	usable := make(map[string][]string, len(workspaces))
	projectGit := make(map[string]bool, len(projects))
	for _, project := range projects {
		projectGit[project.ID] = project.ProjectType == "git"
	}
	git := make(map[string]bool, len(workspaces))
	checks := map[string]string{}
	for _, workspace := range workspaces {
		local := onboardingLocalWorkspace(workspace)
		if local {
			git[workspace.ID] = onboardingIsGitRoot(workspace.RootPath)
		} else {
			git[workspace.ID] = projectGit[workspace.ProjectID]
		}
		keys := []string{}
		for _, source := range sources {
			var cli, configured bool
			if local {
				cli, configured = installed[source.Backend], source.configured
			} else {
				cli = onboardingRemoteProbeReady(workspace, source.Backend)
				configured = source.configured
				if source.Kind == "workspace_login" {
					configured = onboardingWorkspaceLogin(workspace, source.Backend) == claudeAuthLoggedIn
				}
			}
			if cli && configured {
				keys = append(keys, source.Key)
			}
		}
		usable[workspace.ID] = keys
		if !local && len(keys) == 0 {
			checks[workspace.ID] = "failed"
			if workspace.Health == "" || workspace.Health == "unknown" {
				checks[workspace.ID] = "unprobed"
			}
		}
	}
	return usable, git, checks
}

// onboardingRemoteDetected reports whether a WSL/SSH workspace's detection
// ran and reached the host: "degraded" still has per-CLI probes.
func onboardingRemoteDetected(workspace domain.Workspace) bool {
	return workspace.Health == "ready" || workspace.Health == "degraded"
}

// onboardingRemoteProbeReady is a WSL/SSH workspace's own confirmation that
// a backend CLI is there: a detection that reached the host and a probe for
// that CLI that came back ready. A missing probe is not a yes.
func onboardingRemoteProbeReady(workspace domain.Workspace, backend string) bool {
	if !onboardingRemoteDetected(workspace) {
		return false
	}
	probe, _ := workspace.Capabilities[backend].(map[string]any)
	return probe["status"] == "ready"
}

func onboardingLocalWorkspace(workspace domain.Workspace) bool {
	return !workspace.ReadOnly && !workspace.ChannelRetired && workspace.Locality == "local" && workspace.Transport == "native"
}

// onboardingRemoteWorkspace accepts an existing WSL or SSH workspace. Its CLI
// runs on that host, so the guide relies on the workspace's own probe.
func onboardingRemoteWorkspace(workspace domain.Workspace) bool {
	return !workspace.ReadOnly && !workspace.ChannelRetired && strings.TrimSpace(workspace.RootPath) != "" &&
		(workspace.Transport == "wsl" || workspace.Transport == "ssh")
}

func onboardingCheckDirectory(path string) error {
	if !filepath.IsAbs(path) {
		return &OnboardingDirectoryError{Reason: "relative"}
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return &OnboardingDirectoryError{Reason: "missing", Err: err}
	}
	if errors.Is(err, os.ErrPermission) {
		return &OnboardingDirectoryError{Reason: "permission", Err: err}
	}
	if err != nil {
		return &OnboardingDirectoryError{Reason: "missing", Err: err}
	}
	if !info.IsDir() {
		return &OnboardingDirectoryError{Reason: "not_directory"}
	}
	dir, err := os.Open(path)
	if err != nil {
		return &OnboardingDirectoryError{Reason: "permission", Err: err}
	}
	return dir.Close()
}

// onboardingCheckAgyWorkspace runs agy's own read-only pre-Turn check on a
// local folder, so a first task that agy would refuse at start is refused here
// with a clear reason. A WSL/SSH workspace is judged by its project type.
func (s *Service) onboardingCheckAgyWorkspace(ctx context.Context, workspace domain.Workspace, local bool) error {
	if !local {
		if project, err := s.store.Project(ctx, workspace.ProjectID); err == nil && project.ProjectType == "git" {
			return nil
		}
		return ErrOnboardingAgyGit
	}
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := backend.CheckAgyReadOnlyWorkspace(checkCtx, workspacepkg.LocalRunner{}, workspace.RootPath); err != nil {
		return fmt.Errorf("%w: %v", ErrOnboardingAgyGit, err)
	}
	return nil
}

// onboardingInitStarterGit turns the starter folder into a Git repository
// with one commit of the practice files. Only command-line settings are used:
// global and system Git configuration (identity, hooks, signing, default
// branch) are ignored. On any failure the folder stays a plain folder.
func (s *Service) onboardingInitStarterGit(ctx context.Context, root string) bool {
	git, err := s.onboardingLookPathBinary("git")
	if err != nil {
		return false
	}
	gitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	settings := []string{
		"-c", "user.name=AHA", "-c", "user.email=aha@local", "-c", "init.defaultBranch=main",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "core.autocrlf=false",
	}
	env := append(onboardingEnvWithoutGit(os.Environ()), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"add", "--", "README.md", "notes/ideas.md"},
		{"commit", "--quiet", "--no-verify", "-m", "AHA2 starter workspace"},
	} {
		command := exec.CommandContext(gitCtx, git, append(append([]string{}, settings...), args...)...)
		command.Dir, command.Env = root, env
		if err := command.Run(); err != nil {
			_ = os.RemoveAll(filepath.Join(root, ".git"))
			return false
		}
	}
	return true
}

// onboardingEnvWithoutGit drops every inherited GIT_* variable. AHA may run
// inside a Git hook or under a wrapper that sets GIT_DIR, GIT_WORK_TREE,
// GIT_INDEX_FILE and the like; any of them would send the starter commit to
// another repository instead of the practice folder.
func onboardingEnvWithoutGit(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func onboardingIsGitRoot(path string) bool {
	_, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil
}

// onboardingStarterReadme is the practice folder's README: enough real
// content for a read-only first task to summarize something useful.
func onboardingStarterReadme(workspaceID string) string {
	return `# AHA2 Starter Workspace / AHA2 新手练习目录

AHA2 created this folder for your first task. It is a safe sandbox: nothing
here is important, and the first task only has read-only access.
这是 AHA2 为第一个任务创建的练习目录，里面没有重要文件，首个任务也只有只读权限。

## Try asking / 可以这样试试

- "Summarize what this folder contains." / “概括一下这个目录里有什么。”
- "Read notes/ideas.md and suggest which idea to start with." / “读一读 notes/ideas.md，建议先做哪个点子。”
- "Explain what a Task, a Turn and a Workspace are in AHA2." / “解释 AHA2 里的 Task、Turn 和 Workspace。”

## How AHA2 works / AHA2 怎么工作

- A **Task** is a long-lived goal. Every message you send starts a **Turn**.
- 一个 **Task** 是一个长期目标，你发的每条消息开启一个 **Turn**。
- A **Workspace** is the folder an agent works in. This one lives on the AHA2 server.
- **Workspace** 是 Agent 干活的目录，这个目录在 AHA2 服务端上。
- Read-only tasks can look at files but cannot change them. When you are ready,
  create a new task with write access in a real project.
- 只读任务只能看、不能改。熟悉之后，可以在真实项目里新建有写权限的任务。

Workspace ID: ` + workspaceID + "\n"
}

const onboardingStarterIdeas = `# Ideas / 点子

1. Write a short weekly summary of what I worked on. / 每周写一段工作小结。
2. Keep a reading list with one-line notes. / 维护一个带一句话笔记的阅读清单。
3. Draft a checklist for setting up a new laptop. / 起草一份新电脑装机清单。
`

func (s *Service) CreateOnboardingWorkspace(ctx context.Context, name string, rootPath *string) (domain.Workspace, error) {
	s.onboardingMu.Lock()
	defer s.onboardingMu.Unlock()

	workspaces, err := s.store.ListWorkspaces(ctx, "")
	if err != nil {
		return domain.Workspace{}, err
	}
	starterParent := filepath.Join(s.store.DataDir(), "starter-workspaces")
	root := ""
	if rootPath != nil {
		root = strings.TrimSpace(*rootPath)
		if err := onboardingCheckDirectory(root); err != nil {
			return domain.Workspace{}, err
		}
		root = filepath.Clean(root)
	}
	// Repeating the same step (a retry, a second tab) returns the workspace it
	// already created instead of a duplicate.
	for _, workspace := range workspaces {
		if !onboardingLocalWorkspace(workspace) || onboardingCheckDirectory(workspace.RootPath) != nil {
			continue
		}
		existing := filepath.Clean(workspace.RootPath)
		if (root == "" && filepath.Dir(existing) == starterParent) || (root != "" && existing == root) {
			if project, err := s.store.Project(ctx, workspace.ProjectID); err == nil && !domain.IsSystemManagedProject(project) && project.ProjectType != "knowledge" {
				return workspace, nil
			}
		}
	}
	if name = strings.TrimSpace(name); name == "" {
		name = "Starter Workspace"
	}
	now := s.now().UTC()
	workspaceID := domain.NewID("workspace_starter")
	projectType := "folder"
	if root != "" && onboardingIsGitRoot(root) {
		projectType = "git"
	}
	project := domain.Project{
		ID: domain.NewID("project"), Name: name, ProjectType: projectType,
		DefaultWorkspaceID: workspaceID, KnowledgePolicy: "inherit", CreatedAt: now, UpdatedAt: now,
	}
	managed := root == ""
	if managed {
		root = filepath.Join(starterParent, workspaceID)
		if err := os.MkdirAll(starterParent, 0o700); err != nil {
			return domain.Workspace{}, err
		}
		if err := os.Mkdir(root, 0o700); err != nil {
			return domain.Workspace{}, err
		}
		defer func() {
			if _, err := s.store.Workspace(context.WithoutCancel(ctx), workspaceID); errors.Is(err, sql.ErrNoRows) {
				_ = os.RemoveAll(root)
			}
		}()
		if err := os.WriteFile(filepath.Join(root, "README.md"), []byte(onboardingStarterReadme(workspaceID)), 0o600); err != nil {
			return domain.Workspace{}, err
		}
		if err := os.Mkdir(filepath.Join(root, "notes"), 0o700); err != nil {
			return domain.Workspace{}, err
		}
		if err := os.WriteFile(filepath.Join(root, "notes", "ideas.md"), []byte(onboardingStarterIdeas), 0o600); err != nil {
			return domain.Workspace{}, err
		}
		// A committed Git repository lets every backend run here, including
		// agy, whose read-only check fingerprints the checkout.
		if s.onboardingInitStarterGit(ctx, root) {
			project.ProjectType = "git"
		}
	}
	workspace := domain.Workspace{
		ID: workspaceID, ProjectID: project.ID, Name: name, RootPath: root,
		Locality: "local", Transport: "native", Health: "ready", AgentAPIMode: "auto", SSHPort: 22,
		CreatedAt: now, UpdatedAt: now,
	}
	_, err = s.createProject(ctx, project, func(ctx context.Context, project domain.Project) error {
		return s.store.CreateProjectWithWorkspace(ctx, project, workspace)
	})
	if err != nil {
		return domain.Workspace{}, err
	}
	return workspace, nil
}

// OnboardingTaskInput selects a runtime with the same fields as a guide
// source. A request with only ModelID (older clients) uses that model's own
// source. StartMode defaults to auto: the Task starts right after its
// read-only permissions are verified.
type OnboardingTaskInput struct {
	WorkspaceID     string `json:"workspace_id"`
	Backend         string `json:"backend"`
	ModelSource     string `json:"model_source"`
	ModelID         string `json:"model_id"`
	WireModel       string `json:"wire_model"`
	AccountMode     string `json:"account_mode"`
	CodexAccountID  string `json:"codex_account_id"`
	ClaudeAccountID string `json:"claude_account_id"`
	AgyAccountID    string `json:"agy_account_id"`
	Title           string `json:"title"`
	Request         string `json:"request"`
	StartMode       string `json:"start_mode"`
}

// onboardingSelection fills the runtime fields from the stored model when
// only a model ID was sent, and derives the backend.
func (s *Service) onboardingSelection(ctx context.Context, input OnboardingTaskInput) (OnboardingTaskInput, error) {
	source, ok := domain.NormalizeModelSource(input.ModelSource)
	if !ok {
		return input, ErrOnboardingModel
	}
	input.ModelID, input.WireModel = strings.TrimSpace(input.ModelID), strings.TrimSpace(input.WireModel)
	input.CodexAccountID = strings.TrimSpace(input.CodexAccountID)
	input.ClaudeAccountID = strings.TrimSpace(input.ClaudeAccountID)
	input.AgyAccountID = strings.TrimSpace(input.AgyAccountID)
	input.AccountMode = strings.TrimSpace(input.AccountMode)
	if input.ModelID != "" {
		model, err := s.store.Model(ctx, input.ModelID)
		if err != nil {
			return input, ErrOnboardingModel
		}
		modelSource := emptyAs(strings.TrimSpace(model.Source), domain.ModelSourceProvider)
		if source != "" && source != modelSource {
			return input, ErrOnboardingModel
		}
		source = modelSource
		if source != domain.ModelSourceProvider {
			if input.WireModel == "" {
				input.WireModel = model.WireModel
			}
			if input.CodexAccountID == "" {
				input.CodexAccountID = model.CodexAccountID
			}
			if source != domain.ModelSourceOfficial {
				input.ModelID = ""
			}
		}
		if input.Backend == "" {
			input.Backend = model.Backend
		}
	}
	if source == "" {
		return input, ErrOnboardingModel
	}
	input.ModelSource = source
	switch source {
	case domain.ModelSourceOfficial:
		input.Backend = "codex"
		if input.AccountMode == "" {
			input.AccountMode = domain.AccountModeManaged
			if input.CodexAccountID == "" {
				input.AccountMode = domain.AccountModeWorkspace
			}
		}
		if input.AccountMode == domain.AccountModeWorkspace {
			input.ModelID = ""
		}
	case domain.ModelSourceClaudeNative:
		input.Backend = "claude"
	case domain.ModelSourceAgyNative:
		input.Backend = "agy"
	}
	if input.AccountMode == "" && (input.ClaudeAccountID != "" || input.AgyAccountID != "") {
		input.AccountMode = domain.AccountModeManaged
	}
	if !slices.ContainsFunc(onboardingBackends, func(item struct{ id, name string }) bool { return item.id == input.Backend }) {
		return input, ErrOnboardingModel
	}
	return input, nil
}

// onboardingUsesHostLogin reports a selection that runs on the workspace
// host's own CLI login rather than a managed account or Provider key.
func onboardingUsesHostLogin(input OnboardingTaskInput) bool {
	switch input.ModelSource {
	case domain.ModelSourceOfficial:
		return input.AccountMode == domain.AccountModeWorkspace
	case domain.ModelSourceClaudeNative:
		return input.ClaudeAccountID == ""
	case domain.ModelSourceAgyNative:
		return input.AgyAccountID == ""
	}
	return false
}

func (s *Service) CreateOnboardingTask(ctx context.Context, input OnboardingTaskInput) (domain.Task, error) {
	s.onboardingMu.Lock()
	defer s.onboardingMu.Unlock()

	startMode := strings.TrimSpace(input.StartMode)
	if startMode == "" || startMode == "immediate" {
		startMode = "auto"
	}
	if startMode != "auto" && startMode != "manual" {
		return domain.Task{}, ErrOnboardingModel
	}
	task, err := s.store.OnboardingTask(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	if task.ID == "" {
		workspace, err := s.store.Workspace(ctx, strings.TrimSpace(input.WorkspaceID))
		if err != nil || !(onboardingLocalWorkspace(workspace) || onboardingRemoteWorkspace(workspace)) {
			return domain.Task{}, ErrOnboardingWorkspace
		}
		project, err := s.store.Project(ctx, workspace.ProjectID)
		if err != nil || domain.IsSystemManagedProject(project) || project.ProjectType == "knowledge" {
			return domain.Task{}, ErrOnboardingWorkspace
		}
		local := onboardingLocalWorkspace(workspace)
		if local {
			if err := onboardingCheckDirectory(workspace.RootPath); err != nil {
				return domain.Task{}, err
			}
		}
		selection, err := s.onboardingSelection(ctx, input)
		if err != nil {
			return domain.Task{}, err
		}
		if local {
			if !s.onboardingCLIFound(selection.Backend) {
				return domain.Task{}, ErrOnboardingCLI
			}
			// A host login is validated against this workspace's saved probe;
			// detect it now if that probe predates the CLI or never ran.
			probe, _ := workspace.Capabilities[selection.Backend].(map[string]any)
			if onboardingUsesHostLogin(selection) && probe["status"] != "ready" {
				workspace = s.redetectOnboardingWorkspace(ctx, workspace)
			}
		} else if err := workspacepkg.CheckBackendProbe(workspace, selection.Backend); err != nil {
			return domain.Task{}, ErrOnboardingCLI
		}
		if selection.Backend == "agy" {
			if err := s.onboardingCheckAgyWorkspace(ctx, workspace, local); err != nil {
				return domain.Task{}, err
			}
		}
		proxy, _ := s.store.ProxySettings(ctx)
		autoSkills := false
		task, err = s.CreateTask(ctx, CreateTaskInput{
			ID: domain.NewID("task_starter"), ProjectID: workspace.ProjectID, WorkspaceID: workspace.ID,
			Title: input.Title, Request: input.Request, Backend: selection.Backend,
			ModelSource: selection.ModelSource, ModelID: selection.ModelID, WireModel: selection.WireModel,
			CodexAccountID: selection.CodexAccountID, ClaudeAccountID: selection.ClaudeAccountID,
			AgyAccountID: selection.AgyAccountID, AccountMode: selection.AccountMode,
			ProxyEnabled: strings.TrimSpace(proxy.Mode) != "" && proxy.Mode != "off",
			Filesystem:   "read-only", Approval: "never", Isolation: "inplace", CollaborationMode: "single", MaxAgents: 1,
			StartMode: "manual", ApplyAutoSkills: &autoSkills,
		})
		if err != nil {
			return domain.Task{}, err
		}
		task, err = s.store.Task(ctx, task.ID)
		if err != nil {
			return domain.Task{}, err
		}
	}
	return s.startOnboardingTask(ctx, task.ID, startMode == "auto")
}

// startOnboardingTask verifies the read-only boundary and, for the default
// start mode, activates the draft and submits its request as the first Turn.
// The Task's runtime-config lock is held from the verification until the
// first Turn has captured its runtime snapshot, so an Agent config edit cannot
// widen the permissions in between.
//
// Only that first Turn is the setup guide's business. Once it exists a retry
// returns the Task as is: later Turns are ordinary owner work (possibly with
// wider permissions chosen on purpose), so they are neither checked nor
// interrupted, and the request is never queued twice.
func (s *Service) startOnboardingTask(ctx context.Context, taskID string, start bool) (domain.Task, error) {
	unlock := s.lockTaskRuntime(taskID)
	defer unlock()
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	started, err := s.checkOnboardingTask(ctx, task)
	if err != nil {
		return domain.Task{}, err
	}
	if started {
		return task, nil
	}
	if !start {
		return task, nil
	}
	if task.Status == domain.TaskDraft {
		started, err := s.StartTask(ctx, task.ID)
		if err != nil {
			return task, fmt.Errorf("onboarding task start: %w", err)
		}
		task = started
	}
	if task.Status.Terminal() || task.Status == domain.TaskBlocked {
		return task, nil
	}
	if _, err := s.store.LatestRound(ctx, task.ID); errors.Is(err, sql.ErrNoRows) {
		if _, err := s.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
			return task, fmt.Errorf("onboarding first turn: %w", err)
		}
	} else if err != nil {
		return task, err
	} else {
		// The request was queued but never scheduled (for example the
		// process stopped in between): schedule it instead of re-sending.
		if _, _, err := s.scheduleAgent(ctx, task.ID, "main"); err != nil {
			return task, fmt.Errorf("onboarding first turn: %w", err)
		}
	}
	// This call created the first Turn: it must have captured the read-only
	// configuration; stop it otherwise.
	if first, ok, err := s.onboardingFirstTurn(ctx, task.ID); err != nil {
		return task, err
	} else if ok && !onboardingSnapshotReadOnly(ctx, s, first.RuntimeConfigSnapshotID) {
		_ = s.InterruptTurn(context.WithoutCancel(ctx), first.ID)
		return task, ErrOnboardingPermissions
	}
	if current, err := s.store.Task(ctx, task.ID); err == nil {
		task = current
	}
	return task, nil
}

func onboardingSnapshotReadOnly(ctx context.Context, s *Service, snapshotID string) bool {
	snapshot, err := s.store.RuntimeSnapshot(ctx, snapshotID)
	if err != nil {
		return false
	}
	var permissions map[string]string
	return json.Unmarshal([]byte(snapshot.PermissionsJSON), &permissions) == nil &&
		permissions["filesystem"] == "read-only" && permissions["approval"] == "never"
}

// checkOnboardingTask is the setup Task's read-only rule, shared by the
// guide's GET and its create/retry POST so both agree on whether the Task is
// still the setup Task. Once the first Turn exists only that Turn counts (it
// must have run read-only; started is true). Later Turns and later Agent
// config edits are the owner's ordinary work. Before it, the Task and its
// main Agent must still hold the read-only configuration.
func (s *Service) checkOnboardingTask(ctx context.Context, task domain.Task) (started bool, err error) {
	first, ok, err := s.onboardingFirstTurn(ctx, task.ID)
	if err != nil {
		return false, err
	}
	if ok {
		if !onboardingSnapshotReadOnly(ctx, s, first.RuntimeConfigSnapshotID) {
			return true, ErrOnboardingPermissions
		}
		return true, nil
	}
	return false, s.verifyOnboardingTask(ctx, task)
}

// onboardingFirstTurn is the Task's earliest Turn, the one the setup guide
// started.
func (s *Service) onboardingFirstTurn(ctx context.Context, taskID string) (domain.Turn, bool, error) {
	first, err := s.store.FirstTurn(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Turn{}, false, nil
	}
	if err != nil {
		return domain.Turn{}, false, err
	}
	return first, true, nil
}

func (s *Service) verifyOnboardingTask(ctx context.Context, task domain.Task) error {
	if task.Isolation != "inplace" || task.CollaborationMode != "single" || task.MaxAgents != 1 {
		return ErrOnboardingPermissions
	}
	agent, err := s.store.TaskAgent(ctx, task.ID, "main")
	if err != nil {
		return err
	}
	if _, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID); err != nil {
		return err
	}
	if !onboardingSnapshotReadOnly(ctx, s, agent.RuntimeConfigSnapshotID) {
		return ErrOnboardingPermissions
	}
	return nil
}

// OnboardingPetInput wakes the pet with one runtime choice. Name and
// personality are optional preferences written into an untouched identity
// template before the first Turn, so the pet's self-introduction uses them.
// OnboardingPetInput mirrors the guide's model selection, the same fields
// OnboardingTaskInput takes. Backend and AccountMode are part of the payload
// the guide sends for every source; the handler decodes with unknown fields
// disallowed, so they must be declared here even though the pet runtime only
// uses them to check the selection is consistent.
type OnboardingPetInput struct {
	Backend         string `json:"backend"`
	ModelSource     string `json:"model_source"`
	ModelID         string `json:"model_id"`
	WireModel       string `json:"wire_model"`
	AccountMode     string `json:"account_mode"`
	CodexAccountID  string `json:"codex_account_id"`
	ClaudeAccountID string `json:"claude_account_id"`
	AgyAccountID    string `json:"agy_account_id"`
	Name            string `json:"name"`
	Personality     string `json:"personality"`
	// Settings is the rest of the pet settings page's draft (look, actions,
	// quiet hours, permissions…). It is saved together with enabling the pet,
	// in the same step, so the page never has to save a disabled draft first:
	// that would switch off a pet another tab just woke and cancel its
	// pending wake. nil keeps every stored setting (the setup guide).
	Settings *PetSettingsInput `json:"settings,omitempty"`
	// RetryIntro asks the pet again for its self-introduction after the one
	// for IntroTurnID failed or came back empty. Nothing else changes; a
	// request whose introduction is pending, done, or already retried gets
	// the current state back.
	RetryIntro  bool   `json:"retry_intro,omitempty"`
	IntroTurnID string `json:"intro_turn_id,omitempty"`
}

// ActivateOnboardingPet wakes the pet for the first time, once: it enables
// the pet with the chosen model (and the page's draft when given) and starts
// the self-introduction. A pet that is already awake is returned as it is,
// with AlreadyAwake set and nothing saved, so a late or repeated activation
// (an old tab, a double submit) never overrides the wake in effect.
func (s *Service) ActivateOnboardingPet(ctx context.Context, input OnboardingPetInput) (OnboardingPet, error) {
	// Check, seed, save and roll back as one unit: two overlapping
	// activations (two tabs, a double submit) would otherwise both see a
	// sleeping pet, and the failing one's rollback would put the template
	// back over the winner's identity.
	s.onboardingPetMu.Lock()
	defer s.onboardingPetMu.Unlock()
	if _, err := s.ensurePetWorkspace(ctx); err != nil {
		return OnboardingPet{}, err
	}
	assistant, err := s.store.EnsureOwnerAssistant(ctx, s.now().UTC())
	if err != nil {
		return OnboardingPet{}, err
	}
	if input.RetryIntro {
		return s.retryOnboardingPetIntroLocked(ctx, assistant, strings.TrimSpace(input.IntroTurnID))
	}
	if current := s.onboardingPet(ctx); current.Activated {
		current.AlreadyAwake = true
		return current, nil
	}
	source, ok := domain.NormalizeModelSource(input.ModelSource)
	if !ok {
		return OnboardingPet{}, ErrOnboardingModel
	}
	input, err = s.onboardingPetSelection(ctx, source, input)
	if err != nil {
		return OnboardingPet{}, err
	}
	// A host-login runtime is checked against the pet workspace's saved probe;
	// refresh it when it predates a CLI installed after AHA started.
	runtimeWorkspaceID := emptyAs(strings.TrimSpace(assistant.PetWorkspaceID), petWorkspaceID)
	if input.Settings != nil && strings.TrimSpace(input.Settings.WorkspaceID) != "" {
		runtimeWorkspaceID = strings.TrimSpace(input.Settings.WorkspaceID)
	}
	if source == domain.ModelSourceAgyNative || source == domain.ModelSourceClaudeNative || source == domain.ModelSourceOfficial {
		if workspace, err := s.store.Workspace(ctx, runtimeWorkspaceID); err == nil && onboardingLocalWorkspace(workspace) {
			backend := map[string]string{domain.ModelSourceAgyNative: "agy", domain.ModelSourceClaudeNative: "claude", domain.ModelSourceOfficial: "codex"}[source]
			if probe, _ := workspace.Capabilities[backend].(map[string]any); probe["status"] != "ready" && s.onboardingCLIFound(backend) {
				s.redetectOnboardingWorkspace(ctx, workspace)
			}
		}
	}
	claudeAccountID, agyAccountID := strings.TrimSpace(input.ClaudeAccountID), strings.TrimSpace(input.AgyAccountID)
	settings := PetSettingsInput{
		Actions: assistant.PetActions, IdleMinutes: assistant.PetIdleMinutes,
		QuietStart: assistant.PetQuietStart, QuietEnd: assistant.PetQuietEnd, HourlyLimit: assistant.PetHourlyLimit,
	}
	if input.Settings != nil {
		settings = *input.Settings
	}
	// The model choice and enabling always come from the activation itself.
	settings.Enabled, settings.WorkspaceID = true, runtimeWorkspaceID
	settings.BrainModelID, settings.ChatModelID = "", ""
	settings.PetModelSource, settings.PetModelID, settings.PetWireModel = source, strings.TrimSpace(input.ModelID), strings.TrimSpace(input.WireModel)
	settings.PetCodexAccountID = strings.TrimSpace(input.CodexAccountID)
	settings.PetClaudeAccountID, settings.PetAgyAccountID = &claudeAccountID, &agyAccountID
	if settings.QuietEnabled == nil {
		quiet := assistant.PetQuietEnabled
		settings.QuietEnabled = &quiet
	}
	if len(settings.Actions) == 0 {
		settings.Actions = []string{"walk", "jump", "happy", "angry"}
	}
	if settings.PetModelSource == "" && settings.PetModelID == "" {
		return OnboardingPet{}, ErrOnboardingModel
	}
	restoreIdentity, err := s.seedOnboardingPetIdentity(ctx, input.Name, input.Personality)
	if err != nil {
		return OnboardingPet{}, err
	}
	if s.onboardingPetSeededHook != nil {
		s.onboardingPetSeededHook()
	}
	if _, err := s.updateOwnerPetSettingsLocked(ctx, settings); err != nil {
		// A rejected model must not leave the name behind: identity.md would
		// no longer be the template and a retry with another name would be
		// ignored.
		if restoreIdentity != nil {
			restoreIdentity()
		}
		return OnboardingPet{}, fmt.Errorf("%w: %v", ErrOnboardingPet, err)
	}
	// The settings save ends by reading the assistant, which starts the
	// pet Task and queues the introduction: still under the lock, so an
	// overlapping activation already finds the pet awake.
	return s.onboardingPet(ctx), nil
}

// retryOnboardingPetIntroLocked asks for the self-introduction again, only
// when the one for turnID failed or came back empty. It never changes a
// setting, and a pending or done introduction, or one already retried by
// another tab, is returned as it is. Requires onboardingPetMu.
func (s *Service) retryOnboardingPetIntroLocked(ctx context.Context, assistant domain.OwnerAssistant, turnID string) (OnboardingPet, error) {
	pet := s.onboardingPet(ctx)
	if !assistant.PetEnabled || pet.TaskID == "" {
		return OnboardingPet{}, fmt.Errorf("%w: pet is not awake", ErrOnboardingPet)
	}
	if pet.IntroStatus != "failed" || pet.IntroTurnID != turnID {
		return pet, nil
	}
	// Reopens a finished or failed pet Task the way any later wake does.
	if _, err := s.ensureOwnerPetTask(ctx, &assistant); err != nil {
		return OnboardingPet{}, fmt.Errorf("%w: %v", ErrOnboardingPet, err)
	}
	s.petTaskMu.Lock()
	enabled := false
	if current, err := s.store.OwnerAssistant(ctx, assistant.ID); err == nil {
		enabled = current.PetEnabled
	}
	var err error
	if enabled {
		_, err = s.enqueuePetWake(ctx, pet.TaskID, petTaskIntro, domain.PetWake{Kind: domain.PetWakeAutonomous})
	}
	s.petTaskMu.Unlock()
	if !enabled {
		return OnboardingPet{}, fmt.Errorf("%w: pet is not awake", ErrOnboardingPet)
	}
	if err != nil {
		return OnboardingPet{}, fmt.Errorf("%w: %v", ErrOnboardingPet, err)
	}
	return s.onboardingPet(ctx), nil
}

// onboardingPetSelection checks the backend and account mode the guide sends
// alongside the model. Both are optional: older callers never sent them and
// keep the old behavior. When sent:
//   - backend must be the backend the source runs on: codex for official,
//     claude for claude_native, agy for agy_native, and the stored model's
//     backend for a Provider model;
//   - account_mode must be one the pet runtime supports for the source. The
//     pet runs official Codex only on a managed account, so "workspace" is
//     refused there (it used to pick a managed account silently); Claude and
//     agy take "workspace" (the runtime host's login, any account ID that
//     came along is dropped) or "managed" (the matching account ID must be
//     given, never a quiet fallback to the host login); a Provider model has
//     no account, so only "" fits.
func (s *Service) onboardingPetSelection(ctx context.Context, source string, input OnboardingPetInput) (OnboardingPetInput, error) {
	input.Backend = strings.TrimSpace(input.Backend)
	input.AccountMode = strings.TrimSpace(input.AccountMode)
	switch input.AccountMode {
	case "", domain.AccountModeWorkspace, domain.AccountModeManaged:
	default:
		return input, ErrOnboardingModel
	}
	var model *domain.Model
	if modelID := strings.TrimSpace(input.ModelID); modelID != "" && (source == "" || source == domain.ModelSourceProvider) {
		if found, err := s.store.Model(ctx, modelID); err == nil {
			model = &found
			if source == "" {
				source = emptyAs(strings.TrimSpace(found.Source), domain.ModelSourceProvider)
			}
		}
	}
	if input.Backend != "" {
		want := map[string]string{domain.ModelSourceOfficial: "codex", domain.ModelSourceClaudeNative: "claude", domain.ModelSourceAgyNative: "agy"}[source]
		if want == "" && model != nil {
			want = strings.TrimSpace(model.Backend)
		}
		if want != "" && input.Backend != want {
			return input, ErrOnboardingModel
		}
	}
	if input.AccountMode == "" {
		return input, nil
	}
	account := map[string]string{
		domain.ModelSourceOfficial:     strings.TrimSpace(input.CodexAccountID),
		domain.ModelSourceClaudeNative: strings.TrimSpace(input.ClaudeAccountID),
		domain.ModelSourceAgyNative:    strings.TrimSpace(input.AgyAccountID),
	}
	managedID, accountSource := account[source]
	switch {
	case !accountSource:
		// Provider (or an unknown model): no account mode applies.
		return input, ErrOnboardingModel
	case input.AccountMode == domain.AccountModeManaged && managedID == "":
		return input, ErrOnboardingModel
	case input.AccountMode == domain.AccountModeWorkspace && source == domain.ModelSourceOfficial:
		return input, ErrOnboardingModel
	case input.AccountMode == domain.AccountModeWorkspace:
		input.CodexAccountID, input.ClaudeAccountID, input.AgyAccountID = "", "", ""
	}
	return input, nil
}

// seedOnboardingPetIdentity writes the owner's naming and personality
// preference into identity.md only while it is still the empty template; a
// pet that already introduced itself keeps its own identity. The returned
// function puts the template back when the activation fails afterwards.
func (s *Service) seedOnboardingPetIdentity(ctx context.Context, name, personality string) (func(), error) {
	name, personality = strings.TrimSpace(name), strings.TrimSpace(personality)
	if name == "" && personality == "" {
		return nil, nil
	}
	if len([]rune(name)) > 40 || len([]rune(personality)) > 200 || strings.ContainsAny(name+personality, "\r\n") {
		return nil, fmt.Errorf("%w: name or personality too long", ErrOnboardingPet)
	}
	if err := s.ensurePetWorkspaceFiles(ctx); err != nil {
		return nil, err
	}
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	if root == "" {
		return nil, nil
	}
	directory := filepath.Join(root, "core")
	target := filepath.Join(root, filepath.FromSlash(petCoreIdentityPath))
	contentIs := func(want string) func() (bool, error) {
		return func() (bool, error) {
			current, err := os.ReadFile(target)
			return err == nil && string(current) == want, nil
		}
	}
	// The workbench file lock serializes this with owner edits from the pet
	// workbench; the content checks right before each rename make both the
	// seed and its rollback compare-and-swap writes.
	s.petWorkbenchFilesMu.Lock()
	defer s.petWorkbenchFilesMu.Unlock()
	content, err := os.ReadFile(target)
	if err != nil {
		return nil, nil
	}
	var seeded string
	switch string(content) {
	case petCoreIdentitySeed:
		seeded = "# 身份\n\n- 名字：" + name + "\n- 形象：\n- 性格：" + personality + "\n- 习惯：\n"
	case petCoreIdentitySeedEnglish:
		seeded = "# Identity\n\n- Name: " + name + "\n- Appearance:\n- Personality: " + personality + "\n- Habits:\n"
	default:
		return nil, nil
	}
	if err := replacePetWorkbenchFile(directory, "identity.md", seeded, contentIs(string(content))); err != nil {
		return nil, err
	}
	return func() {
		// Put the template back only if identity.md still holds exactly what
		// this activation wrote; a newer edit (workbench save, the pet) wins.
		s.petWorkbenchFilesMu.Lock()
		defer s.petWorkbenchFilesMu.Unlock()
		_ = replacePetWorkbenchFile(directory, "identity.md", string(content), contentIs(seeded))
	}, nil
}
