package httpapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/knowledgevault"
)

func TestSkillsListOnlyVaultPackages(t *testing.T) {
	manager := knowledgeVaultSkillManagerFixture(t)
	disabled := filepath.Join(manager.Config().VaultPath, "projects", "pet", "skills", "disabled")
	if err := os.MkdirAll(disabled, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(disabled, "SKILL.md"), []byte("---\nname: Disabled\ndescription: Disabled skill\nenabled: false\n---\n# Disabled\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	server, client, _, database := knowledgeVaultServerAt(t, manager, t.TempDir())
	ctx := context.Background()
	now := time.Now().UTC()
	legacy := domain.Skill{
		ID: "skill_legacy_review", Scope: "global", Name: "Legacy Review", Instructions: "legacy",
		Version: 1, Status: "active", Enabled: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := database.CreateSkill(ctx, legacy); err != nil {
		t.Fatal(err)
	}

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/skills", nil, "")
	var list map[string]any
	decodeResponse(t, response, &list)
	if response.StatusCode != http.StatusOK || list["source"] != "vault" {
		t.Fatalf("list status=%d payload=%#v", response.StatusCode, list)
	}
	for _, raw := range list["skills"].([]any) {
		item := raw.(map[string]any)
		if item["id"] == legacy.ID || item["name"] == "Legacy Review" {
			t.Fatalf("legacy skill leaked into the vault-only list: %#v", item)
		}
	}
	const global = "vault-skill:global:demo"
	const project = "vault-skill:project:project_pet:pet-review"
	const inactive = "vault-skill:project:project_pet:disabled"
	for query, want := range map[string][]string{
		"scope=global":                         {global},
		"scope=project&project_id=project_pet": {inactive, project},
		"project_id=project_pet&enabled=1":     {project},
		"scope=global&project_id=project_pet":  {},
		"project_id=missing":                   {},
	} {
		response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/skills?"+query, nil, "")
		var payload struct {
			Skills []domain.Skill `json:"skills"`
		}
		decodeResponse(t, response, &payload)
		if response.StatusCode != http.StatusOK || len(payload.Skills) != len(want) {
			t.Fatalf("%s: status=%d count=%d", query, response.StatusCode, len(payload.Skills))
		}
		var ids []string
		for _, skill := range payload.Skills {
			ids = append(ids, skill.ID)
			if skill.Instructions == "" || len(skill.Files) == 0 || skill.UpdatedAt.IsZero() || skill.Version != 1 {
				t.Fatalf("%s: package metadata missing", query)
			}
		}
		slices.Sort(ids)
		if !slices.Equal(ids, want) {
			t.Fatalf("%s: got skills %v, want %v", query, ids, want)
		}
	}
}

func TestKnowledgeVaultRootLibrariesAPI(t *testing.T) {
	ctx := context.Background()
	config := knowledgevault.DefaultConfig(t.TempDir())
	if _, err := knowledgevault.Bootstrap(config, knowledgevault.InitOptions{VaultName: "Roots", Commit: false}); err != nil {
		t.Fatal(err)
	}
	write := func(relative, content string) {
		target := filepath.Join(config.VaultPath, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("notes/doc.md", "---\nid: knowledge_root_note\ntitle: Root note\nscope: root\ntype: reference\nstatus: verified\n---\nRoot searchable body.\n")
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
	server, client, _ := knowledgeVaultServer(t, manager)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/libraries", nil, "")
	var libraries map[string]any
	decodeResponse(t, response, &libraries)
	found := false
	for _, raw := range libraries["libraries"].([]any) {
		item := raw.(map[string]any)
		if item["id"] == "root:notes" {
			found = true
			if item["kind"] != "root" || item["project_id"] != nil && item["project_id"] != "" {
				t.Fatalf("root library shape = %#v", item)
			}
		}
	}
	if response.StatusCode != http.StatusOK || !found {
		t.Fatalf("libraries status=%d payload=%#v", response.StatusCode, libraries)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/tree?library=all", nil, "")
	var tree map[string]any
	decodeResponse(t, response, &tree)
	rootFound := false
	for _, raw := range tree["nodes"].([]any) {
		item := raw.(map[string]any)
		if item["path"] == "notes/index.md" {
			rootFound = true
		}
	}
	if response.StatusCode != http.StatusOK || !rootFound {
		t.Fatalf("all tree status=%d payload=%#v", response.StatusCode, tree)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/knowledge-vault/search?q=Root+searchable&library=root:notes", nil, "")
	var search map[string]any
	decodeResponse(t, response, &search)
	if response.StatusCode != http.StatusOK || len(search["results"].([]any)) != 1 {
		t.Fatalf("root search status=%d payload=%#v", response.StatusCode, search)
	}
}
