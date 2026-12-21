package hostedapp

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/jpeg"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

type editorRuntime struct {
	*fakeRuntime
	start  func(context.Context, Instance) error
	guests chan net.Conn
	starts atomic.Int32
}

func (d *editorRuntime) Start(ctx context.Context, app Instance) error {
	d.starts.Add(1)
	if d.start != nil {
		if err := d.start(ctx, app); err != nil {
			return err
		}
	}
	return d.fakeRuntime.Start(ctx, app)
}

func (d *editorRuntime) ConnectTask(ctx context.Context, app Instance) (Pipe, error) {
	if !d.running[app.ID] {
		return nil, ErrStopped
	}
	client, guest := net.Pipe()
	d.guests <- guest
	go func() {
		defer guest.Close()
		var frame bytes.Buffer
		jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 1280, 800)), nil)
		guest.Write([]byte("AHA-T1\n"))
		decoder := json.NewDecoder(guest)
		for decoder.Decode(&Gesture{}) == nil {
			guest.Write([]byte{1})
			binary.Write(guest, binary.BigEndian, uint32(frame.Len()))
			guest.Write(frame.Bytes())
		}
	}()
	return client, nil
}

func sharedEditors(t *testing.T) (*Manager, *editorRuntime, TaskRequest, TaskRequest) {
	t.Helper()
	d := &editorRuntime{fakeRuntime: &fakeRuntime{running: map[string]bool{}, volumes: map[string]bool{}}, guests: make(chan net.Conn, 10)}
	m := New(t.TempDir(), d)
	t.Cleanup(m.Shutdown)
	app, err := m.Create("owner", "Notes", "editor")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []string{"A", "B"} {
		if err := m.SetShare("owner", task, app.ID, true, ""); err != nil {
			t.Fatal(err)
		}
	}
	r, _, _ := m.lookup("owner", app.ID)
	return m, d, TaskRequest{ID: app.ID, Grant: r.Grants["A"]}, TaskRequest{ID: app.ID, Grant: r.Grants["B"]}
}

func liveTurn(context.Context) bool { return true }

