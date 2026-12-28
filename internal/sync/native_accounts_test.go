package sync

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/centersync"
	"github.com/ChinaKai/AHA2/internal/claudeaccount"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

const nativePhrase = "synthetic-native-sync-test"

type nativeDevice struct {
	Runner
	file *secrets.FileStore
	path string
}

func mustNative(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func nativePair(t *testing.T) (*centersync.Store, nativeDevice, nativeDevice) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	ctx := t.Context()
	center, err := centersync.Open(ctx, filepath.Join(t.TempDir(), "center.db"))
	mustNative(t, err)
	t.Cleanup(func() { center.Close() })
	server := httptest.NewServer(center.Handler())
	t.Cleanup(server.Close)
	device := func(id string) nativeDevice {
		db := businessStore(t)
		path := filepath.Join(t.TempDir(), "credentials.json")
		s, err := secrets.Open(path)
		mustNative(t, err)
		token := "synthetic-" + id
		mustNative(t, s.PutMany(map[string]string{DefaultTokenRef: token, DefaultPassphraseRef: nativePhrase}))
		mustNative(t, center.PutDeviceToken(ctx, id, token))
		mustNative(t, db.PutSyncSettings(ctx, domain.SyncSettings{Scope: "default", Enabled: true, Endpoint: server.URL, DeviceID: id, IntervalSeconds: 60}))
		managers := NativeManagers{Agy: agyaccount.New(db, s, nil), Claude: claudeaccount.New(ctx, db, s, "", nil)}
		return nativeDevice{Runner{Store: db, Secrets: s, TokenRef: DefaultTokenRef, Native: managers}, s, path}
	}
	return center, device("first"), device("second")
}

