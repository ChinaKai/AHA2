package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/desktop"
	"github.com/ChinaKai/AHA2/internal/store"
)

// The simulated provider has no native handles. Both variants use the real
// Manager, authenticated HTTP actions, socket flow control and built Web panel.
type feedbackFixture struct {
	desktopFixture
	scenario      string
	captureDelay  time.Duration
	captureFloor  time.Duration
	trace         bool
	mu            sync.Mutex
	actions       []string
	executedDelta float64
}

func (p *feedbackFixture) ActForeground(ctx context.Context, w desktop.Window, a desktop.Action, o desktop.Observation) error {
	if p.scenario != "" {
		p.mu.Lock()
		defer p.mu.Unlock()
		if a.Kind == "scroll" {
			p.executedDelta += a.DeltaY
		}
		event := a.Kind
		if a.Kind == "key" && slices.Equal(a.Keys, []string{"LEFT"}) {
			event = "key:LEFT"
		}
		if event == "click" || event == "drag" {
			// Synthetic presses begin at the center of the 1920x1080 surface.
			// A deliberate drag ends three quarters of the way across.
			if a.X < 959 || a.X > 961 || a.Y < 539 || a.Y > 541 ||
				(event == "drag" && (a.EndX < 1439 || a.EndX > 1441 || a.EndY < 539 || a.EndY > 541)) {
				event = fmt.Sprintf("%s(%.2f,%.2f -> %.2f,%.2f)", event, a.X, a.Y, a.EndX, a.EndY)
			}
		}
		if a.Button == "right" {
			event += ":right"
		}
		p.actions = append(p.actions, event)
		if p.trace {
			fmt.Printf("action %d %s %d\n", time.Now().UnixMilli(), event, len(p.actions))
		}
	}
	return p.desktopFixture.ActForeground(ctx, w, a, o)
}

// Delay only a completed HTTP observation, outside the manager's capture epoch.
type delayedPreviewWriter struct {
	http.ResponseWriter
	delay time.Duration
}

