package store

import "testing"

const dropFeishuOwnerWakeSQL = `
 ALTER TABLE channel_feishu_groups DROP COLUMN wake_on_owner_mention;
 DELETE FROM schema_migrations WHERE version=220;`

func TestFeishuOwnerWakeMigrationFromV219(t *testing.T) {
	f := newMultiGroupFixture(t)
	i, chat := f.instanceA, f.groupA1.ExternalChatID
	if _, _, err := f.database.SetFeishuGroupReception(f.ctx, i.ID, i.OwnerID, chat, true, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetFeishuGroupTopicWakeMode(f.ctx, i.ID, i.OwnerID, chat, "mention"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, dropFeishuOwnerWakeSQL); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := f.database.db.QueryRowContext(f.ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&version); err != nil || version != 219 {
		t.Fatalf("legacy v%d: %v", version, err)
	}
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		db, err := Open(f.ctx, f.path)
		if err != nil {
			t.Fatal(err)
		}
		g, err := scanFeishuGroup(db.db.QueryRowContext(f.ctx, `SELECT `+feishuGroupColumns+` FROM channel_feishu_groups WHERE instance_id=? AND chat_id=?`, i.ID, chat))
		if err != nil || g.WakeOnOwnerMention || !g.ReceiveAllMessages || g.TopicWakeMode != "mention" || migrationVersionCount(t, db, 220) != 1 {
			t.Fatalf("upgrade: %+v %v", g, err)
		}
		if _, err := db.db.ExecContext(f.ctx, `UPDATE channel_feishu_groups SET wake_on_owner_mention=2`); err == nil {
			t.Fatal("expected boolean constraint")
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFeishuOwnerWakeMigrationExistingColumn(t *testing.T) {
	f := newMultiGroupFixture(t)
	i, chat := f.instanceA, f.groupA1.ExternalChatID
	if _, _, err := f.database.SetFeishuGroupReception(f.ctx, i.ID, i.OwnerID, chat, true, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `UPDATE channel_feishu_groups SET wake_on_owner_mention=1 WHERE instance_id=? AND chat_id=?`, i.ID, chat); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.db.ExecContext(f.ctx, `DELETE FROM schema_migrations WHERE version=220`); err != nil {
		t.Fatal(err)
	}
	db := reopenAfterMigration(t, f.database, f.path)
	defer db.Close()
	var enabled bool
	if err := db.db.QueryRowContext(f.ctx, `SELECT wake_on_owner_mention FROM channel_feishu_groups WHERE instance_id=? AND chat_id=?`, i.ID, chat).Scan(&enabled); err != nil || !enabled || migrationVersionCount(t, db, 220) != 1 {
		t.Fatalf("existing column migration: enabled=%v err=%v", enabled, err)
	}
}
