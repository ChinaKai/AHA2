package agyaccount

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	switchSourceEmail = "source@example.test"
	switchTargetEmail = "target@example.test"
	switchExpiry      = "2099-01-01T10:00:00Z"
	switchLaterExpiry = "2099-01-01T11:00:00Z"
)

func switchToken(email, access, refresh, expiry string) string {
	return fmt.Sprintf(`{"token":{"access_token":%q,"refresh_token":%q,"token_type":"Bearer","expiry":%q},"auth_method":"consumer","id_token_email":%q}`, access, refresh, expiry, email)
}

type switchAccountStore struct {
	accounts []domain.AgyAccount
	listErr  error
}

func (s *switchAccountStore) AgyAccount(_ context.Context, id string) (domain.AgyAccount, error) {
	for _, account := range s.accounts {
		if account.ID == id {
			return account, nil
		}
	}
	return domain.AgyAccount{}, sql.ErrNoRows
}

func (s *switchAccountStore) ListAgyAccounts(context.Context) ([]domain.AgyAccount, error) {
	return s.accounts, s.listErr
}

type switchCredentialStore struct {
	tokens map[string]string
	ops    []string
	puts   int
	putErr error
}

func (s *switchCredentialStore) AgyCredential(ref string) (string, bool) {
	s.ops = append(s.ops, "read "+ref)
	value, ok := s.tokens[ref]
	return value, ok
}

func (s *switchCredentialStore) PutAgyCredential(ref, value string) error {
	s.ops = append(s.ops, "write "+ref)
	s.puts++
	if s.putErr != nil {
		return s.putErr
	}
	s.tokens[ref] = value
	return nil
}

type switchHostCredential struct {
	token  []byte
	reads  int
	writes int
	read   func(int) error
	write  func(int, []byte) error
}

func (s *switchHostCredential) readToken() ([]byte, error) {
	s.reads++
	if s.read != nil {
		if err := s.read(s.reads); err != nil {
			return nil, err
		}
	}
	return bytes.Clone(s.token), nil
}

func (s *switchHostCredential) writeToken(token []byte) error {
	s.writes++
	if s.write != nil {
		return s.write(s.writes, token)
	}
	s.token = bytes.Clone(token)
	return nil
}

func switchFixture() (*Manager, *switchHostCredential, *switchAccountStore, *switchCredentialStore, time.Time) {
	source := switchToken(switchSourceEmail, "source-access", "source-refresh", switchExpiry)
	target := switchToken(switchTargetEmail, "target-access", "target-refresh", switchExpiry)
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, time.FixedZone("fixture", 8*60*60))
	// Deliberately put the catalog timestamp well after the token expiry.
	accounts := &switchAccountStore{accounts: []domain.AgyAccount{
		{ID: "source", Email: switchSourceEmail, CredentialRef: "source", UpdatedAt: clock.AddDate(100, 0, 0)},
		{ID: "target", Email: switchTargetEmail, CredentialRef: "target"},
	}}
	credentials := &switchCredentialStore{tokens: map[string]string{"source": source, "target": target}}
	host := &switchHostCredential{token: []byte(source)}
	manager := New(nil, nil, nil)
	manager.now = func() time.Time { return clock }
	manager.SetLocalTokenReader(host.readToken)
	manager.SetLocalTokenWriter(host.writeToken)
	return manager, host, accounts, credentials, clock
}

func TestSwitchLocalTokenComparison(t *testing.T) {
	for _, tc := range []struct {
		name, email, access, refresh, expiry string
		err                                  error
		sync                                 bool
	}{
		{"same token", switchSourceEmail, "source-access", "source-refresh", switchExpiry, nil, false},
		{"newer local token", switchSourceEmail, "new-access", "source-refresh", switchLaterExpiry, nil, true},
		{"newer catalog token", switchSourceEmail, "old-access", "source-refresh", "2099-01-01T09:00:00Z", nil, false},
		{"different refresh token with newer local expiry", switchSourceEmail, "new-access", "new-refresh", switchLaterExpiry, nil, true},
		{"different refresh token with newer catalog expiry", switchSourceEmail, "old-access", "old-refresh", "2099-01-01T09:00:00Z", nil, false},
		{"different token with same expiry", switchSourceEmail, "new-access", "source-refresh", switchExpiry, ErrLocalTokenAmbiguous, false},
		{"different refresh token with same expiry", switchSourceEmail, "source-access", "new-refresh", switchExpiry, ErrLocalTokenAmbiguous, false},
		{"missing local refresh token", switchSourceEmail, "source-access", "", switchExpiry, ErrLocalRead, false},
		{"unimported local login", "other@example.test", "other-access", "other-refresh", switchExpiry, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, host, accounts, catalog, clock := switchFixture()
			original := switchToken(tc.email, tc.access, tc.refresh, tc.expiry)
			host.token = []byte(original)
			previous := catalog.tokens["source"]
			result, err := manager.switchLocal(t.Context(), "target", accounts, catalog, SwitchConfirmation{Source: tc.email, Target: switchTargetEmail})
			if !errors.Is(err, tc.err) {
				t.Fatalf("switch error = %v, want %v", err, tc.err)
			}
			if tc.err != nil {
				if host.writes != 0 || string(host.token) != original || catalog.puts != 0 {
					t.Fatal("rejected switch changed a credential")
				}
				return
			}
			if result.LocalLogin.Email != switchTargetEmail || result.LocalLogin.AccountID != "target" ||
				result.SwitchedAt == nil || *result.SwitchedAt != clock.UTC() ||
				host.writes != 1 || host.reads != 2 || string(host.token) != catalog.tokens["target"] {
				t.Fatal("the target login or switch timestamp was not verified")
			}
			if tc.sync {
				if catalog.tokens["source"] != original || catalog.puts != 1 {
					t.Fatal("newer local token was not synced back")
				}
				if !slices.Equal(catalog.ops, []string{"read source", "write source", "read target"}) {
					t.Fatalf("credential operations out of order: %v", catalog.ops)
				}
			} else if catalog.tokens["source"] != previous || catalog.puts != 0 {
				t.Fatal("the catalog credential should have been preserved")
			}
		})
	}
}

