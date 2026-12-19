package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestForegroundKeyAliasesAndUnsafeChords(t *testing.T) {
	validCases := []struct {
		in   []string
		want []string
	}{
		{[]string{"Enter"}, []string{"ENTER"}},
		{[]string{"enter"}, []string{"ENTER"}},
		{[]string{"Return"}, []string{"ENTER"}},
		{[]string{"return"}, []string{"ENTER"}},
		{[]string{"Esc"}, []string{"ESCAPE"}},
		{[]string{"escape"}, []string{"ESCAPE"}},
		{[]string{"Del"}, []string{"DELETE"}},
		{[]string{"delete"}, []string{"DELETE"}},
		{[]string{"Back"}, []string{"BACKSPACE"}},
		{[]string{"backspace"}, []string{"BACKSPACE"}},
		{[]string{"Space"}, []string{"SPACE"}},
		{[]string{"Spacebar"}, []string{"SPACE"}},
		{[]string{"tab"}, []string{"TAB"}},
		{[]string{"Ctrl", "Shift", "n"}, []string{"CTRL", "SHIFT", "N"}},
		{[]string{"Control", "l"}, []string{"CTRL", "L"}},
		{[]string{"Option", "f4"}, []string{"ALT", "F4"}},
		{[]string{"ArrowUp"}, []string{"UP"}},
		{[]string{"ArrowDown"}, []string{"DOWN"}},
		{[]string{"ArrowLeft"}, []string{"LEFT"}},
		{[]string{"ArrowRight"}, []string{"RIGHT"}},
		{[]string{"Home"}, []string{"HOME"}},
		{[]string{"End"}, []string{"END"}},
		{[]string{"PageUp"}, []string{"PAGEUP"}},
		{[]string{"PageDown"}, []string{"PAGEDOWN"}},
		{[]string{"PgUp"}, []string{"PAGEUP"}},
		{[]string{"PgDn"}, []string{"PAGEDOWN"}},
		{[]string{"Ins"}, []string{"INSERT"}},
		{[]string{"f1"}, []string{"F1"}},
		{[]string{"f12"}, []string{"F12"}},
		{[]string{"a"}, []string{"A"}},
		{[]string{"9"}, []string{"9"}},
		{[]string{"Ctrl", "Tab"}, []string{"CTRL", "TAB"}},
	}

	var received [][]string
	p := &foregroundFixture{input: func(_ context.Context, _ Window, action Action, _ Observation) error {
		received = append(received, slices.Clone(action.Keys))
		return nil
	}}
	m := New(p)
	s := shareForeground(t, m, "t", "w1")
	for _, tc := range validCases {
		req := foregroundRequest(t, m, s, "owner", Action{Kind: "key", Keys: tc.in})
		if _, err := m.Act(context.Background(), "t", "owner", req); err != nil {
			t.Fatalf("valid keys %v rejected: %v", tc.in, err)
		}
		if err := validateNativeKeys(tc.in); err != nil {
			t.Fatalf("validateNativeKeys rejected valid keys %v: %v", tc.in, err)
		}
	}
	if len(received) != len(validCases) {
		t.Fatalf("received %d key actions, want %d", len(received), len(validCases))
	}
	for i, tc := range validCases {
		if !slices.Equal(received[i], tc.want) {
			t.Errorf("keys %v normalized to %v, want %v", tc.in, received[i], tc.want)
		}
	}

	// Native provider also forwards canonicalized keys in JSON payload.
	var nativeGot []string
	np := &nativeProvider{run: func(_ context.Context, data []byte) ([]byte, error) {
		var packet struct {
			Request nativeRequest `json:"request"`
		}
		if err := json.Unmarshal(data, &packet); err != nil {
			t.Fatal(err)
		}
		nativeGot = packet.Request.Action.Keys
		return []byte(`{"ok":true}`), nil
	}}
	obs := Observation{Window: Window{ID: "fixture"}, Surface: "trusted", Width: 800, Height: 600, InputActions: []string{"key"}}
	if err := np.ActForeground(context.Background(), obs.Window, Action{Kind: "key", ElementID: "$surface", Keys: []string{"Control", "Shift", "n"}}, obs); err != nil {
		t.Fatalf("nativeProvider ActForeground alias failed: %v", err)
	}
	if !slices.Equal(nativeGot, []string{"CTRL", "SHIFT", "N"}) {
		t.Fatalf("native payload keys = %v, want [CTRL SHIFT N]", nativeGot)
	}

	// Dangerous chords and duplicates must be blocked even through aliases.
	blocked := [][]string{
		{"Control", "Option", "Del"},
		{"ctrl", "alt", "delete"},
		{"Meta", "l"},
		{"Super", "L"},
		{"Windows", "u"},
		{"Command", "l"},
		{"Win", "Control", "d"},
		{"Super", "Ctrl", "f4"},
		{"Meta", "Control", "ArrowLeft"},
		{"Win", "Control", "ArrowRight"},
		{"Alt", "Tab"},
		{"Option", "tab"},
		{"Win", "Tab"},
		{"Super", "tab"},
		{"Ctrl", "Control", "c"},
		{"Esc", "Escape"},
		{"Enter", "Return"},
		{"Enter", "Tab"},
		{""},
		{"   "},
		{"NotAKey"},
	}
	before := p.inputs.Load()
	for _, keys := range blocked {
		req := foregroundRequest(t, m, s, "owner", Action{Kind: "key", Keys: keys})
		_, err := m.Act(context.Background(), "t", "owner", req)
		wantError(t, err, "invalid_key")
		if err := validateNativeKeys(keys); err == nil {
			t.Errorf("validateNativeKeys accepted blocked keys %v", keys)
		}
	}
	if p.inputs.Load() != before {
		t.Fatal("blocked key chord reached provider")
	}
}

