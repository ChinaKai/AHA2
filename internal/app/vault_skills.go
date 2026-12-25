package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
)

// Vault skills are file packages, not rows in the legacy skills table. A
// preference row remembers the owner's auto-attach choice; task selection and
// resolution read only vault packages through Reader.SkillFiles. Legacy ids
// from historical tasks are unavailable, never aliased or read from the table.

var (
	// ErrVaultSkillNotFound reports a key that the current vault does not
	// expose. Disabling a stale preference is still allowed.
	ErrVaultSkillNotFound = errors.New("knowledge vault skill not found")
	// ErrVaultSkillNotAutoAttachable covers archive skills; auto-attach only
	// makes sense for global and project libraries.
	ErrVaultSkillNotAutoAttachable = errors.New("knowledge vault skill cannot auto-attach")
	// ErrVaultGlobalConfirmationRequired enforces the owner rule that a global
	// vault skill may only auto-enable after an explicit second confirmation.
	ErrVaultGlobalConfirmationRequired = errors.New("global knowledge vault skill requires confirmation")
)

// VaultSkillView is the API shape for one vault skill plus its preference and
// the reason auto-attach would or would not take effect in a given project.
type VaultSkillView struct {
	Key       string `json:"key"`
	ID        string `json:"id"`
	Slug      string `json:"slug"`
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	ProjectID string `json:"project_id,omitempty"`
	Library   string `json:"library"`
	// ProjectName is the authoritative AHA2 project name for project and
	// archive skills. Global skills leave it empty so the UI keeps "全局".
	ProjectName         string   `json:"project_name,omitempty"`
	Description         string   `json:"description,omitempty"`
	Version             int      `json:"version"`
	Status              string   `json:"status"`
	Enabled             bool     `json:"enabled"`
	FileCount           int      `json:"file_count"`
	Files               []string `json:"files,omitempty"`
	RelativePath        string   `json:"relative_path"`
	AbsolutePath        string   `json:"absolute_path"`
	OpenPath            string   `json:"open_path"`
	Source              string   `json:"source"`
	AutoAttach          bool     `json:"auto_attach"`
	AutoAttachEffective bool     `json:"auto_attach_effective"`
	AutoAttachConfirmed bool     `json:"auto_attach_confirmed"`
	CanUpdate           bool     `json:"can_update"`
	ProjectBound        bool     `json:"project_bound"`
	UnavailableReason   string   `json:"unavailable_reason,omitempty"`
}

// VaultSkillCatalog is the read model for the vault Skills tab and the task
// picker. BoundProjectIDs lets the Web decide whether a project may inherit
// global vault skills without a second round trip.
type VaultSkillCatalog struct {
	RuntimeRead     bool             `json:"runtime_read"`
	IndexReady      bool             `json:"index_ready"`
	BoundProjectIDs []string         `json:"bound_project_ids"`
	Skills          []VaultSkillView `json:"skills"`
}

func (s *Service) vaultSkillPreferences(ctx context.Context) map[string]domain.VaultSkillPreference {
	result := map[string]domain.VaultSkillPreference{}
	items, err := s.store.ListVaultSkillPreferences(ctx)
	if err != nil {
		log.Printf("list knowledge vault skill preferences: %v", err)
		return result
	}
	for _, item := range items {
		result[item.SkillID] = item
	}
	return result
}

