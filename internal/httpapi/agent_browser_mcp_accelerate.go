package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/domain"
)

const (
	browserMCPMaxBatchSteps      = 8
	browserMCPMaxTotalWaitMS     = 15000
	browserMCPDefaultWaitMS      = 5000
	browserMCPMaxWaitConditionCh = 512
)

type browserMCPWaitFor struct {
	Text        string `json:"text,omitempty"`
	URLContains string `json:"url_contains,omitempty"`
	TimeoutMS   int    `json:"timeout_ms,omitempty"`
}

type browserMCPActionStep struct {
	Kind    string             `json:"kind"`
	Ref     string             `json:"ref,omitempty"`
	X       *int               `json:"x,omitempty"`
	Y       *int               `json:"y,omitempty"`
	Text    string             `json:"text,omitempty"`
	Keys    []string           `json:"keys,omitempty"`
	DeltaX  int                `json:"delta_x,omitempty"`
	DeltaY  int                `json:"delta_y,omitempty"`
	WaitMS  int                `json:"wait_ms,omitempty"`
	WaitFor *browserMCPWaitFor `json:"wait_for,omitempty"`
}

func (s browserMCPActionStep) hostAction() browser.HostAction {
	return browser.HostAction{
		Kind: s.Kind, Ref: s.Ref, X: s.X, Y: s.Y,
		Text: s.Text, Keys: s.Keys, DeltaX: s.DeltaX, DeltaY: s.DeltaY, WaitMS: s.WaitMS,
	}
}

type browserMCPWaitBudget struct {
	remaining time.Duration
}

func newBrowserMCPWaitBudget(limit time.Duration) *browserMCPWaitBudget {
	return &browserMCPWaitBudget{remaining: limit}
}

func (b *browserMCPWaitBudget) remainingDuration() time.Duration {
	if b.remaining <= 0 {
		return 0
	}
	return b.remaining
}

func (b *browserMCPWaitBudget) remainingMS() int {
	if b.remaining <= 0 {
		return 0
	}
	return int(b.remaining / time.Millisecond)
}

func (b *browserMCPWaitBudget) consume(d time.Duration) {
	if d <= 0 {
		return
	}
	if d >= b.remaining {
		b.remaining = 0
		return
	}
	b.remaining -= d
}

func browserMCPCompactString() map[string]any { return map[string]any{"type": "string"} }
func browserMCPCompactInt() map[string]any    { return map[string]any{"type": "integer"} }
func browserMCPCompactBool() map[string]any   { return map[string]any{"type": "boolean"} }

func browserMCPCompactWaitForSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text":         browserMCPCompactString(),
			"url_contains": browserMCPCompactString(),
			"timeout_ms":   browserMCPCompactInt(),
		},
	}
}

func browserMCPWaitForSchema() map[string]any {
	return mcpObject(map[string]any{
		"text":         browserMCPCompactString(),
		"url_contains": browserMCPCompactString(),
		"timeout_ms":   browserMCPCompactInt(),
	})
}

func browserMCPActionValidationSchema() map[string]any {
	return mcpObject(map[string]any{
		"grant_id":          browserMCPCompactString(),
		"tab_id":            browserMCPCompactString(),
		"kind":              mcpEnum("click", "double_click", "type", "key", "scroll", "hover"),
		"ref":               browserMCPCompactString(),
		"x":                 browserMCPCompactInt(),
		"y":                 browserMCPCompactInt(),
		"text":              browserMCPCompactString(),
		"keys":              map[string]any{"type": "array", "items": browserMCPCompactString()},
		"delta_x":           browserMCPCompactInt(),
		"delta_y":           browserMCPCompactInt(),
		"wait_ms":           browserMCPCompactInt(),
		"actions":           map[string]any{"type": "array", "minItems": 1, "maxItems": browserMCPMaxBatchSteps, "items": browserMCPActionStepSchema()},
		"wait_for":          browserMCPWaitForSchema(),
		"wait_for_download": browserMCPCompactInt(),
		"snapshot_after":    browserMCPCompactBool(),
		"frame_after":       browserMCPCompactBool(),
	}, "grant_id", "tab_id")
}

func browserMCPActionStepSchema() map[string]any {
	return mcpObject(map[string]any{
		"kind":     mcpEnum("click", "double_click", "type", "key", "scroll", "hover"),
		"ref":      browserMCPCompactString(),
		"x":        browserMCPCompactInt(),
		"y":        browserMCPCompactInt(),
		"text":     browserMCPCompactString(),
		"keys":     map[string]any{"type": "array", "items": browserMCPCompactString()},
		"delta_x":  browserMCPCompactInt(),
		"delta_y":  browserMCPCompactInt(),
		"wait_ms":  browserMCPCompactInt(),
		"wait_for": browserMCPWaitForSchema(),
	}, "kind")
}

