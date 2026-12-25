package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNativeTargetsMetadataAndSelection(t *testing.T) {
	p := &nativeProvider{run: func(_ context.Context, data []byte) ([]byte, error) {
		var packet struct {
			Request nativeRequest `json:"request"`
		}
		if err := json.Unmarshal(data, &packet); err != nil {
			t.Fatal(err)
		}
		switch packet.Request.Operation {
		case "targets":
			return []byte(`{"ok":true,"targets":{"monitors":[{"id":"monitor","x":-1920,"y":-200,"width":1920,"height":1080,"primary":true}],"desktops":[{"id":"guid","current":true}],"desktop_switch_supported":true}}`), nil
		case "target_select":
			if packet.Request.Selection == nil || packet.Request.Selection.MonitorID != "monitor" {
				t.Fatal("selection scope not forwarded")
			}
			return []byte(`{"ok":true,"window":{"id":"desktop:guid@monitor","kind":"desktop","desktop_id":"guid","monitor_id":"monitor"}}`), nil
		default:
			t.Fatal("unexpected native operation")
			return nil, nil
		}
	}}
	targets, err := p.Targets(context.Background())
	if err != nil || len(targets.Monitors) != 1 || targets.Monitors[0].X != -1920 || targets.Windows == nil {
		t.Fatalf("targets not preserved: %+v %v", targets, err)
	}
	window, err := p.SelectTarget(context.Background(), TargetSelection{Kind: "desktop", DesktopID: "guid", MonitorID: "monitor"})
	if err != nil || window.MonitorID != "monitor" || window.DesktopID != "guid" {
		t.Fatalf("selection: %+v %v", window, err)
	}
}

func TestTargetErrorsRemainSpecificAndSanitized(t *testing.T) {
	for _, code := range []string{"monitor_changed", "monitor_required", "monitor_unavailable", "foreground_outside_monitor",
		"desktop_enumeration_unavailable", "desktop_state_inconsistent", "desktop_switch_unverified", "desktop_switch_limit"} {
		expected := code
		if !strings.HasPrefix(code, "desktop_") {
			expected = "desktop_" + code
		}
		if got := ErrorCode(errors.New("desktop " + code)); got != expected {
			t.Fatalf("%s mapped to %s instead of %s", code, got, expected)
		}
	}
	if got := ErrorCode(errors.New("private window contents")); got != "desktop_native_failed" {
		t.Fatal("native exception text leaked")
	}
}

func TestNativeTargetsRejectMalformedSelection(t *testing.T) {
	p := &nativeProvider{run: func(context.Context, []byte) ([]byte, error) {
		t.Fatal("invalid selection reached helper")
		return nil, nil
	}}
	for _, selection := range []TargetSelection{
		{}, {Kind: "window"}, {Kind: "window", WindowID: "fixture", MonitorID: "monitor"},
		{Kind: "desktop"}, {Kind: "desktop", DesktopID: "guid", WindowID: "fixture"},
		{Kind: "new-desktop", DesktopID: "guid"}, {Kind: "new-desktop", MonitorID: strings.Repeat("x", 129)},
	} {
		if _, err := p.SelectTarget(context.Background(), selection); err == nil {
			t.Fatalf("accepted %+v", selection)
		}
	}
}

func TestNativeTargetsFailClosedBoundaries(t *testing.T) {
	for _, required := range []string{
		"EnumDisplayMonitors", "EnumDisplayDevices", "MonitorIdentity", "OpenSubKey(DesktopRegistryPath, false)",
		"VerifiedDesktopOrder", "!SameOrder(initial, order)", "after != expected", "desktop_switch_unverified",
		"MonitorFromWindow(surface.Target.Handle, 0)", "foreground_outside_monitor",
	} {
		if !strings.Contains(nativeTargetsSource, required) {
			t.Errorf("missing %s", required)
		}
	}
	for _, forbidden := range []string{"SetValue(", "CreateSubKey(", "IVirtualDesktopManagerInternal", "IServiceProvider", "SwitchDesktop("} {
		if strings.Contains(nativeTargetsSource, forbidden) {
			t.Errorf("unexpected mutation/undocumented COM: %s", forbidden)
		}
	}
	if !strings.Contains(foregroundBaseSource, "surface.Bounds = surface.Monitor.Bounds;") ||
		!strings.Contains(foregroundBaseSource, "ResolveMonitor(scope[1], false)") {
		t.Fatal("desktop capture not pinned to monitor")
	}
}

