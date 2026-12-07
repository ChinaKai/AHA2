package channel

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestResolveFeishuOnboardingSelectionAddsRequiredAndMenuCardScopes(t *testing.T) {
	t.Parallel()
	instance := domain.ChannelInstance{CredentialConfigured: true, Config: map[string]any{
		"channel_permission_ids": []any{"messages_core", "cards"},
	}}
	plugin := domain.ChannelPlugin{ProviderKey: "feishu"}
	selection, err := resolveOnboardingSelection(
		instance, plugin,
		[]string{"messages_core", "media"},
	)
	if err != nil {
		t.Fatal(err)
	}
	permissions := sliceSet(selection.PermissionIDs)
	if !permissions["messages_core"] || !permissions["media"] || !permissions["cards"] {
		t.Fatalf("permissions=%#v", selection.PermissionIDs)
	}
	if permissions["group_messages"] || permissions["chat_members"] || permissions["app_menu_maintenance"] {
		t.Fatalf("unselected permissions leaked: %#v", selection.PermissionIDs)
	}
	scopes := sliceSet(selection.TenantScopes)
	for _, required := range []string{
		"im:message.p2p_msg:readonly", "im:message:readonly", "im:message:send_as_bot",
		"application:bot.basic_info:read", "im:resource", "cardkit:card:write",
	} {
		if !scopes[required] {
			t.Fatalf("required scope %s missing from %#v", required, selection.TenantScopes)
		}
	}
	if scopes["im:message.group_at_msg:readonly"] {
		t.Fatalf("group scope was not selected: %#v", selection.TenantScopes)
	}
	if got := strings.Join(selection.RequestScopes, ","); got != "im:resource" {
		t.Fatalf("only the new media scope should be requested: %#v", selection.RequestScopes)
	}
}

func TestResolveFeishuOnboardingSelectionRejectsUnknownOptions(t *testing.T) {
	t.Parallel()
	instance := domain.ChannelInstance{CredentialConfigured: true}
	plugin := domain.ChannelPlugin{ProviderKey: "feishu"}
	if _, err := resolveOnboardingSelection(instance, plugin, []string{"unknown"}); err == nil {
		t.Fatal("unknown permission was accepted")
	}
}

func TestFeishuReactionScopeForRegistrationAndReauthorization(t *testing.T) {
	plugin := domain.ChannelPlugin{ProviderKey: "feishu"}
	const scope = "im:message.reactions:write_only"
	fresh, err := resolveOnboardingSelection(domain.ChannelInstance{}, plugin, nil)
	if err != nil || !slices.Contains(fresh.RequestScopes, scope) {
		t.Fatalf("new app reaction scope: %#v, %v", fresh, err)
	}
	existing := domain.ChannelInstance{CredentialConfigured: true}
	current, err := resolveOnboardingSelection(existing, plugin, nil)
	if err != nil || slices.Contains(current.TenantScopes, scope) {
		t.Fatalf("legacy app inferred a reaction grant: %#v, %v", current, err)
	}
	selected, err := resolveOnboardingSelection(existing, plugin, append(current.PermissionIDs, "message_reactions"))
	if err != nil || !slices.Equal(selected.RequestScopes, []string{scope}) {
		t.Fatalf("incremental reaction scope: %#v, %v", selected, err)
	}
}