func decodeAndValidateBrowserMCPArgs(raw json.RawMessage, schema map[string]any, skipKeys ...string) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var arguments map[string]any
	if decoder.Decode(&arguments) != nil || arguments == nil {
		return nil, errors.New("invalid tool arguments")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid tool arguments")
	}
	toValidate := arguments
	if len(skipKeys) > 0 {
		toValidate = make(map[string]any, len(arguments))
		skip := make(map[string]bool, len(skipKeys))
		for _, k := range skipKeys {
			skip[k] = true
		}
		for k, v := range arguments {
			if !skip[k] {
				toValidate[k] = v
			}
		}
	}
	if err := validateMCPOperation(toValidate, schema); err != nil {
		return nil, err
	}
	return arguments, nil
}

func validateBrowserMCPWaitFor(w *browserMCPWaitFor) error {
	if w == nil {
		return nil
	}
	if strings.TrimSpace(w.Text) == "" && strings.TrimSpace(w.URLContains) == "" {
		return errors.New("wait_for requires text or url_contains")
	}
	if utf8.RuneCountInString(w.Text) > browserMCPMaxWaitConditionCh || strings.ContainsRune(w.Text, 0) {
		return errors.New("wait_for.text is invalid or too long")
	}
	if utf8.RuneCountInString(w.URLContains) > browserMCPMaxWaitConditionCh || strings.ContainsRune(w.URLContains, 0) {
		return errors.New("wait_for.url_contains is invalid or too long")
	}
	if w.TimeoutMS < 0 || w.TimeoutMS > browserMCPMaxTotalWaitMS {
		return errors.New("wait_for.timeout_ms must be between 0 and 15000")
	}
	return nil
}

func parseWaitForDownloadArg(raw any) (int, error) {
	if raw == nil {
		return 0, errors.New("wait_for_download must be boolean or integer 0..15000")
	}
	switch v := raw.(type) {
	case bool:
		if v {
			return browserMCPDefaultWaitMS, nil
		}
		return 0, nil
	case json.Number:
		n, err := v.Int64()
		if err != nil || n < 0 || n > browserMCPMaxTotalWaitMS {
			return 0, errors.New("wait_for_download must be between 0 and 15000")
		}
		return int(n), nil
	default:
		return 0, errors.New("wait_for_download must be boolean or integer 0..15000")
	}
}

func formatBrowserMCPSnapshot(snapshot browser.HostSnapshot) agentBrowserMCPSnapshot {
	text, textTruncated := truncateBrowserMCPText(snapshot.Text)
	elements, elementsTruncated := truncateBrowserMCPElements(snapshot.Elements)
	return agentBrowserMCPSnapshot{
		Text:              text,
		TextTruncated:     textTruncated,
		Elements:          elements,
		ElementsTruncated: elementsTruncated,
	}
}

func browserHostFrameBlockAndMeta(frame browser.HostFrame) (map[string]any, map[string]any) {
	mediaType := strings.TrimSpace(frame.ContentType)
	if mediaType == "" {
		mediaType = "image/jpeg"
	}
	encoded := base64.StdEncoding.EncodeToString(frame.Data)
	vw, vh := frame.Width, frame.Height
	var iw, ih int
	if cfg, _, decodeErr := image.DecodeConfig(bytes.NewReader(frame.Data)); decodeErr == nil && cfg.Width > 0 && cfg.Height > 0 {
		iw, ih = cfg.Width, cfg.Height
	}
	var scaleX, scaleY float64
	if vw > 0 && iw > 0 {
		scaleX = math.Round(float64(iw)/float64(vw)*10000) / 10000
	}
	if vh > 0 && ih > 0 {
		scaleY = math.Round(float64(ih)/float64(vh)*10000) / 10000
	}
	imageBlock := map[string]any{"type": "image", "data": encoded, "mimeType": mediaType}
	meta := map[string]any{
		"media_type":      mediaType,
		"viewport_width":  vw,
		"viewport_height": vh,
		"image_width":     iw,
		"image_height":    ih,
		"scale_x":         scaleX,
		"scale_y":         scaleY,
	}
	return imageBlock, meta
}

