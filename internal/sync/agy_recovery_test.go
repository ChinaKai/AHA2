package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/centersync"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func reopenRecovery(t *testing.T, d *nativeDevice) {
	t.Helper()
	path := d.Store.DatabasePath()
	mustNative(t, d.Store.Close())
	db, err := store.Open(t.Context(), path)
	mustNative(t, err)
	t.Cleanup(func() { db.Close() })
	d.Store = db
	d.Native = NativeManagers{}
}

func TestAgyRecoveryMillionCursor(t *testing.T) {
	ctx := t.Context()
	_, a, b := nativePair(t)
	const boundary = 1231723
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	v := testNativeEntry(t, backendFor("agy", a.file), "agy", domain.NewID("agy-account"), "lost@example.test", "old", now.Add(-time.Hour))
	obj, err := encryptSecretBundle(v, v.objectID(), nativePhrase)
	mustNative(t, err)
	obj.RemoteVersion = "1"
	mustNative(t, b.Store.MarkSyncApplied(ctx, "default", obj, now))
	mustNative(t, b.Store.UpdateSyncState(ctx, domain.SyncState{Scope: "default", Cursor: strconv.Itoa(boundary)}))
	payload, _ := json.Marshal(domain.Provider{ID: "tail", Name: "tail", CreatedAt: now, UpdatedAt: now})
	tail := domain.SyncObject{Type: TypeProvider, ID: "tail", Operation: "upsert", Payload: payload, IdempotencyKey: "tail"}
	big, _ := json.Marshal(strings.Repeat("k", 384<<10))
	var mu sync.Mutex
	var calls, bytes, normal int
	var starts []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			var req PushRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			var resp PushResponse
			for _, o := range req.Objects {
				resp.AckedKeys = append(resp.AckedKeys, o.IdempotencyKey)
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		after, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		mu.Lock()
		calls++
		p := PullResponse{Cursor: strconv.Itoa(boundary + 1)}
		if after >= boundary {
			if after == boundary {
				p.Objects = []domain.SyncObject{tail}
			}
			if limit == 100 {
				normal++
			}
		} else {
			starts = append(starts, after)
			if len(starts) > 4 {
				mu.Unlock()
				<-r.Context().Done()
				return
			}
			p.HasMore = true
			p.Cursor = strconv.Itoa(after + limit)
			p.Objects = make([]domain.SyncObject, limit)
			for i := range p.Objects {
				p.Objects[i] = domain.SyncObject{Type: "skill", ID: strconv.Itoa(after + i + 1), Operation: "upsert"}
			}
			p.Objects[0].Payload = big
		}
		data, _ := json.Marshal(p)
		bytes += len(data)
		mu.Unlock()
		_, _ = w.Write(data)
	}))
	defer server.Close()
	settings, err := b.Store.SyncSettings(ctx, "default")
	mustNative(t, err)
	settings.Endpoint = server.URL
	mustNative(t, b.Store.PutSyncSettings(ctx, settings))
	b.OnPreview = func(Preview) {}
	var phase, detail string
	b.Progress = func(p, d string, _ int) { phase, detail = p, d }
	for round := 0; round < 2; round++ {
		run, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := b.RunOnce(run)
		cancel()
		state, readErr := b.Store.SyncState(ctx, "default")
		mustNative(t, readErr)
		_, missing := b.Store.Provider(ctx, tail.ID)
		mu.Lock()
		t.Logf("round=%d GET=%d bodyBytes=%d historyAfter=%v pulls=%d cursor=%s phase=%s deadline=%t", round+1, calls, bytes, starts, normal, state.Cursor, phase, run.Err() == context.DeadlineExceeded)
		if err != nil || state.Cursor != "1231724" || missing != nil || normal != 1 || phase != "complete" || !strings.Contains(detail, "补查") || len(starts) != 5 || starts[0] != round*400 {
			t.Error("ordinary pull starved or history did not resume at its last committed page")
		}
		calls, bytes, normal, starts = 0, 0, 0, nil
		mu.Unlock()
		if round == 0 {
			reopenRecovery(t, &b)
		}
	}
}

