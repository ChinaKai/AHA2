package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestOwnerPetWakeModeAPI(t *testing.T) {
	t.Parallel()
	_, _, server := newPetInsightsAPI(t)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	assertMode := func(response *http.Response, want domain.PetWakeMode) {
		t.Helper()
		var body struct {
			Assistant domain.OwnerAssistant `json:"assistant"`
		}
		decodeResponse(t, response, &body)
		if response.StatusCode != http.StatusOK || body.Assistant.PetWakeMode != want {
			t.Fatalf("wake mode=%q, status=%d, want %q", body.Assistant.PetWakeMode, response.StatusCode, want)
		}
	}
	settingsURL := server.URL + "/api/v1/pet/settings"
	assistantURL := server.URL + "/api/v1/assistant"
	assertMode(requestJSON(t, client, http.MethodGet, assistantURL, nil, ""), domain.PetWakeAuto)
	settings := map[string]any{"enabled": false, "actions": []string{"walk"}, "pet_wake_mode": "scheduled"}
	assertMode(requestJSON(t, client, http.MethodPut, settingsURL, settings, csrf), domain.PetWakeScheduled)
	for _, invalid := range []any{"manual", "", nil, 2} {
		settings["pet_wake_mode"] = invalid
		response := requestJSON(t, client, http.MethodPut, settingsURL, settings, csrf)
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("wake mode %v returned %d, want 400", invalid, response.StatusCode)
		}
	}
	delete(settings, "pet_wake_mode")
	assertMode(requestJSON(t, client, http.MethodPut, settingsURL, settings, csrf), domain.PetWakeScheduled)
	assertMode(requestJSON(t, client, http.MethodGet, assistantURL, nil, ""), domain.PetWakeScheduled)
	settings["pet_wake_mode"] = "auto"
	assertMode(requestJSON(t, client, http.MethodPut, settingsURL, settings, csrf), domain.PetWakeAuto)
}

func TestOwnerPetBrainSilentInspectionAPI(t *testing.T) {
	t.Parallel()
	db, _, server := newPetInsightsAPI(t)
	ctx := context.Background()
	petTokenTask(t, db, "task_pet", "codex")
	now := time.Now().UTC()
	assistant, err := db.EnsureOwnerAssistant(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateOwnerPetBudget(ctx, assistant.ID, 15, false, 0, 0, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateOwnerPetFreeDailyTurns(ctx, assistant.ID, 0, now); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/pet/brain", map[string]any{
		"device_id": "web", "idle_seconds": 900,
	}, csrf)
	var decision struct {
		OK bool `json:"ok"`
		app.PetBrainResult
	}
	decodeResponse(t, response, &decision)
	if response.StatusCode != http.StatusOK || !decision.OK || !decision.SilentSkipped || len(decision.Actions) != 0 {
		t.Fatalf("brain result: %d %+v", response.StatusCode, decision)
	}
	path := server.URL + "/api/v1/tasks/task_pet/agents/main/conversation"
	response = requestJSON(t, client, http.MethodGet, path+"?categories=chat&limit=1", nil, "")
	var page struct {
		Conversation domain.ConversationPage `json:"conversation"`
	}
	decodeResponse(t, response, &page)
	if response.StatusCode != http.StatusOK || len(page.Conversation.Items) != 1 ||
		page.Conversation.Items[0].Kind != domain.ConversationKindPetSilentInspection {
		t.Fatalf("owner conversation: %d %+v", response.StatusCode, page)
	}
	cursor := page.Conversation.Latest
	response = requestJSON(t, client, http.MethodGet, fmt.Sprintf("%s?categories=chat&after=%d", path, cursor), nil, "")
	decodeResponse(t, response, &page)
	if response.StatusCode != http.StatusOK || len(page.Conversation.Items) != 0 ||
		page.Conversation.UpdatedSilentInspection == nil || page.Conversation.UpdatedSilentInspection.Sequence != cursor {
		t.Fatalf("incremental owner conversation: %d %+v", response.StatusCode, page)
	}
}

func TestOwnerPetStateAPIAndVersionConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/pet", nil, "")
	var current struct {
		State struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"state"`
	}
	decodeResponse(t, response, &current)
	if response.StatusCode != http.StatusOK || current.State.ID != "owner_pet" || current.State.Version != 1 {
		t.Fatalf("pet state=%d %#v", response.StatusCode, current)
	}

	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet", map[string]any{
		"action": "jump", "mood": "happy", "x": 0.4, "y": 0.5, "version": current.State.Version,
	}, csrf)
	var updated struct {
		State struct {
			Action  string  `json:"action"`
			Version int64   `json:"version"`
			X       float64 `json:"x"`
		} `json:"state"`
	}
	decodeResponse(t, response, &updated)
	if response.StatusCode != http.StatusOK || updated.State.Action != "jump" || updated.State.Version != 2 || updated.State.X != 0.4 {
		t.Fatalf("update pet state=%d %#v", response.StatusCode, updated)
	}

	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet", map[string]any{
		"action": "walk", "version": 1,
	}, csrf)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("stale pet update=%d", response.StatusCode)
	}
	response.Body.Close()
}

func TestPetApprovalCancelRequiresOwnerSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	approval, err := appService.CreatePetApproval(ctx, app.PetApprovalInput{
		Kind: "owner_decision", Title: "取消权限测试", Summary: "只有主人可以取消这条审批", Risk: "medium",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	resolveURL := server.URL + "/api/v1/pet/approvals/" + approval.ID + "/resolve"

	anonymous := &http.Client{}
	response := requestJSON(t, anonymous, http.MethodPost, resolveURL, map[string]any{"decision": "cancel"}, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous cancel=%d", response.StatusCode)
	}
	response.Body.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	response = requestJSON(t, client, http.MethodPost, resolveURL, map[string]any{"decision": "cancel"}, csrf)
	var payload struct {
		Approval struct {
			Status string `json:"status"`
		} `json:"approval"`
	}
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload.Approval.Status != "cancelled" {
		t.Fatalf("owner cancel=%d %#v", response.StatusCode, payload)
	}
}

func TestOwnerPetSettingsAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/settings", map[string]any{
		"enabled": false, "character": "deepseek_fish", "actions": []string{"walk", "jump"},
		"identity": "should be ignored", "principles": "should be ignored",
		"idle_minutes": 10, "hourly_limit": 4, "quiet_start": 22, "quiet_end": 7,
		"allow_view_tasks": false, "allow_create_tasks": true,
		"allow_create_workspaces": true, "allow_message_tasks": true, "allow_delegate_answers": false, "allow_manage_models": true, "allow_manage_knowledge": true, "allow_manage_channels": true, "allow_manage_system": true,
	}, csrf)
	var payload struct {
		Assistant struct {
			PetEnabled            bool     `json:"pet_enabled"`
			Character             string   `json:"character"`
			PetActions            []string `json:"pet_actions"`
			BrainModelID          string   `json:"brain_model_id"`
			PetIdentity           string   `json:"pet_identity"`
			IdleMinutes           int      `json:"pet_idle_minutes"`
			HourlyLimit           int      `json:"pet_hourly_limit"`
			AllowViewTasks        bool     `json:"pet_allow_view_tasks"`
			AllowCreateTasks      bool     `json:"pet_allow_create_tasks"`
			AllowCreateWorkspaces bool     `json:"pet_allow_create_workspaces"`
			AllowDelegateAnswers  bool     `json:"pet_allow_delegate_answers"`
			AllowMessageTasks     bool     `json:"pet_allow_message_tasks"`
			AllowManageModels     bool     `json:"pet_allow_manage_models"`
			AllowManageKnowledge  bool     `json:"pet_allow_manage_knowledge"`
			AllowManageChannels   bool     `json:"pet_allow_manage_channels"`
			AllowManageSystem     bool     `json:"pet_allow_manage_system"`
		} `json:"assistant"`
	}
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload.Assistant.PetEnabled || payload.Assistant.Character != "deepseek_fish" || len(payload.Assistant.PetActions) != 2 || payload.Assistant.PetIdentity != "" || payload.Assistant.IdleMinutes != 10 || payload.Assistant.HourlyLimit != 4 ||
		payload.Assistant.AllowDelegateAnswers || payload.Assistant.AllowViewTasks || !payload.Assistant.AllowCreateTasks || !payload.Assistant.AllowCreateWorkspaces || !payload.Assistant.AllowMessageTasks || !payload.Assistant.AllowManageModels || !payload.Assistant.AllowManageKnowledge || !payload.Assistant.AllowManageChannels || !payload.Assistant.AllowManageSystem {
		t.Fatalf("pet settings=%d %#v", response.StatusCode, payload)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/workbench/core/identity.md", map[string]any{
		"content": "# 身份\n\n- 名字：API 宠物\n",
	}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("save pet document=%d", response.StatusCode)
	}
	response.Body.Close()
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/workbench/worklog/2026-11-09.md", map[string]any{"content": "preserved worklog"}, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("save worklog=%d", response.StatusCode)
	}
	response.Body.Close()
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/pet/workbench", nil, "")
	var workbench struct {
		Core []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"core"`
		Worklog []struct {
			Date    string `json:"date"`
			Content string `json:"content"`
		} `json:"worklog"`
		Inspection *struct {
			CheckedAt            string `json:"checked_at"`
			Health               string `json:"health"`
			TasksTotal           int    `json:"tasks_total"`
			OpenTasks            int    `json:"open_tasks"`
			AttentionTasks       int    `json:"attention_tasks"`
			PendingApprovals     int    `json:"pending_approvals"`
			DegradedChannelCount int    `json:"degraded_channel_count"`
		} `json:"inspection"`
	}
	decodeResponse(t, response, &workbench)
	if response.StatusCode != http.StatusOK || len(workbench.Core) == 0 || !strings.Contains(workbench.Core[0].Content, "API 宠物") {
		t.Fatalf("workbench=%d %#v", response.StatusCode, workbench)
	}
	if len(workbench.Worklog) != 1 || workbench.Worklog[0].Date != "2026-11-09" || workbench.Worklog[0].Content != "preserved worklog" {
		t.Fatalf("worklog not preserved: %#v", workbench.Worklog)
	}
	if workbench.Inspection == nil || workbench.Inspection.CheckedAt == "" || workbench.Inspection.Health == "" {
		t.Fatalf("workbench inspection snapshot missing: %#v", workbench.Inspection)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/workbench/worklog/bad%20name.md", map[string]any{"content": "x"}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid pet document path=%d", response.StatusCode)
	}
}

func TestOwnerPetNoCharacterSettingsAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/settings", map[string]any{
		"enabled": true, "character": "none", "actions": []string{"walk", "jump"},
		"idle_minutes": 5, "quiet_start": 23, "quiet_end": 8, "hourly_limit": 6,
	}, csrf)
	var saved struct {
		Assistant struct {
			Character  string `json:"character"`
			PetEnabled bool   `json:"pet_enabled"`
		} `json:"assistant"`
	}
	decodeResponse(t, response, &saved)
	if response.StatusCode != http.StatusOK || saved.Assistant.Character != "none" || !saved.Assistant.PetEnabled {
		t.Fatalf("save no-character settings=%d %#v", response.StatusCode, saved)
	}

	// A fresh read must come from the persisted column, not in-memory state.
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/assistant", nil, "")
	var assistant struct {
		Assistant struct {
			Character  string `json:"character"`
			PetEnabled bool   `json:"pet_enabled"`
		} `json:"assistant"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	decodeResponse(t, response, &assistant)
	if response.StatusCode != http.StatusOK || assistant.Assistant.Character != "none" || !assistant.Assistant.PetEnabled || len(assistant.Tools) == 0 {
		t.Fatalf("assistant after no-character=%d %#v", response.StatusCode, assistant)
	}

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/pet", nil, "")
	var pet struct {
		State struct {
			Character string `json:"character"`
			Version   int64  `json:"version"`
		} `json:"state"`
	}
	decodeResponse(t, response, &pet)
	if response.StatusCode != http.StatusOK || pet.State.Character != "none" {
		t.Fatalf("pet state after no-character=%d %#v", response.StatusCode, pet)
	}
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet", map[string]any{
		"action": "jump", "version": pet.State.Version,
	}, csrf)
	var updated struct {
		State struct {
			Action string `json:"action"`
		} `json:"state"`
	}
	decodeResponse(t, response, &updated)
	if response.StatusCode != http.StatusOK || updated.State.Action != "jump" {
		t.Fatalf("pet state update in no-character mode=%d %#v", response.StatusCode, updated)
	}

	// The assistant endpoint accepts the same persisted value, so the legacy
	// quick-switch path keeps working; the avatar must render again after the
	// value is restored.
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/assistant", map[string]any{"character": "deepseek_fish"}, csrf)
	var restored struct {
		Assistant struct {
			Character string `json:"character"`
		} `json:"assistant"`
	}
	decodeResponse(t, response, &restored)
	if response.StatusCode != http.StatusOK || restored.Assistant.Character != "deepseek_fish" {
		t.Fatalf("restore character=%d %#v", response.StatusCode, restored)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/pet", nil, "")
	decodeResponse(t, response, &pet)
	if response.StatusCode != http.StatusOK || pet.State.Character != "deepseek_fish" {
		t.Fatalf("pet state after restore=%d %#v", response.StatusCode, pet)
	}

	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/settings", map[string]any{
		"enabled": true, "character": "not-a-character", "actions": []string{"walk"},
	}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid character settings=%d", response.StatusCode)
	}
	response.Body.Close()
}

func TestOwnerPetControlAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/pet/control", map[string]any{
		"say": "去左边看看", "actions": []map[string]any{{"type": "move_to", "zone": "left"}, {"type": "mood", "name": "happy"}},
	}, csrf)
	var payload struct {
		OK      bool   `json:"ok"`
		Say     string `json:"say"`
		Actions []struct {
			Type string `json:"type"`
		} `json:"actions"`
	}
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || payload.Say != "去左边看看" || len(payload.Actions) != 2 {
		t.Fatalf("pet control=%d %#v", response.StatusCode, payload)
	}

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/pet/control", map[string]any{
		"say": "", "actions": []map[string]any{{"type": "play", "name": "explode"}},
	}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid pet control=%d", response.StatusCode)
	}
	response.Body.Close()
}

func TestPetNavigationClaimRequiresOwnerAndConsumesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour), App: appService}).Handler())
	defer server.Close()
	queued, err := appService.QueuePetNavigation(ctx, "task_external")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := server.URL + "/api/v1/pet/navigation/claim"

	anonymous := requestJSON(t, &http.Client{}, http.MethodPost, endpoint, map[string]any{"session_id": "anon"}, "")
	if anonymous.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous claim=%d", anonymous.StatusCode)
	}
	anonymous.Body.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	claim := func(session string) (int, int) {
		t.Helper()
		response := requestJSON(t, client, http.MethodPost, endpoint, map[string]any{"session_id": session}, csrf)
		var payload struct {
			OK      bool `json:"ok"`
			Actions []struct {
				ID     string `json:"id"`
				TaskID string `json:"task_id"`
			} `json:"actions"`
			Expired int `json:"expired"`
		}
		decodeResponse(t, response, &payload)
		if response.StatusCode != http.StatusOK || !payload.OK {
			t.Fatalf("claim %s=%d %#v", session, response.StatusCode, payload)
		}
		if len(payload.Actions) == 1 && payload.Actions[0].ID != queued.ID {
			t.Fatalf("claimed id=%q, want %q", payload.Actions[0].ID, queued.ID)
		}
		return len(payload.Actions), payload.Expired
	}
	if actions, expired := claim("web-a"); actions != 1 || expired != 0 {
		t.Fatalf("first claim actions=%d expired=%d", actions, expired)
	}
	if actions, expired := claim("web-b"); actions != 0 || expired != 0 {
		t.Fatalf("second claim actions=%d expired=%d", actions, expired)
	}
}

func TestPetResetRequiresTypedConfirmation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)

	response := requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/pet/reset", map[string]any{
		"confirm": "重置",
	}, csrf)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong confirmation=%d", response.StatusCode)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/pet/reset", map[string]any{
		"confirm": "重置宠物",
	}, csrf)
	var payload struct {
		OK     bool `json:"ok"`
		Result struct {
			Tasks      int `json:"tasks"`
			Workspaces int `json:"workspaces"`
		} `json:"result"`
	}
	decodeResponse(t, response, &payload)
	if response.StatusCode != http.StatusOK || !payload.OK || payload.Result.Tasks != 0 || payload.Result.Workspaces != 0 {
		t.Fatalf("pet reset=%d %#v", response.StatusCode, payload)
	}
	response.Body.Close()

	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/assistant", nil, "")
	var view struct {
		Assistant struct {
			PetEnabled bool   `json:"pet_enabled"`
			PetTaskID  string `json:"pet_task_id"`
		} `json:"assistant"`
	}
	decodeResponse(t, response, &view)
	if response.StatusCode != http.StatusOK || view.Assistant.PetEnabled || view.Assistant.PetTaskID != "" {
		t.Fatalf("assistant after reset=%d %#v", response.StatusCode, view)
	}
	response.Body.Close()
}

func TestPetPendingApprovalCountAndRetiredRoutes(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	defer appService.Shutdown(ctx)
	server := httptest.NewServer(New(Config{Store: database, Auth: auth.NewService(database, "setup-test", time.Hour), App: appService}).Handler())
	defer server.Close()
	endpoint := server.URL + "/api/v1/pet/approvals/pending-count"
	response := requestJSON(t, &http.Client{}, http.MethodGet, endpoint, nil, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous count=%d", response.StatusCode)
	}
	response.Body.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	assertCount := func(want int) {
		t.Helper()
		response := requestJSON(t, client, http.MethodGet, endpoint, nil, "")
		var payload struct {
			OK      bool `json:"ok"`
			Pending int  `json:"pending"`
		}
		decodeResponse(t, response, &payload)
		if response.StatusCode != http.StatusOK || !payload.OK || payload.Pending != want {
			t.Fatalf("count=%d %#v, want %d", response.StatusCode, payload, want)
		}
	}
	assertCount(0)
	for _, status := range []string{"pending", "approved", "rejected", "cancelled"} {
		if err := database.CreatePetApproval(ctx, domain.PetApproval{ID: status, Kind: "owner_decision", Title: status, Status: status, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	assertCount(1)
	for _, decision := range []string{"approve", "reject", "cancel"} {
		approval, err := appService.CreatePetApproval(ctx, app.PetApprovalInput{Kind: "owner_decision", Title: decision, Summary: decision, Risk: "low"})
		if err != nil {
			t.Fatal(err)
		}
		assertCount(2)
		response = requestJSON(t, client, http.MethodPost, server.URL+"/api/v1/pet/approvals/"+approval.ID+"/resolve", map[string]any{"decision": decision, "decision_reason": "test reason"}, csrf)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("resolve %s=%d", decision, response.StatusCode)
		}
		response.Body.Close()
		assertCount(1)
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/pet/workbench", nil, "")
	var workbench map[string]any
	decodeResponse(t, response, &workbench)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("workbench=%d %#v", response.StatusCode, workbench)
	}
	for key := range workbench {
		if strings.Contains(strings.ToLower(key), "diary") {
			t.Fatalf("retired field %q remains", key)
		}
	}
	if _, ok := workbench["core"]; !ok {
		t.Fatal("missing core")
	}
	if _, ok := workbench["worklog"]; !ok {
		t.Fatal("missing worklog")
	}
	if _, ok := workbench["approval_counts"]; !ok {
		t.Fatal("missing approval_counts")
	}
	inspection, ok := workbench["inspection"].(map[string]any)
	if !ok {
		t.Fatalf("missing inspection snapshot: %#v", workbench["inspection"])
	}
	for _, field := range []string{
		"checked_at", "health", "tasks_total", "active", "waiting_user", "failed",
		"blocked", "completed", "pending_approvals", "degraded_channel_count",
		"open_tasks", "attention_tasks",
	} {
		if _, exists := inspection[field]; !exists {
			t.Fatalf("inspection field %q missing: %#v", field, inspection)
		}
	}
	response = requestJSON(t, client, http.MethodGet, server.URL+"/api/v1/pet/diary", nil, "")
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("retired read route=%d", response.StatusCode)
	}
	response.Body.Close()
	response = requestJSON(t, client, http.MethodPut, server.URL+"/api/v1/pet/workbench/diary/2026-11-09.md", map[string]any{"content": "retired"}, csrf)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("retired write route=%d", response.StatusCode)
	}
	response.Body.Close()
}

func TestPetWorkbenchLedgerCloseAndLightRead(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	secretStore, err := secrets.Open(filepath.Join(t.TempDir(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	authService := auth.NewService(database, "setup-test", time.Hour)
	appService := app.NewService(database, secretStore, app.StubExecutor{})
	server := httptest.NewServer(New(Config{Store: database, Auth: authService, App: appService}).Handler())
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	csrf := registerOwner(t, client, server.URL)
	apiURL := server.URL + "/api/v1/pet/workbench"
	closeURL := apiURL + "/core/loops.md/close-entry"
	response := requestJSON(t, &http.Client{}, http.MethodPost, closeURL, map[string]any{"hash": "x", "line": 2, "status": "done"}, "")
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous close=%d", response.StatusCode)
	}
	response = requestJSON(t, client, http.MethodPut, apiURL+"/core/loops.md", map[string]any{
		"content": "# Open\n- waiting | 2026-09-03 | Pending check\n",
	}, csrf)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("save=%d", response.StatusCode)
	}
	response = requestJSON(t, client, http.MethodGet, apiURL+"?view=overview", nil, "")
	var overview app.PetWorkbenchView
	decodeResponse(t, response, &overview)
	if response.StatusCode != http.StatusOK || len(overview.Core) != 0 || len(overview.Worklog) != 0 ||
		overview.Desk == nil || overview.Desk.OpenLoopSource == nil || len(overview.Desk.OpenLoopSource.Lines) != 1 {
		t.Fatalf("overview=%+v", overview)
	}
	source := overview.Desk.OpenLoopSource
	input := map[string]any{"hash": source.Hash, "line": source.Lines[0], "status": "done"}
	response = requestJSON(t, client, http.MethodPost, closeURL, input, csrf)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("close=%d", response.StatusCode)
	}
	response = requestJSON(t, client, http.MethodPost, closeURL, input, csrf)
	response.Body.Close()
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("stale close=%d", response.StatusCode)
	}
	response = requestJSON(t, client, http.MethodGet, apiURL, nil, "")
	var records app.PetWorkbenchView
	decodeResponse(t, response, &records)
	if len(records.Core) == 0 || len(records.Worklog) != 1 || records.Desk == nil || records.Desk.OpenLoopsTotal != 0 {
		t.Fatalf("records=%+v", records)
	}
}
