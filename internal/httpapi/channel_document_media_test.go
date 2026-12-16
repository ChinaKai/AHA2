package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/cmd/aha/assembly"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/channel"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type documentMediaMCPFixture struct {
	*coreMCPHarness
	task              domain.Task
	turn              domain.Turn
	endpoint          domain.ChannelEndpoint
	instance          domain.ChannelInstance
	token, channelURL string
	coreURL           string
}

func newDocumentMediaMCPFixture(t *testing.T) documentMediaMCPFixture {
	t.Helper()
	return newDocumentMCPFixture(t, assembly.NewService)
}

func newDocumentMCPFixture(t *testing.T, newService func(*store.Store, *secrets.FileStore, app.Executor) *app.Service) documentMediaMCPFixture {
	t.Helper()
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
	endpoint := domain.ChannelEndpoint{
		ID: "document-group-endpoint", InstanceID: instance.ID, Kind: domain.ChannelEndpointGroupDigitalHuman,
		Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	files, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, setup := range []func() error{
		func() error {
			return files.PutMany(map[string]string{"fixture-ref": "fixture-secret", "alt-ref": "alternate-fixture"})
		},
		func() error { return h.database.CreateOwner(h.ctx, owner) },
		func() error {
			return h.database.UpsertChannelPlugin(h.ctx, domain.ChannelPlugin{
				ID: "feishu", ProviderKey: "feishu", DisplayName: "Feishu", ManifestVersion: 1, PackageVersion: "1",
				ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed", ExecutablePath: "mock",
				Enabled: true, DiscoveredAt: now, UpdatedAt: now,
			})
		},
		func() error {
			return h.database.CreateChannelInstance(h.ctx, instance, []domain.ChannelEndpoint{endpoint})
		},
	} {
		if err := setup(); err != nil {
			t.Fatal(err)
		}
	}
	service := newService(h.database, files, app.StubExecutor{})
	channels := channel.New(channel.Config{Store: h.database, App: service, Secrets: files, DataDir: t.TempDir()})
	server := httptest.NewServer(New(Config{
		Store: h.database, App: service, AgentCapabilities: h.caps, Channels: channels,
	}).Handler())
	t.Cleanup(server.Close)
	setCoreSnapshotPermissions(t, h.dbPath, task.RuntimeConfigSnapshotID, `{"filesystem":"workspace-write","approval":"never"}`)
	return documentMediaMCPFixture{
		coreMCPHarness: h, task: task, turn: turn, endpoint: endpoint, instance: instance, token: h.issue(task.ID, turn.AgentID, turn.ID),
		channelURL: server.URL + "/api/v1/agent/channel/mcp",
		coreURL:    server.URL + "/api/v1/agent/core/mcp",
	}
}

func (f documentMediaMCPFixture) call(t *testing.T, args map[string]any) coreMCPToolCall {
	t.Helper()
	return coreMCPCallTool(t, f.channelURL, f.token, app.ChannelDocumentMediaToolName, args)
}

func (f documentMediaMCPFixture) read(t *testing.T, args map[string]any) app.ChannelDocumentMedia {
	t.Helper()
	response := f.call(t, args)
	var out app.ChannelDocumentMedia
	if response.IsError || json.Unmarshal([]byte(response.Text), &out) != nil || strings.Contains(response.Text, "fixture-asset") {
		t.Fatalf("media call returned unexpected response: %#v", response)
	}
	return out
}

func TestChannelDocumentMediaMCPAttachmentFlow(t *testing.T) {
	h := newDocumentMediaMCPFixture(t)
	task := h.task
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, req *http.Request) {
		serveDocumentMediaFixture(t, w, req)
	})
	setCoreSnapshotPermissions(t, h.dbPath, task.RuntimeConfigSnapshotID, `{"filesystem":"read-only","approval":"never"}`)
	args := map[string]any{"url": "https://team.larksuite.com/docx/fixture-doc"}
	call := func() app.ChannelDocumentMedia {
		t.Helper()
		return h.read(t, args)
	}
	list := call()
	if len(list.Items) != 3 || list.Items[0].Name != "result.txt" || list.Items[1].Name != "result.txt" || list.Items[0].AttachmentID != "" {
		t.Fatalf("list result = %#v", list)
	}
	args["block_ids"] = []string{"one", "missing", "denied", "two"}
	blocked := h.call(t, args)
	if !blocked.IsError || blocked.Text != app.ErrAgentReadOnly.Error() {
		t.Fatalf("read-only Task download = %#v", blocked)
	}
	setCoreSnapshotPermissions(t, h.dbPath, task.RuntimeConfigSnapshotID, `{"filesystem":"workspace-write","approval":"never"}`)
	args["media_token"] = "fixture-asset-one"
	blocked = h.call(t, args)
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
	bound := coreMCPCallTool(t, h.coreURL, h.token, "attachment_bind", map[string]any{"attachment_ids": ids})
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
		audits[0].Data["channel_instance_id"] != h.instance.ID || audits[0].Data["provider"] != "feishu" {
		t.Fatalf("unexpected media audit: %#v, %v", audits, err)
	}
}

