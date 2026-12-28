package claudeaccount

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

type noCLIRunner struct{}

func (noCLIRunner) Run(context.Context, workspace.Command, workspace.LineHandler) (workspace.Result, error) {
	return workspace.Result{ExitCode: 1}, workspace.ErrNativeClaudeRequired
}

type mockKeychain struct {
	available        bool
	exists           bool
	data             []byte
	failWriteOnCall  int
	failDeleteOnCall int
	writeCalls       int
	deleteCalls      int
	corruptWrite     bool
}

func (k *mockKeychain) Read() ([]byte, bool, bool, error) {
	if !k.available {
		return nil, false, false, errors.New("keychain locked")
	}
	if !k.exists {
		return nil, false, true, nil
	}
	return bytes.Clone(k.data), true, true, nil
}

func (k *mockKeychain) Write(data []byte) error {
	k.writeCalls++
	if !k.available {
		return errors.New("keychain locked")
	}
	if k.failWriteOnCall > 0 && k.writeCalls == k.failWriteOnCall {
		return errors.New("keychain write error")
	}
	k.exists = true
	if k.corruptWrite && k.writeCalls == 1 {
		k.data = []byte(`{"claudeAiOauth":{"accessToken":"corrupted","refreshToken":"corrupted","expiresAt":4102444800000}}`)
		return nil
	}
	k.data = bytes.Clone(data)
	return nil
}

func (k *mockKeychain) Delete() error {
	k.deleteCalls++
	if !k.available {
		return errors.New("keychain locked")
	}
	if k.failDeleteOnCall > 0 && k.deleteCalls == k.failDeleteOnCall {
		return errors.New("keychain delete error")
	}
	k.exists = false
	k.data = nil
	return nil
}