// VaultSkillCatalog lists vault skills with auto-attach state. When projectID
// is set, global skills report project_bound and the effective flag for that
// project; project skills from other projects stay out of the result. The Pet
// Task's system project is the one exception: it is the owner's system
// administrator view, so every project's skills stay visible and selectable
// instead of being hidden behind a project binding it does not own.
func (s *Service) VaultSkillCatalog(ctx context.Context, projectID string) (VaultSkillCatalog, error) {
	if s == nil || s.knowledgeVault == nil {
		return VaultSkillCatalog{}, knowledgevault.ErrDisabled
	}
	projectID = strings.TrimSpace(projectID)
	// petCatalog is scoped by the project id the caller asks about, never by a
	// Task's target project: a normal project (even a system one) must keep the
	// existing single-project visibility.
	petCatalog := projectID == petProjectID
	preferences := s.vaultSkillPreferences(ctx)
	projectNames := s.vaultProjectNames(ctx)
	result := VaultSkillCatalog{RuntimeRead: s.knowledgeVaultRuntimeRead, Skills: []VaultSkillView{}}
	err := s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		result.IndexReady = reader.IndexReady()
		manifest := reader.Manifest()
		for id := range manifest.Projects {
			result.BoundProjectIDs = append(result.BoundProjectIDs, id)
		}
		sort.Strings(result.BoundProjectIDs)
		projectBound := projectID != "" && strings.TrimSpace(manifest.Projects[projectID]) != ""
		response, err := reader.SkillsMatching(ctx, func(scope, id string) bool {
			return projectID == "" || petCatalog || scope != "project" || id == projectID
		})
		if err != nil {
			return err
		}
		for _, skill := range response.Skills {
			if projectID != "" && !petCatalog && skill.Scope == "project" && skill.ProjectID != projectID {
				continue
			}
			preference := preferences[skill.Key]
			bound := true
			if projectID != "" && !petCatalog {
				bound = projectBound
			}
			view := VaultSkillView{
				Key: skill.Key, ID: skill.ID, Slug: skill.Slug, Name: skill.Name,
				Scope: skill.Scope, ProjectID: skill.ProjectID, Library: skill.Library,
				Description: skill.Description, Version: skill.Version, Status: skill.Status,
				Enabled: skill.Enabled, FileCount: skill.FileCount, Files: skill.Files,
				RelativePath: skill.RelativePath, AbsolutePath: skill.AbsolutePath, OpenPath: skill.OpenPath,
				Source: "vault", AutoAttach: preference.AutoAttach,
				AutoAttachConfirmed: !preference.GlobalAttachConfirmedAt.IsZero(),
				CanUpdate:           skill.Scope == "global" || skill.Scope == "project",
				ProjectBound:        bound,
			}
			applyVaultSkillProjectName(&view, manifest, projectNames, skill)
			if view.CanUpdate {
				view.AutoAttachEffective = preference.AutoAttach && result.RuntimeRead && result.IndexReady && bound &&
					(skill.Scope != "global" || view.AutoAttachConfirmed)
			}
			if petCatalog {
				// The pet Task has no project vault space; a project binding must
				// not turn every project skill into "project_not_bound". Only the
				// shared runtime gates and the archive rule apply.
				view.UnavailableReason = vaultSkillUnavailableReason(result.RuntimeRead, result.IndexReady, "", true, view.CanUpdate)
			} else {
				view.UnavailableReason = vaultSkillUnavailableReason(result.RuntimeRead, result.IndexReady, projectID, bound, view.CanUpdate)
			}
			result.Skills = append(result.Skills, view)
		}
		return nil
	})
	if err != nil {
		return VaultSkillCatalog{}, err
	}
	sort.Slice(result.Skills, func(left, right int) bool {
		if result.Skills[left].Name != result.Skills[right].Name {
			return result.Skills[left].Name < result.Skills[right].Name
		}
		return result.Skills[left].Key < result.Skills[right].Key
	})
	return result, nil
}

// applyVaultSkillProjectName keeps a skill card's library label consistent with
// the library picker: the AHA2 project name first, then the vault slug, then the
// reader's own fallback. Global skills keep "全局" and no project name.
func applyVaultSkillProjectName(view *VaultSkillView, manifest knowledgevault.Manifest, names map[string]string, skill knowledgevault.SkillPackage) {
	if view.Scope == "global" {
		return
	}
	name := names[skill.ProjectID]
	if name == "" {
		slug := manifest.Projects[skill.ProjectID]
		if skill.Scope == "archive" {
			slug = manifest.Archives[skill.ProjectID]
		}
		name = strings.TrimSpace(slug)
	}
	if name == "" {
		name = skill.Library
	}
	if name != "" {
		view.ProjectName = name
		view.Library = name
	}
}

func vaultSkillUnavailableReason(runtimeRead, indexReady bool, projectID string, bound, autoAttachable bool) string {
	if !autoAttachable {
		return "archive_read_only"
	}
	if !runtimeRead {
		return "runtime_read_off"
	}
	if !indexReady {
		return "index_not_ready"
	}
	if projectID != "" && !bound {
		return "project_not_bound"
	}
	return ""
}