func TestChannelDocumentMediaMCPSelectionValidation(t *testing.T) {
	h := newDocumentMediaMCPFixture(t)
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid block selection reached the document or media API")
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, test := range []struct {
		name string
		ids  []string
	}{
		{"duplicate", []string{"one", "one"}},
		{"six unique blocks", []string{"one", "two", "three", "four", "five", "six"}},
		{"invalid path", []string{"../one"}},
		{"empty ID", []string{""}},
		{"overlong ID", []string{strings.Repeat("a", 257)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			call := h.call(t, map[string]any{"kind": "docx", "token": "fixture-doc", "block_ids": test.ids})
			if !call.IsError || !strings.HasPrefix(call.Text, "channel_doc_media_invalid_arguments:") {
				t.Fatalf("invalid block selection = %#v", call)
			}
		})
	}
}

func TestChannelDocumentMediaMCPBatchBudget(t *testing.T) {
	h := newDocumentMediaMCPFixture(t)
	const mib = 1 << 20
	ids := []string{"largest", "large", "too-big-for-remainder", "fits-remainder", "after-budget"}
	sizes := []int{20 * mib, 19 * mib, 2 * mib, mib, mib}
	var afterBudgetRequests atomic.Int32
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/open-apis/docx/v1/documents/fixture-doc/blocks" {
			writeMediaFixtureBlocks(w, ids)
			return
		}
		for i, id := range ids {
			if req.URL.Path == "/open-apis/drive/v1/medias/fixture-asset-"+id+"/download" {
				if id == "after-budget" {
					afterBudgetRequests.Add(1)
				}
				w.Header().Set("Content-Length", strconv.Itoa(sizes[i]))
				_, _ = io.WriteString(w, strings.Repeat("x", sizes[i]))
				return
			}
		}
		t.Errorf("unexpected mock endpoint %q", req.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})

	args := map[string]any{"kind": "docx", "token": "fixture-doc", "block_ids": ids}
	items := h.read(t, args).Items
	if len(items) != len(ids) {
		t.Fatalf("got %d items for five valid block IDs", len(items))
	}
	var kept int64
	for i, item := range items {
		if item.BlockID != ids[i] {
			t.Fatalf("item %d has unexpected ID %s", i, item.BlockID)
		}
		switch item.BlockID {
		case "too-big-for-remainder", "after-budget":
			if item.AttachmentID != "" || item.ErrorCode != "channel_doc_media_too_large" {
				t.Fatalf("batch overflow = %#v", item)
			}
		default:
			if item.AttachmentID == "" || item.ErrorCode != "" || item.Size != int64(sizes[i]) {
				t.Fatalf("batch success = %#v", item)
			}
			kept += item.Size
		}
	}
	if kept != 40*mib || afterBudgetRequests.Load() != 0 {
		t.Fatalf("saved %d bytes, requests after exhaustion = %d", kept, afterBudgetRequests.Load())
	}
	drafts, err := h.database.ListTaskAttachmentsIncludingDrafts(h.ctx, h.task.ID)
	if err != nil || len(drafts) != 3 {
		t.Fatalf("partial batch persisted %d draft attachments, err = %v", len(drafts), err)
	}
	args["block_ids"] = []string{"too-big-for-remainder", "after-budget"}
	retry := h.read(t, args).Items
	if len(retry) != 2 || retry[0].AttachmentID == "" || retry[0].Size != 2*mib ||
		retry[1].AttachmentID == "" || retry[1].Size != mib || afterBudgetRequests.Load() != 1 {
		t.Fatalf("retry in a fresh batch = %#v", retry)
	}
}