func (w delayedPreviewWriter) WriteHeader(status int) {
	if status == http.StatusOK {
		time.Sleep(w.delay)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (p *feedbackFixture) ObservePreview(ctx context.Context, w desktop.Window, o desktop.FrameOptions) (desktop.Observation, error) {
	started := time.Now()
	if p.trace {
		before := p.calls.Load()
		defer func() {
			fmt.Printf("capture %d %d %d %d %d\n", started.UnixMilli(), time.Now().UnixMilli(), before, p.calls.Load(), o.MaxWidth)
		}()
	}
	if p.captureDelay > 0 {
		select {
		case <-ctx.Done():
			return desktop.Observation{}, ctx.Err()
		case <-time.After(p.captureDelay):
		}
	}
	frame, _ := p.ObserveForeground(ctx, w)
	frame.Width, frame.Height, frame.Mime = 1920, 1080, "image/jpeg"
	width := min(o.MaxWidth, o.MaxHeight*16/9)
	height := width * 9 / 16
	frame.PreviewWidth, frame.PreviewHeight = width, height
	seq := int(p.calls.Load())
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	// Repeated small 5x7 glyphs and a scrolling row offset. Render in source
	// coordinates, then sample into the requested preview.
	glyphs := [][7]int{{14, 17, 17, 31, 17, 17, 17}, {17, 17, 17, 31, 17, 17, 17}, {14, 17, 19, 21, 25, 17, 14}, {14, 17, 1, 2, 4, 8, 31}}
	for y := 0; y < height; y++ {
		sy := (y*1080/height + seq*7) % 24
		if sy >= 14 {
			continue
		}
		for x := 0; x < width; x++ {
			sx := x * 1920 / width
			if sx%96 < 56 && glyphs[sx/14%4][sy/2]&(16>>(sx%14/2)) != 0 {
				img.SetRGBA(x, y, color.RGBA{24, 43, 76, 255})
			}
		}
	}
	marker := color.RGBA{0, 0, 255, 255}
	if seq%2 != 0 {
		marker = color.RGBA{255, 0, 0, 255}
	}
	draw.Draw(img, image.Rect(width*2/5, height*2/5, width*3/5, height*3/5), image.NewUniform(marker), image.Point{}, draw.Src)
	if p.scenario != "" {
		// Encode the number of executed actions in eight wide cells. The
		// inverted second row detects bad reads even at the lowest JPEG tier.
		for bit := range 8 {
			top, bottom := image.Black, image.White
			if seq&(1<<bit) != 0 {
				top, bottom = bottom, top
			}
			left, right := bit*width/8, (bit+1)*width/8
			draw.Draw(img, image.Rect(left, height*3/4, right, height*7/8), top, image.Point{}, draw.Src)
			draw.Draw(img, image.Rect(left, height*7/8, right, height), bottom, image.Point{}, draw.Src)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: o.Quality}); err != nil {
		return frame, err
	}
	frame.Image = base64.StdEncoding.EncodeToString(buf.Bytes())
	// Keep the full JPEG work. Pad only the remainder, inside the capture
	// epoch, so a faster builder cannot hide a collision or a late body.
	if p.captureFloor > 0 {
		select {
		case <-ctx.Done():
			return desktop.Observation{}, ctx.Err()
		case <-time.After(p.captureFloor - time.Since(started)):
		}
	}
	return frame, nil
}

func TestDesktopFeedbackLoopback(t *testing.T) {
	mode := os.Getenv("AHA_DESKTOP_FEEDBACK")
	if mode == "ws-slow" {
		p := &feedbackFixture{scenario: mode, captureDelay: 100 * time.Millisecond, trace: os.Getenv("AHA_DESKTOP_TRACE") == "1"}
		runDesktopFeedback(t, p, desktop.Window{ID: "fixture"}, .5, .5)
		return
	}
	if !slices.Contains([]string{"synthetic", "http-fallback", "http-boundary", "http-delivery", "http-upgrade", "http-expiry", "http-batch", "http-deadline"}, mode) {
		t.Skip("opt-in synthetic JPEG loopback")
	}
	if mode != "synthetic" {
		type testCase struct {
			name      string
			captureMS int
		}
		scenarios := []testCase{
			{"normal", 0}, {"slow-capture", 100}, {"slow-response", 0}, {"recovery-key", 100},
			{"capture-175", 175}, {"capture-195", 195}, {"capture-220", 220},
		}
		if mode == "http-boundary" {
			scenarios = []testCase{
				{"retry-focus", 100}, {"capture-250", 250}, {"capture-270", 270}, {"capture-320", 320},
			}
		}
		if mode == "http-delivery" {
			scenarios = []testCase{{"delivery-387", 270}, {"delivery-437", 320}}
		}
		if mode == "http-expiry" {
			scenarios = []testCase{{"on-time", 370}, {"expired", 370}}
		}
		if mode == "http-batch" {
			scenarios = []testCase{{"batch-poll", 370}}
		}
		if mode == "http-deadline" {
			scenarios = []testCase{{"merge-control", 0}, {"before-queue", 0}, {"after-check", 0}, {"before-send", 0}}
		}
		if mode == "http-upgrade" {
			scenarios = []testCase{
				{"click-during", 0}, {"click-after", 0}, {"wheel-during", 0}, {"wheel-after", 0},
				{"drag-during", 0}, {"click-shift-during", 0}, {"click-shift-after", 0},
				{"click-resize-during", 0}, {"click-resize-after", 0},
				{"touch-resize-during", 0}, {"touch-resize-after", 0},
				{"touch-css-during", 0}, {"touch-css-after", 0},
				{"touch-both-during", 0}, {"touch-both-after", 0},
				{"touch-stable-during", 0}, {"touch-stable-after", 0}, {"touch-drag-during", 0},
				{"key-during", 0}, {"key-after", 0}, {"key-blur", 0},
			}
		}
		for _, scenario := range scenarios {
			t.Run(scenario.name, func(t *testing.T) {
				p := &feedbackFixture{trace: os.Getenv("AHA_DESKTOP_TRACE") == "1", scenario: scenario.name, captureDelay: time.Duration(scenario.captureMS) * time.Millisecond}
				if mode == "http-delivery" {
					p.captureFloor = p.captureDelay + 117*time.Millisecond
				}
				var want []string
				switch scenario.name {
				case "recovery-key":
					want = []string{"scroll", "scroll", "key:LEFT"}
				case "touch-resize-during", "touch-resize-after", "touch-css-during", "touch-css-after",
					"touch-both-during", "touch-both-after", "touch-stable-during", "touch-stable-after":
					want = []string{"click:right"}
				case "drag-during", "touch-drag-during":
					want = []string{"drag"}
				case "click-during", "click-after", "click-shift-during", "click-shift-after", "click-resize-during", "click-resize-after":
					want = []string{"click"}
				case "key-during", "key-after":
					want = []string{"key:LEFT", "scroll"}
				case "key-blur":
					want = []string{"key:LEFT"}
				case "expired", "before-queue", "after-check", "before-send":
					want = []string{"scroll"}
				case "wheel-during", "wheel-after", "on-time", "batch-poll", "merge-control":
					want = []string{"scroll", "scroll"}
				}
				if want != nil {
					t.Cleanup(func() {
						p.mu.Lock()
						defer p.mu.Unlock()
						t.Logf("actions executed by provider: %v", p.actions)
						if !slices.Equal(p.actions, want) {
							t.Error("unexpected input order or duplicate")
						}
					})
				}
				runDesktopFeedback(t, p, desktop.Window{ID: "fixture"}, .5, .5)
			})
		}
		return
	}
	runDesktopFeedback(t, &feedbackFixture{}, desktop.Window{ID: "fixture"}, .5, .5)
}

func runDesktopFeedback(t *testing.T, p desktop.Provider, w desktop.Window, x, y float64) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task := createHardwareAPITask(t, db)
	m := desktop.New(p)
	defer m.Close()
	if _, err = m.OpenSharedTarget(ctx, task.ID, desktop.TargetSelection{Kind: "window", WindowID: w.ID}, "foreground", true); err != nil {
		t.Fatal(err)
	}
	api := New(Config{Store: db, Auth: auth.NewService(db, "setup-test", time.Hour), App: app.NewService(db, nil, app.StubExecutor{}), Desktop: m})
	mux := http.NewServeMux()
	handler := api.Handler()
	mux.Handle("/api/", handler)
	sim, synthetic := p.(*feedbackFixture)
	fallback := synthetic && sim.scenario != "" && sim.scenario != "ws-slow"
	var upgrades atomic.Int32
	if synthetic && sim.scenario != "" {
		// Only aggregate synthetic input in the loopback fixture. Read after
		// the burst so this measurement does not change request scheduling.
		mux.HandleFunc("GET /api/fixture/executed", func(w http.ResponseWriter, _ *http.Request) {
			sim.mu.Lock()
			defer sim.mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"actions": len(sim.actions), "delta": sim.executedDelta})
		})
	}
	var upgradeCase, expiryCase, deadlineCase string
	if fallback {
		if os.Getenv("AHA_DESKTOP_FEEDBACK") == "http-deadline" {
			deadlineCase = sim.scenario
		}
		if os.Getenv("AHA_DESKTOP_FEEDBACK") == "http-expiry" || sim.scenario == "batch-poll" {
			expiryCase = sim.scenario
		}
		// Hold only the second real upgrade until the page reaches the
		// intended input boundary. The first refusal establishes HTTP.
		reached, release := make(chan struct{}), make(chan struct{})
		if os.Getenv("AHA_DESKTOP_FEEDBACK") == "http-upgrade" {
			upgradeCase = sim.scenario
			var once sync.Once
			mux.HandleFunc("GET /api/fixture/retry", func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-reached:
					w.WriteHeader(http.StatusNoContent)
				case <-r.Context().Done():
				}
			})
			mux.HandleFunc("POST /api/fixture/retry", func(w http.ResponseWriter, r *http.Request) {
				once.Do(func() { close(release) })
				w.WriteHeader(http.StatusNoContent)
			})
		}
		var responseDelay time.Duration
		if sim.scenario == "slow-response" {
			responseDelay = 100 * time.Millisecond
		} else if sim.captureFloor > 0 {
			responseDelay = 12 * time.Millisecond
		}
		if responseDelay > 0 {
			mux.HandleFunc("/api/v1/tasks/"+task.ID+"/desktop/observation", func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(delayedPreviewWriter{w, responseDelay}, r)
			})
		}
		mux.HandleFunc("/api/v1/tasks/"+task.ID+"/desktop/stream", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Upgrade") == "websocket" && upgrades.Add(1) == 2 && upgradeCase != "" {
				close(reached)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			http.Error(w, "no WebSocket in fallback fixture", http.StatusServiceUnavailable)
		})
	}
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><link rel="stylesheet" href="/styles.css"><body class="task-view-active"><main class="task-grid task-tool-open task-tool-split" style="height:100vh;display:block"></main>`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	csrf := registerOwner(t, &http.Client{Jar: jar}, server.URL)
	origin, _ := url.Parse(server.URL)
	cookies := map[string]string{}
	for _, c := range jar.Cookies(origin) {
		cookies[c.Name] = c.Value
	}
	// Only the ephemeral browser context gets the test login, via stdin.
	data, _ := json.Marshal(map[string]any{
		"upgradeCase": upgradeCase, "expiryCase": expiryCase, "deadlineCase": deadlineCase,
		"retryFocus": fallback && sim.scenario == "retry-focus", "recoveryKey": fallback && sim.scenario == "recovery-key",
		"origin": server.URL, "id": task.ID, "csrf": csrf, "cookies": cookies, "x": x, "y": y,
	})
	cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "web", "tests", "desktop_feedback.mjs"))
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err = cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if fallback && upgrades.Load() == 0 {
		t.Fatal("expected a real WebSocket upgrade rejected with HTTP 503")
	}
}
