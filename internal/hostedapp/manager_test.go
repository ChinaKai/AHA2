package hostedapp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type fakeRuntime struct {
	running map[string]bool
	volumes map[string]bool
	fail    error
}

func (f *fakeRuntime) Location() string { return "linux" }
func (f *fakeRuntime) Running(_ context.Context, i Instance) (bool, error) {
	return f.running[i.ID], f.fail
}
func (f *fakeRuntime) Prepare(_ context.Context, i Instance, prepared bool) error {
	if prepared && !f.volumes[i.ID] {
		return ErrConflict
	}
	f.volumes[i.ID] = true
	return nil
}
func (f *fakeRuntime) Start(_ context.Context, i Instance) error { f.running[i.ID] = true; return nil }
func (f *fakeRuntime) Stop(_ context.Context, i Instance) error  { delete(f.running, i.ID); return nil }
func (f *fakeRuntime) Connect(ctx context.Context, i Instance) (Pipe, error) {
	if !f.running[i.ID] {
		return nil, ErrStopped
	}
	pipe, peer := net.Pipe()
	context.AfterFunc(ctx, func() { peer.Close() })
	return pipe, nil
}

func TestLifecycle(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	driver := &fakeRuntime{running: map[string]bool{}, volumes: map[string]bool{}}
	m := New(dir, driver)
	a, err := m.Create("owner", "Notes", "editor")
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Create("owner", "Notes", "editor")
	if err != nil || a.ID == b.ID {
		t.Fatal("independent instances", err)
	}
	if _, err := m.Create("owner", "x", "user/image"); err != ErrInvalid {
		t.Fatal(err)
	}
	if err = m.Start(ctx, "other", a.ID); err != ErrUnknown {
		t.Fatal(err)
	}
	if err = m.Stop(ctx, "owner", "../"+a.ID); err != ErrUnknown {
		t.Fatal(err)
	}
	if _, err = m.Open(ctx, "owner", a.ID); err != ErrStopped {
		t.Fatal(err)
	}
	driver.fail = ErrDocker
	if err = m.Start(ctx, "owner", a.ID); err != ErrDocker {
		t.Fatal(err)
	}
	driver.fail = nil
	for _, id := range []string{a.ID, b.ID, a.ID} {
		if err = m.Start(ctx, "owner", id); err != nil {
			t.Fatal(err)
		}
	}
	first, err := m.Open(ctx, "owner", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Open(ctx, "owner", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
	other, err := m.Open(ctx, "owner", b.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	first.Close()
	if !driver.running[a.ID] {
		t.Fatal("closing the view stopped the application")
	}
	again, err := m.Open(ctx, "owner", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Stop(ctx, "owner", a.ID); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(again.Context.Err(), context.Canceled) || other.Context.Err() != nil {
		t.Fatal("stop crossed instances")
	}
	again.Close()
	m = New(dir, driver)
	if list, err := m.List(ctx, "other"); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if list, err := m.List(ctx, "owner"); err != nil || len(list) != 2 {
		t.Fatal(list, err)
	}
	if err = m.Start(ctx, "owner", a.ID); err != nil {
		t.Fatal(err)
	}
	delete(driver.running, a.ID)
	delete(driver.volumes, a.ID)
	if err = m.Start(ctx, "owner", a.ID); err != ErrConflict {
		t.Fatal(err)
	}
}

func TestDockerBoundary(t *testing.T) {
	i := Instance{strings.Repeat("1", 32), "--privileged", "editor"}
	args := runArgs(i, "sha256:test")
	for _, bad := range []string{"--privileged", "--publish", "--volume", "--device", "--pid", "--env", "--security-opt=seccomp=unconfined"} {
		if slices.Contains(args, bad) {
			t.Fatal(bad)
		}
	}
	for _, pair := range []string{"--network none", "--user 1000:1000", "--cap-drop ALL", "--security-opt no-new-privileges", "--read-only", "--mount type=volume,source=" + volume(i) + ",target=/home/app"} {
		if !strings.Contains(strings.Join(args, " "), pair) {
			t.Fatal(pair)
		}
	}
	if _, err := buildContext(); err != nil {
		t.Fatal(err)
	}
}

func TestFrameBoundary(t *testing.T) {
	for _, dims := range [][2]int{{1280, 800}, {1920, 800}, {0, 0}} {
		var src, packet bytes.Buffer
		if dims[0] > 0 {
			jpeg.Encode(&src, image.NewGray(image.Rect(0, 0, dims[0], dims[1])), nil)
		} else {
			src.WriteString("<html>")
		}
		binary.Write(&packet, binary.BigEndian, uint32(src.Len()))
		packet.Write(src.Bytes())
		if _, err := ReadFrame(&packet); (err == nil) != (dims[0] == 1280) {
			t.Fatal(dims, err)
		}
	}
	if _, err := ReadFrame(bytes.NewReader([]byte{255, 255, 255, 255})); err != ErrStream {
		t.Fatal(err)
	}
}

type pausedStatus struct {
	*fakeRuntime
	reading chan struct{}
	resume  chan struct{}
}

func (f *pausedStatus) Running(ctx context.Context, i Instance) (bool, error) {
	close(f.reading)
	<-f.resume
	return true, nil
}

func TestListingDoesNotReserveInput(t *testing.T) {
	f := &pausedStatus{&fakeRuntime{running: map[string]bool{}}, make(chan struct{}), make(chan struct{})}
	m := New(t.TempDir(), f)
	item, err := m.Create("owner", "sample", "editor")
	if err != nil {
		t.Fatal(err)
	}
	f.running[item.ID] = true
	done := make(chan error, 1)
	go func() { _, err := m.List(t.Context(), "owner"); done <- err }()
	<-f.reading
	view, err := m.Open(t.Context(), "owner", item.ID)
	close(f.resume)
	if err != nil {
		t.Fatal(err)
	}
	view.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestStopDrainsBeforeReopen(t *testing.T) {
	f := &fakeRuntime{running: map[string]bool{}, volumes: map[string]bool{}}
	m := New(t.TempDir(), f)
	i, err := m.Create("owner", "sample", "editor")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err = m.Start(ctx, "owner", i.ID); err != nil {
		t.Fatal(err)
	}
	old, err := m.Open(ctx, "owner", i.ID)
	if err != nil {
		t.Fatal(err)
	}
	entered, drain := make(chan struct{}), make(chan struct{})
	go old.Serve(func() {
		close(entered)
		<-old.Context.Done()
		<-drain
	})
	<-entered
	stopped := make(chan error, 1)
	go func() { stopped <- m.Stop(ctx, "owner", i.ID) }()
	select {
	case <-old.Context.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not interrupt")
	}
	select {
	case <-stopped:
		t.Fatal("returned during old I/O")
	default:
	}
	close(drain)
	select {
	case err = <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stop deadlocked")
	}
	if err = m.Start(ctx, "owner", i.ID); err != nil {
		t.Fatal(err)
	}
	next, err := m.Open(ctx, "owner", i.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	old.Close()
	m.mu.Lock()
	registered := next.slot.views[next]
	m.mu.Unlock()
	if !registered || next.Context.Err() != nil {
		t.Fatal("late close removed new view")
	}
}

func TestStartRollbackUsesOnlyStartedID(t *testing.T) {
	for _, reason := range []string{"ok", "start", "ready", "cancel", "cleanup"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			id := strings.Repeat("a", 64)
			var ops []string
			got := startAndWait(ctx, id, func(c context.Context, args ...string) error {
				ops = append(ops, args[0])
				if !slices.Contains(args, id) {
					t.Fatal("unexpected target", args)
				}
				switch args[0] {
				case "start":
					if reason == "start" {
						cancel()
						return ErrDocker
					}
				case "exec":
					if reason == "cancel" {
						cancel()
					}
					if reason == "ready" || reason == "cleanup" {
						return ErrDocker
					}
				case "stop":
					if deadline, ok := c.Deadline(); !ok || time.Until(deadline) > 9*time.Second || c.Err() != nil {
						t.Fatal("cleanup must be bounded and independent")
					}
					if reason == "cleanup" {
						return ErrDocker
					}
				default:
					t.Fatal(args)
				}
				return nil
			})
			want := ErrLaunch
			if reason == "ok" {
				want = nil
			}
			if reason == "cleanup" {
				want = ErrCleanup
			}
			if got != want || slices.Contains(ops, "stop") != (reason != "ok") {
				t.Fatal(got, ops)
			}
		})
	}
}

func TestDamagedMetadataDoesNotHideOtherApps(t *testing.T) {
	m := New(t.TempDir(), &fakeRuntime{})
	item, err := m.Create("owner", "sample", "editor")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(m.dir, strings.Repeat("a", 32)+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := m.List(t.Context(), "owner")
	if err != ErrStorage || len(list) != 1 || list[0].ID != item.ID {
		t.Fatal(list, err)
	}
}

type slowProbe struct {
	*fakeRuntime
	slow string
	fast chan struct{}
}

func (f *slowProbe) Running(ctx context.Context, i Instance) (bool, error) {
	if i.ID == f.slow {
		select {
		case <-f.fast:
			return false, ErrDocker
		case <-ctx.Done():
			return false, ErrLaunch
		}
	}
	close(f.fast)
	return true, nil
}
func TestSlowProbeDoesNotBlockAnotherInstance(t *testing.T) {
	f := &slowProbe{fakeRuntime: &fakeRuntime{}, fast: make(chan struct{})}
	m := New(t.TempDir(), f)
	a, _ := m.Create("owner", "a", "editor")
	b, _ := m.Create("owner", "b", "editor")
	f.slow = min(a.ID, b.ID)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	list, err := m.List(ctx, "owner")
	if err != nil || ctx.Err() != nil || len(list) != 2 || list[0].Problem != "app_docker" || list[1].State != "running" {
		t.Fatal(list, err)
	}
}

func TestBuildFailureClassification(t *testing.T) {
	for _, msg := range []string{"exit code: 42", "returned a non-zero code: 42", "AHA2_WECHAT_DIGEST_CHANGED", "connection refused"} {
		var d buildDiagnostic
		for i := 0; i < len(msg); i++ {
			d.Write([]byte(msg[i : i+1]))
		}
		if d.integrity != (msg != "connection refused") {
			t.Fatal(msg)
		}
	}
}

// Probe tests must use records that have actually crossed the preparation
// boundary. Creating a WSL editor alone should never start the distro.
func preparedEditor(t *testing.T, m *Manager, name string) Instance {
	t.Helper()
	i, err := m.Create("owner", name, "editor")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.save(record{Instance: i, Owner: "owner", Prepared: true}); err != nil {
		t.Fatal(err)
	}
	return i
}

type wslProbe struct {
	*fakeRuntime
	calls atomic.Int32
	gate  chan struct{}
}

func (*wslProbe) Location() string { return "wsl" }
func (w *wslProbe) Running(ctx context.Context, _ Instance) (bool, error) {
	w.calls.Add(1)
	select {
	case <-w.gate:
		return true, nil
	case <-ctx.Done():
		return false, ErrWSL
	}
}

func TestConcurrentAppListsShareWSLProbes(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		f := &wslProbe{fakeRuntime: &fakeRuntime{}, gate: make(chan struct{})}
		m := New(dir, f)
		for _, name := range []string{"a", "b", "c"} {
			preparedEditor(t, m, name)
		}

		results := make(chan []Status, 5)
		for range 5 {
			go func() {
				items, err := m.List(t.Context(), "owner")
				if err != nil {
					t.Error(err)
				}
				results <- items
			}()
		}
		synctest.Wait()
		if n := f.calls.Load(); n != 2 {
			t.Fatalf("concurrent WSL checks = %d, want 2", n)
		}
		close(f.gate)
		for range 5 {
			items := <-results
			if len(items) != 3 {
				t.Fatal(items)
			}
			for _, item := range items {
				if item.State != "running" {
					t.Fatal(item)
				}
			}
		}
		if n := f.calls.Load(); n != 3 {
			t.Fatalf("five pages made %d checks, want 3", n)
		}
		// No stale cache on a later request. A stalled WSL command has a distinct
		// diagnosis from a missing installation.
		f.gate = make(chan struct{})
		items, err := m.List(t.Context(), "owner")
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.Problem != "app_timeout" {
				t.Fatal(item)
			}
		}
	})
}

type timedStatus struct {
	*fakeRuntime
	location string
	delay    time.Duration
	failure  error
	calls    atomic.Int32
}

func (f *timedStatus) Location() string { return f.location }
func (f *timedStatus) Running(ctx context.Context, i Instance) (bool, error) {
	f.calls.Add(1)
	select {
	case <-time.After(f.delay):
		return f.running[i.ID], f.failure
	case <-ctx.Done():
		return false, ErrWSL
	}
}

func TestWSLColdList(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		const cold = 5720 * time.Millisecond
		f := &timedStatus{fakeRuntime: &fakeRuntime{running: map[string]bool{}}, location: "wsl", delay: cold}
		m := New(dir, f)
		defer m.Shutdown()
		for _, name := range []string{"A", "B"} {
			preparedEditor(t, m, name)
		}
		// A page leaving must not cancel the shared boot for the remaining pages.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		gone := make(chan struct{})
		go func() { defer close(gone); m.List(ctx, "owner") }()
		results := make(chan []Status, 6)
		start := time.Now()
		for range 6 {
			go func() {
				list, err := m.List(t.Context(), "owner")
				if err != nil {
					t.Error(err)
				}
				results <- list
			}()
		}
		synctest.Wait()
		cancel()
		<-gone
		if time.Since(start) != 0 {
			t.Fatal("canceled page waited on WSL")
		}
		for range 6 {
			got := <-results
			if len(got) != 2 || got[0].State != "stopped" || got[1].State != "stopped" {
				t.Fatalf("after %v, cold list = %+v, want two stopped editors", time.Since(start), got)
			}
		}
		if time.Since(start) != cold || f.calls.Load() != 2 {
			t.Fatal(time.Since(start), f.calls.Load())
		}

		// A new hot read must get a fresh result and keep the normal deadline.
		f.delay = time.Minute
		start = time.Now()
		got, err := m.List(t.Context(), "owner")
		if err != nil || len(got) != 2 || got[0].Problem != "app_timeout" || got[1].Problem != "app_timeout" || time.Since(start) != 5*time.Second {
			t.Fatal(time.Since(start), got, err)
		}
		time.Sleep(time.Minute)
		f.delay = cold
		f.running[got[0].ID] = true
		got, err = m.List(t.Context(), "owner")
		if err != nil || len(got) != 2 || got[0].State != "running" || got[1].State != "stopped" || f.calls.Load() != 6 {
			t.Fatal("after idle", got, err, f.calls.Load())
		}
	})
}

