package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/browser/browsertest"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func newFullCapBrowserMCPFixture(t *testing.T, pageURL, title string) (*browserMCPFixture, string) {
	t.Helper()
	f := newBrowserMCPFixture(t, pageURL, title)
	resp, grantPayload := f.do(t, http.MethodPost, "/api/v1/tasks/"+f.task.ID+"/browser-grants", map[string]any{
		"profile_id":   f.profileID,
		"capabilities": domain.BrowserCapabilities,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create full-cap grant: %d %#v", resp.StatusCode, grantPayload)
	}
	f.grantID = grantPayload["grant"].(map[string]any)["id"].(string)
	tabs := f.call(t, "browser_tabs_list", map[string]any{"grant_id": f.grantID})
	if tabs.IsError {
		t.Fatalf("tabs_list: %+v", tabs)
	}
	var tabPayload struct {
		Tabs []struct {
			ID string `json:"id"`
		} `json:"tabs"`
	}
	if err := json.Unmarshal([]byte(tabs.Text), &tabPayload); err != nil || len(tabPayload.Tabs) == 0 {
		t.Fatalf("decode tabs: err=%v body=%s", err, tabs.Text)
	}
	return f, tabPayload.Tabs[0].ID
}

func TestBrowserOpenSnapshotAfterSuccessAndDegradation(t *testing.T) {
	ctx := context.Background()
	host := browsertest.New()
	f := newBrowserAPIFixture(t, host)

	res, payload := f.do(t, http.MethodPost, "/api/v1/browser/profiles", map[string]any{"browser_kind": "edge", "name": "Fast Edge"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create profile: %d %#v", res.StatusCode, payload)
	}
	profileID := payload["profile"].(map[string]any)["id"].(string)
	res, payload = f.do(t, http.MethodPut, "/api/v1/tasks/"+f.task.ID+"/browser/auto-open", map[string]any{
		"enabled": true, "profile_id": profileID,
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("enable auto-open: %d %#v", res.StatusCode, payload)
	}
	_, token := browserMCPToken(t, f, f.task, "batch-open-snap")
	mcpURL := browserMCPURL(f)

	// 1. browser_open(url, snapshot_after: true) returns grant_id, tab_id, sanitized tab, and initial snapshot in 1 round.
	host.SnapshotText = "Welcome Dashboard"
	host.SnapshotElements = []browser.HostElement{
		{Ref: "e1", Role: "button", Name: "Continue", Bounds: browser.HostBounds{X: 10, Y: 20, Width: 80, Height: 30}, Actions: []string{"click"}},
	}
	opened := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{
		"url":            "https://alice:pw@example.test/app?token=SECRET#hash",
		"snapshot_after": true,
	})
	if opened.Status != http.StatusOK || opened.IsError {
		t.Fatalf("browser_open snapshot_after failed: %+v", opened)
	}
	for _, secret := range []string{"alice", "pw", "SECRET", "hash", `"actions"`} {
		if strings.Contains(opened.Text, secret) {
			t.Fatalf("browser_open leaked %q: %s", secret, opened.Text)
		}
	}
	var body struct {
		OK       bool   `json:"ok"`
		GrantID  string `json:"grant_id"`
		TabID    string `json:"tab_id"`
		Reused   bool   `json:"reused"`
		Tab      struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"tab"`
		Snapshot *agentBrowserMCPSnapshot `json:"snapshot"`
		SnapErr  string                   `json:"snapshot_after_error"`
	}
	if err := json.Unmarshal([]byte(opened.Text), &body); err != nil {
		t.Fatalf("decode open response: %v %s", err, opened.Text)
	}
	if !body.OK || body.GrantID == "" || body.TabID == "" || body.TabID != body.Tab.ID || body.Tab.URL != "https://example.test/app" {
		t.Fatalf("unexpected open body: %+v", body)
	}
	if body.Snapshot == nil || body.Snapshot.Text != "Welcome Dashboard" || len(body.Snapshot.Elements) != 1 || body.Snapshot.Elements[0].Ref != "e1" || body.SnapErr != "" {
		t.Fatalf("unexpected initial snapshot: %+v", body)
	}

	// 1.5. browser_open(snapshot_after: true) on a grant with no tabs still succeeds and returns snapshot_after_error.
	resNoTab, payloadNoTab := f.do(t, http.MethodPost, "/api/v1/browser/profiles", map[string]any{"browser_kind": "edge", "name": "Empty Tab Edge"})
	if resNoTab.StatusCode != http.StatusCreated {
		t.Fatalf("create profile 2: %d %#v", resNoTab.StatusCode, payloadNoTab)
	}
	profile2 := payloadNoTab["profile"].(map[string]any)["id"].(string)
	task2 := createHardwareAPITask(t, f.store)
	resNoTab, payloadNoTab = f.do(t, http.MethodPut, "/api/v1/tasks/"+task2.ID+"/browser/auto-open", map[string]any{
		"enabled": true, "profile_id": profile2,
	})
	if resNoTab.StatusCode != http.StatusOK {
		t.Fatalf("enable auto-open task2: %d %#v", resNoTab.StatusCode, payloadNoTab)
	}
	_, token2 := browserMCPToken(t, f, task2, "batch-open-notab")
	noTabOpen := coreMCPCallTool(t, mcpURL, token2, "browser_open", map[string]any{"snapshot_after": true})
	if noTabOpen.Status != http.StatusOK || noTabOpen.IsError {
		t.Fatalf("empty-tab browser_open snapshot_after must not fail: %+v", noTabOpen)
	}
	var noTabBody struct {
		OK      bool   `json:"ok"`
		GrantID string `json:"grant_id"`
		SnapErr string `json:"snapshot_after_error"`
	}
	if err := json.Unmarshal([]byte(noTabOpen.Text), &noTabBody); err != nil {
		t.Fatal(err)
	}
	if !noTabBody.OK || noTabBody.GrantID == "" || noTabBody.SnapErr != "browser_tab_not_found" {
		t.Fatalf("unexpected noTabBody: %+v", noTabBody)
	}

	// 2. Reusing browser_open without url + snapshot_after: true snapshots the active tab.
	host.SnapshotText = "Reused Active Tab"
	reusedOpen := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{"snapshot_after": true})
	if reusedOpen.IsError {
		t.Fatalf("reused browser_open snapshot_after failed: %+v", reusedOpen)
	}
	var reusedBody struct {
		OK       bool                     `json:"ok"`
		GrantID  string                   `json:"grant_id"`
		TabID    string                   `json:"tab_id"`
		Reused   bool                     `json:"reused"`
		Snapshot *agentBrowserMCPSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(reusedOpen.Text), &reusedBody); err != nil {
		t.Fatal(err)
	}
	if !reusedBody.OK || !reusedBody.Reused || reusedBody.GrantID != body.GrantID || reusedBody.TabID != body.TabID || reusedBody.Snapshot == nil || reusedBody.Snapshot.Text != "Reused Active Tab" {
		t.Fatalf("unexpected reused open body: %+v", reusedBody)
	}

	// 3. Degradation boundary: when post-open snapshot fails, browser_open MUST still succeed, keep the grant, and return sanitized snapshot_after_error.
	const canary = "CANARY-HOST-DIAG-open-99"
	host.FailSnapshot = errors.New("playwright failed reading: " + canary)
	var logs bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prevLog)

	degraded := coreMCPCallTool(t, mcpURL, token, "browser_open", map[string]any{
		"url":            "https://example.test/page2",
		"snapshot_after": true,
	})
	if degraded.Status != http.StatusOK || degraded.IsError {
		t.Fatalf("post-snapshot failure must not mark browser_open failed: %+v", degraded)
	}
	if strings.Contains(degraded.Text, canary) || strings.Contains(logs.String(), canary) {
		t.Fatalf("canary leaked in response or logs: resp=%s log=%s", degraded.Text, logs.String())
	}
	var degradedBody struct {
		OK       bool                     `json:"ok"`
		GrantID  string                   `json:"grant_id"`
		TabID    string                   `json:"tab_id"`
		Snapshot *agentBrowserMCPSnapshot `json:"snapshot"`
		SnapErr  string                   `json:"snapshot_after_error"`
		SnapMsg  string                   `json:"snapshot_after_error_message"`
	}
	if err := json.Unmarshal([]byte(degraded.Text), &degradedBody); err != nil {
		t.Fatal(err)
	}
	if !degradedBody.OK || degradedBody.GrantID != body.GrantID || degradedBody.TabID == "" || degradedBody.Snapshot != nil ||
		degradedBody.SnapErr != "browser_operation_failed" || degradedBody.SnapMsg == "" {
		t.Fatalf("unexpected degraded open body: %+v", degradedBody)
	}
	// Grant must remain active (not rolled back).
	grants, err := f.store.BrowserTaskGrants(ctx, f.task.ID)
	if err != nil || len(grants) == 0 || !grants[0].Active(time.Now().UTC()) {
		t.Fatalf("grant should remain active after snapshot_after failure: %+v err=%v", grants, err)
	}
}

func TestBrowserNavigateSnapshotAndFrameAfterSuccessAndDegradation(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/start", "Start")
	jpgBytes := encodeTestJPEG(t, 2560, 1600)
	f.host.FrameData = jpgBytes
	f.host.FrameContentType = "image/jpeg"
	f.host.FrameWidth = 1280
	f.host.FrameHeight = 800
	f.host.SnapshotText = "Rendered Orders"
	f.host.SnapshotElements = []browser.HostElement{{Ref: "e9", Role: "link", Name: "Export"}}

	// 1. Both snapshot_after and frame_after succeed: returns native MCP image block + compact JSON text without base64.
	nav := f.call(t, "browser_navigate", map[string]any{
		"grant_id":       f.grantID,
		"tab_id":         tabID,
		"url":            "https://example.test/orders?secret=NAV-SECRET",
		"snapshot_after": true,
		"frame_after":    true,
	})
	if nav.Status != http.StatusOK || nav.IsError {
		t.Fatalf("navigate failed: %+v", nav)
	}
	if len(nav.Content) != 2 {
		t.Fatalf("expected 2 content blocks (image + text), got %d: %+v", len(nav.Content), nav.Content)
	}
	imgBlock, txtBlock := nav.Content[0], nav.Content[1]
	if imgBlock.Type != "image" || imgBlock.MIMEType != "image/jpeg" || imgBlock.Data != base64.StdEncoding.EncodeToString(jpgBytes) {
		t.Fatalf("unexpected image block: type=%q mime=%q len=%d", imgBlock.Type, imgBlock.MIMEType, len(imgBlock.Data))
	}
	if txtBlock.Type != "text" || strings.Contains(txtBlock.Text, "content_base64") || strings.Contains(txtBlock.Text, "NAV-SECRET") || strings.Contains(txtBlock.Text, imgBlock.Data) {
		t.Fatalf("text block must not contain base64 or URL secret: %s", txtBlock.Text)
	}
	var navBody struct {
		OK       bool `json:"ok"`
		Tab      struct {
			URL string `json:"url"`
		} `json:"tab"`
		Snapshot *agentBrowserMCPSnapshot `json:"snapshot"`
		Frame    *struct {
			MediaType      string  `json:"media_type"`
			ViewportWidth  int     `json:"viewport_width"`
			ViewportHeight int     `json:"viewport_height"`
			ImageWidth     int     `json:"image_width"`
			ImageHeight    int     `json:"image_height"`
			ScaleX         float64 `json:"scale_x"`
			ScaleY         float64 `json:"scale_y"`
		} `json:"frame"`
	}
	if err := json.Unmarshal([]byte(txtBlock.Text), &navBody); err != nil {
		t.Fatalf("decode nav body: %v %s", err, txtBlock.Text)
	}
	if !navBody.OK || navBody.Tab.URL != "https://example.test/orders" || navBody.Snapshot == nil || navBody.Snapshot.Text != "Rendered Orders" ||
		navBody.Frame == nil || navBody.Frame.MediaType != "image/jpeg" || navBody.Frame.ScaleX != 2 || navBody.Frame.ScaleY != 2 ||
		navBody.Frame.ImageWidth != 2560 || navBody.Frame.ViewportWidth != 1280 {
		t.Fatalf("unexpected navBody: %+v", navBody)
	}

	// 2. Snapshot fails while frame succeeds: main navigate succeeds, image still returned, snapshot_after_error populated.
	f.host.FailSnapshot = &browser.Error{Code: "browser_snapshot_failed", Message: "boom", Status: http.StatusBadGateway}
	navSnapFail := f.call(t, "browser_navigate", map[string]any{
		"grant_id":       f.grantID,
		"tab_id":         tabID,
		"url":            "https://example.test/orders2",
		"snapshot_after": true,
		"frame_after":    true,
	})
	if navSnapFail.IsError || len(navSnapFail.Content) != 2 {
		t.Fatalf("expected success with image + text on snapshot_after degradation: %+v", navSnapFail)
	}
	var degSnap map[string]any
	if err := json.Unmarshal([]byte(navSnapFail.Text), &degSnap); err != nil {
		t.Fatal(err)
	}
	if degSnap["ok"] != true || degSnap["snapshot_after_error"] != "browser_snapshot_failed" || degSnap["frame"] == nil {
		t.Fatalf("unexpected degSnap: %+v", degSnap)
	}

	// 3. Frame fails with raw canary diagnostic: main navigate still succeeds, single text block with sanitized frame_after_error.
	f.host.FailSnapshot = nil
	const frameCanary = "CANARY-FRAME-SECRET-77"
	f.host.FailFrame = errors.New("frame crash: " + frameCanary)
	navFrameFail := f.call(t, "browser_navigate", map[string]any{
		"grant_id":    f.grantID,
		"tab_id":      tabID,
		"url":         "https://example.test/orders3",
		"frame_after": true,
	})
	if navFrameFail.IsError || len(navFrameFail.Content) != 1 {
		t.Fatalf("frame_after failure must not fail navigate: %+v", navFrameFail)
	}
	if strings.Contains(navFrameFail.Text, frameCanary) {
		t.Fatalf("frame_after error leaked canary: %s", navFrameFail.Text)
	}
	var degFrame map[string]any
	if err := json.Unmarshal([]byte(navFrameFail.Text), &degFrame); err != nil {
		t.Fatal(err)
	}
	if degFrame["ok"] != true || degFrame["frame_after_error"] != "browser_operation_failed" || degFrame["frame_after_error_message"] == "" {
		t.Fatalf("unexpected degFrame: %+v", degFrame)
	}
}

func TestBrowserActionBatchSuccessFailFastAndSecurityBoundaries(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/form", "Form")
	f.host.SnapshotText = "Form Submitted Successfully"

	// 1. Typical form fill+submit batch with snapshot_after + frame_after completes in one call with native image block.
	pngBytes := encodeTestPNG(t, 1600, 1200)
	f.host.FrameData = pngBytes
	f.host.FrameContentType = "image/png"
	f.host.FrameWidth = 800
	f.host.FrameHeight = 600
	batch := f.call(t, "browser_action", map[string]any{
		"grant_id": f.grantID,
		"tab_id":   tabID,
		"actions": []map[string]any{
			{"kind": "type", "ref": "e1", "text": "alice"},
			{"kind": "type", "ref": "e2", "text": "alice@example.test"},
			{"kind": "click", "ref": "e3"},
		},
		"snapshot_after": true,
		"frame_after":    true,
	})
	if batch.Status != http.StatusOK || batch.IsError {
		t.Fatalf("batch action failed: %+v", batch)
	}
	if len(batch.Content) != 2 || batch.Content[0].Type != "image" || batch.Content[0].MIMEType != "image/png" ||
		batch.Content[0].Data != base64.StdEncoding.EncodeToString(pngBytes) {
		t.Fatalf("expected native image block + text block, got %+v", batch.Content)
	}
	if strings.Contains(batch.Text, "content_base64") || strings.Contains(batch.Text, batch.Content[0].Data) {
		t.Fatalf("batch JSON text must not contain base64 image data: %s", batch.Text)
	}
	if len(f.host.ActionCalls) != 3 ||
		f.host.ActionCalls[0].Kind != "type" || f.host.ActionCalls[0].Ref != "e1" || f.host.ActionCalls[0].Text != "alice" ||
		f.host.ActionCalls[1].Kind != "type" || f.host.ActionCalls[1].Ref != "e2" ||
		f.host.ActionCalls[2].Kind != "click" || f.host.ActionCalls[2].Ref != "e3" {
		t.Fatalf("unexpected host action calls: %+v", f.host.ActionCalls)
	}
	var batchRes struct {
		OK             bool                     `json:"ok"`
		CompletedSteps int                      `json:"completed_steps"`
		TotalSteps     int                      `json:"total_steps"`
		Snapshot       *agentBrowserMCPSnapshot `json:"snapshot"`
		Frame          *struct {
			MediaType      string  `json:"media_type"`
			ViewportWidth  int     `json:"viewport_width"`
			ViewportHeight int     `json:"viewport_height"`
			ImageWidth     int     `json:"image_width"`
			ImageHeight    int     `json:"image_height"`
			ScaleX         float64 `json:"scale_x"`
			ScaleY         float64 `json:"scale_y"`
		} `json:"frame"`
	}
	if err := json.Unmarshal([]byte(batch.Text), &batchRes); err != nil {
		t.Fatal(err)
	}
	if !batchRes.OK || batchRes.CompletedSteps != 3 || batchRes.TotalSteps != 3 ||
		batchRes.Snapshot == nil || batchRes.Snapshot.Text != "Form Submitted Successfully" ||
		batchRes.Frame == nil || batchRes.Frame.MediaType != "image/png" || batchRes.Frame.ScaleX != 2 || batchRes.Frame.ScaleY != 2 {
		t.Fatalf("unexpected batchRes: %+v", batchRes)
	}

	// 2. Fail-fast mid-batch: step 1 fails with browser_element_not_found; step 2 MUST NOT execute.
	f.host.ActionCalls = nil
	const errCanary = "CANARY-ACTION-ERR-55"
	f.host.OnAction = func(call int, action browser.HostAction) error {
		if call == 2 {
			return &browser.Error{Code: "browser_element_not_found", Message: "missing " + errCanary, Status: http.StatusNotFound}
		}
		return nil
	}
	failed := f.call(t, "browser_action", map[string]any{
		"grant_id": f.grantID,
		"tab_id":   tabID,
		"actions": []map[string]any{
			{"kind": "type", "ref": "e1", "text": "hello"},
			{"kind": "click", "ref": "e-missing"},
			{"kind": "click", "ref": "e-never-reached"},
		},
		"snapshot_after": true,
	})
	f.host.OnAction = nil
	if !failed.IsError {
		t.Fatalf("expected fail-fast error, got %+v", failed)
	}
	if len(f.host.ActionCalls) != 2 {
		t.Fatalf("expected exactly 2 host action calls before fail-fast, got %d", len(f.host.ActionCalls))
	}
	if strings.Contains(failed.Text, errCanary) {
		t.Fatalf("batch failure leaked canary: %s", failed.Text)
	}
	var failBody struct {
		OK             bool   `json:"ok"`
		CompletedSteps int    `json:"completed_steps"`
		TotalSteps     int    `json:"total_steps"`
		FailedStep     int    `json:"failed_step"`
		Error          string `json:"error"`
		Message        string `json:"message"`
	}
	if err := json.Unmarshal([]byte(failed.Text), &failBody); err != nil {
		t.Fatalf("decode batch fail body: %v %s", err, failed.Text)
	}
	if failBody.OK || failBody.CompletedSteps != 1 || failBody.TotalSteps != 3 || failBody.FailedStep != 1 ||
		failBody.Error != "browser_element_not_found" || failBody.Message == "" {
		t.Fatalf("unexpected failBody: %+v", failBody)
	}

	// 3. Parameter validation & mutual exclusion.
	for label, args := range map[string]map[string]any{
		"both kind and actions": {
			"grant_id": f.grantID, "tab_id": tabID, "kind": "click", "ref": "e1",
			"actions": []map[string]any{{"kind": "click", "ref": "e1"}},
		},
		"neither kind nor actions": {
			"grant_id": f.grantID, "tab_id": tabID,
		},
		"empty actions": {
			"grant_id": f.grantID, "tab_id": tabID, "actions": []map[string]any{},
		},
		"9 actions exceeds cap": {
			"grant_id": f.grantID, "tab_id": tabID,
			"actions": []map[string]any{
				{"kind": "click", "ref": "e1"}, {"kind": "click", "ref": "e1"}, {"kind": "click", "ref": "e1"},
				{"kind": "click", "ref": "e1"}, {"kind": "click", "ref": "e1"}, {"kind": "click", "ref": "e1"},
				{"kind": "click", "ref": "e1"}, {"kind": "click", "ref": "e1"}, {"kind": "click", "ref": "e1"},
			},
		},
		"batch with top-level ref": {
			"grant_id": f.grantID, "tab_id": tabID, "ref": "e1",
			"actions": []map[string]any{{"kind": "click", "ref": "e1"}},
		},
		"batch total wait_ms > 15000": {
			"grant_id": f.grantID, "tab_id": tabID,
			"actions": []map[string]any{
				{"kind": "click", "ref": "e1", "wait_ms": 4000},
				{"kind": "click", "ref": "e1", "wait_ms": 4000},
				{"kind": "click", "ref": "e1", "wait_ms": 4000},
				{"kind": "click", "ref": "e1", "wait_ms": 4000},
			},
		},
		"step missing required target fails step validation": nil,
	} {
		if args == nil {
			continue
		}
		res := f.call(t, "browser_action", args)
		if !res.IsError || !strings.HasPrefix(res.Text, "invalid_arguments:") {
			t.Fatalf("%s => %+v, want invalid_arguments", label, res)
		}
	}

	// Step-level invalid action (click without ref/x/y on step 1) fails fast with browser_action_invalid.
	f.host.ActionCalls = nil
	stepInvalid := f.call(t, "browser_action", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID,
		"actions": []map[string]any{
			{"kind": "click", "ref": "e1"},
			{"kind": "click"},
			{"kind": "click", "ref": "e2"},
		},
	})
	if !stepInvalid.IsError || len(f.host.ActionCalls) != 1 {
		t.Fatalf("step invalid => %+v hostCalls=%d", stepInvalid, len(f.host.ActionCalls))
	}
	var stepInvalidBody struct {
		CompletedSteps int    `json:"completed_steps"`
		FailedStep     int    `json:"failed_step"`
		Error          string `json:"error"`
	}
	if err := json.Unmarshal([]byte(stepInvalid.Text), &stepInvalidBody); err != nil {
		t.Fatal(err)
	}
	if stepInvalidBody.CompletedSteps != 1 || stepInvalidBody.FailedStep != 1 || stepInvalidBody.Error != "browser_action_invalid" {
		t.Fatalf("unexpected stepInvalidBody: %+v", stepInvalidBody)
	}

	// 4. Mid-batch grant revocation (after step 0 succeeds, before step 1 runs) stops step 1 immediately.
	f.host.ActionCalls = nil
	revokeDone := make(chan struct{})
	f.host.OnAction = func(call int, action browser.HostAction) error {
		if call == 1 {
			go func() {
				defer close(revokeDone)
				time.Sleep(50 * time.Millisecond)
				_, _ = f.service.RevokeGrant(context.Background(), "owner", f.grantID)
			}()
		}
		return nil
	}
	// Step 0 completes its host call + post-auth quickly and enters wait_ms=150;
	// at 50ms the grant is revoked, so step 0 finishes and step 1 is blocked before reaching the host.
	revokedMid := f.call(t, "browser_action", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID,
		"actions": []map[string]any{
			{"kind": "click", "ref": "e1", "wait_ms": 150},
			{"kind": "click", "ref": "e2"},
		},
	})
	<-revokeDone
	f.host.OnAction = nil
	if !revokedMid.IsError || len(f.host.ActionCalls) != 1 {
		t.Fatalf("mid-batch revoke => %+v hostCalls=%d", revokedMid, len(f.host.ActionCalls))
	}
	var revokedBody struct {
		CompletedSteps int    `json:"completed_steps"`
		FailedStep     int    `json:"failed_step"`
		Error          string `json:"error"`
	}
	if err := json.Unmarshal([]byte(revokedMid.Text), &revokedBody); err != nil {
		t.Fatal(err)
	}
	if revokedBody.CompletedSteps != 1 || revokedBody.FailedStep != 1 || revokedBody.Error != "browser_grant_revoked" {
		t.Fatalf("unexpected revokedBody: %+v", revokedBody)
	}
}

func TestBrowserWaitForEarlyReturnTimeoutPreservesSnapshotAndSanitizesURL(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/start", "Start")

	// 1. Navigate with wait_for.text returns early once SPA renders, reusing snapshot.
	var snapCount atomic.Int32
	f.host.OnSnapshot = func(call int, tab browser.HostTab) (browser.HostSnapshot, error) {
		n := snapCount.Add(1)
		if n < 3 {
			return browser.HostSnapshot{URL: tab.URL, Title: "Loading", Text: "Skeleton Loading..."}, nil
		}
		return browser.HostSnapshot{
			URL:   "https://example.test/dashboard?session=URL-SECRET-123",
			Title: "Dashboard",
			Text:  "Welcome Dashboard Ready",
			Elements: []browser.HostElement{
				{Ref: "e10", Role: "button", Name: "New Report"},
			},
		}, nil
	}
	start := time.Now()
	nav := f.call(t, "browser_navigate", map[string]any{
		"grant_id":       f.grantID,
		"tab_id":         tabID,
		"url":            "https://example.test/loading",
		"wait_for":       map[string]any{"text": "Dashboard Ready", "url_contains": "/dashboard", "timeout_ms": 5000},
		"snapshot_after": true,
	})
	elapsed := time.Since(start)
	f.host.OnSnapshot = nil
	if nav.IsError {
		t.Fatalf("wait_for navigate failed: %+v", nav)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("wait_for did not return early: %v", elapsed)
	}
	if snapCount.Load() != 3 {
		t.Fatalf("expected snapshot_after to reuse matched wait_for snapshot (3 calls), got %d", snapCount.Load())
	}
	if strings.Contains(nav.Text, "URL-SECRET-123") {
		t.Fatalf("wait_for leaked query secret: %s", nav.Text)
	}
	var navBody struct {
		OK           bool `json:"ok"`
		WaitTimedOut bool `json:"wait_timed_out"`
		Tab          struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"tab"`
		Snapshot *agentBrowserMCPSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(nav.Text), &navBody); err != nil {
		t.Fatal(err)
	}
	if !navBody.OK || navBody.WaitTimedOut || navBody.Tab.URL != "https://example.test/dashboard" ||
		navBody.Snapshot == nil || navBody.Snapshot.Text != "Welcome Dashboard Ready" {
		t.Fatalf("unexpected wait_for navBody: %+v", navBody)
	}

	// 2. wait_for.url_contains MUST NOT match query/fragment secrets (no side-channel oracle).
	f.host.OnSnapshot = func(call int, tab browser.HostTab) (browser.HostSnapshot, error) {
		return browser.HostSnapshot{
			URL:  "https://example.test/safe?secret_token=TOPSECRET999#frag",
			Text: "Normal Page",
		}, nil
	}
	oracle := f.call(t, "browser_action", map[string]any{
		"grant_id":       f.grantID,
		"tab_id":         tabID,
		"kind":           "click",
		"ref":            "e1",
		"wait_for":       map[string]any{"url_contains": "TOPSECRET999", "timeout_ms": 120},
		"snapshot_after": true,
	})
	f.host.OnSnapshot = nil
	if oracle.IsError {
		t.Fatalf("timeout should not fail main action: %+v", oracle)
	}
	var oracleBody struct {
		OK           bool                     `json:"ok"`
		WaitTimedOut bool                     `json:"wait_timed_out"`
		Snapshot     *agentBrowserMCPSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(oracle.Text), &oracleBody); err != nil {
		t.Fatal(err)
	}
	if !oracleBody.OK || !oracleBody.WaitTimedOut || oracleBody.Snapshot == nil || oracleBody.Snapshot.Text != "Normal Page" {
		t.Fatalf("expected wait_timed_out=true with preserved snapshot, got %+v", oracleBody)
	}

	// 3. Batch step-level wait_for timeout stops remaining steps AND preserves current snapshot.
	f.host.ActionCalls = nil
	f.host.SnapshotText = "Still Loading Modal"
	stepTimeout := f.call(t, "browser_action", map[string]any{
		"grant_id": f.grantID,
		"tab_id":   tabID,
		"actions": []map[string]any{
			{"kind": "click", "ref": "e-open", "wait_for": map[string]any{"text": "Modal Loaded", "timeout_ms": 110}},
			{"kind": "click", "ref": "e-confirm"},
		},
		"snapshot_after": true,
	})
	if stepTimeout.IsError {
		t.Fatalf("step wait_for timeout should preserve context instead of failing completed action: %+v", stepTimeout)
	}
	if len(f.host.ActionCalls) != 1 {
		t.Fatalf("second action must not run after first step wait_for timed out: calls=%d", len(f.host.ActionCalls))
	}
	var stepTimeoutBody struct {
		OK             bool                     `json:"ok"`
		CompletedSteps int                      `json:"completed_steps"`
		TotalSteps     int                      `json:"total_steps"`
		WaitTimedOut   bool                     `json:"wait_timed_out"`
		TimedOutStep   int                      `json:"timed_out_step"`
		Snapshot       *agentBrowserMCPSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(stepTimeout.Text), &stepTimeoutBody); err != nil {
		t.Fatal(err)
	}
	if !stepTimeoutBody.OK || stepTimeoutBody.CompletedSteps != 1 || stepTimeoutBody.TotalSteps != 2 ||
		!stepTimeoutBody.WaitTimedOut || stepTimeoutBody.TimedOutStep != 0 ||
		stepTimeoutBody.Snapshot == nil || stepTimeoutBody.Snapshot.Text != "Still Loading Modal" {
		t.Fatalf("unexpected stepTimeoutBody: %+v", stepTimeoutBody)
	}

	// 4. Invalid wait_for arguments are rejected cleanly.
	for label, wf := range map[string]map[string]any{
		"empty wait_for":  {},
		"timeout > 15000": {"text": "ok", "timeout_ms": 15001},
		"negative":        {"text": "ok", "timeout_ms": -1},
	} {
		bad := f.call(t, "browser_navigate", map[string]any{
			"grant_id": f.grantID, "tab_id": tabID, "url": "https://example.test/x", "wait_for": wf,
		})
		if !bad.IsError || !strings.HasPrefix(bad.Text, "invalid_arguments:") {
			t.Fatalf("%s => %+v, want invalid_arguments", label, bad)
		}
	}
}

func TestBrowserActionWaitForDownloadCapturesNewAndDegradesOnTimeout(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/exports", "Exports")

	// 1. Existing baseline download is excluded; new download appearing after action triggers early return with sanitized filename.
	var dlPolls atomic.Int32
	f.host.OnDownloadsStatus = func(call int) (browser.HostDownloadsList, error) {
		n := dlPolls.Add(1)
		base := []browser.HostDownload{{ID: "dl-old-001", Filename: "old.csv", Size: 100}}
		if n <= 2 {
			// Call 1 = pre-action baseline; Call 2 = first post-action poll (still in progress).
			inProg := []browser.HostInProgressDownload{}
			if n == 2 {
				inProg = append(inProg, browser.HostInProgressDownload{ID: "dl-new-002", Filename: "report.csv", State: "in_progress"})
			}
			return browser.HostDownloadsList{Downloads: base, InProgress: inProg, InProgressCount: len(inProg)}, nil
		}
		// Call 3 = new download completed (host filename intentionally includes a path to test sanitization).
		return browser.HostDownloadsList{
			Downloads: append(base, browser.HostDownload{ID: "dl-new-002", Filename: "/var/tmp/secret/report.csv", Size: 2048}),
		}, nil
	}
	start := time.Now()
	gotDL := f.call(t, "browser_action", map[string]any{
		"grant_id":          f.grantID,
		"tab_id":            tabID,
		"kind":              "click",
		"ref":               "e-export",
		"wait_for_download": 5000,
	})
	elapsed := time.Since(start)
	f.host.OnDownloadsStatus = nil
	if gotDL.IsError {
		t.Fatalf("wait_for_download failed: %+v", gotDL)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("wait_for_download did not return early: %v", elapsed)
	}
	if strings.Contains(gotDL.Text, "/var/tmp/secret") || strings.Contains(gotDL.Text, "dl-old-001") {
		t.Fatalf("wait_for_download leaked path or included baseline download: %s", gotDL.Text)
	}
	var dlBody struct {
		OK                   bool                   `json:"ok"`
		DownloadID           string                 `json:"download_id"`
		DownloadWaitTimedOut bool                   `json:"download_wait_timed_out"`
		NewDownloads         []browser.HostDownload `json:"new_downloads"`
	}
	if err := json.Unmarshal([]byte(gotDL.Text), &dlBody); err != nil {
		t.Fatal(err)
	}
	if !dlBody.OK || dlBody.DownloadWaitTimedOut || dlBody.DownloadID != "dl-new-002" ||
		len(dlBody.NewDownloads) != 1 || dlBody.NewDownloads[0].Filename != "report.csv" || dlBody.NewDownloads[0].Size != 2048 {
		t.Fatalf("unexpected dlBody: %+v", dlBody)
	}

	// 2. Boolean wait_for_download: true also works.
	dlPolls.Store(0)
	f.host.OnDownloadsStatus = func(call int) (browser.HostDownloadsList, error) {
		if dlPolls.Add(1) == 1 {
			return browser.HostDownloadsList{}, nil
		}
		return browser.HostDownloadsList{
			Downloads: []browser.HostDownload{{ID: "dl-bool-003", Filename: "bool.pdf", Size: 512}},
		}, nil
	}
	boolDL := f.call(t, "browser_action", map[string]any{
		"grant_id":          f.grantID,
		"tab_id":            tabID,
		"kind":              "click",
		"ref":               "e-export",
		"wait_for_download": true,
	})
	f.host.OnDownloadsStatus = nil
	if boolDL.IsError || !strings.Contains(boolDL.Text, `"download_id":"dl-bool-003"`) {
		t.Fatalf("boolean wait_for_download failed: %+v", boolDL)
	}

	// 3. Timeout with no new completed download does NOT fail the main action; returns new_downloads: [] and download_wait_timed_out: true.
	f.host.DownloadsList = []browser.HostDownload{{ID: "dl-old-001", Filename: "old.csv", Size: 100}}
	f.host.InProgressDownloads = nil
	var timeoutPolls atomic.Int32
	f.host.OnDownloadsStatus = func(call int) (browser.HostDownloadsList, error) {
		if timeoutPolls.Add(1) == 1 {
			return browser.HostDownloadsList{Downloads: f.host.DownloadsList}, nil
		}
		return browser.HostDownloadsList{
			Downloads:       f.host.DownloadsList,
			InProgress:      []browser.HostInProgressDownload{{ID: "dl-slow-004", Filename: "huge.tar.gz", State: "in_progress"}},
			InProgressCount: 1,
		}, nil
	}
	timedOut := f.call(t, "browser_action", map[string]any{
		"grant_id":          f.grantID,
		"tab_id":            tabID,
		"kind":              "click",
		"ref":               "e-slow",
		"wait_for_download": 120,
	})
	f.host.OnDownloadsStatus = nil
	if timedOut.IsError {
		t.Fatalf("download wait timeout must not fail main action: %+v", timedOut)
	}
	var timeoutBody struct {
		OK                   bool                             `json:"ok"`
		DownloadWaitTimedOut bool                             `json:"download_wait_timed_out"`
		NewDownloads         []browser.HostDownload           `json:"new_downloads"`
		InProgressDownloads  []browser.HostInProgressDownload `json:"in_progress_downloads"`
	}
	if err := json.Unmarshal([]byte(timedOut.Text), &timeoutBody); err != nil {
		t.Fatal(err)
	}
	if !timeoutBody.OK || !timeoutBody.DownloadWaitTimedOut || timeoutBody.NewDownloads == nil || len(timeoutBody.NewDownloads) != 0 ||
		len(timeoutBody.InProgressDownloads) != 1 || timeoutBody.InProgressDownloads[0].ID != "dl-slow-004" {
		t.Fatalf("unexpected timeoutBody: %+v", timeoutBody)
	}

	// 3.5. [M1] Download that was already in_progress before the action and finishes after the action MUST NOT be reported as new_downloads.
	var preInProgPolls atomic.Int32
	f.host.OnDownloadsStatus = func(call int) (browser.HostDownloadsList, error) {
		if preInProgPolls.Add(1) == 1 {
			return browser.HostDownloadsList{
				Downloads:       []browser.HostDownload{{ID: "dl-old-done", Filename: "old.csv", Size: 10}},
				InProgress:      []browser.HostInProgressDownload{{ID: "dl-pre-live", Filename: "preexisting.zip", State: "in_progress"}},
				InProgressCount: 1,
			}, nil
		}
		// Pre-existing in-progress download completes after the action, with no brand-new download triggered.
		return browser.HostDownloadsList{
			Downloads: []browser.HostDownload{
				{ID: "dl-old-done", Filename: "old.csv", Size: 10},
				{ID: "dl-pre-live", Filename: "preexisting.zip", Size: 4096},
			},
		}, nil
	}
	preInProgOnly := f.call(t, "browser_action", map[string]any{
		"grant_id":          f.grantID,
		"tab_id":            tabID,
		"kind":              "click",
		"ref":               "e-noop",
		"wait_for_download": 120,
	})
	f.host.OnDownloadsStatus = nil
	if preInProgOnly.IsError {
		t.Fatalf("pre-existing in-progress completion must not fail action: %+v", preInProgOnly)
	}
	if strings.Contains(preInProgOnly.Text, "dl-pre-live") {
		t.Fatalf("pre-existing in-progress download was misreported as new: %s", preInProgOnly.Text)
	}
	var preInProgBody struct {
		OK                   bool                   `json:"ok"`
		DownloadWaitTimedOut bool                   `json:"download_wait_timed_out"`
		NewDownloads         []browser.HostDownload `json:"new_downloads"`
	}
	if err := json.Unmarshal([]byte(preInProgOnly.Text), &preInProgBody); err != nil {
		t.Fatal(err)
	}
	if !preInProgBody.OK || !preInProgBody.DownloadWaitTimedOut || len(preInProgBody.NewDownloads) != 0 {
		t.Fatalf("expected timeout with empty new_downloads when only pre-existing in-progress finishes, got %+v", preInProgBody)
	}

	// When both the pre-existing in-progress download and a genuinely new download finish, only the genuinely new one is returned.
	preInProgPolls.Store(0)
	f.host.OnDownloadsStatus = func(call int) (browser.HostDownloadsList, error) {
		if preInProgPolls.Add(1) == 1 {
			return browser.HostDownloadsList{
				InProgress:      []browser.HostInProgressDownload{{ID: "dl-pre-live", Filename: "preexisting.zip", State: "in_progress"}},
				InProgressCount: 1,
			}, nil
		}
		return browser.HostDownloadsList{
			Downloads: []browser.HostDownload{
				{ID: "dl-pre-live", Filename: "preexisting.zip", Size: 4096},
				{ID: "dl-brand-new", Filename: "fresh.csv", Size: 256},
			},
		}, nil
	}
	mixedDL := f.call(t, "browser_action", map[string]any{
		"grant_id":          f.grantID,
		"tab_id":            tabID,
		"kind":              "click",
		"ref":               "e-export",
		"wait_for_download": 1000,
	})
	f.host.OnDownloadsStatus = nil
	if mixedDL.IsError || strings.Contains(mixedDL.Text, "dl-pre-live") {
		t.Fatalf("mixed download response should exclude dl-pre-live: %+v", mixedDL)
	}
	var mixedBody struct {
		DownloadID   string                 `json:"download_id"`
		NewDownloads []browser.HostDownload `json:"new_downloads"`
	}
	if err := json.Unmarshal([]byte(mixedDL.Text), &mixedBody); err != nil {
		t.Fatal(err)
	}
	if mixedBody.DownloadID != "dl-brand-new" || len(mixedBody.NewDownloads) != 1 || mixedBody.NewDownloads[0].ID != "dl-brand-new" {
		t.Fatalf("unexpected mixedBody: %+v", mixedBody)
	}

	// 4. Grant with interact only (no snapshot/files): main action succeeds while snapshot_after, frame_after, and wait_for_download each degrade with browser_capability_denied.
	interactResp, interactGrantPayload := f.do(t, http.MethodPost, "/api/v1/tasks/"+f.task.ID+"/browser-grants", map[string]any{
		"profile_id":   f.profileID,
		"capabilities": []string{domain.BrowserCapabilityInteract},
	})
	if interactResp.StatusCode != http.StatusCreated {
		t.Fatalf("create interact-only grant: %d %#v", interactResp.StatusCode, interactGrantPayload)
	}
	interactGrantID := interactGrantPayload["grant"].(map[string]any)["id"].(string)
	capDegrade := f.call(t, "browser_action", map[string]any{
		"grant_id":          interactGrantID,
		"tab_id":            tabID,
		"kind":              "click",
		"ref":               "e1",
		"wait_for_download": 120,
		"snapshot_after":    true,
		"frame_after":       true,
	})
	if capDegrade.IsError {
		t.Fatalf("capability degradation must not fail main interact action: %+v", capDegrade)
	}
	var capBody map[string]any
	if err := json.Unmarshal([]byte(capDegrade.Text), &capBody); err != nil {
		t.Fatal(err)
	}
	if capBody["ok"] != true ||
		capBody["download_wait_timed_out"] != false ||
		capBody["download_wait_error"] != "browser_capability_denied" ||
		capBody["snapshot_after_error"] != "browser_capability_denied" ||
		capBody["frame_after_error"] != "browser_capability_denied" {
		t.Fatalf("unexpected capability degradation body: %+v", capBody)
	}

	// 5. Invalid wait_for_download values are rejected.
	for _, badVal := range []any{15001, -1, "5000", 1.5} {
		bad := f.call(t, "browser_action", map[string]any{
			"grant_id": f.grantID, "tab_id": tabID, "kind": "click", "ref": "e1", "wait_for_download": badVal,
		})
		if !bad.IsError || !strings.HasPrefix(bad.Text, "invalid_arguments:") {
			t.Fatalf("wait_for_download=%#v => %+v, want invalid_arguments", badVal, bad)
		}
	}
}

func TestBrowserMCPBackwardCompatibilityAndToolDescriptions(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/compat", "Compat")

	// 1. Default calls without new params keep exact legacy behavior and minimal response shape.
	f.host.SnapshotCalls = 0
	f.host.FrameCalls = 0
	nav := f.call(t, "browser_navigate", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID, "url": "https://example.test/plain",
	})
	if nav.IsError || len(nav.Content) != 1 || f.host.SnapshotCalls != 0 || f.host.FrameCalls != 0 {
		t.Fatalf("plain navigate triggered extra host calls: nav=%+v snap=%d frame=%d", nav, f.host.SnapshotCalls, f.host.FrameCalls)
	}
	var navMap map[string]any
	if err := json.Unmarshal([]byte(nav.Text), &navMap); err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"snapshot", "frame", "wait_timed_out", "snapshot_after_error", "frame_after_error"} {
		if _, ok := navMap[absent]; ok {
			t.Fatalf("plain navigate unexpectedly included %q: %s", absent, nav.Text)
		}
	}

	act := f.call(t, "browser_action", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID, "kind": "click", "ref": "e1",
	})
	if act.IsError || len(act.Content) != 1 || act.Text != `{"ok":true}` || f.host.SnapshotCalls != 0 || f.host.FrameCalls != 0 {
		t.Fatalf("plain browser_action changed legacy response: %+v snap=%d frame=%d", act, f.host.SnapshotCalls, f.host.FrameCalls)
	}

	// 2. Tool descriptions concisely advertise snapshot_after / actions batching.
	resp := agentRequest(t, browserMCPURL(f.browserAPIFixture), http.MethodPost, f.token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	var listPayload struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"tools"`
		} `json:"result"`
	}
	decodeResponse(t, resp, &listPayload)
	descs := map[string]string{}
	for _, tool := range listPayload.Result.Tools {
		descs[tool.Name] = tool.Description
	}
	if !strings.Contains(descs["browser_open"], "snapshot_after") {
		t.Fatalf("browser_open description missing snapshot_after hint: %q", descs["browser_open"])
	}
	if !strings.Contains(descs["browser_navigate"], "snapshot_after") || !strings.Contains(descs["browser_navigate"], "wait_for") {
		t.Fatalf("browser_navigate description missing wait_for/snapshot_after hint: %q", descs["browser_navigate"])
	}
	if !strings.Contains(descs["browser_action"], "actions") || !strings.Contains(descs["browser_action"], "snapshot_after") {
		t.Fatalf("browser_action description missing actions/snapshot_after hint: %q", descs["browser_action"])
	}
}

func TestBrowserWaitForAndDownloadRespectContextCancellation(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/cancel", "Cancel")

	// [S1] Invoke the server handler directly with a cancellable server context
	// (no HTTP client timeout masking) and verify polling stops immediately after cancel.
	runDirectMCP := func(ctx context.Context, tool string, args map[string]any) <-chan *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/browser/mcp", bytes.NewReader(raw)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+f.token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			f.server.Config.Handler.ServeHTTP(rec, req)
			done <- rec
		}()
		return done
	}

	// 1. wait_for stops polling immediately when server ctx is cancelled.
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	var snapPolls atomic.Int32
	f.host.OnSnapshot = func(call int, tab browser.HostTab) (browser.HostSnapshot, error) {
		if snapPolls.Add(1) == 2 {
			cancel1()
		}
		return browser.HostSnapshot{URL: tab.URL, Text: "Never Matches"}, nil
	}
	start := time.Now()
	done1 := runDirectMCP(ctx1, "browser_navigate", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID, "url": "https://example.test/cancel2",
		"wait_for": map[string]any{"text": "WillNeverAppear", "timeout_ms": 15000},
	})
	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("wait_for handler did not return promptly after server ctx cancel")
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("wait_for did not respect server ctx.Done(): %v", elapsed)
	}
	pollsAtReturn := snapPolls.Load()
	time.Sleep(150 * time.Millisecond)
	if after := snapPolls.Load(); after != pollsAtReturn {
		t.Fatalf("wait_for continued polling after cancel: atReturn=%d after=%d", pollsAtReturn, after)
	}
	f.host.OnSnapshot = nil

	// 2. wait_for_download stops polling immediately when server ctx is cancelled.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	var dlPolls atomic.Int32
	f.host.OnDownloadsStatus = func(call int) (browser.HostDownloadsList, error) {
		// Call 1 = pre-action baseline; Call 2 = first post-action poll -> cancel server ctx.
		if dlPolls.Add(1) == 2 {
			cancel2()
		}
		return browser.HostDownloadsList{}, nil
	}
	start = time.Now()
	done2 := runDirectMCP(ctx2, "browser_action", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID, "kind": "click", "ref": "e1",
		"wait_for_download": 15000,
	})
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("wait_for_download handler did not return promptly after server ctx cancel")
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("wait_for_download did not respect server ctx.Done(): %v", elapsed)
	}
	dlPollsAtReturn := dlPolls.Load()
	time.Sleep(150 * time.Millisecond)
	if after := dlPolls.Load(); after != dlPollsAtReturn {
		t.Fatalf("wait_for_download continued polling after cancel: atReturn=%d after=%d", dlPollsAtReturn, after)
	}
	f.host.OnDownloadsStatus = nil
}

func TestBrowserActionWaitForDownloadFilenameSanitization(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/files", "Files")
	longASCII := strings.Repeat("a", 300) + ".csv"
	longUTF8 := strings.Repeat("报告", 100) + ".pdf"

	cases := []struct {
		name      string
		raw       string
		wantExact string
		checkLong bool
	}{
		{name: "unix trailing slash", raw: "/home/alice/", wantExact: "download.bin"},
		{name: "windows trailing backslash", raw: `C:\Users\alice\`, wantExact: "download.bin"},
		{name: "windows path", raw: `C:\Users\alice\Downloads\report.csv`, wantExact: "report.csv"},
		{name: "control chars", raw: "line1\r\nline2\x00\x1f\x7f.txt", wantExact: "line1line2.txt"},
		{name: "overlong ascii", raw: longASCII, checkLong: true},
		{name: "overlong utf8", raw: longUTF8, checkLong: true},
	}

	for idx, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var polls atomic.Int32
			dlID := "dl-san-" + string(rune('a'+idx))
			f.host.OnDownloadsStatus = func(call int) (browser.HostDownloadsList, error) {
				if polls.Add(1) == 1 {
					return browser.HostDownloadsList{}, nil
				}
				return browser.HostDownloadsList{
					Downloads: []browser.HostDownload{{ID: dlID, Filename: tc.raw, Size: 128}},
				}, nil
			}
			res := f.call(t, "browser_action", map[string]any{
				"grant_id": f.grantID, "tab_id": tabID, "kind": "click", "ref": "e1",
				"wait_for_download": 1000,
			})
			f.host.OnDownloadsStatus = nil
			if res.IsError {
				t.Fatalf("action failed: %+v", res)
			}
			var body struct {
				NewDownloads []browser.HostDownload `json:"new_downloads"`
			}
			if err := json.Unmarshal([]byte(res.Text), &body); err != nil {
				t.Fatal(err)
			}
			if len(body.NewDownloads) != 1 {
				t.Fatalf("expected 1 download, got %+v", body)
			}
			got := body.NewDownloads[0].Filename
			if strings.ContainsAny(got, "/\\\r\n\x00\x1f\x7f") {
				t.Fatalf("filename retained unsafe path/control chars: %q", got)
			}
			if tc.wantExact != "" && got != tc.wantExact {
				t.Fatalf("got %q, want %q", got, tc.wantExact)
			}
			if tc.checkLong {
				if len(got) == 0 || len(got) > browser.MaxFilenameBytes || !utf8.ValidString(got) {
					t.Fatalf("overlong filename not safely bounded: len=%d validUTF8=%v got=%q", len(got), utf8.ValidString(got), got)
				}
			}
		})
	}
}

func TestBrowserMCPErrorCodeAllowlistBlocksUnknownUpstreamCodes(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/err", "Err")
	const secretCode = "upstream:/home/alice/secret_profile_dir"
	const secretMsg = "raw host path /home/alice/secret_profile_dir failed"

	var logs bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prevLog)

	// 1. Unknown/path-bearing upstream error code in snapshot_after & frame_after falls back to fixed code and never leaks.
	f.host.FailSnapshot = &browser.Error{Code: secretCode, Message: secretMsg, Status: http.StatusBadGateway}
	f.host.FailFrame = &browser.Error{Code: secretCode, Message: secretMsg, Status: http.StatusBadGateway}
	nav := f.call(t, "browser_navigate", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID, "url": "https://example.test/err2",
		"snapshot_after": true, "frame_after": true,
	})
	f.host.FailSnapshot = nil
	f.host.FailFrame = nil
	if nav.IsError {
		t.Fatalf("navigate should succeed with degraded errors: %+v", nav)
	}
	if strings.Contains(nav.Text, "/home/alice") || strings.Contains(nav.Text, "upstream:") ||
		strings.Contains(logs.String(), "/home/alice") || strings.Contains(logs.String(), "upstream:") {
		t.Fatalf("unknown upstream error leaked into response or logs: resp=%s logs=%s", nav.Text, logs.String())
	}
	var navBody map[string]any
	if err := json.Unmarshal([]byte(nav.Text), &navBody); err != nil {
		t.Fatal(err)
	}
	if navBody["snapshot_after_error"] != "browser_operation_failed" || navBody["frame_after_error"] != "browser_operation_failed" {
		t.Fatalf("expected fallback browser_operation_failed, got %+v", navBody)
	}

	// 2. Unknown upstream error code in batch fail-fast also falls back cleanly.
	f.host.FailAction = &browser.Error{Code: secretCode, Message: secretMsg, Status: http.StatusBadGateway}
	batchFail := f.call(t, "browser_action", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID,
		"actions":  []map[string]any{{"kind": "click", "ref": "e1"}},
	})
	f.host.FailAction = nil
	if !batchFail.IsError {
		t.Fatalf("expected batch failure: %+v", batchFail)
	}
	if strings.Contains(batchFail.Text, "/home/alice") || strings.Contains(logs.String(), "/home/alice") {
		t.Fatalf("unknown upstream error leaked in batch failure: resp=%s logs=%s", batchFail.Text, logs.String())
	}
	var batchBody map[string]any
	if err := json.Unmarshal([]byte(batchFail.Text), &batchBody); err != nil {
		t.Fatal(err)
	}
	if batchBody["error"] != "browser_operation_failed" || batchBody["message"] != "browser operation failed" {
		t.Fatalf("expected fallback error/message in batch failure, got %+v", batchBody)
	}

	// 3. [M4] Legitimate browser.Error codes (including task_read_only, browser_login_in_use, browser_login_expired) pass through intact.
	for _, allowed := range []struct {
		code string
		msg  string
	}{
		{code: "task_read_only", msg: "只读任务不能打开共享浏览器"},
		{code: "browser_login_in_use", msg: "该 Profile 正在登录中"},
		{code: "browser_login_expired", msg: "登录窗口已过期"},
	} {
		gotCode, gotMsg := browserMCPErrorCode(&browser.Error{Code: allowed.code, Message: allowed.msg, Status: http.StatusForbidden})
		if gotCode != allowed.code || gotMsg != allowed.msg {
			t.Fatalf("browserMCPErrorCode(%s) = (%q, %q), want (%q, %q)", allowed.code, gotCode, gotMsg, allowed.code, allowed.msg)
		}
		f.host.FailSnapshot = &browser.Error{Code: allowed.code, Message: allowed.msg, Status: http.StatusForbidden}
		navAllowed := f.call(t, "browser_navigate", map[string]any{
			"grant_id": f.grantID, "tab_id": tabID, "url": "https://example.test/err-allowed",
			"snapshot_after": true,
		})
		f.host.FailSnapshot = nil
		if navAllowed.IsError {
			t.Fatalf("navigate with %s snapshot_after error must keep main action ok: %+v", allowed.code, navAllowed)
		}
		var allowedBody map[string]any
		if err := json.Unmarshal([]byte(navAllowed.Text), &allowedBody); err != nil {
			t.Fatal(err)
		}
		if allowedBody["snapshot_after_error"] != allowed.code {
			t.Fatalf("snapshot_after_error = %v, want %q (body=%s)", allowedBody["snapshot_after_error"], allowed.code, navAllowed.Text)
		}
	}
}

func TestBrowserWaitForTerminalErrorsStopImmediatelyWithoutTimeout(t *testing.T) {
	f, tabID := newFullCapBrowserMCPFixture(t, "https://example.test/term", "Term")

	for _, code := range []string{
		"browser_tab_forbidden",
		"browser_session_closed",
		"browser_profile_in_use",
		"browser_profile_locked",
		"browser_window_closed",
	} {
		t.Run("navigate_"+code, func(t *testing.T) {
			var polls atomic.Int32
			f.host.OnSnapshot = func(call int, tab browser.HostTab) (browser.HostSnapshot, error) {
				if polls.Add(1) == 1 {
					return browser.HostSnapshot{URL: tab.URL, Text: "Loading..."}, nil
				}
				return browser.HostSnapshot{}, &browser.Error{Code: code, Message: "terminal", Status: http.StatusConflict}
			}
			start := time.Now()
			res := f.call(t, "browser_navigate", map[string]any{
				"grant_id": f.grantID, "tab_id": tabID, "url": "https://example.test/term2",
				"wait_for": map[string]any{"text": "Ready", "timeout_ms": 15000},
			})
			elapsed := time.Since(start)
			f.host.OnSnapshot = nil
			if res.IsError {
				t.Fatalf("main navigate must not be marked failed on wait_for terminal error: %+v", res)
			}
			if elapsed >= 2*time.Second || polls.Load() != 2 {
				t.Fatalf("wait_for did not stop immediately on %s: elapsed=%v polls=%d", code, elapsed, polls.Load())
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(res.Text), &body); err != nil {
				t.Fatal(err)
			}
			if body["ok"] != true || body["wait_timed_out"] != false || body["wait_error"] != code || body["wait_error_message"] == "" {
				t.Fatalf("unexpected terminal wait_for body for %s: %+v", code, body)
			}
		})
	}

	// [S3] When wait_for hits a terminal error after an earlier skeleton snapshot, snapshot_after: true
	// MUST NOT return the stale pre-error skeleton as a successful snapshot.
	t.Run("terminal_error_does_not_reuse_stale_skeleton_snapshot", func(t *testing.T) {
		var polls atomic.Int32
		f.host.OnSnapshot = func(call int, tab browser.HostTab) (browser.HostSnapshot, error) {
			if polls.Add(1) == 1 {
				return browser.HostSnapshot{URL: tab.URL, Text: "Stale Skeleton Screen"}, nil
			}
			return browser.HostSnapshot{}, &browser.Error{Code: "browser_session_closed", Message: "session closed", Status: http.StatusConflict}
		}
		res := f.call(t, "browser_navigate", map[string]any{
			"grant_id": f.grantID, "tab_id": tabID, "url": "https://example.test/term-snap",
			"wait_for":       map[string]any{"text": "Ready", "timeout_ms": 15000},
			"snapshot_after": true,
		})
		f.host.OnSnapshot = nil
		if res.IsError {
			t.Fatalf("main navigate must still succeed: %+v", res)
		}
		if strings.Contains(res.Text, "Stale Skeleton Screen") {
			t.Fatalf("stale skeleton snapshot leaked after terminal wait error: %s", res.Text)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(res.Text), &body); err != nil {
			t.Fatal(err)
		}
		if body["ok"] != true || body["wait_timed_out"] != false || body["wait_error"] != "browser_session_closed" ||
			body["snapshot"] != nil || body["snapshot_after_error"] != "browser_session_closed" {
			t.Fatalf("expected degraded snapshot_after_error without stale snapshot, got %+v", body)
		}
	})

	// Also verify terminal error stops wait_for_download immediately without reporting download_wait_timed_out: true.
	var dlPolls atomic.Int32
	f.host.OnDownloadsStatus = func(call int) (browser.HostDownloadsList, error) {
		if dlPolls.Add(1) == 1 {
			return browser.HostDownloadsList{}, nil
		}
		return browser.HostDownloadsList{}, &browser.Error{Code: "browser_session_closed", Message: "closed", Status: http.StatusConflict}
	}
	start := time.Now()
	dlRes := f.call(t, "browser_action", map[string]any{
		"grant_id": f.grantID, "tab_id": tabID, "kind": "click", "ref": "e1",
		"wait_for_download": 15000,
	})
	elapsed := time.Since(start)
	f.host.OnDownloadsStatus = nil
	if dlRes.IsError {
		t.Fatalf("main action must not fail on wait_for_download terminal error: %+v", dlRes)
	}
	if elapsed >= 2*time.Second || dlPolls.Load() != 2 {
		t.Fatalf("wait_for_download did not stop immediately: elapsed=%v polls=%d", elapsed, dlPolls.Load())
	}
	var dlBody map[string]any
	if err := json.Unmarshal([]byte(dlRes.Text), &dlBody); err != nil {
		t.Fatal(err)
	}
	if dlBody["ok"] != true || dlBody["download_wait_timed_out"] != false || dlBody["download_wait_error"] != "browser_session_closed" {
		t.Fatalf("unexpected terminal download wait body: %+v", dlBody)
	}
}
