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
	if _, err = m.Open(ctx, "owner", a.ID); err != ErrBusy {
		t.Fatal(err)
	}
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
	if _, err = m.Open(ctx, "owner", i.ID); err != ErrBusy {
		t.Fatal("late close lost new lease", err)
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
			if _, err := m.Create("owner", name, "editor"); err != nil {
				t.Fatal(err)
			}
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