// SetVaultSkillAutoAttach persists only the preference. It never writes vault
// files, never creates a legacy skills row, and never touches migration/import
// metadata.
func (s *Service) SetVaultSkillAutoAttach(ctx context.Context, key string, autoAttach, confirmGlobal bool) (VaultSkillView, error) {
	if s == nil || s.knowledgeVault == nil {
		return VaultSkillView{}, knowledgevault.ErrDisabled
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return VaultSkillView{}, ErrVaultSkillNotFound
	}
	var existing domain.VaultSkillPreference
	found := false
	if items, err := s.store.ListVaultSkillPreferences(ctx); err == nil {
		for _, item := range items {
			if item.SkillID == key {
				existing, found = item, true
				break
			}
		}
	}
	var view VaultSkillView
	var resolved bool
	var indexReady bool
	projectNames := s.vaultProjectNames(ctx)
	err := s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		indexReady = reader.IndexReady()
		response, err := reader.Skills(ctx)
		if err != nil {
			return err
		}
		for _, skill := range response.Skills {
			if skill.Key != key {
				continue
			}
			if skill.Scope != "global" && skill.Scope != "project" {
				return ErrVaultSkillNotAutoAttachable
			}
			resolved = true
			view = VaultSkillView{
				Key: skill.Key, ID: skill.ID, Slug: skill.Slug, Name: skill.Name,
				Scope: skill.Scope, ProjectID: skill.ProjectID, Library: skill.Library,
				Description: skill.Description, Version: skill.Version, Status: skill.Status,
				Enabled: skill.Enabled, FileCount: skill.FileCount, Files: skill.Files,
				RelativePath: skill.RelativePath, AbsolutePath: skill.AbsolutePath, OpenPath: skill.OpenPath,
				Source: "vault", CanUpdate: true,
			}
			applyVaultSkillProjectName(&view, reader.Manifest(), projectNames, skill)
			preference := domain.VaultSkillPreference{
				SkillID: skill.Key, Scope: skill.Scope, ProjectID: skill.ProjectID,
				AutoAttach: autoAttach, UpdatedAt: s.now().UTC(),
			}
			if skill.Scope == "global" && autoAttach {
				if existing.GlobalAttachConfirmedAt.IsZero() && !confirmGlobal {
					return ErrVaultGlobalConfirmationRequired
				}
				preference.GlobalAttachConfirmedAt = existing.GlobalAttachConfirmedAt
				if preference.GlobalAttachConfirmedAt.IsZero() {
					preference.GlobalAttachConfirmedAt = s.now().UTC()
				}
			}
			if err := s.store.SetVaultSkillPreference(ctx, preference); err != nil {
				return err
			}
			view.AutoAttach = autoAttach
			view.AutoAttachConfirmed = !preference.GlobalAttachConfirmedAt.IsZero()
			view.AutoAttachEffective = autoAttach && s.knowledgeVaultRuntimeRead && indexReady &&
				(skill.Scope != "global" || view.AutoAttachConfirmed)
			view.ProjectBound = true
			view.UnavailableReason = vaultSkillUnavailableReason(s.knowledgeVaultRuntimeRead, indexReady, "", true, true)
			return nil
		}
		return nil
	})
	if err != nil {
		return VaultSkillView{}, err
	}
	if !resolved {
		if autoAttach {
			return VaultSkillView{}, ErrVaultSkillNotFound
		}
		// Disabling a stale preference is a safe cleanup: the vault package is
		// gone, so the row must not resurrect if a new package takes the key.
		if found {
			existing.AutoAttach = false
			existing.GlobalAttachConfirmedAt = time.Time{}
			existing.UpdatedAt = s.now().UTC()
			if err := s.store.SetVaultSkillPreference(ctx, existing); err != nil {
				return VaultSkillView{}, err
			}
			return VaultSkillView{Key: key, Source: "vault", CanUpdate: true}, nil
		}
		return VaultSkillView{}, ErrVaultSkillNotFound
	}
	return view, nil
}

// vaultAutoAttachSelection is the auto-attach result for a project that reads
// from the vault.
type vaultAutoAttachSelection struct {
	keys []string
}

// vaultAutoAttachSkillKeys returns the vault skills that should be pre-selected
// for a new task.
func (s *Service) vaultAutoAttachSkillKeys(ctx context.Context, projectID string) []string {
	return s.vaultAutoAttachSelection(ctx, projectID).keys
}