func TestChannelDocumentMediaMCPAttachmentIdentity(t *testing.T) {
	h := newDocumentMediaMCPFixture(t)
	alternate := h.instance
	alternate.ID, alternate.AppID = "media-instance-alternate", "fixture-alt-app"
	alternate.Name = "Alternate media"
	alternate.CredentialRef = "alt-ref"
	alternate.Config = map[string]any{"tenant_brand": " LArK "}
	if err := h.database.CreateChannelInstance(h.ctx, alternate, nil); err != nil {
		t.Fatal(err)
	}
	var useAlternate atomic.Bool
	mockDocumentMediaOrigin(t, func(w http.ResponseWriter, req *http.Request) {
		want := "Bearer fixture-app-access"
		if useAlternate.Load() {
			want = "Bearer fixture-alt-app-access"
		}
		if req.Header.Get("Authorization") != want {
			t.Error("list or download used the wrong instance")
		}
		switch req.URL.Path {
		case "/open-apis/wiki/v2/spaces/get_node":
			if req.URL.Query().Get("token") != "fixture-wiki" {
				t.Error("unexpected mock wiki node")
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"code":0,"data":{"node":{"obj_type":"docx","obj_token":"fixture-doc"}}}`)
		case "/open-apis/docx/v1/documents/fixture-doc/blocks", "/open-apis/docx/v1/documents/fixture-other-doc/blocks":
			writeMediaFixtureBlocks(w, []string{"same"})
		case "/open-apis/drive/v1/medias/fixture-asset-same/download":
			fmt.Fprint(w, "same contents")
		default:
			t.Errorf("unexpected mock endpoint %q", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	seen := make(map[string]bool)
	var primaryAttachmentID string
	for _, pair := range []struct{ instance, doc string }{
		{h.instance.ID, "fixture-doc"},
		{h.instance.ID, "fixture-other-doc"},
		{alternate.ID, "fixture-doc"},
	} {
		useAlternate.Store(pair.instance == alternate.ID)
		args := map[string]any{"kind": "docx", "token": pair.doc, "channel_instance_id": pair.instance, "block_ids": []string{"same"}}
		first := h.read(t, args).Items
		if len(first) != 1 || first[0].AttachmentID == "" || seen[first[0].AttachmentID] {
			t.Fatalf("instance %s document %s did not get its own attachment: %#v", pair.instance, pair.doc, first)
		}
		seen[first[0].AttachmentID] = true
		if pair.instance == h.instance.ID && pair.doc == "fixture-doc" {
			primaryAttachmentID = first[0].AttachmentID
		}
		retry := h.read(t, args).Items
		if len(retry) != 1 || retry[0].AttachmentID != first[0].AttachmentID {
			t.Fatalf("same source did not reuse its attachment: first=%#v retry=%#v", first, retry)
		}
	}
	useAlternate.Store(false)
	alias := h.read(t, map[string]any{
		"kind": "wiki", "token": "fixture-wiki", "channel_instance_id": h.instance.ID, "block_ids": []string{"same"},
	}).Items
	if len(alias) != 1 || alias[0].AttachmentID != primaryAttachmentID {
		t.Fatalf("wiki alias did not reuse the resolved docx attachment: %#v", alias)
	}
	drafts, err := h.database.ListTaskAttachmentsIncludingDrafts(h.ctx, h.task.ID)
	if err != nil || len(drafts) != 3 {
		t.Fatalf("stored %d drafts for three source identities, err = %v", len(drafts), err)
	}
}

func writeMediaFixtureBlocks(w http.ResponseWriter, ids []string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"code":0,"data":{"items":[`)
	for i, id := range ids {
		if i != 0 {
			fmt.Fprint(w, ",")
		}
		fmt.Fprintf(w, `{"block_type":23,"block_id":%q,"file":{"token":%q,"name":"result.txt"}}`, id, "fixture-asset-"+id)
	}
	fmt.Fprint(w, `]}}`)
}

type mediaFixtureTransport func(*http.Request) (*http.Response, error)

func (f mediaFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func mockDocumentMediaOrigin(t *testing.T, serve http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			var body map[string]string
			err := json.NewDecoder(req.Body).Decode(&body)
			appID := body["app_id"]
			want, known := map[string]string{"fixture-app": "fixture-secret", "fixture-alt-app": "alternate-fixture"}[appID]
			if err != nil || !known || body["app_secret"] != want {
				t.Error("wrong instance credentials for token exchange")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"code":0,"tenant_access_token":%q,"expire":7200}`, appID+"-access")
			return
		}
		if auth := req.Header.Get("Authorization"); auth != "Bearer fixture-app-access" && auth != "Bearer fixture-alt-app-access" {
			t.Error("wrong instance identity for document media")
		}
		serve(w, req)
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

func serveDocumentMediaFixture(t *testing.T, w http.ResponseWriter, req *http.Request) {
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
}
