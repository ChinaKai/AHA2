package sync

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/testsqlite"
)

var businessStoreTemplate = testsqlite.NewTemplate(store.Open)

func businessStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := businessStoreTemplate.Open(context.Background(), filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestBusinessExportStripsLocalAndSecretFields(t *testing.T) {
	ctx, db, now := context.Background(), businessStore(t), time.Now().UTC()
	if err := db.CreateProject(ctx, domain.Project{ID: "project-private", Name: "Private", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateKnowledge(ctx, domain.KnowledgeEntry{ID: "k1", Scope: "project", ProjectID: "project-private", Type: "practice", Title: "K", Body: "body", Revision: 2, SourceTaskID: "task-private", SourceTurnID: "turn-private", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateKnowledge(ctx, domain.KnowledgeEntry{ID: "k-navigation", Scope: "project", ProjectID: "project-private", Type: "navigation", Title: "Map", Body: "navigation", Revision: 1, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSkill(ctx, domain.Skill{ID: "s1", Scope: "project", ProjectID: "project-private", Name: "demo", Description: "demo skill", Instructions: "instructions", Version: 1, Status: "active", Enabled: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	skill, err := db.Skill(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.UpdateSkillPackage(ctx, skill, 1, []domain.SkillFile{{Path: "SKILL.md", Content: "---\nname: demo\ndescription: demo skill\n---\n\nfull package"}, {Path: "scripts/run.ps1", Content: "Write-Output ok"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertProvider(ctx, domain.Provider{ID: "p1", Name: "P", BaseURL: "https://example.test", CredentialRef: "secret/provider", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertModel(ctx, domain.Model{ID: "m1", DisplayName: "M", ProviderID: "p1", Source: domain.ModelSourceProvider, Backend: "codex", WireModel: "m", CodexAccountID: "account-private", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertEnvGroup(ctx, domain.EnvGroup{ID: "e1", Name: "E", ProviderID: "p1", Backend: "codex", Revision: 3, Environment: map[string]string{"SAFE": "value"}, SecretRefs: map[string]string{"TOKEN": "secret/token"}, SecretConfigured: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertPromptTemplateOverride(ctx, "core-default", "override", now); err != nil {
		t.Fatal(err)
	}
	objects, err := ExportBusinessObjects(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 4 {
		t.Fatalf("objects=%d", len(objects))
	}
	raw, _ := json.Marshal(objects)
	text := string(raw)
	for _, forbidden := range []string{"task-private", "turn-private", "secret/provider", "secret/token", "account-private"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("export leaked %q", forbidden)
		}
	}
	for _, obj := range objects {
		if retiredObject(obj) || obj.BaseVersion != "" {
			t.Fatalf("unexpected initial export %s", obj.Type)
		}
	}
}

func TestModelSyncPreservesDefaultEnvGroup(t *testing.T) {
	t.Parallel()
	ctx, source, now := context.Background(), businessStore(t), time.Now().UTC()
	env := domain.EnvGroup{
		ID: "env-model-default", Name: "Gateway / gpt-env", ProviderID: "provider-model-default", Backend: "codex", Revision: 2,
		Environment: map[string]string{"OPENAI_MODEL": "gpt-env"}, SecretRefs: map[string]string{}, CreatedAt: now, UpdatedAt: now,
	}
	model := domain.Model{
		ID: "model-default", DisplayName: "GPT Env", ProviderID: env.ProviderID, Source: domain.ModelSourceProvider,
		Backend: env.Backend, WireModel: "gpt-env", DefaultEnvGroupID: env.ID, CreatedAt: now, UpdatedAt: now,
	}
	if err := source.UpsertEnvGroup(ctx, env); err != nil {
		t.Fatal(err)
	}
	if err := source.UpsertModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	objects, err := ExportBusinessObjects(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	destination := businessStore(t)
	for _, object := range objects {
		if object.Type != TypeEnvGroup && object.Type != TypeModel {
			continue
		}
		if err := applyBusinessObject(ctx, destination, object); err != nil {
			t.Fatal(err)
		}
	}
	got, err := destination.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultEnvGroupID != env.ID {
		t.Fatalf("synced default env group=%q, want %q", got.DefaultEnvGroupID, env.ID)
	}

	legacy := model
	legacy.DisplayName = "Legacy update"
	legacy.DefaultEnvGroupID = ""
	raw, _ := json.Marshal(legacy)
	if err := applyBusinessObject(ctx, destination, domain.SyncObject{Type: TypeModel, ID: model.ID, Operation: "upsert", Payload: raw}); err != nil {
		t.Fatal(err)
	}
	got, err = destination.Model(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultEnvGroupID != env.ID {
		t.Fatalf("legacy payload erased local default env group: %#v", got)
	}
}

func TestProductLineExportIsStableOrderedAndDependencyChecked(t *testing.T) {
	ctx, source, now := context.Background(), businessStore(t), time.Now().UTC()
	project := domain.Project{ID: "product-line-project", Name: "Project", CreatedAt: now, UpdatedAt: now}
	line := domain.ProductLine{ID: "product-line-main", ProjectID: project.ID, Name: "Main", BranchPattern: "main", Default: true, CreatedAt: now, UpdatedAt: now}
	if err := source.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if err := source.CreateProductLine(ctx, line); err != nil {
		t.Fatal(err)
	}

	export := func() ([]domain.SyncObject, string) {
		t.Helper()
		objects, err := ExportBusinessObjectsForDevice(ctx, source, "product-line-owner")
		if err != nil {
			t.Fatal(err)
		}
		projectIndex, lineIndex, lineKey := -1, -1, ""
		for index, object := range objects {
			switch {
			case object.Type == TypeProject && object.ID == project.ID:
				projectIndex = index
			case object.Type == TypeProductLine && object.ID == line.ID:
				lineIndex, lineKey = index, object.IdempotencyKey
			}
		}
		if projectIndex < 0 || lineIndex <= projectIndex || lineKey == "" {
			t.Fatalf("dependency order project=%d product_line=%d key=%q", projectIndex, lineIndex, lineKey)
		}
		return objects, lineKey
	}
	_, firstKey := export()
	_, stableKey := export()
	if stableKey != firstKey {
		t.Fatalf("unchanged product line key changed: %q != %q", stableKey, firstKey)
	}
	line.Name = "Main renamed"
	// A payload change cannot collide even if a caller retains the timestamp.
	if err := source.UpdateProductLine(ctx, line); err != nil {
		t.Fatal(err)
	}
	_, updatedKey := export()
	if updatedKey == firstKey {
		t.Fatalf("changed product line reused idempotency key %q", updatedKey)
	}

	destination := businessStore(t)
	raw, _ := json.Marshal(line)
	object := domain.SyncObject{Type: TypeProductLine, ID: line.ID, Operation: "upsert", Payload: raw, SourceVersion: timeVersion(line.UpdatedAt), IdempotencyKey: updatedKey}
	if err := applyBusinessObject(ctx, destination, object); err == nil || !strings.Contains(err.Error(), "project dependency") {
		t.Fatalf("product line applied before project: %v", err)
	}
	if err := applyBusinessObject(ctx, destination, graphObject(t, TypeProject, project.ID, "product-line-owner", project.ID, "", project)); err != nil {
		t.Fatal(err)
	}
	if err := applyBusinessObject(ctx, destination, object); err != nil {
		t.Fatal(err)
	}
	if got, err := destination.ProductLine(ctx, line.ID); err != nil || got.Name != line.Name || got.ProjectID != project.ID {
		t.Fatalf("synced product line=%#v err=%v", got, err)
	}
}

func TestApplyBusinessObjectVersionConflict(t *testing.T) {
	ctx, db, now := context.Background(), businessStore(t), time.Now().UTC()
	remote := domain.Provider{ID: "conflict", Name: "remote", CreatedAt: now, UpdatedAt: now}
	raw, _ := json.Marshal(remote)
	obj := domain.SyncObject{Type: TypeProvider, ID: remote.ID, Operation: "upsert", Payload: raw}
	if err := applyBusinessObject(ctx, db, obj); err != nil {
		t.Fatal(err)
	}
	remote.Name = "changed"
	obj.Payload, _ = json.Marshal(remote)
	obj.BaseVersion = "0"
	if err := applyBusinessObject(ctx, db, obj); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict=%v", err)
	}
	obj.BaseVersion = timeVersion(now)
	if err := applyBusinessObject(ctx, db, obj); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Provider(ctx, remote.ID); err != nil || got.Name != "changed" {
		t.Fatalf("provider=%#v err=%v", got, err)
	}
}

func TestApplyPreservesLocalProviderCredential(t *testing.T) {
	ctx, db, now := context.Background(), businessStore(t), time.Now().UTC()
	local := domain.Provider{ID: "p1", Name: "local", CredentialRef: "secret/local", CredentialConfigured: true, CreatedAt: now, UpdatedAt: now}
	if err := db.UpsertProvider(ctx, local); err != nil {
		t.Fatal(err)
	}
	remote := domain.Provider{ID: "p1", Name: "remote", BaseURL: "https://remote.test", CreatedAt: now, UpdatedAt: now.Add(time.Second)}
	raw, _ := json.Marshal(remote)
	if err := applyBusinessObject(ctx, db, domain.SyncObject{Type: TypeProvider, ID: "p1", Operation: "upsert", Payload: raw, BaseVersion: timeVersion(now)}); err != nil {
		t.Fatal(err)
	}
	got, err := db.Provider(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "remote" || got.CredentialRef != "secret/local" || !got.CredentialConfigured {
		t.Fatalf("provider=%#v", got)
	}
}

func TestApplyPromptOverridePreservesVersion(t *testing.T) {
	ctx, db := context.Background(), businessStore(t)
	prompt := domain.PromptTemplate{ID: "core-default", Content: "remote", Version: 4}
	raw, _ := json.Marshal(prompt)
	obj := domain.SyncObject{Type: TypePromptOverride, ID: prompt.ID, Operation: "upsert", Payload: raw}
	if err := applyBusinessObject(ctx, db, obj); err != nil {
		t.Fatal(err)
	}
	got, err := db.PromptTemplateOverride(ctx, prompt.ID)
	if err != nil || got.Version != 4 {
		t.Fatalf("prompt=%#v err=%v", got, err)
	}
	obj.BaseVersion = "3"
	if err := applyBusinessObject(ctx, db, obj); !errors.Is(err, ErrConflict) {
		t.Fatalf("prompt conflict=%v", err)
	}
}