// Use a real center with gaps in its AUTOINCREMENT sequence, as after
// pruning. The legacy handler deliberately ignores the extension.
func TestAgyRecoverySparseHistory(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{true: "legacy", false: "filtered"}[legacy], func(t *testing.T) {
			ctx := t.Context()
			_, a, b := nativePair(t)
			path := filepath.Join(t.TempDir(), "sparse.db")
			center, err := centersync.Open(ctx, path)
			mustNative(t, err)
			defer center.Close()
			mustNative(t, center.PutDeviceToken(ctx, "second", "synthetic-second"))
			var mu sync.Mutex
			var requests, volume int
			h := center.Handler()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !r.URL.Query().Has("native_until") {
					h.ServeHTTP(w, r)
					return
				}
				if legacy {
					q := r.URL.Query()
					q.Del("native_until")
					r.URL.RawQuery = q.Encode()
				}
				buf := httptest.NewRecorder()
				h.ServeHTTP(buf, r)
				mu.Lock()
				requests++
				volume += buf.Body.Len()
				mu.Unlock()
				w.WriteHeader(buf.Code)
				_, _ = w.Write(buf.Body.Bytes())
			}))
			defer server.Close()
			settings, err := b.Store.SyncSettings(ctx, "default")
			mustNative(t, err)
			settings.Endpoint = server.URL
			mustNative(t, b.Store.PutSyncSettings(ctx, settings))
			big, _ := json.Marshal(strings.Repeat("k", 512<<10))
			events := make([]centersync.Event, 200)
			for i := range events {
				id := strconv.Itoa(i + 1)
				events[i] = centersync.Event{ObjectID: id, EventID: id, ObjectType: "skill", Operation: "upsert", Version: 1, Payload: json.RawMessage("{}")}
				if i%100 == 0 {
					events[i].Payload = big
				}
			}
			_, err = center.Push(ctx, "source", events)
			mustNative(t, err)
			db, err := sql.Open("sqlite", path)
			mustNative(t, err)
			_, err = db.ExecContext(ctx, `UPDATE sqlite_sequence SET seq=1231700 WHERE name='sync_events'`)
			mustNative(t, err)
			mustNative(t, db.Close())
			_, err = center.Push(ctx, "other", events[:22])
			mustNative(t, err)
			now := time.Now().UTC()
			v := testNativeEntry(t, backendFor("agy", a.file), "agy", domain.NewID("agy-account"), "late@example.test", "late", now.Add(-time.Hour))
			obj, err := encryptSecretBundle(v, v.objectID(), nativePhrase)
			mustNative(t, err)
			var cipher string
			mustNative(t, json.Unmarshal(obj.Payload, &cipher))
			_, err = center.Push(ctx, "source", []centersync.Event{{ObjectID: obj.ID, EventID: obj.IdempotencyKey, ObjectType: obj.Type, Operation: "upsert", Version: 1, EncryptedBundle: cipher}})
			mustNative(t, err)
			e := testAgyEngine(t, b)
			e.Register(TypeSecretBundle, func(context.Context, domain.SyncObject) error { return nil })
			mustNative(t, e.Pull(ctx))
			state, err := b.Store.SyncState(ctx, "default")
			mustNative(t, err)
			if state.Cursor != "1231723" {
				t.Fatal("bad fixture")
			}
			tail, _ := json.Marshal(domain.Provider{ID: "tail", Name: "tail", CreatedAt: now, UpdatedAt: now})
			_, err = center.Push(ctx, "source", []centersync.Event{{ObjectID: "tail", EventID: "tail", ObjectType: TypeProvider, Operation: "upsert", Version: 1, Payload: tail}})
			mustNative(t, err)
			calls := 0
			b.bootstrap(t, func(tag string) (string, error) {
				calls++
				if _, err := b.Store.Provider(ctx, "tail"); err != nil || tag != "late" {
					t.Fatal("incremental pull not committed before renewal")
				}
				return syntheticNative("agy", v.Email, "ok", now.Add(time.Hour)), nil
			})
			b.run(t)
			b.check(t, "agy", v.ID, "ok")
			state, err = b.Store.SyncState(ctx, "default")
			mustNative(t, err)
			if state.Cursor != "1231724" {
				t.Fatal("history changed ordinary cursor")
			}
			mu.Lock()
			n := requests
			t.Logf("history GET=%d bodyBytes=%d cursor=%s", n, volume, state.Cursor)
			if legacy && (volume < 1<<20 || n < 3 || n > 64) || !legacy && (n != 1 || volume >= 4096) {
				t.Error("unexpected history transfer")
			}
			mu.Unlock()
			b.run(t)
			b.run(t)
			mu.Lock()
			defer mu.Unlock()
			if requests != n || calls != 1 {
				t.Error("repeated history or renewal after completion")
			}
		})
	}
}

