//go:build !windows

package agyaccount

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const managedCLI = `#!/bin/sh
set -eu
[ "$#" = 4 ] && [ "$1" = usage ] && [ "$2" = --json ] && [ "$3" = --gemini-dir ] || exit 1
[ "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1 ] && [ "$HOME/profile" = "$4" ] && [ "$USERPROFILE" = "$HOME" ] || exit 2
[ -z "${AHA2_AGENT_API_TOKEN:-}" ] && [ -z "${AHA2_AGENT_API_URL:-}" ] || exit 3
token="$4/antigravity-cli/antigravity-oauth-token"
if grep -q owner@example.test "$token"; then
  email=owner@example.test
  remaining=0.25
else
  grep -q other@example.test "$token" || exit 4
  email=other@example.test
  remaining=0.75
fi
echo "$HOME" > "$0.$email"
case "$(cat "$0.mode")" in
  rotate) sed 's/synthetic-refresh/rotated-refresh/g;s/2026-12/2099-12/g' "$token" > "$token.new" && mv "$token.new" "$token" ;;
  mismatch) email=wrong@example.test ;;
  replaced) sed 's/owner@example.test/wrong@example.test/g' "$token" > "$token.new" && mv "$token.new" "$token" ;;
  failed) echo private-marker >&2; exit 9 ;;
  wait) if [ "$email" = owner@example.test ]; then sleep 30; fi ;;
esac
printf '{"status":"SUCCESS","command":{"name":"usage","data":{"email":"%s","groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":%s}]}]}}}\n' "$email" "$remaining"
`

func TestManagedUsageIsolated(t *testing.T) {
	m, _ := testManager(t)
	ctx := t.Context()
	a := seedAccount(t, m)
	b, err := m.saveImportedCredential(ctx, domain.AgyAccount{}, "other@example.test", strings.ReplaceAll(syntheticToken, a.Email, "other@example.test"), "")
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "fake agy")
	if err := os.WriteFile(binary, []byte(managedCLI), 0700); err != nil {
		t.Fatal(err)
	}
	m.SetAgyBinary(binary)
	m.SetLocalTokenWriter(func([]byte) error { t.Fatal("managed probe wrote host login"); return nil })
	m.SetLocalTokenReader(func() ([]byte, error) { t.Fatal("managed probe read host login"); return nil, ErrLocalUnavailable })
	mode := func(value string) {
		t.Helper()
		if err := os.WriteFile(binary+".mode", []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(item domain.AgyAccount, want float64) {
		t.Helper()
		usage, err := m.CheckManagedUsage(ctx, item.ID, item.Email)
		if err != nil || len(usage.Groups) != 1 || *usage.Groups[0].Weekly.RemainingFraction != want || usage.CheckedAt.IsZero() {
			t.Fatalf("wrong managed quota: %v", err)
		}
		dir, err := os.ReadFile(binary + "." + item.Email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(strings.TrimSpace(string(dir))); !os.IsNotExist(err) {
			t.Fatal("temporary profile left behind")
		}
	}
	mode("rotate")
	check(b, .75)
	if saved, _ := m.secrets.AgyCredential(b.CredentialRef); !strings.Contains(saved, "rotated-refresh") {
		t.Fatal("rotation was lost")
	}
	if item, err := m.store.AgyAccount(ctx, b.ID); err != nil || !item.LastUsedAt.IsZero() {
		t.Fatal("quota marked Task use")
	}
	m.SetLocalTokenReader(func() ([]byte, error) { return []byte(syntheticToken), nil })
	mode("normal")
	check(a, .25)
	check(b, .75)
	if local, err := m.LocalUsage(ctx, &LocalLogin{Email: a.Email}); err != nil || local != nil {
		t.Fatal("managed quota entered local cache")
	}
	if _, err := m.CheckManagedUsage(ctx, a.ID, b.Email); !errors.Is(err, ErrProfileIdentityMismatch) {
		t.Fatal("accepted stale row")
	}
	for name, want := range map[string]error{"mismatch": ErrProfileIdentityMismatch, "replaced": ErrProfileIdentityMismatch, "failed": ErrUsageFailed} {
		mode(name)
		got, err := m.CheckManagedUsage(ctx, a.ID, a.Email)
		if !errors.Is(err, want) || len(got.Groups) != 0 {
			t.Fatalf("%s: wrong result", name)
		}
	}
	if saved, _ := m.secrets.AgyCredential(a.CredentialRef); saved != syntheticToken {
		t.Fatal("wrong credential updated")
	}
	mode("wait")
	marker := binary + "." + a.Email
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := m.CheckManagedUsage(waitCtx, a.ID, a.Email); done <- err }()
	var dir string
	for dir == "" {
		if waitCtx.Err() != nil {
			t.Fatal("fixture did not start")
		}
		data, _ := os.ReadFile(marker)
		dir = strings.TrimSpace(string(data))
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := m.CheckManagedUsage(ctx, a.ID, a.Email); !errors.Is(err, ErrUsageBusy) {
		t.Fatal("same-account overlap")
	}
	check(b, .75)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("cancel left a credential directory")
	}
	timeoutCtx, stop := context.WithTimeout(ctx, 250*time.Millisecond)
	defer stop()
	if result, err := m.CheckManagedUsage(timeoutCtx, a.ID, a.Email); !errors.Is(err, context.DeadlineExceeded) || len(result.Groups) != 0 {
		t.Fatal("timed out probe returned data or lost its deadline")
	}
	mode("normal")
	check(a, .25)
	unlock, err := m.LockAccount(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := m.CheckManagedUsage(ctx, a.ID, a.Email); !errors.Is(err, ErrUsageBusy) {
		t.Fatal("probe overlapped a Turn")
	}
}
