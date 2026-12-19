// Package browsertest provides an in-memory Host for tests. It never launches a
// browser; it enforces the same single-session contract as the real host.
package browsertest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ChinaKai/AHA2/internal/browser"
)

type FakeStreamUploadFile struct {
	Filename string
	Data     []byte
}

type FakeStreamUploadCall struct {
	Target browser.HostUploadStreamTarget
	Files  []FakeStreamUploadFile
}

type session struct {
	windows   map[string]*session
	task      string
	id        string
	profileID string
	state     string
	tabs      map[string]browser.HostTab
}

type FakeHost struct {
	mu                sync.Mutex
	HostID            string
	DisplayMode       string
	EdgeAvailable     bool
	Unavailable       bool
	Locked            map[string]bool
	FailOpen          error
	FailOpenTab       error
	FailListTabs      error
	OpenState         string
	OpenError         string
	OpenTabStarted    chan struct{}
	OpenTabRelease    chan struct{}
	NavigateStarted   chan struct{}
	NavigateRelease   chan struct{}
	CloseTabStarted   chan struct{}
	CloseTabRelease   chan struct{}
	CloseTabGateTabID string
	CloseTabCalls     int
	FailCloseTab      error
	OpenCalls         int
	OpenTabCalls      int
	CloseCalls        int
	Fences            map[string]string
	FenceCalls        []string
	FrameCalls        int
	// FrameWidth/FrameHeight are the CSS viewport dimensions reported with a
	// fake frame. Defaults keep the old 1280x800 fixture size.
	FrameWidth       int
	FrameHeight      int
	FrameData        []byte
	FrameContentType string
	FailFrame        error
	ActivateCalls    int
	BookmarkCalls    int
	FailActivate     error
	FailBookmarks    error
	FailSetFence     error
	FailSession      error
	OperationHold    time.Duration
	BookmarkList     []browser.HostBookmark
	Sessions         map[string]*session
	nextID           int
	Now              func() time.Time

	SnapshotElements []browser.HostElement
	// SnapshotText overrides the fixed "page text" body when non-empty. Tests
	// use it to exercise bounded-response truncation without a real host.
	SnapshotText         string
	SnapshotCalls        int
	OnSnapshot           func(call int, tab browser.HostTab) (browser.HostSnapshot, error)
	FailSnapshot         error
	ActionCalls          []browser.HostAction
	OnAction             func(call int, action browser.HostAction) error
	FailAction           error
	UploadCalls          []browser.HostUpload
	StreamUploadCalls    []FakeStreamUploadCall
	FailUpload           error
	DownloadsList        []browser.HostDownload
	InProgressDownloads  []browser.HostInProgressDownload
	DownloadsStatusCalls int
	OnDownloadsStatus    func(call int) (browser.HostDownloadsList, error)
	DownloadFiles        map[string]browser.HostDownloadFile
	FailDownloads        error
	ClearDownload    int
	CookieList       []browser.HostCookie
	CookieTruncated  bool
	FailCookies      error
	ImportedCookies  []browser.HostCookie
	FailImportCookie error
}

func New() *FakeHost {
	return &FakeHost{
		HostID: "local", EdgeAvailable: true, Locked: map[string]bool{}, Sessions: map[string]*session{},
		Fences: map[string]string{}, Now: func() time.Time { return time.Now().UTC() },
	}
}

func (f *FakeHost) unavailable() error {
	return &browser.Error{Code: "browser_host_unavailable", Message: "fake host is down", Status: http.StatusServiceUnavailable}
}

func (f *FakeHost) operationHold() (time.Time, time.Time) {
	start := f.Now()
	budget := f.OperationHold
	if budget <= 0 {
		budget = 5 * time.Minute
	}
	return start, start.Add(budget)
}

// fenceLocked models the host operation hold: a token that was live when the
// call started may outlive its original expiry until the hold deadline, but a
// token already expired at call start is never resurrected.
func splitFence(value string) (identity, expiry string) {
	if index := strings.Index(value, "|"); index > 0 {
		return value[:index], value[index+1:]
	}
	if index := strings.LastIndex(value, "@"); index > 0 {
		return value[:index], value[index+1:]
	}
	return value, ""
}

