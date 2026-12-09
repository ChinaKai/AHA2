package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestMailTemplateVersionsAreImmutable(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)

	created, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeGlobal, Name: "Release notice",
		Mode:              domain.MailTemplateModeRender,
		Description:       "Initial",
		SubjectTemplate:   "[AHA] v1",
		BodyTextTemplate:  "text v1",
		BodyHTMLTemplate:  "<p>html v1</p>",
		DefaultTo:         []string{"qa@example.com"},
		DefaultCC:         []string{"release@example.com"},
		RequiredVariables: []string{"build.version"},
		CreatedBy:         "owner",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.CurrentVersion != 1 || created.Status != domain.MailTemplateStatusActive {
		t.Fatalf("created template = %+v", created)
	}
	version1, err := database.MailTemplateVersion(ctx, created.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if version1.SubjectTemplate != "[AHA] v1" || version1.BodyTextTemplate != "text v1" ||
		len(version1.RequiredVariables) != 1 {
		t.Fatalf("version 1 = %+v", version1)
	}

	created.SubjectTemplate = "[AHA] v2"
	created.BodyTextTemplate = "text v2"
	created.BodyHTMLTemplate = "<p>html v2</p>"
	created.Description = "Second"
	created.DefaultTo = []string{"qa2@example.com"}
	created.RequiredVariables = []string{"build.version", "package.sha256"}
	updated, err := database.UpdateMailTemplate(ctx, created, 1)
	if err != nil {
		t.Fatal(err)
	}
	if updated.CurrentVersion != 2 || updated.SubjectTemplate != "[AHA] v2" ||
		updated.Description != "Second" || len(updated.RequiredVariables) != 2 {
		t.Fatalf("updated template = %+v", updated)
	}
	if !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("template update did not advance updated_at: %v <= %v", updated.UpdatedAt, created.UpdatedAt)
	}

	versions, err := database.MailTemplateVersions(ctx, created.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 {
		t.Fatalf("versions = %+v", versions)
	}
	if versions[1].SubjectTemplate != "[AHA] v1" || versions[1].BodyHTMLTemplate != "<p>html v1</p>" {
		t.Fatalf("version 1 was rewritten: %+v", versions[1])
	}
	if versions[0].SubjectTemplate != "[AHA] v2" {
		t.Fatalf("version 2 content = %+v", versions[0])
	}
	if !versions[0].CreatedAt.After(versions[1].CreatedAt) {
		t.Fatalf("version 2 created_at %v is not newer than version 1 %v", versions[0].CreatedAt, versions[1].CreatedAt)
	}

	created.SubjectTemplate = "stale"
	if _, err := database.UpdateMailTemplate(ctx, created, 1); !errors.Is(err, ErrMailTemplateVersionConflict) {
		t.Fatalf("stale update error = %v, want ErrMailTemplateVersionConflict", err)
	}

	if err := database.ArchiveMailTemplate(ctx, created.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	archived, err := database.MailTemplate(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if archived.Status != domain.MailTemplateStatusArchived {
		t.Fatalf("archived status = %q", archived.Status)
	}
	archived.SubjectTemplate = "after archive"
	if _, err := database.UpdateMailTemplate(ctx, archived, 2); !errors.Is(err, ErrMailTemplateArchived) {
		t.Fatalf("archived update error = %v, want ErrMailTemplateArchived", err)
	}
	if err := database.ArchiveMailTemplate(ctx, created.ID, time.Now().UTC()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second archive error = %v, want sql.ErrNoRows", err)
	}
}

func TestMailTemplateUpdateRollsBackWhenVersionInsertConflicts(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)

	template, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeGlobal, Name: "Manual version",
		SubjectTemplate: "v1", BodyTextTemplate: "body",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a competing writer that already produced version 2.
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO mail_template_versions(
			template_id,version,subject_template,body_text_template,body_html_template,
			required_variables_json,created_by,created_at
		) VALUES(?,?,?,?,?,?,?,?)`,
		template.ID, 2, "manual v2", "body", "", "[]", "",
		mailTimeString(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}

	template.SubjectTemplate = "store v2"
	_, err = database.UpdateMailTemplate(ctx, template, 1)
	if !errors.Is(err, ErrMailTemplateVersionConflict) {
		t.Fatalf("duplicate version insert error = %v, want ErrMailTemplateVersionConflict", err)
	}
	stored, err := database.MailTemplate(ctx, template.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CurrentVersion != 1 {
		t.Fatalf("current_version after rollback = %d, want 1", stored.CurrentVersion)
	}
	if stored.SubjectTemplate != "v1" {
		t.Fatalf("template content was not rolled back: %q", stored.SubjectTemplate)
	}
	versions, err := database.MailTemplateVersions(ctx, template.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 || versions[0].Version != 2 || versions[0].SubjectTemplate != "manual v2" {
		t.Fatalf("versions after rollback = %+v", versions)
	}
}

func TestMailTemplateConcurrentUpdatesDoNotDuplicateVersions(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)

	template, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeGlobal, Name: "Concurrent",
		SubjectTemplate: "v1", BodyTextTemplate: "body",
	})
	if err != nil {
		t.Fatal(err)
	}

	results := make([]error, 2)
	var wait sync.WaitGroup
	start := make(chan struct{})
	for index := 0; index < 2; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			candidate := template
			candidate.SubjectTemplate = fmt.Sprintf("concurrent v2 %d", index)
			_, err := database.UpdateMailTemplate(ctx, candidate, 1)
			results[index] = err
		}(index)
	}
	close(start)
	wait.Wait()

	successes, conflicts := 0, 0
	for _, result := range results {
		switch {
		case result == nil:
			successes++
		case errors.Is(result, ErrMailTemplateVersionConflict):
			conflicts++
		default:
			t.Fatalf("unexpected concurrent update error: %v", result)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent update results: %d success, %d conflict; want 1/1", successes, conflicts)
	}

	var duplicateCount int
	if err := database.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM mail_template_versions WHERE template_id=? AND version=2`,
		template.ID).Scan(&duplicateCount); err != nil {
		t.Fatal(err)
	}
	if duplicateCount != 1 {
		t.Fatalf("version 2 rows = %d, want exactly 1", duplicateCount)
	}
	stored, err := database.MailTemplate(ctx, template.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CurrentVersion != 2 {
		t.Fatalf("current_version = %d, want 2", stored.CurrentVersion)
	}
	versions, err := database.MailTemplateVersions(ctx, template.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 {
		t.Fatalf("versions = %+v, want 2", versions)
	}
}

func TestMailTemplateConcurrentUpdatesAcrossConnections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "aha2.db")
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	template, err := first.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeGlobal, Name: "Cross connection",
		SubjectTemplate: "v1", BodyTextTemplate: "body",
	})
	if err != nil {
		t.Fatal(err)
	}

	results := make([]error, 2)
	var wait sync.WaitGroup
	start := make(chan struct{})
	for index, store := range []*Store{first, second} {
		wait.Add(1)
		go func(index int, database *Store) {
			defer wait.Done()
			<-start
			candidate := template
			candidate.SubjectTemplate = fmt.Sprintf("cross v2 %d", index)
			_, err := database.UpdateMailTemplate(ctx, candidate, 1)
			results[index] = err
		}(index, store)
	}
	close(start)
	wait.Wait()

	successes, conflicts := 0, 0
	for _, result := range results {
		switch {
		case result == nil:
			successes++
		case errors.Is(result, ErrMailTemplateVersionConflict):
			conflicts++
		default:
			t.Fatalf("unexpected cross-connection update error: %v", result)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("cross-connection updates: %d success, %d conflict; want 1/1", successes, conflicts)
	}
	var duplicates int
	if err := first.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM mail_template_versions WHERE template_id=? AND version=2`,
		template.ID).Scan(&duplicates); err != nil {
		t.Fatal(err)
	}
	if duplicates != 1 {
		t.Fatalf("version 2 rows = %d, want 1", duplicates)
	}
}

func TestMailTemplateScopeAndListing(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)

	if _, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeProject, Name: "Missing project",
		SubjectTemplate: "subject",
	}); err == nil {
		t.Fatal("project template without project_id was accepted")
	}
	global, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeGlobal, ProjectID: "ignored",
		Name: "Global", SubjectTemplate: "subject",
	})
	if err != nil {
		t.Fatal(err)
	}
	if global.ProjectID != "" {
		t.Fatalf("global template project_id = %q, want empty", global.ProjectID)
	}
	projectTemplate, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeProject, ProjectID: "project-1",
		Name: "Project", SubjectTemplate: "subject",
	})
	if err != nil {
		t.Fatal(err)
	}

	globals, err := database.MailTemplates(ctx, domain.MailTemplateScopeGlobal, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(globals) != 1 || globals[0].ID != global.ID {
		t.Fatalf("global templates = %+v", globals)
	}
	projectScoped, err := database.MailTemplates(ctx, domain.MailTemplateScopeProject, "project-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(projectScoped) != 1 || projectScoped[0].ID != projectTemplate.ID {
		t.Fatalf("project templates = %+v", projectScoped)
	}
	otherProject, err := database.MailTemplates(ctx, domain.MailTemplateScopeProject, "project-2", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(otherProject) != 0 {
		t.Fatalf("templates leaked across projects: %+v", otherProject)
	}
}

func TestPurgeMailTemplateOnlyRemovesUnreferencedTemplates(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)
	create := func(name string) domain.MailTemplate {
		t.Helper()
		item, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
			Scope: domain.MailTemplateScopeGlobal, Name: name,
			SubjectTemplate: "subject", BodyTextTemplate: "body",
			RequiredVariables: []string{"build.version"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	versionCount := func(templateID string) int {
		t.Helper()
		var count int
		if err := database.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM mail_template_versions WHERE template_id=?`, templateID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	unreferenced := create("未引用")
	if err := database.PurgeMailTemplate(ctx, unreferenced.ID); err != nil {
		t.Fatalf("purge unreferenced template: %v", err)
	}
	if _, err := database.MailTemplate(ctx, unreferenced.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("template after purge error = %v, want sql.ErrNoRows", err)
	}
	if count := versionCount(unreferenced.ID); count != 0 {
		t.Fatalf("versions after purge = %d, want 0", count)
	}
	if err := database.PurgeMailTemplate(ctx, unreferenced.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second purge error = %v, want sql.ErrNoRows", err)
	}

	taskID, _, _ := createMailTaskFixture(t, database)
	account := createMailAccountFixture(t, database, "purge", "purge@example.com")

	messageReferenced := create("被邮件引用")
	message := createMailMessageFixture(t, database, taskID, account.ID, "purge-message")
	if _, err := database.db.ExecContext(ctx,
		`UPDATE mail_messages SET template_id=? WHERE id=?`, messageReferenced.ID, message.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.PurgeMailTemplate(ctx, messageReferenced.ID); !errors.Is(err, ErrMailTemplateInUse) {
		t.Fatalf("purge message-referenced error = %v, want ErrMailTemplateInUse", err)
	}
	if stored, err := database.MailTemplate(ctx, messageReferenced.ID); err != nil || stored.ID != messageReferenced.ID {
		t.Fatalf("message-referenced template changed: %+v, %v", stored, err)
	}
	if count := versionCount(messageReferenced.ID); count != 1 {
		t.Fatalf("message-referenced versions = %d, want 1", count)
	}
	// The message still points at the same template; a failed purge must not
	// trip SQLite's ON DELETE SET NULL.
	var storedTemplateID string
	if err := database.db.QueryRowContext(ctx,
		`SELECT template_id FROM mail_messages WHERE id=?`, message.ID).Scan(&storedTemplateID); err != nil {
		t.Fatal(err)
	}
	if storedTemplateID != messageReferenced.ID {
		t.Fatalf("message template_id after failed purge = %q, want %q", storedTemplateID, messageReferenced.ID)
	}

	bindingReferenced := create("被绑定引用")
	binding, err := database.CreateMailBinding(ctx, domain.MailBinding{
		ScopeType: domain.MailBindingScopeTask, ScopeID: taskID, AccountID: account.ID,
		DefaultTemplateID: bindingReferenced.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.PurgeMailTemplate(ctx, bindingReferenced.ID); !errors.Is(err, ErrMailTemplateInUse) {
		t.Fatalf("purge binding-referenced error = %v, want ErrMailTemplateInUse", err)
	}
	if _, err := database.MailTemplate(ctx, bindingReferenced.ID); err != nil {
		t.Fatalf("binding-referenced template changed: %v", err)
	}
	if err := database.DeleteMailBinding(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.PurgeMailTemplate(ctx, bindingReferenced.ID); err != nil {
		t.Fatalf("purge after unbind: %v", err)
	}
}

func TestMailTemplateUpdateStrictlyAdvancesFromFutureTimestamp(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)
	created, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeGlobal, Name: "Clock regression",
		SubjectTemplate: "v1", BodyTextTemplate: "text v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Force a timestamp in the future so a plain time.Now() on every platform
	// cannot advance it. The update must still move strictly past it.
	forced := time.Now().UTC().Add(time.Hour)
	if _, err := database.db.ExecContext(ctx,
		`UPDATE mail_templates SET updated_at=? WHERE id=?`, mailTimeString(forced), created.ID); err != nil {
		t.Fatal(err)
	}
	stored, err := database.MailTemplate(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.UpdatedAt.Equal(forced) {
		t.Fatalf("forced updated_at = %v, want %v", stored.UpdatedAt, forced)
	}
	stored.SubjectTemplate = "v2"
	stored.BodyTextTemplate = "text v2"
	updated, err := database.UpdateMailTemplate(ctx, stored, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !updated.UpdatedAt.After(stored.UpdatedAt) {
		t.Fatalf("updated_at did not advance: %v <= %v", updated.UpdatedAt, stored.UpdatedAt)
	}
	if !updated.UpdatedAt.Equal(stored.UpdatedAt.Add(time.Nanosecond)) {
		t.Fatalf("updated_at = %v, want %v", updated.UpdatedAt, stored.UpdatedAt.Add(time.Nanosecond))
	}
	version2, err := database.MailTemplateVersion(ctx, created.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !version2.CreatedAt.Equal(updated.UpdatedAt) {
		t.Fatalf("version 2 created_at = %v, want %v", version2.CreatedAt, updated.UpdatedAt)
	}
}

func TestMailTemplateModeDefaultsAndSnapshots(t *testing.T) {
	ctx := context.Background()
	database := openCurrentSchemaTestStore(t, ctx)

	// New templates default to guide and never persist required variables.
	guide, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeGlobal, Name: "Guide default",
		SubjectTemplate: "示例 {{task.title}}", BodyTextTemplate: "示例正文",
		RequiredVariables: []string{"build.version"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if guide.Mode != domain.MailTemplateModeGuide || len(guide.RequiredVariables) != 0 {
		t.Fatalf("guide default = %+v", guide)
	}
	guideVersion, err := database.MailTemplateVersion(ctx, guide.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if guideVersion.Mode != domain.MailTemplateModeGuide || len(guideVersion.RequiredVariables) != 0 {
		t.Fatalf("guide version = %+v", guideVersion)
	}

	// Explicit render mode keeps the legacy variable shape and is snapshotted.
	render, err := database.CreateMailTemplate(ctx, domain.MailTemplate{
		Scope: domain.MailTemplateScopeGlobal, Name: "Render explicit",
		Mode: domain.MailTemplateModeRender, SubjectTemplate: "{{build.version}}",
		BodyTextTemplate: "body", RequiredVariables: []string{"build.version"},
	})
	if err != nil {
		t.Fatal(err)
	}
	renderVersion, err := database.MailTemplateVersion(ctx, render.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if renderVersion.Mode != domain.MailTemplateModeRender ||
		len(renderVersion.RequiredVariables) != 1 {
		t.Fatalf("render version = %+v", renderVersion)
	}

	// Switching an existing template stores the new mode on the new version and
	// leaves version 1 unchanged.
	render.Mode = domain.MailTemplateModeGuide
	render.SubjectTemplate = "示例主题"
	render.RequiredVariables = []string{"build.version"}
	updated, err := database.UpdateMailTemplate(ctx, render, 1)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Mode != domain.MailTemplateModeGuide || len(updated.RequiredVariables) != 0 {
		t.Fatalf("updated mode = %+v", updated)
	}
	version2, err := database.MailTemplateVersion(ctx, render.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if version2.Mode != domain.MailTemplateModeGuide {
		t.Fatalf("version 2 mode = %q", version2.Mode)
	}
	version1, err := database.MailTemplateVersion(ctx, render.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if version1.Mode != domain.MailTemplateModeRender {
		t.Fatalf("version 1 was rewritten: %+v", version1)
	}
}

func TestMailTemplateModeMigrationDefaultsExistingRowsToRender(t *testing.T) {
	ctx := context.Background()
	database := openMailTestStore(t)

	// Simulate a row written before the mode column existed. The migration uses
	// DEFAULT 'render', so an INSERT that omits mode must read back as render.
	now := mailTimeString(time.Now().UTC())
	if _, err := database.db.ExecContext(ctx, `
		INSERT INTO mail_templates(
			id,scope,project_id,name,description,subject_template,body_text_template,
			body_html_template,default_to_json,default_cc_json,required_variables_json,
			current_version,status,created_by,created_at,updated_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"mail_template_legacy_row", "global", "", "Legacy", "",
		"{{build.version}}", "body", "", "[]", "[]", `["build.version"]`,
		1, "active", "", now, now); err != nil {
		t.Fatal(err)
	}
	legacy, err := database.MailTemplate(ctx, "mail_template_legacy_row")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Mode != domain.MailTemplateModeRender {
		t.Fatalf("legacy row mode = %q, want render", legacy.Mode)
	}
}
