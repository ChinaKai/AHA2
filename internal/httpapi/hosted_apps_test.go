package httpapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hostedapp"
	"github.com/coder/websocket"
)

// A blocked duplex pipe models docker exec when the guest is idle on stdout
// and no longer consuming stdin. Wait must never overlap either operation.
type blockedGuest struct {
	net.Conn
	writing chan struct{}
	reading chan struct{}
	waited  chan bool
	active  atomic.Int32
}

func (b *blockedGuest) Read(data []byte) (int, error) {
	b.active.Add(1)
	defer b.active.Add(-1)
	select {
	case <-b.reading:
	default:
		close(b.reading)
	}
	return b.Conn.Read(data)
}
func (b *blockedGuest) Write(data []byte) (int, error) {
	b.active.Add(1)
	defer b.active.Add(-1)
	close(b.writing)
	return b.Conn.Write(data)
}
func (b *blockedGuest) Wait() error {
	b.waited <- b.active.Load() == 0
	return nil
}

type appFixture struct {
	blocked *blockedGuest
	started bool
	input   chan appInput
}

func (f *appFixture) Location() string { return "linux" }
func (f *appFixture) Running(context.Context, hostedapp.Instance) (bool, error) {
	return f.started, nil
}
func (f *appFixture) Prepare(context.Context, hostedapp.Instance, bool) error { return nil }
func (f *appFixture) Start(context.Context, hostedapp.Instance) error         { f.started = true; return nil }
func (f *appFixture) Stop(context.Context, hostedapp.Instance) error          { f.started = false; return nil }
func (f *appFixture) Connect(ctx context.Context, _ hostedapp.Instance) (hostedapp.Pipe, error) {
	if !f.started {
		return nil, hostedapp.ErrStopped
	}
	a, b := net.Pipe()
	if f.blocked != nil {
		f.blocked.Conn = a
		context.AfterFunc(ctx, func() { b.Close() })
		return f.blocked, nil
	}
	context.AfterFunc(ctx, func() { b.Close() })
	go func() {
		var frame bytes.Buffer
		jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 1280, 800)), nil)
		binary.Write(b, binary.BigEndian, uint32(frame.Len()))
		b.Write(frame.Bytes())
		decoder := json.NewDecoder(b)
		for {
			var input appInput
			if decoder.Decode(&input) != nil {
				return
			}
			f.input <- input
		}
	}()
	return a, nil
}

func TestHostedAppOwnerStream(t *testing.T) {
	for _, why := range []string{"logout", "expiry", "stop", "password", "shutdown", "disconnect", "blocked"} {
		t.Run(why, func(t *testing.T) { testHostedAppStream(t, why) })
	}
}

