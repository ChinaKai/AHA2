package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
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
type feedbackFixture struct{ desktopFixture }

func (p *feedbackFixture) ObservePreview(ctx context.Context, w desktop.Window, o desktop.FrameOptions) (desktop.Observation, error) {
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
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: o.Quality}); err != nil {
		return frame, err
	}
	frame.Image = base64.StdEncoding.EncodeToString(buf.Bytes())
	return frame, nil
}

func TestDesktopFeedbackLoopback(t *testing.T) {
	if mode := os.Getenv("AHA_DESKTOP_FEEDBACK"); mode != "synthetic" && mode != "http-fallback" {
		t.Skip("opt-in synthetic JPEG loopback")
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
	mux.Handle("/api/", api.Handler())
	fallback := os.Getenv("AHA_DESKTOP_FEEDBACK") == "http-fallback"
	var upgrades atomic.Int32
	if fallback {
		mux.HandleFunc("/api/v1/tasks/"+task.ID+"/desktop/stream", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Upgrade") == "websocket" {
				upgrades.Add(1)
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
	data, _ := json.Marshal(map[string]any{"origin": server.URL, "id": task.ID, "csrf": csrf, "cookies": cookies, "x": x, "y": y})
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