func isTerminalBrowserWaitError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	code, _ := browserMCPErrorCode(err)
	switch code {
	case "browser_capability_denied", "browser_grant_forbidden", "browser_grant_revoked",
		"browser_grant_expired", "browser_grant_not_found", "browser_tab_not_found",
		"browser_tab_forbidden", "browser_unavailable", "browser_session_not_found",
		"browser_session_changed", "browser_session_closed", "browser_profile_in_use",
		"browser_profile_locked", "browser_window_closed":
		return true
	default:
		return false
	}
}

func browserWaitForMatches(snap browser.HostSnapshot, cond browserMCPWaitFor) bool {
	if cond.Text != "" && !strings.Contains(snap.Text, cond.Text) {
		return false
	}
	if cond.URLContains != "" {
		// Match only the sanitized URL (scheme://host[:port]/path) so query/fragment
		// credentials or tokens can never be probed through a boolean side channel.
		safeURL, _ := sanitizeBrowserMCPURL(snap.URL)
		if !strings.Contains(safeURL, cond.URLContains) {
			return false
		}
	}
	return true
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func browserPollInterval(attempt int) time.Duration {
	if attempt < 4 {
		return 50 * time.Millisecond
	}
	return 100 * time.Millisecond
}

type browserWaitForOutcome struct {
	matched      bool
	timedOut     bool
	hasSnapshot  bool
	lastSnapshot browser.HostSnapshot
	lastErr      error
	terminalErr  error
	cancelled    bool
}

func (s *Server) waitForBrowserCondition(ctx context.Context, service *browser.Service, actor, grantID, tabID string, cond browserMCPWaitFor, budget *browserMCPWaitBudget) browserWaitForOutcome {
	timeoutMS := cond.TimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = browserMCPDefaultWaitMS
	}
	window := time.Duration(timeoutMS) * time.Millisecond
	if budget != nil {
		rem := budget.remainingDuration()
		if rem < window {
			window = rem
		}
	}
	start := time.Now()
	deadline := start.Add(window)
	var out browserWaitForOutcome
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			out.cancelled = true
			out.lastErr = ctx.Err()
			break
		}
		snap, err := service.SnapshotTab(ctx, actor, grantID, tabID)
		if err == nil {
			out.hasSnapshot = true
			out.lastSnapshot = snap
			out.lastErr = nil
			if browserWaitForMatches(snap, cond) {
				out.matched = true
				break
			}
		} else {
			out.lastErr = err
			if ctx.Err() != nil {
				out.cancelled = true
				break
			}
			if isTerminalBrowserWaitError(err) {
				out.terminalErr = err
				break
			}
		}
		now := time.Now()
		if !now.Before(deadline) {
			out.timedOut = true
			break
		}
		interval := browserPollInterval(attempt)
		if rem := deadline.Sub(now); interval > rem {
			interval = rem
		}
		if sleepErr := sleepWithContext(ctx, interval); sleepErr != nil {
			out.cancelled = true
			out.lastErr = sleepErr
			break
		}
	}
	if budget != nil {
		budget.consume(time.Since(start))
	}
	return out
}

func (s *Server) attachBrowserAfterArtifacts(
	ctx context.Context,
	toolName string,
	service *browser.Service,
	actor, grantID, tabID string,
	snapshotAfter, frameAfter bool,
	cachedSnap *browser.HostSnapshot,
	result map[string]any,
) map[string]any {
	if snapshotAfter {
		if cachedSnap != nil {
			result["snapshot"] = formatBrowserMCPSnapshot(*cachedSnap)
		} else if tabID == "" {
			result["snapshot_after_error"] = "browser_tab_not_found"
			result["snapshot_after_error_message"] = "找不到目标浏览器标签页"
		} else {
			snap, err := service.SnapshotTab(ctx, actor, grantID, tabID)
			if err != nil {
				code, message := browserMCPErrorCode(err)
				log.Printf("agent browser mcp tool %s snapshot_after failed: %s", toolName, code)
				result["snapshot_after_error"] = code
				result["snapshot_after_error_message"] = message
			} else {
				result["snapshot"] = formatBrowserMCPSnapshot(snap)
			}
		}
	}
	var imageBlock map[string]any
	if frameAfter {
		frame, err := service.TabFrame(ctx, actor, grantID, tabID)
		if err != nil {
			code, message := browserMCPErrorCode(err)
			log.Printf("agent browser mcp tool %s frame_after failed: %s", toolName, code)
			result["frame_after_error"] = code
			result["frame_after_error_message"] = message
		} else {
			var meta map[string]any
			imageBlock, meta = browserHostFrameBlockAndMeta(frame)
			result["frame"] = meta
		}
	}
	return imageBlock
}

