package hardwareio

import (
	"fmt"
	"sync"
)

// Admission never takes the segment lock. A stalled disk can build a bounded
// backlog; beyond that apply backpressure rather than drop history.
type appendQueue struct {
	mu      sync.Mutex
	stopped bool
	pending []appendJob
	bytes   int
	tail    chan struct{}
}

type appendJob struct {
	record   Record
	async    bool
	complete func(error)
	done     chan struct{}
}

// Enqueue returns the durable reservation, not a write acknowledgement.
// On successful admission complete is called exactly once, in stream order.
// The callback must not wait on the same queue.
func (s *Store) Enqueue(record Record, complete func(error)) (int64, error) {
	return s.submit(record, true, complete)
}

// Append shares ordering with Enqueue but waits for the write and rotation.
func (s *Store) Append(record Record) (int64, error) {
	result := make(chan error, 1)
	seq, err := s.submit(record, false, func(err error) { result <- err })
	if err != nil {
		return 0, err
	}
	if err := <-result; err != nil {
		return 0, err
	}
	return seq, nil
}

func (s *Store) submit(record Record, async bool, complete func(error)) (int64, error) {
	if err := s.ensureInit(); err != nil {
		return 0, err
	}
	var item *stream
	for {
		// stream checks Store.closed on each lookup. A stopped queue alone
		// means the stream was retired, not necessarily that the store closed.
		current, err := s.stream(record.Key(), true)
		if err != nil {
			return 0, err
		}
		if s.faults.beforeAdmission != nil {
			s.faults.beforeAdmission()
		}
		if current.queue.lockAdmission(len(record.Data)) {
			item = current
			break
		}
	}
	q := &item.queue
	defer q.mu.Unlock()
	seq, err := s.allocate()
	if err != nil {
		return 0, err
	}
	record.Sequence = seq
	q.tail = make(chan struct{})
	q.pending = append(q.pending, appendJob{record, async, complete, q.tail})
	q.bytes += len(record.Data)
	if len(q.pending) == 1 {
		go s.writePending(item)
	}
	return seq, nil
}

// On success the caller holds q.mu until the write is queued. Never
// acquire the store lock while holding q.mu, including on a retry.
func (q *appendQueue) lockAdmission(size int) bool {
	q.mu.Lock()
	for !q.stopped && len(q.pending) > 0 && (len(q.pending) >= 2048 || q.bytes+size > 8<<20) {
		head := q.pending[0].done
		q.mu.Unlock()
		<-head
		q.mu.Lock()
	}
	if q.stopped {
		q.mu.Unlock()
		return false
	}
	return true
}

func (s *Store) writePending(item *stream) {
	q := &item.queue
	for {
		q.mu.Lock()
		job := q.pending[0]
		q.mu.Unlock()
		item.mu.Lock()
		err := runFault(s.faults.append)
		if err == nil {
			err = s.appendLocked(item, job.record, job.async)
		}
		item.mu.Unlock()
		if job.complete != nil {
			job.complete(err)
		}
		// Reserve the next block off the live path, leaving a quarter block
		// for concurrent admissions while sequence.json is syncing.
		if job.async {
			s.reserveAhead()
		}
		q.mu.Lock()
		q.bytes -= len(job.record.Data)
		q.pending[0] = appendJob{}
		q.pending = q.pending[1:]
		close(job.done)
		idle := len(q.pending) == 0
		if idle {
			q.pending = nil
			q.tail = nil
		}
		q.mu.Unlock()
		if idle {
			return
		}
	}
}

// Wait only through the tail observed at entry, never for future traffic.
func (q *appendQueue) drain(stop bool) {
	q.mu.Lock()
	q.stopped = q.stopped || stop
	tail := q.tail
	q.mu.Unlock()
	if tail != nil {
		<-tail
	}
}

func (s *Store) Flush(key StreamKey) {
	s.lockTask(key.TaskID)
	item := s.streams[key]
	s.mu.Unlock()
	if item != nil {
		item.queue.drain(false)
	}
}

func (s *Store) allocate() (int64, error) {
	for {
		s.seqMu.Lock()
		if s.next < s.reserved {
			s.next++
			seq := s.next
			s.seqMu.Unlock()
			return seq, nil
		}
		s.seqMu.Unlock()
		s.reserveMu.Lock()
		err := s.reserve(0)
		s.reserveMu.Unlock()
		if err != nil {
			return 0, err
		}
	}
}

func (s *Store) reserveAhead() {
	if !s.reserveMu.TryLock() {
		return
	}
	defer s.reserveMu.Unlock()
	if err := s.reserve(sequenceReserveBlock / 4); err != nil {
		s.reportFailure("reserve", err)
	}
}

// reserveMu serializes reservation files; seqMu is never held across fsync.
func (s *Store) reserve(remaining int64) error {
	s.seqMu.Lock()
	target := s.reserved + sequenceReserveBlock
	needed := s.reserved-s.next <= remaining
	s.seqMu.Unlock()
	if !needed {
		return nil
	}
	if err := runFault(s.faults.reserve); err != nil {
		return err
	}
	if err := s.writeReservation(target); err != nil {
		return fmt.Errorf("reserve hardware io sequence: %w", err)
	}
	s.seqMu.Lock()
	s.reserved = target
	s.seqMu.Unlock()
	return nil
}
