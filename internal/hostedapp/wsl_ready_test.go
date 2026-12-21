package hostedapp

import (
	"context"
	"os/exec"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestSleepingWSLSelection(t *testing.T) {
	snapshot := func() (map[string]bool, error) { return map[string]bool{"live": true}, nil }
	cold := Endpoint{Kind: "wsl", Distribution: "Cold"}
	if !cold.sleepingWSL(snapshot) || cold.sleepingWSL(func() (map[string]bool, error) { return nil, ErrWSL }) {
		t.Fatal("only a known sleeping distribution gets the boot budget")
	}
	for _, e := range []Endpoint{{Kind: "desktop"}, {Kind: "unix"}, {Kind: "wsl", Distribution: "Live"}} {
		if e.sleepingWSL(func() (map[string]bool, error) {
			if e.Kind != "wsl" {
				t.Fatal("enumerated WSL for another engine")
			}
			return snapshot()
		}) {
			t.Fatal("unexpected cold probe", e.Kind)
		}
	}
}

func TestColdWSLInfo(t *testing.T) {
	const dial = "dial unix /var/run/docker.sock: connect: "
	for _, test := range []struct {
		name, diagnostic string
		failures         int
		pause, limit     time.Duration
		wantCalls        int
		wantDuration     time.Duration
		wantErr          error
	}{
		{"slow boot", "", 0, 23 * time.Second, 0, 1, 23 * time.Second, nil},
		{"socket late", dial + "no such file or directory", 2, 0, 0, 3, 1500 * time.Millisecond, nil},
		{"daemon down", dial + "connection refused", 99, 0, 0, 8, 31500 * time.Millisecond, ErrWSL},
		{"permission", dial + "permission denied", 1, 0, 0, 1, 0, ErrWSL},
		{"missing executable", "/usr/bin/docker: no such file or directory", 1, 0, 0, 1, 0, ErrWSL},
		{"unknown failure", "WSL failed", 1, 0, 0, 1, 0, ErrWSL},
		{"hung", "", 0, time.Minute, 0, 1, 35 * time.Second, ErrTimeout},
		{"shared budget", dial + "connection refused", 1, 22 * time.Second, 0, 2, 35 * time.Second, ErrTimeout},
		{"caller deadline", dial + "connection refused", 2, 0, 100 * time.Millisecond, 1, 100 * time.Millisecond, ErrTimeout},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if test.limit != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, test.limit)
					defer cancel()
				}
				calls := 0
				start := time.Now()
				info, err := waitWSLInfo(ctx, func(c context.Context) ([]byte, error) {
					calls++
					select {
					case <-c.Done():
						return nil, c.Err()
					case <-time.After(test.pause):
					}
					if calls <= test.failures {
						return nil, &exec.ExitError{Stderr: []byte(test.diagnostic)}
					}
					return []byte("engine linux amd64\n"), nil
				})
				if err != test.wantErr || calls != test.wantCalls || time.Since(start) != test.wantDuration || (err == nil) != (info == "engine linux amd64") {
					t.Fatalf("result %v after %v, calls=%d", err, time.Since(start), calls)
				}
			})
		})
	}
}

// Model an unavailable daemon before any instance writes. The Turn watcher,
// per-instance lock and grant checks are the same ones used by app_open.
type pendingEditor struct {
	*editorRuntime
	probes   atomic.Int32
	prepares int
}

func (d *pendingEditor) Running(ctx context.Context, i Instance) (bool, error) {
	_, err := waitWSLInfo(ctx, func(context.Context) ([]byte, error) {
		d.probes.Add(1)
		return nil, &exec.ExitError{Stderr: []byte("dial unix /var/run/docker.sock: connect: connection refused")}
	})
	return false, err
}

func (d *pendingEditor) Prepare(ctx context.Context, i Instance, prepared bool) error {
	d.prepares++
	return d.editorRuntime.Prepare(ctx, i, prepared)
}

func TestColdWSLInvalidation(t *testing.T) {
	for _, cause := range []string{"cancel", "revoke", "turn expired", "unavailable"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, editor, a, b := sharedEditors(t)
				defer m.Shutdown()
				driver := &pendingEditor{editorRuntime: editor}
				m.runtime = driver
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var expired atomic.Bool
				done := make(chan error, 1)
				go func() {
					_, err := m.TaskCall(ctx, "owner", "A", "1", "app_open", a, func(context.Context) bool { return !expired.Load() })
					done <- err
				}()
				synctest.Wait()
				if driver.probes.Load() != 1 {
					t.Fatal("expected a pending probe")
				}
				start := time.Now()
				if _, err := m.TaskCall(t.Context(), "owner", "B", "2", "app_open", b, liveTurn); err != ErrBusy || time.Since(start) != 0 {
					t.Fatal("B should not queue", err)
				}
				switch cause {
				case "cancel":
					cancel()
				case "revoke":
					if err := m.SetShare("owner", "A", a.ID, false, a.Grant); err != nil {
						t.Fatal(err)
					}
				case "turn expired":
					expired.Store(true)
				}
				err := <-done
				if cause == "unavailable" {
					if err != ErrWSL || driver.probes.Load() != 8 {
						t.Fatal("unbounded probe", err, driver.probes.Load())
					}
				} else if err != ErrUnknown || time.Since(start) > time.Second {
					t.Fatal("late cancellation", err, time.Since(start))
				}
				finished := driver.probes.Load()
				time.Sleep(time.Minute)
				if driver.probes.Load() != finished || driver.prepares != 0 || driver.starts.Load() != 0 || len(driver.guests) != 0 {
					t.Fatal("unexpected background work")
				}
				m.runtime = editor
				if _, err := m.TaskCall(t.Context(), "owner", "B", "2", "app_open", b, liveTurn); err != nil {
					t.Fatal("reservation leaked", err)
				}
			})
		})
	}
}

// A transport timeout can arrive after a write has already taken effect.
type ambiguousWSLWrite struct {
	*fakeRuntime
	fail                    string
	reads, prepares, starts int
}

func (*ambiguousWSLWrite) Location() string { return "wsl" }

func (d *ambiguousWSLWrite) Running(context.Context, Instance) (bool, error) {
	d.reads++
	if d.reads == 1 {
		return false, ErrTimeout
	}
	return false, nil
}

func (d *ambiguousWSLWrite) Prepare(context.Context, Instance, bool) error {
	d.prepares++
	if d.fail == "prepare" {
		return ErrTimeout
	}
	return nil
}

func (d *ambiguousWSLWrite) Start(context.Context, Instance) error {
	d.starts++
	return ErrTimeout
}

func TestWSLPreflightDoesNotReplayWrites(t *testing.T) {
	for _, phase := range []string{"prepare", "start"} {
		t.Run(phase, func(t *testing.T) {
			m, _, a, _ := sharedEditors(t)
			d := &ambiguousWSLWrite{fakeRuntime: &fakeRuntime{}, fail: phase}
			m.runtime = d
			_, err := m.TaskCall(t.Context(), "owner", "A", "1", "app_open", a, liveTurn)
			wantStarts := 0
			if phase == "start" {
				wantStarts = 1
			}
			if err != ErrTimeout || d.reads != 2 || d.prepares != 1 || d.starts != wantStarts {
				t.Fatalf("err=%v reads=%d prepares=%d starts=%d", err, d.reads, d.prepares, d.starts)
			}
		})
	}
}