func selectBrowserOpenSnapshotTabID(tabs []domain.BrowserTab) string {
	for _, tab := range tabs {
		if tab.Focused && tab.ID != "" {
			return tab.ID
		}
	}
	for _, tab := range tabs {
		if tab.Active && tab.ID != "" {
			return tab.ID
		}
	}
	for _, tab := range tabs {
		if tab.ID != "" {
			return tab.ID
		}
	}
	return ""
}

func (s *Server) callAgentBrowserMCPOpen(
	ctx context.Context,
	request *http.Request,
	call app.AgentCallContext,
	operation agentMCPOperation,
	rawArgs json.RawMessage,
	auditIDs map[string]any,
) (map[string]any, *string, error) {
	if _, err := decodeAndValidateBrowserMCPArgs(rawArgs, operation.Tool.InputSchema); err != nil {
		msg := "invalid arguments for browser_open"
		return nil, &msg, nil
	}
	var payload struct {
		URL           string `json:"url"`
		SnapshotAfter bool   `json:"snapshot_after"`
	}
	if err := json.Unmarshal(rawArgs, &payload); err != nil {
		msg := "invalid arguments for browser_open"
		return nil, &msg, nil
	}
	if s.browser == nil {
		return nil, nil, newUnavailable()
	}
	targetURL := strings.TrimSpace(payload.URL)
	if targetURL != "" {
		validatedURL, urlErr := browser.ValidateTargetURL(targetURL)
		if urlErr != nil {
			return nil, nil, urlErr
		}
		targetURL = validatedURL
	}
	actor := browserActor(request)
	grant, reused, err := s.browser.AutoOpenGrant(ctx, actor, call.Task.ID)
	if err != nil {
		return nil, nil, err
	}
	result := map[string]any{
		"ok":            true,
		"grant_id":      grant.ID,
		"reused":        reused,
		"shared_window": grant.SharedWindow,
		"capabilities":  grant.Capabilities,
	}
	var targetTabID string
	if targetURL != "" {
		tab, openErr := s.browser.OpenTab(ctx, actor, grant.ID, targetURL)
		if openErr != nil {
			if !reused {
				_, _ = s.browser.RevokeGrant(context.WithoutCancel(ctx), actor, grant.ID)
			}
			return nil, nil, openErr
		}
		safeURL, site := sanitizeBrowserMCPURL(tab.URL)
		result["tab"] = agentBrowserMCPTab{
			ID: tab.ID, Title: tab.Title, Site: site, URL: safeURL,
			Active: tab.Active, Focused: tab.Focused,
		}
		result["tab_id"] = tab.ID
		targetTabID = tab.ID
		if refreshed, tabErr := s.browser.Tabs(ctx, grant.ID); tabErr == nil {
			grant.Tabs = refreshed
		}
	} else if payload.SnapshotAfter {
		if len(grant.Tabs) == 0 {
			if refreshed, tabErr := s.browser.Tabs(ctx, grant.ID); tabErr == nil {
				grant.Tabs = refreshed
			}
		}
		targetTabID = selectBrowserOpenSnapshotTabID(grant.Tabs)
		if targetTabID != "" {
			result["tab_id"] = targetTabID
		}
	}
	if !reused {
		s.publishTaskBrowserEvent(ctx, call.Task.ID, "browser_grant_changed")
	}
	tabs := make([]agentBrowserMCPTab, 0, len(grant.Tabs))
	for _, tab := range grant.Tabs {
		safeURL, site := sanitizeBrowserMCPURL(tab.URL)
		tabs = append(tabs, agentBrowserMCPTab{
			ID: tab.ID, Title: tab.Title, Site: site, URL: safeURL,
			Active: tab.Active, Focused: tab.Focused,
		})
	}
	result["tabs"] = tabs
	auditIDs["grant_id"] = grant.ID
	if targetTabID != "" {
		auditIDs["tab_id"] = targetTabID
	}
	if payload.SnapshotAfter {
		s.attachBrowserAfterArtifacts(ctx, "browser_open", s.browser, actor, grant.ID, targetTabID, true, false, nil, result)
	}
	return result, nil, nil
}