func TestStatusDeadlinesAndDependencyErrors(t *testing.T) {
	for _, tc := range []struct {
		name, location string
		delay          time.Duration
		err            error
		want           string
		elapsed        time.Duration
	}{
		{"wsl hung", "wsl", time.Minute, nil, "app_timeout", 14 * time.Second},
		{"linux hung", "linux", time.Minute, nil, "app_timeout", 5 * time.Second},
		{"missing WSL", "wsl", 847 * time.Millisecond, ErrWSL, "app_wsl", 847 * time.Millisecond},
		{"missing Docker", "wsl", time.Second, ErrDocker, "app_docker", time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				f := &timedStatus{fakeRuntime: &fakeRuntime{}, location: tc.location, delay: tc.delay, failure: tc.err}
				m := New(dir, f)
				defer m.Shutdown()
				preparedEditor(t, m, "sample")
				start := time.Now()
				items, err := m.List(t.Context(), "owner")
				wantCalls := int32(1)
				if tc.location == "wsl" && tc.want == "app_timeout" {
					wantCalls = 2
				}
				if err != nil || len(items) != 1 || items[0].Problem != tc.want || time.Since(start) != tc.elapsed || f.calls.Load() != wantCalls {
					t.Fatal(time.Since(start), items, err, f.calls.Load())
				}
			})
		})
	}
}

