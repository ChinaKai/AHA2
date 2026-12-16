package channel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func installSyntheticPlugin(t *testing.T, pluginsRoot, providerKey, displayName string, mutate func(*Manifest)) {
	t.Helper()
	dir := filepath.Join(pluginsRoot, providerKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	exeName := "aha2-channel-" + providerKey + "-fixture"
	exePath := filepath.Join(dir, exeName)
	payload := []byte("#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(exePath, payload, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	manifest := Manifest{
		ManifestVersion:       1,
		PluginID:              providerKey,
		ProviderKey:           providerKey,
		DisplayName:           displayName,
		PackageVersion:        "1.0.0-test",
		ProtocolVersions:      []string{"channel-runtime/v1"},
		Endpoints:             []string{domain.ChannelEndpointAssistantDM, domain.ChannelEndpointGroupDigitalHuman},
		Executable:            exeName,
		SHA256:                hex.EncodeToString(sum[:]),
		RequestedCapabilities: runtimeScopes(),
	}
	if mutate != nil {
		mutate(&manifest)
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

type providerTestEnv struct {
	ctx           context.Context
	dataDir       string
	pluginsRoot   string
	db            *store.Store
	secrets       *secrets.FileStore
	app           *app.Service
	owner         domain.Owner
	workProject   domain.Project
	workWorkspace domain.Workspace
	now           time.Time
}

func newProviderTestEnv(t *testing.T) *providerTestEnv {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	pluginsRoot := filepath.Join(dataDir, "plugins", "channels")
	if err := os.MkdirAll(pluginsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := channelStoreTemplate.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	secretStore, err := secrets.Open(filepath.Join(dataDir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Minute)
	owner := domain.Owner{ID: "owner-provider-pilot", Username: "owner", PasswordHash: "hash", CreatedAt: now}
	if err := db.CreateOwner(ctx, owner); err != nil {
		t.Fatal(err)
	}
	provider := domain.Provider{ID: "provider-stub", Name: "Stub", AuthStyle: "none", CreatedAt: now, UpdatedAt: now}
	if err := db.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	env := domain.EnvGroup{ID: "env-stub", Name: "Stub", ProviderID: provider.ID, Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	if err := db.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{ID: "model-stub", DisplayName: "Stub", ProviderID: provider.ID, Source: "provider", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	if err := db.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	workProject := domain.Project{
		ID: "project-work-pilot", Name: "Work Pilot", ProjectType: "normal",
		DefaultWorkspaceID: "workspace-work-pilot", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
	}
	if err := db.CreateProject(ctx, workProject); err != nil {
		t.Fatal(err)
	}
	workWorkspace := domain.Workspace{
		ID: "workspace-work-pilot", ProjectID: workProject.ID, Name: "Work Local",
		Locality: "local", Transport: "native", RootPath: dataDir, Platform: "linux", Health: "ready",
		Capabilities: map[string]any{}, CreatedAt: now, UpdatedAt: now, AgentAPIMode: "auto", AgentAPIStatus: "unknown",
	}
	if err := db.CreateWorkspace(ctx, workWorkspace); err != nil {
		t.Fatal(err)
	}
	appService := app.NewService(db, secretStore, app.StubExecutor{})
	t.Cleanup(func() { _ = appService.Shutdown(context.Background()) })
	return &providerTestEnv{
		ctx: ctx, dataDir: dataDir, pluginsRoot: pluginsRoot,
		db: db, secrets: secretStore, app: appService, owner: owner,
		workProject: workProject, workWorkspace: workWorkspace, now: now,
	}
}

func (e *providerTestEnv) newService(cfg Config) *Service {
	if cfg.Store == nil {
		cfg.Store = e.db
	}
	if cfg.App == nil {
		cfg.App = e.app
	}
	if cfg.Secrets == nil {
		cfg.Secrets = e.secrets
	}
	if cfg.DataDir == "" {
		cfg.DataDir = e.dataDir
	}
	if cfg.PluginsRoot == "" {
		cfg.PluginsRoot = e.pluginsRoot
	}
	if cfg.RuntimeDevice == "" {
		cfg.RuntimeDevice = "device-provider-pilot"
	}
	svc := New(cfg)
	svc.now = func() time.Time { return e.now }
	return svc
}

func (e *providerTestEnv) readyInstance(t *testing.T, svc *Service, pluginID, name, appID, ownerExternalID string) (domain.ChannelInstance, RuntimeClaims) {
	t.Helper()
	instance, err := svc.CreateInstance(e.ctx, e.owner.ID, pluginID, name, "create-"+pluginID+"-"+name)
	if err != nil {
		t.Fatalf("CreateInstance(%s): %v", pluginID, err)
	}
	if _, err := e.db.BindChannelOwnerIdentity(e.ctx, domain.ChannelIdentityLink{
		ID: domain.NewID("channel_owner"), InstanceID: instance.ID, OwnerID: e.owner.ID,
		ExternalUserID: ownerExternalID, Role: "owner", DisplayName: "Owner", Status: "active", LinkedAt: e.now,
	}); err != nil {
		t.Fatal(err)
	}
	instance.Status, instance.AppID, instance.UpdatedAt = "ready", appID, e.now
	instance, err = e.db.UpdateChannelInstance(e.ctx, instance, instance.Revision)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := svc.IssueCapability(e.ctx, instance.ID, runtimeScopes(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := svc.AuthenticateCapability(e.ctx, raw, "channel.delivery.claim")
	if err != nil {
		t.Fatal(err)
	}
	return instance, claims
}

func TestChannelProviderDiscoveryAndRejection(t *testing.T) {
	env := newProviderTestEnv(t)
	svc := env.newService(Config{})

	// 1. Missing installation: empty pluginsRoot refuses every provider.
	if err := svc.RefreshPlugins(env.ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"feishu", "acme", "unknown-provider"} {
		if _, err := svc.CreateInstance(env.ctx, env.owner.ID, id, "missing-"+id, "idem-missing-"+id); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("missing plugin %s expected not found, got %v", id, err)
		}
	}

	// 2. Broken/incompatible manifests are discovered as unavailable and refused.
	installSyntheticPlugin(t, env.pluginsRoot, "bad_hash", "BadHash", func(m *Manifest) {
		m.SHA256 = strings.Repeat("0", 64)
	})
	installSyntheticPlugin(t, env.pluginsRoot, "bad_proto", "BadProto", func(m *Manifest) {
		m.ProtocolVersions = []string{"channel-runtime/v99"}
	})
	installSyntheticPlugin(t, env.pluginsRoot, "bad_endpoints", "BadEndpoints", func(m *Manifest) {
		m.Endpoints = []string{domain.ChannelEndpointAssistantDM}
	})
	installSyntheticPlugin(t, env.pluginsRoot, "feishu", "飞书", nil)
	installSyntheticPlugin(t, env.pluginsRoot, "acme", "AcmeChat", nil)

	if err := svc.RefreshPlugins(env.ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"bad_hash", "bad_proto", "bad_endpoints"} {
		if _, err := svc.CreateInstance(env.ctx, env.owner.ID, id, "bad-"+id, "idem-"+id); err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("invalid plugin %s expected unavailable, got %v", id, err)
		}
	}
	if _, err := svc.CreateInstance(env.ctx, env.owner.ID, "unknown-provider", "u", "idem-u"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown provider expected not found, got %v", err)
	}

	// 3. Valid providers install and create instances through the formal path.
	feishuInst, err := svc.CreateInstance(env.ctx, env.owner.ID, "feishu", "FeishuMain", "idem-feishu")
	if err != nil || feishuInst.ProviderKey != "feishu" {
		t.Fatalf("feishu instance=%+v err=%v", feishuInst, err)
	}
	acmeInst, err := svc.CreateInstance(env.ctx, env.owner.ID, "acme", "AcmeMain", "idem-acme")
	if err != nil || acmeInst.ProviderKey != "acme" {
		t.Fatalf("acme instance=%+v err=%v", acmeInst, err)
	}
}

type recordedHookTransport struct {
	mu          sync.Mutex
	confirmCode string
	posts       []string
	nextStatus  int
	nextBody    string
	nextErr     error
}

func (r *recordedHookTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, _ := io.ReadAll(req.Body)
	if m := regexp.MustCompile(`确认码 ([A-Za-z0-9]+)`).FindSubmatch(raw); len(m) == 2 {
		r.confirmCode = string(m[1])
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0}`)), Header: http.Header{}}, nil
	}
	r.posts = append(r.posts, string(raw))
	if r.nextErr != nil {
		err := r.nextErr
		r.nextErr = nil
		return nil, err
	}
	status, body := r.nextStatus, r.nextBody
	if status == 0 {
		status, body = 200, `{"code":0}`
	}
	r.nextStatus, r.nextBody = 0, ""
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func (r *recordedHookTransport) postCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.posts)
}

func (r *recordedHookTransport) lastPost() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.posts) == 0 {
		return ""
	}
	return r.posts[len(r.posts)-1]
}

func TestFeishuDeliveryBaselineMatrix(t *testing.T) {
	env := newProviderTestEnv(t)
	installSyntheticPlugin(t, env.pluginsRoot, "feishu", "飞书", nil)
	hookRT := &recordedHookTransport{}
	svc := env.newService(Config{FeishuWebhookTransport: hookRT})
	if err := svc.RefreshPlugins(env.ctx); err != nil {
		t.Fatal(err)
	}
	instance, claims := env.readyInstance(t, svc, "feishu", "BaselineFeishu", "cli_feishu_base", "ou_owner_base")

	const groupChat = "oc_baseline_group"
	syncTestFeishuGroups(t, svc, claims, groupChat)

	// Configure and confirm auto webhook fallback for the group.
	hookCfg, err := svc.UpdateFeishuWebhook(env.ctx, env.owner.ID, instance.ID, groupChat, FeishuWebhookInput{
		Action: "save", Mode: "auto", Topics: true,
		Address: "https://open.feishu.cn/open-apis/bot/v2/hook/baseline-group-key", SigningKey: "baseline-sign-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	hookCfg, err = svc.UpdateFeishuWebhook(env.ctx, env.owner.ID, instance.ID, groupChat, FeishuWebhookInput{
		Action: "test", Revision: hookCfg.Revision, ConfirmSend: true,
	})
	if err != nil || !hookCfg.AwaitingCode || hookRT.confirmCode == "" {
		t.Fatalf("webhook test failed: cfg=%+v err=%v", hookCfg, err)
	}
	hookCfg, err = svc.UpdateFeishuWebhook(env.ctx, env.owner.ID, instance.ID, groupChat, FeishuWebhookInput{
		Action: "confirm", Revision: hookCfg.Revision, Code: hookRT.confirmCode,
	})
	if err != nil || !hookCfg.Verified {
		t.Fatalf("webhook confirm failed: cfg=%+v err=%v", hookCfg, err)
	}

	// Inbound DM + dedup + digest conflict + non-owner rejection.
	dmEnv := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "dm-req", InstanceID: instance.ID, ExternalEventID: "ev-dm-1",
		EventType: "message", OccurredAt: env.now, ChatType: "p2p", ExternalChatID: "oc_dm_private",
		ExternalSenderID: "ou_owner_base", ExternalMessageID: "om_dm_1", Content: "private question",
	}
	dmReceipt, dup, err := svc.ReceiveInbound(env.ctx, claims, dmEnv)
	if err != nil || dup {
		t.Fatalf("dm inbound: receipt=%+v dup=%v err=%v", dmReceipt, dup, err)
	}
	dmReceiptAgain, dup, err := svc.ReceiveInbound(env.ctx, claims, dmEnv)
	if err != nil || !dup || dmReceiptAgain.ID != dmReceipt.ID {
		t.Fatalf("dm dedup: receipt=%+v dup=%v err=%v", dmReceiptAgain, dup, err)
	}
	tampered := dmEnv
	tampered.Content = "tampered content"
	if _, _, err := svc.ReceiveInbound(env.ctx, claims, tampered); !errors.Is(err, store.ErrChannelInboxDigest) {
		t.Fatalf("digest conflict expected ErrChannelInboxDigest, got %v", err)
	}
	stranger := dmEnv
	stranger.ExternalEventID, stranger.ExternalSenderID = "ev-dm-stranger", "ou_stranger"
	strangerReceipt, _, err := svc.ReceiveInbound(env.ctx, claims, stranger)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.processInboundBatch(env.ctx); err != nil {
		t.Fatal(err)
	}
	strangerStored, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, strangerReceipt.ID)
	if err != nil || strangerStored.State != "failed" || strangerStored.Outcome != "owner_required" {
		t.Fatalf("non-owner DM must fail with owner_required, got %+v err=%v", strangerStored, err)
	}
	dmStored, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, dmReceipt.ID)
	if err != nil || dmStored.State != "processed" || dmStored.ConversationID == "" {
		t.Fatalf("owner DM receipt=%+v err=%v", dmStored, err)
	}
	dmConv, err := env.db.ChannelConversation(env.ctx, dmStored.ConversationID)
	if err != nil {
		t.Fatal(err)
	}

	// Inbound group mention creates host conversation & processed receipt.
	groupEnv := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "grp-req", InstanceID: instance.ID, ExternalEventID: "ev-grp-1",
		EventType: "message", OccurredAt: env.now, ChatType: "group", ExternalChatID: groupChat,
		ExternalSenderID: "ou_member", ExternalMessageID: "om_grp_1", SenderType: "user",
		Content: "group question", MentionedBot: true,
	}
	groupReceipt, _, err := svc.ReceiveInbound(env.ctx, claims, groupEnv)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.processInboundBatch(env.ctx); err != nil {
		t.Fatal(err)
	}
	groupStored, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, groupReceipt.ID)
	if err != nil || groupStored.State != "processed" || groupStored.ConversationID == "" {
		t.Fatalf("group receipt=%+v err=%v", groupStored, err)
	}
	groupConv, err := env.db.ChannelConversation(env.ctx, groupStored.ConversationID)
	if err != nil {
		t.Fatal(err)
	}

	// Bind a dedicated normal task to the group so we can enqueue explicit source-backed group deliveries.
	// Keep dmConv on its own assistant_dm host task so fresh DM messages produce real agent_reply deliveries.
	workTask, err := env.app.CreateTask(env.ctx, app.CreateTaskInput{
		ProjectID: env.workProject.ID, WorkspaceID: env.workWorkspace.ID,
		Title: "Baseline Delivery Work", Request: "Baseline Delivery Work",
		Isolation: "inplace", Backend: "stub", ModelSource: "provider",
		ModelID: "model-stub", WireModel: "stub", Filesystem: "workspace-write",
		Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.BindTaskChannelRoute(env.ctx, env.owner.ID, workTask.ID, groupConv.ID, BindTaskChannelOptions{SharedContextAcknowledged: true}); err != nil {
		t.Fatal(err)
	}
	// Wait for the initial host turns to settle and drain their deliveries.
	drain := func() {
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			items, err := svc.ClaimDeliveries(env.ctx, claims, 20)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range items {
				if err := svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "om_drain_"+d.ID, "req_drain", nil); err != nil {
					t.Fatal(err)
				}
			}
			dmTask, err1 := env.db.Task(env.ctx, dmConv.HostTaskID)
			grpTask, err2 := env.db.Task(env.ctx, groupConv.HostTaskID)
			if err1 == nil && err2 == nil && dmTask.Status == domain.TaskWaitingUser && grpTask.Status == domain.TaskWaitingUser {
				for range 20 {
					more, err := svc.ClaimDeliveries(env.ctx, claims, 20)
					if err != nil {
						t.Fatal(err)
					}
					if len(more) == 0 {
						return
					}
					for _, d := range more {
						if err := svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "om_drain2_"+d.ID, "req_drain2", nil); err != nil {
							t.Fatal(err)
						}
					}
				}
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	drain()

	enqueueOutreach := func(convID, reqID, text string) domain.ChannelDelivery {
		t.Helper()
		d, _, _, err := env.db.EnqueueTaskChannelOutreachTo(env.ctx, store.TaskChannelOutreachRequest{
			TaskID: workTask.ID, TurnID: "turn-base", RequestID: reqID, Message: text, Purpose: "update", ConversationID: convID, At: env.now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	claimOne := func(wantID string) domain.ChannelDelivery {
		t.Helper()
		items, err := svc.ClaimDeliveries(env.ctx, claims, 20)
		if err != nil || len(items) != 1 || items[0].ID != wantID {
			t.Fatalf("claim want=%s got=%+v err=%v", wantID, items, err)
		}
		return items[0]
	}

	// Scope & validation checks.
	noAckClaims := RuntimeClaims{InstanceID: instance.ID, Scopes: map[string]bool{"channel.delivery.claim": true}}
	if err := svc.NackDelivery(env.ctx, noAckClaims, "d", "l", "err", "confirmed_failure", 0, false, ""); !errors.Is(err, ErrCapabilityScope) {
		t.Fatalf("missing ack scope expected ErrCapabilityScope, got %v", err)
	}
	if err := svc.NackDelivery(env.ctx, claims, "d", "l", "err", "bogus", 0, false, ""); err == nil || !strings.Contains(err.Error(), "invalid_envelope") {
		t.Fatalf("invalid certainty expected invalid_envelope, got %v", err)
	}

	// 1. Normal success + idempotent duplicate ACK.
	dOK := enqueueOutreach(groupConv.ID, "req-ok", "normal success text")
	leased := claimOne(dOK.ID)
	if err := svc.AckDelivery(env.ctx, claims, leased.ID, leased.LeaseID, "om_ok_1", "req-p-ok", nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.AckDelivery(env.ctx, claims, leased.ID, leased.LeaseID, "om_ok_1", "req-p-ok", nil); err != nil {
		t.Fatalf("duplicate ack should be idempotent, got %v", err)
	}
	stored, _ := env.db.ChannelDelivery(env.ctx, dOK.ID)
	if stored.State != "delivered" || stored.OutcomeCertainty != "provider_accepted" || stored.ProviderMessageID != "om_ok_1" {
		t.Fatalf("normal success stored=%+v", stored)
	}

	// 2. Transient failure retries and succeeds without triggering webhook fallback.
	dTemp := enqueueOutreach(groupConv.ID, "req-temp", "transient text")
	leased = claimOne(dTemp.ID)
	if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, "feishu_rate_limited", "confirmed_failure", 0, false, "req-p-temp"); err != nil {
		t.Fatal(err)
	}
	stored, _ = env.db.ChannelDelivery(env.ctx, dTemp.ID)
	if stored.State != "pending" || stored.Attempts != 1 || hookRT.postCount() != 0 {
		t.Fatalf("transient stored=%+v hooks=%d", stored, hookRT.postCount())
	}
	leased = claimOne(dTemp.ID)
	if err := svc.AckDelivery(env.ctx, claims, leased.ID, leased.LeaseID, "om_temp_ok", "req-p-temp2", nil); err != nil {
		t.Fatal(err)
	}

	// 3. Permanent failure goes to dead_letter and does not block the next delivery.
	dPerm := enqueueOutreach(groupConv.ID, "req-perm", "permanent failure text")
	dAfterPerm := enqueueOutreach(groupConv.ID, "req-after-perm", "after perm text")
	leased = claimOne(dPerm.ID)
	if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, "feishu_permission_denied", "confirmed_failure", 0, true, "req-p-perm"); err != nil {
		t.Fatal(err)
	}
	stored, _ = env.db.ChannelDelivery(env.ctx, dPerm.ID)
	if stored.State != "dead_letter" || stored.OutcomeCertainty != "confirmed_failure" || hookRT.postCount() != 0 {
		t.Fatalf("permanent stored=%+v hooks=%d", stored, hookRT.postCount())
	}
	leased = claimOne(dAfterPerm.ID)
	if err := svc.AckDelivery(env.ctx, claims, leased.ID, leased.LeaseID, "om_after_perm", "req-p-after", nil); err != nil {
		t.Fatal(err)
	}

	// 4. Unknown outcome must never trigger fallback, and a prior unknown attempt blocks fallback even on later monthly quota.
	dUnk := enqueueOutreach(groupConv.ID, "req-unk", "unknown then monthly text")
	leased = claimOne(dUnk.ID)
	if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, "feishu_send_ambiguous", "unknown", 0, false, "req-p-unk"); err != nil {
		t.Fatal(err)
	}
	stored, _ = env.db.ChannelDelivery(env.ctx, dUnk.ID)
	if stored.State != "pending" || stored.OutcomeCertainty != "unknown" || hookRT.postCount() != 0 {
		t.Fatalf("unknown stored=%+v hooks=%d", stored, hookRT.postCount())
	}
	leased = claimOne(dUnk.ID)
	if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-p-unk-month"); err != nil {
		t.Fatal(err)
	}
	stored, _ = env.db.ChannelDelivery(env.ctx, dUnk.ID)
	if stored.State != "dead_letter" || stored.OutcomeCertainty != "unknown" || stored.LastErrorCode != "feishu_webhook_prior_unknown" || hookRT.postCount() != 0 {
		t.Fatalf("prior unknown must block fallback: stored=%+v hooks=%d", stored, hookRT.postCount())
	}

	// Reset quota before testing DM vs Group monthly quota cleanly.
	curHook, err := svc.OwnerFeishuWebhook(env.ctx, env.owner.ID, instance.ID, groupChat)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateFeishuWebhook(env.ctx, env.owner.ID, instance.ID, groupChat, FeishuWebhookInput{Action: "resume", Revision: curHook.Revision}); err != nil {
		t.Fatal(err)
	}

	// 5. Monthly quota on DM: strictly forbidden from falling back to any group webhook; forced permanent dead_letter.
	dmQuotaEnv := dmEnv
	dmQuotaEnv.RequestID, dmQuotaEnv.ExternalEventID, dmQuotaEnv.ExternalMessageID = "dm-quota-req", "ev-dm-quota", "om_dm_quota"
	dmQuotaEnv.Content = "secret private dm question"
	dmQuotaReceipt, dup, err := svc.ReceiveInbound(env.ctx, claims, dmQuotaEnv)
	if err != nil || dup {
		t.Fatalf("dm quota inbound: %+v dup=%v err=%v", dmQuotaReceipt, dup, err)
	}
	if err := svc.processInboundBatch(env.ctx); err != nil {
		t.Fatal(err)
	}
	// Wait for the DM host turn to finish so progress/reply deliveries do not race with later steps.
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		tk, err := env.db.Task(env.ctx, dmConv.HostTaskID)
		if err == nil && tk.Status == domain.TaskWaitingUser {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	var dDM domain.ChannelDelivery
	for range 20 {
		items, err := svc.ClaimDeliveries(env.ctx, claims, 20)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 0 {
			break
		}
		for _, item := range items {
			if item.ConversationID == dmConv.ID && strings.HasSuffix(item.CoalesceKey, "/final") && dDM.ID == "" {
				dDM = item
				continue
			}
			if err := svc.AckDelivery(env.ctx, claims, item.ID, item.LeaseID, "om_other_"+item.ID, "req_other", nil); err != nil {
				t.Fatal(err)
			}
		}
		if dDM.ID != "" {
			break
		}
	}
	if dDM.ID == "" {
		t.Fatal("expected DM final agent_reply delivery")
	}
	if err := svc.NackDelivery(env.ctx, claims, dDM.ID, dDM.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-p-dm-quota"); err != nil {
		t.Fatal(err)
	}
	stored, _ = env.db.ChannelDelivery(env.ctx, dDM.ID)
	if stored.State != "dead_letter" || stored.LastErrorCode != store.FeishuMonthLimit || stored.OutcomeCertainty != "confirmed_failure" || hookRT.postCount() != 0 {
		t.Fatalf("DM quota must dead_letter without group fallback: stored=%+v hooks=%d", stored, hookRT.postCount())
	}
	// Drain any remaining DM deliveries before moving on to group fallback.
	for range 10 {
		items, err := svc.ClaimDeliveries(env.ctx, claims, 20)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 0 {
			break
		}
		for _, item := range items {
			if err := svc.AckDelivery(env.ctx, claims, item.ID, item.LeaseID, "om_post_dm_"+item.ID, "req_post_dm", nil); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Reset quota so the next group delivery goes through NACK monthly fallback first.
	curHook, err = svc.OwnerFeishuWebhook(env.ctx, env.owner.ID, instance.ID, groupChat)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateFeishuWebhook(env.ctx, env.owner.ID, instance.ID, groupChat, FeishuWebhookInput{Action: "resume", Revision: curHook.Revision}); err != nil {
		t.Fatal(err)
	}

	// 6. Monthly quota on allowed group: NACK triggers webhook fallback and delivers.
	env.now = env.now.Add(2 * time.Second)
	dGrpQuota := enqueueOutreach(groupConv.ID, "req-grp-quota", "group fallback text")
	leased = claimOne(dGrpQuota.ID)
	if err := svc.NackDelivery(env.ctx, claims, leased.ID, leased.LeaseID, store.FeishuMonthLimit, "confirmed_failure", 0, false, "req-p-grp-quota"); err != nil {
		t.Fatal(err)
	}
	stored, _ = env.db.ChannelDelivery(env.ctx, dGrpQuota.ID)
	if stored.State != "delivered" || stored.OutcomeCertainty != "provider_accepted" || hookRT.postCount() != 1 || !strings.Contains(hookRT.lastPost(), "group fallback text") || strings.Contains(hookRT.lastPost(), "secret private dm text") {
		t.Fatalf("group fallback failed: stored=%+v hooks=%d post=%s", stored, hookRT.postCount(), hookRT.lastPost())
	}
	attempts, err := env.db.ChannelDeliveryAttempts(env.ctx, dGrpQuota.ID)
	if err != nil || len(attempts) != 1 || attempts[0].Transport != "feishu_webhook" || attempts[0].AppError != store.FeishuMonthLimit || attempts[0].Outcome != "provider_accepted" {
		t.Fatalf("group fallback attempts=%+v err=%v", attempts, err)
	}

	// 7. Subsequent eligible group delivery during active quota month is sent directly in ClaimDeliveries.
	env.now = env.now.Add(2 * time.Second)
	dGrpDirect := enqueueOutreach(groupConv.ID, "req-grp-direct", "group direct fallback text")
	items, err := svc.ClaimDeliveries(env.ctx, claims, 20)
	if err != nil || len(items) != 0 {
		t.Fatalf("expected direct fallback in ClaimDeliveries, got items=%+v err=%v", items, err)
	}
	stored, _ = env.db.ChannelDelivery(env.ctx, dGrpDirect.ID)
	if stored.State != "delivered" || stored.OutcomeCertainty != "provider_accepted" || hookRT.postCount() != 2 || !strings.Contains(hookRT.lastPost(), "group direct fallback text") {
		t.Fatalf("direct fallback failed: stored=%+v hooks=%d", stored, hookRT.postCount())
	}
}

func TestSecondProviderGenericBaseline(t *testing.T) {
	env := newProviderTestEnv(t)
	installSyntheticPlugin(t, env.pluginsRoot, "acme", "AcmeChat", nil)
	svc := env.newService(Config{})
	if err := svc.RefreshPlugins(env.ctx); err != nil {
		t.Fatal(err)
	}
	instance, claims := env.readyInstance(t, svc, "acme", "BaselineAcme", "acme_app_1", "acme_owner_1")

	// DM inbound: owner allowed, duplicate idempotent, digest conflict rejected, non-owner rejected.
	dmEnv := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "acme-dm-1", InstanceID: instance.ID, ExternalEventID: "acme-ev-dm-1",
		EventType: "message", OccurredAt: env.now, ChatType: "p2p", ExternalChatID: "acme_chat_dm",
		ExternalSenderID: "acme_owner_1", ExternalMessageID: "acme_msg_dm_1", Content: "acme dm hello",
	}
	dmReceipt, dup, err := svc.ReceiveInbound(env.ctx, claims, dmEnv)
	if err != nil || dup {
		t.Fatalf("acme dm inbound: %+v dup=%v err=%v", dmReceipt, dup, err)
	}
	dmAgain, dup, err := svc.ReceiveInbound(env.ctx, claims, dmEnv)
	if err != nil || !dup || dmAgain.ID != dmReceipt.ID {
		t.Fatalf("acme dm dedup: %+v dup=%v err=%v", dmAgain, dup, err)
	}
	badDigest := dmEnv
	badDigest.Content = "different"
	if _, _, err := svc.ReceiveInbound(env.ctx, claims, badDigest); !errors.Is(err, store.ErrChannelInboxDigest) {
		t.Fatalf("acme digest conflict expected ErrChannelInboxDigest, got %v", err)
	}
	stranger := dmEnv
	stranger.ExternalEventID, stranger.ExternalSenderID = "acme-ev-stranger", "acme_stranger"
	strangerReceipt, _, err := svc.ReceiveInbound(env.ctx, claims, stranger)
	if err != nil {
		t.Fatal(err)
	}

	// Group inbound: mention allowed, non-mention rejected with mention_required.
	grpNoMention := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "acme-grp-nm", InstanceID: instance.ID, ExternalEventID: "acme-ev-grp-nm",
		EventType: "message", OccurredAt: env.now, ChatType: "group", ExternalChatID: "acme_grp_1",
		ExternalSenderID: "acme_user_1", ExternalMessageID: "acme_msg_grp_nm", Content: "no mention", MentionedBot: false,
	}
	grpNMReceipt, _, err := svc.ReceiveInbound(env.ctx, claims, grpNoMention)
	if err != nil {
		t.Fatal(err)
	}
	grpMention := grpNoMention
	grpMention.RequestID, grpMention.ExternalEventID, grpMention.ExternalMessageID = "acme-grp-m", "acme-ev-grp-m", "acme_msg_grp_m"
	grpMention.Content, grpMention.MentionedBot = "with mention", true
	grpMReceipt, _, err := svc.ReceiveInbound(env.ctx, claims, grpMention)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.processInboundBatch(env.ctx); err != nil {
		t.Fatal(err)
	}
	if stored, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, strangerReceipt.ID); err != nil || stored.State != "failed" || stored.Outcome != "owner_required" {
		t.Fatalf("acme stranger DM=%+v err=%v", stored, err)
	}
	if stored, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, grpNMReceipt.ID); err != nil || stored.State != "failed" || stored.Outcome != "mention_required" {
		t.Fatalf("acme non-mention group=%+v err=%v", stored, err)
	}
	grpStored, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, grpMReceipt.ID)
	if err != nil || grpStored.State != "processed" || grpStored.ConversationID == "" {
		t.Fatalf("acme mention group=%+v err=%v", grpStored, err)
	}

	// Wait for host turns to settle and drain their deliveries, then verify generic outbound lifecycle.
	dmStored, err := env.db.ChannelInboxReceipt(env.ctx, instance.ID, dmReceipt.ID)
	if err != nil || dmStored.ConversationID == "" {
		t.Fatalf("acme dm receipt=%+v err=%v", dmStored, err)
	}
	dmConvAcme, _ := env.db.ChannelConversation(env.ctx, dmStored.ConversationID)
	grpConvAcme, _ := env.db.ChannelConversation(env.ctx, grpStored.ConversationID)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		items, err := svc.ClaimDeliveries(env.ctx, claims, 20)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range items {
			if err := svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "acme_init_"+d.ID, "req_init", nil); err != nil {
				t.Fatal(err)
			}
		}
		t1, e1 := env.db.Task(env.ctx, dmConvAcme.HostTaskID)
		t2, e2 := env.db.Task(env.ctx, grpConvAcme.HostTaskID)
		if e1 == nil && e2 == nil && t1.Status == domain.TaskWaitingUser && t2.Status == domain.TaskWaitingUser {
			more, _ := svc.ClaimDeliveries(env.ctx, claims, 20)
			for _, d := range more {
				_ = svc.AckDelivery(env.ctx, claims, d.ID, d.LeaseID, "acme_init2_"+d.ID, "req_init2", nil)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	enqueue := func(key, text string) domain.ChannelDelivery {
		t.Helper()
		if err := env.db.EnqueueChannelControlDelivery(env.ctx, instance.ID, grpStored.ConversationID, key, "agent_reply", map[string]any{"kind": "agent_reply", "text": text}, env.now); err != nil {
			t.Fatal(err)
		}
		items, err := svc.ClaimDeliveries(env.ctx, claims, 10)
		if err != nil || len(items) != 1 {
			t.Fatalf("claim %s: items=%+v err=%v", key, items, err)
		}
		return items[0]
	}

	// Normal success + duplicate ACK idempotency.
	d1 := enqueue("acme-ok", "hello")
	if err := svc.AckDelivery(env.ctx, claims, d1.ID, d1.LeaseID, "acme_pm_1", "acme_req_1", nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.AckDelivery(env.ctx, claims, d1.ID, d1.LeaseID, "acme_pm_1", "acme_req_1", nil); err != nil {
		t.Fatalf("duplicate ack failed: %v", err)
	}

	// Transient failure retries and succeeds.
	d2 := enqueue("acme-temp", "retry me")
	if err := svc.NackDelivery(env.ctx, claims, d2.ID, d2.LeaseID, "acme_rate_limited", "confirmed_failure", 0, false, "acme_req_2"); err != nil {
		t.Fatal(err)
	}
	if st, _ := env.db.ChannelDelivery(env.ctx, d2.ID); st.State != "pending" || st.Attempts != 1 {
		t.Fatalf("transient state=%+v", st)
	}
	reclaimed, err := svc.ClaimDeliveries(env.ctx, claims, 10)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].ID != d2.ID {
		t.Fatalf("reclaim=%+v err=%v", reclaimed, err)
	}
	if err := svc.AckDelivery(env.ctx, claims, reclaimed[0].ID, reclaimed[0].LeaseID, "acme_pm_2", "acme_req_2b", nil); err != nil {
		t.Fatal(err)
	}

	// Permanent failure dead-letters without blocking later messages.
	d3 := enqueue("acme-perm", "perm fail")
	if err := svc.NackDelivery(env.ctx, claims, d3.ID, d3.LeaseID, "acme_permission_denied", "confirmed_failure", 0, true, "acme_req_3"); err != nil {
		t.Fatal(err)
	}
	if st, _ := env.db.ChannelDelivery(env.ctx, d3.ID); st.State != "dead_letter" || st.OutcomeCertainty != "confirmed_failure" {
		t.Fatalf("permanent state=%+v", st)
	}

	// Unknown outcome stays pending with certainty=unknown.
	d4 := enqueue("acme-unk", "unknown outcome")
	if err := svc.NackDelivery(env.ctx, claims, d4.ID, d4.LeaseID, "acme_send_ambiguous", "unknown", 0, false, "acme_req_4"); err != nil {
		t.Fatal(err)
	}
	if st, _ := env.db.ChannelDelivery(env.ctx, d4.ID); st.State != "pending" || st.OutcomeCertainty != "unknown" {
		t.Fatalf("unknown state=%+v", st)
	}
}