func TestSharedAppConcurrentColdOpen(t *testing.T) {
	m, d, a, b := sharedEditors(t)
	started, resume := make(chan struct{}), make(chan struct{})
	d.start = func(ctx context.Context, app Instance) error {
		if app.ID == a.ID {
			close(started)
			select {
			case <-resume:
			case <-ctx.Done():
				return ErrLaunch
			}
		}
		return nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.TaskCall(t.Context(), "owner", "A", "1", "app_open", a, liveTurn)
		done <- err
	}()
	<-started
	for _, op := range []string{"app_open", "app_action", "app_observe", "app_close"} {
		if result, err := m.TaskCall(t.Context(), "owner", "B", "2", op, b, liveTurn); err != ErrBusy || result.BusyTask != "A" || result.Session != "" {
			t.Fatal(op, err)
		}
	}
	if result, err := m.TaskCall(t.Context(), "owner", "C", "3", "app_open", b, liveTurn); err != ErrUnknown || result.BusyTask != "" {
		t.Fatal("disclosure")
	}
	other, err := m.Create("owner", "Notes", "editor")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetShare("owner", "B", other.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	r, _, _ := m.lookup("owner", other.ID)
	if _, err := m.TaskCall(t.Context(), "owner", "B", "2", "app_open", TaskRequest{ID: other.ID, Grant: r.Grants["B"]}, liveTurn); err != nil {
		t.Fatal(err)
	}
	owner := make(chan error, 1)
	go func() { owner <- m.Start(t.Context(), "owner", a.ID) }()
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-owner; err != nil {
		t.Fatal("owner open", err)
	}
	d.start = nil
	if d.starts.Load() != 2 {
		t.Fatal("extra start")
	}
	if err := m.Stop(t.Context(), "owner", a.ID); err != nil {
		t.Fatal(err)
	}
	if result, err := m.TaskCall(t.Context(), "owner", "A", "1", "app_status", a, liveTurn); err != nil || result.Running || result.Session != "" || d.starts.Load() != 2 {
		t.Fatal("stop did not release")
	}
	if _, err := m.TaskCall(t.Context(), "owner", "B", "2", "app_open", b, liveTurn); err != nil {
		t.Fatal(err)
	}
}

func TestSharedAppInvalidationDuringStart(t *testing.T) {
	for _, cause := range []string{"failed", "turn", "revoke", "cancel"} {
		t.Run(cause, func(t *testing.T) {
			m, d, a, b := sharedEditors(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var ended atomic.Bool
			started := make(chan struct{})
			d.start = func(ctx context.Context, _ Instance) error {
				close(started)
				if cause != "failed" {
					<-ctx.Done()
				}
				return ErrLaunch
			}
			done := make(chan error, 1)
			go func() {
				_, err := m.TaskCall(ctx, "owner", "A", "1", "app_open", a, func(context.Context) bool { return !ended.Load() })
				done <- err
			}()
			<-started
			switch cause {
			case "turn":
				ended.Store(true)
			case "revoke":
				if err := m.SetShare("owner", "A", a.ID, false, a.Grant); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				cancel()
			}
			if err := <-done; err == nil || len(d.guests) != 0 || ctx.Err() == context.DeadlineExceeded {
				t.Fatal("late start", err)
			}
			d.start = nil
			if _, err := m.TaskCall(t.Context(), "owner", "B", "2", "app_open", b, liveTurn); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSharedAppIdleDisconnectAndLateClose(t *testing.T) {
	m, d, a, b := sharedEditors(t)
	first, err := m.TaskCall(t.Context(), "owner", "A", "1", "app_open", a, liveTurn)
	if err != nil {
		t.Fatal(err)
	}
	_, slot, _ := m.lookup("owner", a.ID)
	old, _ := m.taskHolder(slot)
	(<-d.guests).Close()
	select {
	case <-old.Context.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("idle session leaked")
	}
	next, err := m.TaskCall(t.Context(), "owner", "B", "2", "app_open", b, liveTurn)
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	a.Session = first.Session
	if _, err := m.TaskCall(t.Context(), "owner", "A", "1", "app_close", a, liveTurn); err != ErrBusy {
		t.Fatal("late close", err)
	}
	b.Session = next.Session
	if _, err := m.TaskCall(t.Context(), "owner", "B", "2", "app_observe", b, liveTurn); err != nil || d.starts.Load() != 1 {
		t.Fatal("new session lost", err)
	}
}

func TestPassiveAppChecksKeepColdMarker(t *testing.T) {
	m, d, a, _ := sharedEditors(t)
	r, _, _ := m.lookup("owner", a.ID)
	r.Unstarted = true
	if err := m.save(r); err != nil {
		t.Fatal(err)
	}
	// Any attempt to probe the engine here would fail.
	d.fail = ErrDocker
	if status, err := m.TaskCall(t.Context(), "owner", "A", "1", "app_status", a, liveTurn); err != nil || status.Running {
		t.Fatal("cold status", err)
	}
	if _, err := m.OpenLogin(t.Context(), "owner", a.ID, "login"); err != ErrStopped {
		t.Fatal("passive connect", err)
	}
	if r, _, err := m.lookup("owner", a.ID); err != nil || !r.Unstarted || d.starts.Load() != 0 {
		t.Fatal("passive request consumed cold marker")
	}
	d.fail = nil
	if _, err := m.TaskCall(t.Context(), "owner", "A", "1", "app_open", a, liveTurn); err != nil {
		t.Fatal(err)
	}
	if r, _, err := m.lookup("owner", a.ID); err != nil || r.Unstarted || !r.Prepared || d.starts.Load() != 1 {
		t.Fatal("explicit open failed to prepare the instance")
	}
}