func (s *Server) callAgentBrowserMCPNavigate(
	ctx context.Context,
	request *http.Request,
	call app.AgentCallContext,
	operation agentMCPOperation,
	rawArgs json.RawMessage,
	auditIDs map[string]any,
) (map[string]any, map[string]any, *string, error) {
	if _, err := decodeAndValidateBrowserMCPArgs(rawArgs, operation.Tool.InputSchema); err != nil {
		msg := "invalid arguments for browser_navigate"
		return nil, nil, &msg, nil
	}
	var payload struct {
		GrantID       string             `json:"grant_id"`
		TabID         string             `json:"tab_id"`
		URL           string             `json:"url"`
		WaitFor       *browserMCPWaitFor `json:"wait_for"`
		SnapshotAfter bool               `json:"snapshot_after"`
		FrameAfter    bool               `json:"frame_after"`
	}
	if err := json.Unmarshal(rawArgs, &payload); err != nil {
		msg := "invalid arguments for browser_navigate"
		return nil, nil, &msg, nil
	}
	payload.GrantID = strings.TrimSpace(payload.GrantID)
	payload.TabID = strings.TrimSpace(payload.TabID)
	payload.URL = strings.TrimSpace(payload.URL)
	if !validBrowserMCPID(payload.GrantID) || !validBrowserMCPID(payload.TabID) || payload.URL == "" {
		msg := "browser_navigate requires grant_id, tab_id and url"
		return nil, nil, &msg, nil
	}
	if err := validateBrowserMCPWaitFor(payload.WaitFor); err != nil {
		msg := err.Error()
		return nil, nil, &msg, nil
	}
	service, grant, err := s.agentBrowserMCPGrant(ctx, call.Task.ID, payload.GrantID)
	if err != nil {
		return nil, nil, nil, err
	}
	actor := browserActor(request)
	tab, err := service.NavigateTab(ctx, actor, grant.ID, payload.TabID, payload.URL)
	if err != nil {
		return nil, nil, nil, err
	}
	auditIDs["grant_id"] = grant.ID
	auditIDs["tab_id"] = payload.TabID
	safeURL, site := sanitizeBrowserMCPURL(tab.URL)
	tabView := map[string]any{
		"id": tab.ID, "title": tab.Title, "url": safeURL, "site": site,
		"active": tab.Active, "focused": tab.Focused,
	}
	result := map[string]any{"ok": true, "tab": tabView}
	var cachedSnap *browser.HostSnapshot
	if payload.WaitFor != nil {
		budget := newBrowserMCPWaitBudget(browserMCPMaxTotalWaitMS * time.Millisecond)
		waitOut := s.waitForBrowserCondition(ctx, service, actor, grant.ID, payload.TabID, *payload.WaitFor, budget)
		if waitOut.cancelled {
			return nil, nil, nil, ctx.Err()
		}
		result["wait_timed_out"] = waitOut.timedOut
		if waitOut.terminalErr != nil {
			code, message := browserMCPErrorCode(waitOut.terminalErr)
			log.Printf("agent browser mcp tool browser_navigate wait_for failed: %s", code)
			result["wait_error"] = code
			result["wait_error_message"] = message
		} else if waitOut.hasSnapshot {
			snapCopy := waitOut.lastSnapshot
			cachedSnap = &snapCopy
			if waitOut.lastSnapshot.URL != "" {
				if updatedURL, updatedSite := sanitizeBrowserMCPURL(waitOut.lastSnapshot.URL); updatedURL != "" {
					tabView["url"] = updatedURL
					tabView["site"] = updatedSite
				}
			}
			if waitOut.lastSnapshot.Title != "" {
				tabView["title"] = waitOut.lastSnapshot.Title
			}
		}
	}
	imageBlock := s.attachBrowserAfterArtifacts(
		ctx, "browser_navigate", service, actor, grant.ID, payload.TabID,
		payload.SnapshotAfter, payload.FrameAfter, cachedSnap, result,
	)
	return result, imageBlock, nil, nil
}

type browserMCPActionPayload struct {
	GrantID       string                 `json:"grant_id"`
	TabID         string                 `json:"tab_id"`
	Kind          string                 `json:"kind"`
	Ref           string                 `json:"ref"`
	X             *int                   `json:"x"`
	Y             *int                   `json:"y"`
	Text          string                 `json:"text"`
	Keys          []string               `json:"keys"`
	DeltaX        int                    `json:"delta_x"`
	DeltaY        int                    `json:"delta_y"`
	WaitMS        int                    `json:"wait_ms"`
	Actions       []browserMCPActionStep `json:"actions"`
	WaitFor       *browserMCPWaitFor     `json:"wait_for"`
	SnapshotAfter bool                   `json:"snapshot_after"`
	FrameAfter    bool                   `json:"frame_after"`
}

