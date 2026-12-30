package hardware

import "sync"

// Match COMMTIMEOUTS. MAXDWORD for both read fields returns buffered bytes
// immediately or waits up to 100 ms for the first byte.
type serialTimeoutConfig struct {
	ReadIntervalTimeout, ReadTotalTimeoutMultiplier, ReadTotalTimeoutConstant uint32
	WriteTotalTimeoutMultiplier, WriteTotalTimeoutConstant                    uint32
}

func serialTimeouts() serialTimeoutConfig {
	return serialTimeoutConfig{
		ReadIntervalTimeout: ^uint32(0), ReadTotalTimeoutMultiplier: ^uint32(0),
		ReadTotalTimeoutConstant: 100, WriteTotalTimeoutConstant: 1000,
	}
}

// Serialize only submission with cancellation. Waiting for completion while
// holding mu would prevent the opposite direction and Close from proceeding.
type serialOperations struct {
	mu      sync.Mutex
	closed  bool
	pending sync.WaitGroup
	once    sync.Once
	err     error
}

func (ops *serialOperations) submit(start func()) bool {
	ops.mu.Lock()
	defer ops.mu.Unlock()
	if ops.closed {
		return false
	}
	ops.pending.Add(1)
	start()
	return true
}

func (ops *serialOperations) close(cancel func(), release func() error) error {
	ops.once.Do(func() {
		ops.mu.Lock()
		ops.closed = true
		ops.mu.Unlock()
		cancel()
		ops.pending.Wait()
		ops.err = release()
	})
	return ops.err
}
