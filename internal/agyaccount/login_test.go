package agyaccount

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const fakeLoginAuthURL = "https://accounts.google.com/o/oauth2/v2/auth?access_token_fixture=1&client_id=fixture&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=s"

const fakeLoginScript = `#!/bin/sh
printf 'Open this URL: %s\n' '` + fakeLoginAuthURL + `'
IFS= read -r code
[ "$code" = "fixture-code" ] || exit 3
printf '%s' '` + syntheticToken + `' > "$PWD/profile/antigravity-cli/antigravity-oauth-token"
exit 0
`

const sleepLoginScript = "#!/bin/sh\nprintf 'open %s\\n' '" + fakeLoginAuthURL + "'\nsleep 60\n"

func loginManager(t *testing.T, script string) (*Manager, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake agy login script uses a POSIX shell")
	}
	manager, secretPath := testManager(t)
	path := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	manager.SetAgyBinary(path)
	return manager, secretPath
}

func TestOAuthLoginSavesCredentialAndUpdatesSameEmail(t *testing.T) {
	manager, secretPath := loginManager(t, fakeLoginScript)
	first, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != LoginAwaitingInput || !strings.Contains(first.AuthURL, "accounts.google.com") {
		t.Fatalf("unexpected login start: %+v", first)
	}
	finished, err := manager.SubmitCallback(t.Context(), first.ID, "fixture-code", "工作账号")
	if err != nil {
		t.Fatal(err)
	}
	if finished.Status != LoginSucceeded || finished.Account == nil || finished.Account.Label != "工作账号" ||
		finished.Account.Email != "owner@example.test" {
		t.Fatalf("unexpected login result: %+v", finished)
	}
	if _, err := manager.SubmitCallback(t.Context(), first.ID, "fixture-code", ""); !errors.Is(err, ErrLoginNotSubmittable) {
		t.Fatal("a login accepted a second submission")
	}
	items, err := manager.List(t.Context())
	if err != nil || len(items) != 1 || items[0].ID != finished.Account.ID {
		t.Fatalf("catalog after login = %+v, %v", items, err)
	}
	stored, ok := manager.secrets.AgyCredential(items[0].CredentialRef)
	if !ok || stored != syntheticToken {
		t.Fatal("stored credential did not round-trip")
	}
	onDisk, err := os.ReadFile(secretPath)
	if err != nil || strings.Contains(string(onDisk), "synthetic-refresh") || !strings.Contains(string(onDisk), "agy-aes-gcm-v1:") {
		t.Fatal("credential was not encrypted at rest")
	}

	second, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	updated, err := manager.SubmitCallback(t.Context(), second.ID, "fixture-code", "")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Account == nil || updated.Account.ID != items[0].ID {
		t.Fatal("same email created a duplicate account")
	}
	if items, err := manager.List(t.Context()); err != nil || len(items) != 1 {
		t.Fatal("same email created a duplicate catalog row")
	}
}

func TestOAuthLoginFailureKeepsCatalogEmptyAndHidesOutput(t *testing.T) {
	manager, _ := loginManager(t, fakeLoginScript)
	login, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	failed, err := manager.SubmitCallback(t.Context(), login.ID, "wrong-code", "")
	if !errors.Is(err, ErrLoginFailed) || failed.Status != LoginFailed || failed.Error != "login_failed" {
		t.Fatalf("failed login = %+v, %v", failed, err)
	}
	if failed.Account != nil || strings.Contains(failed.Error, "fixture") {
		t.Fatal("failed login exposed account or CLI output")
	}
	if items, err := manager.List(t.Context()); err != nil || len(items) != 0 {
		t.Fatal("failed login created an account")
	}
}

