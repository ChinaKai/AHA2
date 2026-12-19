package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func encodeTestJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	img.Set(0, 0, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 60}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func encodeTestPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	img.Set(0, 0, color.RGBA{R: 90, G: 120, B: 150, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBrowserFrameMCPReturnsNativeImageAndViewportMetadata(t *testing.T) {
	f, host, _, grantID, _, _, token := newBrowserMaterializeFixture(t, workspace.DefaultScratchAttachmentBytes)

	opened := coreMCPCallTool(t, browserMCPURL(f), token, "browser_tab_open", map[string]any{
		"grant_id": grantID, "url": "https://example.test/dpi",
	})
	if opened.IsError {
		t.Fatalf("open tab: %+v", opened)
	}
	var openedBody struct {
		Tab struct{ ID string } `json:"tab"`
	}
	if err := json.Unmarshal([]byte(opened.Text), &openedBody); err != nil {
		t.Fatal(err)
	}
	tabID := openedBody.Tab.ID

	// High-DPI JPEG: 2560x1600 image pixels over 1280x800 CSS viewport => scale_x=2, scale_y=2.
	jpgBytes := encodeTestJPEG(t, 2560, 1600)
	host.FrameData = jpgBytes
	host.FrameContentType = "image/jpeg"
	host.FrameWidth = 1280
	host.FrameHeight = 800

	frameCall := coreMCPCallTool(t, browserMCPURL(f), token, "browser_frame", map[string]any{
		"grant_id": grantID, "tab_id": tabID,
	})
	if frameCall.Status != http.StatusOK || frameCall.IsError {
		t.Fatalf("browser_frame failed: %+v", frameCall)
	}
	if len(frameCall.Content) != 2 {
		t.Fatalf("expected 2 MCP content blocks (image + text), got %d: %+v", len(frameCall.Content), frameCall.Content)
	}
	imgBlock := frameCall.Content[0]
	txtBlock := frameCall.Content[1]
	if imgBlock.Type != "image" || imgBlock.MIMEType != "image/jpeg" || imgBlock.Data != base64.StdEncoding.EncodeToString(jpgBytes) {
		t.Fatalf("unexpected image block: type=%q mime=%q dataLen=%d", imgBlock.Type, imgBlock.MIMEType, len(imgBlock.Data))
	}
	if txtBlock.Type != "text" || strings.Contains(txtBlock.Text, "content_base64") {
		t.Fatalf("text block should be compact metadata without base64: %+v", txtBlock)
	}
	var meta struct {
		OK             bool    `json:"ok"`
		MediaType      string  `json:"media_type"`
		ViewportWidth  int     `json:"viewport_width"`
		ViewportHeight int     `json:"viewport_height"`
		ImageWidth     int     `json:"image_width"`
		ImageHeight    int     `json:"image_height"`
		ScaleX         float64 `json:"scale_x"`
		ScaleY         float64 `json:"scale_y"`
	}
	if err := json.Unmarshal([]byte(txtBlock.Text), &meta); err != nil {
		t.Fatalf("decode frame metadata: %v text=%s", err, txtBlock.Text)
	}
	if !meta.OK || meta.MediaType != "image/jpeg" ||
		meta.ViewportWidth != 1280 || meta.ViewportHeight != 800 ||
		meta.ImageWidth != 2560 || meta.ImageHeight != 1600 ||
		meta.ScaleX != 2 || meta.ScaleY != 2 {
		t.Fatalf("unexpected frame metadata: %+v", meta)
	}

	// PNG image also decodes accurately.
	pngBytes := encodeTestPNG(t, 800, 600)
	host.FrameData = pngBytes
	host.FrameContentType = "image/png"
	host.FrameWidth = 800
	host.FrameHeight = 600
	pngCall := coreMCPCallTool(t, browserMCPURL(f), token, "browser_frame", map[string]any{
		"grant_id": grantID, "tab_id": tabID,
	})
	if pngCall.IsError || len(pngCall.Content) != 2 || pngCall.Content[0].MIMEType != "image/png" {
		t.Fatalf("png browser_frame=%+v", pngCall)
	}
	if err := json.Unmarshal([]byte(pngCall.Content[1].Text), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.ImageWidth != 800 || meta.ImageHeight != 600 || meta.ScaleX != 1 || meta.ScaleY != 1 {
		t.Fatalf("png metadata=%+v", meta)
	}

	// Original HTTP endpoint still returns raw binary bytes and X-AHA2-Viewport-* headers.
	httpResp := agentRequest(t, f.server.URL+"/api/v1/agent/browser/grants/"+grantID+"/tabs/"+tabID+"/frame", http.MethodGet, token, nil)
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK || httpResp.Header.Get("Content-Type") != "image/png" ||
		httpResp.Header.Get("X-AHA2-Viewport-Width") != "800" || httpResp.Header.Get("X-AHA2-Viewport-Height") != "600" {
		t.Fatalf("HTTP frame status=%d headers=%v", httpResp.StatusCode, httpResp.Header)
	}
}

func TestBrowserDownloadsListInProgressAndActionWaitMS(t *testing.T) {
	f, host, profileID, grantID, _, _, token := newBrowserMaterializeFixture(t, workspace.DefaultScratchAttachmentBytes)

	// Create a grant with all capabilities (including interact + files) so we can test both downloads and wait_ms.
	grantResp, grantPayload := f.do(t, http.MethodPost, "/api/v1/tasks/"+f.task.ID+"/browser-grants", map[string]any{
		"profile_id":   profileID,
		"capabilities": domain.BrowserCapabilities,
	})
	if grantResp.StatusCode != http.StatusCreated {
		t.Fatalf("create full grant: %d %#v", grantResp.StatusCode, grantPayload)
	}
	grantID = grantPayload["grant"].(map[string]any)["id"].(string)

	// 1. Downloads list returns both downloads and in_progress / in_progress_count.
	host.DownloadsList = []browser.HostDownload{
		{ID: "download-done-00000000000000", Filename: "done.zip", Size: 1024},
	}
	host.InProgressDownloads = []browser.HostInProgressDownload{
		{ID: "download-live-00000000000000", Filename: "big-export.zip", State: "in_progress"},
	}
	dlCall := coreMCPCallTool(t, browserMCPURL(f), token, "browser_downloads_list", map[string]any{"grant_id": grantID})
	if dlCall.Status != http.StatusOK || dlCall.IsError {
		t.Fatalf("browser_downloads_list failed: %+v", dlCall)
	}
	var dlResult struct {
		OK              bool                             `json:"ok"`
		Downloads       []browser.HostDownload           `json:"downloads"`
		InProgress      []browser.HostInProgressDownload `json:"in_progress"`
		InProgressCount int                              `json:"in_progress_count"`
	}
	if err := json.Unmarshal([]byte(dlCall.Text), &dlResult); err != nil {
		t.Fatal(err)
	}
	if !dlResult.OK || len(dlResult.Downloads) != 1 || dlResult.InProgressCount != 1 ||
		len(dlResult.InProgress) != 1 || dlResult.InProgress[0].State != "in_progress" ||
		dlResult.InProgress[0].Filename != "big-export.zip" {
		t.Fatalf("unexpected downloads_list=%+v", dlResult)
	}

	// 2. browser_action accepts wait_ms (0..5000) and rejects out-of-range values.
	opened := coreMCPCallTool(t, browserMCPURL(f), token, "browser_tab_open", map[string]any{
		"grant_id": grantID, "url": "https://example.test/wait",
	})
	var openedBody struct {
		Tab struct{ ID string } `json:"tab"`
	}
	if err := json.Unmarshal([]byte(opened.Text), &openedBody); err != nil {
		t.Fatal(err)
	}
	tabID := openedBody.Tab.ID

	start := time.Now()
	actCall := coreMCPCallTool(t, browserMCPURL(f), token, "browser_action", map[string]any{
		"grant_id": grantID, "tab_id": tabID, "kind": "click", "x": 10, "y": 20, "wait_ms": 45,
	})
	if actCall.IsError {
		t.Fatalf("browser_action wait_ms failed: %+v", actCall)
	}
	if elapsed := time.Since(start); elapsed < 35*time.Millisecond {
		t.Fatalf("browser_action wait_ms=45 returned too quickly: %v", elapsed)
	}
	tooLong := coreMCPCallTool(t, browserMCPURL(f), token, "browser_action", map[string]any{
		"grant_id": grantID, "tab_id": tabID, "kind": "click", "x": 10, "y": 20, "wait_ms": 5001,
	})
	if !tooLong.IsError {
		t.Fatalf("expected wait_ms=5001 rejected, got %+v", tooLong)
	}
}

func TestBrowserUploadFileLargeStreamingAndSecurityBoundaries(t *testing.T) {
	const limit int64 = 4 << 20
	f, host, profileID, grantID, scratchDir, turn, token := newBrowserMaterializeFixture(t, limit)

	// Open a tab on the grant.
	opened := coreMCPCallTool(t, browserMCPURL(f), token, "browser_tab_open", map[string]any{
		"grant_id": grantID, "url": "https://example.test/upload",
	})
	if opened.IsError {
		t.Fatalf("open tab: %+v", opened)
	}
	var openedBody struct {
		Tab struct{ ID string } `json:"tab"`
	}
	if err := json.Unmarshal([]byte(opened.Text), &openedBody); err != nil {
		t.Fatal(err)
	}
	tabID := openedBody.Tab.ID

	ws, err := f.store.Workspace(context.Background(), f.task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	workDir := f.task.TaskWorkspacePath
	if workDir == "" {
		workDir = ws.RootPath
	}

	// 1. Stream >2 MiB workspace file + own-scratch file (including exact absolute scratch path) via MCP.
	const bigSize = 3<<20 + 257
	bigPayload := bytes.Repeat([]byte("large-upload-payload-0123456789!"), bigSize/32+1)[:bigSize]
	if err := os.MkdirAll(filepath.Join(workDir, "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "artifacts", "report.zip"), bigPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	scratchFile := filepath.Join(scratchDir, "notes.txt")
	if err := os.WriteFile(scratchFile, []byte("scratch-secret-note"), 0o600); err != nil {
		t.Fatal(err)
	}

	upCall := coreMCPCallTool(t, browserMCPURL(f), token, "browser_upload_file", map[string]any{
		"grant_id": grantID,
		"tab_id":   tabID,
		"ref":      "e1-4",
		"paths":    []string{"artifacts/report.zip", scratchFile},
	})
	if upCall.Status != http.StatusOK || upCall.IsError {
		t.Fatalf("browser_upload_file failed: %+v", upCall)
	}
	if strings.Contains(upCall.Text, workDir) || strings.Contains(upCall.Text, scratchDir) || strings.Contains(upCall.Text, "scratch-secret-note") {
		t.Fatalf("response leaked private path or content: %s", upCall.Text)
	}
	var upResult struct {
		OK     bool                     `json:"ok"`
		Upload browser.HostUploadResult `json:"upload"`
	}
	if err := json.Unmarshal([]byte(upCall.Text), &upResult); err != nil {
		t.Fatal(err)
	}
	if !upResult.OK || upResult.Upload.FileCount != 2 || upResult.Upload.TotalBytes != int64(bigSize+len("scratch-secret-note")) {
		t.Fatalf("unexpected upload result: %+v", upResult)
	}
	if len(host.StreamUploadCalls) != 1 || len(host.StreamUploadCalls[0].Files) != 2 ||
		host.StreamUploadCalls[0].Files[0].Filename != "report.zip" ||
		!bytes.Equal(host.StreamUploadCalls[0].Files[0].Data, bigPayload) ||
		host.StreamUploadCalls[0].Files[1].Filename != "notes.txt" ||
		string(host.StreamUploadCalls[0].Files[1].Data) != "scratch-secret-note" {
		t.Fatalf("host received wrong streamed files")
	}

	// Verify audit row records grant_id, file_count, total_bytes, result and no private paths or content.
	dbPath := filepath.Join(f.store.DataDir(), "aha2.db")
	auditDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer auditDB.Close()
	var auditRaw string
	if err := auditDB.QueryRow(
		`SELECT data_json FROM audit_events WHERE action='agent.browser_upload_file' AND resource_id=? ORDER BY sequence DESC LIMIT 1`,
		grantID,
	).Scan(&auditRaw); err != nil {
		t.Fatalf("missing upload_file audit: %v", err)
	}
	var audit map[string]any
	if err := json.Unmarshal([]byte(auditRaw), &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit) != 4 || audit["grant_id"] != grantID || audit["file_count"] != float64(2) ||
		audit["total_bytes"] != float64(bigSize+len("scratch-secret-note")) || audit["result"] != "ok" {
		t.Fatalf("unexpected audit data: %s", auditRaw)
	}
	if strings.Contains(auditRaw, workDir) || strings.Contains(auditRaw, "scratch-secret-note") {
		t.Fatalf("audit leaked private path or content: %s", auditRaw)
	}

	// 2. Reject path traversal, backslashes, .git, cross-agent scratch, cross-task scratch, and symlinks.
	siblingScratch := ensureTaskAgentScratch(t, f, f.task, "sub-other")
	if err := os.WriteFile(filepath.Join(siblingScratch, "secret.txt"), []byte("sibling"), 0o600); err != nil {
		t.Fatal(err)
	}
	for label, badPath := range map[string]string{
		"parent traversal": "../outside.txt",
		"backslash":        `artifacts\report.zip`,
		"git metadata":     ".git/config",
		"sibling scratch":  ".aha2-context/" + f.task.ID + "/scratch/sub-other/secret.txt",
		"sibling abs":      filepath.Join(siblingScratch, "secret.txt"),
		"other task":       ".aha2-context/task_other/scratch/main/secret.txt",
		"etc passwd":       "/etc/passwd",
	} {
		bad := coreMCPCallTool(t, browserMCPURL(f), token, "browser_upload_file", map[string]any{
			"grant_id": grantID, "tab_id": tabID, "ref": "e1-4", "paths": []string{badPath},
		})
		if !bad.IsError || !strings.HasPrefix(bad.Text, "browser_upload_path_invalid:") {
			t.Fatalf("%s (%q) => %+v, want browser_upload_path_invalid", label, badPath, bad)
		}
	}

	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "outside.txt")
		if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(workDir, "link.txt")); err != nil {
			t.Fatal(err)
		}
		sym := coreMCPCallTool(t, browserMCPURL(f), token, "browser_upload_file", map[string]any{
			"grant_id": grantID, "tab_id": tabID, "ref": "e1-4", "paths": []string{"link.txt"},
		})
		if !sym.IsError || !strings.HasPrefix(sym.Text, "browser_upload_file_unavailable:") {
			t.Fatalf("symlink upload => %+v, want browser_upload_file_unavailable", sym)
		}
	}

	// 3. Oversize file (> limit) returns browser_upload_too_large.
	if err := os.WriteFile(filepath.Join(workDir, "too-big.bin"), bytes.Repeat([]byte("z"), int(limit+16)), 0o600); err != nil {
		t.Fatal(err)
	}
	over := coreMCPCallTool(t, browserMCPURL(f), token, "browser_upload_file", map[string]any{
		"grant_id": grantID, "tab_id": tabID, "ref": "e1-4", "paths": []string{"too-big.bin"},
	})
	if !over.IsError || !strings.HasPrefix(over.Text, "browser_upload_too_large:") {
		t.Fatalf("oversize upload => %+v, want browser_upload_too_large", over)
	}

	// 4. Schema rejects extra unknown fields.
	extra := coreMCPCallTool(t, browserMCPURL(f), token, "browser_upload_file", map[string]any{
		"grant_id": grantID, "tab_id": tabID, "ref": "e1-4", "paths": []string{"artifacts/report.zip"}, "host_path": "/etc/passwd",
	})
	if !extra.IsError {
		t.Fatalf("extra field accepted: %+v", extra)
	}

	// 5. Grant missing files capability is rejected.
	noFilesGrant := seededBrowserGrant(t, f.store, f.task, "grant-up-nofiles", "active")
	noFiles := coreMCPCallTool(t, browserMCPURL(f), token, "browser_upload_file", map[string]any{
		"grant_id": noFilesGrant, "tab_id": tabID, "ref": "e1-4", "paths": []string{"artifacts/report.zip"},
	})
	if !noFiles.IsError || !strings.HasPrefix(noFiles.Text, "browser_capability_denied:") {
		t.Fatalf("missing files cap => %+v", noFiles)
	}

	// 6. Non-Main collaborator cannot see or call browser_upload_file.
	retireCoreTurn(t, f.store, turn)
	now := time.Now().UTC()
	if _, err := f.store.UpsertTaskAgent(context.Background(), domain.TaskAgent{
		TaskID: f.task.ID, AgentID: "sub-upload", Role: "sub", Status: "idle", Title: "Sub",
		RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, InheritMain: true,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	subTurn := createCoreTurn(t, f.store, f.task, "sub-upload", "batch-sub-up")
	subToken, err := f.agents.Issue(f.task.ID, "sub-upload", subTurn.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, subNames, _ := coreMCPToolsList(t, browserMCPURL(f), subToken)
	if slices.Contains(subNames, "browser_upload_file") {
		t.Fatalf("sub-agent must not see browser_upload_file: %v", subNames)
	}
	subResp := agentRequest(t, browserMCPURL(f), http.MethodPost, subToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "browser_upload_file",
			"arguments": map[string]any{"grant_id": grantID, "tab_id": tabID, "ref": "e1-4", "paths": []string{"artifacts/report.zip"}},
		},
	})
	if subResp.StatusCode != http.StatusForbidden {
		t.Fatalf("sub-agent upload_file status=%d body=%s", subResp.StatusCode, readBody(t, subResp))
	}
	subResp.Body.Close()

	// 7. Channel-hosted Turn is rejected on both MCP and direct HTTP.
	retireCoreTurn(t, f.store, subTurn)
	hostedTurn, hostedToken := browserMCPToken(t, f, f.task, "batch-hosted-up")
	seedKnowledgeMCPInbox(t, filepath.Join(f.store.DataDir(), "aha2.db"), f.task, hostedTurn, "channel:conversation_host")
	hostedMCP := agentRequest(t, browserMCPURL(f), http.MethodPost, hostedToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "browser_upload_file",
			"arguments": map[string]any{"grant_id": grantID, "tab_id": tabID, "ref": "e1-4", "paths": []string{"artifacts/report.zip"}},
		},
	})
	if hostedMCP.StatusCode != http.StatusForbidden {
		t.Fatalf("channel-hosted MCP status=%d body=%s", hostedMCP.StatusCode, readBody(t, hostedMCP))
	}
	hostedMCP.Body.Close()

	hostedHTTP := agentRequest(t, f.server.URL+"/api/v1/agent/browser/grants/"+grantID+"/tabs/"+tabID+"/upload-file", http.MethodPost, hostedToken, map[string]any{
		"ref": "e1-4", "paths": []string{"artifacts/report.zip"},
	})
	if hostedHTTP.StatusCode != http.StatusForbidden {
		t.Fatalf("channel-hosted HTTP status=%d body=%s", hostedHTTP.StatusCode, readBody(t, hostedHTTP))
	}
	hostedHTTP.Body.Close()
	_ = profileID
}