func TestShutdownCancelsColdWSLProbes(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		f := &wslProbe{fakeRuntime: &fakeRuntime{}, gate: make(chan struct{})}
		m := New(dir, f)
		preparedEditor(t, m, "sample")
		start := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			m.List(t.Context(), "owner")
		}()
		synctest.Wait()
		m.Shutdown()
		<-done
		if time.Since(start) != 0 || f.calls.Load() != 1 {
			t.Fatal("shutdown waited for the probe deadline or kicked off a retry")
		}
	})
}

func TestNewWSLEditorDoesNotWakeDistro(t *testing.T) {
	dir := t.TempDir()
	f := &timedStatus{fakeRuntime: &fakeRuntime{}, location: "wsl", failure: ErrWSL}
	m := New(dir, f)
	i, err := m.Create("owner", "fresh", "editor")
	if err != nil {
		t.Fatal(err)
	}
	for _, manager := range []*Manager{m, New(dir, f)} {
		items, err := manager.List(t.Context(), "owner")
		if err != nil || len(items) != 1 || items[0].State != "stopped" || items[0].Problem != "" || f.calls.Load() != 0 {
			t.Fatalf("cold list: %v %v, %d probes", items, err, f.calls.Load())
		}
	}
	if err := m.Start(t.Context(), "owner", i.ID); err != ErrWSL {
		t.Fatal(err)
	}
	items, err := m.List(t.Context(), "owner")
	if err != nil || len(items) != 1 || items[0].Problem != "app_wsl" || f.calls.Load() != 2 {
		t.Fatal("failed start hidden", items, err, f.calls.Load())
	}
	// Old or restored metadata provides no positive proof of a fresh app.
	if err := m.save(record{Instance: i, Owner: "owner"}); err != nil {
		t.Fatal(err)
	}
	f.failure = nil
	f.running = map[string]bool{i.ID: true}
	items, err = New(dir, f).List(t.Context(), "owner")
	if err != nil || len(items) != 1 || items[0].State != "running" {
		t.Fatal("missed existing container", items, err)
	}
}