func TestOAuthLoginExpiresAndStopsTheProcess(t *testing.T) {
	manager, _ := loginManager(t, sleepLoginScript)
	manager.SetLoginTTL(time.Second)
	login, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		current, _ := manager.Login(login.ID)
		if current.Status == LoginExpired {
			if current.Error != "login_expired" {
				t.Fatalf("expired login error = %q", current.Error)
			}
			if _, err := manager.SubmitCallback(t.Context(), login.ID, "fixture-code", ""); !errors.Is(err, ErrLoginNotSubmittable) {
				t.Fatal("expired login accepted a submission")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("login did not expire")
}

func TestCancelLoginStopsProcessAndMarksCancelled(t *testing.T) {
	manager, _ := loginManager(t, sleepLoginScript)
	login, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := manager.CancelLogin(login.ID)
	if err != nil || cancelled.Status != LoginCancelled {
		t.Fatalf("cancel = %+v, %v", cancelled, err)
	}
	if current, _ := manager.Login(login.ID); current.Status != LoginCancelled {
		t.Fatal("login status was overwritten after cancel")
	}
	if items, err := manager.store.ListAgyAccountsIncludingDeleted(t.Context()); err != nil || len(items) != 0 {
		t.Fatal("cancelled login left a catalog row")
	}
	if _, err := manager.CancelLogin("missing"); !errors.Is(err, ErrLoginNotFound) {
		t.Fatal("missing login cancel did not report not-found")
	}
}

func TestLocalImportUsesNativeTokenPathAndPreservesFailures(t *testing.T) {
	manager, _ := testManager(t)
	manager.SetLocalTokenReader(func() ([]byte, error) { return []byte(syntheticToken), nil })
	created, isNew, err := manager.ImportLocal(t.Context())
	if err != nil || !isNew || created.Email != "owner@example.test" || created.Label != "owner@example.test" {
		t.Fatalf("local import = %+v, %v, %v", created, isNew, err)
	}
	again, isNew, err := manager.ImportLocal(t.Context())
	if err != nil || isNew || again.ID != created.ID {
		t.Fatal("second local import did not update the same account")
	}
	if items, err := manager.List(t.Context()); err != nil || len(items) != 1 {
		t.Fatal("local import created a duplicate")
	}
	before, _ := manager.secrets.AgyCredential(created.CredentialRef)

	manager.SetLocalTokenReader(func() ([]byte, error) { return nil, ErrLocalUnavailable })
	if _, _, err := manager.ImportLocal(t.Context()); !errors.Is(err, ErrLocalUnavailable) {
		t.Fatalf("unavailable local login = %v", err)
	}
	manager.SetLocalTokenReader(func() ([]byte, error) { return []byte(`{"token":`), nil })
	if _, _, err := manager.ImportLocal(t.Context()); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("malformed local login = %v", err)
	}
	after, _ := manager.secrets.AgyCredential(created.CredentialRef)
	if before != after {
		t.Fatal("a failed local import overwrote the stored credential")
	}
}

func TestParseLocalCredentialChecksUserAndSize(t *testing.T) {
	if _, err := parseLocalCredential("antigravity", []byte(syntheticToken)); err != nil {
		t.Fatal(err)
	}
	if _, err := parseLocalCredential("", []byte(syntheticToken)); err != nil {
		t.Fatal(err)
	}
	if _, err := parseLocalCredential("someone-else", []byte(syntheticToken)); !errors.Is(err, ErrLocalRead) {
		t.Fatal("unexpected Windows credential user was accepted")
	}
	if _, err := parseLocalCredential("antigravity", nil); !errors.Is(err, ErrLocalRead) {
		t.Fatal("empty credential was accepted")
	}
	if _, err := parseLocalCredential("antigravity", make([]byte, MaxTokenBytes+1)); !errors.Is(err, ErrLocalRead) {
		t.Fatal("oversized credential was accepted")
	}
}

func waitLoginStatus(t *testing.T, manager *Manager, id, want string, timeout time.Duration) Login {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		login, _ := manager.Login(id)
		if login.Status == want {
			return login
		}
		time.Sleep(10 * time.Millisecond)
	}
	login, _ := manager.Login(id)
	t.Fatalf("login %s did not reach %s: %+v", id, want, login)
	return Login{}
}

func TestCancelLoginPreventsSaveBlockedOnImportLock(t *testing.T) {
	manager, _ := loginManager(t, fakeLoginScript)
	old, _, err := manager.ImportNative(t.Context(), []byte(syntheticToken), "")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := manager.lockAccount(context.Background(), "import:owner@example.test", true)
	if err != nil {
		t.Fatal(err)
	}
	login, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	submit := make(chan error, 1)
	go func() {
		_, err := manager.SubmitCallback(context.Background(), login.ID, "fixture-code", "")
		submit <- err
	}()
	waitLoginStatus(t, manager, login.ID, LoginSubmitting, 3*time.Second)
	// Let the CLI exit and the save reach the held import lock, then cancel.
	time.Sleep(200 * time.Millisecond)
	cancelled := make(chan error, 1)
	go func() {
		_, err := manager.CancelLogin(login.ID)
		cancelled <- err
	}()
	time.Sleep(100 * time.Millisecond)
	unlock()
	if err := <-cancelled; err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := <-submit; err == nil {
		t.Fatal("cancelled submission reported success")
	}
	items, err := manager.List(t.Context())
	if err != nil || len(items) != 1 || items[0].ID != old.ID {
		t.Fatalf("cancelled login changed the catalog: %+v, %v", items, err)
	}
	credential, ok := manager.secrets.AgyCredential(items[0].CredentialRef)
	if !ok || credential != syntheticToken {
		t.Fatal("cancelled login replaced the existing credential")
	}
	if current, _ := manager.Login(login.ID); current.Status != LoginCancelled {
		t.Fatalf("login status = %s", current.Status)
	}
}

