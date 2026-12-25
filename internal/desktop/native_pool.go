package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	nativeWorkerIdle = 30 * time.Second
	// One dedicated read-only picker can bridge short task switches. Never
	// retain a transferred capture (potentially holding image buffers) longer.
	nativePickerIdle = 4 * time.Minute
)

var nativeReadOnlyImage []byte

var standardWorkerSource = nativeSource + "\n" + foregroundNativeSource + "\n" + nativePreviewSource + "\n" + nativeWorkerSource

// Setup never contains request data. Only the exact built-in read-only
// protocol can load the package image. Fault-injection sources compile as-is.
func (pool *nativeWorkerPool) setup(source, lane string) []byte {
	if len(pool.image) != 0 && !pool.imageFailed.Load() && lane == "capture" && source == standardWorkerSource {
		return []byte("dll:" + base64.StdEncoding.EncodeToString(pool.image))
	}
	data, _ := json.Marshal(struct {
		Source string `json:"source"`
		Lane   string `json:"lane"`
	}{source, lane})
	return data
}

type nativeWorkerPool struct {
	ctx         context.Context
	cancel      context.CancelFunc
	image       []byte
	imageFailed atomic.Bool
	spawn       func(string) (*nativeResident, error)
	cleanup     func([]byte)
	pickerIdle  time.Duration
	idle        time.Duration
	picker      nativeWorkerLane
	capture     nativeWorkerLane
	action      nativeWorkerLane
}

type nativeWorkerLane struct {
	mu     sync.Mutex
	worker *nativeResident
	nextID uint64
}

type nativeResident struct {
	cmd        *exec.Cmd
	cancel     context.CancelFunc
	releaseJob func()
	input      io.WriteCloser
	scanner    *bufio.Scanner
	stderr     *nativeWorkerErrors
	done       chan struct{}
	source     string
	idle       *time.Timer
	lastUsed   time.Time
}

// Diagnostics never leave the helper boundary. Per-request IDs avoid mixing
// delayed stderr markers from a completed request with the next input batch.
type nativeWorkerErrors struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	cancel context.CancelFunc
}

func (w *nativeWorkerErrors) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(data) > (16<<10)-w.buffer.Len() {
		w.cancel()
		return 0, errors.New("desktop helper output limit exceeded")
	}
	return w.buffer.Write(data)
}

func (w *nativeWorkerErrors) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buffer.Reset()
}

func (w *nativeWorkerErrors) interrupted(id uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	suffix := strconv.FormatUint(id, 10) + ";"
	return bytes.LastIndex(w.buffer.Bytes(), []byte("aha_input_begin;"+suffix)) >
		bytes.LastIndex(w.buffer.Bytes(), []byte("aha_input_end;"+suffix))
}

func newResidentPool(idle, pickerIdle time.Duration) *nativeWorkerPool {
	ctx, cancel := context.WithCancel(context.Background())
	return &nativeWorkerPool{ctx: ctx, cancel: cancel, idle: idle, pickerIdle: pickerIdle, image: nativeReadOnlyImage}
}

func (pool *nativeWorkerPool) start(ctx context.Context, source, lane string) (*nativeResident, error) {
	return pool.startWithSetup(ctx, source, pool.setup(source, lane))
}

func (pool *nativeWorkerPool) startWithSetup(ctx context.Context, source string, setup []byte) (*nativeResident, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	worker, err := pool.spawn(source)
	if err != nil {
		return nil, err
	}
	// spawn returns only after Job containment. No request has been sent yet.
	ready, err := worker.exchange(ctx, setup, 0)
	if err != nil || !bytes.Equal(ready, []byte(`{"ok":true}`)) {
		worker.stop()
		if bytes.HasPrefix(setup, []byte("dll:")) && ctx.Err() == nil && pool.ctx.Err() == nil && !pool.imageFailed.Swap(true) {
			// Never retry a request. Let subsequent starts use the original
			// compiler if this host could not load the embedded assembly.
			slog.Warn("desktop helper image startup failed, using source on next start")
		}
		return nil, errors.New("desktop helper startup failed")
	}
	return worker, nil
}