func consumedGrant(t *testing.T, source, reader nativeDevice, entries ...nativeEntry) {
	t.Helper()
	ctx := t.Context()
	e := testAgyEngine(t, source)
	for _, v := range entries {
		obj, err := encryptSecretBundle(v, v.objectID(), nativePhrase)
		mustNative(t, err)
		_, err = e.Remote.Push(ctx, PushRequest{Scope: e.Scope, DeviceID: e.DeviceID, Objects: []domain.SyncObject{obj}})
		mustNative(t, err)
	}
	e = testAgyEngine(t, reader)
	e.Register(TypeSecretBundle, func(context.Context, domain.SyncObject) error { return nil })
	mustNative(t, e.Pull(ctx))
}

func TestAgyRecoveryOrdering(t *testing.T) {
	ctx := t.Context()
	_, a, b := nativePair(t)
	now := time.Now().UTC()
	backend := backendFor("agy", a.file)
	entry := func(tag string) nativeEntry {
		return testNativeEntry(t, backend, "agy", domain.NewID("agy-account"), tag+"@example.test", tag, now.Add(-2*time.Hour))
	}
	old, dead, stale := entry("old"), entry("dead"), entry("stale")
	current := old
	current.CredentialAt = now.Add(time.Minute)
	current.Value, _, _, _ = backend.parse(syntheticNative("agy", old.Email, "current", now.Add(-time.Hour)), old.Email, old.Label)
	consumedGrant(t, a, b, current, old, dead, stale)
	del := nativeEntry{Kind: "agy", Version: 3, ID: dead.ID, Email: dead.Email, CreatedAt: dead.CreatedAt, DeletedAt: now.Add(time.Hour)}
	fresh := stale
	fresh.CredentialAt = now.Add(2 * time.Minute)
	fresh.Value, _, _, _ = backend.parse(syntheticNative("agy", stale.Email, "new", now.Add(time.Hour)), stale.Email, stale.Label)
	publishAgy(t, a, del, fresh)
	calls := 0
	b.bootstrap(t, func(tag string) (string, error) {
		calls++
		if tag != "current" {
			t.Fatal("refreshed stale, deleted or replaced grant")
		}
		return syntheticNative("agy", current.Email, "rotated", now.Add(time.Hour)), nil
	})
	b.run(t)
	b.run(t)
	if calls != 1 || b.Native.Agy.Select(ctx, dead.ID) == nil {
		t.Fatal("revived deleted grant or repeated claim")
	}
	b.check(t, "agy", old.ID, "rotated")
	b.check(t, "agy", stale.ID, "new")
}

func TestAgyRecoveryDeleteDuringRenewal(t *testing.T) {
	ctx := t.Context()
	_, a, b := nativePair(t)
	v := testNativeEntry(t, backendFor("agy", a.file), "agy", domain.NewID("agy-account"), "gone@example.test", "before", time.Now().Add(-time.Hour))
	consumedGrant(t, a, b, v)
	calls := 0
	b.bootstrap(t, func(string) (string, error) {
		calls++
		publishAgy(t, a, nativeEntry{Version: 3, Kind: v.Kind, ID: v.ID, CreatedAt: v.CreatedAt, Email: v.Email, DeletedAt: time.Now().UTC()})
		return syntheticNative("agy", v.Email, "superseded", time.Now().Add(time.Hour)), nil
	})
	b.run(t)
	if b.Native.Agy.Select(ctx, v.ID) == nil {
		t.Fatal("installed a grant deleted during refresh")
	}
	b.run(t)
	b.run(t)
	if calls != 1 || b.Native.Agy.Select(ctx, v.ID) == nil {
		t.Fatal("revived a deleted account")
	}
}

