package hardwareio

import (
	"errors"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Leave a real empty directory, as after pruning the last closed segment.
func emptyQueueStream(t *testing.T) (*Store, *stream, Record) {
	t.Helper()
	s := newTestStore(t, t.TempDir(), &testClock{now: time.Now().UTC()}, 0, 0)
	if err := s.ensureInit(); err != nil {
		t.Fatal(err)
	}
	item, err := s.stream(keyA, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(item.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return s, item, Record{TaskID: keyA.TaskID, HardwareID: keyA.HardwareID, Transport: keyA.Transport, Direction: "rx", Data: "hello"}
}

func TestPrunePreservesPendingWritesOnEmptyStream(t *testing.T) {
	s, old, record := emptyQueueStream(t)
	// The first write fails without opening a segment. Hold its callback so
	// the next write is admitted but cannot create its file until after Prune.
	failed := make(chan error, 1)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	fault := errors.New("write unavailable")
	s.faults.append = func() error { return fault }
	if _, err := s.Enqueue(record, func(err error) { failed <- err; <-release }); err != nil {
		t.Fatal(err)
	}
	if err := <-failed; !errors.Is(err, fault) {
		t.Fatal(err)
	}
	s.faults.append = nil
	seq, err := s.Enqueue(record, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prune(Policy{}); err != nil {
		t.Fatal(err)
	}
	unblock()
	old.queue.drain(false)
	if old.removed || s.streams[keyA] != old {
		t.Fatalf("prune detached a queued stream: removed=%t active=%t", old.removed, old.active != nil)
	}
	requireRows(t, s, keyA, []int64{seq})
}

func TestSubmitRetriesRetiredStream(t *testing.T) {
	for _, operation := range []string{"Prune", "RemoveTask", "Close"} {
		for _, mode := range []string{"Append", "Enqueue"} {
			t.Run(operation+"/"+mode, func(t *testing.T) {
				s, old, record := emptyQueueStream(t)
				lookedUp, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				s.faults.beforeAdmission = sync.OnceFunc(func() { close(lookedUp); <-release })
				result := make(chan error, 1)
				go func() {
					var err error
					if mode == "Append" {
						_, err = s.Append(record)
					} else {
						_, err = s.Enqueue(record, nil)
					}
					result <- err
				}()
				<-lookedUp
				var err error
				switch operation {
				case "Prune":
					_, err = s.Prune(Policy{})
				case "RemoveTask":
					_, err = s.RemoveTask(keyA.TaskID)
				case "Close":
					err = s.Close()
				}
				if err != nil {
					t.Fatal(err)
				}
				unblock()
				select {
				case err = <-result:
				case <-time.After(3 * time.Second):
					t.Fatal("admission deadlocked")
				}
				old.queue.drain(false)
				if !old.removed || !old.queue.stopped || old.active != nil {
					t.Fatalf("retired stream: removed=%t stopped=%t active=%t", old.removed, old.queue.stopped, old.active != nil)
				}
				if operation == "Close" {
					if !errors.Is(err, ErrClosed) {
						t.Fatalf("write after close: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if current := s.streams[keyA]; current == nil || current == old {
					t.Fatal("did not replace the retired stream")
				}
				seq, err := s.Append(record)
				if err != nil {
					t.Fatal(err)
				}
				requireRows(t, s, keyA, []int64{seq - 1, seq})
			})
		}
	}
}

func TestRemoveTaskWaitsBeforeReopeningDirectory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, old, record := emptyQueueStream(t)
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		if _, err := s.Enqueue(record, func(error) { <-release }); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		removed := make(chan error, 1)
		go func() { _, err := s.RemoveTask(record.TaskID); removed <- err }()
		synctest.Wait()
		// RemoveTask has stopped the queue, but the old file is still open.
		if !old.queue.stopped || old.active == nil || old.active.file == nil {
			t.Fatal("did not reach the drain window")
		}
		written := make(chan error, 1)
		go func() { _, err := s.Append(record); written <- err }()
		synctest.Wait()
		select {
		case err := <-written:
			t.Fatalf("reopened before directory deletion: %v", err)
		default:
		}
		other := record
		other.TaskID = "other"
		if _, err := s.Append(other); err != nil {
			t.Fatal(err)
		}
		unblock()
		if err := <-removed; err != nil {
			t.Fatal(err)
		}
		if err := <-written; err != nil {
			t.Fatal(err)
		}
		rows, _, err := s.After(keyA, 0, 10)
		if err != nil || len(rows) != 1 || rows[0].Data != record.Data {
			t.Fatalf("replacement stream: %+v, %v", rows, err)
		}
	})
}

func TestRemoveEmptyDirsSkipsBusyWriter(t *testing.T) {
	s, _, record := emptyQueueStream(t)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s.faults.append = func() error { close(started); <-release; return nil }
	if _, err := s.Enqueue(record, nil); err != nil {
		t.Fatal(err)
	}
	<-started // writer holds item.mu
	done := make(chan struct{})
	go func() {
		s.removeEmptyDirs()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("directory cleanup waited for an active writer under the index lock")
	}
	if _, err := s.stream(keyB, true); err != nil {
		t.Fatal(err)
	}
}