func TestDesktopBatchExecutionAndFailFast(t *testing.T) {
	var mu sync.Mutex
	var got []Action
	var failAt int = -1
	var failErr error
	p := &foregroundFixture{input: func(_ context.Context, _ Window, action Action, _ Observation) error {
		mu.Lock()
		defer mu.Unlock()
		if failAt >= 0 && len(got) == failAt {
			return failErr
		}
		got = append(got, action)
		return nil
	}}
	m := New(p)
	s := shareForeground(t, m, "t", "w1")

	// Successful 3-step batch with single-use observation and wait_ms.
	o, err := m.Observe(context.Background(), "t", s.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	res, err := m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID,
		Steps: []BatchActionStep{
			{Action: Action{Kind: "click", X: 10, Y: 20}, WaitMS: 40},
			{Action: Action{Kind: "text", Value: "hello"}},
			{Action: Action{Kind: "key", Keys: []string{"Return"}}},
		},
	})
	if err != nil {
		t.Fatalf("batch failed: %v", err)
	}
	if res.CompletedSteps != 3 || res.FailedStep != -1 || res.WaitedMS < 40 || time.Since(started) < 40*time.Millisecond {
		t.Fatalf("unexpected batch result: %+v", res)
	}
	if len(got) != 3 || got[0].Kind != "click" || got[1].Kind != "text" || got[2].Kind != "key" || !slices.Equal(got[2].Keys, []string{"ENTER"}) {
		t.Fatalf("provider actions = %#v", got)
	}
	// Single-use observation is spent after the batch.
	_, err = m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID,
		Steps: []BatchActionStep{{Action: Action{Kind: "focus"}}},
	})
	wantError(t, err, "stale_observation")

	// action_id prevents replay while allowing distinct IDs on the same observation.
	o, err = m.Observe(context.Background(), "t", s.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID, ActionID: "batch-1",
		Steps: []BatchActionStep{{Action: Action{Kind: "focus"}}},
	}); err != nil {
		t.Fatalf("batch-1 failed: %v", err)
	}
	_, err = m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID, ActionID: "batch-1",
		Steps: []BatchActionStep{{Action: Action{Kind: "focus"}}},
	})
	wantError(t, err, "action_replayed")
	if _, err := m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID, ActionID: "batch-2",
		Steps: []BatchActionStep{{Action: Action{Kind: "focus"}}},
	}); err != nil {
		t.Fatalf("batch-2 on same observation failed: %v", err)
	}

	// Fail-fast on step 1 validation error: step 0 ran, step 2 never runs, observation spent.
	mu.Lock()
	got = nil
	mu.Unlock()
	o, err = m.Observe(context.Background(), "t", s.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	res, err = m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID,
		Steps: []BatchActionStep{
			{Action: Action{Kind: "click", X: 10, Y: 20}},
			{Action: Action{Kind: "key", Keys: []string{"Control", "Option", "Del"}}},
			{Action: Action{Kind: "text", Value: "must-not-run"}},
		},
	})
	wantError(t, err, "invalid_key")
	if res.CompletedSteps != 1 || res.FailedStep != 1 || len(got) != 1 {
		t.Fatalf("mid-batch validation fail-fast = %+v actions=%d", res, len(got))
	}
	// Observation was consumed by step 0.
	_, err = m.Act(context.Background(), "t", "owner", ActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID, Action: Action{Kind: "focus"},
	})
	wantError(t, err, "stale_observation")

	// Fail-fast on step 1 native error: bumps revision and aborts step 2.
	mu.Lock()
	got = nil
	failAt = 1
	failErr = errors.New("desktop password_element")
	mu.Unlock()
	o, err = m.Observe(context.Background(), "t", s.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	res, err = m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID,
		Steps: []BatchActionStep{
			{Action: Action{Kind: "click", X: 5, Y: 5}},
			{Action: Action{Kind: "text", Value: "secret"}},
			{Action: Action{Kind: "key", Keys: []string{"Enter"}}},
		},
	})
	wantError(t, err, "password_element")
	if res.CompletedSteps != 1 || res.FailedStep != 1 || len(got) != 1 || m.Status("t").Session.Revision != o.Revision+1 {
		t.Fatalf("native fail-fast = %+v actions=%d rev=%d", res, len(got), m.Status("t").Session.Revision)
	}

	// Batch limits: empty, > 8, total wait > 10000ms.
	mu.Lock()
	failAt = -1
	failErr = nil
	mu.Unlock()
	s = *m.Status("t").Session
	o, err = m.Observe(context.Background(), "t", s.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID, Steps: nil,
	})
	wantError(t, err, "invalid_action")
	tooMany := make([]BatchActionStep, MaxBatchActions+1)
	for i := range tooMany {
		tooMany[i] = BatchActionStep{Action: Action{Kind: "focus"}}
	}
	_, err = m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID, Steps: tooMany,
	})
	wantError(t, err, "invalid_action")
	_, err = m.ActBatch(context.Background(), "t", "owner", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID,
		Steps: []BatchActionStep{
			{Action: Action{Kind: "focus"}, WaitMS: 4000},
			{Action: Action{Kind: "focus"}, WaitMS: 4000},
			{Action: Action{Kind: "focus"}, WaitMS: 2001},
		},
	})
	wantError(t, err, "invalid_action")
}