// vaultAutoAttachSelection resolves the vault skills that should be
// pre-selected for a new task. For normal projects it applies only when the
// vault read gate, the project's manifest binding, and the index are all ready.
// Infrastructure projects own no project space, so only global vault
// preferences apply and they are gated by the global read source. Preferences
// that can no longer be honoured are logged instead of silently disappearing.
func (s *Service) vaultAutoAttachSelection(ctx context.Context, projectID string) vaultAutoAttachSelection {
	selection := vaultAutoAttachSelection{}
	infrastructure := s.projectHasNoKnowledgeSpace(ctx, projectID)
	preferences, err := s.store.ListVaultSkillPreferences(ctx)
	if err != nil {
		log.Printf("knowledge vault auto-attach preferences for project %s: %v", projectID, err)
		return selection
	}
	applicable := make([]domain.VaultSkillPreference, 0, len(preferences))
	for _, item := range preferences {
		if !item.AutoAttach {
			continue
		}
		switch item.Scope {
		case "global":
			if !item.GlobalAttachConfirmedAt.IsZero() {
				applicable = append(applicable, item)
			}
		case "project":
			// A retained non-empty legacy space is still not a knowledge
			// source for infrastructure projects; their tasks load global
			// vault skills only (task-541).
			if !infrastructure && item.ProjectID == projectID {
				applicable = append(applicable, item)
			}
		}
	}
	if len(applicable) == 0 {
		return selection
	}
	if infrastructure {
		if !s.vaultGlobalReadEnabled() {
			log.Printf("knowledge vault auto-attach for project %s: %d global preference(s) not applied (global vault read is unavailable)", projectID, len(applicable))
			return selection
		}
	} else if !s.vaultReadEnabled(projectID) {
		log.Printf("knowledge vault auto-attach for project %s: %d preference(s) not applied (%s)", projectID, len(applicable), s.vaultReadDisabledReason(projectID))
		return selection
	}
	available := map[string]knowledgevault.SkillPackage{}
	_ = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		response, err := reader.Skills(ctx)
		if err != nil {
			return err
		}
		for _, skill := range response.Skills {
			if !skill.Enabled || skill.Status != "active" {
				continue
			}
			if skill.Scope == "global" || (!infrastructure && skill.Scope == "project" && skill.ProjectID == projectID) {
				available[skill.Key] = skill
			}
		}
		return nil
	})
	// A global and a project library can carry the same slug. Selecting both
	// would put two identically named skills into the task prompt, so keep the
	// more specific project copy and preserve the first-seen order.
	bySlug := map[string]string{}
	order := make([]string, 0, len(applicable))
	for _, item := range applicable {
		skill, ok := available[item.SkillID]
		if !ok {
			log.Printf("knowledge vault auto-attach: skill %s no longer exists in the vault; skipped for project %s", item.SkillID, projectID)
			continue
		}
		slug := strings.TrimSpace(skill.Slug)
		if slug == "" {
			slug = skill.Key
		}
		current, seen := bySlug[slug]
		if !seen {
			order = append(order, slug)
			bySlug[slug] = item.SkillID
			continue
		}
		if skill.Scope == "project" && available[current].Scope != "project" {
			bySlug[slug] = item.SkillID
			continue
		}
		log.Printf("knowledge vault auto-attach: skill %s shares slug %q with %s; skipped for project %s", item.SkillID, slug, current, projectID)
	}
	selection.keys = make([]string, 0, len(order))
	for _, slug := range order {
		selection.keys = append(selection.keys, bySlug[slug])
	}
	return selection
}

func (s *Service) vaultReadDisabledReason(projectID string) string {
	if s == nil || s.knowledgeVault == nil {
		return "knowledge vault is not configured"
	}
	if !s.knowledgeVaultRuntimeRead {
		return "vault runtime read is off"
	}
	if !knowledgeVaultReadAllowed(projectID) {
		return "project is excluded by the read rollback allowlist"
	}
	reason := "project is not bound in the vault manifest or the index is not ready"
	_ = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		if reader.IndexReady() && strings.TrimSpace(reader.Manifest().Projects[projectID]) != "" {
			reason = "vault reader is unavailable"
		}
		return nil
	})
	return reason
}