type recoveringWSL struct {
	*fakeRuntime
	calls  atomic.Int32
	second error
}

func (*recoveringWSL) Location() string { return "wsl" }
func (f *recoveringWSL) Running(ctx context.Context, i Instance) (bool, error) {
	if f.calls.Add(1) == 1 {
		select {
		case <-ctx.Done():
			return false, ErrTimeout
		case <-time.After(10 * time.Second):
			return false, ErrTimeout // docker.short
		}
	}
	select {
	case <-time.After(350 * time.Millisecond):
		return f.running[i.ID], f.second
	case <-ctx.Done():
		return false, ErrTimeout
	}
}

func TestWSLColdTimeoutRecovery(t *testing.T) {
	for _, outcome := range []string{"recover", "dependency", "cancel", "shutdown", "stop", "start"} {
		t.Run(outcome, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				f := &recoveringWSL{fakeRuntime: &fakeRuntime{running: map[string]bool{}, volumes: map[string]bool{}}}
				m := New(dir, f)
				defer m.Shutdown()
				if outcome == "start" {
					i, err := m.Create("owner", "new", "editor")
					if err != nil {
						t.Fatal(err)
					}
					started := make(chan error, 1)
					go func() { started <- m.Start(t.Context(), "owner", i.ID) }()
					synctest.Wait()
					items, err := m.List(t.Context(), "owner")
					if err != nil || len(items) != 1 || items[0].State != "busy" || f.calls.Load() != 1 {
						t.Fatal("probed during first start", items, err, f.calls.Load())
					}
					if err := m.Stop(t.Context(), "owner", i.ID); err != ErrBusy {
						t.Fatal(err)
					}
					if err := <-started; err != nil || !f.running[i.ID] || f.calls.Load() != 2 {
						t.Fatal(err, f.calls.Load())
					}
					return
				}
				i := preparedEditor(t, m, "prepared")
				f.running[i.ID] = true
				if outcome == "dependency" {
					f.second = ErrWSL
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				results := make(chan Status, 6)
				start := time.Now()
				for range 6 {
					go func() {
						items, err := m.List(ctx, "owner")
						if err != nil || len(items) != 1 {
							t.Error(items, err)
							results <- Status{}
							return
						}
						results <- items[0]
					}()
				}
				synctest.Wait()
				time.Sleep(9 * time.Second)
				switch outcome {
				case "cancel":
					cancel()
				case "shutdown":
					m.Shutdown()
				case "stop":
					if err := m.Stop(t.Context(), "owner", i.ID); err != nil {
						t.Fatal(err)
					}
				}
				for range 6 {
					item := <-results
					switch outcome {
					case "recover":
						if item.State != "running" || item.Problem != "" {
							t.Fatal(item)
						}
					case "dependency":
						if item.Problem != "app_wsl" {
							t.Fatal(item)
						}
					case "stop":
						if item.State != "busy" {
							t.Fatal("stale state", item)
						}
					default:
						if item.Problem != "app_timeout" || time.Since(start) != 9*time.Second {
							t.Fatal(item, time.Since(start))
						}
					}
				}
				if outcome == "recover" || outcome == "dependency" {
					if time.Since(start) != 10350*time.Millisecond || f.calls.Load() != 2 {
						t.Fatal(time.Since(start), f.calls.Load())
					}
				} else {
					time.Sleep(10 * time.Second)
					if f.calls.Load() != 1 {
						t.Fatal("unwanted follow-up", f.calls.Load())
					}
					if outcome == "stop" {
						items, err := m.List(t.Context(), "owner")
						if err != nil || len(items) != 1 || items[0].State != "stopped" {
							t.Fatal("not refreshed after stop", items, err)
						}
					}
				}
			})
		})
	}
}

