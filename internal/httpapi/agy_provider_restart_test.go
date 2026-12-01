package httpapi

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestAgyProviderCatalogAfterRestart(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name   string
		legacy bool
	}{{"fresh", false}, {"legacy provider row", true}} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "aha2.db")
			database, err := store.Open(ctx, dbPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			now := time.Now().UTC()
			project := domain.Project{ID: "project-agy", Name: "agy", ProjectType: "folder", CreatedAt: now, UpdatedAt: now}
			workspace := domain.Workspace{
				ID: "workspace-agy", ProjectID: project.ID, Name: "agy", RootPath: t.TempDir(),
				Transport: "native", Locality: "local", CreatedAt: now, UpdatedAt: now,
			}
			if err := database.CreateProject(ctx, project); err != nil {
				t.Fatal(err)
			}
			if err := database.CreateWorkspace(ctx, workspace); err != nil {
				t.Fatal(err)
			}
			service := app.NewService(database, nil, app.StubExecutor{})
			taskModels := map[string]string{}
			for _, model := range []string{"default", "gemini-4-neon-high"} {
				task, err := service.CreateTask(ctx, app.CreateTaskInput{
					ProjectID: project.ID, WorkspaceID: workspace.ID, Title: model, Request: "test",
					Backend: "agy", ModelSource: domain.ModelSourceAgyNative, WireModel: model,
					StartMode: "manual",
				})
				if err != nil {
					t.Fatal(err)
				}
				taskModels[task.ID] = model
			}
			if scenario.legacy {
				if err := database.UpsertProvider(ctx, domain.Provider{
					ID: domain.AgyNativeProviderID, Name: "native-agy", CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := service.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := database.Close(); err != nil {
				t.Fatal(err)
			}

			// Reopen the on-disk store and run the same backfill as aha serve.
			restarted, err := store.Open(ctx, dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close()
			if created, err := restarted.BackfillProviders(ctx); err != nil || created != 0 {
				t.Fatalf("startup backfill created %d provider rows: %v", created, err)
			}
			restartedService := app.NewService(restarted, nil, app.StubExecutor{})
			defer restartedService.Shutdown(ctx)
			server := httptest.NewServer(New(Config{
				Store: restarted, App: restartedService, Auth: auth.NewService(restarted, "setup-test", time.Hour),
			}).Handler())
			defer server.Close()
			jar, _ := cookiejar.New(nil)
			client := &http.Client{Jar: jar}
			csrf := registerOwner(t, client, server.URL)
			for _, collection := range []string{"providers", "models"} {
				response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/"+collection, nil, "")
				var payload struct {
					Providers []domain.Provider `json:"providers"`
					Models    []domain.Model    `json:"models"`
				}
				decodeResponse(t, response, &payload)
				if response.StatusCode != http.StatusOK || len(payload.Providers)+len(payload.Models) != 0 {
					t.Fatalf("agy leaked into %s after restart (status %d)", collection, response.StatusCode)
				}
			}
			response := requestJSON(t, client, http.MethodDelete, server.URL+"/api/v1/providers/"+domain.AgyNativeProviderID, nil, csrf)
			response.Body.Close()
			if response.StatusCode != http.StatusNotFound {
				t.Fatalf("direct delete of the internal provider returned %d", response.StatusCode)
			}
			for taskID, model := range taskModels {
				response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/tasks/"+taskID+"/agents", nil, "")
				var payload struct {
					Agents []domain.TaskAgent `json:"agents"`
				}
				decodeResponse(t, response, &payload)
				if response.StatusCode != http.StatusOK || len(payload.Agents) != 1 ||
					!payload.Agents[0].RuntimeConfigValid || payload.Agents[0].ModelName == "" || payload.Agents[0].WireModel != model {
					t.Fatalf("agy Task model %q did not survive restart and delete attempt: %#v", model, payload.Agents)
				}
			}
		})
	}
}
