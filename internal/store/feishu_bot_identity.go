package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Bind a live observation to the current row in the same UPDATE. Bot IDs
// are never shared, even between instances sharing a tenant's monthly quota.
const botScopeSQL = `json_array(id,plugin_id,app_id,provider_tenant_id,COALESCE(json_extract(config_json,'$.tenant_brand'),''))`
const clearBotIdentitySQL = `json_remove(config_json,'$.runtime_bot_open_id','$.runtime_bot_scope','$.runtime_bot_provider_display_name','$.runtime_bot_display_name')`

// Shared by bootstrap and Webhook wake validation. The outer row is channel_instances i.
const feishuBotBindingSQL = `EXISTS(SELECT 1 FROM channel_identity_links WHERE instance_id=i.id AND role='owner' AND status='active'
		      AND (provider_tenant_id='' OR provider_tenant_id=i.provider_tenant_id))
		  AND CASE WHEN json_type(config_json,'$.runtime_bot_scope') IS NOT NULL
		    THEN json_extract(config_json,'$.runtime_bot_scope')=` + botScopeSQL + `
		    ELSE NOT EXISTS(SELECT 1 FROM channel_identity_links WHERE instance_id=i.id AND role='owner' AND status='revoked')
		     AND NOT EXISTS(SELECT 1 FROM channel_task_routes WHERE instance_id=i.id AND exit_reason IN ('channel binding reset','channel application changed'))
		     AND (SELECT COUNT(*) FROM channel_onboarding_sessions WHERE instance_id=i.id AND mode='register_app' AND status='succeeded')<=1
		  END`

// FeishuBotOpenID returns only the identity of the binding being bootstrapped.
// Older health reports lack a scope. Accept them for an intact binding, but
// never after evidence of a reset or replacement under the same instance ID.
func (s *Store) FeishuBotOpenID(ctx context.Context, instance domain.ChannelInstance) (string, error) {
	if instance.ProviderKey != "feishu" || !instance.OwnerBound || !instance.CredentialConfigured ||
		instance.AppID == "" || instance.CredentialRef == "" || instance.Retired {
		return "", nil
	}
	var id string
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(json_extract(config_json,'$.runtime_bot_open_id'),'')
		FROM channel_instances i
		WHERE i.id=? AND i.plugin_id=? AND i.app_id=? AND i.provider_tenant_id=? AND i.credential_ref=? AND i.credential_configured=1
		  AND i.status IN ('ready','degraded','onboarding') AND i.retired_at=''
		  AND `+feishuBotBindingSQL, instance.ID, instance.PluginID, instance.AppID, instance.ProviderTenantID, instance.CredentialRef).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
