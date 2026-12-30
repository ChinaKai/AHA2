package hardwareio

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestQueuedAppendReadAndCloseDrain(t *testing.T) {
	root := t.TempDir()
	clock := &testClock{now: time.Now().UTC()}
	s := newTestStore(t, root, clock, 0, 0)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s.faults.append = func() error {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return nil
	}
	record := Record{TaskID: keyA.TaskID, HardwareID: keyA.HardwareID, Transport: keyA.Transport, Direction: "rx", Data: "a"}
	first, err := s.Enqueue(record, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	record.Data = "b"
	second, err := s.Enqueue(record, nil)
	if err != nil || second <= first {
		t.Fatalf("second admission %d, %v", second, err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	select {
	case <-done:
		t.Fatal("closed before writes completed")
	case <-time.After(20 * time.Millisecond):
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	requireRows(t, reopenStore(t, root, clock, 0), keyA, []int64{first, second})
}

func TestQueuedRotationReadsPlainWhileCompressionBlocked(t *testing.T) {
	clock := &testClock{now: time.Now().UTC()}
	s := newTestStore(t, t.TempDir(), clock, 0, 1)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s.faults.compress = func() error { close(started); <-release; return errors.New("gzip unavailable") }
	first := appendN(t, s, keyA, clock, 1, "old")[0]
	second, err := s.Enqueue(Record{TaskID: keyA.TaskID, HardwareID: keyA.HardwareID, Transport: keyA.Transport, Direction: "rx", Data: "next"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("rotation never started")
	}
	read := make(chan []Record, 1)
	go func() { rows, _, _ := s.After(keyA, 0, 2); read <- rows }()
	select {
	case rows := <-read:
		if len(rows) != 2 || rows[0].Sequence != first || rows[1].Sequence != second {
			t.Fatalf("plain + active: %+v", rows)
		}
	case <-time.After(time.Second):
		t.Fatal("read blocked on gzip")
	}
	unblock()
	s.streams[keyA].compression.Wait()
	stats, err := s.Stats()
	if err != nil || stats.Failures.ByOperation["compress"] != 1 {
		t.Fatalf("missing gzip failure: %+v %v", stats, err)
	}
	s.faults.compress = nil
	result, err := s.Prune(Policy{})
	if err != nil || result.RecompressedPlain != 1 {
		t.Fatalf("retry: %+v %v", result, err)
	}
	requireRows(t, s, keyA, []int64{first, second})
}

func TestSequencePrefetchDoesNotBlockAdmission(t *testing.T) {
	clock := &testClock{now: time.Now().UTC()}
	s := newTestStore(t, t.TempDir(), clock, 0, 0)
	appendN(t, s, keyA, clock, 1, "start")
	// Simulate reaching the low watermark of an already durable block.
	s.seqMu.Lock()
	s.next = s.reserved - sequenceReserveBlock/4
	s.seqMu.Unlock()
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s.faults.reserve = func() error { close(started); <-release; return nil }
	record := Record{TaskID: keyA.TaskID, HardwareID: keyA.HardwareID, Transport: keyA.Transport, Direction: "rx", Data: "x"}
	first, err := s.Enqueue(record, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no prefetch")
	}
	done := make(chan int64, 1)
	go func() { second, _ := s.Enqueue(record, nil); done <- second }()
	select {
	case second := <-done:
		if second != first+1 {
			t.Fatalf("sequence %d after %d", second, first)
		}
	case <-time.After(time.Second):
		t.Fatal("sequence reservation held up live output")
	}
	unblock()
	s.Flush(keyA)
	requireRows(t, s, keyA, []int64{1, first, first + 1})
}
