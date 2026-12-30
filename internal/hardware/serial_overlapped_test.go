package hardware

import (
	"testing"
	"time"
)

func TestSerialTimeoutsAndCancelBeforeRelease(t *testing.T) {
	if got := serialTimeouts(); got != (serialTimeoutConfig{0xffffffff, 0xffffffff, 100, 0, 1000}) {
		t.Fatalf("timeouts: %+v", got)
	}
	var ops serialOperations
	cancelled, released := make(chan struct{}), make(chan struct{})
	for range 2 {
		if !ops.submit(func() {}) {
			t.Fatal("second direction blocked")
		}
	}
	closePort := func() { _ = ops.close(func() { close(cancelled) }, func() error { close(released); return nil }) }
	go closePort()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("cancel blocked behind pending I/O")
	}
	if ops.submit(func() {}) {
		t.Fatal("submitted after cancellation")
	}
	ops.pending.Done()
	select {
	case <-released:
		t.Fatal("released handle with outstanding I/O")
	default:
	}
	ops.pending.Done()
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("close hung")
	}
	closePort()
}