func testHostedAppStream(t *testing.T, reason string) {
	ttl := time.Hour
	if reason == "expiry" {
		ttl = 4 * time.Second
	}
	db, err := currentSchemaStoreTemplate.Open(t.Context(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := New(Config{Store: db, Auth: auth.NewService(db, "setup-test", ttl), App: app.NewService(db, nil, app.StubExecutor{})})
	fixture := &appFixture{input: make(chan appInput, 1)}
	if reason == "blocked" {
		fixture.blocked = &blockedGuest{writing: make(chan struct{}), reading: make(chan struct{}), waited: make(chan bool, 1)}
	}
	service.hostedApps = hostedapp.New(db.DataDir(), fixture)
	server := httptest.NewServer(service.Handler())
	defer server.Close()
	client := newCookieClient(t)
	base := server.URL + "/api/v1/apps"
	post := func(path, csrf string, body any, status int) hostedapp.Instance {
		t.Helper()
		r := requestJSON(t, client, "POST", base+path, body, csrf)
		defer r.Body.Close()
		if r.StatusCode != status {
			t.Fatalf("%s: %d want %d", path, r.StatusCode, status)
		}
		var i hostedapp.Instance
		json.NewDecoder(r.Body).Decode(&i)
		return i
	}
	data := map[string]string{"name": "one", "template": "editor"}
	post("", "", data, 401)
	csrf := registerOwner(t, client, server.URL)
	post("", "", data, 403)
	post("", csrf, map[string]string{"image": "arbitrary", "template": "editor", "name": "one"}, 400)
	first := post("", csrf, data, 201)
	second := post("", csrf, data, 201)
	post("/"+first.ID+"/start", csrf, struct{}{}, 200)
	post("/"+first.ID+"/exec", csrf, struct{}{}, 400)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dial := func(origin, id, proof string) *websocket.Conn {
		t.Helper()
		c, r, err := websocket.Dial(ctx, base+"/"+first.ID+"/stream", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {origin}}})
		if origin != server.URL {
			if err == nil || r == nil || r.StatusCode != 403 {
				t.Fatal("origin accepted")
			}
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		raw, _ := json.Marshal(map[string]string{"id": id, "csrf": proof})
		if err = c.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatal(err)
		}
		return c
	}
	denied := func(c *websocket.Conn) {
		t.Helper()
		if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("unexpected response %v", err)
		}
	}
	dial("", first.ID, csrf)
	dial("https://example.org", first.ID, csrf)
	denied(dial(server.URL, second.ID, csrf))
	denied(dial(server.URL, first.ID, "bad"))
	live := dial(server.URL, first.ID, csrf)
	if b := fixture.blocked; b != nil {
		if err := live.Write(ctx, websocket.MessageText, []byte(`{"type":"heartbeat"}`)); err != nil {
			t.Fatal(err)
		}
		for _, entered := range []chan struct{}{b.reading, b.writing} {
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("worker not started")
			}
		}
		finished := make(chan struct{})
		go func() { service.CloseAppViews(); close(finished) }()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Fatal("draining blocked guest timed out")
		}
		select {
		case clean := <-b.waited:
			if !clean {
				t.Fatal("Wait overlapped guest I/O")
			}
		default:
			t.Fatal("child was not reaped")
		}
		return
	}
	if k, _, err := live.Read(ctx); err != nil || k != websocket.MessageBinary {
		t.Fatal("expected image", err)
	}
	other := dial(server.URL, first.ID, csrf)
	if kind, _, err := other.Read(ctx); err != nil || kind != websocket.MessageBinary {
		t.Fatal("second view", err)
	}
	other.CloseNow()
	for _, event := range []struct {
		raw  string
		want appInput
	}{
		{`{"type":"text","text":"Case ABC xyZ 甲"}`, appInput{Type: "text", Text: "Case ABC xyZ 甲"}},
		{`{"type":"key","code":38,"down":true}`, appInput{Type: "key", Code: 38, Down: true}},
	} {
		if err = live.Write(ctx, websocket.MessageText, []byte(event.raw)); err != nil {
			t.Fatal(err)
		}
		select {
		case e := <-fixture.input:
			if e != event.want {
				t.Fatal(e)
			}
		case <-ctx.Done():
			t.Fatal("input missing")
		}
	}
	switch reason {
	case "password":
		changed := requestJSON(t, client, "POST", server.URL+"/api/v1/auth/password", map[string]string{"current_password": "correct-horse-battery", "new_password": "new-test-password"}, csrf)
		changed.Body.Close()
		if changed.StatusCode != 200 {
			t.Fatal(changed.StatusCode)
		}
	case "shutdown":
		service.CloseAppViews()
	case "disconnect":
		live.CloseNow()
		deadline := time.Now().Add(2 * time.Second)
		for {
			again := dial(server.URL, first.ID, csrf)
			kind, _, err := again.Read(ctx)
			if err == nil && kind == websocket.MessageBinary {
				again.CloseNow()
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("disconnect left the lease busy")
			}
			time.Sleep(20 * time.Millisecond)
		}
	case "logout":
		logout := requestJSON(t, client, "POST", server.URL+"/api/v1/auth/logout", struct{}{}, csrf)
		logout.Body.Close()
	case "stop":
		post("/"+first.ID+"/stop", csrf, struct{}{}, 200)
	}
	if _, _, err = live.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("stream still active after", reason)
	}
}

