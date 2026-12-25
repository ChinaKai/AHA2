package selfupdate

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/instancelock"
)

func holdWriter(t *testing.T, root string) *instancelock.Lock {
	t.Helper()
	lock, err := instancelock.Acquire(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	return lock
}

func TestStatusWriterRecovers(t *testing.T) {
	for _, test := range []struct {
		name          string
		version       string
		changeReceipt bool
		want          string
	}{
		{"startup", "0.5.718", false, Succeeded},
		{"failure while blocked", "0.5.718", true, Failed},
		{"runtime", "0.5.716", false, Restarting},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg, path := seedHandoff(t, test.version, Installing)
			root := filepath.Dir(path)
			receipt := filepath.Join(root, "logs", fixtureJob+".result")
			lock := holdWriter(t, root)
			s, err := New(cfg)
			if test.want == Restarting {
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(receipt+".started", []byte("1"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, instancelock.ErrHeld) {
				t.Fatalf("restore = %v", err)
			}
			if _, err := s.Snapshot(t.Context()); !errors.Is(err, instancelock.ErrHeld) {
				t.Fatalf("blocked snapshot = %v", err)
			}
			if diskStatus(t, path).State != Installing || s.status.State != Installing {
				t.Fatal("published before commit")
			}
			if test.changeReceipt {
				if err := os.WriteFile(receipt, []byte("installer failed"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := lock.Close(); err != nil {
				t.Fatal(err)
			}
			view, err := s.Snapshot(t.Context())
			if err != nil || view.Status.State != test.want || diskStatus(t, path).State != test.want {
				t.Fatalf("after release: state=%s error=%v", view.Status.State, err)
			}
		})
	}
}

func TestStatusReadRecovers(t *testing.T) {
	for _, startup := range []bool{true, false} {
		t.Run(fmt.Sprint("startup=", startup), func(t *testing.T) {
			cfg, path := seedHandoff(t, "0.5.716", Restarting)
			receipt := filepath.Join(filepath.Dir(path), "logs", fixtureJob+".result")
			blocked := receipt
			if startup {
				blocked = path
				if err := os.Rename(path, path+".saved"); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(blocked, 0700); err != nil {
				t.Fatal(err)
			}
			s, err := New(cfg)
			if err == nil {
				t.Fatal("read error not reported")
			}
			if _, err := s.Snapshot(t.Context()); err == nil {
				t.Fatal("read error cleared before release")
			}
			if err := os.Remove(blocked); err != nil {
				t.Fatal(err)
			}
			if startup {
				if err := os.Rename(path+".saved", path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(receipt, []byte("failed receipt"), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := s.Snapshot(t.Context())
			if err != nil || got.Status.State != Failed || diskStatus(t, path).Error != "failed receipt" {
				t.Fatalf("after release: state=%s error=%v", got.Status.State, err)
			}
		})
	}
}

func TestStatusBriefWriterContention(t *testing.T) {
	cfg, path := seedHandoff(t, "0.5.718", Restarting)
	lock := holdWriter(t, filepath.Dir(path))
	done := make(chan error, 1)
	go func() { time.Sleep(25 * time.Millisecond); done <- lock.Close() }()
	_, err := New(cfg)
	if closeErr := <-done; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || diskStatus(t, path).State != Succeeded {
		t.Fatalf("brief contention: %v", err)
	}
}

func fixtureWorker(t *testing.T) *Service {
	t.Helper()
	cfg := Config{Version: oldTag, DataDir: t.TempDir()}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	body := "fixture"
	s.source = newGithubFixture(t, &githubFixture{body: body, shaBody: fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), installerName)})
	s.release, err = s.source.discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s.assetName, s.runtimeReason, s.checkedAt = installerName, "", time.Now()
	logDir := filepath.Join(s.root, "logs")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	s.jobID, s.workerActive = fixtureJob, true
	if err := s.commitLocked(Status{State: Downloading, TargetVersion: newTag, LogPath: filepath.Join(logDir, fixtureJob+".log")}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStatusWorkerFailureRecovery(t *testing.T) {
	s := fixtureWorker(t)
	var lock *instancelock.Lock
	launches := 0
	s.installer = installerFunc(func(job installJob) error {
		launches++
		lock = holdWriter(t, s.root)
		return errors.New("synthetic launcher failure")
	})
	s.runUpgrade(s.release, s.release.asset(installerName), fixtureJob, s.status.LogPath, true)
	path := filepath.Join(s.root, "status.json")
	if lock == nil || s.workerActive || diskStatus(t, path).State != Installing {
		t.Fatal("failed to block worker completion")
	}
	if _, err := s.Apply(t.Context(), newTag, true); !errors.Is(err, instancelock.ErrHeld) {
		t.Fatalf("uncommitted apply: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	view, err := s.Snapshot(t.Context())
	if err != nil || view.Status.State != Failed || diskStatus(t, path).Error != "synthetic launcher failure" || launches != 1 {
		t.Fatalf("lost failure: state=%s error=%v launches=%d", view.Status.State, err, launches)
	}
}

func TestStatusPendingFailureRejectsReplacement(t *testing.T) {
	for _, replacement := range []string{
		`{"state":"downloading","job_id":"bbbbbbbbbbbbbbbbbbbbbbbb","target_version":"v0.5.720"}`,
		`{"state":"succeeded","job_id":"0123456789abcdef01234567","target_version":"v0.5.717"}`,
		`{"state":`,
	} {
		cfg, path := seedHandoff(t, "0.5.716", Verifying)
		lock := holdWriter(t, filepath.Dir(path))
		s, err := New(cfg)
		if !errors.Is(err, instancelock.ErrHeld) || errors.Is(err, errStatusChanged) {
			t.Fatalf("expected lock contention: %v", err)
		}
		// Model the current holder publishing its revision before releasing.
		if err := writeAtomic(path, []byte(replacement)); err != nil {
			t.Fatal(err)
		}
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := s.Snapshot(t.Context()); !errors.Is(err, errStatusChanged) || errors.Is(err, instancelock.ErrHeld) {
				t.Fatalf("expected stale revision: %v", err)
			}
		}
		if _, err := s.Apply(t.Context(), newTag, true); !errors.Is(err, errStatusChanged) {
			t.Fatalf("stale apply: %v", err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != replacement {
			t.Fatalf("replaced another revision: %q %v", got, err)
		}
	}
}

func TestStatusApplyRetriesBeforeDiscovery(t *testing.T) {
	cfg, path := seedHandoff(t, "0.5.718", Restarting)
	lock := holdWriter(t, filepath.Dir(path))
	s, err := New(cfg)
	if !errors.Is(err, instancelock.ErrHeld) {
		t.Fatal(err)
	}
	fixture := &githubFixture{}
	s.source = newGithubFixture(t, fixture)
	s.assetName, s.runtimeReason = installerName, ""
	if _, err := s.Apply(t.Context(), newTag, true); !errors.Is(err, instancelock.ErrHeld) || fixture.checks.Load() != 0 {
		t.Fatalf("apply while held = %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	// The simulated latest release is older than the running binary.
	if _, err := s.Apply(t.Context(), newTag, true); !errors.Is(err, ErrTarget) || fixture.checks.Load() != 1 || diskStatus(t, path).State != Succeeded {
		t.Fatalf("apply after release = %v", err)
	}
}

func TestStatusContentionClassification(t *testing.T) {
	for _, tc := range []struct {
		err      error
		win      bool
		attempts int
	}{
		{instancelock.ErrHeld, false, 2},
		{syscall.Errno(5), true, 2}, {syscall.Errno(32), true, 2}, {syscall.Errno(33), true, 2},
		{syscall.Errno(5), false, 1}, {errStatusChanged, true, 1}, {errInvalidStatus, true, 1},
	} {
		calls := 0
		err := retryStatusOperation(func() error {
			calls++
			if calls == 1 {
				return fmt.Errorf("open lock: %w", tc.err)
			}
			return nil
		}, tc.win)
		if calls != tc.attempts || (tc.attempts == 2 && err != nil) || (tc.attempts == 1 && !errors.Is(err, tc.err)) {
			t.Fatalf("cause=%v windows=%t calls=%d err=%v", tc.err, tc.win, calls, err)
		}
	}
}

// Called synchronously by the worker on the first failed progress commit.
type progressLog func([]byte)

func (log progressLog) Write(data []byte) (int, error) {
	log(data)
	return len(data), nil
}

func TestStatusProgressContention(t *testing.T) {
	for _, release := range []bool{true, false} {
		t.Run(fmt.Sprint("releaseAfterProgress=", release), func(t *testing.T) {
			s := fixtureWorker(t)
			lock := holdWriter(t, s.root)
			observed, launched := false, false
			log := progressLog(func(data []byte) {
				if observed || !bytes.Contains(data, []byte("persist self-update status")) {
					return
				}
				observed = true
				if s.status.TotalBytes != 0 || s.status.State != Downloading {
					t.Error("published a failed progress write")
				}
				if release {
					if err := lock.Close(); err != nil {
						t.Error(err)
					}
				}
			})
			s.config.Logger = slog.New(slog.NewTextHandler(log, nil))
			s.installer = installerFunc(func(job installJob) error {
				launched = true
				if diskStatus(t, filepath.Join(s.root, "status.json")).State != Installing {
					t.Error("launched before commit")
				}
				return nil
			})
			s.runUpgrade(s.release, s.release.asset(installerName), fixtureJob, s.status.LogPath, true)
			if !observed || launched != release {
				t.Fatalf("observed=%t launched=%t", observed, launched)
			}
			if err := lock.Close(); err != nil {
				t.Fatal(err)
			}
			view, err := s.Snapshot(t.Context())
			if err != nil || (release && view.Status.State != Installing) || (!release && view.Status.State != Failed) {
				t.Fatalf("state=%s err=%v", view.Status.State, err)
			}
		})
	}
}
