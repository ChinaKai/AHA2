package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/desktop"
)

// desktopMCPUpgradeFixture mirrors the native preview contract: width/height
// are the logical target pixels, the JPEG preview is scaled, and elements are
// empty for both window and whole-desktop shares.
type desktopMCPUpgradeFixture struct {
	mu         sync.Mutex
	image      string
	actions    []desktop.Action
	options    []desktop.FrameOptions
	fullCalls  int
	actErr     error
	observeErr error
	onAct      func(desktop.Action) error
	onObserve  func(desktop.Observation) desktop.Observation
}

func newDesktopMCPUpgradeFixture(t *testing.T) *desktopMCPUpgradeFixture {
	t.Helper()
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, 16, 9)), nil); err != nil {
		t.Fatal(err)
	}
	return &desktopMCPUpgradeFixture{image: base64.StdEncoding.EncodeToString(buffer.Bytes())}
}

func (*desktopMCPUpgradeFixture) Support() (bool, string) { return true, "" }
func (*desktopMCPUpgradeFixture) Windows(context.Context) ([]desktop.Window, error) {
	return []desktop.Window{{ID: "feishu", Title: "Secret project chat", Process: "Feishu.exe", Kind: "window"}}, nil
}
func (*desktopMCPUpgradeFixture) NewDesktop(context.Context) (desktop.Window, error) {
	return desktop.Window{}, errors.New("unused")
}
func (*desktopMCPUpgradeFixture) Targets(context.Context) (desktop.Targets, error) {
	return desktop.Targets{}, nil
}
func (*desktopMCPUpgradeFixture) SelectTarget(_ context.Context, selection desktop.TargetSelection) (desktop.Window, error) {
	if selection.Kind == "window" {
		return desktop.Window{ID: selection.WindowID, Title: "Secret project chat", Process: "Feishu.exe", Kind: "window"}, nil
	}
	return desktop.Window{ID: "desktop:fixture@m1", Kind: "desktop", Title: "Desktop 3", Process: "Windows", DesktopID: "fixture", MonitorID: "m1"}, nil
}

func (p *desktopMCPUpgradeFixture) frame() desktop.Observation {
	return desktop.Observation{Width: 2576, Height: 1408, Surface: "opaque-surface-token",
		InputActions: []string{"click", "double_click", "move", "drag", "scroll", "text", "key", "focus"}}
}

func (p *desktopMCPUpgradeFixture) ObserveForeground(context.Context, desktop.Window) (desktop.Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fullCalls++
	return p.frame(), p.observeErr
}

func (p *desktopMCPUpgradeFixture) ObservePreview(_ context.Context, _ desktop.Window, options desktop.FrameOptions) (desktop.Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.options = append(p.options, options)
	if p.observeErr != nil {
		return desktop.Observation{}, p.observeErr
	}
	observation := p.frame()
	observation.Image, observation.Mime = p.image, "image/jpeg"
	observation.PreviewWidth, observation.PreviewHeight = 1280, 699
	if p.onObserve != nil {
		observation = p.onObserve(observation)
	}
	return observation, nil
}

func (p *desktopMCPUpgradeFixture) ActForeground(_ context.Context, _ desktop.Window, action desktop.Action, _ desktop.Observation) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.onAct != nil {
		if err := p.onAct(action); err != nil {
			return err
		}
	}
	if p.actErr != nil {
		return p.actErr
	}
	p.actions = append(p.actions, action)
	return nil
}

func (p *desktopMCPUpgradeFixture) actionCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.actions)
}

type desktopMCPUpgradeEnv struct {
	serverURL  string
	url, token string
	manager    *desktop.Manager
	provider   *desktopMCPUpgradeFixture
	taskID     string
}

