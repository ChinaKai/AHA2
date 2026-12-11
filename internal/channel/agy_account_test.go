package channel

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agyaccount"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

type channelAgyFixture struct {
	database  *store.Store
	service   *Service
	project   domain.Project
	workspace domain.Workspace
	model     domain.Model
	first     domain.AgyAccount
	second    domain.AgyAccount
}

func newChannelAgyFixture(t *testing.T) channelAgyFixture {
	t.Helper()
	ctx := context.Background()
	database, service, model, _ := newChannelRuntimeStore(t)
	now := time.Now().UTC()
	project := domain.Project{ID: "project-channel-agy", Name: "Channel Agy", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	workspace := domain.Workspace{
		ID: "workspace-channel-agy", ProjectID: project.ID, Name: "Channel Agy Host",
		Transport: "native", Locality: "local", RootPath: t.TempDir(), Health: "ready",
		Capabilities: map[string]any{"agy": map[string]any{
			"status": "ready", "model_ids": []string{"channel-agy-model", "channel-agy-alt"},
		}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	vault, err := secrets.Open(filepath.Join(t.TempDir(), "channel-agy-secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	manager := agyaccount.New(database, vault, nil)
	application := app.NewService(database, vault, app.StubExecutor{})
	application.SetAgyAccountManager(manager)
	service.application = application
	service.secrets = vault
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = application.Shutdown(shutdownCtx)
	})
	first := seedChannelAgyAccount(t, database, vault, "channel-a@example.test", "Channel A", true)
	second := seedChannelAgyAccount(t, database, vault, "channel-b@example.test", "Channel B", true)
	return channelAgyFixture{
		database: database, service: service, project: project, workspace: workspace,
		model: model, first: first, second: second,
	}
}

func seedChannelAgyAccount(t *testing.T, database *store.Store, vault *secrets.FileStore, email, label string, credential bool) domain.AgyAccount {
	t.Helper()
	now := time.Now().UTC()
	item := domain.AgyAccount{
		ID: domain.NewID("agy-account"), Email: email, Label: label,
		CredentialConfigured: credential, CreatedAt: now, UpdatedAt: now,
	}
	item.CredentialRef = "agy-account/" + item.ID + "/token"
	if credential {
		token := fmt.Sprintf(`{"token":{"access_token":"access-%s","refresh_token":"refresh","token_type":"Bearer","expiry":"2027-12-04T10:00:00Z"},"auth_method":"oauth-personal","id_token_email":%q}`, item.ID, email)
		if err := vault.PutAgyCredential(item.CredentialRef, token); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.InsertAgyAccount(context.Background(), item); err != nil {
		t.Fatal(err)
	}
	return item
}

func (fixture channelAgyFixture) instance(config map[string]any) domain.ChannelInstance {
	return domain.ChannelInstance{
		ID: "instance-channel-agy", HostProjectID: fixture.project.ID, HostWorkspaceID: fixture.workspace.ID,
		RuntimeWorkspaceID: fixture.workspace.ID, Config: config,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
}

// newInstance creates the owner/plugin/instance the channel settings save path
// needs, with an agy-capable host Workspace.
func (fixture channelAgyFixture) newInstance(t *testing.T) (domain.Owner, domain.ChannelInstance) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	owner := domain.Owner{ID: "owner-channel-agy", Username: "owner", PasswordHash: "fixture", CreatedAt: now}
	if err := fixture.database.CreateOwner(ctx, owner); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{
		ID: "feishu", ProviderKey: "feishu", DisplayName: "Fixture", ManifestVersion: 1, PackageVersion: "1",
		ProtocolMin: 1, ProtocolMax: 1, ExecutablePath: "test", ExecutableSHA256: "test",
		InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now,
	}
	if err := fixture.database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	instance, err := fixture.service.CreateInstance(ctx, owner.ID, plugin.ID, "Agy", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	host, err := fixture.database.Workspace(ctx, instance.HostWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	host.Capabilities["agy"] = map[string]any{"status": "ready", "model_ids": []string{"channel-agy-model", "channel-agy-alt"}}
	if err := fixture.database.UpdateWorkspaceDetection(ctx, host); err != nil {
		t.Fatal(err)
	}
	return owner, instance
}

func TestChannelRuntimeConfigSavesAgyAccountPrimaryAndFallback(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelAgyFixture(t)
	normalized, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": fixture.first.ID,
		"fallback_models": []any{
			map[string]any{"model_source": "agy_native", "wire_model": "channel-agy-alt", "agy_account_id": fixture.second.ID},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if stringField(normalized, "model_source") != domain.ModelSourceAgyNative ||
		stringField(normalized, "wire_model") != "channel-agy-model" ||
		stringField(normalized, "model_id") != domain.AgyNativeModelID("channel-agy-model") ||
		stringField(normalized, "agy_account_id") != fixture.first.ID ||
		stringField(normalized, "codex_account_id") != "" {
		t.Fatalf("primary config=%#v", normalized)
	}
	items, present, err := fallbackModelsField(normalized)
	if err != nil || !present || len(items) != 1 {
		t.Fatalf("fallback chain=%#v present=%t err=%v", items, present, err)
	}
	if items[0].ModelSource != domain.ModelSourceAgyNative || items[0].WireModel != "channel-agy-alt" ||
		items[0].AgyAccountID != fixture.second.ID {
		t.Fatalf("fallback entry=%#v", items[0])
	}
}

// The full settings path: update the instance, read the stored config back,
// and resolve the runtime from it.
func TestChannelInstanceSaveReadsBackAgyAccounts(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelAgyFixture(t)
	owner, instance := fixture.newInstance(t)
	if _, err := fixture.service.UpdateInstance(ctx, owner.ID, instance.ID, "", map[string]any{
		"runtime_default": map[string]any{
			"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": fixture.first.ID,
			"fallback_models": []any{
				map[string]any{"model_source": "agy_native", "wire_model": "channel-agy-alt", "agy_account_id": fixture.second.ID},
			},
		},
	}, instance.Revision); err != nil {
		t.Fatal(err)
	}
	stored, err := fixture.database.ChannelInstance(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtimeConfig, _ := mapField(stored.Config, "runtime_default")
	if stringField(runtimeConfig, "model_source") != domain.ModelSourceAgyNative ||
		stringField(runtimeConfig, "agy_account_id") != fixture.first.ID {
		t.Fatalf("stored primary=%#v", runtimeConfig)
	}
	items, _, _ := fallbackModelsField(runtimeConfig)
	if len(items) != 1 || items[0].AgyAccountID != fixture.second.ID || items[0].WireModel != "channel-agy-alt" {
		t.Fatalf("stored fallback=%#v", items)
	}
	choice, err := fixture.service.resolveChannelRuntime(ctx, stored)
	if err != nil || choice.AgyAccountID != fixture.first.ID || choice.AccountMode != domain.AccountModeManaged {
		t.Fatalf("resolved runtime=%#v err=%v", choice, err)
	}
}

// task-1075 M1: switching a channel primary from a managed agy account back
// to the Workspace login with the same wire model must persist the empty
// account. An older client that omits the field entirely keeps the stored one.
func TestChannelInstanceSaveClearsAgyAccountToWorkspaceLogin(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelAgyFixture(t)
	owner, instance := fixture.newInstance(t)
	save := func(accountID any, revision int, includeAccount bool) domain.ChannelInstance {
		t.Helper()
		runtimeConfig := map[string]any{"model_source": "agy_native", "wire_model": "channel-agy-model"}
		if includeAccount {
			runtimeConfig["agy_account_id"] = accountID
		}
		updated, err := fixture.service.UpdateInstance(ctx, owner.ID, instance.ID, "", map[string]any{"runtime_default": runtimeConfig}, revision)
		if err != nil {
			t.Fatal(err)
		}
		return updated
	}

	// First save selects the managed account.
	updated := save(fixture.first.ID, instance.Revision, true)
	stored, err := fixture.database.ChannelInstance(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtimeConfig, _ := mapField(stored.Config, "runtime_default")
	if stringField(runtimeConfig, "agy_account_id") != fixture.first.ID {
		t.Fatalf("first save account=%#v", runtimeConfig)
	}
	choice, err := fixture.service.resolveChannelRuntime(ctx, stored)
	if err != nil || choice.AgyAccountID != fixture.first.ID || choice.AccountMode != domain.AccountModeManaged {
		t.Fatalf("managed runtime=%#v err=%v", choice, err)
	}

	// Explicit "" is a real change back to the Workspace login.
	updated = save("", updated.Revision, true)
	stored, err = fixture.database.ChannelInstance(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtimeConfig, _ = mapField(stored.Config, "runtime_default")
	if stringField(runtimeConfig, "agy_account_id") != "" {
		t.Fatalf("cleared account was written back: %#v", runtimeConfig)
	}
	choice, err = fixture.service.resolveChannelRuntime(ctx, stored)
	if err != nil || choice.AgyAccountID != "" || choice.AccountMode != domain.AccountModeWorkspace {
		t.Fatalf("workspace-login runtime=%#v err=%v", choice, err)
	}

	// An older client omitting the key keeps the stored account.
	updated = save(fixture.first.ID, updated.Revision, true)
	updated = save(nil, updated.Revision, false)
	stored, err = fixture.database.ChannelInstance(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtimeConfig, _ = mapField(stored.Config, "runtime_default")
	if stringField(runtimeConfig, "agy_account_id") != fixture.first.ID {
		t.Fatalf("omitted key dropped the stored account: %#v", runtimeConfig)
	}
	choice, err = fixture.service.resolveChannelRuntime(ctx, stored)
	if err != nil || choice.AgyAccountID != fixture.first.ID || choice.AccountMode != domain.AccountModeManaged {
		t.Fatalf("omitted-key runtime=%#v err=%v", choice, err)
	}
}

func TestChannelRuntimeResolveUsesSelectedAgyAccount(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelAgyFixture(t)
	normalized, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": fixture.first.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	instance := fixture.instance(map[string]any{"runtime_default": normalized})
	choice, err := fixture.service.resolveChannelRuntime(ctx, instance)
	if err != nil {
		t.Fatal(err)
	}
	if choice.ModelSource != domain.ModelSourceAgyNative || choice.Model.Backend != "agy" ||
		choice.Model.ID != domain.AgyNativeModelID("channel-agy-model") ||
		choice.AgyAccountID != fixture.first.ID || choice.AccountMode != domain.AccountModeManaged {
		t.Fatalf("managed choice=%#v", choice)
	}

	workspaceLogin, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	instance = fixture.instance(map[string]any{"runtime_default": workspaceLogin})
	choice, err = fixture.service.resolveChannelRuntime(ctx, instance)
	if err != nil {
		t.Fatal(err)
	}
	if choice.AgyAccountID != "" || choice.AccountMode != domain.AccountModeWorkspace {
		t.Fatalf("workspace login choice=%#v", choice)
	}
}

func TestChannelRuntimeRejectsInvalidAgyAccount(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelAgyFixture(t)
	if _, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": "agy-account-missing",
	}); err == nil || !strings.Contains(err.Error(), "已删除") {
		t.Fatalf("missing account accepted: %v", err)
	}
	noCredential := seedChannelAgyAccount(t, fixture.database, nil, "channel-nocred@example.test", "No Cred", false)
	if _, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": noCredential.ID,
	}); err == nil || !strings.Contains(err.Error(), "尚未配置凭据") {
		t.Fatalf("credential-less account accepted: %v", err)
	}
	pending := seedChannelAgyAccount(t, fixture.database, nil, "channel-pending@example.test", "Pending", false)
	if _, err := fixture.database.MarkAgyAccountForDeletion(ctx, pending.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": pending.ID,
	}); err == nil || !strings.Contains(err.Error(), "已删除") {
		t.Fatalf("deleting account accepted: %v", err)
	}
	deleted := seedChannelAgyAccount(t, fixture.database, nil, "channel-deleted@example.test", "Deleted", false)
	if _, err := fixture.database.MarkAgyAccountForDeletion(ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.FinishAgyAccountDeletion(ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": deleted.ID,
	}); err == nil || !strings.Contains(err.Error(), "已删除") {
		t.Fatalf("soft-deleted account accepted: %v", err)
	}
	// An agy account cannot be attached to a Provider or Codex selection.
	if _, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "provider", "model_id": fixture.model.ID, "agy_account_id": fixture.first.ID,
	}); err == nil || !strings.Contains(err.Error(), "不能绑定 Antigravity") {
		t.Fatalf("provider accepted an agy account: %v", err)
	}
	// A fallback entry with a deleted account is rejected on change.
	if _, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": fixture.first.ID,
		"fallback_models": []any{
			map[string]any{"model_source": "agy_native", "wire_model": "channel-agy-alt", "agy_account_id": "agy-account-missing"},
		},
	}); err == nil || !strings.Contains(err.Error(), "备用模型不可用") {
		t.Fatalf("fallback with missing account accepted: %v", err)
	}
}

func TestChannelHostTaskSnapshotCarriesAgyAccount(t *testing.T) {
	ctx := context.Background()
	fixture := newChannelAgyFixture(t)
	normalized, err := fixture.service.normalizeChannelRuntimeConfig(ctx, fixture.workspace.ID, map[string]any{
		"model_source": "agy_native", "wire_model": "channel-agy-model", "agy_account_id": fixture.first.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	instance := fixture.instance(map[string]any{"runtime_default": normalized})
	task, err := fixture.service.createChannelHostTask(ctx, instance, domain.ChannelEndpoint{Kind: domain.ChannelEndpointAssistantDM}, domain.ChannelInboundEnvelope{})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := fixture.database.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Backend != "agy" || snapshot.AgyAccountID != fixture.first.ID ||
		snapshot.AccountMode != domain.AccountModeManaged ||
		snapshot.ModelID != domain.AgyNativeModelID("channel-agy-model") {
		t.Fatalf("channel Task runtime=%#v", snapshot)
	}
}