func TestDesktopCrossMonitorFocusRecoveryAndKeyboardBoundary(t *testing.T) {
	var mu sync.Mutex
	focusOnShared := false
	controlErr := "desktop_foreground_unavailable"
	var got []Action
	p := &selectionFixture{
		capture: func(_ context.Context, _ Window) (Observation, error) {
			mu.Lock()
			defer mu.Unlock()
			if focusOnShared {
				return Observation{
					Image: "frame", Width: 1920, Height: 1080, Surface: "desktop:g@m2|g|win1|0,0,1920,1080|shown",
					InputActions: []string{"click", "double_click", "move", "drag", "scroll", "text", "key", "focus"},
				}, nil
			}
			// Even if provider erroneously included text/key alongside ControlError,
			// Manager must strip them down to pointer+focus only.
			return Observation{
				Image: "frame", Width: 1920, Height: 1080, Surface: "desktop:g@m2|g|none|0,0,1920,1080|none",
				ControlError: controlErr,
				InputActions: []string{"click", "double_click", "move", "drag", "scroll", "text", "key", "focus"},
			}, nil
		},
		input: func(_ context.Context, _ Window, action Action, _ Observation) error {
			mu.Lock()
			defer mu.Unlock()
			if (action.Kind == "text" || action.Kind == "key") && !focusOnShared {
				return errors.New("desktop foreground_outside_monitor")
			}
			got = append(got, action)
			if action.Kind == "click" || action.Kind == "focus" {
				focusOnShared = true
			}
			return nil
		},
	}
	m := New(p)
	status, err := m.OpenSharedTarget(context.Background(), "t", TargetSelection{Kind: "desktop", DesktopID: "g", MonitorID: "m2"}, "foreground", true)
	if err != nil {
		t.Fatal(err)
	}
	s := *status.Session
	if _, err := m.Claim(context.Background(), "t", s.ID, s.Revision, "turn", func(Window) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// 1. Observe on desktop share with desktop_foreground_unavailable keeps pointer + focus, strips text/key.
	for _, code := range []string{"desktop_foreground_unavailable", "desktop_foreground_outside_monitor"} {
		mu.Lock()
		focusOnShared = false
		controlErr = code
		mu.Unlock()
		o, err := m.Observe(context.Background(), "t", s.ID, "agent:turn")
		if err != nil {
			t.Fatalf("%s observe failed: %v", code, err)
		}
		if o.ControlError != code {
			t.Fatalf("control_error = %q, want %q", o.ControlError, code)
		}
		for _, allowed := range []string{"click", "double_click", "move", "drag", "scroll", "focus"} {
			if !slices.Contains(o.InputActions, allowed) {
				t.Fatalf("%s missing %q in input_actions=%v", code, allowed, o.InputActions)
			}
		}
		for _, blocked := range []string{"text", "key"} {
			if slices.Contains(o.InputActions, blocked) {
				t.Fatalf("%s leaked %q in input_actions=%v", code, blocked, o.InputActions)
			}
		}
		// Standalone text and key are blocked without reaching provider.
		_, err = m.Act(context.Background(), "t", "agent:turn", ActionRequest{
			SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID, Action: Action{Kind: "text", Value: "nope"},
		})
		wantError(t, err, "foreground_outside_monitor")
		_, err = m.Act(context.Background(), "t", "agent:turn", ActionRequest{
			SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID, Action: Action{Kind: "key", Keys: []string{"Enter"}},
		})
		wantError(t, err, "foreground_outside_monitor")
		if len(got) != 0 {
			t.Fatalf("blocked keyboard input reached provider: %#v", got)
		}
	}

	// 2. Batch [move, text] still blocks text because move cannot change focus.
	o, err := m.Observe(context.Background(), "t", s.ID, "agent:turn")
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.ActBatch(context.Background(), "t", "agent:turn", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID,
		Steps: []BatchActionStep{
			{Action: Action{Kind: "move", X: 50, Y: 50}},
			{Action: Action{Kind: "text", Value: "blocked"}},
		},
	})
	wantError(t, err, "foreground_outside_monitor")
	if res.CompletedSteps != 1 || res.FailedStep != 1 {
		t.Fatalf("move+text result = %+v", res)
	}

	// 3. Batch [click, text, key] succeeds once click restores focus to shared monitor!
	mu.Lock()
	got = nil
	focusOnShared = false
	controlErr = "desktop_foreground_outside_monitor"
	mu.Unlock()
	o, err = m.Observe(context.Background(), "t", s.ID, "agent:turn")
	if err != nil {
		t.Fatal(err)
	}
	res, err = m.ActBatch(context.Background(), "t", "agent:turn", BatchActionRequest{
		SessionID: s.ID, Revision: o.Revision, ObservationID: o.ID,
		Steps: []BatchActionStep{
			{Action: Action{Kind: "click", X: 200, Y: 300}, WaitMS: 10},
			{Action: Action{Kind: "text", Value: "recovered"}},
			{Action: Action{Kind: "key", Keys: []string{"Enter"}}},
		},
	})
	if err != nil || res.CompletedSteps != 3 || res.FailedStep != -1 {
		t.Fatalf("click+text+key recovery batch failed: %+v err=%v", res, err)
	}
	if len(got) != 3 || got[0].Kind != "click" || got[1].Kind != "text" || got[2].Kind != "key" {
		t.Fatalf("recovery batch actions = %#v", got)
	}

	// 4. desktop_foreground_changed still clears ALL input_actions (no pointer recovery on mid-capture drift).
	mu.Lock()
	focusOnShared = false
	controlErr = "desktop_foreground_changed"
	mu.Unlock()
	o, err = m.Observe(context.Background(), "t", s.ID, "agent:turn")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.InputActions) != 0 {
		t.Fatalf("desktop_foreground_changed kept input_actions=%v", o.InputActions)
	}
}

func TestNativeCrossMonitorRecoverySourceBoundaries(t *testing.T) {
	for _, required := range []string{
		"TryDesktopForegroundTarget()",
		"DesktopPointerRecoverable(Surface surface)",
		"FocusDesktopMonitor(Surface surface)",
		"CheckDesktopPointerScope(Surface surface, string id)",
		"SurfaceScopeMatches(Surface surface, string expected)",
		`surface.ControlError = "desktop_foreground_outside_monitor"`,
		`unique.Contains("ALT") && unique.Contains("TAB")`,
		`unique.Contains("WIN")`,
		`MonitorKeyboardGuard(surface)`,
	} {
		if !strings.Contains(foregroundNativeSource, required) {
			t.Errorf("foreground_native.cs missing cross-monitor / key safety guard %q", required)
		}
	}
}