func TestFeishuSensitiveGroupScopesAreOptIn(t *testing.T) {
	t.Parallel()
	plugin := domain.ChannelPlugin{ProviderKey: "feishu"}
	for _, existing := range []bool{false, true} {
		instance := domain.ChannelInstance{ProviderKey: "feishu", CredentialConfigured: existing}
		defaults, err := resolveOnboardingSelection(instance, plugin, nil)
		if err != nil {
			t.Fatal(err)
		}
		selected, err := resolveOnboardingSelection(instance, plugin, []string{domain.FeishuFullGroupPermission})
		if err != nil {
			t.Fatal(err)
		}
		for _, scope := range []string{"im:message.group_msg", "im:message.group_msg.include_bot:read"} {
			if sliceSet(defaults.TenantScopes)[scope] || !sliceSet(selected.RequestScopes)[scope] {
				t.Fatalf("scope %s defaults=%v selected=%v", scope, defaults, selected)
			}
		}
	}
	for _, definition := range feishuPermissionCatalog {
		if definition.ID == domain.FeishuFullGroupPermission {
			if !definition.Sensitive || definition.Required || feishuPermissionCatalogVersion != 8 {
				t.Fatalf("unexpected sensitive permission %#v", definition)
			}
			return
		}
	}
	t.Fatal("group permission missing")
}

func TestFeishuGroupAllowlistRequiresExplicitPermission(t *testing.T) {
	ctx := context.Background()
	service, instance, claims := mediaTestService(t)
	syncTestFeishuGroups(t, service, claims, "oc_allowed")
	setTestGroupReception(t, service, instance, "oc_allowed", true)
	allowlist := []string{"oc_allowed"}
	for _, tt := range []struct {
		name        string
		permissions any
		want        []string
	}{
		{name: "legacy configuration"},
		{name: "mention permission only", permissions: []any{"group_messages"}},
		{name: "full reception granted", permissions: []any{domain.FeishuFullGroupPermission}, want: allowlist},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]any{}
			if tt.permissions != nil {
				config["channel_permission_ids"] = tt.permissions
			}
			instance.Config = config
			if got, err := service.store.FeishuGroupMessageAllowlist(ctx, instance); err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("effective group allowlist = %v, want %v, err=%v", got, tt.want, err)
			}
		})
	}
}

func TestResolveFeishuCloudDocumentReadScopes(t *testing.T) {
	t.Parallel()
	selection, err := resolveOnboardingSelection(
		domain.ChannelInstance{CredentialConfigured: true, Config: map[string]any{
			"channel_permission_ids": []any{"messages_core", "cards"},
		}},
		domain.ChannelPlugin{ProviderKey: "feishu"},
		[]string{"messages_core", "cloud_docs_read"},
	)
	if err != nil {
		t.Fatal(err)
	}
	scopes := sliceSet(selection.TenantScopes)
	for _, scope := range []string{"wiki:node:read", "docx:document:readonly"} {
		if !scopes[scope] {
			t.Fatalf("cloud document scope %s missing from %#v", scope, selection.TenantScopes)
		}
	}
	if got := strings.Join(selection.RequestScopes, ","); got != "wiki:node:read,docx:document:readonly" {
		t.Fatalf("cloud document request scopes=%#v", selection.RequestScopes)
	}
}

func TestResolveFeishuCloudDocumentMediaScopeIsOptIn(t *testing.T) {
	t.Parallel()
	plugin := domain.ChannelPlugin{ProviderKey: "feishu"}
	const scope = "docs:document.media:download"
	for _, instance := range []domain.ChannelInstance{
		{},
		{CredentialConfigured: true},
		{CredentialConfigured: true, Config: map[string]any{
			"channel_permission_ids": []string{"messages_core", "cards", "cloud_docs_read"},
		}},
	} {
		selection, err := resolveOnboardingSelection(instance, plugin, nil)
		if err != nil || slices.Contains(selection.TenantScopes, scope) || slices.Contains(selection.RequestScopes, scope) {
			t.Fatalf("media permission was selected by default: %#v, %v", selection, err)
		}
	}
	instance := domain.ChannelInstance{CredentialConfigured: true, Config: map[string]any{
		"channel_permission_ids": []string{"messages_core", "cards", "cloud_docs_read"},
	}}
	selection, err := resolveOnboardingSelection(instance, plugin, []string{"messages_core", "cloud_docs_read", "cloud_docs_media"})
	if err != nil || !slices.Equal(selection.RequestScopes, []string{scope}) {
		t.Fatalf("incremental media selection = %#v, %v", selection, err)
	}
}