func (f *FakeHost) fenceLocked(profileID, sessionID, fence string, hold ...time.Time) error {
	f.FenceCalls = append(f.FenceCalls, fence)
	current := f.Fences[profileID]
	if current == "shared" {
		s, err := f.sessionLocked(profileID, sessionID)
		if err != nil {
			return err
		}
		_, current, _ = strings.Cut(s.id, "#")
	}
	if current == "" {
		return nil
	}
	suppliedIdentity, suppliedExpiry := splitFence(fence)
	currentIdentity, currentExpiry := splitFence(current)
	if suppliedIdentity != currentIdentity {
		return &browser.Error{Code: "browser_fence_stale", Message: "lease fence changed", Status: http.StatusConflict}
	}
	expiryText := suppliedExpiry
	if expiryText == "" {
		expiryText = currentExpiry
	}
	if expiryText == "" {
		if index := strings.LastIndex(current, "@"); index > 0 {
			expiryText = current[index+1:]
		}
	}
	if expiryText != "" {
		if expiresAt, err := strconv.ParseInt(expiryText, 10, 64); err == nil {
			expiry := time.UnixMilli(expiresAt)
			now := f.Now()
			held := len(hold) >= 2 && now.Before(hold[1]) && expiry.After(hold[0])
			if !now.Before(expiry) && !held {
				return &browser.Error{Code: "browser_fence_expired", Message: "lease fence expired", Status: http.StatusConflict}
			}
		}
	}
	return nil
}

func (f *FakeHost) SetFence(_ context.Context, profileID, sessionID, expectedFence, fence string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailSetFence != nil {
		return f.FailSetFence
	}
	value, ok := f.Sessions[profileID]
	if !ok {
		return &browser.Error{Code: "browser_session_not_found", Message: "no session", Status: http.StatusNotFound}
	}
	if sessionID != "" && sessionID != value.id {
		return &browser.Error{Code: "browser_session_changed", Message: "session id mismatch", Status: http.StatusConflict}
	}
	if len(value.windows) > 0 || f.Fences[profileID] != expectedFence {
		return &browser.Error{Code: "browser_fence_stale", Message: "lease fence changed", Status: http.StatusConflict}
	}
	f.Fences[profileID] = fence
	return nil
}

func (f *FakeHost) healthLocked() browser.Health {
	kinds := []string{"chrome", "chromium"}
	if f.EdgeAvailable {
		kinds = append(kinds, "edge")
	}
	return browser.Health{Browsers: kinds, HostID: f.HostID, Version: "fake-1", Platform: "test", EdgeAvailable: f.EdgeAvailable}
}

func (f *FakeHost) Health(context.Context) (browser.Health, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Unavailable {
		return browser.Health{}, f.unavailable()
	}
	return f.healthLocked(), nil
}

func (f *FakeHost) Open(_ context.Context, profileID, browserKind string) (browser.HostSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.OpenCalls++
	if f.Unavailable {
		return browser.HostSession{}, f.unavailable()
	}
	if browserKind != "edge" && browserKind != "chrome" && browserKind != "chromium" {
		return browser.HostSession{}, &browser.Error{Code: "browser_kind_unsupported", Message: "only edge", Status: http.StatusBadRequest}
	}
	if browserKind == "edge" && !f.EdgeAvailable {
		return browser.HostSession{}, &browser.Error{Code: "browser_edge_unavailable", Message: "Edge is not installed", Status: http.StatusServiceUnavailable}
	}
	if f.FailOpen != nil {
		return browser.HostSession{}, f.FailOpen
	}
	if value, ok := f.Sessions[profileID]; ok {
		return browser.HostSession{DisplayMode: f.DisplayMode, ID: value.id, ProfileID: profileID, State: value.state, Fence: f.Fences[profileID], Reused: true}, nil
	}
	if f.Locked[profileID] {
		return browser.HostSession{}, &browser.Error{Code: "browser_profile_locked", Message: "profile directory is locked", Status: http.StatusConflict}
	}
	f.nextID++
	state := f.OpenState
	if state == "" {
		state = browserSessionReady
	}
	value := &session{
		id: fmt.Sprintf("host-session-%d", f.nextID), profileID: profileID,
		state: state, tabs: map[string]browser.HostTab{},
	}
	f.Sessions[profileID] = value
	return browser.HostSession{DisplayMode: f.DisplayMode, ID: value.id, ProfileID: profileID, State: state, Error: f.OpenError, Fence: f.Fences[profileID]}, nil
}

const browserSessionReady = "ready"