// vaultTaskSkills materializes explicitly selected vault skill ids. It reuses
// Reader.SkillFiles, so the prompt sees the same package files as a migrated
// legacy skill and there is no second reader.
func (s *Service) vaultTaskSkills(ctx context.Context, projectID string, ids []string) []domain.Skill {
	if len(ids) == 0 {
		return nil
	}
	if s.projectHasNoKnowledgeSpace(ctx, projectID) {
		// Channel hosts and the pet's system project have no project vault
		// space by design (task-535 removed the generated ones). Global vault
		// skills still apply, but a stale project-scoped selection must not
		// repeat the unbound-project warning on every Turn.
		return s.vaultInfrastructureTaskSkills(ctx, projectID, ids)
	}
	if !s.vaultReadEnabled(projectID) {
		log.Printf("knowledge vault task skills for project %s: %d selected skill(s) unavailable (%s)", projectID, len(ids), s.vaultReadDisabledReason(projectID))
		return nil
	}
	wanted := map[string]bool{}
	for _, id := range ids {
		wanted[id] = true
	}
	result := make([]domain.Skill, 0, len(ids))
	_ = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		response, err := reader.Skills(ctx)
		if err != nil {
			return err
		}
		for _, skill := range response.Skills {
			if !wanted[skill.Key] || !skill.Enabled || skill.Status != "active" {
				continue
			}
			if skill.Scope != "global" && !(skill.Scope == "project" && skill.ProjectID == projectID) {
				log.Printf("knowledge vault task skill %s does not apply to project %s; skipped", skill.Key, projectID)
				continue
			}
			files, err := reader.SkillFiles(skill.RelativePath)
			if err != nil {
				log.Printf("knowledge vault task skill %s package at %s is unreadable; skipped: %v", skill.Key, skill.RelativePath, err)
				continue
			}
			packageFiles := make([]domain.SkillFile, 0, len(files))
			names := make([]string, 0, len(files))
			for _, file := range files {
				packageFiles = append(packageFiles, domain.SkillFile{Path: file.Path, Content: file.Content})
				names = append(names, file.Path)
			}
			result = append(result, domain.Skill{
				ID: skill.Key, PackageSlug: skill.Slug, Scope: skill.Scope, ProjectID: skill.ProjectID,
				Name: skill.Name, Description: skill.Description, Instructions: skill.Instructions,
				Version: skill.Version, Status: skill.Status, Enabled: skill.Enabled,
				SourcePath: filepath.Join(reader.Config().VaultPath, filepath.FromSlash(skill.RelativePath)),
				Files:      names, PackageFiles: packageFiles,
			})
		}
		return nil
	})
	if len(result) != len(ids) {
		seen := map[string]bool{}
		for _, item := range result {
			seen[item.ID] = true
		}
		for _, id := range ids {
			if !seen[id] {
				log.Printf("knowledge vault task skill %s for project %s was not loaded; task continues with the remaining skills", id, projectID)
			}
		}
	}
	return result
}

