package selfupdate

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const fixtureJob = "0123456789abcdef01234567"

func seedHandoff(t *testing.T, version, phase string) (Config, string) {
	t.Helper()
	cfg := Config{Version: version, DataDir: t.TempDir()}
	root := filepath.Join(cfg.DataDir, "self-update")
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	path := filepath.Join(root, "status.json")
	if err := writeJSONFile(path, savedStatus{JobID: fixtureJob, Status: Status{
		State: phase, TargetVersion: "v0.5.717", FromVersion: "0.5.716", StartedAt: &now, UpdatedAt: &now,
		LogPath: filepath.Join(root, "logs", fixtureJob+".log"),
	}}); err != nil {
		t.Fatal(err)
	}
	return cfg, path
}

func diskStatus(t *testing.T, path string) savedStatus {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved savedStatus
	if err := json.Unmarshal(body, &saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestRestoreHandoff(t *testing.T) {
	for _, tc := range []struct {
		name, version, phase, receipt, want string
	}{
		{"ahead", "0.5.718", Restarting, "", Succeeded},
		{"equal", "0.5.717", Installing, "0", Succeeded},
		{"stale receipt", "0.5.716", Restarting, "0", Failed},
		{"below", "0.5.716", Restarting, "0", Restarting},
		{"prerelease", "0.5.717-rc.1", Installing, "", Installing},
		{"unknown", "dev", Restarting, "", Restarting},
		{"failed", "0.5.718", Failed, "", Failed},
		{"failed receipt", "0.5.717", Restarting, "installer failed", Failed},
		{"interrupted", "0.5.718", Verifying, "", Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, path := seedHandoff(t, tc.version, tc.phase)
			before := diskStatus(t, path)
			receipt := filepath.Join(filepath.Dir(path), "logs", fixtureJob+".result")
			if tc.receipt != "" {
				if err := os.WriteFile(receipt, []byte(tc.receipt), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "stale receipt" {
				old := time.Now().Add(-3 * time.Minute)
				if err := os.Chtimes(receipt, old, old); err != nil {
					t.Fatal(err)
				}
			}
			var previous savedStatus
			for i := range 2 {
				s, err := New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				view, err := s.Snapshot(t.Context())
				got := diskStatus(t, path)
				if err != nil || view.Status.State != tc.want || got.State != tc.want ||
					got.JobID != fixtureJob || got.TargetVersion != before.TargetVersion ||
					got.LogPath != before.LogPath || !got.StartedAt.Equal(*before.StartedAt) {
					t.Fatalf("restore %d: view=%+v disk=%+v err=%v", i, view, got, err)
				}
				if i > 0 && !got.UpdatedAt.Equal(*previous.UpdatedAt) {
					t.Fatal("repeated restore rewrote status")
				}
				if running(tc.want) {
					if _, err := s.Apply(t.Context(), before.TargetVersion, true); !errors.Is(err, ErrBusy) {
						t.Fatalf("duplicate apply = %v", err)
					}
				}
				if tc.want == Succeeded {
					s.checkedAt, s.release.Tag = time.Now(), before.TargetVersion
					s.release.Assets = []asset{{Name: installerName, URL: "fixture"}, {Name: checksumName, URL: "fixture"}}
					s.assetName, s.runtimeReason = installerName, ""
					if _, err := s.Apply(t.Context(), before.TargetVersion, true); !errors.Is(err, ErrTarget) {
						t.Fatalf("already installed target = %v", err)
					}
				}
				previous = got
			}
		})
	}
}

func TestStatusLateWriter(t *testing.T) {
	cfg, path := seedHandoff(t, "0.5.716", Installing)
	late, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Version = "0.5.718"
	fresh, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(late.root, "logs", fixtureJob+".result.started"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := late.Snapshot(t.Context()); !errors.Is(err, ErrBusy) || diskStatus(t, path).State != Succeeded {
		t.Fatalf("late restart overwrote terminal state: %v", err)
	}
	nextID := "aaaaaaaaaaaaaaaaaaaaaaaa"
	next := Status{State: Downloading, TargetVersion: "v0.5.719"}
	if err := fresh.persist(next, nextID); err != nil {
		t.Fatal(err)
	}
	late.commitFailureLocked(failedUpdate{detail: "old job"})
	if !errors.Is(late.statusErr, ErrBusy) || diskStatus(t, path).JobID != nextID {
		t.Fatalf("late failure overwrote new job: %v", late.statusErr)
	}
	if _, err := late.Apply(t.Context(), next.TargetVersion, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("stale apply = %v", err)
	}
}

func TestConcurrentStatusClaim(t *testing.T) {
	cfg := Config{DataDir: t.TempDir(), Version: "dev"}
	results := make(chan error, 8)
	start := make(chan struct{})
	for i := range cap(results) {
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			results <- s.persist(Status{State: Downloading, TargetVersion: newTag}, fmt.Sprintf("%024x", i))
		}()
	}
	close(start)
	wins := 0
	for range cap(results) {
		if err := <-results; err == nil {
			wins++
		} else if !errors.Is(err, ErrBusy) {
			t.Errorf("claim = %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("accepted %d jobs", wins)
	}
}

func TestStatusConcurrentReaders(t *testing.T) {
	cfg, path := seedHandoff(t, "0.5.716", Installing)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	defer wg.Wait()
	defer close(stop)
	for range 4 {
		wg.Go(func() {
			var last int64
			for {
				select {
				case <-stop:
					return
				default:
				}
				data, err := readStatusFile(path)
				var got savedStatus
				if err != nil || json.Unmarshal(data, &got) != nil || got.JobID != fixtureJob || got.DownloadedBytes < last {
					t.Errorf("lost or torn status: %q, %v", data, err)
					return
				}
				last = got.DownloadedBytes
				time.Sleep(time.Millisecond)
			}
		})
	}
	for i := int64(1); i <= 20; i++ {
		next := s.status
		next.DownloadedBytes = i
		if err := s.commitLocked(next); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWindowsStatusRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		code           syscall.Errno
		failures, want int
	}{
		{5, 2, 3}, {32, 1, 2}, {33, 2, 3}, {5, 99, 6}, {112, 99, 1},
	} {
		t.Run(fmt.Sprint(tc.code, "-", tc.failures), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "status.json")
			if err := os.WriteFile(path, []byte("previous"), 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			err := writeAtomicWithReplace(path, []byte("next"), func(src, dst string) error {
				return retryStatusOperation(func() error {
					calls++
					if calls <= tc.failures {
						return &os.LinkError{Op: "rename", Old: src, New: dst, Err: tc.code}
					}
					return os.Rename(src, dst)
				}, true)
			})
			want := "next"
			if tc.failures >= tc.want {
				want = "previous"
				if !errors.Is(err, tc.code) || (tc.want == 6 && !strings.Contains(err.Error(), "6 attempts")) {
					t.Fatalf("lost rename error: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if calls != tc.want || err != nil || !bytes.Equal(data, []byte(want)) {
				t.Fatalf("attempts=%d file=%q err=%v", calls, data, err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
				t.Fatalf("leaked temporary file: %v %v", files, err)
			}
		})
	}
}

func TestConcurrentServicesLaunchOnce(t *testing.T) {
	cfg := Config{Version: oldTag, DataDir: t.TempDir()}
	body := "synthetic installer"
	arrived, proceed := make(chan struct{}, 2), make(chan struct{})
	source := newGithubFixture(t, &githubFixture{
		body: body, shaBody: fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), installerName),
		releaseHook: func() { arrived <- struct{}{}; <-proceed },
	})
	var launches atomic.Int32
	var services []*Service
	for range 2 {
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		s.source, s.assetName, s.runtimeReason = source, installerName, ""
		s.installer = installerFunc(func(job installJob) error {
			launches.Add(1)
			return writeAtomic(job.receipt+".started", []byte("1"))
		})
		services = append(services, s)
	}
	// Both calls must reach discovery before either can claim the job.
	type result struct {
		s   *Service
		err error
	}
	results := make(chan result, 2)
	for _, s := range services {
		go func() {
			_, err := s.Apply(t.Context(), newTag, true)
			results <- result{s, err}
		}()
	}
	for range services {
		select {
		case <-arrived:
		case <-time.After(4 * time.Second):
			close(proceed)
			t.Fatal("Apply calls did not overlap")
		}
	}
	close(proceed)
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, ErrBusy) {
		t.Fatalf("concurrent Apply = %v, %v", first.err, second.err)
	}
	waitForState(t, first.s, Restarting)
	got := diskStatus(t, filepath.Join(first.s.root, "status.json"))
	if launches.Load() != 1 || got.State != Restarting || got.JobID != first.s.jobID {
		t.Fatalf("launched %d, disk=%+v", launches.Load(), got)
	}
}

func TestRestoreInvalidStatusPreserved(t *testing.T) {
	for _, raw := range []string{"", "{", `{"state":"restarting"}`, `{"state":"installing","job_id":"../x"}`, `{"state":"unknown"}`, strings.Repeat(" ", statusLimit+1)} {
		cfg, path := seedHandoff(t, "0.5.718", Restarting)
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(cfg); err == nil {
			t.Fatalf("accepted invalid status (%d bytes)", len(raw))
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != raw {
			t.Fatalf("invalid file changed: %v", err)
		}
	}
}