func newDesktopMCPUpgradeEnv(t *testing.T, kind string) desktopMCPUpgradeEnv {
	t.Helper()
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	provider := newDesktopMCPUpgradeFixture(t)
	manager := desktop.New(provider)
	t.Cleanup(func() { _ = manager.Close() })
	server := httptest.NewServer(New(Config{Store: h.database, App: h.service, AgentCapabilities: h.caps, Desktop: manager}).Handler())
	t.Cleanup(server.Close)
	turn := createCoreTurn(t, h.database, task, "main", "batch-desktop-upgrade")
	seedControlChannel(t, h.database, task, turn, "plain_with_route")
	env := desktopMCPUpgradeEnv{serverURL: server.URL, url: server.URL + "/api/v1/agent/desktop/mcp", token: h.issue(task.ID, "main", turn.ID),
		manager: manager, provider: provider, taskID: task.ID}
	if kind != "" {
		selection := desktop.TargetSelection{Kind: "window", WindowID: "feishu"}
		if kind == "desktop" {
			selection = desktop.TargetSelection{Kind: "desktop", DesktopID: "fixture", MonitorID: "m1"}
		}
		if _, err := manager.OpenSharedTarget(h.ctx, task.ID, selection, "foreground", true); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func (e desktopMCPUpgradeEnv) session(t *testing.T) desktop.Session {
	t.Helper()
	session := e.manager.Status(e.taskID).Session
	if session == nil {
		t.Fatal("no session")
	}
	return *session
}

type desktopObserveMeta struct {
	OK               bool                `json:"ok"`
	Observation      desktop.Observation `json:"observation"`
	CoordinateSpace  string              `json:"coordinate_space"`
	Width            float64             `json:"width"`
	Height           float64             `json:"height"`
	ImageAvailable   bool                `json:"image_available"`
	ImageWidth       float64             `json:"image_width"`
	ImageHeight      float64             `json:"image_height"`
	ScaleX           float64             `json:"scale_x"`
	ScaleY           float64             `json:"scale_y"`
	CoordinateHint   string              `json:"coordinate_hint"`
	ObservationTTLMS int64               `json:"observation_ttl_ms"`
}

func (e desktopMCPUpgradeEnv) observe(t *testing.T, args map[string]any) (coreMCPToolCall, desktopObserveMeta) {
	t.Helper()
	if args == nil {
		args = map[string]any{"session_id": e.session(t).ID}
	}
	call := coreMCPCallTool(t, e.url, e.token, "desktop_observe", args)
	var meta desktopObserveMeta
	if !call.IsError {
		decodeMCPText(t, call, &meta)
	}
	return call, meta
}

func (e desktopMCPUpgradeEnv) act(t *testing.T, meta desktopObserveMeta, extra map[string]any) coreMCPToolCall {
	t.Helper()
	args := map[string]any{"session_id": meta.Observation.SessionID, "revision": meta.Observation.Revision, "observation_id": meta.Observation.ID}
	for key, value := range extra {
		if value == nil {
			delete(args, key)
		} else {
			args[key] = value
		}
	}
	return coreMCPCallTool(t, e.url, e.token, "desktop_action", args)
}

func wantDesktopMCPCode(t *testing.T, call coreMCPToolCall, code string) {
	t.Helper()
	if !call.IsError || !strings.HasPrefix(call.Text, code+": ") {
		t.Fatalf("result = isError %v %q, want code %s", call.IsError, call.Text, code)
	}
	for _, leak := range []string{"desktop operation failed; check sharing", "Secret project chat", "Feishu.exe", "opaque-surface-token", `C:\`, "secret-path"} {
		if strings.Contains(call.Text, leak) {
			t.Fatalf("error text leaks %q: %q", leak, call.Text)
		}
	}
}

func TestDesktopMCPObserveDefaultsReturnNativeImageAndLogicalCoordinates(t *testing.T) {
	for _, kind := range []string{"window", "desktop"} {
		t.Run(kind, func(t *testing.T) {
			env := newDesktopMCPUpgradeEnv(t, kind)
			call, meta := env.observe(t, nil)
			if call.IsError || len(call.Content) != 2 {
				t.Fatalf("observe = %#v", call)
			}
			img, text := call.Content[0], call.Content[1]
			if img.Type != "image" || img.MIMEType != "image/jpeg" || img.Data != env.provider.image || img.Text != "" {
				t.Fatalf("image block = type %q mime %q same data %v", img.Type, img.MIMEType, img.Data == env.provider.image)
			}
			if text.Type != "text" || strings.Contains(text.Text, env.provider.image) || strings.Contains(text.Text, `"image":`) ||
				strings.Contains(text.Text, "opaque-surface-token") || strings.Contains(text.Text, "capture_error") {
				t.Fatalf("metadata block carries image or opaque data: %s", text.Text)
			}
			if got := env.provider.options; len(got) != 1 || got[0] != (desktop.FrameOptions{MaxWidth: 1280, MaxHeight: 720, Quality: 70}) || env.provider.fullCalls != 0 {
				t.Fatalf("default preview options = %#v full=%d", got, env.provider.fullCalls)
			}
			if !meta.OK || meta.CoordinateSpace != "logical" || meta.Width != 2576 || meta.Height != 1408 || !meta.ImageAvailable ||
				meta.ImageWidth != 1280 || meta.ImageHeight != 699 || meta.ScaleX != 0.4969 || meta.ScaleY != 0.4964 ||
				meta.ObservationTTLMS != 30000 || meta.Observation.ID == "" || meta.Observation.Window.Kind != kind {
				t.Fatalf("metadata = %+v", meta)
			}
			if !strings.Contains(meta.CoordinateHint, "x = image_x * 2.0125") || !strings.Contains(meta.CoordinateHint, "y = image_y * 2.0143") ||
				!strings.Contains(meta.CoordinateHint, "x 0..2575, y 0..1407") {
				t.Fatalf("coordinate hint = %q", meta.CoordinateHint)
			}
			// Partial options keep the remaining defaults.
			if call, _ := env.observe(t, map[string]any{"session_id": meta.Observation.SessionID, "max_width": 640}); call.IsError {
				t.Fatalf("partial options: %#v", call)
			}
			if got := env.provider.options[1]; got != (desktop.FrameOptions{MaxWidth: 640, MaxHeight: 720, Quality: 70}) {
				t.Fatalf("partial options = %#v", got)
			}
			// Out-of-range preview values fail as arguments before capture.
			for _, bad := range []map[string]any{
				{"session_id": meta.Observation.SessionID, "max_width": 8192},
				{"session_id": meta.Observation.SessionID, "quality": 100},
				{"max_width": 1280},
			} {
				call, _ := env.observe(t, bad)
				wantDesktopMCPCode(t, call, "invalid_arguments")
			}
			if len(env.provider.options) != 2 {
				t.Fatalf("invalid observe reached provider: %d", len(env.provider.options))
			}
		})
	}
}

func TestDesktopMCPObserveWithoutPreviewProviderStillUsesImageBlock(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	manager := desktop.New(&desktopFixture{})
	t.Cleanup(func() { _ = manager.Close() })
	server := httptest.NewServer(New(Config{Store: h.database, App: h.service, AgentCapabilities: h.caps, Desktop: manager}).Handler())
	t.Cleanup(server.Close)
	turn := createCoreTurn(t, h.database, task, "main", "batch-desktop-noimage")
	seedControlChannel(t, h.database, task, turn, "plain_with_route")
	token := h.issue(task.ID, "main", turn.ID)
	shared, err := manager.OpenSharedTarget(h.ctx, task.ID, desktop.TargetSelection{Kind: "window", WindowID: "fixture"}, "foreground", true)
	if err != nil {
		t.Fatal(err)
	}
	call := coreMCPCallTool(t, server.URL+"/api/v1/agent/desktop/mcp", token, "desktop_observe", map[string]any{"session_id": shared.Session.ID})
	var meta desktopObserveMeta
	decodeMCPText(t, call, &meta)
	if len(call.Content) != 1 || meta.ImageAvailable || meta.ImageWidth != 0 || meta.Width != 800 || meta.CoordinateSpace != "logical" {
		t.Fatalf("no-image observation = %#v %+v", call.Content, meta)
	}
}

func TestDesktopMCPCoordinateActionsWithoutElementID(t *testing.T) {
	for _, kind := range []string{"window", "desktop"} {
		t.Run(kind, func(t *testing.T) {
			env := newDesktopMCPUpgradeEnv(t, kind)
			cases := []map[string]any{
				{"kind": "move", "x": 384, "y": 111},
				{"kind": "click", "x": 2575, "y": 1407, "button": "left"},
				{"kind": "double_click", "x": 10.5, "y": 20},
				{"kind": "drag", "x": 1, "y": 2, "end_x": 2000, "end_y": 1000},
				{"kind": "scroll", "x": 100, "y": 200, "delta_y": -240},
				{"kind": "key", "keys": []string{"CTRL", "L"}},
				{"kind": "text", "value": "hello"},
				{"kind": "focus"},
			}
			for i, extra := range cases {
				_, meta := env.observe(t, nil)
				if len(meta.Observation.Elements) != 0 {
					t.Fatalf("elements = %#v", meta.Observation.Elements)
				}
				call := env.act(t, meta, extra)
				if call.IsError || env.provider.actionCount() != i+1 {
					t.Fatalf("%v: %#v", extra["kind"], call)
				}
				var result map[string]any
				decodeMCPText(t, call, &result)
				if result["ok"] != true || result["status"] == nil {
					t.Fatalf("action result = %#v", result)
				}
				got := env.provider.actions[i]
				if got.Kind != extra["kind"] || got.ElementID != "$surface" {
					t.Fatalf("provider action = %#v", got)
				}
			}
			if got := env.provider.actions[3]; got.X != 1 || got.Y != 2 || got.EndX != 2000 || got.EndY != 1000 {
				t.Fatalf("drag = %#v", got)
			}
			if got := env.provider.actions[2]; got.X != 10.5 || got.Y != 20 {
				t.Fatalf("double click = %#v", got)
			}
			// The explicit legacy surface ID keeps working for existing callers.
			_, meta := env.observe(t, nil)
			if call := env.act(t, meta, map[string]any{"kind": "click", "x": 1, "y": 1, "element_id": "$surface"}); call.IsError {
				t.Fatalf("explicit $surface: %#v", call)
			}
			// action_id lets one fresh observation authorize several distinct actions.
			_, meta = env.observe(t, nil)
			before := env.provider.actionCount()
			if call := env.act(t, meta, map[string]any{"kind": "click", "x": 5, "y": 5, "action_id": "a1"}); call.IsError {
				t.Fatalf("a1: %#v", call)
			}
			if call := env.act(t, meta, map[string]any{"kind": "text", "value": "x", "action_id": "a2"}); call.IsError {
				t.Fatalf("a2: %#v", call)
			}
			wantDesktopMCPCode(t, env.act(t, meta, map[string]any{"kind": "text", "value": "x", "action_id": "a2"}), "action_replayed")
			if env.provider.actionCount() != before+2 {
				t.Fatalf("action_id reuse count = %d", env.provider.actionCount()-before)
			}
		})
	}
}

func TestDesktopMCPActionErrorsAreSpecificAndRedacted(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "window")
	_, meta := env.observe(t, nil)
	count := env.provider.actionCount()

	for _, test := range []struct {
		name  string
		extra map[string]any
		code  string
	}{
		{"pointer without coordinates", map[string]any{"kind": "click"}, "invalid_arguments"},
		{"drag without end", map[string]any{"kind": "drag", "x": 1, "y": 1}, "invalid_arguments"},
		{"scroll without delta", map[string]any{"kind": "scroll", "x": 1, "y": 1}, "invalid_arguments"},
		{"key without keys", map[string]any{"kind": "key"}, "invalid_arguments"},
		{"text without value", map[string]any{"kind": "text"}, "invalid_arguments"},
		{"empty element id", map[string]any{"kind": "focus", "element_id": ""}, "invalid_arguments"},
		{"unknown field", map[string]any{"kind": "focus", "target": "x"}, "invalid_arguments"},
		{"missing observation", map[string]any{"kind": "focus", "observation_id": nil}, "invalid_arguments"},
		{"wait too long", map[string]any{"kind": "focus", "wait_ms": 5001}, "invalid_arguments"},
		{"negative wait", map[string]any{"kind": "focus", "wait_ms": -1}, "invalid_arguments"},
		{"coordinates outside", map[string]any{"kind": "click", "x": 2576, "y": 10}, "invalid_coordinates"},
		{"coordinates on key", map[string]any{"kind": "key", "keys": []string{"A"}, "x": 3, "y": 3}, "invalid_arguments"},
		{"bad key", map[string]any{"kind": "key", "keys": []string{"WIN", "L"}}, "invalid_key"},
		{"unknown element", map[string]any{"kind": "click", "x": 1, "y": 1, "element_id": "feishu"}, "element_not_found"},
		{"unknown observation", map[string]any{"kind": "focus", "observation_id": "missing"}, "stale_observation"},
		{"stale revision", map[string]any{"kind": "focus", "revision": meta.Observation.Revision + 1}, "stale_revision"},
		{"wrong session", map[string]any{"kind": "focus", "session_id": "other"}, "stale_revision"},
	} {
		t.Run(test.name, func(t *testing.T) {
			wantDesktopMCPCode(t, env.act(t, meta, test.extra), test.code)
		})
	}
	if env.provider.actionCount() != count {
		t.Fatal("rejected action reached provider")
	}
	// The same observation still works after the rejections above, then is spent.
	if call := env.act(t, meta, map[string]any{"kind": "focus"}); call.IsError {
		t.Fatalf("valid action after rejections: %#v", call)
	}
	wantDesktopMCPCode(t, env.act(t, meta, map[string]any{"kind": "focus"}), "stale_observation")

	// Native refusals keep their fixed classification, never the raw text.
	for _, test := range []struct {
		err  error
		code string
	}{
		{errors.New("desktop secure_desktop"), "secure_desktop"},
		{errors.New("desktop password_element"), "password_element"},
		{errors.New("desktop point_obscured"), "input_blocked"},
		{errors.New(`C:\Users\secret-path\Feishu.exe crashed`), "native_failed"},
	} {
		env.provider.mu.Lock()
		env.provider.actErr = test.err
		env.provider.mu.Unlock()
		_, fresh := env.observe(t, nil)
		wantDesktopMCPCode(t, env.act(t, fresh, map[string]any{"kind": "click", "x": 1, "y": 1}), test.code)
		// A native failure moves the share to a new revision; the old one is stale.
		wantDesktopMCPCode(t, env.act(t, fresh, map[string]any{"kind": "focus"}), "stale_revision")
	}
	env.provider.mu.Lock()
	env.provider.actErr = nil
	env.provider.observeErr = errors.New("desktop secure_desktop")
	env.provider.mu.Unlock()
	call, _ := env.observe(t, nil)
	wantDesktopMCPCode(t, call, "secure_desktop")
	env.provider.mu.Lock()
	env.provider.observeErr = nil
	env.provider.mu.Unlock()

	// Stopping the share revokes it for later calls.
	_, fresh := env.observe(t, nil)
	if _, err := env.manager.Stop(env.taskID, fresh.Observation.SessionID); err != nil {
		t.Fatal(err)
	}
	wantDesktopMCPCode(t, env.act(t, fresh, map[string]any{"kind": "focus"}), "session_revoked")
	call, _ = env.observe(t, map[string]any{"session_id": fresh.Observation.SessionID})
	wantDesktopMCPCode(t, call, "session_revoked")
}

func TestDesktopMCPLegacyControlErrors(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "")
	status, err := env.manager.OpenTarget(context.Background(), env.taskID, desktop.TargetSelection{Kind: "window", WindowID: "feishu"}, "foreground", true)
	if err != nil {
		t.Fatal(err)
	}
	session := status.Session
	call, _ := env.observe(t, map[string]any{"session_id": session.ID})
	wantDesktopMCPCode(t, call, "owner_control")
	if _, err := env.manager.Control(env.taskID, session.ID, session.Revision, "agent"); err != nil {
		t.Fatal(err)
	}
	_, meta := env.observe(t, nil)
	wantDesktopMCPCode(t, env.act(t, meta, map[string]any{"kind": "focus"}), "not_claimed")
	if env.provider.actionCount() != 0 {
		t.Fatal("unclaimed action reached provider")
	}
}

func TestDesktopMCPActionWaitMS(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "desktop")
	_, meta := env.observe(t, nil)
	started := time.Now()
	call := env.act(t, meta, map[string]any{"kind": "click", "x": 3, "y": 4, "wait_ms": 150})
	elapsed := time.Since(started)
	var result map[string]any
	decodeMCPText(t, call, &result)
	if elapsed < 150*time.Millisecond || result["waited_ms"] != float64(150) || env.provider.actionCount() != 1 {
		t.Fatalf("wait result=%#v elapsed=%v", result, elapsed)
	}
	_, meta = env.observe(t, nil)
	call = env.act(t, meta, map[string]any{"kind": "focus", "wait_ms": 0})
	result = map[string]any{}
	decodeMCPText(t, call, &result)
	if _, ok := result["waited_ms"]; ok || len(result) != 2 {
		t.Fatalf("wait_ms 0 result = %#v", result)
	}
	// wait_ms never reaches the shared HTTP handler, which refuses unknown fields.
	if env.provider.actionCount() != 2 {
		t.Fatalf("actions = %d", env.provider.actionCount())
	}
	// A failed action does not wait.
	_, meta = env.observe(t, nil)
	started = time.Now()
	wantDesktopMCPCode(t, env.act(t, meta, map[string]any{"kind": "click", "x": 99999, "y": 4, "wait_ms": 5000}), "invalid_coordinates")
	if time.Since(started) > 2*time.Second {
		t.Fatal("failed action waited")
	}
}

func TestDesktopMCPWaitHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	waited := desktopMCPWait(request, 5000)
	if elapsed := time.Since(started); elapsed > 2*time.Second || waited >= 5000 {
		t.Fatalf("cancelled wait = %d after %v", waited, elapsed)
	}
}

func TestDesktopMCPSchemaMakesElementIDOptional(t *testing.T) {
	server := &Server{}
	for _, op := range server.desktopMCPOperations() {
		required, _ := op.Tool.InputSchema["required"].([]string)
		properties, _ := op.Tool.InputSchema["properties"].(map[string]any)
		switch op.Tool.Name {
		case "desktop_action":
			for _, name := range required {
				if name == "element_id" {
					t.Fatal("element_id is still required")
				}
			}
			if _, ok := properties["wait_ms"]; !ok {
				t.Fatal("wait_ms missing")
			}
			for _, field := range []string{"observe_after", "actions", "max_width", "max_height", "quality"} {
				if _, ok := properties[field]; !ok {
					t.Fatalf("desktop_action schema missing %q", field)
				}
			}
			data, _ := json.Marshal(op.Tool)
			for _, word := range []string{"logical pixels", "action_id", "wait_ms", "Omit element_id", "observe_after", "Enter, Tab, Escape, Ctrl+Shift+N"} {
				if !strings.Contains(string(data), word) {
					t.Fatalf("desktop_action description lacks %q", word)
				}
			}
		case "desktop_observe":
			if len(required) != 1 || required[0] != "session_id" || !strings.Contains(op.Tool.Description, "image_x / scale_x") {
				t.Fatalf("desktop_observe schema = %#v %q", required, op.Tool.Description)
			}
		}
	}
}

func TestDesktopMCPActionObserveAfterSuccessAndDegradedError(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "desktop")
	_, first := env.observe(t, nil)

	// 1. observe_after: true with default and custom preview parameters returns native image + fresh observation_id.
	call := env.act(t, first, map[string]any{
		"kind": "click", "x": 120, "y": 240, "wait_ms": 30,
		"observe_after": true, "max_width": 640, "quality": 55,
	})
	if call.IsError || len(call.Content) != 2 {
		t.Fatalf("observe_after = %#v", call)
	}
	img, text := call.Content[0], call.Content[1]
	if img.Type != "image" || img.MIMEType != "image/jpeg" || img.Data != env.provider.image {
		t.Fatalf("observe_after image = type %q mime %q", img.Type, img.MIMEType)
	}
	if strings.Contains(text.Text, env.provider.image) || strings.Contains(text.Text, "opaque-surface-token") || strings.Contains(text.Text, `"image":`) {
		t.Fatalf("observe_after JSON leaked base64 or surface: %s", text.Text)
	}
	var next struct {
		desktopObserveMeta
		Status         desktop.Status `json:"status"`
		CompletedSteps int            `json:"completed_steps"`
		WaitedMS       int            `json:"waited_ms"`
	}
	decodeMCPText(t, call, &next)
	if !next.OK || next.CompletedSteps != 1 || next.WaitedMS != 30 || next.Observation.ID == "" || next.Observation.ID == first.Observation.ID ||
		next.CoordinateSpace != "logical" || next.Width != 2576 || next.Height != 1408 || !next.ImageAvailable ||
		next.ImageWidth != 1280 || next.ImageHeight != 699 || next.ScaleX != 0.4969 || next.ScaleY != 0.4964 ||
		next.ObservationTTLMS != 30000 || next.CoordinateHint == "" {
		t.Fatalf("observe_after metadata = %+v", next)
	}
	if got := env.provider.options[len(env.provider.options)-1]; got != (desktop.FrameOptions{MaxWidth: 640, MaxHeight: 720, Quality: 55}) {
		t.Fatalf("observe_after preview options = %#v", got)
	}
	// The fresh observation_id returned by observe_after directly authorizes the next action without a separate desktop_observe.
	if follow := env.act(t, next.desktopObserveMeta, map[string]any{"kind": "focus"}); follow.IsError {
		t.Fatalf("follow-up action using observe_after observation_id failed: %#v", follow)
	}

	// 2. If action succeeds but post-action observe fails, do NOT report the action as failed.
	for _, tc := range []struct {
		name     string
		obsErr   error
		wantCode string
	}{
		{"secure_desktop", errors.New("desktop secure_desktop"), "secure_desktop"},
		{"identity_unavailable", errors.New("desktop desktop_identity_unavailable"), "desktop_unavailable"},
		{"raw_crash", errors.New(`C:\Users\secret-path\Feishu.exe capture boom`), "native_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env.provider.mu.Lock()
			env.provider.observeErr = nil
			env.provider.mu.Unlock()
			_, fresh := env.observe(t, nil)
			env.provider.mu.Lock()
			env.provider.onAct = func(desktop.Action) error {
				env.provider.observeErr = tc.obsErr
				return nil
			}
			env.provider.mu.Unlock()
			degraded := env.act(t, fresh, map[string]any{"kind": "click", "x": 10, "y": 20, "observe_after": true})
			env.provider.mu.Lock()
			env.provider.onAct = nil
			env.provider.observeErr = nil
			env.provider.mu.Unlock()
			if degraded.IsError || len(degraded.Content) != 1 {
				t.Fatalf("degraded observe_after reported action failure: %#v", degraded)
			}
			for _, leak := range []string{"secret-path", "Feishu.exe", "capture boom", "opaque-surface-token"} {
				if strings.Contains(degraded.Text, leak) {
					t.Fatalf("degraded observe_after leaked %q: %s", leak, degraded.Text)
				}
			}
			var payload map[string]any
			decodeMCPText(t, degraded, &payload)
			if payload["ok"] != true || payload["completed_steps"] != float64(1) || payload["observe_after_error"] != tc.wantCode {
				t.Fatalf("degraded observe_after payload = %#v", payload)
			}
			if hint, _ := payload["observe_after_hint"].(string); !strings.Contains(hint, "desktop_observe") {
				t.Fatalf("degraded observe_after_hint lacks desktop_observe reminder: %q", hint)
			}
		})
	}
}

func TestDesktopMCPActionKeyAliasesAndUnsafeChords(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "desktop")
	for _, tc := range []struct {
		in   []string
		want []string
	}{
		{[]string{"Enter"}, []string{"ENTER"}},
		{[]string{"enter"}, []string{"ENTER"}},
		{[]string{"return"}, []string{"ENTER"}},
		{[]string{"Ctrl", "Shift", "n"}, []string{"CTRL", "SHIFT", "N"}},
		{[]string{"Option", "f4"}, []string{"ALT", "F4"}},
		{[]string{"ArrowDown"}, []string{"DOWN"}},
		{[]string{"Spacebar"}, []string{"SPACE"}},
		{[]string{"Del"}, []string{"DELETE"}},
		{[]string{"Back"}, []string{"BACKSPACE"}},
		{[]string{"Esc"}, []string{"ESCAPE"}},
	} {
		_, meta := env.observe(t, nil)
		call := env.act(t, meta, map[string]any{"kind": "key", "keys": tc.in})
		if call.IsError {
			t.Fatalf("keys %v failed: %#v", tc.in, call)
		}
		got := env.provider.actions[len(env.provider.actions)-1].Keys
		if strings.Join(got, "+") != strings.Join(tc.want, "+") {
			t.Fatalf("keys %v -> %v, want %v", tc.in, got, tc.want)
		}
	}

	_, meta := env.observe(t, nil)
	before := env.provider.actionCount()
	for _, blocked := range [][]string{
		{"Control", "Option", "Del"},
		{"Meta", "l"},
		{"Super", "Control", "ArrowRight"},
		{"Option", "Tab"},
		{"Win", "Tab"},
		{"Ctrl", "Control", "a"},
		{"UnknownKey"},
	} {
		call := env.act(t, meta, map[string]any{"kind": "key", "keys": blocked})
		wantDesktopMCPCode(t, call, "invalid_key")
		if !strings.Contains(call.Text, "Enter") || !strings.Contains(call.Text, "Ctrl+Shift+N") {
			t.Fatalf("invalid_key hint lacks key examples: %q", call.Text)
		}
	}
	if env.provider.actionCount() != before {
		t.Fatal("blocked key alias reached provider")
	}
}

func TestDesktopMCPActionBatchSuccessAndFailFast(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "desktop")
	_, meta := env.observe(t, nil)

	// 1. [click(x,y), text(...), key(["Enter"])] + observe_after: true in one call.
	call := env.act(t, meta, map[string]any{
		"actions": []map[string]any{
			{"kind": "click", "x": 400, "y": 300, "wait_ms": 30},
			{"kind": "text", "value": "alice@example.com"},
			{"kind": "key", "keys": []string{"Enter"}},
		},
		"observe_after": true,
	})
	if call.IsError || len(call.Content) != 2 || env.provider.actionCount() != 3 {
		t.Fatalf("batch + observe_after failed: call=%#v count=%d", call, env.provider.actionCount())
	}
	var okMeta struct {
		desktopObserveMeta
		CompletedSteps int `json:"completed_steps"`
		WaitedMS       int `json:"waited_ms"`
	}
	decodeMCPText(t, call, &okMeta)
	if !okMeta.OK || okMeta.CompletedSteps != 3 || okMeta.WaitedMS < 30 || okMeta.Observation.ID == "" || okMeta.Observation.ID == meta.Observation.ID {
		t.Fatalf("batch metadata = %+v", okMeta)
	}
	if env.provider.actions[2].Keys[0] != "ENTER" {
		t.Fatalf("batch key not canonicalized: %#v", env.provider.actions[2])
	}

	// 2. Pre-execution validation errors reject the whole batch before step 0 runs.
	before := env.provider.actionCount()
	_, fresh := env.observe(t, nil)
	tooMany := make([]map[string]any, desktop.MaxBatchActions+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"kind": "focus"}
	}
	for _, bad := range []struct {
		name string
		args map[string]any
	}{
		{"neither kind nor actions", map[string]any{}},
		{"both kind and actions", map[string]any{"kind": "focus", "actions": []map[string]any{{"kind": "focus"}}}},
		{"empty actions", map[string]any{"actions": []map[string]any{}}},
		{"too many actions", map[string]any{"actions": tooMany}},
		{"top-level field mixed with actions", map[string]any{"x": 10, "actions": []map[string]any{{"kind": "focus"}}}},
		{"step missing coordinates", map[string]any{"actions": []map[string]any{{"kind": "focus"}, {"kind": "click"}}}},
		{"cumulative wait_ms over 10000", map[string]any{"wait_ms": 2001, "actions": []map[string]any{{"kind": "focus", "wait_ms": 4000}, {"kind": "focus", "wait_ms": 4000}}}},
	} {
		t.Run(bad.name, func(t *testing.T) {
			wantDesktopMCPCode(t, env.act(t, fresh, bad.args), "invalid_arguments")
		})
	}
	if env.provider.actionCount() != before {
		t.Fatal("invalid batch reached provider")
	}

	// 3. Fail-fast mid-batch: step 0 executes, step 1 fails, step 2 never runs, completed_steps & failed_step reported.
	env.provider.mu.Lock()
	env.provider.onAct = func(action desktop.Action) error {
		if action.Kind == "text" {
			return errors.New("desktop password_element")
		}
		return nil
	}
	env.provider.mu.Unlock()
	call = env.act(t, fresh, map[string]any{
		"actions": []map[string]any{
			{"kind": "click", "x": 10, "y": 10},
			{"kind": "text", "value": "secret"},
			{"kind": "key", "keys": []string{"Enter"}},
		},
		"observe_after": true,
	})
	env.provider.mu.Lock()
	env.provider.onAct = nil
	env.provider.mu.Unlock()
	wantDesktopMCPCode(t, call, "password_element")
	if env.provider.actionCount() != before+1 {
		t.Fatalf("fail-fast ran %d actions, want 1", env.provider.actionCount()-before)
	}
	if len(call.Content) != 2 {
		t.Fatalf("fail-fast content blocks = %#v", call.Content)
	}
	var failMeta struct {
		OK             bool   `json:"ok"`
		Error          string `json:"error"`
		CompletedSteps int    `json:"completed_steps"`
		FailedStep     int    `json:"failed_step"`
	}
	if err := json.Unmarshal([]byte(call.Content[1].Text), &failMeta); err != nil {
		t.Fatalf("decode fail-fast metadata: %v (%s)", err, call.Content[1].Text)
	}
	if failMeta.OK || failMeta.Error != "password_element" || failMeta.CompletedSteps != 1 || failMeta.FailedStep != 1 {
		t.Fatalf("fail-fast metadata = %+v", failMeta)
	}
}

func TestDesktopMCPCrossMonitorFocusRecoveryAndKeyboardBlocking(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "desktop")
	focusOnShared := false
	env.provider.mu.Lock()
	env.provider.onObserve = func(obs desktop.Observation) desktop.Observation {
		if !focusOnShared {
			obs.ControlError = "desktop_foreground_unavailable"
			obs.InputActions = []string{"click", "double_click", "move", "drag", "scroll", "focus"}
		}
		return obs
	}
	env.provider.onAct = func(action desktop.Action) error {
		if (action.Kind == "text" || action.Kind == "key") && !focusOnShared {
			return errors.New("desktop foreground_outside_monitor")
		}
		if action.Kind == "click" && action.X == 500 && action.Y == 400 {
			focusOnShared = true
		}
		return nil
	}
	env.provider.mu.Unlock()

	// 1. Observe when foreground is unavailable / on primary monitor still allows pointer + focus, not text/key.
	call, meta := env.observe(t, nil)
	if call.IsError || meta.Observation.ControlError != "desktop_foreground_unavailable" {
		t.Fatalf("unfocused desktop observe = %#v %+v", call, meta)
	}
	if len(meta.Observation.InputActions) != 6 {
		t.Fatalf("expected 6 pointer+focus actions, got %v", meta.Observation.InputActions)
	}

	// 2. Standalone text/key is blocked with target_changed (no cross-monitor keystrokes).
	wantDesktopMCPCode(t, env.act(t, meta, map[string]any{"kind": "text", "value": "must-not-leak"}), "target_changed")
	wantDesktopMCPCode(t, env.act(t, meta, map[string]any{"kind": "key", "keys": []string{"Enter"}}), "target_changed")
	if env.provider.actionCount() != 0 {
		t.Fatal("cross-monitor keyboard reached provider")
	}

	// 3. Batch [click(wallpaper), text] where click did NOT restore focus fails fast at step 1 with target_changed.
	failBatch := env.act(t, meta, map[string]any{
		"actions": []map[string]any{
			{"kind": "click", "x": 5, "y": 5},
			{"kind": "text", "value": "still-blocked"},
		},
	})
	wantDesktopMCPCode(t, failBatch, "target_changed")
	if env.provider.actionCount() != 1 {
		t.Fatalf("expected only click to run, got %d", env.provider.actionCount())
	}

	// 4. Batch [click(app on shared monitor), text, key] + observe_after restores focus and completes end-to-end!
	_, meta = env.observe(t, nil)
	okBatch := env.act(t, meta, map[string]any{
		"actions": []map[string]any{
			{"kind": "click", "x": 500, "y": 400, "wait_ms": 20},
			{"kind": "text", "value": "hello github"},
			{"kind": "key", "keys": []string{"Enter"}},
		},
		"observe_after": true,
	})
	if okBatch.IsError || len(okBatch.Content) != 2 {
		t.Fatalf("focus-recovery batch failed: %#v", okBatch)
	}
	var afterMeta desktopObserveMeta
	decodeMCPText(t, okBatch, &afterMeta)
	if afterMeta.Observation.ControlError != "" || len(afterMeta.Observation.InputActions) != 8 {
		t.Fatalf("after focus recovery expected full input_actions, got err=%q actions=%v", afterMeta.Observation.ControlError, afterMeta.Observation.InputActions)
	}
}

func TestDesktopMCPIdentityUnavailableErrorMapping(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "desktop")
	env.provider.mu.Lock()
	env.provider.observeErr = errors.New("desktop desktop_identity_unavailable")
	env.provider.mu.Unlock()
	call, _ := env.observe(t, nil)
	wantDesktopMCPCode(t, call, "desktop_unavailable")
}

func TestDesktopMCPObserveNoImageStripsNestedPreviewDimensions(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "desktop")
	env.provider.mu.Lock()
	env.provider.onObserve = func(obs desktop.Observation) desktop.Observation {
		obs.Image = ""
		obs.PreviewWidth = 1280
		obs.PreviewHeight = 699
		return obs
	}
	env.provider.mu.Unlock()
	call, meta := env.observe(t, nil)
	if call.IsError || len(call.Content) != 1 || meta.ImageAvailable || meta.ImageWidth != 0 || meta.ImageHeight != 0 {
		t.Fatalf("no-image observe = %#v %+v", call, meta)
	}
	if strings.Contains(call.Text, `"preview_width"`) || strings.Contains(call.Text, `"preview_height"`) {
		t.Fatalf("nested observation kept preview dimensions without image: %s", call.Text)
	}
}

func TestHTTPDesktopAgentObserveWithoutPreviewParamsKeepsFullSize(t *testing.T) {
	env := newDesktopMCPUpgradeEnv(t, "desktop")
	session := env.session(t)
	response := agentRequest(t, env.serverURL+"/api/v1/agent/desktop/observation?session_id="+session.ID, http.MethodGet, env.token, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("HTTP observe status = %d", response.StatusCode)
	}
	var body struct {
		OK          bool                `json:"ok"`
		Observation desktop.Observation `json:"observation"`
	}
	decodeResponse(t, response, &body)
	if !body.OK || body.Observation.ID == "" || body.Observation.Width != 2576 || body.Observation.Height != 1408 {
		t.Fatalf("HTTP full-size observation = %+v", body)
	}
	env.provider.mu.Lock()
	fullCalls := env.provider.fullCalls
	previewCalls := len(env.provider.options)
	env.provider.mu.Unlock()
	if fullCalls != 1 || previewCalls != 0 {
		t.Fatalf("HTTP observe without preview params called full=%d preview=%d, want full=1 preview=0", fullCalls, previewCalls)
	}
}