func TestBothWindowPickersUseVisualWindowEligibility(t *testing.T) {
	if !strings.Contains(nativeSource, "windows.Add(InspectPickerWindow(hwnd).Window)") ||
		!strings.Contains(nativeTargetsSource, "Target target = InspectTargetWindow(hwnd, active, known, lookup, names);") ||
		!strings.Contains(nativeTargetsSource, "Target target = InspectPickerWindow(hwnd, other ? 2 : 0);") {
		t.Fatal("both legacy Windows and structured Targets must use the same picker filter")
	}
	start := strings.Index(nativeSource, "static Target InspectPickerWindow")
	end := strings.Index(nativeSource, "static Target Resolve")
	if start < 0 || end <= start {
		t.Fatal("picker filter missing")
	}
	filter := nativeSource[start:end]
	for _, required := range []string{"InspectVisualWindow(hwnd, allowedCloaking)", "GetShellWindow()", "ToolWindow | NoActivate",
		"AppWindow", "GetClientRect", "IsIconic", "GetWindowPlacement", "NormalPosition",
		"bounds.Right <= bounds.Left", "bounds.Bottom <= bounds.Top"} {
		if !strings.Contains(filter, required) {
			t.Errorf("picker eligibility missing %s", required)
		}
	}
	for _, forbidden := range []string{"ProcessName", "GetWindowText", "SetForegroundWindow", "ShowWindow", "PrintWindow"} {
		if strings.Contains(filter, forbidden) {
			t.Errorf("picker must not classify by process/title or activate/capture windows: %s", forbidden)
		}
	}
	if !strings.Contains(nativeSource[end:], "Target target = Inspect(WindowHandle(id));") {
		t.Fatal("picker-only filtering must not replace existing grant identity validation")
	}
}

func TestNativePickerIndependentCancellationAndRecovery(t *testing.T) {
	started, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	p := &nativeProvider{run: func(ctx context.Context, packet []byte) ([]byte, error) {
		var msg struct{ Request nativeRequest }
		if err := json.Unmarshal(packet, &msg); err != nil {
			return nil, err
		}
		switch msg.Request.Operation {
		case "foreground_observe":
			return []byte(`{"ok":true,"observation":{"window":{"id":"live"},"surface":"fixture"}}`), nil
		case "foreground_act":
			return []byte(`{"ok":true}`), nil
		case "targets":
			switch calls.Add(1) {
			case 1:
				close(started)
				<-ctx.Done()
				close(canceled)
				<-release // worker still reaping, late result must not reach another caller
				return []byte(`{"ok":true,"targets":{"windows":[{"id":"old"}]}}`), nil
			case 2:
				return nil, errors.New("helper detail")
			default:
				return []byte(`{"ok":true,"targets":{"windows":[{"id":"fresh"}]}}`), nil
			}
		}
		return nil, errors.New("unexpected operation")
	}}
	m := New(p)
	defer m.Close()
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	request := func(c context.Context) <-chan error {
		ch := make(chan error, 1)
		go func() { _, err := m.Targets(c); ch <- err }()
		return ch
	}
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	first := request(active)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	queued, withdraw := context.WithCancel(ctx)
	defer withdraw()
	second := request(queued)
	waitQueue(t, &p.targetQueue, 1)
	third := request(ctx)
	waitQueue(t, &p.targetQueue, 2)
	// Even the first active read must not have acquired the capture slot.
	shot, err := m.captureQueue.acquire(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	w := Window{ID: "live"}
	o, err := p.ObserveForeground(ctx, w)
	shot()
	if err != nil {
		t.Fatal(err)
	}
	o.InputActions = []string{"focus"}
	if err := p.ActForeground(ctx, w, Action{Kind: "focus", ElementID: "$surface"}, o); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	withdraw()
	cancel()
	for _, ch := range []<-chan error{second, first} {
		select {
		case err := <-ch:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("caller waited for helper teardown")
		}
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("native request still running")
	}
	if ctx.Err() != nil || calls.Load() != 1 {
		t.Fatal("unexpected native dispatch or timeout")
	}
	t.Logf("active and queued cancellation propagated in %s (operation TTL %s)", time.Since(begin), operationTTL)
	unblock()
	if err := <-third; err == nil || err.Error() != "desktop helper failed" {
		t.Fatal("expected sanitized failure", err)
	}
	value, err := m.Targets(ctx)
	if err != nil || len(value.Windows) != 1 || value.Windows[0].ID != "fresh" || calls.Load() != 3 {
		t.Fatal("unexpected recovery", err)
	}
}

func TestNativePickerDoesNotGrantRecycledHandle(t *testing.T) {
	p := &nativeProvider{run: func(_ context.Context, data []byte) ([]byte, error) {
		var msg struct{ Request nativeRequest }
		if err := json.Unmarshal(data, &msg); err != nil {
			return nil, err
		}
		switch msg.Request.Operation {
		case "targets":
			return []byte(`{"ok":true,"targets":{"windows":[{"id":"abc.1.2.3.1234"}]}}`), nil
		case "target_select":
			return []byte(`{"ok":true,"window":{"id":"abc.1.4.3.1234","kind":"window"}}`), nil
		case "foreground_act":
			return []byte(`{"ok":false,"error":"stale_target"}`), nil
		}
		return nil, errors.New("unexpected request")
	}}
	m := New(p)
	defer m.Close()
	ctx := context.Background()
	v, err := m.Targets(ctx)
	if err != nil || len(v.Windows) != 1 {
		t.Fatal(err)
	}
	w := v.Windows[0]
	_, err = m.OpenSharedTarget(ctx, "task", TargetSelection{Kind: "window", WindowID: w.ID}, "foreground", true)
	if err == nil || ErrorCode(err) != "desktop_stale_target" || m.Status("task").Session != nil {
		t.Fatal("replacement accepted", err)
	}
	err = p.ActForeground(ctx, w, Action{Kind: "focus", ElementID: "$surface"}, Observation{Window: w, Surface: "old", InputActions: []string{"focus"}})
	if err == nil || ErrorCode(err) != "desktop_stale_target" {
		t.Fatal("stale action", err)
	}
}
