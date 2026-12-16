package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

type documentFixtureSecrets struct {
	SecretResolver
	reads []string
	value string
}

func (s *documentFixtureSecrets) Get(ref string) (string, bool) {
	s.reads = append(s.reads, ref)
	return s.value, s.value != ""
}

type documentFixtureReader struct {
	DocumentProvider
	DocumentTarget
	document ChannelDocument
}

func (r documentFixtureReader) ParseLink(string, string, string) (DocumentTarget, bool) {
	return r, true
}

func (r documentFixtureReader) Read(context.Context, domain.ChannelInstance, string) (ChannelDocument, error) {
	return r.document, nil
}

func TestChannelDocumentInstanceSelection(t *testing.T) {
	ctx, db, service, task, _ := newStreamCompatFixture(t)
	now := time.Now().UTC()
	owner := domain.Owner{ID: "document-owner", Username: "document-owner", CreatedAt: now}
	foreign := domain.Owner{ID: "foreign-owner", Username: "foreign-owner", CreatedAt: now.Add(time.Second)}
	for _, item := range []domain.Owner{owner, foreign} {
		if err := db.CreateOwner(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	for _, provider := range []string{"feishu", "other"} {
		if err := db.UpsertChannelPlugin(ctx, domain.ChannelPlugin{
			ID: provider, ProviderKey: provider, DisplayName: provider, ManifestVersion: 1,
			PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed",
			ExecutablePath: "mock", Enabled: true, DiscoveredAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	addInstance := func(id, provider, ownerID, status string) {
		t.Helper()
		if err := db.CreateChannelInstance(ctx, domain.ChannelInstance{
			ID: id, PluginID: provider, OwnerID: ownerID, RuntimeDeviceID: "device", Name: id,
			Status: status, Revision: 1, HostProjectID: task.ProjectID, HostWorkspaceID: task.WorkspaceID,
			AppID: "fake-app-id", CredentialConfigured: true, CredentialRef: id + "-ref", CreatedAt: now, UpdatedAt: now,
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	addInstance("other-ready", "other", owner.ID, "ready")
	addInstance("foreign-feishu", "feishu", foreign.ID, "ready")
	addInstance("stopped-feishu", "feishu", owner.ID, "disabled")
	secrets := &documentFixtureSecrets{}
	service.secrets = secrets
	service.SetChannelDocuments(documentFixtureReader{})

	const link = "https://example.feishu.cn/wiki/mock-document"
	call := AgentCallContext{Task: task, Turn: domain.Turn{TaskID: task.ID, AgentID: "main"}}
	check := func(boundID, explicitID, wantError string, wantRefs ...string) {
		t.Helper()
		secrets.reads = nil
		raw, err := json.Marshal(channelDocumentInput{URL: link, InstanceID: explicitID})
		if err != nil {
			t.Fatal(err)
		}
		if boundID == "" && explicitID == "" {
			_, err = service.AgentReadChannelDocument(ctx, call, raw)
		} else {
			_, err = service.readChannelDocument(ctx, task.ID, channelDocumentAccess{boundID: boundID, crossInstance: true}, raw)
		}
		if err == nil || !strings.HasPrefix(err.Error(), wantError+":") || !slices.Equal(secrets.reads, wantRefs) {
			t.Fatalf("bound=%q explicit=%q: error=%v credential refs=%v, want %s %v", boundID, explicitID, err, secrets.reads, wantError, wantRefs)
		}
		if wantError == "channel_doc_instance_ambiguous" && !strings.Contains(err.Error(), "feishu-a, feishu-b") {
			t.Fatalf("did not list sorted candidates: %v", err)
		}
	}
	check("", "", "channel_doc_instance_unavailable")
	addInstance("feishu-b", "feishu", owner.ID, "ready")
	check("", "", "channel_doc_instance_unavailable", "feishu-b-ref")
	t.Run("unbound Main reads unique instance", func(t *testing.T) {
		wantDoc := ChannelDocument{Type: "wiki", Title: "Fixture", Text: "模拟正文", Characters: 4}
		service.SetChannelDocuments(documentFixtureReader{document: wantDoc})
		t.Cleanup(func() {
			service.SetChannelDocuments(documentFixtureReader{})
			secrets.value = ""
		})
		secrets.reads, secrets.value = nil, "fixture"
		doc, err := service.AgentReadChannelDocument(ctx, call, json.RawMessage(`{"url":"`+link+`"}`))
		if err != nil || doc != wantDoc || !slices.Equal(secrets.reads, []string{"feishu-b-ref"}) {
			t.Fatalf("unbound Main read: doc=%#v refs=%v err=%v", doc, secrets.reads, err)
		}
	})
	addInstance("feishu-a", "feishu", owner.ID, "ready")
	check("", "", "channel_doc_instance_ambiguous")
	check("feishu-b", "", "channel_doc_instance_unavailable", "feishu-b-ref")
	check("feishu-b", "feishu-a", "channel_doc_instance_unavailable", "feishu-a-ref")
	check("feishu-b", "unknown", "channel_doc_instance_unavailable")
	check("feishu-b", "foreign-feishu", "channel_doc_instance_unavailable")
	check("stopped-feishu", "", "channel_doc_instance_unavailable")
	check("other-ready", "", "channel_doc_unsupported_provider")
	check("feishu-b", "other-ready", "channel_doc_unsupported_provider")

	audits, err := db.BrowserAuditEvents(context.Background(), "channel_doc_read", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 11 || audits[0].ResourceID != task.ID || len(audits[0].Data) != 3 ||
		audits[0].Data["channel_instance_id"] != "other-ready" || audits[0].Data["provider"] != "other" ||
		audits[0].Data["result_code"] != "channel_doc_unsupported_provider" {
		t.Fatalf("unexpected channel document audit: %#v", audits)
	}
}

func TestChannelDocumentRuntimeInjection(t *testing.T) {
	for _, endpointKind := range []string{domain.ChannelEndpointGroupDigitalHuman, domain.ChannelEndpointAssistantDM} {
		t.Run(endpointKind, func(t *testing.T) {
			ctx, db, service, task, _ := newStreamCompatFixture(t)
			now := time.Now().UTC()
			owner := domain.Owner{ID: "channel-owner", Username: "channel-owner", CreatedAt: now}
			if err := db.CreateOwner(ctx, owner); err != nil {
				t.Fatal(err)
			}
			plugin := domain.ChannelPlugin{ID: "plugin", ProviderKey: "feishu", DisplayName: "Feishu",
				ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, InstallState: "installed",
				Enabled: true, DiscoveredAt: now, UpdatedAt: now}
			if err := db.UpsertChannelPlugin(ctx, plugin); err != nil {
				t.Fatal(err)
			}
			instance := domain.ChannelInstance{ID: "channel", PluginID: plugin.ID, OwnerID: owner.ID,
				RuntimeDeviceID: "device", Name: "Channel", Status: "ready", HostProjectID: task.ProjectID,
				HostWorkspaceID: task.WorkspaceID, CreatedAt: now, UpdatedAt: now}
			endpoint := domain.ChannelEndpoint{ID: "endpoint", InstanceID: instance.ID, Kind: endpointKind,
				Enabled: true, CreatedAt: now, UpdatedAt: now}
			if err := db.CreateChannelInstance(ctx, instance, []domain.ChannelEndpoint{endpoint}); err != nil {
				t.Fatal(err)
			}
			conversation := domain.ChannelConversation{ID: "conversation", InstanceID: instance.ID, EndpointID: endpoint.ID,
				ScopeKeyVersion: 1, ScopeKey: "test", Status: "active", HostTaskID: task.ID, CreatedAt: now, UpdatedAt: now}
			if err := db.CreateChannelConversation(ctx, conversation, domain.ChannelSession{ID: "session",
				ConversationID: conversation.ID, Generation: 1, Mode: "task_route", Status: "active", StartedAt: now}); err != nil {
				t.Fatal(err)
			}
			bound := false
			check := func(agentID, batchID string, wantServer, wantTool bool) {
				t.Helper()
				servers, allowed := service.mcpRuntimeForTurn(ctx, task, agentID, "http://127.0.0.1:8766", batchID)
				tool := "mcp__" + channelMCPName + "__" + ChannelDocumentToolName
				mediaTool := "mcp__" + channelMCPName + "__" + ChannelDocumentMediaToolName
				writeTool := "mcp__" + channelMCPName + "__" + ChannelDocumentWriteToolName
				if hasMCPServer(servers, channelMCPName) != wantServer || slices.Contains(allowed, tool) != wantTool ||
					slices.Contains(allowed, mediaTool) != wantTool || slices.Contains(allowed, writeTool) != wantTool {
					t.Fatalf("agent=%s batch=%q channel server/tool mismatch: allowed=%v", agentID, batchID, allowed)
				}
				t.Logf("agent=%s bound=%t channel_input=%t channel_server=%t tools=%v", agentID, bound, batchID != "", wantServer, allowed)
			}
			check("main", "", true, true)
			check("sub-001", "", false, false)
			route, err := db.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, task.ID, now)
			if err != nil {
				t.Fatal(err)
			}
			bound = true
			check("main", "", true, true)
			check("sub-001", "", true, false)

			const batchID = "batch-channel-document"
			raw, err := sql.Open("sqlite", filepath.Join(db.DataDir(), "aha2.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			stamp := now.Format(time.RFC3339Nano)
			if _, err := raw.ExecContext(ctx, `
				INSERT INTO agent_inbox(id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,
					message_id,content,payload_json,status,batch_id,created_at,claimed_at,processed_at)
				VALUES(?,?,'round-channel-document','main','channel','channel_message','','','fixture',?,'claimed',?,?,?,'')`,
				domain.NewID("inbox"), task.ID,
				`{"channel_context":{"instance_id":"channel","conversation_id":"conversation","route":{"mode":"task_route","route_id":"`+route.ID+`"}}}`,
				batchID, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			check("main", batchID, true, true)
			if err := db.ExitOwnerChannelTaskRoute(ctx, route.ID, task.ID, now); err != nil {
				t.Fatal(err)
			}
			bound = false
			check("main", batchID, false, false)
			check("main", "", true, true)
		})
	}
}

func TestChannelDocumentUploadLimits(t *testing.T) {
	const limit = 20 << 20
	content := make([]byte, limit+1)
	for _, size := range []int{0, 1, limit, limit + 1} {
		got, err := readChannelDocUpload(bytes.NewReader(content[:size]))
		if size == 0 || size > limit {
			if err == nil || err.Error() != "channel_doc_attachment_too_large: 附件大小必须为 1 字节至 20 MiB" || len(got) != 0 {
				t.Fatalf("invalid size %d: %d bytes, %v", size, len(got), err)
			}
		} else if err != nil || len(got) != size {
			t.Fatalf("accepted size %d: %d bytes, %v", size, len(got), err)
		}
	}
}
