package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestKnowledgeVaultImportOverAutomaticBootstrap(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	config := knowledgevault.DefaultConfig(dataDir)
	manager, err := knowledgevault.NewManager(config)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if _, err := manager.Initialize(ctx, false); err != nil {
		t.Fatal(err)
	}
	fingerprint, err := knowledgevault.BootstrapFingerprint(config.VaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.RecordKnowledgeVaultObserved(ctx, "", fingerprint); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour),
		App: app.NewService(database, nil, app.StubExecutor{}), KnowledgeVault: manager}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	endpoint := server.URL + "/api/v1/settings/knowledge-vault"
	canImport := func() bool {
		var result struct{ Settings knowledgeVaultSettingsView }
		decodeResponse(t, requestJSON(t, client, http.MethodGet, endpoint, nil, ""), &result)
		return result.Settings.CanImportOverBootstrap
	}
	if !canImport() {
		t.Fatal("pristine automatic vault did not offer import")
	}
	importFrom := func(path string, wantStatus int) (knowledgevault.ExistingVaultImportReport, string) {
		t.Helper()
		response := requestJSON(t, client, http.MethodPost, endpoint+"/import", map[string]string{"kind": "local", "path": path}, csrf)
		var result struct {
			Import knowledgevault.ExistingVaultImportReport
			Error  string
		}
		decodeResponse(t, response, &result)
		if response.StatusCode != wantStatus {
			t.Fatalf("import status = %d, want %d (code: %q)", response.StatusCode, wantStatus, result.Error)
		}
		return result.Import, result.Error
	}
	if _, code := importFrom(t.TempDir(), http.StatusBadRequest); code != "knowledge_vault_manifest_missing" || !canImport() {
		t.Fatalf("failed verification changed the bootstrap, error code %q", code)
	}
	source := knowledgevault.DefaultConfig(t.TempDir())
	if _, err := knowledgevault.Bootstrap(source, knowledgevault.InitOptions{VaultName: "Existing vault"}); err != nil {
		t.Fatal(err)
	}
	retainedFile := filepath.Join(config.VaultPath, ".trash", "owner-note.md")
	if err := os.WriteFile(retainedFile, []byte("owner file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if canImport() {
		t.Fatal("modified scaffold still offered import")
	}
	if _, code := importFrom(source.VaultPath, http.StatusConflict); code != "knowledge_vault_target_not_empty" {
		t.Fatalf("modified scaffold import code: %q", code)
	}
	if data, err := os.ReadFile(retainedFile); err != nil || string(data) != "owner file" {
		t.Fatalf("owner file changed: %q %v", data, err)
	}
	if err := os.Remove(retainedFile); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	project := domain.Project{ID: "project-setup", Name: "Setup", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
	if err := database.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if canImport() {
		t.Fatal("a vault with a project still offered import")
	}
	if _, code := importFrom(source.VaultPath, http.StatusConflict); code != "knowledge_vault_target_not_empty" {
		t.Fatalf("vault with a project import code: %q", code)
	}
	if err := database.DeleteProject(ctx, project.ID); err != nil {
		t.Fatal(err)
	}
	report, _ := importFrom(source.VaultPath, http.StatusOK)
	if report.BackupPath == "" || report.VaultPath != config.VaultPath || report.VerifiedAt.IsZero() {
		t.Fatalf("import report = %+v", report)
	}
	if backup, err := knowledgevault.BootstrapFingerprint(report.BackupPath); err != nil || backup != fingerprint {
		t.Fatalf("backup fingerprint = %q, err = %v", backup, err)
	}
	if settings, err := database.KnowledgeVaultSettings(ctx); err != nil || !settings.Configured || settings.ImportVerifiedAt.IsZero() || settings.LastBackupPath != report.BackupPath {
		t.Fatalf("import settings = %+v, err = %v", settings, err)
	}
	if status := manager.Status(ctx); !status.IndexReady || status.VaultName != "Existing vault" || canImport() {
		t.Fatalf("imported vault status = %+v", status)
	}
}

// knowledgeVaultManagerFixture builds a real Phase 1 vault on disk, rebuilds
// its index, and returns the same enabled runtime manager the server uses.
func knowledgeVaultManagerFixture(t *testing.T) *knowledgevault.Manager {
	t.Helper()
	ctx := context.Background()
	config := knowledgevault.DefaultConfig(t.TempDir())
	if _, err := knowledgevault.Bootstrap(config, knowledgevault.InitOptions{VaultName: "HTTP Vault", Commit: false}); err != nil {
		t.Fatal(err)
	}
	write := func(relative, content string) {
		path := filepath.Join(config.VaultPath, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("global/general/deploy.md", `---
id: knowledge_http_deploy
type: practice
status: verified
title: 部署指南
tags: [deploy, ops]
---
# 部署

先验证候选版本。
`)
	write("global/inbox/idea.md", `---
id: knowledge_http_inbox
type: practice
status: unverified
title: 收件想法
---
# 想法

待整理。
`)
	// One project library binds project-1 in the manifest so the live vault
	// read gate applies to it. Tests that need legacy fallback use a project
	// outside this manifest.
	write("projects/demo/index.md", `---
id: knowledge_root_project_project-1
type: navigation
status: verified
title: 演示项目
scope: project
project_id: project-1
is_index: true
---
# 演示

演示入口。
`)
	write("projects/demo/guide.md", `---
id: knowledge_project_1_guide
type: practice
status: verified
title: 演示文档
scope: project
project_id: project-1
---
# 演示文档

项目正文。
`)
	if err := os.MkdirAll(filepath.Join(config.VaultPath, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}
	write("skills/demo/SKILL.md", "---\nname: Demo\ndescription: A demo skill\n---\n\n# Demo\n")
	index, err := knowledgevault.OpenIndex(ctx, config.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Rebuild(ctx, config.VaultPath); err != nil {
		t.Fatal(err)
	}
	if err := index.Close(); err != nil {
		t.Fatal(err)
	}
	manager, err := knowledgevault.NewManager(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return manager
}

// knowledgeVaultDisabledManager is the "manager exists, switch off" case: the
// routes stay registered and every read answers 404.
func knowledgeVaultDisabledManager(t *testing.T) *knowledgevault.Manager {
	t.Helper()
	manager, err := knowledgevault.NewManager(knowledgevault.DefaultConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return manager
}

func knowledgeVaultServer(t *testing.T, manager *knowledgevault.Manager) (*httptest.Server, *http.Client, string) {
	t.Helper()
	server, client, csrf, _ := knowledgeVaultServerAt(t, manager, t.TempDir())
	return server, client, csrf
}

func knowledgeVaultServerAt(t *testing.T, manager *knowledgevault.Manager, dataDir string) (*httptest.Server, *http.Client, string, *store.Store) {
	t.Helper()
	return knowledgeVaultServerWithCapabilities(t, manager, dataDir, nil)
}

func knowledgeVaultServerWithCapabilities(t *testing.T, manager *knowledgevault.Manager, dataDir string, capabilities *agentapi.Capabilities) (*httptest.Server, *http.Client, string, *store.Store) {
	t.Helper()
	ctx := context.Background()
	database, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(dataDir, "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	secretStore, err := secrets.Open(filepath.Join(dataDir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	if manager != nil {
		// Production wires the same manager into both consumers. The catalog
		// handler uses the app service for preferences and the runtime gate.
		appService.SetKnowledgeVault(manager, true)
		appService.SetKnowledgeVaultRuntimeWrite(true)
	}
	config := Config{Store: database, Auth: authService, App: appService, AgentCapabilities: capabilities}
	if manager != nil {
		config.KnowledgeVault = manager
		// The settings view reports the persisted auto-sync switch even when
		// the background loop is not started in this test process.
		config.KnowledgeVaultSync = knowledgevault.NewSyncer(manager, database, knowledgevault.SyncerConfig{})
	}
	server := httptest.NewServer(New(config).Handler())
	t.Cleanup(server.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	return server, client, csrf, database
}

func TestKnowledgeVaultAPIReportsDisabledWhenTheSwitchIsOff(t *testing.T) {
	server, client, _ := knowledgeVaultServer(t, knowledgeVaultDisabledManager(t))
	for _, path := range []string{
		"/api/v1/knowledge-vault/libraries",
		"/api/v1/knowledge-vault/tree?library=global",
		"/api/v1/knowledge-vault/doc/knowledge_http_deploy",
		"/api/v1/knowledge-vault/doc/knowledge_http_deploy/diff",
		"/api/v1/knowledge-vault/search?q=deploy",
		"/api/v1/knowledge-vault/recent",
		"/api/v1/knowledge-vault/inbox",
		"/api/v1/knowledge-vault/skills",
		"/api/v1/knowledge-vault/skills/vault-skill:global:flat:demo/manifest",
	} {
		response := requestJSON(t, client, http.MethodGet, server.URL+path, nil, "")
		var payload map[string]any
		decodeResponse(t, response, &payload)
		if response.StatusCode != http.StatusNotFound || payload["error"] != "knowledge_vault_disabled" {
			t.Fatalf("%s status = %d payload=%#v, want 404 knowledge_vault_disabled", path, response.StatusCode, payload)
		}
	}
	// The settings endpoint works while the data API is off.
	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/settings/knowledge-vault", nil, "")
	var settings map[string]any
	decodeResponse(t, response, &settings)
	if response.StatusCode != http.StatusOK || settings["settings"].(map[string]any)["enabled"] != false {
		t.Fatalf("settings status=%d payload=%#v", response.StatusCode, settings)
	}
	// The legacy API remains available and untouched.
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge/libraries", nil, "")
	var legacy map[string]any
	decodeResponse(t, response, &legacy)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("legacy knowledge API status = %d payload=%#v", response.StatusCode, legacy)
	}
}

func TestKnowledgeVaultAPIHealthAndHelpedCount(t *testing.T) {
	t.Setenv("AHA2_KNOWLEDGE_VAULT_READ_PROJECTS", "project-1")
	manager := knowledgeVaultManagerFixture(t)
	server, client, csrf := knowledgeVaultServer(t, manager)

	healthURL := server.URL + "/api/v1/knowledge-vault/health"
	if response := requestJSON(t, &http.Client{}, http.MethodGet, healthURL, nil, ""); response.StatusCode != http.StatusUnauthorized {
		response.Body.Close()
		t.Fatalf("unauthenticated health status = %d", response.StatusCode)
	} else {
		response.Body.Close()
	}
	for _, kind := range []string{"helped", "helped", "wrong"} {
		response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge/knowledge_http_deploy/feedback", map[string]string{"kind": kind}, csrf)
		var write struct{ OK bool }
		decodeResponse(t, response, &write)
		if response.StatusCode != http.StatusOK || !write.OK {
			t.Fatalf("%s feedback status = %d", kind, response.StatusCode)
		}
	}
	var health struct {
		OK bool
		app.KnowledgeHealth
	}
	response := requestJSON(t, client, http.MethodGet, healthURL, nil, "")
	decodeResponse(t, response, &health)
	if response.StatusCode != http.StatusOK || !health.OK || health.Entries != 1 || health.Pending != 1 ||
		health.Helped != 2 || health.HelpedPartial || health.Inbox != 1 || len(health.Spaces) != 1 ||
		!health.Spaces[0].HelpedKnown || len(health.PendingItems) != 1 {
		t.Fatalf("health status = %d, payload = %+v", response.StatusCode, health)
	}
	if item := health.PendingItems[0]; item.ID != "knowledge_http_deploy" || item.Status != "wrong" || item.HelpedCount != 2 {
		t.Fatalf("pending item = %+v", item)
	}

	for _, tc := range []struct {
		id   string
		want int
	}{
		{"knowledge_http_deploy", 2},
		{"knowledge_project_1_guide", 0},
		{knowledgevault.GuideID, 0},
	} {
		response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/documents/"+tc.id, nil, "")
		var doc struct {
			Doc struct {
				HelpedCount *int `json:"helped_count"`
			}
		}
		decodeResponse(t, response, &doc)
		if response.StatusCode != http.StatusOK || doc.Doc.HelpedCount == nil || *doc.Doc.HelpedCount != tc.want {
			t.Fatalf("doc %s status = %d, payload = %+v", tc.id, response.StatusCode, doc)
		}
	}
}

func TestKnowledgeVaultAPIReadsLibrariesTreeDocumentSearchRecentInboxAndSkills(t *testing.T) {
	manager := knowledgeVaultManagerFixture(t)
	server, client, _ := knowledgeVaultServer(t, manager)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/libraries", nil, "")
	var libraries map[string]any
	decodeResponse(t, response, &libraries)
	if response.StatusCode != http.StatusOK || libraries["enabled"] != true || libraries["index_ready"] != true {
		t.Fatalf("libraries status=%d payload=%#v", response.StatusCode, libraries)
	}
	if libraries["vault_name"] != "HTTP Vault" || libraries["obsidian_vault"] != "HTTP Vault" {
		t.Fatalf("libraries metadata = %#v", libraries)
	}
	if len(libraries["libraries"].([]any)) == 0 {
		t.Fatalf("libraries = %#v", libraries)
	}
	counts := map[string]float64{}
	for _, item := range libraries["libraries"].([]any) {
		library := item.(map[string]any)
		counts[library["id"].(string)] = library["count"].(float64)
	}
	if counts["global"] != 4 || counts["project:project-1"] != 2 {
		t.Fatalf("global and project library counts (without inbox or guide): %v", counts)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/tree?library=global", nil, "")
	var tree map[string]any
	decodeResponse(t, response, &tree)
	if response.StatusCode != http.StatusOK || tree["count"].(float64) == 0 {
		t.Fatalf("tree status=%d payload=%#v", response.StatusCode, tree)
	}
	assertNoTreePath(t, tree["nodes"].([]any), "inbox")
	assertNoTreePath(t, tree["nodes"].([]any), knowledgevault.GuideRelativePath)

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/doc/knowledge_http_deploy", nil, "")
	var doc map[string]any
	decodeResponse(t, response, &doc)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("doc status=%d payload=%#v", response.StatusCode, doc)
	}
	document := doc["doc"].(map[string]any)
	if document["title"] != "部署指南" || document["obsidian_ready"] != true || document["helped_count"] != float64(0) {
		t.Fatalf("doc = %#v", document)
	}
	if len(document["outline"].([]any)) != 1 {
		t.Fatalf("outline = %#v", document["outline"])
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/search?q=%E9%83%A8%E7%BD%B2&library=global&type=practice&status=verified&tag=deploy", nil, "")
	var search map[string]any
	decodeResponse(t, response, &search)
	if response.StatusCode != http.StatusOK || len(search["results"].([]any)) != 1 {
		t.Fatalf("search status=%d payload=%#v", response.StatusCode, search)
	}
	if search["results"].([]any)[0].(map[string]any)["id"] != "knowledge_http_deploy" {
		t.Fatalf("search result = %#v", search["results"])
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/recent?limit=5", nil, "")
	var recent map[string]any
	decodeResponse(t, response, &recent)
	if response.StatusCode != http.StatusOK || len(recent["items"].([]any)) == 0 {
		t.Fatalf("recent status=%d payload=%#v", response.StatusCode, recent)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/inbox", nil, "")
	var inbox map[string]any
	decodeResponse(t, response, &inbox)
	if response.StatusCode != http.StatusOK || inbox["count"].(float64) != 1 {
		t.Fatalf("inbox status=%d payload=%#v", response.StatusCode, inbox)
	}
	item := inbox["items"].([]any)[0].(map[string]any)
	if item["id"] != "knowledge_http_inbox" || item["path"] != "global/inbox/idea.md" {
		t.Fatalf("inbox item = %#v", item)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/skills", nil, "")
	var skills map[string]any
	decodeResponse(t, response, &skills)
	if response.StatusCode != http.StatusOK || len(skills["skills"].([]any)) != 1 {
		t.Fatalf("skills status=%d payload=%#v", response.StatusCode, skills)
	}
	skill := skills["skills"].([]any)[0].(map[string]any)
	if skill["name"] != "Demo" || skill["key"] != "vault-skill:global:flat:demo" || skill["file_count"].(float64) != 1 {
		t.Fatalf("skill = %#v", skill)
	}
	// The task picker needs the package's version and state, not just its name.
	if skill["version"].(float64) != 1 || skill["status"] != "active" || skill["enabled"] != true {
		t.Fatalf("skill version/status/enabled = %#v", skill)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/skills/vault-skill:global:flat:demo/manifest", nil, "")
	var manifest map[string]any
	decodeResponse(t, response, &manifest)
	if response.StatusCode != http.StatusOK || manifest["content"] != "---\nname: Demo\ndescription: A demo skill\n---\n\n# Demo\n" {
		t.Fatalf("manifest status=%d response=%v", response.StatusCode, manifest)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/skills/missing/manifest", nil, "")
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("missing manifest status=%d", response.StatusCode)
	}
}

func TestKnowledgeVaultAPIRejectsWritesAndUnknownDocuments(t *testing.T) {
	manager := knowledgeVaultManagerFixture(t)
	server, client, csrf := knowledgeVaultServer(t, manager)

	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge-vault/doc/knowledge_http_deploy", map[string]any{"body": "changed"}, csrf)
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("write status = %d, want 404/405 (read-only API)", response.StatusCode)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/doc/missing", nil, "")
	var missing map[string]any
	decodeResponse(t, response, &missing)
	if response.StatusCode != http.StatusNotFound || missing["error"] != "knowledge_vault_document_not_found" {
		t.Fatalf("missing status=%d payload=%#v", response.StatusCode, missing)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/tree?library=missing:lib", nil, "")
	var invalid map[string]any
	decodeResponse(t, response, &invalid)
	if response.StatusCode != http.StatusBadRequest || invalid["error"] != "invalid_knowledge_vault_library" {
		t.Fatalf("invalid status=%d payload=%#v", response.StatusCode, invalid)
	}
}

func assertNoTreePath(t *testing.T, nodes []any, forbidden string) {
	t.Helper()
	for _, raw := range nodes {
		node := raw.(map[string]any)
		path, _ := node["path"].(string)
		if path == forbidden || (len(path) > len(forbidden) && path[:len(forbidden)+1] == forbidden+"/") {
			t.Fatalf("reserved tree path %q leaked into the API", path)
		}
		if children, ok := node["children"].([]any); ok {
			assertNoTreePath(t, children, forbidden)
		}
	}
}

func TestAgentKnowledgeGuideSelectors(t *testing.T) {
	server := &Server{}
	for _, query := range []string{"", "?slug=" + knowledgevault.GuideID, "?id=" + knowledgevault.GuideID, "?id=vault_f7d51ba6a6770705", "?id=vault_9bb2d17082210f70"} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/agent/knowledge/guide"+query, nil)
		recorder := httptest.NewRecorder()
		server.agentKnowledgeGuide(recorder, request)
		var payload struct {
			OK    bool                 `json:"ok"`
			Guide knowledgevault.Guide `json:"guide"`
		}
		err := json.NewDecoder(recorder.Body).Decode(&payload)
		if err != nil || recorder.Code != http.StatusOK || !payload.OK || payload.Guide != knowledgevault.ReadGuide() {
			t.Fatalf("guide %s: status=%d payload=%#v err=%v", query, recorder.Code, payload, err)
		}
	}
	for _, query := range []string{"?slug=other", "?id=other"} {
		recorder := httptest.NewRecorder()
		server.agentKnowledgeGuide(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/agent/knowledge/guide"+query, nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("unknown selector %s = %d", query, recorder.Code)
		}
	}
}

func TestWebBuiltinGuideWorksWithVaultDisabled(t *testing.T) {
	server, client, _ := knowledgeVaultServer(t, knowledgeVaultDisabledManager(t))
	endpoint := server.URL + "/api/v1/knowledge-vault/doc/" + knowledgevault.GuideID
	response := requestJSON(t, client, http.MethodGet, endpoint, nil, "")
	var payload struct {
		Doc knowledgevault.Doc `json:"doc"`
	}
	decodeResponse(t, response, &payload)
	doc := payload.Doc
	if response.StatusCode != http.StatusOK || !doc.BuiltIn || doc.Body != knowledgevault.ReadGuide().Content ||
		len(doc.Outline) == 0 || doc.Path != "" || doc.RelativePath != "" || doc.AbsolutePath != "" || doc.ObsidianFile != "" {
		t.Fatalf("built-in Web guide status=%d doc=%#v", response.StatusCode, doc)
	}
}

func TestKnowledgeVaultDiffAPIReportsLatestChangeAndDegradesWithoutGit(t *testing.T) {
	manager := knowledgeVaultManagerFixture(t)
	server, client, _ := knowledgeVaultServer(t, manager)
	diffPath := "/api/v1/knowledge-vault/doc/knowledge_http_deploy/diff"

	var payload struct {
		OK   bool                   `json:"ok"`
		Diff knowledgevault.DocDiff `json:"diff"`
	}
	response := requestJSON(t, client, http.MethodGet, server.URL+diffPath, nil, "")
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || !payload.OK || payload.Diff.Available {
		t.Fatalf("absent repository status=%d payload=%#v", response.StatusCode, payload)
	}
	if !strings.Contains(payload.Diff.Reason, "git 仓库") {
		t.Fatalf("missing explicit unavailable reason: %#v", payload.Diff)
	}

	if _, err := manager.Git().Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	docPath := filepath.Join(manager.Config().VaultPath, "global", "general", "deploy.md")
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(docPath, append(raw, []byte("补充一行变更。\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	payload = struct {
		OK   bool                   `json:"ok"`
		Diff knowledgevault.DocDiff `json:"diff"`
	}{}
	response = requestJSON(t, client, http.MethodGet, server.URL+diffPath, nil, "")
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || !payload.OK || !payload.Diff.Available {
		t.Fatalf("diff status=%d payload=%#v", response.StatusCode, payload)
	}
	if payload.Diff.Baseline != "uncommitted" || payload.Diff.Added != 1 || payload.Diff.Removed != 0 {
		t.Fatalf("unexpected uncommitted diff: %#v", payload.Diff)
	}
	if len(payload.Diff.Lines) == 0 || payload.Diff.Lines[0].Kind != "hunk" {
		t.Fatalf("diff lines are not renderable: %#v", payload.Diff.Lines)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/doc/missing/diff", nil, "")
	var missing map[string]any
	decodeResponse(t, response, &missing)
	if response.StatusCode != http.StatusNotFound || missing["error"] != "knowledge_vault_document_not_found" {
		t.Fatalf("missing document status=%d payload=%#v", response.StatusCode, missing)
	}
}

// TestKnowledgeVaultRecentFiltersContentChanges covers the query parameter and
// the default: timestamp-only rows disappear once the vault is a git
// repository, and only include_unchanged exposes them again.
func TestKnowledgeVaultRecentFiltersContentChanges(t *testing.T) {
	ctx := context.Background()
	manager := knowledgeVaultManagerFixture(t)
	server, client, _ := knowledgeVaultServer(t, manager)

	readRecent := func(query string) []map[string]any {
		t.Helper()
		response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/recent"+query, nil, "")
		var payload map[string]any
		decodeResponse(t, response, &payload)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("recent%s status=%d payload=%#v", query, response.StatusCode, payload)
		}
		items := payload["items"].([]any)
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			out = append(out, item.(map[string]any))
		}
		return out
	}
	findPath := func(items []map[string]any, relative string) (map[string]any, bool) {
		for _, item := range items {
			if item["path"] == relative {
				return item, true
			}
		}
		return nil, false
	}

	// Without a repository the content state is unknown, so rows stay visible
	// instead of being silently dropped as "unchanged".
	for _, item := range readRecent("") {
		if item["content_changed"] != true || item["change_kind"] != "unknown" {
			t.Fatalf("non-git item = %#v", item)
		}
	}

	if _, err := manager.Git().Init(ctx); err != nil {
		t.Fatal(err)
	}

	if items := readRecent(""); len(items) != 0 {
		t.Fatalf("root-commit items = %#v", items)
	}
	unchanged := readRecent("?include_unchanged=1")
	deploy, ok := findPath(unchanged, "global/general/deploy.md")
	if !ok {
		t.Fatalf("include_unchanged lost deploy: %#v", unchanged)
	}
	for _, item := range unchanged {
		if item["content_changed"] != false || item["change_kind"] != "none" {
			t.Fatalf("include_unchanged item = %#v", item)
		}
	}
	if deploy["last_commit_at"] == nil || deploy["last_commit_at"] == "" {
		t.Fatalf("include_unchanged deploy has no last_commit_at: %#v", deploy)
	}
	if items := readRecent("?include_unchanged=maybe"); len(items) != 0 {
		t.Fatalf("invalid include_unchanged items = %#v", items)
	}

	deployPath := filepath.Join(manager.Config().VaultPath, "global", "general", "deploy.md")
	if err := os.WriteFile(deployPath, []byte("---\nid: knowledge_http_deploy\ntype: practice\nstatus: verified\ntitle: 部署指南\n---\n# 部署\n\n更新后的正文。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	items := readRecent("")
	if len(items) != 1 {
		t.Fatalf("uncommitted items = %#v", items)
	}
	if items[0]["path"] != "global/general/deploy.md" || items[0]["content_changed"] != true || items[0]["change_kind"] != "uncommitted" {
		t.Fatalf("uncommitted item = %#v", items[0])
	}
}

func findVaultTreeNodeByPath(nodes []any, target string) map[string]any {
	for _, value := range nodes {
		node, ok := value.(map[string]any)
		if !ok {
			continue
		}
		if node["path"] == target {
			return node
		}
		if children, ok := node["children"].([]any); ok {
			if found := findVaultTreeNodeByPath(children, target); found != nil {
				return found
			}
		}
	}
	return nil
}

// TestKnowledgeVaultAPIResolvesContainerNavigationPage guards the all-libraries
// tree + document pair: the container page is not an indexed document, so the
// tree supplies a tree-only id and the document endpoint must read it from the
// vault instead of returning 404.
func TestKnowledgeVaultAPIResolvesContainerNavigationPage(t *testing.T) {
	manager := knowledgeVaultManagerFixture(t)
	server, client, _ := knowledgeVaultServer(t, manager)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/tree?library=all", nil, "")
	var tree map[string]any
	decodeResponse(t, response, &tree)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("tree status=%d payload=%#v", response.StatusCode, tree)
	}
	node := findVaultTreeNodeByPath(tree["nodes"].([]any), "projects/index.md")
	if node == nil {
		t.Fatalf("projects container missing from the all-libraries tree: %#v", tree["nodes"])
	}
	id, _ := node["id"].(string)
	if id == "" || !strings.HasPrefix(id, "vault-navigation:") {
		t.Fatalf("container id = %q", id)
	}
	if node["is_index"] != true || node["system"] != true {
		t.Fatalf("container node = %#v", node)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/doc/"+url.PathEscape(id), nil, "")
	var payload map[string]any
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("container doc status=%d payload=%#v", response.StatusCode, payload)
	}
	document := payload["doc"].(map[string]any)
	if document["path"] != "projects/index.md" || document["is_index"] != true {
		t.Fatalf("container doc = %#v", document)
	}
	if !strings.Contains(document["body"].(string), "[[projects/demo/index") {
		t.Fatalf("container doc body = %#v", document["body"])
	}

	// Unknown navigation ids stay not-found instead of reading arbitrary paths.
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/doc/"+url.PathEscape("vault-navigation:..:secret.md"), nil, "")
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown navigation id status=%d", response.StatusCode)
	}
}

func TestKnowledgeVaultOwnerTriageRoutes(t *testing.T) {
	manager := knowledgeVaultManagerFixture(t)
	capabilities := agentapi.NewCapabilities()
	server, client, csrf, _ := knowledgeVaultServerWithCapabilities(t, manager, t.TempDir(), capabilities)
	token, err := capabilities.Issue("task-triage", "main", "turn-triage", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const id = "knowledge_http_deploy"
	const relative = "global/general/deploy.md"
	ctx := context.Background()
	if _, err := manager.KnowledgeFeedback(ctx, knowledgevault.FeedbackRequest{
		EntryID: id, Scope: "global", AllowGlobal: true, Kind: knowledgevault.FeedbackWrong,
	}); err != nil {
		t.Fatal(err)
	}

	call := func(client *http.Client, docID, action, path, csrf string, status int) string {
		t.Helper()
		response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/knowledge-vault/doc/"+url.PathEscape(docID)+"/"+action, map[string]string{"path": path}, csrf)
		var result struct{ Path, Error string }
		decodeResponse(t, response, &result)
		if response.StatusCode != status {
			t.Fatalf("%s %s returned %d (%s), want %d", action, path, response.StatusCode, result.Error, status)
		}
		return result.Path
	}
	health := func() app.KnowledgeHealth {
		t.Helper()
		var result app.KnowledgeHealth
		decodeResponse(t, requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/health", nil, ""), &result)
		return result
	}
	inbox := func() knowledgevault.InboxResponse {
		t.Helper()
		var result knowledgevault.InboxResponse
		decodeResponse(t, requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/inbox", nil, ""), &result)
		return result
	}

	for _, action := range []string{"verify", "archive"} {
		call(&http.Client{}, id, action, relative, csrf, http.StatusUnauthorized)
		response := agentRequest(t, server.URL+"/api/v1/knowledge-vault/doc/"+id+"/"+action, http.MethodPost, token, map[string]string{"path": relative})
		var denied struct{ Error string }
		decodeResponse(t, response, &denied)
		if response.StatusCode != http.StatusUnauthorized || denied.Error != "authentication_required" {
			t.Fatalf("%s accepted Agent credentials: status=%d error=%s", action, response.StatusCode, denied.Error)
		}
		call(client, id, action, relative, "", http.StatusForbidden)
		call(client, id, action, "../deploy.md", csrf, http.StatusBadRequest)
		call(client, knowledgevault.GuideID, action, knowledgevault.GuideRelativePath, csrf, http.StatusBadRequest)
		call(client, id, action, "global/general/index.md", csrf, http.StatusBadRequest)
	}
	if before := health(); before.Pending != 1 || before.Inbox != 1 || inbox().Count != 1 {
		t.Fatalf("initial health or inbox: %+v", before)
	}
	call(client, id, "verify", relative, csrf, http.StatusOK)
	call(client, id, "verify", relative, csrf, http.StatusOK)
	if after := health(); after.Pending != 0 || after.Inbox != 1 || len(after.PendingItems) != 0 {
		t.Fatalf("health after verification: %+v", after)
	}

	const inboxID = "knowledge_http_inbox"
	const inboxPath = "global/inbox/idea.md"
	archived := call(client, inboxID, "archive", inboxPath, csrf, http.StatusOK)
	if archived != "archive/"+inboxPath {
		t.Fatalf("archive path = %q", archived)
	}
	call(client, inboxID, "archive", archived, csrf, http.StatusBadRequest)
	call(client, inboxID, "archive", inboxPath, csrf, http.StatusNotFound)
	if health().Inbox != 0 || inbox().Count != 0 {
		t.Fatal("archived inbox file still appears in active counts")
	}
	if _, err := manager.KnowledgeFeedback(ctx, knowledgevault.FeedbackRequest{
		EntryID: id, Scope: "global", AllowGlobal: true, Kind: knowledgevault.FeedbackStale,
	}); err != nil {
		t.Fatal(err)
	}
	beforeArchive := health()
	if beforeArchive.Pending != 1 {
		t.Fatalf("stale document missing before archive: %+v", beforeArchive)
	}
	if got := call(client, id, "archive", relative, csrf, http.StatusOK); got != "archive/"+relative {
		t.Fatalf("archive path = %q", got)
	}
	if after := health(); after.Entries != beforeArchive.Entries-1 || after.Pending != 0 || after.Inbox != 0 {
		t.Fatalf("archived documents still count as active: before=%+v after=%+v", beforeArchive, after)
	}
	tree := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/tree?library=all", nil, "")
	var result knowledgevault.TreeResult
	decodeResponse(t, tree, &result)
	encoded, err := json.Marshal(result.Nodes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"path":"archive/global/general/deploy.md"`) ||
		strings.Contains(string(encoded), `"path":"global/general/deploy.md"`) {
		t.Fatalf("tree failed to reflect archive move: %s", encoded)
	}
}
