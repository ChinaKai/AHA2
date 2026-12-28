package sync

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

// The bootstrap substitutes for the isolated ACP session, never for the
// database, encrypted file store, center, or normal Turn profile path.
func (d *nativeDevice) bootstrap(t *testing.T, refresh func(string) (string, error)) {
	t.Helper()
	d.Native.Agy = agyaccount.New(d.Store, d.file, func(ctx context.Context, seed string) (string, error) {
		var v struct {
			Token struct {
				Access  string `json:"access_token"`
				Refresh string `json:"refresh_token"`
			} `json:"token"`
		}
		if json.Unmarshal([]byte(seed), &v) != nil || v.Token.Access != "" || strings.Contains(seed, "id_token_email") || !strings.HasPrefix(v.Token.Refresh, "synthetic-refresh-") {
			t.Fatal("unsafe refresh seed")
		}
		return refresh(strings.TrimPrefix(v.Token.Refresh, "synthetic-refresh-"))
	})
	d.Native.Agy.SetLocalTokenReader(func() ([]byte, error) { t.Fatal("read the host login"); return nil, nil })
}

func TestAgySyncFirstExport(t *testing.T) {
	center, a, b := nativePair(t)
	now := time.Now().UTC()
	old := domain.NewID("agy-account")
	then := now.Add(-10 * 24 * time.Hour)
	ref := "agy-account/" + old + "/token"
	mustNative(t, a.file.PutAgyCredential(ref, syntheticNative("agy", "old@example.test", "old", then.Add(time.Hour).In(time.FixedZone("fixture", 5*3600+45*60)))))
	mustNative(t, a.Store.InsertAgyAccount(t.Context(), domain.AgyAccount{ID: old, Email: "old@example.test", Label: "Synthetic AGY", CredentialRef: ref, CredentialConfigured: true, CreatedAt: then, UpdatedAt: then, LastUsedAt: then}))
	fresh := a.seed(t, "agy", "fresh", "fresh@example.test", now.Add(time.Hour))
	calls := 0
	a.bootstrap(t, func(tag string) (string, error) {
		calls++
		if tag != "old" {
			t.Fatal("refreshed a valid credential")
		}
		return syntheticNative("agy", "old@example.test", "renewed", now.Add(2*time.Hour)), nil
	})
	b.bootstrap(t, func(string) (string, error) { t.Fatal("recipient raced source"); return "", nil })
	a.run(t)
	b.run(t)
	if calls != 1 || len(nativeHistory(t, center)) != 2 {
		t.Fatalf("lost expired account or redundant refresh, calls=%d", calls)
	}
	for _, d := range []nativeDevice{a, b} {
		d.check(t, "agy", fresh, "fresh")
		d.check(t, "agy", old, "renewed")
		d.run(t)
	}
	updated, err := a.Store.AgyAccount(t.Context(), old)
	if err != nil || !updated.LastUsedAt.Equal(then) || updated.CredentialRef == ref {
		t.Fatal("refresh lost runtime state or failed to rotate")
	}
	if _, ok := a.file.AgyCredential(ref); ok {
		t.Fatal("old reference retained")
	}
	if calls != 1 || len(nativeHistory(t, center)) != 2 {
		t.Fatal("refresh echo")
	}
}

func TestAgySyncFailedRenewal(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	now := time.Now().UTC()
	good := a.seed(t, "agy", "good", "good@example.test", now.Add(time.Hour))
	bad := a.seed(t, "agy", "revoked", "bad@example.test", now.Add(-time.Hour))
	a.bootstrap(t, func(string) (string, error) {
		return "", errors.New("synthetic-refresh-revoked private provider error")
	})
	var detail string
	a.Progress = func(phase, msg string, _ int) {
		if strings.Contains(msg, "synthetic") || strings.Contains(msg, "private provider") || strings.Contains(msg, "@example.test") {
			t.Fatal("leaked secret or identity")
		}
		if phase == "complete" {
			detail = msg
		}
	}
	a.run(t)
	b.run(t)
	b.check(t, "agy", good, "good")
	if len(nativeHistory(t, center)) != 1 || b.Native.Agy.Select(ctx, bad) == nil || !strings.Contains(detail, "重新授权") || !strings.Contains(detail, bad[len(bad)-8:]) {
		t.Fatal("revoked account accepted or omitted without actionable notice")
	}
	a.check(t, "agy", bad, "revoked")
	a.bootstrap(t, func(string) (string, error) {
		return syntheticNative("agy", "bad@example.test", "retried", now.Add(time.Hour)), nil
	})
	a.run(t)
	b.run(t)
	b.check(t, "agy", bad, "retried")
	if strings.Contains(detail, "重新授权") {
		t.Fatal("stale warning after successful retry")
	}
}