// vaultInfrastructureTaskSkills loads the selected vault skills that can apply
// to an infrastructure project. Only global vault skills can: project and
// archive packages need the project space these projects do not own. Anything
// that cannot load is reported once per project and selection instead of on
// every Turn, because "no project space" is the designed state, not an error.
func (s *Service) vaultInfrastructureTaskSkills(ctx context.Context, projectID string, ids []string) []domain.Skill {
	if !s.vaultGlobalReadEnabled() {
		s.warnVaultTaskSkillsOnce(projectID, ids, fmt.Sprintf("%d selected skill(s) unavailable because the global vault read is unavailable; task continues with the remaining skills", len(ids)))
		return nil
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	result := make([]domain.Skill, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	_ = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		response, err := reader.Skills(ctx)
		if err != nil {
			return err
		}
		for _, skill := range response.Skills {
			if !wanted[skill.Key] || seen[skill.Key] || !skill.Enabled || skill.Status != "active" {
				continue
			}
			// Project and archive skills require a project vault space that
			// infrastructure projects do not own; a stale selection is skipped
			// below and reported once.
			if skill.Scope != "global" {
				continue
			}
			files, err := reader.SkillFiles(skill.RelativePath)
			if err != nil {
				continue
			}
			packageFiles := make([]domain.SkillFile, 0, len(files))
			names := make([]string, 0, len(files))
			for _, file := range files {
				packageFiles = append(packageFiles, domain.SkillFile{Path: file.Path, Content: file.Content})
				names = append(names, file.Path)
			}
			result = append(result, domain.Skill{
				ID: skill.Key, PackageSlug: skill.Slug, Scope: skill.Scope, ProjectID: skill.ProjectID,
				Name: skill.Name, Description: skill.Description, Instructions: skill.Instructions,
				Version: skill.Version, Status: skill.Status, Enabled: skill.Enabled,
				SourcePath: filepath.Join(reader.Config().VaultPath, filepath.FromSlash(skill.RelativePath)),
				Files:      names, PackageFiles: packageFiles,
			})
			seen[skill.Key] = true
		}
		return nil
	})
	missing := make([]string, 0)
	seenMissing := map[string]bool{}
	for _, id := range ids {
		if !seen[id] && !seenMissing[id] {
			seenMissing[id] = true
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		s.warnVaultTaskSkillsOnce(projectID, missing, fmt.Sprintf("%d selected skill(s) cannot load for this infrastructure project: it has no project vault space, so only available global vault skills apply (%s); task continues with the remaining skills", len(missing), strings.Join(missing, ", ")))
	}
	return result
}

// warnVaultTaskSkillsOnce logs an expected-state vault skill diagnostic at most
// once per project, selection and reason. Infrastructure Task turns run
// repeatedly, so the same unavailable selection must not flood the log.
func (s *Service) warnVaultTaskSkillsOnce(projectID string, ids []string, message string) {
	if s == nil {
		return
	}
	keyIDs := append([]string(nil), ids...)
	sort.Strings(keyIDs)
	key := strings.TrimSpace(projectID) + "\x00" + strings.Join(keyIDs, "\x00") + "\x00" + message
	if _, loaded := s.vaultSkillWarnOnce.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	log.Printf("knowledge vault task skills for project %s: %s", projectID, message)
}

// vaultSkillReadEnabled reports whether one vault package may be read right
// now. Global packages use the global read gate; project packages must also
// pass their own project's read gate, so disabling project reads cannot be
// bypassed through the pet Task's administrator view.
func (s *Service) vaultSkillReadEnabled(skill knowledgevault.SkillPackage) bool {
	switch strings.TrimSpace(skill.Scope) {
	case "global":
		return s.vaultGlobalReadEnabled()
	case "project":
		return s.vaultReadEnabled(skill.ProjectID)
	default:
		return false
	}
}

// vaultSkillExistsForPet validates one selected vault id for the Pet Task. The
// pet is the owner's system administrator, so global skills and project skills
// from any project are selectable. Each package still has to pass its own read
// gate: a project whose vault read is disabled stays unavailable. Archives stay
// read-only, and an unknown or disabled package is rejected instead of being
// silently dropped from the selection.
func (s *Service) vaultSkillExistsForPet(ctx context.Context, id string) bool {
	if s == nil || s.knowledgeVault == nil {
		return false
	}
	var skills []knowledgevault.SkillPackage
	_ = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		response, err := reader.Skills(ctx)
		if err != nil {
			return err
		}
		skills = response.Skills
		return nil
	})
	for _, skill := range skills {
		if skill.Key != id {
			continue
		}
		if !skill.Enabled || skill.Status != "active" {
			return false
		}
		if skill.Scope != "global" && skill.Scope != "project" {
			return false
		}
		// The gate lookup opens the reader itself, so it must run outside the
		// WithReader callback above.
		return s.vaultSkillReadEnabled(skill)
	}
	return false
}

