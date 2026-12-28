package codexaccount

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

// Read identity from a new official app-server over stdio. The status exit
// code alone cannot distinguish ChatGPT accounts or API-key authentication.
func hostChatGPTEmail(ctx context.Context, binary, dir, profile string) (string, string, bool) {
	env := workspace.HostLoginEnvironment()
	if profile != "" {
		env["CODEX_HOME"] = profile
	}
	signedOut := false
	input := make(chan string, 2)
	input <- `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"aha2","version":"1"}}}` + "\n"
	next := 1
	var email, workspaceID string
	result, err := (workspace.LocalRunner{}).Run(ctx, workspace.Command{
		Executable: binary, Args: []string{"app-server"}, Dir: dir, Env: env,
		Input: input, Timeout: 12 * time.Second, HiddenConsole: true, KillTree: true, OutputLimit: 1024, StdoutLineLimit: 128 << 10,
	}, func(line string) {
		var reply struct {
			ID     int             `json:"id"`
			Error  json.RawMessage `json:"error"`
			Result struct {
				Account json.RawMessage `json:"account"`
			} `json:"result"`
		}
		if next == 0 || json.Unmarshal([]byte(line), &reply) != nil || reply.ID != next {
			return
		}
		if len(reply.Error) == 0 && next == 1 {
			next = 2
			input <- `{"method":"initialized"}` + "\n"
			input <- `{"id":2,"method":"account/read","params":{"refreshToken":false}}` + "\n"
			return
		}
		if len(reply.Error) == 0 && next == 2 {
			var account struct{ Type, Email, ChatgptAccountID, WorkspaceID, AccountID string }
			signedOut = string(reply.Result.Account) == "null"
			if json.Unmarshal(reply.Result.Account, &account) == nil && account.Type == "chatgpt" {
				email = strings.TrimSpace(account.Email)
				for _, id := range []string{account.ChatgptAccountID, account.WorkspaceID, account.AccountID} {
					if id == "" {
						continue
					}
					if workspaceID != "" && id != workspaceID {
						email = ""
						break
					}
					workspaceID = id
				}
			}
		}
		next = 0
		close(input)
	})
	if err != nil || result.ExitCode != 0 || ctx.Err() != nil {
		return "", "", false
	}
	return email, workspaceID, signedOut
}

func (m *Manager) CheckHostLogin(ctx context.Context, id, email, accountID string, authorize bool) error {
	release, err := m.BeginHostLogin()
	if err != nil {
		return err
	}
	defer release()
	lock := m.accountMutex(id)
	if !lock.TryLock() {
		return workspace.ErrHostLoginBusy
	}
	defer lock.Unlock()
	target, err := m.store.CodexAccount(ctx, id)
	if err != nil || target.Email != email || target.AccountID != accountID {
		return workspace.ErrHostLoginTarget
	}
	if email == "" || accountID == "" {
		return workspace.ErrHostLoginUnknown
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return workspace.ErrHostLoginUnavailable
	}
	binary, err := m.hostBinary()
	if err != nil {
		return err
	}
	if authorize {
		if err := workspace.RunHostLogin(ctx, workspace.LocalRunner{}, binary, dir, false); err != nil {
			return err
		}
	}
	actual, workspaceID, _ := hostChatGPTEmail(ctx, binary, dir, "")
	if actual == "" {
		return workspace.ErrHostLoginUnknown
	}
	if !strings.EqualFold(email, actual) || (workspaceID != "" && workspaceID != accountID) {
		return workspace.ErrHostLoginMismatch
	}
	// Different ChatGPT workspaces can share one email. A file-backed
	// login must also prove the selected account ID after authorization.
	items, err := m.List(ctx)
	if err != nil || LocalAccountID(items) != id {
		return workspace.ErrHostLoginUnknown
	}
	return ctx.Err()
}