func (f *FakeHost) Session(_ context.Context, profileID string) (browser.HostSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Unavailable {
		return browser.HostSession{}, f.unavailable()
	}
	if f.FailSession != nil {
		return browser.HostSession{}, f.FailSession
	}
	value, ok := f.Sessions[profileID]
	if !ok {
		return browser.HostSession{}, &browser.Error{Code: "browser_session_not_found", Message: "no session", Status: http.StatusNotFound}
	}
	view := browser.HostSession{DisplayMode: f.DisplayMode, ID: value.id, ProfileID: profileID, State: value.state, Fence: f.Fences[profileID], WindowGrants: []string{}, WindowTasks: map[string]string{}}
	for id, window := range value.windows {
		_, grant, _ := strings.Cut(id, "#")
		view.WindowGrants = append(view.WindowGrants, grant)
		view.WindowTasks[grant] = window.task
	}
	return view, nil
}

func (f *FakeHost) Close(_ context.Context, profileID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.CloseCalls++
	if f.Unavailable {
		return f.unavailable()
	}
	value, ok := f.Sessions[profileID]
	if !ok {
		return &browser.Error{Code: "browser_session_not_found", Message: "no session", Status: http.StatusNotFound}
	}
	_ = value
	delete(f.Sessions, profileID)
	delete(f.Fences, profileID)
	return nil
}

func (f *FakeHost) sessionLocked(profileID, sessionID string) (*session, error) {
	if f.Unavailable {
		return nil, f.unavailable()
	}
	value, ok := f.Sessions[profileID]
	if !ok {
		return nil, &browser.Error{Code: "browser_session_not_found", Message: "no session", Status: http.StatusNotFound}
	}
	if window := value.windows[sessionID]; window != nil {
		return window, nil
	}
	if f.Fences[profileID] == "shared" {
		return nil, &browser.Error{Code: "browser_session_changed", Status: http.StatusConflict}
	}
	if sessionID != "" && sessionID != value.id {
		return nil, &browser.Error{Code: "browser_session_changed", Message: "session id mismatch", Status: http.StatusConflict}
	}
	return value, nil
}

func (f *FakeHost) OpenTab(_ context.Context, profileID, sessionID, targetURL, fence string) (browser.HostTab, error) {
	f.mu.Lock()
	f.OpenTabCalls++
	if f.FailOpenTab != nil {
		err := f.FailOpenTab
		f.mu.Unlock()
		return browser.HostTab{}, err
	}
	value, err := f.sessionLocked(profileID, sessionID)
	started, release := f.OpenTabStarted, f.OpenTabRelease
	holdStart, holdUntil := f.operationHold()
	f.mu.Unlock()
	if err != nil {
		return browser.HostTab{}, err
	}
	// A deterministic hook for TOCTOU tests: the host call is in flight while
	// the test closes the session or revokes the grant. The captured session
	// still succeeds, so only AHA's post-call guard can prevent an orphan tab.
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fenceLocked(profileID, sessionID, fence, holdStart, holdUntil); err != nil {
		return browser.HostTab{}, err
	}
	f.nextID++
	for id, candidate := range value.tabs {
		candidate.Active = false
		value.tabs[id] = candidate
	}
	tab := browser.HostTab{ID: fmt.Sprintf("host-tab-%d", f.nextID), URL: targetURL, Title: "Tab", Active: true}
	value.tabs[tab.ID] = tab
	return tab, nil
}

// SetCurrentPages replaces the Owner-opened pages visible in a session. These
// pages have host tab ids but no AHA browser_tabs row until a Task binds them.
func (f *FakeHost) SetCurrentPages(profileID string, pages []browser.HostTab) {
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok := f.Sessions[profileID]
	if !ok {
		return
	}
	// Owner pages are real host pages: snapshot/navigate/frame/close must work
	// on them exactly like on a tab AHA opened itself.
	for _, page := range pages {
		value.tabs[page.ID] = page
	}
}

func (f *FakeHost) ListTabs(_ context.Context, profileID, sessionID string) ([]browser.HostTab, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailListTabs != nil {
		return nil, f.FailListTabs
	}
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		return nil, err
	}
	result := make([]browser.HostTab, 0, len(value.tabs))
	for _, tab := range value.tabs {
		result = append(result, tab)
	}
	return result, nil
}