// vaultPetTaskSkills loads the Pet Task's explicit selection. Unlike a normal
// infrastructure Task it may reference another project's package, because the
// owner gave the pet the system administrator view. Only enabled/active global
// and project packages that pass their own read gate load; unavailable
// selections are reported once per selection instead of on every Turn.
func (s *Service) vaultPetTaskSkills(ctx context.Context, ids []string) []domain.Skill {
	if len(ids) == 0 {
		return nil
	}
	if s == nil || s.knowledgeVault == nil {
		s.warnVaultTaskSkillsOnce(petProjectID, ids, fmt.Sprintf("%d selected skill(s) unavailable because the knowledge vault is not configured; task continues with the remaining skills", len(ids)))
		return nil
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	available := make([]knowledgevault.SkillPackage, 0, len(ids))
	seenCatalog := make(map[string]bool, len(ids))
	_ = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		response, err := reader.Skills(ctx)
		if err != nil {
			return err
		}
		for _, skill := range response.Skills {
			if !wanted[skill.Key] || seenCatalog[skill.Key] || !skill.Enabled || skill.Status != "active" {
				continue
			}
			if skill.Scope != "global" && skill.Scope != "project" {
				continue
			}
			available = append(available, skill)
			seenCatalog[skill.Key] = true
		}
		return nil
	})
	// Read gates are resolved outside WithReader: vaultReadEnabled opens the
	// reader itself, and a project whose reads are turned off must not be
	// reachable through the pet's cross-project selection.
	eligible := make([]knowledgevault.SkillPackage, 0, len(available))
	readGated := make([]string, 0)
	for _, skill := range available {
		if !s.vaultSkillReadEnabled(skill) {
			readGated = append(readGated, skill.Key)
			continue
		}
		eligible = append(eligible, skill)
	}
	result := make([]domain.Skill, 0, len(eligible))
	seen := make(map[string]bool, len(eligible))
	if len(eligible) > 0 {
		_ = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
			for _, skill := range eligible {
				files, err := reader.SkillFiles(skill.RelativePath)
				if err != nil {
					log.Printf("knowledge vault pet task skill %s package at %s is unreadable; skipped: %v", skill.Key, skill.RelativePath, err)
					continue
				}
				packageFiles := make([]domain.SkillFile, 0, len(files))
				names := make([]string, 0, len(files))
				for _, file := range files {
					packageFiles = append(packageFiles, domain.SkillFile{Path: file.Path, Content: file.Content})
					names = append(names, file.Path)
				}
				result = append(result, domain.Skill{
					ID: skill.Key, PackageSlug: skill.Slug, Scope: skill.Scope, ProjectID: skill.ProjectID,
					Name: skill.Name, Description: skill.Description, Instructions: skill.Instructions,
					Version: skill.Version, Status: skill.Status, Enabled: skill.Enabled,
					SourcePath: filepath.Join(reader.Config().VaultPath, filepath.FromSlash(skill.RelativePath)),
					Files:      names, PackageFiles: packageFiles,
				})
				seen[skill.Key] = true
			}
			return nil
		})
	}
	missing := make([]string, 0)
	seenMissing := map[string]bool{}
	for _, id := range ids {
		if !seen[id] && !seenMissing[id] {
			seenMissing[id] = true
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		message := fmt.Sprintf("%d selected skill(s) cannot load: only enabled global or project vault skills apply (%s); task continues with the remaining skills", len(missing), strings.Join(missing, ", "))
		if len(readGated) > 0 {
			sort.Strings(readGated)
			message = fmt.Sprintf("%d selected skill(s) cannot load because the project vault read is disabled or not bound (%s); task continues with the remaining skills", len(readGated), strings.Join(readGated, ", "))
		}
		s.warnVaultTaskSkillsOnce(petProjectID, missing, message)
	}
	return result
}

// vaultSkillExistsInProject validates one selected vault id for task updates.
func (s *Service) vaultSkillExistsInProject(ctx context.Context, projectID, id string) bool {
	infrastructure := s.projectHasNoKnowledgeSpace(ctx, projectID)
	projectRead := s.vaultReadEnabled(projectID)
	globalRead := s.vaultGlobalReadEnabled()
	if infrastructure {
		// Infrastructure projects have no project space, so only global vault
		// skills are valid. This keeps a pet Task's global skill selection
		// editable even though project_pet is never bound in the manifest.
		if !globalRead {
			return false
		}
	} else if !projectRead {
		return false
	}
	found := false
	_ = s.knowledgeVault.WithReader(func(reader *knowledgevault.Reader) error {
		response, err := reader.Skills(ctx)
		if err != nil {
			return err
		}
		for _, skill := range response.Skills {
			if skill.Key != id {
				continue
			}
			if !skill.Enabled || skill.Status != "active" {
				break
			}
			switch {
			case skill.Scope == "global":
				found = true
			case skill.Scope == "project" && skill.ProjectID == projectID:
				// A retained non-empty legacy space (task-535 keeps it and its
				// manifest mapping) must not make project scope valid again:
				// runtime task skills for infrastructure projects are global
				// only, so saving a project skill must be rejected here too.
				found = !infrastructure && projectRead
			}
			break
		}
		return nil
	})
	return found
}