func TestAgyRecoveryRetriesOnlyUnfinishedWork(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	now := time.Now().UTC()
	makeEntry := func(tag string) nativeEntry {
		return testNativeEntry(t, backendFor("agy", a.file), "agy", domain.NewID("agy-account"), tag+"@example.test", tag, now.Add(-time.Hour))
	}
	good, bad := makeEntry("good"), makeEntry("bad")
	consumedGrant(t, a, b, bad, good)
	settings, err := b.Store.SyncSettings(ctx, "default")
	mustNative(t, err)
	var attempts atomic.Int32
	h := center.Handler()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Do not let net/http transparently retry the simulated connection
		// loss on a reused keepalive connection.
		w.Header().Set("Connection", "close")
		if !r.URL.Query().Has("native_until") {
			h.ServeHTTP(w, r)
			return
		}
		switch attempts.Add(1) {
		case 1:
			panic(http.ErrAbortHandler)
		case 2:
			http.Error(w, "private@example.test /v1/sync/pull credential", 500)
			return
		case 3:
			_ = json.NewEncoder(w).Encode(PullResponse{Cursor: "0", HasMore: true})
			return
		}
		buf := httptest.NewRecorder()
		h.ServeHTTP(buf, r)
		var response PullResponse
		if json.Unmarshal(buf.Body.Bytes(), &response) != nil {
			t.Error("bad fixture")
			return
		}
		for i, o := range response.Objects {
			if o.ID == bad.objectID() {
				response.Objects[i].Payload = json.RawMessage(`"broken"`)
			}
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer proxy.Close()
	settings.Endpoint = proxy.URL
	mustNative(t, b.Store.PutSyncSettings(ctx, settings))
	detail := ""
	b.Progress = func(phase, msg string, _ int) {
		if strings.Contains(msg, "@") || strings.Contains(msg, "/v1/") || strings.Contains(msg, "private") || strings.Contains(msg, good.ID[len(good.ID)-8:]) {
			t.Error("unsafe status")
		}
		if phase == "complete" {
			detail = msg
		}
	}
	calls := 0
	renew := func(tag string) (string, error) {
		calls++
		if tag != "good" {
			t.Fatal("opened corrupt grant")
		}
		return syntheticNative("agy", good.Email, "repaired", now.Add(time.Hour)), nil
	}
	b.bootstrap(t, renew)
	for i := 0; i < 3; i++ {
		b.run(t)
		p, err := b.Store.AgyRecovery(ctx, settings)
		mustNative(t, err)
		if p.After != 0 || calls != 0 || !strings.Contains(detail, "尚无已完成的页") {
			t.Fatalf("round %d, requests %d, after %d, renewals %d", i+1, attempts.Load(), p.After, calls)
		}
	}
	mustNative(t, b.file.PutMany(map[string]string{DefaultPassphraseRef: "incorrect-test-phrase"}))
	b.run(t)
	if calls != 0 || !strings.Contains(detail, "口令") {
		t.Fatal("accepted incorrect passphrase")
	}
	reopenRecovery(t, &b)
	b.bootstrap(t, renew)
	mustNative(t, b.file.PutMany(map[string]string{DefaultPassphraseRef: nativePhrase}))
	b.run(t)
	b.check(t, "agy", good.ID, "repaired")
	b.run(t)
	if calls != 1 || attempts.Load() != 4 || b.Native.Agy.Select(ctx, bad.ID) == nil || !strings.Contains(detail, "口令") {
		t.Fatal("bad bundle hid a good grant or forced a rescan")
	}
}

func TestAgyRecoveryPageBudgetAndCancel(t *testing.T) {
	ctx := t.Context()
	_, _, d := nativePair(t)
	settings, err := d.Store.SyncSettings(ctx, "default")
	mustNative(t, err)
	key := domain.SyncObject{Type: TypeSecretBundle, ID: "native-account-missing", IdempotencyKey: "secret_bundle:native-account-missing:test", RemoteVersion: "1"}
	mustNative(t, d.Store.MarkSyncApplied(ctx, "default", key, time.Now()))
	mark, err := d.Store.SyncAppliedWatermark(ctx)
	mustNative(t, err)
	p, err := d.Store.StartAgyRecovery(ctx, settings, 1231723, mark, nil)
	mustNative(t, err)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		after, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		_ = json.NewEncoder(w).Encode(PullResponse{HasMore: true, Cursor: strconv.Itoa(after + 100), Objects: []domain.SyncObject{{Type: "skill"}}})
	}))
	defer server.Close()
	c := &Client{BaseURL: server.URL}
	p, err = d.scanAgyHistory(ctx, c, settings, p)
	mustNative(t, err)
	if calls.Load() != 64 || p.After != 6400 {
		t.Fatal("unbounded walk")
	}
	canceled, stop := context.WithCancel(ctx)
	defer stop()
	d.Progress = func(string, string, int) {
		if calls.Load() == 65 {
			stop()
		}
	}
	_, err = d.scanAgyHistory(canceled, c, settings, p)
	saved, readErr := d.Store.AgyRecovery(ctx, settings)
	mustNative(t, readErr)
	if !errors.Is(err, context.Canceled) || saved.After != 6500 || saved.Through != 1231723 || calls.Load() != 65 {
		t.Fatal("cancellation lost a completed page")
	}
}

