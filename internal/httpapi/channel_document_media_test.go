package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
)

func TestChannelDocumentMediaMCPAttachmentFlow(t *testing.T) {
	h := newCoreMCPHarness(t)
	task := createHardwareAPITask(t, h.database)
	turn := createCoreTurn(t, h.database, task, "main", "batch-document-media")
	seedKnowledgeMCPInbox(t, h.dbPath, task, turn, `raw:{"source":"owner_web"}`)
	now := time.Now().UTC()
	owner := domain.Owner{ID: "document-owner", Username: "document-owner", CreatedAt: now}
	instance := domain.ChannelInstance{
		ID: "media-instance", PluginID: "feishu", OwnerID: owner.ID, RuntimeDeviceID: "device", Name: "Media",
		Status: "ready", HostProjectID: task.ProjectID, HostWorkspaceID: task.WorkspaceID,
		AppID: "fixture-app", CredentialConfigured: true, CredentialRef: "fixture-ref",
		Config: map[string]any{"tenant_brand": "lark"}, CreatedAt: now, UpdatedAt: now,
	}
	files, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, setup := range []func() error{
		func() error { return files.PutMany(map[string]string{"fixture-ref": "fixture-secret"}) },
		func() error { return h.database.CreateOwner(h.ctx, owner) },
		func() error {
			return h.database.UpsertChannelPlugin(h.ctx, domain.ChannelPlugin{
				ID: "feishu", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1, PackageVersion: "1",
				ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", ExecutablePath: "mock",
				Enabled: true, DiscoveredAt: now, UpdatedAt: now,
			})
		},
		func() error { return h.database.CreateChannelInstance(h.ctx, instance, nil) },
	} {
		if err := setup(); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(New(Config{
		Store: h.database, App: app.NewService(h.database, files, app.StubExecutor{}), AgentCapabilities: h.caps,
	}).Handler())
	defer server.Close()
	mockDocumentMediaOrigin(t)
	token := h.issue(task.ID, turn.AgentID, turn.ID)
	channelURL := server.URL + "/api/v1/agent/channel/mcp"
	coreURL := server.URL + "/api/v1/agent/core/mcp"
	setCoreSnapshotPermissions(t, h.dbPath, task.RuntimeConfigSnapshotID, `{"filesystem":"read-only","approval":"never"}`)
	args := map[string]any{"url": "https://team.larksuite.com/docx/fixture-doc"}
	call := func() app.ChannelDocumentMedia {
		t.Helper()
		response := coreMCPCallTool(t, channelURL, token, app.ChannelDocumentMediaToolName, args)
		var out app.ChannelDocumentMedia
		if response.IsError || json.Unmarshal([]byte(response.Text), &out) != nil || strings.Contains(response.Text, "fixture-asset") {
			t.Fatalf("media call returned unexpected response: %#v", response)
		}
		return out
	}
	list := call()
	if len(list.Items) != 3 || list.Items[0].Name != "result.txt" || list.Items[1].Name != "result.txt" || list.Items[0].AttachmentID != "" {
		t.Fatalf("list result = %#v", list)
	}
	args["block_ids"] = []string{"one", "missing", "denied", "two"}
	blocked := coreMCPCallTool(t, channelURL, token, app.ChannelDocumentMediaToolName, args)
	if !blocked.IsError || blocked.Text != app.ErrAgentReadOnly.Error() {
		t.Fatalf("read-only Task download = %#v", blocked)
	}
	setCoreSnapshotPermissions(t, h.dbPath, task.RuntimeConfigSnapshotID, `{"filesystem":"workspace-write","approval":"never"}`)
	args["media_token"] = "fixture-asset-one"
	blocked = coreMCPCallTool(t, channelURL, token, app.ChannelDocumentMediaToolName, args)
	if !blocked.IsError || !strings.HasPrefix(blocked.Text, "channel_doc_media_invalid_arguments") {
		t.Fatalf("raw media token argument was accepted: %#v", blocked)
	}
	delete(args, "media_token")

	result := call()
	if len(result.Items) != 4 || result.Items[1].ErrorCode != "channel_doc_media_not_found" ||
		result.Items[2].ErrorCode != "channel_doc_resource_denied" {
		t.Fatalf("partial download result = %#v", result)
	}
	first, second := result.Items[0], result.Items[3]
	if first.AttachmentID == "" || second.AttachmentID == "" || first.AttachmentID == second.AttachmentID ||
		first.Name != "result.txt" || second.Name != first.Name || first.Size != int64(len("contents")) {
		t.Fatalf("same-name attachments = %#v, %#v", first, second)
	}
	retry := call()
	if retry.Items[0].AttachmentID != first.AttachmentID || retry.Items[3].AttachmentID != second.AttachmentID {
		t.Fatal("retry created different attachment IDs")
	}
	drafts, err := h.database.ListTaskAttachmentsIncludingDrafts(h.ctx, task.ID)
	if err != nil || len(drafts) != 2 || drafts[0].MessageID != "" || drafts[1].MessageID != "" {
		t.Fatalf("unbound attachments = %#v, %v", drafts, err)
	}
	ids := []string{first.AttachmentID, second.AttachmentID}
	bound := coreMCPCallTool(t, coreURL, token, "attachment_bind", map[string]any{"attachment_ids": ids})
	if bound.IsError {
		t.Fatalf("existing attachment bind failed: %#v", bound)
	}
	delivered, err := h.database.ListTaskAttachments(h.ctx, task.ID)
	if err != nil || len(delivered) != 2 || delivered[0].MessageID == "" || delivered[0].MessageID != delivered[1].MessageID {
		t.Fatalf("bound attachments = %#v, %v", delivered, err)
	}
	for _, item := range delivered {
		content, err := h.database.AttachmentContent(item)
		if err != nil || string(content) != "contents" || !slices.Contains(ids, item.ID) {
			t.Fatalf("wrong Task attachment bytes/ID: %q, %v", content, err)
		}
	}
	if afterBind := call().Items[0]; afterBind.AttachmentID != first.AttachmentID || afterBind.MessageID != delivered[0].MessageID {
		t.Fatalf("retry did not report the existing binding: %#v", afterBind)
	}
	audits, err := h.database.BrowserAuditEvents(h.ctx, app.ChannelDocumentMediaToolName, 1)
	if err != nil || len(audits) != 1 || len(audits[0].Data) != 3 ||
		audits[0].Data["result_code"] != "channel_doc_media_partial_failure" ||
		audits[0].Data["channel_instance_id"] != instance.ID || audits[0].Data["provider"] != "feishu" {
		t.Fatalf("unexpected media audit: %#v, %v", audits, err)
	}
}

type mediaFixtureTransport func(*http.Request) (*http.Response, error)

func (f mediaFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func mockDocumentMediaOrigin(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			var body map[string]string
			if json.NewDecoder(req.Body).Decode(&body) != nil || body["app_id"] != "fixture-app" || body["app_secret"] != "fixture-secret" {
				t.Error("wrong instance credentials for token exchange")
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"fixture-access","expire":7200}`)
			return
		}
		if req.Header.Get("Authorization") != "Bearer fixture-access" {
			t.Error("wrong instance identity for document media")
		}
		switch req.URL.Path {
		case "/open-apis/docx/v1/documents/fixture-doc/blocks":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"code":0,"data":{"items":[
				{"block_type":23,"block_id":"one","file":{"token":"fixture-asset-one","name":"../result.txt"}},
				{"block_type":23,"block_id":"two","file":{"token":"fixture-asset-two","name":"result.txt"}},
				{"block_type":23,"block_id":"denied","file":{"token":"fixture-asset-denied","name":"denied.txt"}}
			]}}`)
		case "/open-apis/drive/v1/medias/fixture-asset-one/download", "/open-apis/drive/v1/medias/fixture-asset-two/download":
			fmt.Fprint(w, "contents")
		case "/open-apis/drive/v1/medias/fixture-asset-denied/download":
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Errorf("unexpected mock endpoint %q", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	mockURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport
	http.DefaultTransport = mediaFixtureTransport(func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.Path, "/open-apis/") {
			if req.URL.Host != "open.larksuite.com" || req.URL.Scheme != "https" {
				return nil, fmt.Errorf("unexpected document API origin")
			}
			req = req.Clone(req.Context())
			req.URL.Scheme, req.URL.Host = mockURL.Scheme, mockURL.Host
		}
		return transport.RoundTrip(req)
	})
	t.Cleanup(func() { http.DefaultTransport = transport })
}
