package agyaccount

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestAgyProfileRefreshAndIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission fixture")
	}
	manager, _ := testManager(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	account, err := manager.Import(t.Context(), []byte(syntheticToken), "test")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := manager.LockAccount(t.Context(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	for _, tc := range []struct {
		id, contents, wantCredential string
		wantError                    error
	}{
		{"session-first", strings.ReplaceAll(syntheticToken, "synthetic-refresh", "rotated-refresh"), "rotated-refresh", nil},
		{"session-second", strings.ReplaceAll(syntheticToken, "owner@example.test", "other@example.test"), "rotated-refresh", ErrProfileIdentityMismatch},
		{"session-third", `{"token":"synthetic-invalid"}`, "rotated-refresh", ErrInvalidToken},
	} {
		t.Run(tc.id, func(t *testing.T) {
			profile, err := manager.PrepareProfile(t.Context(), account.ID, workspace.LocalRunner{}, tc.id)
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(profile.Dir, tokenDirectory, tokenFilename)
			if !strings.HasPrefix(profile.Dir, home+string(os.PathSeparator)) {
				t.Fatal("profile escaped the host fixture")
			}
			for _, file := range []struct {
				path string
				mode os.FileMode
			}{{profile.Dir, 0o700}, {filepath.Dir(target), 0o700}, {target, 0o600}} {
				info, err := os.Stat(file.path)
				if err != nil || info.Mode().Perm() != file.mode {
					t.Fatalf("profile mode check failed for %s: %v", filepath.Base(file.path), err)
				}
			}
			data, err := os.ReadFile(target)
			saved, ok := manager.secrets.AgyCredential(account.CredentialRef)
			if err != nil || !ok || string(data) != saved {
				t.Fatal("profile did not contain the current encrypted credential")
			}
			if _, err := os.Stat(target + ".tmp"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("atomic write left a temporary file")
			}
			if err := os.WriteFile(target, []byte(tc.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := manager.store.AgyAccount(t.Context(), account.ID)
			if err != nil {
				t.Fatal(err)
			}
			err = manager.SyncProfile(t.Context(), account.ID, profile)
			if !errors.Is(err, tc.wantError) || err != nil &&
				(strings.Contains(err.Error(), "other@example.test") || strings.Contains(err.Error(), "synthetic-")) {
				t.Fatal("unexpected synchronization result")
			}
			value, ok := manager.secrets.AgyCredential(account.CredentialRef)
			if !ok || !strings.Contains(value, tc.wantCredential) {
				t.Fatal("synchronization did not preserve the expected credential")
			}
			item, err := manager.store.AgyAccount(t.Context(), account.ID)
			if err != nil || item.LastUsedAt.IsZero() || (tc.wantError != nil && item.LastUsedAt != before.LastUsedAt) {
				t.Fatal("unexpected last-used timestamp")
			}
			if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("token remained after synchronization")
			}
		})
	}
}
