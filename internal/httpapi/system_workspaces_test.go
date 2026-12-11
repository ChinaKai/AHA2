package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestSystemProjectsCatalogAndWorkspacePermissions(t *testing.T) {
	database, api, server := newPetInsightsAPI(t)
	api.detectWorkspace = func(_ context.Context, item domain.Workspace) (domain.Workspace, error) {
		item.Health = "ready"
		return item, nil
	}
	ctx := context.Background()
	now := time.Now().UTC()
	for id, projectType := range map[string]string{"regular": "folder", "channel-project": "channel"} {
		if err := database.CreateProject(ctx, domain.Project{ID: id, Name: id, ProjectType: projectType,
			KnowledgePolicy: "none", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	var list struct{ Projects []domain.Project }
	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/projects?limit=20&view=summary", nil, "")
	decodeResponse(t, response, &list)
	got := map[string]string{}
	for _, item := range list.Projects {
		got[item.ID] = item.ProjectType
	}
	if response.StatusCode != http.StatusOK || len(got) != 3 ||
		got["project_pet"] != "system" || got["channel-project"] != "channel" || got["regular"] != "folder" {
		t.Fatalf("project catalog: %d, %#v", response.StatusCode, got)
	}
	call := func(method, path string, data any, want int) {
		t.Helper()
		response := requestJSON(t, client, method, server.URL+path, data, csrf)
		defer response.Body.Close()
		if response.StatusCode != want {
			var body map[string]any
			decodeResponse(t, response, &body)
			t.Fatalf("%s %s: %d want %d, body=%#v", method, path, response.StatusCode, want, body)
		}
	}
	call(http.MethodPut, "/api/v1/projects/project_pet", map[string]string{"name": "Rename"}, http.StatusForbidden)
	call(http.MethodDelete, "/api/v1/projects/project_pet", nil, http.StatusForbidden)
	call(http.MethodPut, "/api/v1/workspaces/workspace_pet", map[string]string{"name": "Replace"}, http.StatusForbidden)
	call(http.MethodDelete, "/api/v1/workspaces/workspace_pet", nil, http.StatusConflict)
	call(http.MethodPost, "/api/v1/tasks", map[string]string{
		"project_id": "project_pet", "workspace_id": "workspace_pet", "title": "Manual task", "request": "Do work",
	}, http.StatusForbidden)

	for _, projectID := range []string{"project_pet", "channel-project"} {
		payload := map[string]string{"project_id": projectID, "name": "Custom local", "root_path": t.TempDir(), "transport": "native"}
		var created struct{ Workspace domain.Workspace }
		response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/workspaces", payload, csrf)
		decodeResponse(t, response, &created)
		if response.StatusCode != http.StatusCreated || created.Workspace.ProjectID != projectID {
			t.Fatalf("create workspace for %s: %d, %#v", projectID, response.StatusCode, created)
		}
		path := "/api/v1/workspaces/" + created.Workspace.ID
		payload["name"] = "Edited"
		delete(payload, "project_id")
		call(http.MethodPut, path, payload, http.StatusOK)
		call(http.MethodPost, path+"/detect", nil, http.StatusOK)
		if projectID == "project_pet" {
			settings := map[string]any{"enabled": false, "actions": []string{"walk"}, "pet_workspace_id": created.Workspace.ID}
			call(http.MethodPut, "/api/v1/pet/settings", settings, http.StatusOK)
			call(http.MethodDelete, path, nil, http.StatusConflict)
			settings["pet_workspace_id"] = "workspace_pet"
			call(http.MethodPut, "/api/v1/pet/settings", settings, http.StatusOK)
		}
		call(http.MethodDelete, path, nil, http.StatusOK)
	}
}

// The pet workbench links to the Workspace Viewer for the control-plane pet
// workspace. The viewer must browse its folders and files even though the
// workspace is built in, and browsing must not loosen the rename and delete
// protection of that workspace.
func TestPetWorkspaceOpensInWorkspaceViewer(t *testing.T) {
	database, api, server := newPetInsightsAPI(t)
	ctx := context.Background()
	if err := api.app.EnsurePetProject(ctx); err != nil {
		t.Fatal(err)
	}
	pet, err := database.Workspace(ctx, "workspace_pet")
	if err != nil {
		t.Fatal(err)
	}
	folders := []string{"core", "hobbies", "pet-lab", "policies", "work", "worklog"}
	for _, folder := range folders {
		if err := os.MkdirAll(filepath.Join(pet.RootPath, folder), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pet.RootPath, folder, "note.md"), []byte("inside "+folder), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	read := func(path string) (int, string) {
		t.Helper()
		response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/workspaces/workspace_pet/viewer/"+path, nil, "")
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(body)
	}
	for path, want := range map[string]string{
		"state?availability=1": `"available":true`,
		"state":                `"isGit":false`,
	} {
		if status, body := read(path); status != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("%s: HTTP %d %s, want %s", path, status, body, want)
		}
	}
	status, body := read("tree?path=")
	if status != http.StatusOK {
		t.Fatalf("root tree: HTTP %d %s", status, body)
	}
	for _, folder := range folders {
		if !strings.Contains(body, `"path":"`+folder+`","kind":"directory"`) {
			t.Fatalf("root tree misses %s: %s", folder, body)
		}
		if status, body := read("tree?path=" + folder); status != http.StatusOK || !strings.Contains(body, `"path":"`+folder+`/note.md"`) {
			t.Fatalf("%s tree: HTTP %d %s", folder, status, body)
		}
		if status, body := read("file?path=" + folder + "/note.md"); status != http.StatusOK || !strings.Contains(body, "inside "+folder) {
			t.Fatalf("%s file: HTTP %d %s", folder, status, body)
		}
	}
	for _, check := range []struct {
		method string
		path   string
		data   any
		want   int
	}{
		{http.MethodPost, "/api/v1/workspaces/workspace_pet/viewer/file?path=core/note.md", nil, http.StatusMethodNotAllowed},
		{http.MethodPut, "/api/v1/workspaces/workspace_pet", map[string]string{"name": "Renamed"}, http.StatusForbidden},
		{http.MethodDelete, "/api/v1/workspaces/workspace_pet", nil, http.StatusConflict},
	} {
		response := requestJSON(t, client, check.method, server.URL+check.path, check.data, csrf)
		response.Body.Close()
		if response.StatusCode != check.want {
			t.Fatalf("%s %s: HTTP %d, want %d", check.method, check.path, response.StatusCode, check.want)
		}
	}
	if after, err := database.Workspace(ctx, "workspace_pet"); err != nil || after.Name != pet.Name || after.RootPath != pet.RootPath {
		t.Fatalf("pet workspace changed: %#v (%v)", after, err)
	}
}
