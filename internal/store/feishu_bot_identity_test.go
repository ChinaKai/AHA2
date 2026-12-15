package store

import (
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestFeishuBotIdentityBinding(t *testing.T) {
	f := newMultiGroupFixture(t)
	db, ctx := f.database, f.ctx
	const old = "ou_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const current = "ou_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	load := func(id string) domain.ChannelInstance {
		t.Helper()
		instance, err := db.ChannelInstance(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return instance
	}
	check := func(i domain.ChannelInstance, want string) {
		t.Helper()
		if got, err := db.FeishuBotOpenID(ctx, i); err != nil || got != want {
			t.Fatalf("bot identity mismatch for %s, err=%v", i.Name, err)
		}
	}
	observe := func(id, bot string) {
		t.Helper()
		if err := db.UpdateChannelInstanceHealth(ctx, id, "ready", "", f.now, map[string]string{
			"runtime_bot_open_id": bot, "runtime_bot_provider_display_name": "same name",
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, i := range []domain.ChannelInstance{f.instanceA, f.instanceB} {
		exec(`UPDATE channel_instances SET app_id='cli_test',credential_configured=1,credential_ref='mock' WHERE id=?`, i.ID)
		if _, err := db.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{
			ID: domain.NewID("owner"), InstanceID: i.ID, OwnerID: i.OwnerID, ExternalUserID: "owner", LinkedAt: f.now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	a, b := load(f.instanceA.ID), load(f.instanceB.ID)
	// Deployed data predates the scope marker. A failed startup heartbeat
	// must leave the binding usable, with no webhook or new online lookup.
	exec(`UPDATE channel_instances SET config_json=json_set(config_json,'$.runtime_bot_open_id',?) WHERE id=?`, old, a.ID)
	observe(a.ID, "")
	check(load(a.ID), old)
	check(b, "")
	// Settings read before the heartbeat may not restore the previous ID.
	stale := load(a.ID)
	observe(a.ID, current)
	stale.Config["runtime_bot_scope"] = "forged"
	if _, err := db.UpdateChannelInstance(ctx, stale, stale.Revision); err != nil {
		t.Fatal(err)
	}
	a = load(a.ID)
	check(a, current)
	exec(`UPDATE channel_instances SET config_json=(SELECT config_json FROM channel_instances WHERE id=?) WHERE id=?`, a.ID, b.ID)
	check(b, "")
	for _, column := range []string{"app_id", "provider_tenant_id"} {
		exec(`UPDATE channel_instances SET `+column+`='changed' WHERE id=?`, a.ID)
		check(load(a.ID), "")
		exec(`UPDATE channel_instances SET app_id='cli_test',provider_tenant_id='' WHERE id=?`, a.ID)
	}
	a.AppID = "replacement"
	a, err := db.UpdateChannelInstance(ctx, a, a.Revision)
	if err != nil {
		t.Fatal(err)
	}
	check(a, "")
	if a.Config["runtime_bot_open_id"] != nil || a.Config["runtime_bot_provider_display_name"] != nil {
		t.Fatal("application replacement retained bot identity")
	}
	observe(a.ID, current)
	if err := db.ResetChannelExternalBinding(ctx, a.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if load(a.ID).Config["runtime_bot_open_id"] != nil {
		t.Fatal("external reset retained bot identity")
	}
	// An old core could leave this field behind after a reset and a new scan.
	exec(`UPDATE channel_instances SET config_json=json_set(config_json,'$.runtime_bot_open_id',?) WHERE id=?`, old, a.ID)
	if _, err := db.BindChannelOwnerIdentity(ctx, domain.ChannelIdentityLink{ID: "next-owner", InstanceID: a.ID, OwnerID: a.OwnerID, ExternalUserID: "other", LinkedAt: f.now}); err != nil {
		t.Fatal(err)
	}
	check(load(a.ID), "")
	observe(a.ID, current)
	check(load(a.ID), current)
	reset, _, err := db.ResetChannelBinding(ctx, a.ID, a.OwnerID, a.Revision, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if reset.Config["runtime_bot_open_id"] != nil || reset.Config["runtime_bot_scope"] != nil {
		t.Fatal("binding reset retained bot identity")
	}
	check(reset, "")
}
