package selfupdate

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/instancelock"
	"golang.org/x/sys/windows"
)

// Deliberately omit FILE_SHARE_DELETE, just like a reader such as os.Open.
// Only the generated status file under t.TempDir is ever held.
func holdStatus(t *testing.T, path string) func() {
	t.Helper()
	return holdWithSharing(t, path, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
}

func holdWithSharing(t *testing.T, path string, share uint32) func() {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, share,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	release := func() {
		if handle != windows.InvalidHandle {
			if err := windows.CloseHandle(handle); err != nil {
				t.Error(err)
			}
			handle = windows.InvalidHandle
		}
	}
	t.Cleanup(release)
	return release
}

func TestWindowsStatusTransientReader(t *testing.T) {
	_, path := seedHandoff(t, "0.5.718", Restarting)
	release := holdStatus(t, path)
	calls := 0
	err := writeAtomicWithReplace(path, []byte("{\"state\":\"idle\"}\n"), func(src, dst string) error {
		return statusIO(func() error {
			calls++
			err := os.Rename(src, dst)
			if calls == 1 {
				release()
			}
			return err
		})
	})
	if err != nil || calls < 2 || diskStatus(t, path).State != Idle {
		t.Fatalf("rename with reader: attempts=%d err=%v", calls, err)
	}
}

func TestWindowsStatusHeldAcrossRestore(t *testing.T) {
	cfg, path := seedHandoff(t, "0.5.718", Restarting)
	var logs bytes.Buffer
	cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	release := holdStatus(t, path)
	s, err := New(cfg)
	if !(errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)) {
		t.Fatalf("expected Windows sharing error, got %v", err)
	}
	for _, want := range []string{"persist self-update status", fixtureJob, "succeeded", "v0.5.717", "status.json", "6 attempts"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("missing %q in %s", want, logs.String())
		}
	}
	if _, err := s.Snapshot(t.Context()); err == nil || s.status.State != Restarting {
		t.Fatalf("published uncommitted success: %+v err=%v", s.status, err)
	}
	if _, err := s.Apply(t.Context(), "v0.5.719", true); err == nil {
		t.Fatal("accepted a new update after persist failure")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("lost previous file: %q %v", after, err)
	}
	if files, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".self-update-*")); err != nil || len(files) != 0 {
		t.Fatalf("temporary files: %v %v", files, err)
	}
	release()
	view, err := s.Snapshot(t.Context())
	if err != nil || view.Status.State != Succeeded || diskStatus(t, path).State != Succeeded {
		t.Fatalf("same instance after release: %s %v", view.Status.State, err)
	}
	if _, err := New(cfg); err != nil || diskStatus(t, path).State != Succeeded {
		t.Fatalf("recovery after release: %v", err)
	}
}

func TestWindowsStatusExclusiveHandleRecovery(t *testing.T) {
	for _, file := range []string{"status.json", instancelock.FileName, "receipt"} {
		t.Run(file, func(t *testing.T) {
			cfg, path := seedHandoff(t, "0.5.718", Restarting)
			root := filepath.Dir(path)
			held := filepath.Join(root, file)
			want := Succeeded
			if file == "receipt" {
				held = filepath.Join(root, "logs", fixtureJob+".result")
				want = Failed
			}
			if file != "status.json" {
				if err := os.WriteFile(held, []byte("test failure"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			release := holdWithSharing(t, held, 0)
			s, err := New(cfg)
			if err == nil || !transientStatusError(err, true) || errors.Is(err, instancelock.ErrHeld) || errors.Is(err, errStatusChanged) || !strings.Contains(err.Error(), "6 attempts") {
				t.Fatalf("expected bounded Windows sharing error, got %v", err)
			}
			if _, err := s.Snapshot(t.Context()); err == nil {
				t.Fatal("accepted a blocked snapshot")
			}
			release()
			got, err := s.Snapshot(t.Context())
			if err != nil || got.Status.State != want || diskStatus(t, path).State != want {
				t.Fatalf("snapshot=%s err=%v", got.Status.State, err)
			}
		})
	}
}

func TestWindowsStatusRuntimeRecovery(t *testing.T) {
	cfg, path := seedHandoff(t, "0.5.716", Installing)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	release := holdStatus(t, path)
	if err := os.WriteFile(filepath.Join(s.root, "logs", fixtureJob+".result"), []byte("installer failed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Snapshot(t.Context()); err == nil || diskStatus(t, path).State != Installing {
		t.Fatalf("blocked transition = %v", err)
	}
	release()
	got, err := s.Snapshot(t.Context())
	if err != nil || got.Status.State != Failed || diskStatus(t, path).Error != "installer failed" {
		t.Fatalf("snapshot=%s err=%v", got.Status.State, err)
	}
}