func (pool *nativeWorkerPool) run(ctx context.Context, packet []byte) ([]byte, error) {
	var decoded struct {
		Source  string        `json:"source"`
		Request nativeRequest `json:"request"`
	}
	if len(packet) > 262144 || json.Unmarshal(packet, &decoded) != nil {
		return nil, errors.New("desktop invalid_request")
	}
	var lane *nativeWorkerLane
	laneName := "capture"
	switch decoded.Request.Operation {
	case "targets":
		lane = &pool.picker
	case "windows", "observe", "foreground_observe", "foreground_preview":
		lane = &pool.capture
	case "act", "foreground_act", "foreground_new_desktop", "target_select":
		lane, laneName = &pool.action, "action"
	default:
		return nil, errors.New("desktop invalid_request")
	}
	if !lane.mu.TryLock() {
		return nil, failure("busy")
	}
	defer lane.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if pool.ctx.Err() != nil {
		return nil, errors.New("desktop provider closed")
	}
	// Standard requests share a fixed compilation. Internal fault-injection tests
	// can supply an alternate source, never exposed in the owner/agent protocol.
	source := decoded.Source
	if source == nativeSource || source == nativeSource+"\n"+foregroundNativeSource {
		source = standardWorkerSource
	} else {
		source += "\n" + nativePreviewSource + "\n" + nativeWorkerSource
	}
	// The picker runs the same read-only protocol as capture. After sharing,
	// move its idle process (including sequence space) to the first cold
	// capture, but never wait for a listing or preempt a live preview.
	if lane == &pool.capture && lane.worker == nil && pool.picker.mu.TryLock() {
		if w := pool.picker.worker; w != nil && w.source == source {
			if w.idle != nil {
				w.idle.Stop()
			}
			lane.worker, lane.nextID = w, pool.picker.nextID
			pool.picker.worker = nil
		}
		pool.picker.mu.Unlock()
	}
	if lane.worker != nil && lane.worker.source != source {
		lane.worker.stop()
		lane.worker = nil
	}
	if lane.worker != nil {
		select {
		case <-lane.worker.done:
			lane.worker.stop()
			lane.worker = nil
		default:
		}
	}
	if lane.worker == nil {
		startCtx := ctx
		if lane == &pool.picker && source == standardWorkerSource {
			// Only the fixed helper setup can survive a task switch. The
			// enumeration itself always uses the original request context.
			var cancel context.CancelFunc
			startCtx, cancel = context.WithTimeout(pool.ctx, operationTTL)
			defer cancel()
		}
		started := time.Now()
		setup := pool.setup(source, laneName)
		worker, err := pool.startWithSetup(startCtx, source, setup)
		if lane == &pool.picker {
			slog.Info("desktop targets startup", "setup_ms", time.Since(started).Milliseconds(),
				"precompiled", bytes.HasPrefix(setup, []byte("dll:")), "failed", err != nil, "caller_gone", ctx.Err() != nil)
		}
		if err != nil {
			return nil, err
		}
		lane.worker = worker
	}
	worker := lane.worker
	if lane == &pool.picker && ctx.Err() != nil {
		pool.armIdle(lane, worker)
		return nil, ctx.Err()
	}
	if worker.idle != nil {
		worker.idle.Stop()
	}
	lane.nextID++
	id := lane.nextID
	request, err := json.Marshal(struct {
		ID      uint64        `json:"id"`
		Request nativeRequest `json:"request"`
	}{id, decoded.Request})
	if err != nil {
		return nil, errors.New("desktop request encoding failed")
	}
	worker.stderr.reset()
	result, err := worker.exchange(ctx, request, id)
	if err != nil || ctx.Err() != nil || pool.ctx.Err() != nil {
		// Do not restart/replay this request: the target may have accepted input.
		worker.stop()
		lane.worker = nil
		if worker.stderr.interrupted(id) {
			pool.cleanup(packet)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			err = errors.New("desktop provider closed")
		}
		return nil, err
	}
	if lane == &pool.picker {
		// RawMessage copied the result. Don't retain a catalog in the
		// scanner for the duration of the extended picker idle period.
		clear(worker.scanner.Bytes())
	}
	pool.armIdle(lane, worker)
	return result, nil
}

func (pool *nativeWorkerPool) armIdle(lane *nativeWorkerLane, worker *nativeResident) {
	if worker.idle != nil {
		worker.idle.Stop()
	}
	idle := pool.idle
	if lane == &pool.picker && worker.source == standardWorkerSource {
		idle = pool.pickerIdle
	}
	worker.lastUsed = time.Now()
	worker.idle = time.AfterFunc(idle, func() {
		lane.mu.Lock()
		defer lane.mu.Unlock()
		if lane.worker == worker && time.Since(worker.lastUsed) >= idle {
			worker.stop()
			lane.worker = nil
		}
	})
}

func (worker *nativeResident) exchange(ctx context.Context, request []byte, id uint64) ([]byte, error) {
	type reply struct {
		result []byte
		err    error
	}
	done := make(chan reply, 1)
	go func() {
		if err := ctx.Err(); err != nil {
			done <- reply{err: err}
			return
		}
		if _, err := worker.input.Write(append(request, '\n')); err != nil {
			done <- reply{err: err}
			return
		}
		if !worker.scanner.Scan() {
			done <- reply{err: errors.New("desktop helper ended without a response")}
			return
		}
		var frame struct {
			ID     *uint64         `json:"id"`
			Result json.RawMessage `json:"result"`
		}
		data := worker.scanner.Bytes()
		if len(data) > nativeMaxOutput || json.Unmarshal(data, &frame) != nil || frame.ID == nil || *frame.ID != id ||
			len(frame.Result) == 0 {
			done <- reply{err: errors.New("desktop helper returned an invalid response")}
			return
		}
		done <- reply{result: frame.Result}
	}()
	select {
	case response := <-done:
		return response.result, response.err
	case <-ctx.Done():
		worker.cancel()
		_ = worker.input.Close()
		<-done
		return nil, ctx.Err()
	}
}

func (worker *nativeResident) stop() {
	if worker.idle != nil {
		worker.idle.Stop()
	}
	worker.cancel()
	_ = worker.input.Close()
	<-worker.done
	worker.releaseJob()
}

func (pool *nativeWorkerPool) close() error {
	pool.cancel()
	for _, lane := range []*nativeWorkerLane{&pool.capture, &pool.action, &pool.picker} {
		lane.mu.Lock()
		if lane.worker != nil {
			lane.worker.stop()
			lane.worker = nil
		}
		lane.mu.Unlock()
	}
	return nil
}