func TestAgySyncDelayedAndAlreadyConsumed(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "delayed"
		if legacy {
			name = "upgrade"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			center, a, b := nativePair(t)
			now := time.Now().UTC()
			expiry := now.Add(-time.Hour)
			if !legacy {
				expiry = now.Add(4 * time.Second)
			}
			id := a.seed(t, "agy", "delayed", "delayed@example.test", expiry)
			rows, err := a.Store.NativeAccounts(ctx, "agy")
			mustNative(t, err)
			row := rows[0]
			if !legacy {
				a.run(t)
				if !time.Now().Before(expiry) || len(centerEvents(t, center)) != 1 {
					t.Fatal("expected a live credential at upload")
				}
				time.Sleep(time.Until(expiry))
			} else {
				c, err := backendFor("agy", a.file).credential(row)
				mustNative(t, err)
				entry := nativeEntry{Version: 3, Kind: "agy", ID: id, Email: row.Email, Label: row.Label, CreatedAt: row.CreatedAt, LabelAt: row.LabelAt, CredentialAt: row.CredentialAt, Value: c.value}
				obj, err := encryptSecretBundle(entry, entry.objectID(), nativePhrase)
				mustNative(t, err)
				mustNative(t, a.Store.EnqueueSync(ctx, domain.SyncOutboxItem{Scope: "default", Object: obj}))
				engine := testAgyEngine(t, a)
				mustNative(t, engine.Push(ctx))
				// 0.5.721's handler returned nil after successful decryption. Exercise
				// its real delivery and content-key bookkeeping and keep the old cursor.
				e := testAgyEngine(t, b)
				e.Register(TypeSecretBundle, func(context.Context, domain.SyncObject) error { return nil })
				mustNative(t, e.Pull(ctx))
				state, err := b.Store.SyncState(ctx, "default")
				mustNative(t, err)
				known, err := b.Store.SyncWasApplied(ctx, obj.IdempotencyKey)
				if err != nil || !known || state.Cursor == "" || b.Native.Agy.Select(ctx, id) == nil {
					t.Fatal("old reader fixture did not reproduce loss")
				}
				path := b.Store.DatabasePath()
				mustNative(t, b.Store.Close())
				b.Store, err = store.Open(ctx, path)
				mustNative(t, err)
				t.Cleanup(func() { b.Store.Close() })
				b.file, err = secrets.Open(b.path)
				mustNative(t, err)
				b.Secrets = b.file
				b.Native.Claude = claudeaccount.New(ctx, b.Store, b.file, "", nil)
				persisted, err := b.Store.SyncState(ctx, "default")
				if err != nil || persisted.Cursor != state.Cursor || persisted.ReplayRequired {
					t.Fatal("reopening reset the cursor")
				}
			}
			calls := 0
			b.bootstrap(t, func(string) (string, error) {
				calls++
				return syntheticNative("agy", row.Email, "recovered", now.Add(time.Hour)), nil
			})
			if legacy {
				mustNative(t, b.file.PutMany(map[string]string{DefaultPassphraseRef: "incorrect-test-phrase"}))
				b.run(t)
				if calls != 0 || b.Native.Agy.Select(ctx, id) == nil {
					t.Fatal("unverified recovery")
				}
				mustNative(t, b.file.PutMany(map[string]string{DefaultPassphraseRef: nativePhrase}))
			}
			b.run(t)
			b.check(t, "agy", id, "recovered")
			a.bootstrap(t, func(string) (string, error) { t.Fatal("publisher refreshed a delivered grant"); return "", nil })
			a.run(t)
			a.check(t, "agy", id, "recovered")
			n := len(nativeHistory(t, center))
			b.run(t)
			a.run(t)
			if calls != 1 || n != 3 || len(nativeHistory(t, center)) != n {
				t.Fatal("duplicate renewal or echo")
			}
		})
	}
}

func testAgyEngine(t *testing.T, d nativeDevice) *Engine {
	t.Helper()
	settings, err := d.Store.SyncSettings(t.Context(), "default")
	mustNative(t, err)
	client := &Client{DeviceID: settings.DeviceID, BaseURL: settings.Endpoint, Credential: func(context.Context) (string, error) { v, _ := d.file.Get(DefaultTokenRef); return v, nil }}
	return &Engine{Store: d.Store, Scope: "default", DeviceID: settings.DeviceID, Remote: client}
}