// Two producing devices can send the same authenticated content key. The
// first content receipt is immutable, both delivery receipts have versions.
func TestAgyRecoveryRepeatedContentAcrossPages(t *testing.T) {
	ctx := t.Context()
	center, a, b := nativePair(t)
	now := time.Now().UTC()
	v := testNativeEntry(t, backendFor("agy", a.file), "agy", domain.NewID("agy-account"), "repeat@example.test", "same", now.Add(-time.Hour))
	consumedGrant(t, a, b, v)
	initial := centerEvents(t, center)[0]
	filler := make([]centersync.Event, 99)
	for i := range filler {
		filler[i] = centersync.Event{ObjectID: "gap", ObjectType: "skill", EventID: strconv.Itoa(i), Version: int64(i + 1), Operation: "upsert", Payload: json.RawMessage("{}")}
	}
	_, err := center.Push(ctx, "source-gap", filler)
	mustNative(t, err)
	initial.Version = 2
	_, err = center.Push(ctx, "another", []centersync.Event{initial})
	mustNative(t, err)
	e := testAgyEngine(t, b)
	e.Register(TypeSecretBundle, func(context.Context, domain.SyncObject) error { return nil })
	mustNative(t, e.Pull(ctx))
	settings, err := b.Store.SyncSettings(ctx, "default")
	mustNative(t, err)
	handler := center.Handler()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		q.Del("native_until")
		r.URL.RawQuery = q.Encode()
		handler.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	settings.Endpoint = proxy.URL
	mustNative(t, b.Store.PutSyncSettings(ctx, settings))
	calls := 0
	b.bootstrap(t, func(string) (string, error) {
		calls++
		return syntheticNative("agy", v.Email, "once", now.Add(time.Hour)), nil
	})
	b.run(t)
	b.run(t)
	if calls != 1 {
		t.Fatalf("renewed %d times", calls)
	}
	b.check(t, "agy", v.ID, "once")
}

func TestAgyRecoveryTombstoneReceiptAndHealthyAccount(t *testing.T) {
	ctx := t.Context()
	_, a, b := nativePair(t)
	now := time.Now().UTC()
	v := testNativeEntry(t, backendFor("agy", a.file), "agy", domain.NewID("agy-account"), "removed@example.test", "dead", now.Add(-time.Hour))
	del := nativeEntry{Version: 3, Kind: "agy", ID: v.ID, CreatedAt: v.CreatedAt, Email: v.Email, DeletedAt: now.Add(time.Minute)}
	consumedGrant(t, a, b, v, del)
	b.bootstrap(t, func(string) (string, error) { t.Fatal("ignored encrypted delete receipt"); return "", nil })
	b.run(t)
	if b.Native.Agy.Select(ctx, v.ID) == nil {
		t.Fatal("revived deleted grant")
	}
	// A usable local grant rules out a newer expired credential under the
	// same ID. An ordinary up-to-date device needs no history transfer.
	_, a, b = nativePair(t)
	id := a.seed(t, "agy", "healthy", "healthy@example.test", now.Add(time.Hour))
	a.run(t)
	e := testAgyEngine(t, b)
	RegisterSecretBundleHandler(e, b.Store, b.Secrets, nativePhrase)
	mustNative(t, e.Pull(ctx))
	b.Progress = func(phase, detail string, _ int) {
		if phase == "recovering" || strings.Contains(detail, "补查") {
			t.Error("unexpected history walk")
		}
	}
	b.run(t)
	b.check(t, "agy", id, "healthy")
}

func TestAgyRecoverySlowFirstPageShrinks(t *testing.T) {
	ctx := t.Context()
	_, _, d := nativePair(t)
	settings, err := d.Store.SyncSettings(ctx, "default")
	mustNative(t, err)
	key := domain.SyncObject{Type: TypeSecretBundle, ID: "native-account-missing", IdempotencyKey: "secret_bundle:native-account-missing:test", RemoteVersion: "1"}
	mustNative(t, d.Store.MarkSyncApplied(ctx, "default", key, time.Now()))
	mark, err := d.Store.SyncAppliedWatermark(ctx)
	mustNative(t, err)
	_, err = d.Store.StartAgyRecovery(ctx, settings, 101, mark, nil)
	mustNative(t, err)
	var limit atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		limit.Store(int32(n))
		if n == 100 {
			<-r.Context().Done()
			return
		}
		http.Error(w, "offline", 500)
	}))
	defer server.Close()
	client := &Client{BaseURL: server.URL}
	run, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	d.recoverSkippedAgy(run, client, settings, "101", mark, nativePhrase)
	p, err := d.Store.AgyRecovery(ctx, settings)
	mustNative(t, err)
	if limit.Load() != 100 || p.After != 0 || p.PageSize != 50 {
		t.Fatal("slow page skipped or not reduced")
	}
	reopenRecovery(t, &d)
	d.recoverSkippedAgy(ctx, client, settings, "102", mark, nativePhrase)
	if limit.Load() != 50 {
		t.Fatal("lost reduced limit")
	}
}