func TestHostedAppInput(t *testing.T) {
	for _, raw := range []string{`{"type":"view","desktop":false}`, `{"type":"move","x":0,"y":0}`, `{"type":"key","code":13,"down":false}`, `{"type":"button","x":1279,"y":799,"down":true,"code":1}`, `{"type":"text","text":"文字"}`, `{"type":"release"}`} {
		if _, ok := decodeAppInput([]byte(raw)); !ok {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{`{"type":"move","x":1280,"y":0}`, `{"type":"key","code":13}`, `{"type":"button","x":0,"down":true,"code":1}`, `{"type":"heartbeat","text":"x"}`, `{"type":"view","desktop":null}`, `{"type":"release","down":false}`, `{"type":"button","code":-1}`, `{"type":"clipboard"}`, `{"type":"view","port":80}`, `{"type":"key","code":32}{}`, `{"type":"text","text":"\n"}`} {
		if _, ok := decodeAppInput([]byte(raw)); ok {
			t.Fatal(raw)
		}
	}
}

// Model the observed durations, without assuming which WSL command stalled.
// The driver reports stopped only after the last check actually completes.
type wslInventoryFixture struct {
	*appFixture
	armed      bool
	calls      atomic.Int32
	finalDelay time.Duration
	finalError error
}

func (*wslInventoryFixture) Location() string { return "wsl" }

func (f *wslInventoryFixture) Running(ctx context.Context, i hostedapp.Instance) (bool, error) {
	if !f.armed {
		return false, nil
	}
	delay, failure := f.finalDelay, f.finalError
	switch f.calls.Add(1) {
	case 1:
		delay, failure = 7*time.Second, nil
	case 2, 3:
		delay = time.Minute
	}
	select {
	case <-ctx.Done():
		return false, hostedapp.ErrTimeout
	case <-time.After(delay):
		return false, failure
	}
}

func TestHostedAppWSLReturnAfterCancellation(t *testing.T) {
	for _, outcome := range []string{"recovered", "persistent", "dependency"} {
		t.Run(outcome, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				f := &wslInventoryFixture{appFixture: &appFixture{}, finalDelay: 818 * time.Millisecond}
				want, problem := "stopped", ""
				switch outcome {
				case "persistent":
					f.finalDelay = time.Minute
					want, problem = "error", "app_timeout"
				case "dependency":
					f.finalError = hostedapp.ErrWSL
					want, problem = "error", "app_wsl"
				}
				m := hostedapp.New(dir, f)
				defer m.Shutdown()
				s := &Server{hostedApps: m}
				ctx := context.WithValue(t.Context(), sessionContextKey{}, domain.Session{OwnerID: "owner"})
				editor := func(owner string) string {
					i, err := m.Create(owner, "sample", "editor")
					if err != nil {
						t.Fatal(err)
					}
					if err = m.Start(ctx, owner, i.ID); err != nil {
						t.Fatal(err)
					}
					if err = m.Stop(ctx, owner, i.ID); err != nil {
						t.Fatal(err)
					}
					return i.ID
				}
				id := editor("owner")
				other := editor("other")
				f.armed = true
				read := func(ctx context.Context, query string) hostedapp.Status {
					r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/apps"+query, nil)
					w := httptest.NewRecorder()
					s.listHostedApps(w, r)
					var body struct{ Instances []hostedapp.Status }
					if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Instances) != 1 || body.Instances[0].ID != id {
						t.Errorf("unexpected inventory: %d %+v", w.Code, body.Instances)
						return hostedapp.Status{}
					}
					return body.Instances[0]
				}
				departing, cancel := context.WithCancel(ctx)
				defer cancel()
				left, kept := make(chan hostedapp.Status, 1), make(chan hostedapp.Status, 1)
				go func() { left <- read(departing, "") }()
				go func() { kept <- read(ctx, "") }()
				synctest.Wait()
				time.Sleep(2633 * time.Millisecond)
				cancel()
				if item := <-left; item.Problem != "app_timeout" {
					t.Fatal(item)
				}
				if item := <-kept; item.State != "stopped" || f.calls.Load() != 1 {
					t.Fatal(item, f.calls.Load())
				}
				time.Sleep(16 * time.Second)
				start := time.Now()
				if item := read(ctx, "?summary=1"); item.State != "checking" || item.Problem != "" || f.calls.Load() != 1 || time.Since(start) != 0 {
					t.Fatalf("metadata waited %v or claimed status: %+v, calls=%d", time.Since(start), item, f.calls.Load())
				}
				if item := read(ctx, ""); item.Problem != "app_timeout" || time.Since(start) != 14*time.Second || f.calls.Load() != 3 {
					t.Fatal(item, time.Since(start), f.calls.Load())
				}
				time.Sleep(2 * time.Second)
				f.armed = false
				editor("owner") // outside the requested retry set
				f.armed = true
				results := make(chan hostedapp.Status, 6)
				start = time.Now()
				for range 6 {
					go func() { results <- read(ctx, "?retry="+id+"&retry="+other) }()
				}
				for range 6 {
					if item := <-results; item.State != want || item.Problem != problem {
						t.Fatal(item)
					}
				}
				if elapsed := time.Since(start); elapsed != min(f.finalDelay, 10*time.Second) || f.calls.Load() != 4 {
					t.Fatal("retry exceeded one shared check", elapsed, f.calls.Load())
				}
			})
		})
	}
}

func TestHostedAppPurgeErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{hostedapp.ErrVolumeInUse, http.StatusConflict, "app_volume_in_use"},
		{hostedapp.ErrPurgeFailed, http.StatusServiceUnavailable, "app_purge_failed"},
		{hostedapp.ErrDocker, http.StatusServiceUnavailable, "app_docker"},
		{hostedapp.ErrConflict, http.StatusConflict, "app_ownership"},
	} {
		w := httptest.NewRecorder()
		appError(w, tc.err)
		var body struct {
			Error string `json:"error"`
		}
		if w.Code != tc.status || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error != tc.code {
			t.Errorf("%v: status %d code %q", tc.err, w.Code, body.Error)
		}
	}
}