func syntheticNative(kind, email, tag string, expiry time.Time) string {
	if kind == "agy" {
		return fmt.Sprintf(`{"auth_method":"consumer","id_token_email":%q,"token":{"access_token":"synthetic-access-%s","refresh_token":"synthetic-refresh-%s","token_type":"Bearer","expiry":%q},"session":"excluded-device-state"}`, email, tag, tag, expiry.Format(time.RFC3339Nano))
	}
	return fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"synthetic-access-%s","refreshToken":"synthetic-refresh-%s","expiresAt":%d},"path":"excluded-device-state"}`, tag, tag, expiry.UnixMilli())
}

func (d nativeDevice) seed(t *testing.T, kind, tag, email string, expiry time.Time) string {
	t.Helper()
	ctx := t.Context()
	raw := syntheticNative(kind, email, tag, expiry)
	if kind == "agy" {
		item, _, err := d.Native.Agy.ImportNative(ctx, []byte(raw), "Synthetic AGY")
		mustNative(t, err)
		return item.ID
	}
	now := time.Now().UTC()
	id := domain.NewID("claude")
	ref := "claude-account/" + id + "/credential"
	mustNative(t, d.file.PutClaudeCredential(ref, raw))
	mustNative(t, d.Store.InsertClaudeAccount(ctx, domain.ClaudeAccount{ID: id, Label: "Synthetic Claude", Email: email, Status: "ready", CreatedAt: now, UpdatedAt: now, CredentialConfigured: true, CredentialRef: ref}))
	mustNative(t, d.Store.UpdateClaudeAccountUsage(ctx, id, nil, "excluded-device-state", "", now))
	return id
}

// Exercise the same selector and private profile read used by a Turn. No CLI
// login, account endpoint or real home directory is involved.
func (d nativeDevice) check(t *testing.T, kind, id, tag string) {
	t.Helper()
	ctx := t.Context()
	var raw, ref string
	if kind == "agy" {
		mustNative(t, d.Native.Agy.Select(ctx, id))
		item, err := d.Store.AgyAccount(ctx, id)
		mustNative(t, err)
		ref = item.CredentialRef
		profile, err := d.Native.Agy.PrepareProfile(ctx, id, workspace.LocalRunner{}, domain.NewID("session"))
		mustNative(t, err)
		raw, err = profile.ReadToken(ctx, agyaccount.MaxTokenBytes)
		mustNative(t, err)
		mustNative(t, profile.RemoveToken(ctx))
	} else {
		mustNative(t, d.Native.Claude.Select(ctx, id))
		item, err := d.Store.ClaudeAccount(ctx, id)
		mustNative(t, err)
		ref = item.CredentialRef
		profile, err := d.Native.Claude.PrepareProfile(ctx, id, domain.Workspace{Transport: "native"}, workspace.LocalRunner{}, filepath.Join(t.TempDir(), "config"))
		mustNative(t, err)
		raw, err = profile.ReadCredential(ctx, claudeaccount.MaxCredentialBytes)
		mustNative(t, err)
		mustNative(t, profile.RemoveCredential(ctx))
	}
	if !strings.Contains(raw, "synthetic-refresh-"+tag+"\"") {
		t.Fatalf("%s profile did not use expected credential", kind)
	}
	if _, ok := d.file.Get(ref); ok {
		t.Fatal("private credential accessible through generic store")
	}
	disk, err := os.ReadFile(d.path)
	mustNative(t, err)
	if strings.Contains(string(disk), "synthetic-refresh-") || strings.Contains(string(disk), "synthetic-access-") {
		t.Fatal("plaintext credential on disk")
	}
}

func (d nativeDevice) run(t *testing.T) {
	t.Helper()
	mustNative(t, d.RunOnce(t.Context()))
}

func nativeHistory(t *testing.T, center *centersync.Store) []centersync.Event {
	t.Helper()
	var history []centersync.Event
	for _, event := range centerEvents(t, center) {
		encoded, err := json.Marshal(event)
		mustNative(t, err)
		for _, forbidden := range []string{"synthetic-access-", "synthetic-refresh-", "@example.test", "excluded-device-state", "agy-account/", "claude-account/", "Synthetic Claude", "Synthetic AGY"} {
			if strings.Contains(string(encoded), forbidden) {
				t.Fatal("sensitive value in center object")
			}
		}
		if strings.HasPrefix(event.ObjectID, nativePrefix) {
			if event.ObjectType != TypeSecretBundle || event.EncryptedBundle == "" || len(event.Payload) > 0 {
				t.Fatal("native data outside ciphertext")
			}
			plain, err := DecryptBundle([]byte(event.EncryptedBundle), nativePhrase)
			mustNative(t, err)
			if strings.Contains(string(plain), "excluded-device-state") || strings.Contains(string(plain), "credential_ref") {
				t.Fatal("device state crossed sync boundary")
			}
			history = append(history, event)
		}
	}
	return history
}

func replayNative(t *testing.T, center *centersync.Store, events []centersync.Event) {
	t.Helper()
	for _, event := range events {
		event.EventID = domain.NewID("replay")
		event.Version += 100
		_, err := center.Push(t.Context(), "old-peer", []centersync.Event{event})
		mustNative(t, err)
	}
}

func TestNativeAccountRoundTripAndReplay(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	expires := time.Now().UTC().Add(24 * time.Hour)
	aid := a.seed(t, "agy", "agy-first", "agy@example.test", expires)
	source, err := a.Store.AgyAccount(ctx, aid)
	mustNative(t, err)
	zero := 0.0
	mustNative(t, a.Store.SaveAgyManagedUsage(ctx, source, domain.AgyUsage{CheckedAt: time.Now().UTC(), Groups: []domain.AgyUsageGroup{{Name: "Gemini Models", Weekly: &domain.AgyUsageWindow{RemainingFraction: &zero}}}}))
	cid := a.seed(t, "claude", "claude-first", "claude@example.test", expires)
	a.run(t)
	initial := nativeHistory(t, center)
	if len(initial) != 2 {
		t.Fatalf("expected two encrypted events, got %d", len(initial))
	}
	b.run(t)
	b.check(t, "agy", aid, "agy-first")
	replica, err := b.Store.AgyAccount(ctx, aid)
	if err != nil || replica.Usage != nil {
		t.Fatal("AGY quota crossed devices")
	}
	b.check(t, "claude", cid, "claude-first")
	c, err := b.Store.ClaudeAccount(ctx, cid)
	mustNative(t, err)
	if c.UsageError != "" || c.Usage != nil || !c.LastUsedAt.IsZero() {
		t.Fatal("runtime data copied")
	}
	mustNative(t, b.Store.TouchClaudeAccount(ctx, cid, time.Now().UTC()))
	mustNative(t, b.Store.TouchAgyAccount(ctx, aid, time.Now().UTC()))
	b.run(t)
	a.run(t)
	if got := len(nativeHistory(t, center)); got != 2 {
		t.Fatalf("echo after use: %d events", got)
	}

	// Refresh in place with the same expiry, then replay stale credentials
	// under fresh center delivery IDs. A metadata edit is not a token write.
	ag, err := a.Store.AgyAccount(ctx, aid)
	mustNative(t, err)
	mustNative(t, a.file.PutAgyCredential(ag.CredentialRef, syntheticNative("agy", ag.Email, "agy-next", expires)))
	mustNative(t, a.Store.NoteNativeRefresh(ctx, "agy", aid, ag.CredentialRef, time.Now().UTC()))
	mustNative(t, b.file.PutClaudeCredential(c.CredentialRef, syntheticNative("claude", c.Email, "claude-next", expires.Add(time.Hour))))
	mustNative(t, b.Store.NoteNativeRefresh(ctx, "claude", cid, c.CredentialRef, time.Now().UTC()))
	_, err = a.Native.Claude.Rename(ctx, cid, "Renamed")
	mustNative(t, err)
	b.run(t)
	a.run(t)
	b.run(t)
	replayNative(t, center, initial)
	for _, d := range []nativeDevice{a, b} {
		d.run(t)
		d.check(t, "agy", aid, "agy-next")
		d.check(t, "claude", cid, "claude-next")
		item, err := d.Store.ClaudeAccount(ctx, cid)
		if err != nil || item.Label != "Renamed" {
			t.Fatal("rename did not converge")
		}
	}
	mustNative(t, a.Native.Agy.Delete(ctx, aid))
	mustNative(t, b.Native.Claude.Delete(ctx, cid))
	a.run(t)
	b.run(t)
	a.run(t)
	replayNative(t, center, initial)
	for _, d := range []nativeDevice{a, b} {
		d.run(t)
		if d.Native.Agy.Select(ctx, aid) == nil || d.Native.Claude.Select(ctx, cid) == nil {
			t.Fatal("deleted account selectable")
		}
		if len(d.file.AgyCredentialRefs())+len(d.file.ClaudeCredentialRefs()) != 0 {
			t.Fatal("deleted credential retained")
		}
		if conflicts, err := d.Store.SyncConflicts(ctx, "default"); err != nil || len(conflicts) != 0 {
			t.Fatalf("unexpected conflict count %d: %v", len(conflicts), err)
		}
	}
}

func TestNativeAccountIndependentIDsAndConflicts(t *testing.T) {
	ctx := t.Context()
	_, a, b := nativePair(t)
	expiry := time.Now().UTC().Add(2 * time.Hour)
	for _, kind := range []string{"agy", "claude"} {
		email := kind + "@example.test"
		local := b.seed(t, kind, kind+"-local", strings.ToUpper(email), expiry)
		remote := a.seed(t, kind, kind+"-remote", email, expiry.Add(time.Hour))
		a.run(t)
		b.run(t)
		b.check(t, kind, local, kind+"-remote")
		rows, err := b.Store.NativeAccounts(ctx, kind)
		if err != nil || len(rows) != 1 || rows[0].ID != local {
			t.Fatal("local identity replaced or duplicated")
		}
		b.seed(t, kind, kind+"-other", "other-"+email, expiry)
		backend := backendFor(kind, b.file)
		for _, attempt := range []struct{ email, tag string }{{"other-" + email, "unknown"}, {email, kind + "-other"}} {
			v := testNativeEntry(t, backend, kind, remote, attempt.email, attempt.tag, expiry.Add(2*time.Hour))
			if err := applyNative(ctx, b.Store, b.file, b.Native, domain.SyncObject{ID: v.objectID()}, v, nativePhrase); !errors.Is(err, errNativeAccount) {
				t.Fatalf("%s accepted conflicting identity", kind)
			}
			b.check(t, kind, local, kind+"-remote")
		}
		if kind == "agy" {
			mustNative(t, a.Native.Agy.Delete(ctx, remote))
		} else {
			mustNative(t, a.Native.Claude.Delete(ctx, remote))
		}
		a.run(t)
		b.run(t)
		rows, err = b.Store.NativeAccounts(ctx, kind)
		mustNative(t, err)
		for _, row := range rows {
			if (row.ID == local) != (row.Status == "deleted") {
				t.Fatal("delete did not follow alias")
			}
		}
	}
}

func testNativeEntry(t *testing.T, b nativeBackend, kind, id, email, tag string, expiry time.Time) nativeEntry {
	t.Helper()
	raw, _, _, err := b.parse(syntheticNative(kind, email, tag, expiry), email, "Synthetic")
	mustNative(t, err)
	now := time.Now().UTC()
	return nativeEntry{Version: 3, Kind: kind, ID: id, Email: email, Label: "Synthetic", CreatedAt: now, LabelAt: now, CredentialAt: now, Value: raw}
}

func TestNativeAccountRecoveryWithoutPassphraseAndOldReader(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	expiry := time.Now().Add(4 * time.Hour)
	aid := a.seed(t, "agy", "private", "agy@example.test", expiry)
	cid := a.seed(t, "claude", "private", "claude@example.test", expiry)
	mustNative(t, a.file.DeleteMany([]string{DefaultPassphraseRef}))
	a.run(t)
	if events := centerEvents(t, center); len(events) != 0 {
		t.Fatalf("exported %d objects without passphrase", len(events))
	}
	mustNative(t, a.file.PutMany(map[string]string{DefaultPassphraseRef: nativePhrase}))
	a.run(t)
	// A client without a handler takes the same quarantine path as a strict
	// legacy decoder. A wrong passphrase must not consume the recovery copy.
	mustNative(t, b.file.DeleteMany([]string{DefaultPassphraseRef}))
	b.run(t)
	mustNative(t, b.file.PutMany(map[string]string{DefaultPassphraseRef: "synthetic-wrong-passphrase"}))
	b.run(t)
	conflicts, err := b.Store.SyncConflicts(ctx, "default")
	if err != nil || len(conflicts) != 2 {
		t.Fatalf("expected two recoverable events: %v", err)
	}
	if b.Native.Agy.Select(ctx, aid) == nil || b.Native.Claude.Select(ctx, cid) == nil {
		t.Fatal("accepted unauthenticated credential")
	}
	mustNative(t, b.file.PutMany(map[string]string{DefaultPassphraseRef: nativePhrase}))
	b.run(t)
	b.check(t, "agy", aid, "private")
	b.check(t, "claude", cid, "private")
	if got := len(nativeHistory(t, center)); got != 2 {
		t.Fatalf("recovery echoed credentials: %d", got)
	}
	if conflicts, err := b.Store.SyncConflicts(ctx, "default"); err != nil || len(conflicts) != 0 {
		t.Fatal("recovered conflicts still open")
	}

	// A v1/v2 bundle has no native fields. Neither omission nor an empty
	// selection authorizes removal of either account.
	for _, legacy := range []portableSecretBundle{
		{Version: 1, Providers: []portableProvider{{ID: "absent", Value: "synthetic-provider"}}},
		{Version: 2, OwnerDeviceID: "other", Infrastructure: []portableInfrastructureSecret{{Kind: "workspace_ssh", WorkspaceID: "opaque", Value: "synthetic-ssh"}}},
	} {
		obj, err := encryptSecretBundle(legacy, "legacy", nativePhrase)
		mustNative(t, err)
		mustNative(t, ApplySecretBundle(ctx, b.Store, b.file, obj, nativePhrase))
	}
	b.check(t, "agy", aid, "private")
	b.check(t, "claude", cid, "private")

	unlock, err := b.Native.Agy.LockAccount(ctx, aid)
	mustNative(t, err)
	mustNative(t, a.Native.Agy.Delete(ctx, aid))
	a.run(t)
	b.run(t)
	b.check(t, "agy", aid, "private")
	unlock()
	b.run(t)
	if b.Native.Agy.Select(ctx, aid) == nil {
		t.Fatal("deferred deletion did not complete")
	}
}

func TestNativeAccountRejectsInvalidOrStaleInput(t *testing.T) {
	ctx := t.Context()
	_, d, _ := nativePair(t)
	expiry := time.Now().UTC().Add(3 * time.Hour)
	for _, kind := range []string{"agy", "claude"} {
		email := kind + "@example.test"
		id := d.seed(t, kind, "valid", email, expiry)
		b := backendFor(kind, d.file)
		entry := testNativeEntry(t, b, kind, id, email, "other", expiry.Add(time.Hour))
		obj, err := encryptSecretBundle(entry, entry.objectID(), nativePhrase)
		mustNative(t, err)
		if err := ApplySecretBundle(ctx, d.Store, d.file, obj, "incorrect"); err == nil {
			t.Fatal("accepted wrong key")
		}
		for _, change := range []func(*nativeEntry){
			func(v *nativeEntry) { v.Value = "synthetic-access-invalid" },
			func(v *nativeEntry) { v.Label = "synthetic-access-other" },
			func(v *nativeEntry) { v.CredentialAt = time.Time{} },
			func(v *nativeEntry) { v.Email = "other@example.test" },
			func(v *nativeEntry) { v.DeletedAt = time.Now().UTC() },
			func(v *nativeEntry) { v.ID = "../other" },
		} {
			v := entry
			change(&v)
			obj, err := encryptSecretBundle(v, v.objectID(), nativePhrase)
			mustNative(t, err)
			if err := ApplySecretBundle(ctx, d.Store, d.file, obj, nativePhrase); err == nil || strings.Contains(err.Error(), "synthetic-") {
				t.Fatal("invalid entry was accepted or leaked")
			}
		}
		for _, age := range []time.Duration{-time.Hour, time.Hour, 5 * time.Hour} {
			v := testNativeEntry(t, b, kind, id, email, "old", time.Now().Add(age))
			if age > 3*time.Hour {
				v.CredentialAt = time.Now().Add(-2 * time.Hour)
			}
			mustNative(t, applyNative(ctx, d.Store, d.file, d.Native, domain.SyncObject{ID: v.objectID()}, v, nativePhrase))
			d.check(t, kind, id, "valid")
		}
	}
}

func TestNativeAccountNoEmailAliasDeleteBeforeCreateAndRelogin(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	expiry := time.Now().UTC().Add(time.Hour)
	local := b.seed(t, "claude", "noemail", "", expiry)
	remote := a.seed(t, "claude", "noemail", "", expiry)
	a.run(t)
	b.run(t)
	rows, err := b.Store.NativeAccounts(ctx, "claude")
	if err != nil || len(rows) != 1 || rows[0].ID != local {
		t.Fatal("missing email duplicated an identical Claude refresh token")
	}
	mustNative(t, a.Native.Claude.Delete(ctx, remote))
	a.run(t)
	if accounts, err := a.Native.Claude.List(ctx); err != nil || len(accounts) != 0 {
		t.Fatal("anonymous account revived by an offline peer")
	}
	b.run(t)
	if b.Native.Claude.Select(ctx, local) == nil {
		t.Fatal("aliased account survived delete")
	}
	replayNative(t, center, nativeHistory(t, center))
	b.run(t)
	if b.Native.Claude.Select(ctx, local) == nil {
		t.Fatal("replay revived alias")
	}
	for _, kind := range []string{"agy", "claude"} {
		email := kind + "@example.test"
		v := testNativeEntry(t, backendFor(kind, b.file), kind, "deleted-first", email, "old", expiry)
		del := nativeEntry{Version: 3, Kind: kind, ID: v.ID, Email: email, CreatedAt: v.CreatedAt, DeletedAt: time.Now().UTC()}
		apply := func(entry nativeEntry) {
			mustNative(t, applyNative(ctx, b.Store, b.file, b.Native, domain.SyncObject{ID: entry.objectID()}, entry, nativePhrase))
		}
		apply(del)
		apply(v)
		id := b.seed(t, kind, "new", email, expiry)
		apply(del)
		apply(v)
		b.check(t, kind, id, "new")
	}
}

type failingNativeSecrets struct{ *secrets.FileStore }

func (failingNativeSecrets) PutAgyCredential(string, string) error {
	return errors.New("synthetic-sensitive-error")
}
func (failingNativeSecrets) PutClaudeCredential(string, string) error {
	return errors.New("synthetic-sensitive-error")
}

func TestNativeAccountStorageFailurePreservesLocal(t *testing.T) {
	_, d, _ := nativePair(t)
	for _, kind := range []string{"agy", "claude"} {
		ctx := t.Context()
		email := kind + "@example.test"
		id := d.seed(t, kind, "prior", email, time.Now().Add(time.Hour))
		entry := testNativeEntry(t, backendFor(kind, d.file), kind, id, email, "replacement", time.Now().Add(2*time.Hour))
		obj, err := encryptSecretBundle(entry, entry.objectID(), nativePhrase)
		mustNative(t, err)
		if err := ApplySecretBundle(ctx, d.Store, failingNativeSecrets{d.file}, obj, nativePhrase); !errors.Is(err, errNativeStorage) {
			t.Fatal("storage failure not sanitized")
		}
		d.check(t, kind, id, "prior")
	}
}
