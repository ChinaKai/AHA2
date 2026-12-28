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
func hostChatGPTEmail(ctx context.Context, binary, dir, accountID string) string {
	input := make(chan string, 2)
	input <- `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"aha2","version":"1"}}}` + "\n"
	next := 1
	var email string
	result, err := (workspace.LocalRunner{}).Run(ctx, workspace.Command{
		Executable: binary, Args: []string{"app-server"}, Dir: dir, Env: workspace.HostLoginEnvironment(),
		Input: input, Timeout: 12 * time.Second, HiddenConsole: true, KillTree: true, OutputLimit: 1024, StdoutLineLimit: 128 << 10,
	}, func(line string) {
		var reply struct {
			ID     int             `json:"id"`
			Error  json.RawMessage `json:"error"`
			Result struct {
				Account struct{ Type, Email string } `json:"account"`
				Routing *struct {
					AccountID string `json:"chatgptAccountId"`
				} `json:"workspaceRouting"`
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
		if len(reply.Error) == 0 && next == 2 && reply.Result.Account.Type == "chatgpt" &&
			(reply.Result.Routing == nil || reply.Result.Routing.AccountID == accountID) {
			email = strings.TrimSpace(reply.Result.Account.Email)
		}
		next = 0
		close(input)
	})
	if err != nil || result.ExitCode != 0 || ctx.Err() != nil {
		return ""
	}
	return email
}

func (m *Manager) CheckHostLogin(ctx context.Context, id, email, accountID string, authorize bool) error {
	begin := m.BeginHostLogin
	if authorize {
		begin = m.BeginOwnerSwitch
	}
	release, err := begin()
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
	binary := strings.TrimSpace(m.codexBinary)
	if binary == "" {
		binary = "codex"
	}
	binary, err = workspace.LookPathLive(binary)
	if err != nil {
		return workspace.ErrHostLoginUnavailable
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return workspace.ErrHostLoginUnavailable
	}
	if authorize {
		if err := workspace.RunHostLogin(ctx, workspace.LocalRunner{}, binary, dir, ""); err != nil {
			return err
		}
	}
	actual := hostChatGPTEmail(ctx, binary, dir, accountID)
	if actual == "" {
		return workspace.ErrHostLoginUnknown
	}
	if !strings.EqualFold(email, actual) {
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
