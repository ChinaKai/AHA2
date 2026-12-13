package channel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
	syncer "github.com/ChinaKai/AHA2/internal/sync"
)

type memorySecrets struct{ values map[string]string }

func (m *memorySecrets) Get(key string) (string, bool) { value, ok := m.values[key]; return value, ok }
func (m *memorySecrets) PutMany(values map[string]string) error {
	if m.values == nil {
		m.values = map[string]string{}
	}
	for key, value := range values {
		m.values[key] = value
	}
	return nil
}
func (m *memorySecrets) DeleteMany(keys []string) error {
	for _, key := range keys {
		delete(m.values, key)
	}
	return nil
}

func TestNormalizedInboundReplyContext(t *testing.T) {
	t.Parallel()
	contextValue, err := normalizedInboundReplyContext(&domain.ChannelReplyContext{
		Status: "unavailable", Content: "must not be retained", ErrorCode: "reply_parent_provider_230027",
		Resources: []domain.ChannelReplyResource{{Type: " FILE ", FileName: " report.pdf "}, {Type: ""}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if contextValue.Status != "unavailable" || contextValue.Content != "" ||
		len(contextValue.Resources) != 1 || contextValue.Resources[0].Type != "file" ||
		contextValue.Resources[0].FileName != "report.pdf" {
		t.Fatalf("reply context=%#v", contextValue)
	}
	if _, err := normalizedInboundReplyContext(&domain.ChannelReplyContext{Status: "unknown"}); err == nil {
		t.Fatal("invalid reply status was accepted")
	}
}

func TestSafeChannelDisplayNameIsStableAndSingleLine(t *testing.T) {
	first := safeChannelDisplayName("", "群成员", "instance", "external-one")
	if first != safeChannelDisplayName("", "群成员", "instance", "external-one") ||
		first == safeChannelDisplayName("", "群成员", "instance", "external-two") {
		t.Fatalf("fallback labels are not stable and distinct: %q", first)
	}
	if got := safeChannelDisplayName(" 张三\n伪造头 ", "群成员", "instance", "external"); got != "张三伪造头" {
		t.Fatalf("display name=%q", got)
	}
}

func TestDiscoverAndCreateInstanceIsOptionalAndIdempotent(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	owner := domain.Owner{ID: "owner-channel", Username: "owner", PasswordHash: "hash", CreatedAt: now}
	if err := database.CreateOwner(ctx, owner); err != nil {
		t.Fatal(err)
	}
	pluginDir := filepath.Join(dataDir, "plugins", "channels", "feishu")
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(pluginDir, "feishu-plugin.exe")
	content := []byte("test plugin")
	if err := os.WriteFile(executable, content, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	manifest := fmt.Sprintf(`{"manifest_version":1,"plugin_id":"feishu","provider_key":"feishu","display_name":"飞书","package_version":"1.0.0","protocol_versions":["channel-runtime/v1"],"endpoints":["assistant_dm","group_digital_human"],"executable":"feishu-plugin.exe","sha256":"%s","requested_capabilities":[]}`, hex.EncodeToString(digest[:]))
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := &memorySecrets{}
	service := New(Config{Store: database, Secrets: secrets, DataDir: dataDir, RuntimeDevice: "device-local"})
	if err := service.RefreshPlugins(ctx); err != nil {
		t.Fatal(err)
	}
	providers, err := service.Providers(ctx)
	if err != nil || len(providers) != 1 || !providers[0].Available {
		t.Fatalf("providers=%#v err=%v", providers, err)
	}
	first, err := service.CreateInstance(ctx, owner.ID, "feishu", "团队飞书", "request-1")
	if err != nil {
		t.Fatal(err)
	}
	knownBot, err := database.UpsertChannelParticipant(ctx, domain.ChannelIdentityLink{
		ID: "channel-known-bot", InstanceID: first.ID, ExternalUserID: "known-bot-open-id",
		Role: "participant", DisplayName: "AHA-WORK", Status: "active", LinkedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	observedWithoutName, err := database.UpsertObservedChannelParticipant(ctx, domain.ChannelIdentityLink{
		ID: domain.NewID("channel_identity"), InstanceID: first.ID, ExternalUserID: knownBot.ExternalUserID,
		Role: "participant", Status: "active", LinkedAt: now.Add(time.Second),
	}, "群机器人 123456")
	if err != nil || observedWithoutName.DisplayName != "AHA-WORK" {
		t.Fatalf("missing observed display name replaced known name: %#v err=%v", observedWithoutName, err)
	}
	observedRename, err := database.UpsertObservedChannelParticipant(ctx, domain.ChannelIdentityLink{
		ID: domain.NewID("channel_identity"), InstanceID: first.ID, ExternalUserID: knownBot.ExternalUserID,
		Role: "participant", DisplayName: "AHA-WORK-2", Status: "active", LinkedAt: now.Add(2 * time.Second),
	}, "群机器人 123456")
	if err != nil || observedRename.DisplayName != "AHA-WORK-2" {
		t.Fatalf("resolved observed display name did not update: %#v err=%v", observedRename, err)
	}
	second, err := service.CreateInstance(ctx, owner.ID, "feishu", "团队飞书", "request-1")
	if err != nil || second.ID != first.ID {
		t.Fatalf("idempotent result=%#v err=%v", second, err)
	}
	for _, key := range []string{"group_operation_scope_mode", "group_allowed_project_ids", "group_allowed_workspace_ids"} {
		if _, present := first.Config[key]; present {
			t.Fatalf("new channel instance kept obsolete scope key %q: %#v", key, first.Config)
		}
	}
	if _, err := service.CreateInstance(ctx, owner.ID, "feishu", "另一个名字", "request-1"); err == nil {
		t.Fatal("reused idempotency key accepted different payload")
	}
	item, endpoints, err := service.Instance(ctx, owner.ID, first.ID)
	if err != nil || item.RuntimeDeviceID != "device-local" || len(endpoints) != 2 {
		t.Fatalf("instance=%#v endpoints=%#v err=%v", item, endpoints, err)
	}
	onboardingOptions, err := service.OnboardingOptions(ctx, owner.ID, item.ID)
	if err != nil || onboardingOptions.Mode != "register_app" || len(onboardingOptions.Permissions) != len(feishuPermissionCatalog) ||
		!onboardingOptions.Permissions[0].Required {
		t.Fatalf("onboarding options=%#v err=%v", onboardingOptions, err)
	}
	project, err := database.Project(ctx, item.HostProjectID)
	if err != nil || project.ProjectType != "channel" {
		t.Fatalf("project=%#v err=%v", project, err)
	}
	if !database.IsManagedChannelProject(ctx, item.HostProjectID) || !database.IsManagedChannelWorkspace(ctx, item.HostWorkspaceID) {
		t.Fatal("host resources are not protected")
	}
	objects, err := syncer.ExportBusinessObjectsForDevice(ctx, database, "device-local")
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range objects {
		if object.ID == item.HostProjectID || strings.Contains(object.ID, item.HostWorkspaceID) {
			t.Fatalf("channel host leaked into Profile Sync: %#v", object)
		}
	}
	policies, err := database.ChannelKnowledgePolicies(ctx, item.ID)
	if err != nil || len(policies) != 2 {
		t.Fatalf("policies=%#v err=%v", policies, err)
	}
	for _, policy := range policies {
		if stringField(policy, "scope_mode") != "all" {
			t.Fatalf("new channel knowledge scope=%#v", policy)
		}
	}
	raw, capability, err := service.IssueCapability(ctx, item.ID, []string{"channel.command.claim", "channel.command.progress", "channel.command.complete"}, time.Hour)
	if err != nil || raw == "" || capability.TokenHash == raw {
		t.Fatalf("capability=%#v raw=%t err=%v", capability, raw != "", err)
	}
	claims, err := service.AuthenticateCapability(ctx, raw, "channel.command.claim")
	if err != nil || claims.InstanceID != item.ID {
		t.Fatalf("claims=%#v err=%v", claims, err)
	}
	capabilityDigest := sha256.Sum256([]byte(raw))
	renewed, err := database.ChannelCapabilityByHash(ctx, hex.EncodeToString(capabilityDigest[:]))
	if err != nil || !renewed.ExpiresAt.After(capability.ExpiresAt) || renewed.TTLSeconds != 3600 {
		t.Fatalf("capability was not renewed: issued=%v renewed=%v ttl=%d err=%v", capability.ExpiresAt, renewed.ExpiresAt, renewed.TTLSeconds, err)
	}
	if !claims.ExpiresAt.Equal(renewed.ExpiresAt) {
		t.Fatalf("claims expiry=%v renewed=%v", claims.ExpiresAt, renewed.ExpiresAt)
	}
	if _, err := service.AuthenticateCapability(ctx, raw, "channel.inbound.write"); err == nil {
		t.Fatal("capability scope escalation was accepted")
	}
	command, err := service.EnqueueCommand(ctx, item.ID, "verify_installation", "command-1", map[string]any{"check": "connection"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := service.ClaimCommands(ctx, claims, 10)
	if err != nil || len(claimed) != 1 || claimed[0].ID != command.ID || claimed[0].LeaseID == "" {
		t.Fatalf("claimed=%#v err=%v", claimed, err)
	}
	if err := service.CommandProgress(ctx, claims, command.ID, claimed[0].LeaseID, map[string]any{"app_secret": "must-not-pass"}); err == nil {
		t.Fatal("sensitive command progress was accepted")
	}
	if err := service.CommandProgress(ctx, claims, command.ID, claimed[0].LeaseID, map[string]any{"phase": "connected"}); err != nil {
		t.Fatal(err)
	}
	if err := service.CompleteCommand(ctx, claims, command.ID, claimed[0].LeaseID, true, map[string]any{"status": "ok"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := service.RevokeCapabilities(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AuthenticateCapability(ctx, raw, "channel.command.claim"); err == nil {
		t.Fatal("revoked capability remained valid")
	}
	registerRaw, _, err := service.IssueCapability(ctx, item.ID, onboardingScopes(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	registerClaims, err := service.AuthenticateCapability(ctx, registerRaw, "channel.command.claim")
	if err != nil {
		t.Fatal(err)
	}
	registerCommand, err := service.EnqueueCommand(ctx, item.ID, "register_app", "register-app-test", map[string]any{
		"onboarding_id":  "onboarding-test",
		"permission_ids": []string{"messages_core", "cards", "media"},
		"tenant_scopes": []string{
			"im:message.p2p_msg:readonly", "im:message:readonly", "im:message:send_as_bot",
			"application:bot.basic_info:read", "cardkit:card:write", "im:resource",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	registerClaim, err := service.ClaimCommands(ctx, registerClaims, 1)
	if err != nil || len(registerClaim) != 1 {
		t.Fatalf("claim=%#v err=%v", registerClaim, err)
	}
	onboarding := domain.ChannelOnboardingSession{ID: "onboarding-test", InstanceID: item.ID, OwnerSessionID: "", Mode: "register_app", RegistrationCommandID: registerCommand.ID, Status: "pending", Step: "starting", ExpiresAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}
	if err := database.CreateChannelOnboarding(ctx, onboarding); err != nil {
		t.Fatal(err)
	}
	service.handleVerificationURL(ctx, secretIPCMessage{Schema: "channel-secret/v1", Type: "verification_url", InstanceID: item.ID, OnboardingID: onboarding.ID, CommandID: registerCommand.ID, LeaseID: registerClaim[0].LeaseID, URL: "https://accounts.feishu.cn/example", ExpireIn: 600})
	visible, err := service.OwnerOnboarding(ctx, owner.ID, "", onboarding.ID)
	if err != nil || visible.Status != "qr_ready" || visible.VerificationURL == "" {
		t.Fatalf("onboarding=%#v err=%v", visible, err)
	}
	firstVerificationURL := visible.VerificationURL
	service.handleVerificationURL(ctx, secretIPCMessage{Schema: "channel-secret/v1", Type: "verification_url", InstanceID: item.ID, OnboardingID: onboarding.ID, CommandID: registerCommand.ID, LeaseID: "stale-lease", URL: "https://accounts.feishu.cn/stale", ExpireIn: 600})
	visible, err = service.OwnerOnboarding(ctx, owner.ID, "", onboarding.ID)
	if err != nil || visible.VerificationURL != firstVerificationURL {
		t.Fatalf("stale registration lease replaced active QR URL: onboarding=%#v err=%v", visible, err)
	}
	service.handleVerificationURL(ctx, secretIPCMessage{Schema: "channel-secret/v1", Type: "verification_url", InstanceID: item.ID, OnboardingID: onboarding.ID, CommandID: registerCommand.ID, LeaseID: registerClaim[0].LeaseID, URL: "https://accounts.feishu.cn/retry", ExpireIn: 600})
	visible, err = service.OwnerOnboarding(ctx, owner.ID, "", onboarding.ID)
	if err != nil || visible.Status != "qr_ready" || visible.VerificationURL != "https://accounts.feishu.cn/retry" {
		t.Fatalf("retried onboarding did not rotate QR URL: onboarding=%#v err=%v", visible, err)
	}
	registrationMessage, err := json.Marshal(secretIPCMessage{Schema: "channel-secret/v1", Type: "registration_result", InstanceID: item.ID, OnboardingID: onboarding.ID, CommandID: registerCommand.ID, LeaseID: registerClaim[0].LeaseID, AppID: "cli_test", AppSecret: "top-secret-value", ScannerOpenID: "scanner-owner", TenantBrand: "feishu"})
	if err != nil {
		t.Fatal(err)
	}
	ipcCtx, cancelIPC := context.WithCancel(ctx)
	ipcDone := make(chan struct{})
	go func() {
		defer close(ipcDone)
		service.consumePluginSecretIPC(ipcCtx, item.ID, strings.NewReader(string(registrationMessage)+"\n"))
	}()
	processFinished := make(chan struct{})
	go func() {
		_ = waitForPluginExit(ipcDone, func() error { return nil })
		cancelIPC()
		close(processFinished)
	}()
	select {
	case <-processFinished:
	case <-time.After(time.Second):
		t.Fatal("registration result IPC was not drained before process finalization")
	}
	registered, _, err := service.Instance(ctx, owner.ID, item.ID)
	if err != nil || !registered.CredentialConfigured || registered.AppID != "cli_test" {
		t.Fatalf("registered=%#v err=%v", registered, err)
	}
	if got, _ := stringListField(registered.Config, "channel_permission_ids"); strings.Join(got, ",") != "messages_core,cards,media" {
		t.Fatalf("registered permissions=%#v", registered.Config["channel_permission_ids"])
	}
	encoded, _ := json.Marshal(registered)
	if strings.Contains(string(encoded), "top-secret-value") || strings.Contains(string(encoded), "credential_ref") {
		t.Fatalf("secret leaked: %s", encoded)
	}
	if _, _, err := database.CompleteChannelRegistration(ctx, onboarding.ID, registerCommand.ID, "cli_test", registered.CredentialRef, "scanner-owner", "feishu", now); err != nil {
		t.Fatal(err)
	}
	initialization, err := database.ClaimChannelCommands(ctx, item.ID, 10, now.Add(time.Second), time.Minute)
	if err != nil || len(initialization) != 1 || initialization[0].Kind != "initialize_menu" || initialization[0].Attempts != 1 || initialization[0].Payload["app_id"] != "cli_test" {
		t.Fatalf("initial menu command=%#v err=%v", initialization, err)
	}
	currentRegistration, _, err := service.Instance(ctx, owner.ID, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	resetCommand, err := service.ResetRuntimeMenus(ctx, owner.ID, item.ID, "reset-test", currentRegistration.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if resetCommand.Kind != "reset_menu" || resetCommand.Payload["app_id"] != "cli_test" || resetCommand.Payload["reset_existing"] != true {
		t.Fatalf("reset menu command=%#v", resetCommand)
	}
	resetClaims, err := database.ClaimChannelCommands(ctx, item.ID, 10, now.Add(3*time.Second), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var claimedReset *domain.ChannelPluginCommand
	for index := range resetClaims {
		if resetClaims[index].ID == resetCommand.ID {
			claimedReset = &resetClaims[index]
		}
	}
	if claimedReset == nil {
		t.Fatalf("reset menu command was not claimable: %#v", resetClaims)
	}
	if err := service.CompleteCommand(ctx, registerClaims, claimedReset.ID, claimedReset.LeaseID, true, map[string]any{"status": "menu_initialized"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "other-owner", InstanceID: item.ID, OwnerID: owner.ID, ExternalUserID: "different-scanner", Role: "owner", Status: "active", LinkedAt: now}); err == nil {
		t.Fatal("second active channel owner was accepted")
	}
	reauthorization := domain.ChannelOnboardingSession{
		ID: "onboarding-reauthorize", InstanceID: item.ID, OwnerSessionID: "", Mode: "existing_app",
		RegistrationCommandID: "register-command-reauthorize", Status: "pending", Step: "starting_registration",
		ExpiresAt: now.Add(time.Hour), CreatedAt: now.Add(time.Minute), UpdatedAt: now.Add(time.Minute),
	}
	if err := database.CreateChannelOnboarding(ctx, reauthorization); err != nil {
		t.Fatal(err)
	}
	registered.Status = "onboarding"
	required, err := service.registrationProcessRequired(ctx, registered)
	if err != nil || !required {
		t.Fatalf("existing-owner reauthorization must use registration process: required=%v err=%v", required, err)
	}
	if _, _, err := database.CompleteChannelRegistration(ctx, reauthorization.ID, reauthorization.RegistrationCommandID, "different-app", "new-ref", "scanner-owner", "feishu", now); err == nil {
		t.Fatal("reauthorization accepted another app")
	}
	if _, _, err := database.CompleteChannelRegistration(ctx, reauthorization.ID, reauthorization.RegistrationCommandID, "cli_test", "new-ref", "different-scanner", "feishu", now); err == nil {
		t.Fatal("reauthorization accepted another owner")
	}
	if _, _, err := database.CompleteChannelRegistration(ctx, reauthorization.ID, reauthorization.RegistrationCommandID, "cli_test", "new-ref", "scanner-owner", "feishu", now); err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteChannelCommand(ctx, item.ID, initialization[0].ID, initialization[0].LeaseID, true, map[string]any{}, "", now); err == nil {
		t.Fatal("superseded initialization lease was still usable")
	}
	service.runtimeBaseURL = "http://127.0.0.1:1"
	service.runCtx = ctx
	for attempt := 0; attempt < 2; attempt++ {
		service.reconcileProcesses(ctx)
	}
	remaining, err := database.ClaimChannelCommands(ctx, item.ID, 10, now.Add(2*time.Minute), time.Minute)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("reauthorization or restart queued menu/configuration writes: %#v err=%v", remaining, err)
	}
	current, _, err := service.Instance(ctx, owner.ID, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	reset, err := service.ResetBinding(ctx, owner.ID, item.ID, current.Revision)
	if err != nil || reset.Status != "draft" || reset.CredentialConfigured || reset.OwnerBound || reset.Retired {
		t.Fatalf("reset binding=%#v err=%v", reset, err)
	}
	archived, err := service.ArchiveInstance(ctx, owner.ID, item.ID, reset.Revision)
	if err != nil || !archived.Retired || archived.Status != "retired" || archived.CredentialConfigured || archived.OwnerBound {
		t.Fatalf("archived instance=%#v err=%v", archived, err)
	}
	if _, err := database.Project(ctx, archived.HostProjectID); err != nil {
		t.Fatalf("archive removed host project: %v", err)
	}
	if _, err := database.Workspace(ctx, archived.HostWorkspaceID); err != nil {
		t.Fatalf("archive removed host workspace: %v", err)
	}
	preview, err := service.PurgePreview(ctx, owner.ID, archived.ID)
	if err != nil || preview.Name != archived.Name || preview.Tasks != 0 {
		t.Fatalf("purge preview=%#v err=%v", preview, err)
	}
	if _, err := service.PurgeInstance(ctx, owner.ID, archived.ID, archived.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Project(ctx, archived.HostProjectID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("purge retained host project: %v", err)
	}
}

func TestPluginExitWaitsForSecretIPCDrain(t *testing.T) {
	ipcDone := make(chan struct{})
	started := make(chan struct{})
	waitCalled := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		close(started)
		_ = waitForPluginExit(ipcDone, func() error {
			close(waitCalled)
			return nil
		})
		close(finished)
	}()
	<-started
	select {
	case <-waitCalled:
		t.Fatal("process Wait ran before secret IPC was drained")
	default:
	}
	close(ipcDone)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("process Wait did not run after secret IPC was drained")
	}
}

func TestMissingPluginDoesNotPreventEmptyProviderList(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := New(Config{Store: database, DataDir: dataDir})
	providers, err := service.Providers(ctx)
	if err != nil || len(providers) != 0 {
		t.Fatalf("providers=%#v err=%v", providers, err)
	}
}

func TestReauthorizationCapabilityIncludesRuntimeAndOnboardingScopes(t *testing.T) {
	t.Parallel()
	scopes := sliceSet(reauthorizationScopes())
	for _, required := range append(runtimeScopes(), onboardingScopes()...) {
		if !scopes[required] {
			t.Fatalf("reauthorization scope missing %q", required)
		}
	}
}

func TestMenuControlPayloadsUseStructuredForms(t *testing.T) {
	t.Parallel()
	projects := []domain.Project{{ID: "project-menu", Name: "Project"}}
	workspaces := []domain.Workspace{{ID: "workspace-menu", ProjectID: "project-menu", Name: "Workspace"}}
	projectStep := taskCreateProjectFormPayload(projects)
	if projectStep["kind"] != "menu_card" {
		t.Fatalf("project step=%#v", projectStep)
	}
	projectFields, ok := projectStep["fields"].([]map[string]any)
	if !ok || len(projectFields) != 1 || stringField(mapValueForTest(projectStep["submit"]), "label") != "下一步" {
		t.Fatalf("project fields=%#v", projectStep)
	}
	details := taskCreateDetailsFormPayload(projects[0], workspaces)
	fields, ok := details["fields"].([]map[string]any)
	if !ok || len(fields) != 3 || stringField(mapValueForTest(details["submit"]), "label") != "生成预览" || stringField(mapValueForTest(mapValueForTest(details["submit"])["value"]), "project_id") != projects[0].ID {
		t.Fatalf("details fields=%#v", details)
	}
	if intField(fields[2], "max_length") != 1000 {
		t.Fatalf("Feishu multiline input exceeds card limit: %#v", fields[2])
	}
	if errorPayload := taskCreateDetailsFormPayload(projects[0], nil); stringField(errorPayload, "template") != "red" {
		t.Fatalf("missing workspace payload=%#v", errorPayload)
	}
	project, workspace, ok := catalogTaskTarget(channelCatalog{projects: projects, workspaces: workspaces}, "project-menu", "workspace-menu")
	if !ok || project.ID == "" || workspace.ID == "" {
		t.Fatal("structured create target was not resolved")
	}
	if _, _, ok := catalogTaskTarget(channelCatalog{projects: projects, workspaces: workspaces}, "project-menu", "not-allowed"); ok {
		t.Fatal("out-of-catalog workspace was accepted")
	}
}

func mapValueForTest(value any) map[string]any {
	result, _ := value.(map[string]any)
	return result
}

func TestChannelRuntimeFallsBackToReadyOfficialCodexAccount(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	now := time.Now().UTC()
	account := domain.CodexAccount{
		ID: "account-ready", Label: "Ready", Status: "ready", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-channel", DisplayName: "Channel"}},
		CreatedAt:       now, UpdatedAt: now, LastUsedAt: now,
	}
	if err := database.UpsertCodexAccount(ctx, account); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{
		ID: "model-official-channel", DisplayName: "Channel", ProviderID: domain.OfficialCodexProviderID,
		Source: domain.ModelSourceOfficial, Backend: "codex", WireModel: "gpt-channel", CreatedAt: now, UpdatedAt: now,
	}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	service := New(Config{Store: database, DataDir: t.TempDir()})
	choice, err := service.resolveChannelRuntime(ctx, domain.ChannelInstance{Config: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if choice.Model.ID != model.ID || choice.CodexAccountID != account.ID || choice.WireModel != model.WireModel {
		t.Fatalf("unexpected runtime choice: %#v", choice)
	}
}

func TestManifestRejectsExecutableTraversal(t *testing.T) {
	root := t.TempDir()
	manifest := Manifest{ManifestVersion: 1, PluginID: "bad", ProviderKey: "bad", DisplayName: "bad", PackageVersion: "1", ProtocolVersions: []string{"channel-runtime/v1"}, Endpoints: []string{domain.ChannelEndpointAssistantDM, domain.ChannelEndpointGroupDigitalHuman}, Executable: "../escape.exe", SHA256: "00"}
	item := validateManifest(manifest, filepath.Join(root, "plugin.json"), []byte(`{}`), time.Now().UTC())
	if item.InstallState != "invalid" || item.LastError == "" {
		t.Fatalf("item=%#v", item)
	}
}

func TestInboundOwnerAndGroupScopesAreServerEnforcedAndIdempotent(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(dataDir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	owner := domain.Owner{ID: "owner-inbound", Username: "owner", PasswordHash: "hash", CreatedAt: now}
	if err := database.CreateOwner(ctx, owner); err != nil {
		t.Fatal(err)
	}
	provider := domain.Provider{ID: "provider-stub", Name: "Stub", AuthStyle: "none", CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	env := domain.EnvGroup{ID: "env-stub", Name: "Stub", ProviderID: provider.ID, Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{ID: "model-stub", DisplayName: "Stub", ProviderID: provider.ID, Source: "provider", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{ID: "feishu", ProviderKey: "feishu", DisplayName: "飞书", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, ExecutablePath: "test", ExecutableSHA256: "test", Manifest: map[string]any{}, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	service := New(Config{Store: database, App: appService, Secrets: secretStore, DataDir: dataDir, RuntimeDevice: "device-local"})
	instance, err := service.CreateInstance(ctx, owner.ID, plugin.ID, "Inbox", "create-inbox")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "channel-owner", InstanceID: instance.ID, OwnerID: owner.ID, ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: now}); err != nil {
		t.Fatal(err)
	}
	instance.Status, instance.UpdatedAt = "ready", now
	instance, err = database.UpdateChannelInstance(ctx, instance, instance.Revision)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := service.IssueCapability(ctx, instance.ID, []string{"channel.inbound.write"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := service.AuthenticateCapability(ctx, raw, "channel.inbound.write")
	if err != nil {
		t.Fatal(err)
	}
	dm := domain.ChannelInboundEnvelope{SchemaVersion: 1, RequestID: "req-1", InstanceID: instance.ID, ExternalEventID: "event-dm", EventType: "message", OccurredAt: now, ChatType: "p2p", ExternalChatID: "chat-owner", ExternalSenderID: "owner-open", ExternalMessageID: "message-dm", Content: "hello"}
	receipt, duplicate, err := service.ReceiveInbound(ctx, claims, dm)
	if err != nil || duplicate {
		t.Fatalf("receipt=%#v duplicate=%v err=%v", receipt, duplicate, err)
	}
	if _, duplicate, err = service.ReceiveInbound(ctx, claims, dm); err != nil || !duplicate {
		t.Fatalf("duplicate=%v err=%v", duplicate, err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	retried, duplicate, err := service.ReceiveInbound(ctx, claims, dm)
	if err != nil || !duplicate || retried.ID != receipt.ID || retried.State != "processed" {
		t.Fatalf("retry after commit: receipt=%#v duplicate=%v err=%v", retried, duplicate, err)
	}
	if pending, err := database.ClaimChannelInbox(ctx, 10, time.Now().UTC(), time.Minute); err != nil || len(pending) != 0 {
		t.Fatalf("retry added more work: pending=%#v err=%v", pending, err)
	}
	modified := dm
	modified.Content = "different content"
	if _, _, err := service.ReceiveInbound(ctx, claims, modified); !errors.Is(err, store.ErrChannelInboxDigest) {
		t.Fatalf("external event id reused with a new payload: err=%v", err)
	}
	tasks, err := database.ListTasks(ctx, instance.HostProjectID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%#v err=%v", tasks, err)
	}
	if tasks[0].Title != "飞书私聊 · owner" {
		t.Fatalf("private channel task title=%q", tasks[0].Title)
	}
	endpoint, err := database.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointAssistantDM)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := service.scopeKey(instance.ID, endpoint.Kind, "channel-owner", "chat-owner", "owner-open")
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := database.ChannelConversationByScope(ctx, endpoint.ID, 1, scope)
	if err != nil {
		t.Fatal(err)
	}
	turnsBeforeMenu, err := database.ListTurns(ctx, conversation.HostTaskID)
	if err != nil {
		t.Fatal(err)
	}
	menu := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, RequestID: "menu-request", InstanceID: instance.ID, ExternalEventID: "menu-event",
		EventType: "menu_action", OccurredAt: time.Now().UTC(), ChatType: "p2p", ExternalSenderID: "owner-open",
		SenderDisplayName: "Owner", MenuAction: map[string]any{"key": "aha.project.query"},
	}
	revisionBeforeHealth := instance.Revision
	if err := database.UpdateChannelInstanceHealth(ctx, instance.ID, "degraded", "feishu_reconnecting", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, duplicate, err := service.ReceiveInbound(ctx, claims, menu); err != nil || duplicate {
		t.Fatalf("menu receive duplicate=%v err=%v", duplicate, err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	storedMenu, duplicate, err := service.ReceiveInbound(ctx, claims, menu)
	if err != nil || !duplicate || storedMenu.State != "processed" || storedMenu.Outcome != "menu_control" {
		t.Fatalf("menu receipt=%#v duplicate=%v err=%v", storedMenu, duplicate, err)
	}
	if err := database.UpdateChannelInstanceHealth(ctx, instance.ID, "ready", "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	instance, err = database.ChannelInstance(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	if instance.Revision != revisionBeforeHealth {
		t.Fatalf("runtime health changed config revision: before=%d after=%d", revisionBeforeHealth, instance.Revision)
	}
	turnsAfterMenu, err := database.ListTurns(ctx, conversation.HostTaskID)
	if err != nil || len(turnsAfterMenu) != len(turnsBeforeMenu) {
		t.Fatalf("deterministic menu started an Agent turn: before=%d after=%d err=%v", len(turnsBeforeMenu), len(turnsAfterMenu), err)
	}
	menuDeliveries, err := database.ChannelDeliveries(ctx, instance.ID, 100)
	menuIndex := slices.IndexFunc(menuDeliveries, func(item domain.ChannelDelivery) bool {
		return item.IdempotencyKey == "channel-control:"+storedMenu.ID+":menu"
	})
	if err != nil || menuIndex < 0 || menuDeliveries[menuIndex].SemanticPayload["kind"] != "menu_card" {
		t.Fatalf("menu delivery=%#v err=%v", menuDeliveries, err)
	}
	if err := database.SkipEphemeralMenuCards(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	staleMenu, err := database.ChannelDelivery(ctx, menuDeliveries[menuIndex].ID)
	if err != nil || staleMenu.State != "skipped" {
		t.Fatalf("stale menu card state=%s err=%v", staleMenu.State, err)
	}
	regularProject := domain.Project{ID: "regular-project", Name: "Regular", ProjectType: "folder", DefaultWorkspaceID: "regular-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, regularProject); err != nil {
		t.Fatal(err)
	}
	externalKnowledgeRoot, err := database.EnsureKnowledgeRoot(ctx, "project", regularProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	allowedKnowledge, err := database.ChannelAllowedKnowledge(ctx, instance.ID, endpoint.Kind, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !knowledgeEntryPresent(allowedKnowledge, externalKnowledgeRoot.ID) {
		t.Fatal("new channel knowledge scope did not default to all")
	}
	// A legacy selected DM policy must no longer restrict the private chat.
	storePolicies, err := database.ChannelKnowledgePolicies(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range storePolicies {
		if stringField(policy, "endpoint") != domain.ChannelEndpointAssistantDM {
			continue
		}
		if err := database.ReplaceChannelKnowledgeGrants(ctx, instance.ID, domain.ChannelEndpointAssistantDM, owner.ID, "selected", intField(policy, "revision"), nil, nil, now); err != nil {
			t.Fatal(err)
		}
	}
	allowedKnowledge, err = database.ChannelAllowedKnowledge(ctx, instance.ID, domain.ChannelEndpointAssistantDM, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !knowledgeEntryPresent(allowedKnowledge, externalKnowledgeRoot.ID) {
		t.Fatal("legacy selected DM knowledge policy restricted the private chat")
	}
	ownerPolicies, err := service.OwnerKnowledgePolicies(ctx, owner.ID, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	groupRevision := 0
	for _, policy := range ownerPolicies {
		if stringField(policy, "endpoint") == domain.ChannelEndpointAssistantDM {
			t.Fatal("private chat knowledge policy was exposed to the owner API")
		}
		if stringField(policy, "endpoint") == domain.ChannelEndpointGroupDigitalHuman {
			groupRevision = intField(policy, "revision")
		}
	}
	if groupRevision == 0 {
		t.Fatal("group knowledge policy was not created")
	}
	if _, err := service.ReplaceOwnerKnowledgeGrants(ctx, owner.ID, instance.ID, domain.ChannelEndpointAssistantDM, "selected", 0, nil); err == nil {
		t.Fatal("private chat knowledge scope was configurable")
	}
	allowedKnowledge, err = database.ChannelAllowedKnowledge(ctx, instance.ID, domain.ChannelEndpointAssistantDM, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !knowledgeEntryPresent(allowedKnowledge, externalKnowledgeRoot.ID) {
		t.Fatal("private chat knowledge access was not global")
	}
	if _, err := service.ReplaceOwnerKnowledgeGrants(ctx, owner.ID, instance.ID, domain.ChannelEndpointGroupDigitalHuman, "selected", groupRevision, nil); err != nil {
		t.Fatal(err)
	}
	groupKnowledge, err := database.ChannelAllowedKnowledge(ctx, instance.ID, domain.ChannelEndpointGroupDigitalHuman, "")
	if err != nil {
		t.Fatal(err)
	}
	if knowledgeEntryPresent(groupKnowledge, externalKnowledgeRoot.ID) {
		t.Fatal("group selected knowledge scope ignored empty grants")
	}
	regularWorkspace := domain.Workspace{ID: "regular-workspace", ProjectID: regularProject.ID, Name: "Regular", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", CreatedAt: now, UpdatedAt: now, AgentAPIMode: "global", AgentAPIStatus: "unknown"}
	if err := database.CreateWorkspace(ctx, regularWorkspace); err != nil {
		t.Fatal(err)
	}
	target, err := appService.CreateTask(ctx, app.CreateTaskInput{ProjectID: regularProject.ID, WorkspaceID: regularWorkspace.ID, Title: "Target", Request: "Target", Isolation: "inplace", Backend: model.Backend, ModelSource: model.Source, ModelID: model.ID, WireModel: model.WireModel, Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit"})
	if err != nil {
		t.Fatal(err)
	}
	assertSourceDeliveryCount := func(sourceID string, expected int) {
		t.Helper()
		deliveries, err := database.ChannelDeliveries(ctx, instance.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, delivery := range deliveries {
			if strings.HasPrefix(delivery.IdempotencyKey, "channel-delivery:"+sourceID+":") {
				count++
			}
		}
		if count != expected {
			t.Fatalf("source %s delivery count=%d, want %d", sourceID, count, expected)
		}
	}
	if err := database.AppendChannelSourceAndProject(ctx, domain.ChannelSourceEvent{
		ID: "source-unrouted", SourceKey: "source-unrouted", TaskID: target.ID, EventClass: "message", EventType: "agent_reply",
		SemanticPayload: map[string]any{"text": "must stay isolated"}, OccurredAt: time.Now().UTC(),
	}, ""); err != nil {
		t.Fatal(err)
	}
	assertSourceDeliveryCount("source-unrouted", 0)
	if err := database.AppendChannelSourceAndProject(ctx, domain.ChannelSourceEvent{
		ID: "source-unrouted-status", SourceKey: "source-unrouted-status", TaskID: target.ID, EventClass: "status", EventType: "waiting_user",
		SemanticPayload: map[string]any{"status": "waiting_user"}, OccurredAt: time.Now().UTC(),
	}, ""); err != nil {
		t.Fatal(err)
	}
	assertSourceDeliveryCount("source-unrouted-status", 0)
	instance, err = service.UpdateInstance(ctx, owner.ID, instance.ID, "", map[string]any{"notify_task_status": true}, instance.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AppendChannelSourceAndProject(ctx, domain.ChannelSourceEvent{
		ID: "source-unrouted-status-enabled", SourceKey: "source-unrouted-status-enabled", TaskID: target.ID, EventClass: "status", EventType: "waiting_user",
		SemanticPayload: map[string]any{"status": "waiting_user"}, OccurredAt: time.Now().UTC(),
	}, ""); err != nil {
		t.Fatal(err)
	}
	assertSourceDeliveryCount("source-unrouted-status-enabled", 1)
	notificationTask, err := appService.CreateTask(ctx, app.CreateTaskInput{ProjectID: regularProject.ID, WorkspaceID: regularWorkspace.ID, Title: "Notify owner", Request: "Notify owner", Isolation: "inplace", Backend: model.Backend, ModelSource: model.Source, ModelID: model.ID, WireModel: model.WireModel, Filesystem: "workspace-write", Approval: "never", CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit"})
	if err != nil {
		t.Fatal(err)
	}
	if err := appService.CompleteTask(ctx, notificationTask.ID); err != nil {
		t.Fatal(err)
	}
	statusDeliveries, err := database.ChannelDeliveries(ctx, instance.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	statusFound := false
	for _, delivery := range statusDeliveries {
		if delivery.SemanticPayload["status"] == "task_completed" && delivery.SemanticPayload["task_code"] == notificationTask.Code && delivery.SemanticPayload["task_title"] == notificationTask.Title {
			statusFound = true
			break
		}
	}
	if !statusFound {
		t.Fatal("ordinary Task completion did not produce an owner notification payload")
	}
	actionNow := time.Now().UTC()
	action := domain.ChannelPendingAction{ID: "action-takeover", InstanceID: instance.ID, ConversationID: conversation.ID, ActorIdentityLinkID: "channel-owner", Operation: "takeover", TargetType: "task", TargetID: target.ID, Intent: map[string]any{}, Preview: map[string]any{"task": target.ID}, Precondition: map[string]any{"occupant_route_id": ""}, PreconditionHash: "hash", Status: "pending", ExpiresAt: actionNow.Add(time.Hour), CreatedAt: actionNow, UpdatedAt: actionNow}
	if _, err := database.CreateChannelPendingAction(ctx, action); err != nil {
		t.Fatal(err)
	}
	deliveryRaw, _, err := service.IssueCapability(ctx, instance.ID, []string{"channel.delivery.claim", "channel.delivery.ack"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	deliveryClaims, err := service.AuthenticateCapability(ctx, deliveryRaw, "channel.delivery.claim")
	if err != nil {
		t.Fatal(err)
	}
	var confirmation domain.ChannelDelivery
	for attempt := 0; attempt < 20 && confirmation.ID == ""; attempt++ {
		deliveries, claimErr := service.ClaimDeliveries(ctx, deliveryClaims, 10)
		if claimErr != nil || len(deliveries) == 0 {
			t.Fatalf("deliveries=%#v err=%v", deliveries, claimErr)
		}
		for _, delivery := range deliveries {
			messageID := fmt.Sprintf("provider-message-%d-%d", attempt, delivery.StreamSequence)
			if delivery.SemanticPayload["kind"] == "confirmation" {
				messageID = "provider-card-1"
				confirmation = delivery
			}
			if err := service.AckDelivery(ctx, deliveryClaims, delivery.ID, delivery.LeaseID, messageID, "request-1", nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if confirmation.ID == "" {
		t.Fatal("confirmation delivery was not claimed")
	}
	action, execute, err := database.BeginChannelPendingAction(ctx, action.ID, instance.ID, conversation.ID, "channel-owner", "provider-card-1", time.Now().UTC())
	if err != nil || !execute {
		t.Fatalf("action=%#v execute=%v err=%v", action, execute, err)
	}
	if err := database.ActivateChannelTaskRoute(ctx, action, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	route, err := database.ActiveChannelTaskRoute(ctx, conversation.ID)
	if err != nil || route.TargetTaskID != target.ID {
		t.Fatalf("route=%#v err=%v", route, err)
	}
	routeActions := service.activeRouteMenuActions(ctx, conversation)
	if len(routeActions) != 1 || stringField(mapValueForTest(routeActions[0]["value"]), "menu_action") != "task.exit.preview" {
		t.Fatalf("route actions=%#v", routeActions)
	}
	resultDeliveries, err := service.ClaimDeliveries(ctx, deliveryClaims, 10)
	if err != nil || len(resultDeliveries) == 0 {
		t.Fatalf("result deliveries=%#v err=%v", resultDeliveries, err)
	}
	dead := resultDeliveries[0]
	for _, item := range resultDeliveries[1:] {
		if err := service.AckDelivery(ctx, deliveryClaims, item.ID, item.LeaseID, "provider-prior", "request-prior", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.NackDelivery(ctx, deliveryClaims, dead.ID, dead.LeaseID, "rate_limited", "confirmed_failure", 0, true, "request-dead"); err != nil {
		t.Fatal(err)
	}
	// A dead letter is terminal and must not head-of-line block the
	// conversation; later deliveries are still claimed even before the Owner
	// replays or skips the failed row.
	if err := database.EnqueueChannelControlDelivery(ctx, instance.ID, conversation.ID, "dead-letter-unblock", "menu_result", map[string]any{"kind": "test"}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	unblocked, err := service.ClaimDeliveries(ctx, deliveryClaims, 10)
	if err != nil || len(unblocked) != 1 || unblocked[0].StreamSequence <= dead.StreamSequence {
		t.Fatalf("dead letter blocked later delivery: %#v err=%v", unblocked, err)
	}
	if err := service.AckDelivery(ctx, deliveryClaims, unblocked[0].ID, unblocked[0].LeaseID, "provider-unblocked", "request-unblocked", nil); err != nil {
		t.Fatal(err)
	}
	attempts, err := database.ChannelDeliveryAttempts(ctx, dead.ID)
	if err != nil || len(attempts) != 1 || attempts[0].Outcome != "dead_letter" || attempts[0].ProviderRequestID != "request-dead" {
		t.Fatalf("dead attempt audit=%#v err=%v", attempts, err)
	}
	replay, err := database.ReplayChannelDelivery(ctx, dead.ID, instance.ID, time.Now().UTC())
	if err != nil || replay.ReplayGeneration != 1 {
		t.Fatalf("replay=%#v err=%v", replay, err)
	}
	replayed, err := service.ClaimDeliveries(ctx, deliveryClaims, 10)
	if err != nil || len(replayed) != 1 || replayed[0].ReplayOfID != dead.ID {
		t.Fatalf("replayed=%#v err=%v", replayed, err)
	}
	if err := service.AckDelivery(ctx, deliveryClaims, replayed[0].ID, replayed[0].LeaseID, "provider-replay", "request-replay", nil); err != nil {
		t.Fatal(err)
	}
	replayItem, err := database.ChannelDelivery(ctx, replayed[0].ID)
	if err != nil || replayItem.State != "delivered" || replayItem.OutcomeCertainty != "provider_accepted" {
		t.Fatalf("delivered semantics=%#v err=%v", replayItem, err)
	}
	replayAttempts, err := database.ChannelDeliveryAttempts(ctx, replayItem.ID)
	if err != nil || len(replayAttempts) != 1 || replayAttempts[0].Outcome != "provider_accepted" || replayAttempts[0].ProviderRequestID != "request-replay" {
		t.Fatalf("delivered attempt audit=%#v err=%v", replayAttempts, err)
	}
	exitAction := domain.ChannelPendingAction{ID: "action-exit", InstanceID: instance.ID, ConversationID: conversation.ID, ActorIdentityLinkID: "channel-owner", Operation: "exit", TargetType: "task_route", TargetID: target.ID, Intent: map[string]any{}, Preview: map[string]any{"effect": "unbind only"}, Precondition: map[string]any{}, PreconditionHash: "hash", Status: "pending", ProviderMessageID: "provider-card-exit", ExpiresAt: actionNow.Add(time.Hour), CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if _, err := database.CreateChannelPendingAction(ctx, exitAction); err != nil {
		t.Fatal(err)
	}
	exitAction, execute, err = database.BeginChannelPendingAction(ctx, exitAction.ID, instance.ID, conversation.ID, "channel-owner", "provider-card-exit", time.Now().UTC())
	if err != nil || !execute {
		t.Fatalf("exit action=%#v execute=%v err=%v", exitAction, execute, err)
	}
	if err := database.ExitChannelTaskRoute(ctx, exitAction, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ActiveChannelTaskRoute(ctx, conversation.ID); err == nil {
		t.Fatal("route remained active after exit")
	}
	targetAfterExit, err := database.Task(ctx, target.ID)
	if err != nil || targetAfterExit.Status != target.Status {
		t.Fatalf("exit changed target task: before=%s after=%s err=%v", target.Status, targetAfterExit.Status, err)
	}
	wrong := dm
	wrong.ExternalEventID, wrong.ExternalSenderID = "event-wrong", "not-owner"
	if _, _, err := service.ReceiveInbound(ctx, claims, wrong); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	tasks, _ = database.ListTasks(ctx, instance.HostProjectID)
	if len(tasks) != 1 {
		t.Fatalf("non-owner DM created task: %#v", tasks)
	}
	for index, chatID := range []string{"group-a", "group-b"} {
		group := dm
		group.RequestID = fmt.Sprintf("group-request-%d", index)
		group.ExternalEventID = fmt.Sprintf("group-event-%d", index)
		group.ChatType, group.ExternalChatID, group.ExternalSenderID, group.MentionedBot = "group", chatID, "same-user", true
		group.ChatDisplayName, group.SenderDisplayName = "研发群", "张三"
		if _, _, err := service.ReceiveInbound(ctx, claims, group); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	tasks, _ = database.ListTasks(ctx, instance.HostProjectID)
	if len(tasks) != 3 {
		t.Fatalf("group scopes did not isolate by chat: %#v", tasks)
	}
	groupTitles := 0
	for _, task := range tasks {
		if task.Title == "飞书群聊 · 研发群" {
			groupTitles++
		}
	}
	if groupTitles != 2 {
		t.Fatalf("group channel task titles=%#v", tasks)
	}
	groupEndpoint, err := database.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointGroupDigitalHuman)
	if err != nil {
		t.Fatal(err)
	}
	groupScope, err := service.scopeKey(instance.ID, groupEndpoint.Kind, "", "group-a", "")
	if err != nil {
		t.Fatal(err)
	}
	groupConversation, err := database.ChannelConversationByScope(ctx, groupEndpoint.ID, 2, groupScope)
	if err != nil || groupConversation.DisplayName != "研发群" {
		t.Fatalf("group conversation=%#v err=%v", groupConversation, err)
	}
	if err := database.PromoteChannelConversationScope(ctx, groupConversation.ID, 1, "legacy-per-sender-scope", groupConversation.DisplayName, now); err != nil {
		t.Fatal(err)
	}
	groupConversation.ScopeKeyVersion = 1
	groupConversation.ScopeKey = "legacy-per-sender-scope"
	destinations, activeRoutes, err := service.TaskChannelRoutes(ctx, owner.ID, target.ID)
	if err != nil || len(activeRoutes) != 0 {
		t.Fatalf("task channel destinations=%#v routes=%#v err=%v", destinations, activeRoutes, err)
	}
	groupDestinationFound := false
	for _, destination := range destinations {
		groupDestinationFound = groupDestinationFound || destination.ConversationID == groupConversation.ID
	}
	if !groupDestinationFound {
		t.Fatalf("legacy group destination missing: %#v", destinations)
	}
	groupBind, err := service.BindTaskChannelRoute(ctx, owner.ID, target.ID, groupConversation.ID, BindTaskChannelOptions{})
	if err != nil || groupBind.Route.ConversationID != groupConversation.ID {
		t.Fatalf("group route=%#v err=%v", groupBind, err)
	}
	groupRoute := groupBind.Route
	groupBScope, err := service.scopeKey(instance.ID, groupEndpoint.Kind, "", "group-b", "")
	if err != nil {
		t.Fatal(err)
	}
	groupBConversation, err := database.ChannelConversationByScope(ctx, groupEndpoint.ID, 2, groupBScope)
	if err != nil {
		t.Fatal(err)
	}
	// A second group needs the shared-context acknowledgement and keeps the
	// first group bound instead of replacing it.
	if _, err := service.BindTaskChannelRoute(ctx, owner.ID, target.ID, groupBConversation.ID, BindTaskChannelOptions{}); !isRouteError(err, store.ChannelRouteErrorSharedContext) {
		t.Fatalf("second group without acknowledgement err=%v", err)
	}
	secondBind, err := service.BindTaskChannelRoute(ctx, owner.ID, target.ID, groupBConversation.ID, BindTaskChannelOptions{SharedContextAcknowledged: true})
	if err != nil || secondBind.Route.ConversationID != groupBConversation.ID {
		t.Fatalf("second group route=%#v err=%v", secondBind, err)
	}
	if kept, err := database.ActiveChannelTaskRoute(ctx, groupConversation.ID); err != nil || kept.ID != groupRoute.ID {
		t.Fatalf("first group lost its route: %#v %v", kept, err)
	}
	if again, err := service.BindTaskChannelRoute(ctx, owner.ID, target.ID, groupConversation.ID, BindTaskChannelOptions{}); err != nil || !again.Unchanged || again.Route.ID != groupRoute.ID {
		t.Fatalf("repeat bind was not idempotent: %#v %v", again, err)
	}
	if err := service.UnbindTaskChannelRoute(ctx, owner.ID, target.ID, secondBind.Route.ID); err != nil {
		t.Fatal(err)
	}
	webTurn, err := appService.SubmitMessage(ctx, target.ID, "Web 发起的消息不应回到群聊")
	if err != nil {
		t.Fatal(err)
	}
	webDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(webDeadline) {
		if _, activeErr := database.ActiveTurn(ctx, target.ID); errors.Is(activeErr, sql.ErrNoRows) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	webReplyRouted := false
	webDeliveries, err := database.ChannelDeliveries(ctx, instance.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range webDeliveries {
		if delivery.ConversationID == groupConversation.ID && delivery.SemanticPayload["turn_id"] == webTurn.ID {
			webReplyRouted = true
			break
		}
	}
	if webReplyRouted {
		t.Fatal("Web-originated final reply was projected to the bound group chat")
	}
	secondSender := dm
	secondSender.RequestID = "group-request-second-sender"
	secondSender.ExternalEventID = "group-event-second-sender"
	secondSender.ChatType, secondSender.ExternalChatID, secondSender.ExternalSenderID, secondSender.MentionedBot = "group", "group-a", "another-user", true
	secondSender.ChatDisplayName, secondSender.SenderDisplayName = "研发群", "李四"
	secondSender.ExternalMessageID = "group-message-second-sender"
	clock := time.Now().UTC()
	service.now = func() time.Time { return clock }
	if _, _, err := service.ReceiveInbound(ctx, claims, secondSender); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	tasks, _ = database.ListTasks(ctx, instance.HostProjectID)
	if len(tasks) != 3 {
		t.Fatalf("bound legacy group created a replacement host task: %#v", tasks)
	}
	routedLegacy, err := database.ActiveChannelTaskRoute(ctx, groupConversation.ID)
	if err != nil || routedLegacy.TargetTaskID != target.ID {
		t.Fatalf("legacy group route was not reused: %#v err=%v", routedLegacy, err)
	}
	page, err := database.ConversationPageForAgent(ctx, target.ID, "main", 0, 0, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	foundSecondSender := false
	for _, item := range page.Items {
		channelContext, _ := item.Payload["channel_context"].(map[string]any)
		actor, _ := channelContext["actor"].(map[string]any)
		if actor["display_name"] == "李四" {
			foundSecondSender = true
		}
		if _, exposed := channelContext["external_message_id"]; exposed {
			t.Fatal("raw provider message ID leaked into Task conversation payload")
		}
	}
	if !foundSecondSender {
		t.Fatalf("routed conversation did not retain per-message actor: %#v", page.Items)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, activeErr := database.ActiveTurn(ctx, target.ID); errors.Is(activeErr, sql.ErrNoRows) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	deliveries, err := database.ChannelDeliveries(ctx, instance.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range deliveries {
		if delivery.ConversationID == groupConversation.ID &&
			delivery.Target["reply_message_id"] == "group-message-second-sender" {
			t.Fatalf("ordinary Main final was automatically projected into the routed group: %#v", delivery)
		}
	}
	// Unbinding must return the conversation to the most recently bound
	// non-terminal channel-owned Task, instead of falling back to the original
	// host and creating another continuation. Build that history explicitly: a
	// channel-owned Task in the instance host Project, bound and then released,
	// while an ordinary Task still holds the active route.
	historical, err := appService.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: instance.HostProjectID, WorkspaceID: instance.HostWorkspaceID,
		Title: "历史群聊任务", Request: "historical channel task",
		Isolation: "inplace", Backend: model.Backend, ModelSource: model.Source,
		ModelID: model.ID, WireModel: model.WireModel,
		Filesystem: "read-only", Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "enabled",
		AllowSystemProject: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ActivateOwnerChannelTaskRoute(ctx, instance.ID, groupConversation.ID, historical.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	historicalRoute, err := database.ActiveChannelTaskRouteForTask(ctx, historical.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.ExitOwnerChannelTaskRoute(ctx, historicalRoute.ID, historical.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	rebound, err := service.BindTaskChannelRoute(ctx, owner.ID, target.ID, groupConversation.ID, BindTaskChannelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	groupRoute = rebound.Route
	beforeUnbind, err := database.ChannelConversation(ctx, groupConversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if beforeUnbind.HostTaskID == historical.ID {
		t.Fatalf("historical task unexpectedly hosted before unbind: %#v", beforeUnbind)
	}
	if err := service.UnbindTaskChannelRoute(ctx, owner.ID, target.ID, groupRoute.ID); err != nil {
		t.Fatal(err)
	}
	afterUnbind, err := database.ChannelConversation(ctx, groupConversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterUnbind.HostTaskID != historical.ID {
		t.Fatalf("unbind did not adopt the latest non-terminal channel task: host=%s want=%s", afterUnbind.HostTaskID, historical.ID)
	}
	if _, err := database.ActiveChannelTaskRoute(ctx, groupConversation.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unbind left an active route: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		active := false
		for _, task := range tasks {
			if turn, turnErr := database.ActiveTurn(ctx, task.ID); turnErr == nil && turn.ID != "" {
				active = true
				break
			}
		}
		if !active {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	dmTurns, err := database.ListTurns(ctx, conversation.HostTaskID)
	if err != nil || len(dmTurns) == 0 {
		t.Fatalf("dm turns=%#v err=%v", dmTurns, err)
	}
	prompt := dmTurns[len(dmTurns)-1].PromptSnapshot
	if !strings.Contains(prompt, "private AHA channel assistant") || !strings.Contains(prompt, "channel-context.json") {
		t.Fatalf("channel prompt route missing: %s", prompt)
	}
	if strings.Contains(prompt, "owner-open") || strings.Contains(prompt, "chat-owner") {
		t.Fatal("raw provider identity leaked into prompt")
	}

	summaries, err := service.OwnerConversationSummaries(ctx, owner.ID, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, summary := range summaries {
		kinds[summary.EndpointKind] = true
		if summary.InboundCount == 0 || summary.LastInboundState == "" {
			t.Fatalf("conversation summary missing inbound activity: %#v", summary)
		}
	}
	if !kinds[domain.ChannelEndpointAssistantDM] || !kinds[domain.ChannelEndpointGroupDigitalHuman] {
		t.Fatalf("conversation summaries did not include both endpoints: %#v", summaries)
	}
}

func knowledgeEntryPresent(entries []domain.KnowledgeEntry, id string) bool {
	for _, entry := range entries {
		if entry.ID == id {
			return true
		}
	}
	return false
}

// gatedExecutor reports the Task of every Turn it starts and then holds that
// Turn until the Service cancels it during shutdown. This removes the
// asynchronous Turn completion that otherwise races the test's own Task status
// updates.
type gatedExecutor struct {
	started chan string
}

func (e *gatedExecutor) Execute(ctx context.Context, request app.ExecutionRequest, _ func(app.ExecutionEvent)) (app.ExecutionResult, error) {
	select {
	case e.started <- request.Task.ID:
	default:
	}
	<-ctx.Done()
	return app.ExecutionResult{}, ctx.Err()
}

func waitForExecutorStart(t *testing.T, started <-chan string, taskID string) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		select {
		case got := <-started:
			if got == taskID {
				return
			}
		case <-deadline:
			t.Fatalf("Turn for Task %s did not start", taskID)
		}
	}
}

// The continuation helper must keep a finished Task from swallowing a
// redelivery, and it still serves a completed channel-host Task. Production
// workers normally release a routed Task's channel as soon as it is terminal;
// this fixture exercises the helper directly without starting that worker.
func TestCompletedChannelTaskContinuesInNewTask(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	// Cleanup is LIFO: the app Service shuts its Turn workers down first, then the
	// database closes, and only then does t.TempDir() remove the directory.
	t.Cleanup(func() { _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(dataDir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	owner := domain.Owner{ID: "owner-continue", Username: "owner", PasswordHash: "hash", CreatedAt: now}
	if err := database.CreateOwner(ctx, owner); err != nil {
		t.Fatal(err)
	}
	provider := domain.Provider{ID: "provider-continue", Name: "Stub", AuthStyle: "none", CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertProvider(ctx, provider); err != nil {
		t.Fatal(err)
	}
	env := domain.EnvGroup{ID: "env-continue", Name: "Stub", ProviderID: provider.ID, Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	model := domain.Model{ID: "model-continue", DisplayName: "Stub", ProviderID: provider.ID, Source: "provider", Backend: "stub", WireModel: "stub", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	plugin := domain.ChannelPlugin{ID: "feishu", ProviderKey: "feishu", DisplayName: "飞书", ManifestVersion: 1, PackageVersion: "1", ProtocolMin: 1, ProtocolMax: 1, ExecutablePath: "test", ExecutableSHA256: "test", Manifest: map[string]any{}, InstallState: "installed", Enabled: true, Revision: 1, DiscoveredAt: now, UpdatedAt: now}
	if err := database.UpsertChannelPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	// The channel helper starts real background Turns. Keep every Turn it starts
	// alive for the duration of the test so the Task status changes below are not
	// racing an asynchronous Turn completion; Shutdown cancels them during
	// cleanup before the database and temp directory go away.
	executor := &gatedExecutor{started: make(chan string, 16)}
	appService := app.NewService(database, secretStore, executor)
	t.Cleanup(func() { _ = appService.Shutdown(context.Background()) })
	service := New(Config{Store: database, App: appService, Secrets: secretStore, DataDir: dataDir, RuntimeDevice: "device-local"})
	instance, err := service.CreateInstance(ctx, owner.ID, plugin.ID, "Continue", "create-continue")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "channel-owner-continue", InstanceID: instance.ID, OwnerID: owner.ID, ExternalUserID: "owner-open", Role: "owner", Status: "active", LinkedAt: now}); err != nil {
		t.Fatal(err)
	}
	instance.Status, instance.UpdatedAt = "ready", now
	instance, err = database.UpdateChannelInstance(ctx, instance, instance.Revision)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := service.IssueCapability(ctx, instance.ID, []string{"channel.inbound.write"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := service.AuthenticateCapability(ctx, raw, "channel.inbound.write")
	if err != nil {
		t.Fatal(err)
	}
	dm := domain.ChannelInboundEnvelope{SchemaVersion: 1, RequestID: "req-1", InstanceID: instance.ID, ExternalEventID: "event-1", EventType: "message", OccurredAt: now, ChatType: "p2p", ExternalChatID: "chat-owner", ExternalSenderID: "owner-open", ExternalMessageID: "message-1", Content: "hello"}
	if _, _, err := service.ReceiveInbound(ctx, claims, dm); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	endpoint, err := database.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointAssistantDM)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := service.scopeKey(instance.ID, endpoint.Kind, "channel-owner-continue", "chat-owner", "owner-open")
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := database.ChannelConversationByScope(ctx, endpoint.ID, 1, scope)
	if err != nil {
		t.Fatal(err)
	}
	hostTask, err := database.Task(ctx, conversation.HostTaskID)
	if err != nil {
		t.Fatal(err)
	}
	hostSnapshot, err := database.RuntimeSnapshot(ctx, hostTask.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if hostSnapshot.ReasoningEffort != "high" || hostSnapshot.PermissionsJSON != `{"approval":"never","filesystem":"danger-full-access"}` {
		t.Fatalf("private chat host runtime=%#v", hostSnapshot)
	}
	// The owner explicitly takes over a real Task; that Task is the one that
	// will complete and must not swallow the next message.
	project := domain.Project{ID: "continue-project", Name: "Continue", ProjectType: "folder", DefaultWorkspaceID: "continue-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	workspace := domain.Workspace{ID: "continue-workspace", ProjectID: project.ID, Name: "Continue", Locality: "local", Transport: "native", RootPath: dataDir, Health: "ready", CreatedAt: now, UpdatedAt: now, AgentAPIMode: "global", AgentAPIStatus: "unknown"}
	if err := database.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	target, err := appService.CreateTask(ctx, app.CreateTaskInput{ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Target", Request: "Target", Isolation: "inplace", Backend: model.Backend, ModelSource: model.Source, ModelID: model.ID, WireModel: model.WireModel, Filesystem: "workspace-write", Approval: "never", CollaborationMode: "auto", MaxAgents: 2, KnowledgePolicy: "inherit"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.BindTaskChannelRoute(ctx, owner.ID, target.ID, conversation.ID, BindTaskChannelOptions{}); err != nil {
		t.Fatal(err)
	}
	target.SkillIDs = []string{}
	if err := appService.CompleteTask(ctx, target.ID); err != nil {
		t.Fatal(err)
	}
	next := dm
	next.RequestID, next.ExternalEventID, next.ExternalMessageID, next.Content = "req-2", "event-2", "message-2", "continue please"
	if _, _, err := service.ReceiveInbound(ctx, claims, next); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	route, err := database.ActiveChannelTaskRoute(ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if route.TargetTaskID == target.ID || route.TargetTaskID == "" {
		t.Fatalf("completed task kept the route: %#v", route)
	}
	continuation, err := database.Task(ctx, route.TargetTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if continuation.Status != domain.TaskActive {
		t.Fatalf("continuation status=%s", continuation.Status)
	}
	// Let the continuation Turn reach the executor before the test deletes its
	// model below, so model resolution cannot fail between these two steps.
	waitForExecutorStart(t, executor.started, continuation.ID)
	if legacyID := stableID("task", "channel-continuation", target.ID); continuation.ID == legacyID {
		t.Fatalf("continuation reused the legacy per-finished-task slot: %s", continuation.ID)
	}
	// The continuation carries the finished Task's owner-chosen runtime settings
	// into an equivalent snapshot instead of re-resolving a channel default.
	targetSnapshot, err := database.RuntimeSnapshot(ctx, target.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	continuationSnapshot, err := database.RuntimeSnapshot(ctx, continuation.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if continuationSnapshot.ModelID != targetSnapshot.ModelID || continuationSnapshot.CodexAccountID != targetSnapshot.CodexAccountID || continuationSnapshot.ReasoningEffort != targetSnapshot.ReasoningEffort || continuationSnapshot.PermissionsJSON != targetSnapshot.PermissionsJSON {
		t.Fatalf("continuation snapshot=%#v target snapshot=%#v", continuationSnapshot, targetSnapshot)
	}
	if continuation.CollaborationMode != target.CollaborationMode || continuation.MaxAgents != target.MaxAgents {
		t.Fatalf("continuation lost collaboration settings: %#v", continuation)
	}
	// The triggering message must reach the continuation, not vanish.
	turns, err := database.ListTurns(ctx, continuation.ID)
	if err != nil || len(turns) == 0 {
		t.Fatalf("continuation turns=%#v err=%v", turns, err)
	}
	if !strings.Contains(turns[0].Instruction, "continue please") {
		t.Fatalf("continuation did not receive the message: %q", turns[0].Instruction)
	}
	if turns[0].RuntimeConfigSnapshotID != continuation.RuntimeConfigSnapshotID {
		t.Fatalf("continuation turn snapshot=%s task snapshot=%s", turns[0].RuntimeConfigSnapshotID, continuation.RuntimeConfigSnapshotID)
	}
	if !strings.Contains(continuation.OriginalRequest, target.Code) {
		t.Fatalf("continuation did not explain the predecessor: %q", continuation.OriginalRequest)
	}
	// A redelivery for the same finished Task must reuse the continuation.
	if _, _, err := service.ReceiveInbound(ctx, claims, next); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	tasks, err := database.ListTasks(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("continuation was not idempotent: %#v", tasks)
	}

	// A model can be deleted after the predecessor finished. The continuation
	// must fall back to a current channel runtime instead of dropping the next
	// message with "continuation model is unavailable".
	fallbackEnv := domain.EnvGroup{ID: "env-continue-fallback", Name: "Fallback", ProviderID: provider.ID, Backend: "stub", Revision: 1, Environment: map[string]string{}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertEnvGroup(ctx, fallbackEnv); err != nil {
		t.Fatal(err)
	}
	fallbackModel := domain.Model{ID: "model-continue-fallback", DisplayName: "Fallback", ProviderID: provider.ID, Source: "provider", Backend: "stub", WireModel: "stub-fallback", DefaultEnvGroupID: fallbackEnv.ID, CreatedAt: now, UpdatedAt: now}
	if err := database.UpsertModel(ctx, fallbackModel); err != nil {
		t.Fatal(err)
	}
	if err := database.DeleteModel(ctx, model.ID); err != nil {
		t.Fatal(err)
	}
	currentContinuation, err := database.Task(ctx, continuation.ID)
	if err != nil {
		t.Fatal(err)
	}
	completionTime := time.Now().UTC().Format(time.RFC3339Nano)
	if err := database.UpdateTaskStatus(ctx, continuation.ID, currentContinuation.Status, domain.TaskCompleted, completionTime, completionTime); err != nil {
		t.Fatal(err)
	}
	next.RequestID, next.ExternalEventID, next.ExternalMessageID, next.Content = "req-3", "event-3", "message-3", "fallback please"
	if _, _, err := service.ReceiveInbound(ctx, claims, next); err != nil {
		t.Fatal(err)
	}
	if err := service.processInboundBatch(ctx); err != nil {
		t.Fatal(err)
	}
	route, err = database.ActiveChannelTaskRoute(ctx, conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	fallbackContinuation, err := database.Task(ctx, route.TargetTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if fallbackContinuation.ID == continuation.ID || fallbackContinuation.Status != domain.TaskActive {
		t.Fatalf("fallback continuation=%#v", fallbackContinuation)
	}
	fallbackSnapshot, err := database.RuntimeSnapshot(ctx, fallbackContinuation.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if fallbackSnapshot.ModelID != fallbackModel.ID || fallbackSnapshot.WireModel != fallbackModel.WireModel {
		t.Fatalf("fallback snapshot=%#v", fallbackSnapshot)
	}
	if fallbackSnapshot.PermissionsJSON != continuationSnapshot.PermissionsJSON {
		t.Fatalf("fallback lost predecessor permissions: %#v", fallbackSnapshot)
	}

	// A routed Task reaching completed/cancelled must release the conversation
	// so the next message returns to the channel's own default Task.
	currentFallback, err := database.Task(ctx, fallbackContinuation.ID)
	if err != nil {
		t.Fatal(err)
	}
	terminalTime := time.Now().UTC().Format(time.RFC3339Nano)
	if err := database.UpdateTaskStatus(ctx, fallbackContinuation.ID, currentFallback.Status, domain.TaskCompleted, terminalTime, terminalTime); err != nil {
		t.Fatal(err)
	}
	if err := service.reconcileTerminalTaskRoutes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ActiveChannelTaskRoute(ctx, conversation.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("terminal task kept the channel route: %v", err)
	}

	// A finished private-chat host Task is a system-managed task, so its
	// continuation uses the owner's current defaults instead of inheriting the
	// legacy read-only runtime.
	hostTask, err = database.Task(ctx, conversation.HostTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if hostTask.Status != domain.TaskCompleted {
		terminalTime = time.Now().UTC().Format(time.RFC3339Nano)
		if err := database.UpdateTaskStatus(ctx, hostTask.ID, hostTask.Status, domain.TaskCompleted, terminalTime, terminalTime); err != nil {
			t.Fatal(err)
		}
	}
	continuedHost, err := service.continueFinishedChannelTask(ctx, instance, conversation, domain.ChannelEndpointAssistantDM, hostTask, "private-host-continuation", domain.ChannelTaskRoute{})
	if err != nil {
		t.Fatal(err)
	}
	continuedHostSnapshot, err := database.RuntimeSnapshot(ctx, continuedHost.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if continuedHostSnapshot.ReasoningEffort != "high" || continuedHostSnapshot.PermissionsJSON != `{"approval":"never","filesystem":"danger-full-access"}` {
		t.Fatalf("private chat continuation runtime=%#v", continuedHostSnapshot)
	}
}