func TestResolveFeishuOnboardingSelectionAllowsNoPermissionChanges(t *testing.T) {
	t.Parallel()
	permissionIDs := []string{"messages_core", "group_messages", "cards"}
	selection, err := resolveOnboardingSelection(
		domain.ChannelInstance{CredentialConfigured: true, Config: map[string]any{
			"channel_permission_ids": []any{"messages_core", "group_messages", "cards"},
		}},
		domain.ChannelPlugin{ProviderKey: "feishu"},
		permissionIDs,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(selection.RequestScopes) != 0 {
		t.Fatalf("no-op selection unexpectedly requests scopes: %#v", selection.RequestScopes)
	}
	if got := strings.Join(selection.PermissionIDs, ","); got != strings.Join(permissionIDs, ",") {
		t.Fatalf("no-op selection lost permission IDs: %#v", selection.PermissionIDs)
	}
}

func TestStoredPermissionListMakesFutureCatalogEntriesOptIn(t *testing.T) {
	t.Parallel()
	config := map[string]any{"channel_permission_ids": []any{"messages_core", "media"}}
	enabled := configuredPermissionSet(config)
	if !enabled["messages_core"] || !enabled["media"] {
		t.Fatalf("stored permissions=%#v", enabled)
	}
	if enabled["group_messages"] || enabled["cloud_docs_read"] || !enabled["cards"] || enabled["app_menu_maintenance"] {
		t.Fatalf("future/unselected permissions defaulted on: %#v", enabled)
	}
}

func TestMissingPermissionListTreatsOnlyLegacyCatalogAsEnabled(t *testing.T) {
	t.Parallel()
	enabled := configuredPermissionSet(nil)
	for _, id := range legacyFeishuPermissionIDs() {
		if !enabled[id] {
			t.Fatalf("legacy permission %s was disabled: %#v", id, enabled)
		}
	}
	if enabled["cloud_docs_read"] {
		t.Fatalf("new permission cloud_docs_read was implicitly enabled: %#v", enabled)
	}
}

func TestNewAppRequiresMenuMaintenancePermission(t *testing.T) {
	t.Parallel()
	instance := domain.ChannelInstance{}
	plugin := domain.ChannelPlugin{ProviderKey: "feishu"}
	selection, err := resolveOnboardingSelection(instance, plugin, []string{"messages_core"})
	if err != nil {
		t.Fatal(err)
	}
	if !sliceSet(selection.PermissionIDs)["app_menu_maintenance"] {
		t.Fatalf("new app permission ids=%#v", selection.PermissionIDs)
	}
}

func TestResolveFeishuCloudDocumentWriteScopesRequireOptIn(t *testing.T) {
	t.Parallel()
	plugin := domain.ChannelPlugin{ProviderKey: "feishu"}
	scopes := []string{"docx:document", "docs:document.media:upload"}
	for _, instance := range []domain.ChannelInstance{
		{},
		{CredentialConfigured: true},
		{CredentialConfigured: true, Config: map[string]any{
			"channel_permission_ids": []string{"messages_core", "cards", "cloud_docs_read"},
		}},
	} {
		selection, err := resolveOnboardingSelection(instance, plugin, nil)
		if err != nil || slices.Contains(selection.PermissionIDs, "cloud_docs_write") {
			t.Fatalf("write permission defaulted on: %+v, %v", selection, err)
		}
		for _, scope := range scopes {
			if slices.Contains(selection.TenantScopes, scope) || slices.Contains(selection.RequestScopes, scope) {
				t.Fatalf("write scope %s defaulted on: %+v", scope, selection)
			}
		}
		if !instance.CredentialConfigured {
			continue
		}
		ids := append(selection.PermissionIDs, "cloud_docs_write")
		incremental, err := resolveOnboardingSelection(instance, plugin, ids)
		if err != nil || !slices.Equal(incremental.RequestScopes, scopes) {
			t.Fatalf("incremental write grant = %+v, %v", incremental, err)
		}
	}
}
