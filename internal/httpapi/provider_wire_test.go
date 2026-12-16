package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func newProviderWireServer(t *testing.T) *Server {
	t.Helper()
	ctx := t.Context()
	db, err := currentSchemaStoreTemplate.Open(ctx, filepath.Join(t.TempDir(), "wire.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Now().UTC()
	if err := db.UpsertProvider(ctx, domain.Provider{
		ID: "p", Name: "Probe", BaseURL: "https://probe.invalid", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	return &Server{store: db}
}

// Exercise the same pair twice. Start with a model without a group, so task
// creation cannot accidentally reuse the group made by the HTTP handler.
func TestProviderWireCompatibility(t *testing.T) {
	t.Parallel()
	const (
		httpClaude = "Claude Code Backend requires Anthropic Messages"
		appClaude  = "Claude Backend requires Anthropic Messages"
		unknown    = `unknown model backend "paper"`
	)
	for _, tc := range []struct {
		backend, wire   string
		httpErr, appErr string
	}{
		{"codex", "responses", "", ""},
		{"codex", "chat", "", ""},
		{"codex", "anthropic_messages", "Codex Backend does not support Anthropic Messages", `Codex Backend does not support wire API "anthropic_messages"`},
		{"claude", "responses", httpClaude, appClaude},
		{"claude", "chat", httpClaude, appClaude},
		{"claude", "anthropic_messages", "", ""},
		{"dsh", "responses", "", ""},
		{"dsh", "chat", "", ""},
		{"dsh", "anthropic_messages", "", ""},
		{"paper", "responses", unknown, unknown},
	} {
		t.Run(tc.backend+"/"+tc.wire, func(t *testing.T) {
			checkProviderWirePair(t, tc.backend, tc.wire, tc.httpErr, tc.appErr)
		})
	}
}

func createProviderDraft(t *testing.T, s *Server, backend, wire string) (domain.Task, error) {
	t.Helper()
	ctx := t.Context()
	db := s.store
	now := time.Now().UTC()
	if err := db.CreateProject(ctx, domain.Project{ID: "project", Name: "Project", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateWorkspace(ctx, domain.Workspace{
		ID: "ws", ProjectID: "project", Name: "Local", Transport: "native", Locality: "local",
		RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertModel(ctx, domain.Model{
		ID: "repair", DisplayName: "Repair", ProviderID: "p", Backend: backend,
		WireModel: "repair", WireAPI: wire, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	return app.NewService(db, nil, nil).CreateTask(ctx, app.CreateTaskInput{
		ProjectID: "project", WorkspaceID: "ws", Title: "Draft", Request: "test",
		StartMode: "manual", ModelID: "repair", Backend: backend,
	})
}

func checkProviderWirePair(t *testing.T, backend, wire, wantHTTPError, wantAppError string) {
	t.Helper()
	ctx := t.Context()
	s := newProviderWireServer(t)
	db := s.store
	task, appErr := createProviderDraft(t, s, backend, wire)
	saved, err := db.Model(ctx, "repair")
	if err != nil {
		t.Fatal(err)
	}

	body := fmt.Sprintf(`{"provider_id":"p","backend":%q,"wire_api":%q,"model_ids":["add"]}`, backend, wire)
	rec := httptest.NewRecorder()
	s.addModelsHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/providers/add-models", strings.NewReader(body)))
	var response struct {
		Error, Message string
		Models         []domain.Model
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if wantHTTPError != "" {
		if rec.Code != http.StatusBadRequest || response.Error != "invalid_model_backend" || response.Message != wantHTTPError {
			t.Errorf("add: status=%d body=%s", rec.Code, rec.Body)
		}
		if appErr == nil || appErr.Error() != wantAppError || saved.DefaultEnvGroupID != "" {
			t.Errorf("repair: err=%v group=%q", appErr, saved.DefaultEnvGroupID)
		}
		return
	}
	if rec.Code != http.StatusCreated || len(response.Models) != 1 || appErr != nil {
		t.Fatalf("add: status=%d body=%s, repair: %v", rec.Code, rec.Body, appErr)
	}
	snapshot, err := db.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil || snapshot.Backend != backend || snapshot.EnvGroupID != saved.DefaultEnvGroupID {
		t.Fatalf("snapshot: backend=%q group=%q err=%v", snapshot.Backend, snapshot.EnvGroupID, err)
	}
	added, err := db.Model(ctx, response.Models[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []domain.Model{saved, added} {
		group, err := db.EnvGroup(ctx, m.DefaultEnvGroupID)
		if err != nil || group.Backend != backend || m.Backend != backend || m.WireAPI != wire {
			t.Fatalf("model=%q backend=%q wire=%q group backend=%q err=%v", m.ID, m.Backend, m.WireAPI, group.Backend, err)
		}
		if wire == "anthropic_messages" {
			if group.Environment["ANTHROPIC_MODEL"] != m.WireModel {
				t.Errorf("missing Anthropic model for %q", m.ID)
			}
		} else if group.Environment["CODEX_WIRE_API"] != wire || group.Environment["OPENAI_MODEL"] != m.WireModel {
			t.Errorf("wrong environment for %q", m.ID)
		}
	}
}

func TestProviderWireEditPreservesOmittedProtocol(t *testing.T) {
	t.Parallel()
	s := newProviderWireServer(t)
	// Generic model creation stores the wire verbatim. Omitting wire_api on
	// PUT passes that stored value directly to resolveModelBackend.
	body := `{"provider_id":"p","display_name":"Legacy","backend":"codex","wire_model":"old","wire_api":"Future"}`
	rec := httptest.NewRecorder()
	s.createModel(rec, httptest.NewRequest(http.MethodPost, "/api/v1/models", strings.NewReader(body)))
	var created struct{ Model domain.Model }
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || rec.Code != http.StatusCreated || created.Model.WireAPI != "Future" {
		t.Fatalf("create: status=%d body=%s err=%v", rec.Code, rec.Body, err)
	}
	for _, tc := range []struct{ body, want string }{
		{`{"display_name":"Renamed"}`, "Future"},
		{`{"wire_api":"Future"}`, "responses"},
		{`{"wire_api":" ChAt_Completions "}`, "chat"},
	} {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/models/"+created.Model.ID, strings.NewReader(tc.body))
		req.SetPathValue("id", created.Model.ID)
		rec := httptest.NewRecorder()
		s.updateModel(rec, req)
		m, err := s.store.Model(t.Context(), created.Model.ID)
		if err != nil || rec.Code != http.StatusOK || m.WireAPI != tc.want || m.Backend != "codex" {
			t.Fatalf("edit %s: status=%d wire=%q backend=%q err=%v", tc.body, rec.Code, m.WireAPI, m.Backend, err)
		}
	}
}

// A legacy wire can still use an existing group. Only provisioning a new
// group requires a protocol that the runtime understands.
func TestProviderWireLegacyGroupRepair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		models map[string]string
		wantID string
	}{
		{"exact", map[string]string{"generic": "", "exact": "repair"}, "exact"},
		{"fallback", map[string]string{"generic": "", "other": "different"}, "generic"},
		{"ambiguous", map[string]string{"a": "repair", "b": "repair", "generic": ""}, ""},
		{"none", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProviderWireServer(t)
			ctx := t.Context()
			now := time.Now().UTC()
			for id, model := range tc.models {
				if err := s.store.UpsertEnvGroup(ctx, domain.EnvGroup{
					ID: id, Name: id, ProviderID: "p", Backend: "codex", Revision: 1,
					Environment: map[string]string{"OPENAI_MODEL": model}, CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			task, createErr := createProviderDraft(t, s, "codex", "Future")
			saved, err := s.store.Model(ctx, "repair")
			if err != nil || saved.WireAPI != "Future" || saved.DefaultEnvGroupID != tc.wantID {
				t.Fatalf("wire=%q group=%q err=%v", saved.WireAPI, saved.DefaultEnvGroupID, err)
			}
			groups, err := s.store.ListEnvGroups(ctx)
			if err != nil || len(groups) != len(tc.models) {
				t.Fatalf("group count=%d want %d err=%v", len(groups), len(tc.models), err)
			}
			if tc.wantID == "" {
				if createErr == nil || createErr.Error() != `Codex Backend does not support wire API "future"` || task.RuntimeConfigSnapshotID != "" {
					t.Fatalf("unexpected draft: snapshot=%q err=%v", task.RuntimeConfigSnapshotID, createErr)
				}
				return
			}
			if createErr != nil {
				t.Fatal(createErr)
			}
			snapshot, err := s.store.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
			if err != nil || snapshot.EnvGroupID != tc.wantID || snapshot.ModelID != saved.ID {
				t.Fatalf("snapshot group=%q model=%q err=%v", snapshot.EnvGroupID, snapshot.ModelID, err)
			}
		})
	}
}