func hasSingleActionFields(raw map[string]any) bool {
	for _, key := range []string{"ref", "x", "y", "text", "keys", "delta_x", "delta_y", "wait_ms"} {
		if _, ok := raw[key]; ok {
			return true
		}
	}
	return false
}

type browserDownloadBaseline struct {
	completed  map[string]bool
	inProgress map[string]bool
	err        error
}

func captureBrowserDownloadBaseline(ctx context.Context, service *browser.Service, actor, grantID string) browserDownloadBaseline {
	status, err := service.DownloadsStatus(ctx, actor, grantID)
	if err != nil {
		return browserDownloadBaseline{err: err}
	}
	base := browserDownloadBaseline{
		completed:  make(map[string]bool, len(status.Downloads)),
		inProgress: make(map[string]bool, len(status.InProgress)),
	}
	for _, d := range status.Downloads {
		base.completed[d.ID] = true
	}
	for _, d := range status.InProgress {
		base.inProgress[d.ID] = true
	}
	return base
}

type browserDownloadWaitOutcome struct {
	newDownloads  []browser.HostDownload
	newInProgress []browser.HostInProgressDownload
	timedOut      bool
	waited        bool
	err           error
	cancelled     bool
}

func waitForBrowserDownload(
	ctx context.Context,
	service *browser.Service,
	actor, grantID string,
	baseline browserDownloadBaseline,
	timeoutMS int,
	budget *browserMCPWaitBudget,
) browserDownloadWaitOutcome {
	out := browserDownloadWaitOutcome{newDownloads: []browser.HostDownload{}}
	if baseline.err != nil {
		out.err = baseline.err
		return out
	}
	window := time.Duration(timeoutMS) * time.Millisecond
	if budget != nil {
		rem := budget.remainingDuration()
		if rem < window {
			window = rem
		}
	}
	start := time.Now()
	deadline := start.Add(window)
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			out.cancelled = true
			out.err = ctx.Err()
			break
		}
		status, err := service.DownloadsStatus(ctx, actor, grantID)
		if err == nil {
			out.err = nil
			newDone := make([]browser.HostDownload, 0)
			for _, d := range status.Downloads {
				if !baseline.completed[d.ID] && !baseline.inProgress[d.ID] {
					d.Filename = browser.SafeDownloadFilename(d.Filename)
					newDone = append(newDone, d)
				}
			}
			newLive := make([]browser.HostInProgressDownload, 0)
			for _, d := range status.InProgress {
				if !baseline.inProgress[d.ID] && !baseline.completed[d.ID] {
					d.Filename = browser.SafeDownloadFilename(d.Filename)
					newLive = append(newLive, d)
				}
			}
			out.newInProgress = newLive
			if len(newDone) > 0 {
				out.newDownloads = newDone
				out.timedOut = false
				break
			}
		} else {
			out.err = err
			if ctx.Err() != nil {
				out.cancelled = true
				break
			}
			if isTerminalBrowserWaitError(err) {
				break
			}
		}
		now := time.Now()
		if !now.Before(deadline) {
			out.timedOut = true
			break
		}
		out.waited = true
		interval := browserPollInterval(attempt)
		if rem := deadline.Sub(now); interval > rem {
			interval = rem
		}
		if sleepErr := sleepWithContext(ctx, interval); sleepErr != nil {
			out.cancelled = true
			out.err = sleepErr
			break
		}
	}
	if budget != nil {
		budget.consume(time.Since(start))
	}
	return out
}

