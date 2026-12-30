package hardware

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type delayedRecorder struct {
	memoryRecorder
	callbacks chan func(error)
	flushed   chan struct{}
	release   chan struct{}
}

func (r *delayedRecorder) EnqueueHardwareIO(event domain.HardwareIOEvent, complete func(error)) (int64, error) {
	r.callbacks <- complete
	return 41, nil
}

func (r *delayedRecorder) FlushHardwareIO(taskID, hardwareID, transport string) {
	close(r.flushed)
	<-r.release
}

func TestLiveOutputBeforeStorageAndDisconnectWaitsForFlush(t *testing.T) {
	recorder := &delayedRecorder{callbacks: make(chan func(error), 2), flushed: make(chan struct{}), release: make(chan struct{})}
	manager := NewManager(recorder)
	port, peer := net.Pipe()
	defer peer.Close()
	key := attachmentKey("task", "board", "serial")
	session := &terminalSession{manager: manager, conn: port, transport: "serial", status: "running",
		attachments: map[string]attachment{key: {taskID: "task", hardwareID: "board"}}, subscribers: map[string]liveSubscriber{}}
	manager.attachments[key] = session
	events, cancel, err := manager.Subscribe("task", "board", "serial")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	next := func() LiveEvent {
		select {
		case event := <-events:
			return event
		case <-time.After(time.Second):
			t.Fatal("live stream blocked")
			return LiveEvent{}
		}
	}
	session.recordOutput([]byte("hello"), "runtime")
	if e := next(); e.Sequence != 41 || string(e.Data) != "hello" {
		t.Fatalf("before write: %+v", e)
	}
	(<-recorder.callbacks)(errors.New("disk full"))
	if e := next(); manager.RecordFailures() != 1 || !strings.Contains(e.Status.RecordError, "disk full") {
		t.Fatalf("failure: %+v", e)
	}
	session.record("tx", "a", "websocket", nil, nil)
	done := make(chan struct{})
	go func() { manager.Disconnect("task", "board", "serial"); close(done) }()
	select {
	case <-recorder.flushed:
	case <-time.After(time.Second):
		t.Fatal("no flush")
	}
	select {
	case <-done:
		t.Fatal("disconnect returned before flush")
	default:
	}
	(<-recorder.callbacks)(nil)
	close(recorder.release)
	<-done
	if session.statusFor("task", "board", false).RecordError != "" {
		t.Fatal("failed to clear error")
	}
}

func TestTerminalEOFPublishesDisconnectedStatus(t *testing.T) {
	port, peer := net.Pipe()
	target := attachment{taskID: "task", hardwareID: "board"}
	live := make(chan LiveEvent, 1)
	session := &terminalSession{
		manager: NewManager(nil), conn: port, transport: "serial", status: "running",
		outputRedactor: newSecretStream(""),
		subscribers:    map[string]liveSubscriber{"reader": {attachment: target, events: live}},
	}
	go session.readLoop()
	_ = peer.Close()
	select {
	case event := <-live:
		if event.Type != "status" || event.Status.Connected || event.Status.Status != "disconnected" {
			t.Fatalf("EOF: %+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("missing disconnect status")
	}
}

type blockingClosePort struct {
	net.Conn
	started, release chan struct{}
}

func (p *blockingClosePort) Close() error {
	close(p.started)
	<-p.release
	return p.Conn.Close()
}

func TestDisconnectClosesOutsideManagerLock(t *testing.T) {
	for _, eof := range []bool{false, true} {
		name := "disconnect"
		if eof {
			name = "concurrent EOF"
		}
		t.Run(name, func(t *testing.T) {
			manager := NewManager(nil)
			port, peer := net.Pipe()
			slow := &blockingClosePort{port, make(chan struct{}), make(chan struct{})}
			unblock := sync.OnceFunc(func() { close(slow.release) })
			defer manager.Close()
			defer peer.Close()
			defer unblock()
			manager.openSerial = func(string, int) (io.ReadWriteCloser, error) { return slow, nil }
			request := ConnectRequest{TaskID: "task", HardwareID: "board", Transport: "serial",
				Group: domain.HardwareGroup{ID: "board", Mode: domain.HardwareModeSerial, Serial: domain.HardwareSerialConfig{Device: "COM3"}}}
			if _, err := manager.Connect(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			events, cancel, err := manager.Subscribe("task", "board", "serial")
			if err != nil {
				t.Fatal(err)
			}
			defer cancel()
			if eof {
				_ = peer.Close()
				select {
				case <-slow.started:
				case <-time.After(2 * time.Second):
					t.Fatal("EOF did not start closing the port")
				}
			}
			done := make(chan struct{})
			go func() { manager.Disconnect("task", "board", "serial"); close(done) }()
			select {
			case <-slow.started:
			case <-time.After(2 * time.Second):
				t.Fatal("disconnect did not close the port")
			}
			select {
			case _, ok := <-events:
				if ok {
					t.Fatal("still subscribed")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("did not detach")
			}
			checked := make(chan struct{})
			go func() { manager.Status("other", "board", "serial", false); close(checked) }()
			select {
			case <-checked:
			case <-time.After(time.Second):
				t.Fatal("port shutdown blocked unrelated status")
			}
			ctx, stop := context.WithCancel(t.Context())
			stop()
			if _, err := manager.Connect(ctx, request); !errors.Is(err, context.Canceled) {
				t.Fatalf("reopened a closing port: %v", err)
			}
			unblock()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("disconnect hung after port closed")
			}
		})
	}
}