func TestSwitchLocalGuards(t *testing.T) {
	t.Run("same login is a no-op", func(t *testing.T) {
		manager, host, accounts, catalog, _ := switchFixture()
		original := switchToken(switchSourceEmail, "new-access", "new-refresh", switchLaterExpiry)
		host.token = []byte(original)
		accounts.listErr = errors.New("the source lookup must be skipped")
		result, err := manager.switchLocal(t.Context(), "source", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchSourceEmail})
		if err != nil || result.LocalLogin.AccountID != "source" || result.SwitchedAt != nil ||
			host.writes != 0 || string(host.token) != original || catalog.puts != 0 {
			t.Fatal("the current login should be a no-op")
		}
	})
	t.Run("source lookup failed", func(t *testing.T) {
		manager, host, accounts, catalog, _ := switchFixture()
		accounts.listErr = errors.New("fixture-private-detail")
		original := bytes.Clone(host.token)
		if _, err := manager.switchLocal(t.Context(), "target", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchTargetEmail}); !errors.Is(err, ErrAccountStore) {
			t.Fatalf("switch error = %v, want %v", err, ErrAccountStore)
		}
		if host.writes != 0 || !bytes.Equal(host.token, original) || len(catalog.ops) != 0 {
			t.Fatal("the switch accessed a catalog credential or changed the local credential after a source lookup failure")
		}
	})
	t.Run("target held by a Turn or quota check", func(t *testing.T) {
		manager, host, accounts, catalog, _ := switchFixture()
		unlock, err := manager.LockAccount(t.Context(), "target")
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		if _, err := manager.switchLocal(t.Context(), "target", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchTargetEmail}); !errors.Is(err, store.ErrAgyAccountInUse) || host.writes != 0 {
			t.Fatal("the switch should refuse a busy target")
		}
	})
	t.Run("source held by a Turn", func(t *testing.T) {
		manager, host, accounts, catalog, _ := switchFixture()
		unlock, err := manager.LockAccount(t.Context(), "source")
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		if _, err := manager.switchLocal(t.Context(), "target", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchTargetEmail}); !errors.Is(err, store.ErrAgyAccountInUse) || host.writes != 0 {
			t.Fatal("the switch should refuse a busy source")
		}
	})
	for _, tc := range []struct {
		name   string
		change func(*switchHostCredential, *switchCredentialStore)
		want   error
	}{
		{"target missing", func(_ *switchHostCredential, c *switchCredentialStore) { delete(c.tokens, "target") }, ErrLocalSwitchTarget},
		{"target identity mismatch", func(_ *switchHostCredential, c *switchCredentialStore) { c.tokens["target"] = c.tokens["source"] }, ErrLocalSwitchTarget},
		{"target exceeds Windows limit", func(_ *switchHostCredential, c *switchCredentialStore) {
			c.tokens["target"] += strings.Repeat(" ", maxLocalCredentialBytes)
		}, ErrLocalSwitchTarget},
		{"source missing", func(_ *switchHostCredential, c *switchCredentialStore) { delete(c.tokens, "source") }, ErrLocalSwitchSource},
		{"source refresh token missing", func(_ *switchHostCredential, c *switchCredentialStore) {
			c.tokens["source"] = switchToken(switchSourceEmail, "access", "", switchExpiry)
		}, ErrLocalSwitchSource},
		{"no local login", func(h *switchHostCredential, _ *switchCredentialStore) {
			h.read = func(int) error { return ErrLocalUnavailable }
		}, ErrLocalUnavailable},
		{"local read failed", func(h *switchHostCredential, _ *switchCredentialStore) {
			h.read = func(int) error { return errors.New("fixture-private-detail") }
		}, ErrLocalRead},
		{"source sync failed", func(h *switchHostCredential, c *switchCredentialStore) {
			h.token = []byte(switchToken(switchSourceEmail, "new-access", "new-refresh", switchLaterExpiry))
			c.putErr = errors.New("fixture-private-detail")
		}, ErrAccountStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, host, accounts, catalog, _ := switchFixture()
			tc.change(host, catalog)
			original := bytes.Clone(host.token)
			if _, err := manager.switchLocal(t.Context(), "target", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchTargetEmail}); !errors.Is(err, tc.want) {
				t.Fatalf("switch error = %v, want %v", err, tc.want)
			}
			if host.writes != 0 || !bytes.Equal(host.token, original) {
				t.Fatal("local credential was modified after a preflight failure")
			}
			if catalog.putErr != nil && !slices.Equal(catalog.ops, []string{"read source", "write source"}) {
				t.Fatalf("unexpected credential operations after source sync failed: %v", catalog.ops)
			}
		})
	}
}