func TestLoginExpiryDuringBlockedSaveDoesNotPersist(t *testing.T) {
	manager, _ := loginManager(t, fakeLoginScript)
	manager.SetLoginTTL(time.Second)
	unlock, err := manager.lockAccount(context.Background(), "import:owner@example.test", true)
	if err != nil {
		t.Fatal(err)
	}
	login, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	submit := make(chan error, 1)
	go func() {
		_, err := manager.SubmitCallback(context.Background(), login.ID, "fixture-code", "")
		submit <- err
	}()
	waitLoginStatus(t, manager, login.ID, LoginSubmitting, 3*time.Second)
	waitLoginStatus(t, manager, login.ID, LoginExpired, 5*time.Second)
	unlock()
	if err := <-submit; err == nil {
		t.Fatal("expired submission reported success")
	}
	if items, err := manager.List(t.Context()); err != nil || len(items) != 0 {
		t.Fatalf("expired login saved an account: %+v, %v", items, err)
	}
	if current, _ := manager.Login(login.ID); current.Error != "login_expired" {
		t.Fatalf("expired login error = %q", current.Error)
	}
}

func TestNativeImportUndoRestoresCatalog(t *testing.T) {
	manager, _ := testManager(t)
	result, err := manager.importNative(t.Context(), []byte(syntheticToken), "")
	if err != nil {
		t.Fatal(err)
	}
	result.undo()
	if items, err := manager.List(t.Context()); err != nil || len(items) != 0 || len(manager.secrets.AgyCredentialRefs()) != 0 {
		t.Fatal("undo of a new account left catalog or secret rows")
	}

	old, _, err := manager.ImportNative(t.Context(), []byte(syntheticToken), "")
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(syntheticToken, "synthetic-access", "synthetic-access-2", 1)
	result, err = manager.importNative(t.Context(), []byte(updated), "")
	if err != nil {
		t.Fatal(err)
	}
	result.undo()
	items, err := manager.List(t.Context())
	if err != nil || len(items) != 1 || items[0].ID != old.ID || !items[0].CredentialConfigured {
		t.Fatalf("undo lost the old account: %+v, %v", items, err)
	}
	credential, ok := manager.secrets.AgyCredential(items[0].CredentialRef)
	if !ok || credential != syntheticToken {
		t.Fatal("undo did not restore the old credential")
	}

	// An account without a stored credential returns to that state.
	if err := manager.secrets.DeleteAgyCredential(items[0].CredentialRef); err != nil {
		t.Fatal(err)
	}
	result, err = manager.importNative(t.Context(), []byte(updated), "")
	if err != nil {
		t.Fatal(err)
	}
	result.undo()
	items, err = manager.List(t.Context())
	if err != nil || len(items) != 1 || items[0].ID != old.ID || items[0].CredentialConfigured {
		t.Fatalf("undo did not restore the missing-credential state: %+v, %v", items, err)
	}
}

const capLoginScript = `#!/bin/sh
printf 'open %s\n' '` + fakeLoginAuthURL + `'
IFS= read -r code
if [ "$code" = "fixture-code" ]; then
  printf '%s' '` + syntheticToken + `' > "$PWD/profile/antigravity-cli/antigravity-oauth-token"
  exit 0
fi
sleep 60
`

func TestLoginSessionsArePrunedAndActiveLoginsCapped(t *testing.T) {
	manager, _ := loginManager(t, capLoginScript)
	manager.SetMaxActiveLogins(2)
	manager.SetLoginRetention(30 * time.Millisecond)

	first, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.StartLogin(); !errors.Is(err, ErrLoginBusy) {
		t.Fatalf("third active login = %v", err)
	}
	if _, err := manager.CancelLogin(first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.CancelLogin(second.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	third, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	manager.loginMu.Lock()
	count := len(manager.logins)
	manager.loginMu.Unlock()
	if count != 1 {
		t.Fatalf("terminal login records were not pruned: %d", count)
	}
	if _, err := manager.CancelLogin(third.ID); err != nil {
		t.Fatal(err)
	}

	// A completed login is pruned the same way as a cancelled one.
	completed, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SubmitCallback(t.Context(), completed.ID, "fixture-code", ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	next, err := manager.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	manager.loginMu.Lock()
	count = len(manager.logins)
	manager.loginMu.Unlock()
	if count != 1 {
		t.Fatalf("completed login record was not pruned: %d", count)
	}
	if _, err := manager.CancelLogin(next.ID); err != nil {
		t.Fatal(err)
	}
}
