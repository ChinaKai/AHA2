package hostedapp

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/jpeg"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type editorRuntime struct {
	*mutableRuntime
	beforeAction func()
	start        func(context.Context, Instance) error
	guests       chan net.Conn
	starts       atomic.Int32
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
		var g Gesture
		for decoder.Decode(&g) == nil {
			if g.Type != "observe" && d.beforeAction != nil {
				d.beforeAction()
			}
			guest.Write([]byte{1})
			binary.Write(guest, binary.BigEndian, uint32(frame.Len()))
			guest.Write(frame.Bytes())
		}
	}()
	return client, nil
}

func sharedEditors(t *testing.T) (*Manager, *editorRuntime, TaskRequest, TaskRequest) {
	t.Helper()
	d := &editorRuntime{
		mutableRuntime: &mutableRuntime{fakeRuntime: &fakeRuntime{running: map[string]bool{}, volumes: map[string]bool{}}},
		guests:         make(chan net.Conn, 10),
	}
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

// Suspend the owner at its wait select. The Task can finish and a competing
// request can run before the owner gets scheduled again.
type pausedOwner struct {
	context.Context
	once            sync.Once
	waiting, resume chan struct{}
}

func (p *pausedOwner) Done() <-chan struct{} {
	p.once.Do(func() {
		close(p.waiting)
		select {
		case <-p.resume:
		case <-p.Context.Done():
		}
	})
	return p.Context.Done()
}

func TestOwnerOpenDuringGestures(t *testing.T) {
	for _, op := range []string{"Start", "OpenLogin", "stop", "delete", "cancel", "revoke"} {
		t.Run(op, func(t *testing.T) {
			m, d, q, b := sharedEditors(t)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			held, release := make(chan struct{}), make(chan struct{})
			d.beforeAction = sync.OnceFunc(func() {
				close(held)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
			first, err := m.TaskCall(ctx, "owner", "A", "1", "app_open", q, liveTurn)
			if err != nil {
				t.Fatal(err)
			}
			q.Session, q.Sequence, q.Gesture = first.Session, first.Next, &Gesture{Type: "text", Text: "one"}
			gesture := make(chan error, 1)
			go func() {
				_, err := m.TaskCall(ctx, "owner", "A", "1", "app_action", q, liveTurn)
				gesture <- err
			}()
			select {
			case <-held:
			case err := <-gesture:
				t.Fatal("gesture did not reach editor", err)
			case <-ctx.Done():
				t.Fatal("gesture timeout")
			}

			ownerCtx, stopOwner := context.WithCancel(ctx)
			defer stopOwner()
			owner := &pausedOwner{Context: ownerCtx, waiting: make(chan struct{}), resume: make(chan struct{})}
			result := make(chan error, 1)
			go func() {
				if op == "OpenLogin" {
					v, err := m.OpenLogin(owner, "owner", q.ID, "test")
					if v != nil {
						v.Close()
					}
					result <- err
				} else {
					result <- m.Start(owner, "owner", q.ID)
				}
			}()
			select {
			case <-owner.waiting:
			case err := <-result:
				t.Fatal("owner did not wait", err)
			case <-ctx.Done():
				t.Fatal("owner wait timeout")
			}
			if _, err := m.TaskCall(ctx, "owner", "B", "2", "app_open", b, liveTurn); err != ErrBusy {
				t.Fatal("Task B", err)
			}
			if op == "cancel" {
				stopOwner()
			}
			close(release)
			if err := <-gesture; err != nil {
				t.Fatal("first gesture", err)
			}

			var want error
			switch op {
			case "stop":
				if err := m.Stop(ctx, "owner", q.ID); err != nil {
					t.Fatal(err)
				}
				want = ErrBusy
			case "delete":
				// Even restoring the record must not revalidate the old Start.
				for _, action := range []string{"delete", "restore"} {
					if err := m.Manage(ctx, "owner", q.ID, action, ""); err != nil {
						t.Fatal(err)
					}
				}
				want = ErrBusy
			case "cancel":
				want = ErrTimeout
			case "revoke":
				if err := m.SetShare("owner", "A", q.ID, false, q.Grant); err != nil {
					t.Fatal(err)
				}
			default:
				q.Sequence++
				if _, err := m.TaskCall(ctx, "owner", "A", "1", "app_action", q, liveTurn); err != ErrBusy {
					t.Errorf("second gesture overtook owner: %v", err)
				}
			}
			close(owner.resume)
			select {
			case err := <-result:
				if err != want {
					t.Errorf("owner got %v, want %v", err, want)
				}
			case <-ctx.Done():
				t.Fatal("owner timeout")
			}
			if d.starts.Load() != 1 {
				t.Errorf("unexpected starts: %d", d.starts.Load())
			}
			switch op {
			case "revoke":
				if _, err := m.TaskCall(ctx, "owner", "B", "2", "app_open", b, liveTurn); err != nil {
					t.Fatal("new holder", err)
				}
			case "Start", "OpenLogin", "cancel":
				status, err := m.TaskCall(ctx, "owner", "A", "1", "app_status", TaskRequest{ID: q.ID, Grant: q.Grant}, liveTurn)
				if err != nil || status.Session != first.Session || status.Next != 2 {
					t.Errorf("session changed or input replayed: next=%d, err=%v", status.Next, err)
				}
			}
		})
	}
}

func TestOwnerWaitDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s slot
		if err := s.acquire(t.Context(), taskOperation); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := s.acquire(ctx, ownerConnect); err != ErrTimeout || ctx.Err() != context.DeadlineExceeded {
			t.Fatal("owner wait did not respect deadline", err)
		}
		if err := s.acquire(t.Context(), lifecycleChange); err != ErrBusy {
			t.Fatal("timed out owner released live Task", err)
		}
		s.unlockInstance()
		if err := s.acquire(t.Context(), taskOperation); err != nil {
			t.Fatal("timed out owner retained reservation", err)
		}
		s.unlockInstance()
	})
}