func (f *FakeHost) Activate(_ context.Context, profileID, sessionID, tabID, fence string) (browser.HostTab, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailActivate != nil {
		return browser.HostTab{}, f.FailActivate
	}
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		return browser.HostTab{}, err
	}
	holdStart, holdUntil := f.operationHold()
	if err := f.fenceLocked(profileID, sessionID, fence, holdStart, holdUntil); err != nil {
		return browser.HostTab{}, err
	}
	tab, ok := value.tabs[tabID]
	if !ok {
		return browser.HostTab{}, &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	f.ActivateCalls++
	for id, candidate := range value.tabs {
		candidate.Active = id == tabID
		value.tabs[id] = candidate
	}
	tab.Active = true
	return tab, nil
}

func (f *FakeHost) Bookmarks(_ context.Context, profileID, sessionID string) ([]browser.HostBookmark, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailBookmarks != nil {
		return nil, f.FailBookmarks
	}
	if _, err := f.sessionLocked(profileID, sessionID); err != nil {
		return nil, err
	}
	f.BookmarkCalls++
	return append([]browser.HostBookmark(nil), f.BookmarkList...), nil
}

func (f *FakeHost) Navigate(_ context.Context, profileID, sessionID, tabID, targetURL, fence string) (browser.HostTab, error) {
	f.mu.Lock()
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		f.mu.Unlock()
		return browser.HostTab{}, err
	}
	if _, ok := value.tabs[tabID]; !ok {
		f.mu.Unlock()
		return browser.HostTab{}, &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	started, release := f.NavigateStarted, f.NavigateRelease
	holdStart, holdUntil := f.operationHold()
	f.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fenceLocked(profileID, sessionID, fence, holdStart, holdUntil); err != nil {
		return browser.HostTab{}, err
	}
	tab, ok := value.tabs[tabID]
	if !ok {
		return browser.HostTab{}, &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	tab.URL = targetURL
	tab.Title = "Tab"
	value.tabs[tabID] = tab
	return tab, nil
}

func (f *FakeHost) Snapshot(_ context.Context, profileID, sessionID, tabID string) (browser.HostSnapshot, error) {
	f.mu.Lock()
	f.SnapshotCalls++
	call := f.SnapshotCalls
	hook := f.OnSnapshot
	if f.FailSnapshot != nil {
		err := f.FailSnapshot
		f.mu.Unlock()
		return browser.HostSnapshot{}, err
	}
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		f.mu.Unlock()
		return browser.HostSnapshot{}, err
	}
	tab, ok := value.tabs[tabID]
	if !ok {
		f.mu.Unlock()
		return browser.HostSnapshot{}, &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	text := f.SnapshotText
	if text == "" {
		text = "page text"
	}
	elements := append([]browser.HostElement(nil), f.SnapshotElements...)
	f.mu.Unlock()
	if hook != nil {
		return hook(call, tab)
	}
	return browser.HostSnapshot{
		URL: tab.URL, Title: tab.Title, Text: text,
		Elements: elements,
	}, nil
}

func (f *FakeHost) Action(_ context.Context, profileID, sessionID, tabID string, action browser.HostAction, fence string) (browser.HostActionResult, error) {
	f.mu.Lock()
	f.ActionCalls = append(f.ActionCalls, action)
	call := len(f.ActionCalls)
	hook := f.OnAction
	if f.FailAction != nil {
		err := f.FailAction
		f.mu.Unlock()
		return browser.HostActionResult{}, err
	}
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		f.mu.Unlock()
		return browser.HostActionResult{}, err
	}
	if _, ok := value.tabs[tabID]; !ok {
		f.mu.Unlock()
		return browser.HostActionResult{}, &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	holdStart, holdUntil := f.operationHold()
	if err := f.fenceLocked(profileID, sessionID, fence, holdStart, holdUntil); err != nil {
		f.mu.Unlock()
		return browser.HostActionResult{}, err
	}
	f.mu.Unlock()
	if hook != nil {
		if hookErr := hook(call, action); hookErr != nil {
			return browser.HostActionResult{}, hookErr
		}
	}
	return browser.HostActionResult{Kind: action.Kind, Ref: action.Ref, X: action.X, Y: action.Y,
		ToX: action.ToX, ToY: action.ToY}, nil
}

func (f *FakeHost) Upload(_ context.Context, profileID, sessionID, tabID string, upload browser.HostUpload, fence string) (browser.HostUploadResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.UploadCalls = append(f.UploadCalls, upload)
	if f.FailUpload != nil {
		return browser.HostUploadResult{}, f.FailUpload
	}
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		return browser.HostUploadResult{}, err
	}
	if _, ok := value.tabs[tabID]; !ok {
		return browser.HostUploadResult{}, &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	holdStart, holdUntil := f.operationHold()
	if err := f.fenceLocked(profileID, sessionID, fence, holdStart, holdUntil); err != nil {
		return browser.HostUploadResult{}, err
	}
	var total int64
	for _, file := range upload.Files {
		total += int64(len(file.ContentBase64)) // base64 length is a safe upper bound
	}
	return browser.HostUploadResult{Ref: upload.Ref, FileCount: len(upload.Files), TotalBytes: total}, nil
}

func (f *FakeHost) UploadStream(ctx context.Context, profileID, sessionID, tabID string, target browser.HostUploadStreamTarget, limit int64, producer browser.HostUploadStreamProducer, fence string) (browser.HostUploadResult, error) {
	f.mu.Lock()
	if f.FailUpload != nil {
		err := f.FailUpload
		f.mu.Unlock()
		return browser.HostUploadResult{}, err
	}
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		f.mu.Unlock()
		return browser.HostUploadResult{}, err
	}
	if _, ok := value.tabs[tabID]; !ok {
		f.mu.Unlock()
		return browser.HostUploadResult{}, &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	holdStart, holdUntil := f.operationHold()
	if err := f.fenceLocked(profileID, sessionID, fence, holdStart, holdUntil); err != nil {
		f.mu.Unlock()
		return browser.HostUploadResult{}, err
	}
	f.mu.Unlock()

	var files []FakeStreamUploadFile
	var total int64
	err = producer(ctx, func(filename string, reader io.Reader) error {
		var buf bytes.Buffer
		n, copyErr := io.Copy(&buf, io.LimitReader(reader, limit-total+1))
		if copyErr != nil {
			return copyErr
		}
		if total+n > limit {
			return &browser.Error{Code: "browser_upload_too_large", Message: "too large", Status: http.StatusRequestEntityTooLarge}
		}
		total += n
		files = append(files, FakeStreamUploadFile{Filename: filename, Data: buf.Bytes()})
		return nil
	})
	if err != nil {
		return browser.HostUploadResult{}, err
	}
	f.mu.Lock()
	f.StreamUploadCalls = append(f.StreamUploadCalls, FakeStreamUploadCall{Target: target, Files: files})
	f.mu.Unlock()
	return browser.HostUploadResult{Ref: target.Ref, FileCount: len(files), TotalBytes: total}, nil
}

func (f *FakeHost) Downloads(ctx context.Context, profileID, sessionID string) ([]browser.HostDownload, error) {
	status, err := f.DownloadsStatus(ctx, profileID, sessionID)
	return status.Downloads, err
}

func (f *FakeHost) DownloadsStatus(_ context.Context, profileID, sessionID string) (browser.HostDownloadsList, error) {
	f.mu.Lock()
	f.DownloadsStatusCalls++
	call := f.DownloadsStatusCalls
	hook := f.OnDownloadsStatus
	if f.FailDownloads != nil {
		err := f.FailDownloads
		f.mu.Unlock()
		return browser.HostDownloadsList{}, err
	}
	if _, err := f.sessionLocked(profileID, sessionID); err != nil {
		f.mu.Unlock()
		return browser.HostDownloadsList{}, err
	}
	downloads := append([]browser.HostDownload{}, f.DownloadsList...)
	inProgress := append([]browser.HostInProgressDownload{}, f.InProgressDownloads...)
	f.mu.Unlock()
	if hook != nil {
		return hook(call)
	}
	return browser.HostDownloadsList{
		Downloads:       downloads,
		InProgress:      inProgress,
		InProgressCount: len(inProgress),
	}, nil
}

func (f *FakeHost) Download(_ context.Context, profileID, sessionID, downloadID string) (browser.HostDownloadFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailDownloads != nil {
		return browser.HostDownloadFile{}, f.FailDownloads
	}
	if _, err := f.sessionLocked(profileID, sessionID); err != nil {
		return browser.HostDownloadFile{}, err
	}
	file, ok := f.DownloadFiles[downloadID]
	if !ok {
		return browser.HostDownloadFile{}, &browser.Error{
			Code: "browser_download_not_found", Message: "no download", Status: http.StatusNotFound,
		}
	}
	return file, nil
}

func (f *FakeHost) ClearDownloads(_ context.Context, profileID, sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.sessionLocked(profileID, sessionID); err != nil {
		return err
	}
	f.ClearDownload++
	f.DownloadsList = nil
	return nil
}

func (f *FakeHost) Cookies(_ context.Context, profileID, sessionID, targetURL, domainName string) ([]browser.HostCookie, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailCookies != nil {
		return nil, false, f.FailCookies
	}
	if _, err := f.sessionLocked(profileID, sessionID); err != nil {
		return nil, false, err
	}
	return append([]browser.HostCookie(nil), f.CookieList...), f.CookieTruncated, nil
}

func (f *FakeHost) ImportCookies(_ context.Context, profileID, sessionID string, cookies []browser.HostCookie, fence string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailImportCookie != nil {
		return 0, f.FailImportCookie
	}
	if _, err := f.sessionLocked(profileID, sessionID); err != nil {
		return 0, err
	}
	holdStart, holdUntil := f.operationHold()
	if err := f.fenceLocked(profileID, sessionID, fence, holdStart, holdUntil); err != nil {
		return 0, err
	}
	f.ImportedCookies = append(f.ImportedCookies, cookies...)
	return len(cookies), nil
}

func (f *FakeHost) Frame(_ context.Context, profileID, sessionID, tabID string) (browser.HostFrame, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailFrame != nil {
		return browser.HostFrame{}, f.FailFrame
	}
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		return browser.HostFrame{}, err
	}
	if _, ok := value.tabs[tabID]; !ok {
		return browser.HostFrame{}, &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	f.FrameCalls++
	width, height := f.FrameWidth, f.FrameHeight
	if width <= 0 {
		width = 1280
	}
	if height <= 0 {
		height = 800
	}
	contentType := f.FrameContentType
	if contentType == "" {
		contentType = "image/jpeg"
	}
	data := f.FrameData
	if len(data) == 0 {
		data = []byte{0xff, 0xd8, 0xff, 0xd9}
	}
	return browser.HostFrame{ContentType: contentType, Data: data,
		Width: width, Height: height}, nil
}

func (f *FakeHost) CloseTab(_ context.Context, profileID, sessionID, tabID, fence string) error {
	f.mu.Lock()
	value, err := f.sessionLocked(profileID, sessionID)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	if _, ok := value.tabs[tabID]; !ok {
		f.mu.Unlock()
		return &browser.Error{Code: "browser_tab_not_found", Message: "no tab", Status: http.StatusNotFound}
	}
	f.CloseTabCalls++
	gated := f.CloseTabGateTabID == "" || f.CloseTabGateTabID == tabID
	started, release, failure := f.CloseTabStarted, f.CloseTabRelease, f.FailCloseTab
	holdStart, holdUntil := f.operationHold()
	f.mu.Unlock()
	if gated && started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if gated && release != nil {
		<-release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if failure != nil {
		return failure
	}
	if err := f.fenceLocked(profileID, sessionID, fence, holdStart, holdUntil); err != nil {
		return err
	}
	delete(value.tabs, tabID)
	return nil
}

// LockProfile simulates another browser process holding the user-data
// directory before the host has a session.
func (f *FakeHost) LockProfile(profileID string, locked bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Locked[profileID] = locked
}

// MarkSessionClosed makes the host report a closed window without deleting the
// record, exercising the AHA reconciliation path.
func (f *FakeHost) MarkSessionClosed(profileID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if value, ok := f.Sessions[profileID]; ok {
		value.state = "closed"
	}
}

func (f *FakeHost) TaskWindow(_ context.Context, profileID string, request browser.WindowRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	parent := f.Sessions[profileID]
	if parent == nil || parent.id != request.SessionID || request.ExpectedFence != f.Fences[profileID] {
		return &browser.Error{Code: "browser_fence_stale", Status: http.StatusConflict}
	}
	id := parent.id + "#" + request.GrantID
	if request.Action == "release" {
		delete(parent.windows, id)
		return nil
	}
	if parent.windows == nil {
		parent.windows = map[string]*session{}
	}
	if parent.windows[id] == nil {
		parent.windows[id] = &session{id: id, profileID: profileID, state: "ready", task: request.TaskID, tabs: map[string]browser.HostTab{}}
	}
	f.Fences[profileID] = "shared"
	return nil
}