func (s *Server) callAgentBrowserMCPAction(
	ctx context.Context,
	request *http.Request,
	call app.AgentCallContext,
	operation agentMCPOperation,
	rawArgs json.RawMessage,
	auditIDs map[string]any,
) (result map[string]any, imageBlock map[string]any, batchFailure map[string]any, invalidMsg *string, err error) {
	rawMap, valErr := decodeAndValidateBrowserMCPArgs(rawArgs, browserMCPActionValidationSchema(), "wait_for_download")
	if valErr != nil {
		msg := "invalid arguments for browser_action"
		return nil, nil, nil, &msg, nil
	}
	waitForDownloadMS := 0
	if rawWaitDL, exists := rawMap["wait_for_download"]; exists {
		ms, parseErr := parseWaitForDownloadArg(rawWaitDL)
		if parseErr != nil {
			msg := parseErr.Error()
			return nil, nil, nil, &msg, nil
		}
		waitForDownloadMS = ms
		delete(rawMap, "wait_for_download")
	}
	normalizedJSON, marshalErr := json.Marshal(rawMap)
	if marshalErr != nil {
		msg := "invalid arguments for browser_action"
		return nil, nil, nil, &msg, nil
	}
	var payload browserMCPActionPayload
	if unmarshalErr := json.Unmarshal(normalizedJSON, &payload); unmarshalErr != nil {
		msg := "invalid arguments for browser_action"
		return nil, nil, nil, &msg, nil
	}
	payload.GrantID = strings.TrimSpace(payload.GrantID)
	payload.TabID = strings.TrimSpace(payload.TabID)
	if !validBrowserMCPID(payload.GrantID) || !validBrowserMCPID(payload.TabID) {
		msg := "browser_action requires opaque grant_id and tab_id"
		return nil, nil, nil, &msg, nil
	}
	hasSingle := strings.TrimSpace(payload.Kind) != ""
	_, hasActionsKey := rawMap["actions"]
	if hasSingle && hasActionsKey {
		msg := "kind and actions are mutually exclusive"
		return nil, nil, nil, &msg, nil
	}
	if !hasSingle && !hasActionsKey {
		msg := "browser_action requires either kind or actions"
		return nil, nil, nil, &msg, nil
	}
	if hasActionsKey {
		if len(payload.Actions) < 1 || len(payload.Actions) > browserMCPMaxBatchSteps {
			msg := "actions must contain 1 to 8 steps"
			return nil, nil, nil, &msg, nil
		}
		if hasSingleActionFields(rawMap) {
			msg := "top-level single-action fields cannot be combined with actions"
			return nil, nil, nil, &msg, nil
		}
	}
	if err := validateBrowserMCPWaitFor(payload.WaitFor); err != nil {
		msg := err.Error()
		return nil, nil, nil, &msg, nil
	}
	if hasActionsKey {
		totalFixedWaitMS := 0
		for _, step := range payload.Actions {
			if step.WaitMS < 0 || step.WaitMS > browser.MaxActionWaitMS {
				msg := "step wait_ms must be between 0 and 5000"
				return nil, nil, nil, &msg, nil
			}
			totalFixedWaitMS += step.WaitMS
			if totalFixedWaitMS > browserMCPMaxTotalWaitMS {
				msg := "total fixed wait_ms in actions must not exceed 15000"
				return nil, nil, nil, &msg, nil
			}
			if stepErr := validateBrowserMCPWaitFor(step.WaitFor); stepErr != nil {
				msg := stepErr.Error()
				return nil, nil, nil, &msg, nil
			}
		}
	}

	service, grant, grantErr := s.agentBrowserMCPGrant(ctx, call.Task.ID, payload.GrantID)
	if grantErr != nil {
		return nil, nil, nil, nil, grantErr
	}
	actor := browserActor(request)
	budget := newBrowserMCPWaitBudget(browserMCPMaxTotalWaitMS * time.Millisecond)

	var dlBaseline browserDownloadBaseline
	if waitForDownloadMS > 0 {
		dlBaseline = captureBrowserDownloadBaseline(ctx, service, actor, grant.ID)
	}

	result = map[string]any{"ok": true}
	var cachedSnap *browser.HostSnapshot
	stepWaitTimedOut := false
	allActionsExecuted := true

	if !hasActionsKey {
		action := browser.HostAction{
			Kind: payload.Kind, Ref: payload.Ref, X: payload.X, Y: payload.Y,
			Text: payload.Text, Keys: payload.Keys, DeltaX: payload.DeltaX, DeltaY: payload.DeltaY, WaitMS: payload.WaitMS,
		}
		if _, actErr := service.Act(ctx, actor, grant.ID, payload.TabID, action); actErr != nil {
			return nil, nil, nil, nil, actErr
		}
		auditIDs["grant_id"] = grant.ID
		auditIDs["tab_id"] = payload.TabID
		budget.consume(time.Duration(action.WaitMS) * time.Millisecond)
	} else {
		totalSteps := len(payload.Actions)
		completedSteps := 0
		for i, step := range payload.Actions {
			// Re-verify grant ownership and active state on every step so a
			// mid-batch revoke/expiry never skips authorization boundaries.
			stepService, stepGrant, stepGrantErr := s.agentBrowserMCPGrant(ctx, call.Task.ID, payload.GrantID)
			if stepGrantErr != nil {
				code, message := browserMCPErrorCode(stepGrantErr)
				log.Printf("agent browser mcp tool browser_action batch step %d failed: %s", i, code)
				if completedSteps > 0 {
					auditIDs["grant_id"] = grant.ID
					auditIDs["tab_id"] = payload.TabID
				}
				return nil, nil, map[string]any{
					"ok":              false,
					"completed_steps": completedSteps,
					"total_steps":     totalSteps,
					"failed_step":     i,
					"error":           code,
					"message":         message,
				}, nil, nil
			}
			hostAct := step.hostAction()
			if hostAct.WaitMS > 0 {
				if remMS := budget.remainingMS(); hostAct.WaitMS > remMS {
					hostAct.WaitMS = remMS
				}
			}
			if _, actErr := stepService.Act(ctx, actor, stepGrant.ID, payload.TabID, hostAct); actErr != nil {
				code, message := browserMCPErrorCode(actErr)
				log.Printf("agent browser mcp tool browser_action batch step %d failed: %s", i, code)
				if completedSteps > 0 {
					auditIDs["grant_id"] = grant.ID
					auditIDs["tab_id"] = payload.TabID
				}
				return nil, nil, map[string]any{
					"ok":              false,
					"completed_steps": completedSteps,
					"total_steps":     totalSteps,
					"failed_step":     i,
					"error":           code,
					"message":         message,
				}, nil, nil
			}
			completedSteps = i + 1
			budget.consume(time.Duration(hostAct.WaitMS) * time.Millisecond)
			cachedSnap = nil
			if step.WaitFor != nil {
				waitOut := s.waitForBrowserCondition(ctx, stepService, actor, stepGrant.ID, payload.TabID, *step.WaitFor, budget)
				if waitOut.cancelled {
					return nil, nil, nil, nil, ctx.Err()
				}
				if waitOut.terminalErr != nil {
					stepWaitTimedOut = true
					result["wait_timed_out"] = false
					code, message := browserMCPErrorCode(waitOut.terminalErr)
					log.Printf("agent browser mcp tool browser_action step %d wait_for failed: %s", i, code)
					result["wait_error"] = code
					result["wait_error_message"] = message
					break
				}
				if waitOut.hasSnapshot {
					snapCopy := waitOut.lastSnapshot
					cachedSnap = &snapCopy
				}
				if waitOut.timedOut {
					stepWaitTimedOut = true
					result["wait_timed_out"] = true
					result["timed_out_step"] = i
					break
				}
				result["wait_timed_out"] = false
			}
		}
		auditIDs["grant_id"] = grant.ID
		auditIDs["tab_id"] = payload.TabID
		result["completed_steps"] = completedSteps
		result["total_steps"] = totalSteps
		allActionsExecuted = completedSteps == totalSteps
	}

	if payload.WaitFor != nil && !stepWaitTimedOut {
		waitOut := s.waitForBrowserCondition(ctx, service, actor, grant.ID, payload.TabID, *payload.WaitFor, budget)
		if waitOut.cancelled {
			return nil, nil, nil, nil, ctx.Err()
		}
		result["wait_timed_out"] = waitOut.timedOut
		if waitOut.terminalErr != nil {
			code, message := browserMCPErrorCode(waitOut.terminalErr)
			log.Printf("agent browser mcp tool browser_action wait_for failed: %s", code)
			result["wait_error"] = code
			result["wait_error_message"] = message
		} else if waitOut.hasSnapshot {
			snapCopy := waitOut.lastSnapshot
			cachedSnap = &snapCopy
		}
	}

	if waitForDownloadMS > 0 && allActionsExecuted {
		dlOut := waitForBrowserDownload(ctx, service, actor, grant.ID, dlBaseline, waitForDownloadMS, budget)
		if dlOut.cancelled {
			return nil, nil, nil, nil, ctx.Err()
		}
		result["new_downloads"] = dlOut.newDownloads
		result["download_wait_timed_out"] = dlOut.timedOut
		if len(dlOut.newDownloads) > 0 {
			result["download_id"] = dlOut.newDownloads[0].ID
		}
		if len(dlOut.newInProgress) > 0 {
			result["in_progress_downloads"] = dlOut.newInProgress
		}
		if dlOut.err != nil && len(dlOut.newDownloads) == 0 {
			code, message := browserMCPErrorCode(dlOut.err)
			log.Printf("agent browser mcp tool browser_action wait_for_download failed: %s", code)
			result["download_wait_error"] = code
			result["download_wait_error_message"] = message
		}
		if dlOut.waited || len(dlOut.newDownloads) > 0 {
			cachedSnap = nil
		}
	}

	imageBlock = s.attachBrowserAfterArtifacts(
		ctx, "browser_action", service, actor, grant.ID, payload.TabID,
		payload.SnapshotAfter, payload.FrameAfter, cachedSnap, result,
	)
	return result, imageBlock, nil, nil, nil
}
