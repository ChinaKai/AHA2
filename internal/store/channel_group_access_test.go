package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// v206 deletes the instance-wide channel knowledge rows instead of guessing a
// per-group choice from them, and is idempotent.
func TestChannelGroupAccessMigrationDeletesChannelKnowledgeBindings(t *testing.T) {
	database, ctx, _, instance := createVaultChannelPolicyFixture(t)
	now := timeString(time.Now().UTC())
	project := domain.Project{ID: "project-bound-space", Name: "Bound", ProjectType: "folder", KnowledgePolicy: "enabled", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	// A Project's own library binding is not a channel binding and must
	// survive v206 untouched.
	container := domain.Project{ID: "project-library-container", Name: "Library", ProjectType: "knowledge", KnowledgePolicy: "enabled", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := database.CreateProject(ctx, container); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO knowledge_bindings(consumer_type,consumer_id,space_project_id,created_at,updated_at) VALUES('channel_instance',?,?,?,?)`, []any{instance.ID, project.ID, now, now}},
		{`INSERT INTO knowledge_bindings(consumer_type,consumer_id,space_project_id,created_at,updated_at) VALUES('channel_endpoint',?,?,?,?)`, []any{instance.ID + "::group_digital_human", project.ID, now, now}},
		{`INSERT INTO knowledge_global_bindings(consumer_type,consumer_id,enabled,created_at,updated_at) VALUES('channel_instance',?,1,?,?)`, []any{instance.ID, now, now}},
		{`INSERT OR IGNORE INTO knowledge_libraries(id,container_project_id,name,created_at,updated_at) VALUES('library-kept',?,'Kept',?,?)`, []any{container.ID, now, now}},
		{`INSERT INTO project_knowledge_bindings(library_id,project_id,created_at,updated_at) SELECT id,?,?,? FROM knowledge_libraries WHERE container_project_id=?`, []any{project.ID, now, now, container.ID}},
		{`DELETE FROM schema_migrations WHERE version=206`, nil},
		{`DROP TABLE channel_group_access`, nil},
	} {
		if _, err := database.db.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.migrateChannelGroupAccess(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"knowledge_bindings", "knowledge_global_bindings", "channel_group_access"} {
		var count int
		if err := database.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s rows after v206 = %d err=%v", table, count, err)
		}
	}
	var boundProject, boundCreated string
	if err := database.db.QueryRowContext(ctx, `SELECT b.project_id,b.created_at FROM project_knowledge_bindings b
		JOIN knowledge_libraries l ON l.id=b.library_id WHERE l.container_project_id=?`, container.ID).Scan(&boundProject, &boundCreated); err != nil ||
		boundProject != project.ID || boundCreated != now {
		t.Fatalf("project library binding after v206 = %q/%q err=%v", boundProject, boundCreated, err)
	}
	var bindings int
	if err := database.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_knowledge_bindings`).Scan(&bindings); err != nil || bindings != 1 {
		t.Fatalf("project_knowledge_bindings rows after v206 = %d err=%v", bindings, err)
	}
	var applied int
	if err := database.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version=206`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("v206 recorded %d times err=%v", applied, err)
	}
	if err := database.migrateChannelGroupAccess(ctx); err != nil {
		t.Fatalf("v206 is not idempotent: %v", err)
	}
}

// A group starts with no row (no Workspace, knowledge off). Saving needs the
// owner and a group the instance knows, and the table refuses knowledge
// without a Workspace even when a caller skips the service check.
func TestChannelGroupAccessDefaultsAndGuards(t *testing.T) {
	database, ctx, owner, instance := createVaultChannelPolicyFixture(t)
	now := time.Now().UTC()
	access, err := database.ChannelGroupAccess(ctx, instance.ID, "oc_new")
	if err != nil || access.WorkspaceID != "" || access.KnowledgeEnabled {
		t.Fatalf("default access = %+v err=%v", access, err)
	}
	if _, err := database.SetChannelGroupAccess(ctx, instance.ID, owner.ID, "oc_new", "", false, now); !errors.Is(err, ErrChannelGroupUnknown) {
		t.Fatalf("unknown group error = %v", err)
	}
	if known, err := database.ChannelGroupKnown(ctx, instance.ID, "oc_new"); err != nil || known {
		t.Fatalf("unknown group known=%v err=%v", known, err)
	}
	if err := database.CreateChannelConversation(ctx, domain.ChannelConversation{
		ID: "conversation-access", InstanceID: instance.ID, EndpointID: "endpoint-policy-group", ScopeKeyVersion: 2,
		ScopeKey: "scope-access", ExternalChatID: "oc_new", Status: "active", CreatedAt: now, UpdatedAt: now,
	}, domain.ChannelSession{ID: "session-access", Generation: 1, Mode: "group_qa", Status: "active", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if known, err := database.ChannelGroupKnown(ctx, instance.ID, "oc_new"); err != nil || !known {
		t.Fatalf("active group known=%v err=%v", known, err)
	}
	if _, err := database.SetChannelGroupAccess(ctx, instance.ID, "another-owner", "oc_new", "", false, now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another owner error = %v", err)
	}
	if _, err := database.SetChannelGroupAccess(ctx, instance.ID, owner.ID, "oc_new", "", true, now); err == nil {
		t.Fatal("knowledge without a workspace was stored")
	}
	saved, err := database.SetChannelGroupAccess(ctx, instance.ID, owner.ID, "oc_new", "workspace-x", true, now)
	if err != nil || saved.WorkspaceID != "workspace-x" || !saved.KnowledgeEnabled || saved.UpdatedBy != owner.ID {
		t.Fatalf("saved access = %+v err=%v", saved, err)
	}
	byChat, err := database.ChannelGroupAccessByChat(ctx, instance.ID)
	if err != nil || len(byChat) != 1 || byChat["oc_new"].WorkspaceID != "workspace-x" {
		t.Fatalf("access by chat = %+v err=%v", byChat, err)
	}
}
