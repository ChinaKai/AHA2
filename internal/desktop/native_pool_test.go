package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Real pool, queue, timers and framed exchanges. Only process creation and
// Job termination are replaced by pipes. No desktop API is reachable.
type pickerFixture struct {
	pool                       *nativeWorkerPool
	provider                   *nativeProvider
	starts, releases, requests atomic.Int32
	onSetup                    func(context.Context, []byte) bool
	onRequest                  func(context.Context, uint64, string) string
}

func newPickerFixture(t *testing.T) *pickerFixture {
	pool := newResidentPool(nativeWorkerIdle, nativePickerIdle)
	f := &pickerFixture{pool: pool, provider: &nativeProvider{run: pool.run, closeWorkers: pool.close}}
	pool.image = []byte("synthetic-image")
	pool.cleanup = func([]byte) { t.Error("synthetic request triggered input cleanup") }
	pool.spawn = func(source string) (*nativeResident, error) {
		f.starts.Add(1)
		ctx, cancel := context.WithCancel(pool.ctx)
		in, input := io.Pipe()
		output, out := io.Pipe()
		w := &nativeResident{source: source, input: input, scanner: bufio.NewScanner(output), done: make(chan struct{}),
			cancel: cancel, stderr: &nativeWorkerErrors{cancel: cancel}, releaseJob: func() { f.releases.Add(1) }}
		go func() {
			defer close(w.done)
			defer in.Close()
			defer out.Close()
			scan := bufio.NewScanner(in)
			scan.Buffer(nil, 262145)
			if !scan.Scan() {
				return
			}
			if f.onSetup != nil && !f.onSetup(ctx, scan.Bytes()) {
				return
			}
			if _, err := fmt.Fprintln(out, `{"id":0,"result":{"ok":true}}`); err != nil {
				return
			}
			var previous uint64
			for scan.Scan() {
				var frame struct {
					ID      uint64
					Request nativeRequest
				}
				if err := json.Unmarshal(scan.Bytes(), &frame); err != nil || frame.ID <= previous {
					t.Error("invalid request or sequence reset")
					return
				}
				previous = frame.ID
				n := f.requests.Add(1)
				response := fmt.Sprintf(`{"id":%d,"result":{"ok":true,"targets":{"windows":[{"id":"fresh-%d"}]}}}`, frame.ID, n)
				if f.onRequest != nil {
					response = f.onRequest(ctx, frame.ID, frame.Request.Operation)
				}
				if ctx.Err() != nil {
					return
				}
				if _, err := fmt.Fprintln(out, response); err != nil {
					return
				}
			}
		}()
		return w, nil
	}
	return f
}

func (f *pickerFixture) read(t *testing.T, want string) {
	t.Helper()
	v, err := f.provider.Targets(context.Background())
	if err != nil || len(v.Windows) != 1 || v.Windows[0].ID != want {
		t.Fatalf("catalog = %+v, err = %v, want %s", v, err, want)
	}
	synctest.Wait()
}

func TestNativePoolSetupIsolation(t *testing.T) {
	f := newPickerFixture(t)
	defer f.pool.close()
	image := f.pool.setup(standardWorkerSource, "capture")
	if string(image) != "dll:"+base64.StdEncoding.EncodeToString(f.pool.image) {
		t.Fatal("missing fixed read-only image")
	}
	for _, item := range []struct{ lane, source string }{{"action", standardWorkerSource}, {"capture", standardWorkerSource + "//fixture"}} {
		var data struct{ Lane, Source string }
		if json.Unmarshal(f.pool.setup(item.source, item.lane), &data) != nil || data.Source != item.source || data.Lane != item.lane {
			t.Fatal("image replaced action or alternate source")
		}
	}
	f.pool.image = nil
	if !json.Valid(f.pool.setup(standardWorkerSource, "capture")) {
		t.Fatal("plain Go build requires source compilation")
	}
}

func fixtureResident(lane *nativeWorkerLane) *nativeResident {
	lane.mu.Lock()
	defer lane.mu.Unlock()
	return lane.worker
}

func TestNativePoolIdleRevisitAndHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPickerFixture(t)
		defer f.pool.close()
		p := f.pool
		m := New(f.provider)
		defer m.Close()
		for range 100 {
			m.Status("fixture")
		}
		time.Sleep(5 * time.Minute)
		if f.starts.Load() != 0 {
			t.Fatal("status probe launched helper")
		}
		f.read(t, "fresh-1")
		original := fixtureResident(&p.picker)
		if bytes.Contains(original.scanner.Bytes(), []byte("fresh")) {
			t.Fatal("scanner retained catalog")
		}
		time.Sleep(220 * time.Second)
		f.read(t, "fresh-2")
		time.Sleep(231 * time.Second)
		f.read(t, "fresh-3")
		time.Sleep(199 * time.Second)
		f.read(t, "fresh-4")
		if f.starts.Load() != 1 || f.requests.Load() != 4 {
			t.Fatal("restarted or cached a catalog")
		}
		time.Sleep(239 * time.Second)
		if _, err := f.provider.Windows(context.Background()); err != nil {
			t.Fatal(err)
		}
		if fixtureResident(&p.capture) != original || fixtureResident(&p.picker) != nil || p.capture.nextID != 5 {
			t.Fatal("cold capture did not inherit worker and sequence")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if f.releases.Load() != 0 {
			t.Fatal("stale picker timer reaped capture")
		}
		f.read(t, "fresh-6")
		if f.starts.Load() != 2 || fixtureResident(&p.picker) == original {
			t.Fatal("picker stole live capture")
		}
		time.Sleep(28 * time.Second)
		synctest.Wait()
		if f.releases.Load() != 1 || fixtureResident(&p.capture) != nil || fixtureResident(&p.picker) == nil {
			t.Fatal("capture kept picker idle policy")
		}
		time.Sleep(212 * time.Second)
		synctest.Wait()
		if f.releases.Load() != 2 || fixtureResident(&p.picker) != nil {
			t.Fatal("picker exceeded four idle minutes")
		}
		f.read(t, "fresh-7")
		if f.starts.Load() != 3 {
			t.Fatal("missing post-idle restart")
		}
		m.Close()
		if f.releases.Load() != 3 {
			t.Fatal("close did not reap worker")
		}
	})
}

