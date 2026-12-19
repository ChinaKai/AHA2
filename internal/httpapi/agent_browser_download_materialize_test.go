package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/browser"
	"github.com/ChinaKai/AHA2/internal/browser/browsertest"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

type failingStreamReader struct {
	chunk []byte
	sent  bool
	err   error
}

func (r *failingStreamReader) Read(p []byte) (int, error) {
	if !r.sent && len(r.chunk) > 0 {
		r.sent = true
		return copy(p, r.chunk), nil
	}
	return 0, r.err
}

func ensureTaskAgentScratch(t *testing.T, f *browserAPIFixture, task domain.Task, agentID string) string {
	t.Helper()
	ws, err := f.store.Workspace(context.Background(), task.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	workDir := task.TaskWorkspacePath
	if workDir == "" {
		workDir = ws.RootPath
	}
	dir, err := workspace.EnsureScratchDir(context.Background(), ws, workDir, task.ID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newBrowserMaterializeFixture(t *testing.T, limit int64) (*browserAPIFixture, *browsertest.FakeHost, string, string, string, domain.Turn, string) {
	t.Helper()
	ctx := context.Background()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	host := browsertest.New()
	service := browser.NewService(database, host, "local")
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, nil, app.StubExecutor{})
	agents := agentapi.NewCapabilities()
	server := httptest.NewServer(New(Config{
		Store:                  database,
		Auth:                   authService,
		App:                    appService,
		Browser:                service,
		AgentCapabilities:      agents,
		ScratchAttachmentLimit: limit,
	}).Handler())
	t.Cleanup(server.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &browserAPIFixture{
		server:  server,
		client:  &http.Client{Jar: jar},
		store:   database,
		app:     appService,
		host:    host,
		service: service,
		task:    createHardwareAPITask(t, database),
		agents:  agents,
	}
	f.csrf = registerOwner(t, f.client, server.URL)

	res, payload := f.do(t, http.MethodPost, "/api/v1/browser/profiles", map[string]any{"browser_kind": "edge", "name": "Download Profile"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create profile: %d %#v", res.StatusCode, payload)
	}
	profileID := payload["profile"].(map[string]any)["id"].(string)
	res, payload = f.do(t, http.MethodPost, "/api/v1/tasks/"+f.task.ID+"/browser-grants", map[string]any{
		"profile_id":   profileID,
		"capabilities": []string{"open_tab", "navigate", "snapshot", "files"},
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create grant: %d %#v", res.StatusCode, payload)
	}
	grantID := payload["grant"].(map[string]any)["id"].(string)
	scratchDir := ensureTaskAgentScratch(t, f, f.task, "main")
	turn, token := browserMCPToken(t, f, f.task, "batch-download-materialize")
	return f, host, profileID, grantID, scratchDir, turn, token
}

func TestBrowserDownloadMaterializeStreamsOver2MiBViaMCPAndHTTP(t *testing.T) {
	f, host, profileID, grantID, scratchDir, _, token := newBrowserMaterializeFixture(t, workspace.DefaultScratchAttachmentBytes)

	// >2 MiB payload (3 MiB + 4321 bytes) to prove MCP response does not hit the 2 MiB buffer limit.
	const payloadSize = 3<<20 + 4321
	payload := bytes.Repeat([]byte("PK\x03\x04feishu-archive-payload-0123456789"), payloadSize/36+1)[:payloadSize]
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	const downloadID = "download-0123456789abcdef01234567"
	host.DownloadFiles = map[string]browser.HostDownloadFile{
		downloadID: {
			Download: browser.HostDownload{ID: downloadID, Filename: "feishu-export.zip", Size: -1},
			Body:     io.NopCloser(bytes.NewReader(payload)),
		},
	}

	call := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_materialize", map[string]any{
		"grant_id":    grantID,
		"download_id": downloadID,
	})
	if call.Status != http.StatusOK || call.IsError {
		t.Fatalf("MCP materialize failed: %+v", call)
	}
	if strings.Contains(call.Text, "feishu-archive-payload") || strings.Contains(call.Text, profileID) {
		t.Fatalf("MCP response leaked payload or profile: %s", call.Text)
	}
	var rawMap map[string]any
	if err := json.Unmarshal([]byte(call.Text), &rawMap); err != nil {
		t.Fatalf("decode raw json: %v text=%s", err, call.Text)
	}
	if len(rawMap) != 6 {
		t.Fatalf("expected exact 6 sanitized fields, got %#v", rawMap)
	}
	var result struct {
		OK        bool   `json:"ok"`
		Path      string `json:"path"`
		Filename  string `json:"filename"`
		Size      int64  `json:"size"`
		SHA256    string `json:"sha256"`
		MediaType string `json:"media_type"`
	}
	if err := json.Unmarshal([]byte(call.Text), &result); err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(scratchDir, "browser-downloads", downloadID, "feishu-export.zip")
	if !result.OK || result.Path != wantPath || result.Filename != "feishu-export.zip" ||
		result.Size != payloadSize || result.SHA256 != wantSHA || result.MediaType != "application/zip" {
		t.Fatalf("unexpected materialize result: %+v wantPath=%q wantSHA=%q", result, wantPath, wantSHA)
	}
	diskBytes, err := os.ReadFile(result.Path)
	if err != nil || !bytes.Equal(diskBytes, payload) {
		t.Fatalf("materialized file mismatch: len=%d err=%v", len(diskBytes), err)
	}

	// Verify formal audit record contains grant_id, download_id, size, result and no file content or path.
	dbPath := filepath.Join(f.store.DataDir(), "aha2.db")
	auditDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer auditDB.Close()
	var auditRaw string
	if err := auditDB.QueryRow(
		`SELECT data_json FROM audit_events WHERE action='agent.browser_download.materialize' AND resource_id=? ORDER BY sequence DESC LIMIT 1`,
		grantID,
	).Scan(&auditRaw); err != nil {
		t.Fatalf("missing materialize audit: %v", err)
	}
	var audit map[string]any
	if err := json.Unmarshal([]byte(auditRaw), &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit) != 4 || audit["grant_id"] != grantID || audit["download_id"] != downloadID ||
		audit["size"] != float64(payloadSize) || audit["result"] != "ok" {
		t.Fatalf("unexpected audit data: %s", auditRaw)
	}
	if strings.Contains(auditRaw, scratchDir) || strings.Contains(auditRaw, "feishu-archive-payload") {
		t.Fatalf("audit leaked private path or content: %s", auditRaw)
	}

	// Direct HTTP endpoint works and rejects unexpected body fields.
	smallBytes := []byte("hello small file")
	smallSum := sha256.Sum256(smallBytes)
	host.DownloadFiles[downloadID] = browser.HostDownloadFile{
		Download: browser.HostDownload{ID: downloadID, Filename: "note.txt", Size: int64(len(smallBytes))},
		Body:     io.NopCloser(bytes.NewReader(smallBytes)),
	}
	badHTTP := agentRequest(t, f.server.URL+"/api/v1/agent/browser/grants/"+grantID+"/downloads/"+downloadID+"/materialize", http.MethodPost, token, map[string]any{"path": "/tmp/evil"})
	if badHTTP.StatusCode != http.StatusBadRequest {
		t.Fatalf("HTTP extra field status=%d body=%s", badHTTP.StatusCode, readBody(t, badHTTP))
	}
	badHTTP.Body.Close()

	okHTTP := agentRequest(t, f.server.URL+"/api/v1/agent/browser/grants/"+grantID+"/downloads/"+downloadID+"/materialize", http.MethodPost, token, map[string]any{})
	var httpBody map[string]any
	decodeResponse(t, okHTTP, &httpBody)
	if okHTTP.StatusCode != http.StatusOK || httpBody["ok"] != true || httpBody["sha256"] != hex.EncodeToString(smallSum[:]) || httpBody["filename"] != "note.txt" {
		t.Fatalf("HTTP materialize status=%d body=%#v", okHTTP.StatusCode, httpBody)
	}

	// Backward compatibility: browser_download_get still works for small files.
	host.DownloadFiles[downloadID] = browser.HostDownloadFile{
		Download: browser.HostDownload{ID: downloadID, Filename: "note.txt", Size: int64(len(smallBytes))},
		Body:     io.NopCloser(bytes.NewReader(smallBytes)),
	}
	smallGet := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_get", map[string]any{
		"grant_id":    grantID,
		"download_id": downloadID,
	})
	if smallGet.Status != http.StatusOK || smallGet.IsError || !strings.Contains(smallGet.Text, "content_base64") {
		t.Fatalf("browser_download_get regression: %+v", smallGet)
	}
}

func TestBrowserDownloadMaterializeSecurityAndBoundaries(t *testing.T) {
	const limit int64 = 64 << 10
	f, host, profileID, grantID, scratchDir, turn, token := newBrowserMaterializeFixture(t, limit)
	const downloadID = "download-abcdef0123456789abcdef01"

	// 1. Extra argument ("path") rejected by MCP schema before handler runs.
	extra := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_materialize", map[string]any{
		"grant_id":    grantID,
		"download_id": downloadID,
		"path":        "/tmp/escape.bin",
	})
	if !extra.IsError {
		t.Fatalf("MCP accepted extra path field: %+v", extra)
	}

	// 2. Non-existent grant, cross-Task grant, revoked grant, expired grant all rejected.
	otherTask := createHardwareAPITask(t, f.store)
	foreignGrant := seededBrowserGrant(t, f.store, otherTask, "grant-dl-foreign", "active")
	revokedGrant := seededBrowserGrant(t, f.store, f.task, "grant-dl-revoked", "revoked")
	expiredGrant := seededBrowserGrant(t, f.store, f.task, "grant-dl-expired", "expired")
	for label, tc := range map[string]struct {
		grant string
		code  string
	}{
		"missing grant": {"grant-does-not-exist", "browser_grant_not_found"},
		"cross task":    {foreignGrant, "browser_grant_forbidden"},
		"revoked":       {revokedGrant, "browser_grant_revoked"},
		"expired":       {expiredGrant, "browser_grant_expired"},
	} {
		res := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_materialize", map[string]any{
			"grant_id":    tc.grant,
			"download_id": downloadID,
		})
		if !res.IsError || !strings.HasPrefix(res.Text, tc.code+":") {
			t.Fatalf("%s => %+v, want %s", label, res, tc.code)
		}
	}

	// 3. Grant missing "files" capability is rejected with browser_capability_denied.
	noFilesGrant := seededBrowserGrant(t, f.store, f.task, "grant-dl-nofiles", "active")
	noFiles := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_materialize", map[string]any{
		"grant_id":    noFilesGrant,
		"download_id": downloadID,
	})
	if !noFiles.IsError || !strings.HasPrefix(noFiles.Text, "browser_capability_denied:") {
		t.Fatalf("missing files capability => %+v", noFiles)
	}

	// 4. Non-existent download ID returns browser_download_not_found.
	missingDL := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_materialize", map[string]any{
		"grant_id":    grantID,
		"download_id": "download-missing-000000000000",
	})
	if !missingDL.IsError || !strings.HasPrefix(missingDL.Text, "browser_download_not_found:") {
		t.Fatalf("missing download => %+v", missingDL)
	}

	// 5. Malicious filenames sanitized and strictly confined to scratch/<agent-id>/browser-downloads/<download_id>/.
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"../../evil.tgz", "evil.tgz"},
		{`..\..\win\evil.bin`, "evil.bin"},
		{"", "download.bin"},
		{"..hidden.zip", "hidden.zip"},
	} {
		content := []byte("safe-content-" + tc.want)
		host.DownloadFiles = map[string]browser.HostDownloadFile{
			downloadID: {
				Download: browser.HostDownload{ID: downloadID, Filename: tc.raw, Size: int64(len(content))},
				Body:     io.NopCloser(bytes.NewReader(content)),
			},
		}
		res := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_materialize", map[string]any{
			"grant_id":    grantID,
			"download_id": downloadID,
		})
		if res.IsError {
			t.Fatalf("filename %q failed: %+v", tc.raw, res)
		}
		var out struct {
			Path     string `json:"path"`
			Filename string `json:"filename"`
		}
		if err := json.Unmarshal([]byte(res.Text), &out); err != nil {
			t.Fatal(err)
		}
		wantPath := filepath.Join(scratchDir, "browser-downloads", downloadID, tc.want)
		if out.Filename != tc.want || out.Path != wantPath {
			t.Fatalf("filename %q => %+v, want %q at %q", tc.raw, out, tc.want, wantPath)
		}
		if err := os.Remove(out.Path); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.RemoveAll(filepath.Join(scratchDir, "browser-downloads"))

	// 6. Oversize (both metadata > limit and streaming unknown length > limit) returns browser_download_too_large with zero residue.
	for name, file := range map[string]browser.HostDownloadFile{
		"metadata oversize": {
			Download: browser.HostDownload{ID: downloadID, Filename: "huge.zip", Size: limit + 1},
			Body:     io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("a"), int(limit+1)))),
		},
		"streaming oversize": {
			Download: browser.HostDownload{ID: downloadID, Filename: "stream-huge.zip", Size: -1},
			Body:     io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("b"), int(limit+128)))),
		},
	} {
		host.DownloadFiles = map[string]browser.HostDownloadFile{downloadID: file}
		res := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_materialize", map[string]any{
			"grant_id":    grantID,
			"download_id": downloadID,
		})
		if !res.IsError || !strings.HasPrefix(res.Text, "browser_download_too_large:") {
			t.Fatalf("%s => %+v, want browser_download_too_large", name, res)
		}
		entries, err := os.ReadDir(scratchDir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("%s left scratch residue: %v err=%v", name, entries, err)
		}
	}

	// 7. Host mid-stream interruption (io.ErrUnexpectedEOF) and length mismatch return browser_download_transfer_interrupted and clean up.
	for name, file := range map[string]browser.HostDownloadFile{
		"unexpected EOF": {
			Download: browser.HostDownload{ID: downloadID, Filename: "cut.zip", Size: -1},
			Body:     io.NopCloser(&failingStreamReader{chunk: []byte("partial-bytes"), err: io.ErrUnexpectedEOF}),
		},
		"truncated length mismatch": {
			Download: browser.HostDownload{ID: downloadID, Filename: "short.zip", Size: 100},
			Body:     io.NopCloser(bytes.NewReader([]byte("only-10-by"))),
		},
	} {
		host.DownloadFiles = map[string]browser.HostDownloadFile{downloadID: file}
		res := coreMCPCallTool(t, browserMCPURL(f), token, "browser_download_materialize", map[string]any{
			"grant_id":    grantID,
			"download_id": downloadID,
		})
		if !res.IsError || !strings.HasPrefix(res.Text, "browser_download_transfer_interrupted:") {
			t.Fatalf("%s => %+v, want browser_download_transfer_interrupted", name, res)
		}
		entries, err := os.ReadDir(scratchDir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("%s left scratch residue: %v err=%v", name, entries, err)
		}
	}

	// 8. Non-Main collaborator (read-only tier) can discover and call browser_download_materialize into its own scratch.
	retireCoreTurn(t, f.store, turn)
	now := time.Now().UTC()
	if _, err := f.store.UpsertTaskAgent(context.Background(), domain.TaskAgent{
		TaskID: f.task.ID, AgentID: "sub-reader", Role: "sub", Status: "idle", Title: "Reader",
		RuntimeConfigSnapshotID: f.task.RuntimeConfigSnapshotID, InheritMain: true,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	subScratch := ensureTaskAgentScratch(t, f, f.task, "sub-reader")
	subTurn := createCoreTurn(t, f.store, f.task, "sub-reader", "batch-sub-dl")
	subToken, err := f.agents.Issue(f.task.ID, "sub-reader", subTurn.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	host.DownloadFiles = map[string]browser.HostDownloadFile{
		downloadID: {
			Download: browser.HostDownload{ID: downloadID, Filename: "sub.csv", Size: 6},
			Body:     io.NopCloser(bytes.NewReader([]byte("x,y\n1\n"))),
		},
	}
	subCall := coreMCPCallTool(t, browserMCPURL(f), subToken, "browser_download_materialize", map[string]any{
		"grant_id":    grantID,
		"download_id": downloadID,
	})
	if subCall.Status != http.StatusOK || subCall.IsError || !strings.Contains(subCall.Text, subScratch) {
		t.Fatalf("sub-agent read-level materialize failed: %+v", subCall)
	}

	// 9. Channel-hosted Turn is rejected on both MCP and direct HTTP.
	retireCoreTurn(t, f.store, subTurn)
	channelTurn, channelToken := browserMCPToken(t, f, f.task, "batch-channel-dl")
	seedKnowledgeMCPInbox(t, filepath.Join(f.store.DataDir(), "aha2.db"), f.task, channelTurn, "channel:conversation_host")
	host.DownloadFiles = map[string]browser.HostDownloadFile{
		downloadID: {
			Download: browser.HostDownload{ID: downloadID, Filename: "blocked.zip", Size: 4},
			Body:     io.NopCloser(bytes.NewReader([]byte("data"))),
		},
	}
	mcpBlocked := agentRequest(t, browserMCPURL(f), http.MethodPost, channelToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      "browser_download_materialize",
			"arguments": map[string]any{"grant_id": grantID, "download_id": downloadID},
		},
	})
	if mcpBlocked.StatusCode != http.StatusForbidden {
		t.Fatalf("channel-hosted MCP status=%d body=%s", mcpBlocked.StatusCode, readBody(t, mcpBlocked))
	}
	mcpBlocked.Body.Close()

	httpBlocked := agentRequest(t, f.server.URL+"/api/v1/agent/browser/grants/"+grantID+"/downloads/"+downloadID+"/materialize", http.MethodPost, channelToken, map[string]any{})
	if httpBlocked.StatusCode != http.StatusForbidden {
		t.Fatalf("channel-hosted HTTP status=%d body=%s", httpBlocked.StatusCode, readBody(t, httpBlocked))
	}
	httpBlocked.Body.Close()

	// 10. Unsafe symlinked scratch returns browser_download_scratch_unavailable.
	if runtime.GOOS != "windows" {
		retireCoreTurn(t, f.store, channelTurn)
		_, freshToken := browserMCPToken(t, f, f.task, "batch-symlink-dl")
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(scratchDir, "browser-downloads")); err != nil {
			t.Fatal(err)
		}
		host.DownloadFiles = map[string]browser.HostDownloadFile{
			downloadID: {
				Download: browser.HostDownload{ID: downloadID, Filename: "escape.zip", Size: 4},
				Body:     io.NopCloser(bytes.NewReader([]byte("nope"))),
			},
		}
		symRes := coreMCPCallTool(t, browserMCPURL(f), freshToken, "browser_download_materialize", map[string]any{
			"grant_id":    grantID,
			"download_id": downloadID,
		})
		if !symRes.IsError || !strings.HasPrefix(symRes.Text, "browser_download_scratch_unavailable:") {
			t.Fatalf("symlink scratch => %+v, want browser_download_scratch_unavailable", symRes)
		}
		entries, err := os.ReadDir(outside)
		if err != nil || len(entries) != 0 {
			t.Fatalf("symlink target received files: %v err=%v", entries, err)
		}
	}
	_ = profileID
}