func (m *Manager) hostBinary() (string, error) {
	binary := strings.TrimSpace(m.codexBinary)
	if binary == "" {
		binary = "codex"
	}
	binary, err := workspace.LookPathLive(binary)
	if err != nil {
		return "", workspace.ErrHostLoginUnavailable
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return "", workspace.ErrHostLoginUnavailable
	}
	return binary, nil
}

func (m *Manager) SwitchHostProfile(ctx context.Context, r workspace.ProfileRequest, selection workspace.ProfileSelection) (workspace.ProfilePreview, error) {
	var empty workspace.ProfilePreview
	release, err := m.BeginHostLogin()
	if err != nil {
		return empty, err
	}
	defer release()
	lock := m.accountMutex(r.ID)
	if !lock.TryLock() {
		return empty, workspace.ErrHostLoginBusy
	}
	defer lock.Unlock()
	home, err := os.UserHomeDir()
	if err != nil {
		return empty, workspace.ErrHostLoginUnavailable
	}
	binary, err := m.hostBinary()
	if err != nil {
		return empty, err
	}
	profiles := workspace.HostProfiles{Home: home, Provider: "codex", Selection: selection}
	profiles.Validate = func(ctx context.Context) error {
		target, err := m.store.CodexAccount(ctx, r.ID)
		if err != nil || r.Scope == "" || target.Email != r.Email || target.AccountID != r.Scope || !target.CredentialConfigured || target.Status != "ready" {
			return workspace.ErrHostLoginTarget
		}
		items, err := m.List(ctx)
		if err != nil {
			return workspace.ErrHostLoginUnknown
		}
		for _, item := range items {
			if item.ID != r.ID && item.AccountID == r.Scope && strings.EqualFold(item.Email, r.Email) {
				return workspace.ErrHostLoginUnknown
			}
		}
		return nil
	}
	profiles.Login = func(ctx context.Context, dir string) error {
		return workspace.RunProfileLogin(ctx, workspace.LocalRunner{}, binary, home, false, dir)
	}
	profiles.Probe = func(ctx context.Context, dir string, native bool) (workspace.ProfileIdentity, error) {
		var identity workspace.ProfileIdentity
		// A file beside a keyring login cannot prove which workspace is active.
		if !fileProfile(dir) {
			return identity, workspace.ErrProfileUnsupported
		}
		override := dir
		if native {
			override = ""
		}
		actual, workspaceID, out := hostChatGPTEmail(ctx, binary, home, override)
		if out {
			return identity, nil
		}
		c, email := profileCredentials(dir)
		if actual == "" || !strings.EqualFold(actual, email) || (workspaceID != "" && workspaceID != c.AccountID) {
			return identity, workspace.ErrHostLoginUnknown
		}
		exp, ok := jwtClaims(c.AccessToken)["exp"].(float64)
		if !ok {
			return identity, workspace.ErrHostLoginUnknown
		}
		items, err := m.List(ctx)
		if err != nil {
			return identity, workspace.ErrHostLoginUnknown
		}
		for _, item := range items {
			if matchesLocal(item, c, email) {
				if identity.ID != "" {
					return workspace.ProfileIdentity{}, workspace.ErrHostLoginUnknown
				}
				identity = workspace.ProfileIdentity{ID: item.ID, Display: item.Email + " · " + item.AccountID, Expired: int64(exp) <= time.Now().Unix()}
			}
		}
		if identity.ID == "" {
			return identity, workspace.ErrHostLoginUnknown
		}
		return identity, nil
	}
	return m.SelectProfile(ctx, profiles, r)
}

func fileProfile(dir string) bool {
	path := filepath.Join(dir, "config.toml")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		raw, _, _ := strings.Cut(line, "#")
		if strings.Contains(raw, "forced_login_method") || strings.Contains(raw, "forced_chatgpt_workspace_id") {
			return false
		}
		if strings.Contains(raw, "cli_auth_credentials_store") {
			_, value, ok := strings.Cut(raw, "=")
			if !ok || strings.TrimSpace(value) != `"file"` {
				return false
			}
		}
	}
	return true
}