// Deliver from an offline producer so both devices can be first-time readers.
func publishAgy(t *testing.T, d nativeDevice, entries ...nativeEntry) {
	t.Helper()
	for _, v := range entries {
		obj, err := encryptSecretBundle(v, v.objectID(), nativePhrase)
		mustNative(t, err)
		e := testAgyEngine(t, d)
		obj.IdempotencyKey = domain.NewID("replay")
		resp, err := e.Remote.Push(t.Context(), PushRequest{Scope: e.Scope, DeviceID: e.DeviceID, Objects: []domain.SyncObject{obj}})
		mustNative(t, err)
		if len(resp.AckedKeys) != 1 {
			t.Fatal("failed to seed history")
		}
	}
}

func TestAgySyncOneRenewalAcrossDevices(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	now := time.Now().UTC()
	v := testNativeEntry(t, backendFor("agy", a.file), "agy", domain.NewID("agy-account"), "offline@example.test", "old", now.Add(-time.Hour))
	publishAgy(t, a, v)
	b.bootstrap(t, func(string) (string, error) { t.Fatal("second device raced a refresh"); return "", nil })
	calls := 0
	a.bootstrap(t, func(tag string) (string, error) {
		calls++
		b.run(t) // Before the first refresh returns, B sees both the original and claim.
		if b.Native.Agy.Select(ctx, v.ID) == nil {
			t.Fatal("unverified grant selectable")
		}
		if calls == 1 {
			return "", errors.New("synthetic private provider response")
		}
		return syntheticNative("agy", v.Email, "rotated", now.Add(time.Hour)), nil
	})
	a.run(t)
	if a.Native.Agy.Select(ctx, v.ID) == nil || len(nativeHistory(t, center)) != 2 {
		t.Fatal("failed refresh persisted or reissued")
	}
	a.run(t)
	b.run(t)
	for _, d := range []nativeDevice{a, b} {
		d.check(t, "agy", v.ID, "rotated")
		d.run(t)
		pending, err := d.Store.SyncConflicts(ctx, "default")
		if err != nil || len(pending) != 0 {
			t.Fatal("stale renewal conflict")
		}
	}
	if calls != 2 || len(nativeHistory(t, center)) != 3 {
		t.Fatal("claim retry or refresh echoed")
	}
}

func TestAgySyncBacklogBeforeRefresh(t *testing.T) {
	ctx := t.Context()
	_, a, b := nativePair(t)
	now := time.Now().UTC()
	backend := backendFor("agy", a.file)
	old := testNativeEntry(t, backend, "agy", domain.NewID("agy-account"), "replace@example.test", "old", now.Add(-time.Hour))
	newer := old
	newer.CredentialAt = now.Add(time.Minute)
	newer.Value, _, _, _ = backend.parse(syntheticNative("agy", old.Email, "new", now.Add(time.Hour)), old.Email, old.Label)
	dead := testNativeEntry(t, backend, "agy", domain.NewID("agy-account"), "deleted@example.test", "dead", now.Add(-time.Hour))
	del := nativeEntry{Version: 3, Kind: "agy", ID: dead.ID, Email: dead.Email, CreatedAt: dead.CreatedAt, DeletedAt: now.Add(time.Minute)}
	publishAgy(t, a, old, dead, newer, del)
	b.bootstrap(t, func(string) (string, error) { t.Fatal("ran bootstrap for stale or deleted grant"); return "", nil })
	b.run(t)
	b.check(t, "agy", old.ID, "new")
	if b.Native.Agy.Select(ctx, dead.ID) == nil {
		t.Fatal("deleted identity revived")
	}
	relogin := b.seed(t, "agy", "relogin", dead.Email, now.Add(time.Hour))
	publishAgy(t, b, del, old, dead)
	b.run(t)
	b.check(t, "agy", relogin, "relogin")
	b.check(t, "agy", old.ID, "new")
}

func TestAgySyncOlderExpiredArrivesLast(t *testing.T) {
	_, a, b := nativePair(t)
	now := time.Now().UTC()
	backend := backendFor("agy", a.file)
	old := testNativeEntry(t, backend, "agy", domain.NewID("agy-account"), "late@example.test", "stale", now.Add(-2*time.Hour))
	current := old
	current.CredentialAt = now.Add(time.Minute)
	current.Value, _, _, _ = backend.parse(syntheticNative("agy", old.Email, "current", now.Add(-time.Hour)), old.Email, old.Label)
	publishAgy(t, a, current, old)
	b.bootstrap(t, func(tag string) (string, error) {
		if tag != "current" {
			t.Fatal("refreshed a superseded grant")
		}
		return syntheticNative("agy", old.Email, "winning", now.Add(time.Hour)), nil
	})
	b.run(t)
	b.check(t, "agy", old.ID, "winning")
}