func TestTaskOpenFollow(t *testing.T) {
	ctx := t.Context()
	m, d, q, _ := sharedEditors(t)
	open := func() TaskOpen {
		t.Helper()
		result, err := m.TaskCall(ctx, "owner", "A", "turn", "app_open", q, liveTurn)
		if err != nil || result.Open.TaskID != "A" || !result.Open.Fresh() {
			t.Fatal("missing fresh open", err)
		}
		q.Session = result.Session
		return result.Open
	}
	reject := func(o TaskOpen) {
		t.Helper()
		if view, err := m.OpenViewer(ctx, "owner", q.ID, "login", &o); err != ErrUnknown || view != nil {
			t.Fatal("unexpected owner admission", err)
		}
	}
	first := open()
	second := open()
	reject(TaskOpen{TaskID: "B", OpenedAt: first.OpenedAt})
	if _, err := m.TaskCall(ctx, "owner", "A", "turn", "app_close", q, liveTurn); err != nil {
		t.Fatal(err)
	}
	// Close and a second open must not discard a valid pending join.
	v, err := m.OpenViewer(ctx, "owner", q.ID, "login", &first)
	if err != nil || !v.FirstOwnerFrame() {
		t.Fatal("owner first frame", err)
	}
	pending, err := m.OpenViewer(ctx, "owner", q.ID, "other-login", &second)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.SetShare("owner", "A", q.ID, false, q.Grant); err != nil {
		t.Fatal(err)
	}
	if err = m.SetShare("owner", "A", q.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	reject(second)
	if pending.FirstOwnerFrame() {
		t.Fatal("late first frame after revoke")
	}
	if v.Context.Err() != nil || d.starts.Load() != 1 {
		t.Fatal("owner interrupted or app restarted")
	}
	items, err := m.SharedApps("owner", "A", false)
	if err != nil || len(items) != 1 {
		t.Fatal("re-share", err)
	}
	q.Grant, q.Session = items[0].Grant, ""
	latest := open()
	if err = m.Stop(ctx, "owner", q.ID); err != nil {
		t.Fatal(err)
	}
	reject(latest)
	if v.Context.Err() == nil || d.starts.Load() != 1 {
		t.Fatal("stop did not hold")
	}
	if err = m.Start(ctx, "owner", q.ID); err != nil {
		t.Fatal(err)
	}
	reject(latest)
	if d.starts.Load() != 2 {
		t.Fatal("unexpected start")
	}
}

func TestTaskOpenExpired(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, d, q, _ := sharedEditors(t)
		result, err := m.TaskCall(t.Context(), "owner", "A", "turn", "app_open", q, liveTurn)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(11 * time.Second)
		if _, err = m.OpenViewer(t.Context(), "owner", q.ID, "login", &result.Open); err != ErrUnknown || d.starts.Load() != 1 {
			t.Fatal("expired", err)
		}
	})
}