func TestNativePoolColdCancelAndSuccessor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPickerFixture(t)
		defer f.pool.close()
		gate := make(chan struct{})
		f.onSetup = func(ctx context.Context, setup []byte) bool {
			if !bytes.HasPrefix(setup, []byte("dll:")) {
				t.Error("unexpected setup")
			}
			select {
			case <-gate:
				return true
			case <-ctx.Done():
				return false
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		first := make(chan error, 1)
		go func() { _, err := f.provider.Targets(ctx); first <- err }()
		synctest.Wait()
		if f.starts.Load() != 1 {
			t.Fatal("setup not reached")
		}
		at := time.Now()
		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) || time.Since(at) >= time.Second {
			t.Fatal("waited for setup", err)
		}
		if _, err := f.provider.Targets(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal("canceled request reentered queue")
		}
		fresh := make(chan Targets, 1)
		go func() { v, _ := f.provider.Targets(context.Background()); fresh <- v }()
		synctest.Wait()
		if f.starts.Load() != 1 || f.requests.Load() != 0 {
			t.Fatal("duplicate startup or background enumeration")
		}
		close(gate)
		v := <-fresh
		synctest.Wait()
		if len(v.Windows) != 1 || v.Windows[0].ID != "fresh-1" || f.starts.Load() != 1 || f.requests.Load() != 1 {
			t.Fatal("successor did not reuse setup")
		}
	})
}

func TestNativePoolFailedSetupAndReplyRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPickerFixture(t)
		defer f.pool.close()
		f.onSetup = func(_ context.Context, data []byte) bool {
			if f.starts.Load() == 1 {
				return false
			}
			if !json.Valid(data) {
				t.Error("failed image reused")
			}
			return true
		}
		f.onRequest = func(context.Context, uint64, string) string { return `{"id":22,"result":{"ok":true}}` }
		for i := int32(1); i <= 2; i++ {
			_, err := f.provider.Targets(context.Background())
			synctest.Wait()
			if err == nil || err.Error() != "desktop helper failed" || f.starts.Load() != i || f.releases.Load() != i || f.requests.Load() != i-1 {
				t.Fatal("failure replayed or not reaped", i, err)
			}
		}
		f.onRequest = nil
		f.read(t, "fresh-2")
	})
}

func TestNativePoolCloseDuringSetup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPickerFixture(t)
		f.onSetup = func(ctx context.Context, _ []byte) bool { <-ctx.Done(); return false }
		done := make(chan error, 1)
		go func() { _, err := f.provider.Targets(context.Background()); done <- err }()
		synctest.Wait()
		at := time.Now()
		f.provider.Close()
		if <-done == nil || time.Since(at) >= time.Second || f.releases.Load() != 1 || f.requests.Load() != 0 {
			t.Fatal("close leaked pending start")
		}
		if _, err := f.provider.Targets(context.Background()); err == nil || f.starts.Load() != 1 {
			t.Fatal("closed provider restarted")
		}
	})
}

func TestNativePoolActiveCancelLeavesOtherLanesLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPickerFixture(t)
		defer f.pool.close()
		f.onRequest = func(ctx context.Context, id uint64, op string) string {
			if op == "targets" {
				<-ctx.Done()
			}
			return fmt.Sprintf(`{"id":%d,"result":{"ok":true}}`, id)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := f.provider.Targets(ctx); done <- err }()
		synctest.Wait()
		if f.requests.Load() != 1 {
			t.Fatal("not in enumeration")
		}
		for _, op := range []string{"windows", "act"} {
			if _, err := f.provider.call(context.Background(), nativeRequest{Operation: op}); err != nil {
				t.Fatal(err)
			}
		}
		cancel()
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("enumeration not canceled")
		}
		synctest.Wait()
		if f.starts.Load() != 3 || f.releases.Load() != 1 {
			t.Fatal("cross-lane cancellation")
		}
		f.onRequest = nil
		f.read(t, "fresh-4")
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if f.releases.Load() != 3 {
			t.Fatal("action or capture idle policy changed")
		}
	})
}