func TestKeychainDualStoreIndependentSnapshotErrorAndRollback(t *testing.T) {
	t.Run("distinct_keychain_and_file_rollback_when_file_sync_fails", func(t *testing.T) {
		m, home, _, accounts := setupClaudeSwitchManager(t)
		dir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		origKC := []byte(`{"claudeAiOauth":{"accessToken":"access-a-1","refreshToken":"refresh-a-1","expiresAt":4102444800000,"scopes":["user:profile"]},"mcpOAuth":{"kc":"from-keychain"}}`)
		origFile := []byte(`{"claudeAiOauth":{"accessToken":"access-a-stale","refreshToken":"refresh-a-stale","expiresAt":4102444700000},"mcpOAuth":{"file":"from-file"}}`)
		credPath := filepath.Join(dir, credentialName)
		if err := os.WriteFile(credPath, origFile, 0o600); err != nil {
			t.Fatal(err)
		}
		kc := &mockKeychain{available: true, exists: true, data: bytes.Clone(origKC)}
		dual := &keychainDualStore{keychain: kc, file: newFileLocalStore(m.home)}
		// Wrap dual store so file sync write fails (error MUST NOT be swallowed!).
		m.localStore = &dualStoreFailFileSync{keychainDualStore: dual, failSecondStep: true}
		m.runner = noCLIRunner{}

		_, err := m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if !errors.Is(err, ErrLocalWrite) {
			t.Fatalf("expected ErrLocalWrite when file sync fails, got %v", err)
		}
		if !kc.exists || !bytes.Equal(kc.data, origKC) {
			t.Fatalf("keychain was not restored to exact original K1: %s", string(kc.data))
		}
		gotFile, _ := os.ReadFile(credPath)
		if !bytes.Equal(gotFile, origFile) {
			t.Fatalf("file was not restored to exact original F1: %s", string(gotFile))
		}
	})

	t.Run("distinct_keychain_and_file_rollback_on_verify_failure", func(t *testing.T) {
		m, home, _, accounts := setupClaudeSwitchManager(t)
		dir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		origKC := []byte(`{"claudeAiOauth":{"accessToken":"access-a-1","refreshToken":"refresh-a-1","expiresAt":4102444800000,"scopes":["user:profile"]},"kcOnly":true}`)
		origFile := []byte(`{"claudeAiOauth":{"accessToken":"access-a-old","refreshToken":"refresh-a-old","expiresAt":4102444700000},"fileOnly":true}`)
		credPath := filepath.Join(dir, credentialName)
		if err := os.WriteFile(credPath, origFile, 0o600); err != nil {
			t.Fatal(err)
		}
		kc := &mockKeychain{available: true, exists: true, data: bytes.Clone(origKC), corruptWrite: true}
		m.localStore = &keychainDualStore{keychain: kc, file: newFileLocalStore(m.home)}
		m.runner = noCLIRunner{}

		_, err := m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if !errors.Is(err, ErrLocalVerify) {
			t.Fatalf("expected ErrLocalVerify on keychain readback mismatch, got %v", err)
		}
		if !kc.exists || !bytes.Equal(kc.data, origKC) {
			t.Fatalf("keychain not rolled back to distinct original: %s", string(kc.data))
		}
		gotFile, _ := os.ReadFile(credPath)
		if !bytes.Equal(gotFile, origFile) {
			t.Fatalf("file not rolled back to distinct original: %s", string(gotFile))
		}
	})

	t.Run("keychain_absent_and_file_present_rollback_deletes_keychain_and_restores_file", func(t *testing.T) {
		m, home, _, accounts := setupClaudeSwitchManager(t)
		dir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		origFile := []byte(`{"claudeAiOauth":{"accessToken":"access-a-1","refreshToken":"refresh-a-1","expiresAt":4102444800000},"fileOnly":1}`)
		credPath := filepath.Join(dir, credentialName)
		if err := os.WriteFile(credPath, origFile, 0o600); err != nil {
			t.Fatal(err)
		}
		kc := &mockKeychain{available: true, exists: false, corruptWrite: true}
		m.localStore = &keychainDualStore{keychain: kc, file: newFileLocalStore(m.home)}
		m.runner = noCLIRunner{}

		_, err := m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if !errors.Is(err, ErrLocalVerify) {
			t.Fatalf("expected ErrLocalVerify, got %v", err)
		}
		if kc.exists {
			t.Fatal("rollback should have deleted newly created keychain entry")
		}
		gotFile, _ := os.ReadFile(credPath)
		if !bytes.Equal(gotFile, origFile) {
			t.Fatalf("file not restored to original: %s", string(gotFile))
		}
	})

	t.Run("keychain_rollback_failure_returns_ErrLocalRollback", func(t *testing.T) {
		m, _, _, accounts := setupClaudeSwitchManager(t)
		origKC := []byte(`{"claudeAiOauth":{"accessToken":"access-a-1","refreshToken":"refresh-a-1","expiresAt":4102444800000}}`)
		kc := &mockKeychain{available: true, exists: true, data: bytes.Clone(origKC), corruptWrite: true, failWriteOnCall: 2}
		m.localStore = &keychainDualStore{keychain: kc, file: newFileLocalStore(m.home)}
		m.runner = noCLIRunner{}

		_, err := m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if !errors.Is(err, ErrLocalRollback) {
			t.Fatalf("expected ErrLocalRollback when keychain restore fails, got %v", err)
		}
	})

	t.Run("keychain_unavailable_falls_back_to_file", func(t *testing.T) {
		m, home, _, accounts := setupClaudeSwitchManager(t)
		kc := &mockKeychain{available: false}
		m.localStore = &keychainDualStore{keychain: kc, file: newFileLocalStore(m.home)}
		m.runner = noCLIRunner{}

		res, err := m.SwitchLocal(t.Context(), "claude-b", confirmClaudeSwitch(t, m, accounts["claude-b"]))
		if err != nil || res.AccountID != "claude-b" {
			t.Fatalf("expected file fallback to succeed when keychain unavailable, got %v %+v", err, res)
		}
		got, err := os.ReadFile(filepath.Join(home, ".claude", credentialName))
		if err != nil || !strings.Contains(string(got), "access-b-1") {
			t.Fatalf("fallback file missing target credential: %v %s", err, string(got))
		}
	})

	t.Run("security_stdin_command_uses_hex_encoding", func(t *testing.T) {
		secret := []byte(`{"claudeAiOauth":{"accessToken":"secret\"value"}}`)
		cmd := formatSecurityKeychainWriteCommand(`Claude Code-credentials`, `alice`, secret)
		if strings.Contains(cmd, "secret") {
			t.Fatal("command exposed raw secret text instead of hex")
		}
		if !strings.Contains(cmd, "-X "+hex.EncodeToString(secret)) {
			t.Fatalf("unexpected security stdin command: %s", cmd)
		}
		if macKeychainServiceName("") != macKeychainServiceBase {
			t.Fatal("unexpected default service name")
		}
		if !strings.HasPrefix(macKeychainServiceName("/tmp/custom-claude"), macKeychainServiceBase+"-") {
			t.Fatal("expected hashed service suffix for custom CLAUDE_CONFIG_DIR")
		}
	})
}

type dualStoreFailFileSync struct {
	*keychainDualStore
	failSecondStep bool
}

func (d *dualStoreFailFileSync) WriteCredentials(snap localCredSnapshot, nextData []byte) error {
	if err := d.keychain.Write(nextData); err != nil {
		return err
	}
	if d.failSecondStep && snap.FileExists {
		return errors.New("simulated file sync failure")
	}
	return nil
}
