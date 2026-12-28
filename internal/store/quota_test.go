package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestQuotaUpgradeAndIdentity(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "quota.db")
	open := func() *Store {
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := open()
	now := time.Now().UTC()
	a := domain.AgyAccount{ID: "a", Email: "a@example.test", CredentialRef: "a", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}
	b := a
	b.ID, b.Email, b.CredentialRef = "b", "b@example.test", "b"
	must(db.InsertAgyAccount(ctx, a))
	must(db.InsertAgyAccount(ctx, b))
	quota := func(f float64) domain.AgyUsage {
		return domain.AgyUsage{CheckedAt: now, Groups: []domain.AgyUsageGroup{{Name: "Gemini Models", Weekly: &domain.AgyUsageWindow{RemainingFraction: &f, ResetTime: &now}}}}
	}
	// Rebuild the v217 layout, including the single local result.
	_, err := db.db.ExecContext(ctx, dropAgyUsageByAccountSQL)
	must(err)
	_, err = db.db.ExecContext(ctx, "INSERT INTO agy_local_usage VALUES(1,?,?)", a.Email, encodeJSON(quota(.1)))
	must(err)
	// Neither a second local slot nor the managed cache column existed at v217.
	if _, err := db.db.ExecContext(ctx, "INSERT INTO agy_local_usage VALUES(2,?,?)", b.Email, encodeJSON(quota(.2))); err == nil {
		t.Fatal("pre-v218 fixture accepted two local logins")
	}
	var version, columns int
	must(db.db.QueryRowContext(ctx, `SELECT max(version), (SELECT count(*) FROM pragma_table_info('agy_accounts') WHERE name='usage_json') FROM schema_migrations`).Scan(&version, &columns))
	if version != 217 || columns != 0 {
		t.Fatal("pre-v218 fixture retained newer schema")
	}
	must(db.Close())
	db = open()
	if migrationVersionCount(t, db, 218) != 1 {
		t.Fatal("missing v218")
	}
	old, err := db.AgyAccount(ctx, a.ID)
	if err != nil || old.Usage != nil {
		t.Fatal("local quota leaked into managed row")
	}
	must(db.SaveAgyLocalUsage(ctx, domain.AgyLocalUsage{Email: b.Email, Usage: quota(.2)}))
	must(db.SaveAgyManagedUsage(ctx, b, quota(.8)))
	must(db.SaveAgyManagedUsage(ctx, a, quota(0)))
	if err = db.SaveAgyManagedUsage(ctx, a, quota(.9)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("accepted stale probe")
	}
	must(db.Close())
	db = open()
	for i, row := range []domain.AgyAccount{a, b} {
		local, err := db.AgyLocalUsageForLogin(ctx, row.Email)
		if err != nil || !reflect.DeepEqual(local.Usage, quota([]float64{.1, .2}[i])) {
			t.Fatal("local quota changed after switch")
		}
		item, err := db.AgyAccount(ctx, row.ID)
		want := quota([]float64{0, .8}[i])
		if err != nil || !reflect.DeepEqual(item.Usage, &want) || !item.UpdatedAt.Equal(now) || !item.LastUsedAt.IsZero() {
			t.Fatal("managed quota or metadata changed on reopen")
		}
	}
	stale, err := db.AgyAccount(ctx, a.ID)
	must(err)
	_, err = db.MarkAgyAccountForDeletion(ctx, a.ID)
	must(err)
	must(db.FinishAgyAccountDeletion(ctx, a.ID))
	a.ID = "new"
	must(db.InsertAgyAccount(ctx, a))
	if err = db.SaveAgyManagedUsage(ctx, stale, quota(.9)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("deleted row accepted a late result")
	}
	saved, err := db.AgyAccount(ctx, a.ID)
	if err != nil || saved.Usage != nil {
		t.Fatal("recreated row inherited managed quota")
	}
}

func TestQuotaRejectsLateReplies(t *testing.T) {
	db := openDataRetentionTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	stale := func(err error) {
		t.Helper()
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("accepted stale result", err)
		}
	}
	// Same email across providers. Deliver account B before A in both.
	for i, id := range []string{"b", "a"} {
		email := id + "@example.test"
		c := domain.CodexAccount{ID: id, Email: email, CredentialRef: id, AccountID: id, CreatedAt: now, UpdatedAt: now, Status: "ready"}
		d := domain.ClaudeAccount{ID: id, Email: email, OrgName: "first", CredentialRef: id, CreatedAt: now, UpdatedAt: now, Status: "ready"}
		must(db.UpsertCodexAccount(ctx, c))
		must(db.InsertClaudeAccount(ctx, d))
		next := c
		next.Usage = &domain.CodexUsage{ResetCreditsAvailable: i + 1}
		next.UsageUpdatedAt, next.UpdatedAt = now.Add(time.Second), now.Add(time.Second)
		must(db.UpdateCodexRefresh(ctx, c, next))
		window := &domain.ClaudeAccountUsage{FiveHour: &domain.ClaudeUsageWindow{RemainingPercent: float64(i + 10)}}
		must(db.UpdateClaudeUsageIfCurrent(ctx, d, window, "", "", now))
		stale(db.UpdateCodexRefresh(ctx, c, c))
		stale(db.UpdateClaudeUsageIfCurrent(ctx, d, nil, "late", "", now))
	}
	for i, id := range []string{"b", "a"} {
		c, err := db.CodexAccount(ctx, id)
		must(err)
		d, err := db.ClaudeAccount(ctx, id)
		must(err)
		if c.Usage == nil || c.Usage.ResetCreditsAvailable != i+1 || d.Usage == nil || d.Usage.FiveHour.RemainingPercent != float64(i+10) || d.UsageError != "" {
			t.Fatal("crossed quota identities")
		}
		next := d
		next.OrgName = "second"
		must(db.ReplaceClaudeAccountCredential(ctx, next))
		stale(db.UpdateClaudeUsageIfCurrent(ctx, d, d.Usage, "", "", now))
		changed, err := db.ClaudeAccount(ctx, id)
		if err != nil || changed.Usage != nil || changed.UsageUpdatedAt != "" {
			t.Fatal("inherited another organization's quota")
		}
		must(db.DeleteCodexAccount(ctx, id))
		replacement := domain.CodexAccount{ID: id, Email: c.Email, CredentialRef: id, AccountID: id, CreatedAt: now.Add(time.Minute), UpdatedAt: now.Add(time.Minute), Status: "ready"}
		must(db.UpsertCodexAccount(ctx, replacement))
		stale(db.UpdateCodexRefresh(ctx, c, c))
		fresh, err := db.CodexAccount(ctx, id)
		if err != nil || fresh.Usage != nil {
			t.Fatal("recreated Codex account inherited quota")
		}
		_, err = db.MarkClaudeAccountForDeletion(ctx, id)
		must(err)
		must(db.FinishClaudeAccountDeletion(ctx, id))
		next.ID = "new-" + id
		next.CredentialRef = next.ID
		must(db.InsertClaudeAccount(ctx, next))
		stale(db.UpdateClaudeUsageIfCurrent(ctx, changed, d.Usage, "", "", now))
		freshClaude, err := db.ClaudeAccount(ctx, next.ID)
		if err != nil || freshClaude.Usage != nil {
			t.Fatal("recreated Claude account inherited quota")
		}
	}
}