func TestAgySyncRejectsInvalidRotationAndBusy(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	now := time.Now().UTC()
	good := a.seed(t, "agy", "owned", "owned@example.test", now.Add(time.Hour))
	for _, tag := range []string{"wrong", "collision", "expired", "malformed", "busy"} {
		id := a.seed(t, "agy", tag, tag+"@example.test", now.Add(-time.Hour))
		if tag == "malformed" {
			item, err := a.Store.AgyAccount(ctx, id)
			mustNative(t, err)
			mustNative(t, a.file.PutAgyCredential(item.CredentialRef, "synthetic-invalid"))
		}
	}
	a.bootstrap(t, func(tag string) (string, error) {
		switch tag {
		case "wrong":
			return syntheticNative("agy", "other@example.test", "wrong-user", now.Add(time.Hour)), nil
		case "collision":
			return syntheticNative("agy", "collision@example.test", "owned", now.Add(time.Hour)), nil
		case "expired":
			return syntheticNative("agy", "expired@example.test", "still-old", now.Add(-time.Minute)), nil
		}
		t.Fatal("refreshed a busy or malformed account")
		return "", nil
	})
	rows, err := a.Store.NativeAccounts(ctx, "agy")
	mustNative(t, err)
	for _, row := range rows {
		if row.Email == "busy@example.test" {
			release, err := a.Native.Agy.LockAccount(ctx, row.ID)
			mustNative(t, err)
			defer release()
		}
	}
	a.run(t)
	b.run(t)
	b.check(t, "agy", good, "owned")
	if len(nativeHistory(t, center)) != 1 {
		t.Fatal("invalid credentials uploaded")
	}
	after, err := a.Store.NativeAccounts(ctx, "agy")
	mustNative(t, err)
	for i, row := range after {
		if row != rows[i] {
			t.Fatal("invalid rotation changed catalog")
		}
	}
}

func TestAgySyncPrivateCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	_, a, b := nativePair(t)
	now := time.Now().UTC()
	id := a.seed(t, "agy", "cli", "cli@example.test", now.Add(-time.Hour))
	path := filepath.Join(t.TempDir(), "fake-agy")
	script := `#!/bin/sh
set -eu
[ "$1" = acp ] && [ "$6" = --gemini-dir ] && [ "$7" -ef ./profile ] || exit 1
[ "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1 ] && [ "$HOME" -ef . ] || exit 1
file="$7/antigravity-cli/antigravity-oauth-token"
grep -q synthetic-refresh-cli "$file"
! grep -q id_token_email "$file" || exit 1
read -r line
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
read -r line
printf '%s' '` + syntheticNative("agy", "cli@example.test", "cli-next", now.Add(time.Hour)) + `' > "$file"
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"fixture"}}'
`
	mustNative(t, os.WriteFile(path, []byte(script), 0700))
	a.Native.Agy = agyaccount.New(a.Store, a.file, func(ctx context.Context, seed string) (string, error) {
		return workspace.BootstrapAgyCredential(ctx, path, seed, agyaccount.MaxTokenBytes)
	})
	a.run(t)
	b.run(t)
	b.check(t, "agy", id, "cli-next")
}

func TestAgySyncRechecksCredentialAfterRefresh(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	now := time.Now().UTC()
	id := a.seed(t, "agy", "stale", "updated@example.test", now.Add(-time.Hour))
	item, err := a.Store.AgyAccount(ctx, id)
	mustNative(t, err)
	a.bootstrap(t, func(string) (string, error) {
		// Account operations through the manager must be excluded. Simulate
		// an independent writer too, to exercise the second snapshot check.
		if release, err := a.Native.Agy.LockSync(ctx, id, item.Email); err == nil {
			release()
			t.Fatal("refresh did not hold account and import locks")
		}
		mustNative(t, a.file.PutAgyCredential(item.CredentialRef, syntheticNative("agy", item.Email, "concurrent", now.Add(time.Hour))))
		mustNative(t, a.Store.NoteNativeRefresh(ctx, "agy", id, item.CredentialRef, time.Now().UTC()))
		return syntheticNative("agy", item.Email, "wrong-winner", now.Add(2*time.Hour)), nil
	})
	a.run(t)
	a.check(t, "agy", id, "concurrent")
	a.run(t)
	b.run(t)
	b.check(t, "agy", id, "concurrent")
	if len(nativeHistory(t, center)) != 1 {
		t.Fatal("uploaded stale result")
	}
}