func TestWSLQueueAndRecoveryShareDeadline(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		f := &timedStatus{fakeRuntime: &fakeRuntime{}, location: "wsl", delay: time.Minute}
		m := New(dir, f)
		defer m.Shutdown()
		for _, name := range []string{"A", "B", "C"} {
			preparedEditor(t, m, name)
		}
		start := time.Now()
		items, err := m.List(t.Context(), "owner")
		// Two checks and their retries fill both slots for 14s. The
		// third gets the final second, without a fresh retry budget.
		if err != nil || len(items) != 3 || time.Since(start) != 15*time.Second || f.calls.Load() != 5 {
			t.Fatal(err, items, time.Since(start), f.calls.Load())
		}
		for _, item := range items {
			if item.Problem != "app_timeout" || item.State != "error" {
				t.Fatal(item)
			}
		}
	})
}

func TestWSLPageReadsKeepFreshAppsLocal(t *testing.T) {
	f := &timedStatus{fakeRuntime: &fakeRuntime{}, location: "wsl", failure: ErrDocker}
	m := New(t.TempDir(), f)
	defer m.Shutdown()
	i, err := m.Create("owner", "local", "editor")
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []struct {
		summary bool
		retry   []string
	}{
		{true, nil}, {false, []string{i.ID, i.ID}},
	} {
		items, err := m.ListForPage(t.Context(), "owner", query.summary, query.retry)
		if err != nil || len(items) != 1 || items[0].State != "stopped" || f.calls.Load() != 0 {
			t.Fatal(items, err, f.calls.Load())
		}
	}
	if _, err := m.ListForPage(t.Context(), "owner", false, []string{"../" + i.ID}); err != ErrInvalid {
		t.Fatal("bad retry id", err)
	}
	if _, err := m.ListForPage(t.Context(), "owner", true, []string{i.ID}); err != ErrInvalid {
		t.Fatal("ambiguous mode", err)
	}
}