func TestSwitchLocalRollback(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		writeFails, changed, readFails, broken bool
		want                                   error
		writes                                 int
	}{
		{"write failed unchanged", true, false, false, false, ErrLocalWrite, 1},
		{"write failed after change", true, true, false, false, ErrLocalWrite, 2},
		{"readback identity mismatch", false, true, false, false, ErrLocalVerify, 2},
		{"readback failed", false, true, true, false, ErrLocalVerify, 2},
		{"rollback failed", false, true, false, true, ErrLocalRollback, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, host, accounts, catalog, _ := switchFixture()
			original := []byte(switchToken(switchSourceEmail, "new-access", "new-refresh", switchLaterExpiry))
			host.token = bytes.Clone(original)
			bad := []byte(switchToken("other@example.test", "fixture-private-detail", "other-refresh", switchExpiry))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			host.write = func(call int, token []byte) error {
				switch {
				case call == 2 && tc.broken:
					return errors.New("fixture-private-detail")
				case call == 2:
					host.token = bytes.Clone(token)
				case tc.changed:
					host.token = bad
				}
				// The rollback must still complete after the request is cancelled.
				cancel()
				if call == 1 && tc.writeFails {
					return errors.New("fixture-private-detail")
				}
				return nil
			}
			host.read = func(call int) error {
				if tc.readFails && call == 2 {
					return errors.New("fixture-private-detail")
				}
				return nil
			}
			if _, err := manager.switchLocal(ctx, "target", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchTargetEmail}); !errors.Is(err, tc.want) || strings.Contains(err.Error(), "fixture-private-detail") {
				t.Fatalf("switch did not return the expected sanitized error %v", tc.want)
			}
			restored := bytes.Equal(host.token, original)
			if host.writes != tc.writes || host.reads != tc.writes+1 || restored != !tc.broken {
				t.Fatal("original credential was not verified as expected")
			}
			if catalog.tokens["source"] != string(original) || catalog.puts != 1 {
				t.Fatal("the refreshed catalog credential should survive a failed switch")
			}
		})
	}
}

func TestSwitchLocalAndQuotaShareLock(t *testing.T) {
	manager, host, accounts, catalog, _ := switchFixture()
	manager.SetAgyBinary(filepath.Join(t.TempDir(), "missing-agy"))
	reading, releaseRead := make(chan struct{}), make(chan struct{})
	host.read = func(int) error {
		close(reading)
		<-releaseRead
		return nil
	}
	checkDone := make(chan error, 1)
	go func() {
		_, err := manager.CheckLocalUsage(t.Context(), "different@example.test")
		checkDone <- err
	}()
	<-reading
	_, switchErr := manager.switchLocal(t.Context(), "target", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchTargetEmail})
	close(releaseRead)
	if !errors.Is(switchErr, ErrLocalSwitchBusy) || !errors.Is(<-checkDone, ErrLocalLoginChanged) {
		t.Fatal("quota check did not exclude the switch")
	}
	host.read = nil
	writing, releaseWrite := make(chan struct{}), make(chan struct{})
	host.write = func(_ int, token []byte) error {
		close(writing)
		<-releaseWrite
		host.token = bytes.Clone(token)
		return nil
	}
	switchDone := make(chan error, 1)
	go func() {
		_, err := manager.switchLocal(t.Context(), "target", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchTargetEmail})
		switchDone <- err
	}()
	<-writing
	_, checkErr := manager.CheckLocalUsage(t.Context(), switchSourceEmail)
	_, duplicateErr := manager.switchLocal(t.Context(), "target", accounts, catalog, SwitchConfirmation{Source: switchSourceEmail, Target: switchTargetEmail})
	close(releaseWrite)
	if !errors.Is(checkErr, ErrUsageBusy) || !errors.Is(duplicateErr, ErrLocalSwitchBusy) || <-switchDone != nil {
		t.Fatal("switch did not exclude quota checks and other switches")
	}
}

func TestSwitchLocalUnsupportedPlatforms(t *testing.T) {
	if localCredentialWriteSupported {
		t.Skip("Windows supports switching")
	}
	manager := New(nil, nil, nil)
	manager.SetLocalTokenReader(func() ([]byte, error) {
		t.Fatal("unsupported switch tried to read the host credential")
		return nil, nil
	})
	if _, err := manager.SwitchLocal(t.Context(), "target", SwitchConfirmation{}); !errors.Is(err, ErrLocalSwitchUnsupported) {
		t.Fatalf("switch error = %v, want unsupported", err)
	}
}
