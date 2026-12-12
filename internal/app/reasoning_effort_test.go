package app

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// task-1093: model catalogs now declare tiers above max (gpt-6.3-astra:
// low..max, ultra, persistent). The pet tools used to stop at a fixed
// low..max / high..max enum and rejected them.

var astraEfforts = []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}

func TestNormalizeReasoningEffort(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		bad      bool
	}{
		{in: "", want: ""},
		{in: "   ", want: ""},
		{in: " ULTRA ", want: "ultra"},
		{in: "persistent", want: "persistent"},
		{in: "x-high_2", want: "x-high_2"},
		{in: "high; rm -rf /", bad: true},
		{in: "high max", bad: true},
		{in: `max"`, bad: true},
		{in: "max\nservice_tier=priority", bad: true},
		{in: "1high", bad: true},
		{in: strings.Repeat("a", 33), bad: true},
	} {
		got, err := normalizeReasoningEffort(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("normalizeReasoningEffort(%q) accepted %q", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("normalizeReasoningEffort(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestReasoningEffortAtLeastHigh(t *testing.T) {
	for _, effort := range []string{"high", "xhigh", "max", "ultra", "persistent", " ULTRA "} {
		if !reasoningEffortAtLeastHigh(effort) {
			t.Errorf("%q should satisfy the review floor", effort)
		}
	}
	for _, effort := range []string{"", " ", "off", "none", "minimal", "low", "medium", "bogus", "higher"} {
		if reasoningEffortAtLeastHigh(effort) {
			t.Errorf("%q must not satisfy the review floor", effort)
		}
	}
}

func TestValidatePetCodeReviewRuntimeEffortFloor(t *testing.T) {
	for _, effort := range []string{"high", "xhigh", "max", "ultra", "persistent"} {
		if err := validatePetCodeReviewRuntime("source", "review", "read-only", effort, "never"); err != nil {
			t.Errorf("effort %q rejected: %v", effort, err)
		}
	}
	for _, effort := range []string{"", "off", "none", "minimal", "low", "medium", "bogus"} {
		err := validatePetCodeReviewRuntime("source", "review", "read-only", effort, "never")
		if err == nil || !strings.Contains(err.Error(), "high") {
			t.Errorf("effort %q accepted or wrong error: %v", effort, err)
		}
	}
}

func TestCleanReasoningEffortsAndCapabilities(t *testing.T) {
	got := cleanReasoningEfforts([]string{" low", "", "HIGH", "high", "ultra"})
	if want := []string{"low", "high", "ultra"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("clean = %#v, want %#v", got, want)
	}
	model := domain.Model{Capabilities: map[string]any{"reasoning_efforts": []any{"low", "max", 3, "persistent"}}}
	if got, want := modelCapabilityReasoningEfforts(model), []string{"low", "max", "persistent"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("capabilities = %#v, want %#v", got, want)
	}
	if got := modelCapabilityReasoningEfforts(domain.Model{}); got != nil {
		t.Fatalf("no capability list = %#v, want nil", got)
	}
}

// upsertEffortModel stores a provider model that declares tiers.
func upsertEffortModel(t *testing.T, fixture *petTaskFixture, id string, efforts []string) domain.Model {
	t.Helper()
	model := fixture.model
	model.ID = id
	model.DisplayName = id
	model.WireModel = id
	model.Capabilities = map[string]any{"reasoning_efforts": efforts}
	if err := fixture.database.UpsertModel(fixture.ctx, model); err != nil {
		t.Fatal(err)
	}
	return model
}

func TestPetCreateTaskAcceptsModelDeclaredExtendedEfforts(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	astra := upsertEffortModel(t, fixture, "model-astra", astraEfforts)
	classic := upsertEffortModel(t, fixture, "model-classic", []string{"low", "medium", "high", "xhigh"})
	// The pet's model catalog shows each model's tiers before it picks one.
	catalog, err := fixture.service.PetModelCatalog(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, model := range catalog.Models {
		if model.ID == astra.ID {
			listed = reflect.DeepEqual(model.ReasoningEfforts, astraEfforts)
		}
	}
	if !listed {
		t.Fatalf("pet model catalog does not list astra's tiers: %#v", catalog.Models)
	}
	create := func(modelID, effort string) (domain.Task, error) {
		return fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
			ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "推理强度 " + effort,
			Request: "按模型声明的档位运行", ModelID: modelID, ReasoningEffort: effort, Start: boolPointer(false),
		})
	}
	for _, effort := range []string{"ultra", "persistent", "MAX"} {
		task, err := create(astra.ID, effort)
		if err != nil {
			t.Fatalf("declared effort %q rejected: %v", effort, err)
		}
		agents, err := fixture.service.TaskAgents(fixture.ctx, task.ID)
		if err != nil || len(agents) == 0 || agents[0].ReasoningEffort != strings.ToLower(effort) {
			t.Fatalf("effort %q stored as %#v err=%v", effort, agents, err)
		}
	}
	// A model that declares its tiers rejects one it does not offer.
	if _, err := create(classic.ID, "ultra"); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("undeclared effort accepted or wrong error: %v", err)
	}
	// Without a declared list the CLI decides; the shape check still applies.
	if _, err := create(fixture.model.ID, "persistent"); err != nil {
		t.Fatalf("model without a tier list rejected persistent: %v", err)
	}
	for _, bad := range []string{"high; echo", "ultra\npersistent", `max"`} {
		if _, err := create(astra.ID, bad); err == nil || !strings.Contains(err.Error(), "格式无效") {
			t.Fatalf("malformed effort %q accepted or wrong error: %v", bad, err)
		}
	}
}

func TestPetCreateTaskChecksOfficialAccountDeclaredEfforts(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	now := fixture.service.now().UTC()
	account := domain.CodexAccount{
		ID: "account-astra", Label: "Astra", Status: "ready", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{{WireModel: "gpt-6.3-astra", DisplayName: "Astra", ReasoningEfforts: astraEfforts}},
		CreatedAt:       now, UpdatedAt: now,
	}
	if err := fixture.database.UpsertCodexAccount(fixture.ctx, account); err != nil {
		t.Fatal(err)
	}
	officialModel := domain.Model{
		ID: domain.OfficialCodexModelID(account.ID, "gpt-6.3-astra"), DisplayName: "Astra",
		ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
		Backend: "codex", WireModel: "gpt-6.3-astra", WireAPI: "responses", CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.UpsertModel(fixture.ctx, officialModel); err != nil {
		t.Fatal(err)
	}
	create := func(effort string) error {
		_, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
			ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "official " + effort,
			Request: "官方账号档位", ModelID: officialModel.ID, ReasoningEffort: effort, Start: boolPointer(false),
		})
		return err
	}
	if err := create("persistent"); err != nil {
		t.Fatalf("account-declared persistent rejected: %v", err)
	}
	if err := create("minimal"); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("tier missing from the account catalog accepted: %v", err)
	}
}

func TestPetRequestCodeReviewAcceptsExtendedEffortsAndKeepsHighFloor(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	reviewModel := upsertEffortModel(t, fixture, "model-review-astra", astraEfforts)
	classicReview := upsertEffortModel(t, fixture, "model-review-classic", []string{"low", "medium", "high", "xhigh"})
	source, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "待评审", Request: "改动代码", Start: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, effort := range []string{"ultra", "persistent"} {
		review, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{
			TaskID: source.ID, ReviewModelID: reviewModel.ID, ReasoningEffort: effort,
		})
		if err != nil {
			t.Fatalf("review effort %q rejected: %v", effort, err)
		}
		agents, err := fixture.service.TaskAgents(fixture.ctx, review.ID)
		if err != nil || len(agents) == 0 || agents[0].ReasoningEffort != effort {
			t.Fatalf("review effort %q stored as %#v err=%v", effort, agents, err)
		}
	}
	for _, tc := range []struct{ effort, want string }{
		{"off", "high"}, {"none", "high"}, {"minimal", "high"}, {"low", "high"}, {"medium", "high"},
		{"bogus", "high"}, {"high\nmax", "格式无效"}, {"max;", "格式无效"},
	} {
		_, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{
			TaskID: source.ID, ReviewModelID: reviewModel.ID, ReasoningEffort: tc.effort,
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("review effort %q accepted or wrong error: %v", tc.effort, err)
		}
	}
	// A strong tier the review model does not offer is refused too.
	if _, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{
		TaskID: source.ID, ReviewModelID: classicReview.ID, ReasoningEffort: "ultra",
	}); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("undeclared review effort accepted or wrong error: %v", err)
	}
}

func TestPetMCPSchemasDoNotEnumerateReasoningEfforts(t *testing.T) {
	for _, tool := range allPetMCPTools() {
		if tool.Name != "aha_create_task" && tool.Name != "aha_request_code_review" {
			continue
		}
		properties, _ := tool.Parameters["properties"].(map[string]any)
		effort, _ := properties["reasoning_effort"].(map[string]any)
		if effort == nil {
			t.Fatalf("%s lost reasoning_effort", tool.Name)
		}
		if _, ok := effort["enum"]; ok {
			t.Fatalf("%s still enumerates reasoning_effort: %#v", tool.Name, effort)
		}
		if description, _ := effort["description"].(string); !strings.Contains(description, "Model-declared") {
			t.Fatalf("%s reasoning_effort description does not point at the model's tiers: %q", tool.Name, description)
		}
	}
}

// setClaudeEfforts publishes one Claude Official model with the given tiers in
// the Workspace probe, the same source the picker reads.
func setClaudeEfforts(t *testing.T, fixture *petTaskFixture, workspaceID, wireModel string, efforts []string) domain.Model {
	t.Helper()
	workspace, err := fixture.database.Workspace(fixture.ctx, workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	workspace.Capabilities = map[string]any{"claude": map[string]any{
		"status": "ready", "auth_status": "logged_in",
		"models": []domain.ClaudeModelOption{{
			WireModel: wireModel, DisplayName: "Claude " + wireModel, SupportsEffort: true, SupportedEffortLevels: efforts,
		}},
	}}
	workspace.UpdatedAt = fixture.service.now().UTC()
	if err := fixture.database.UpdateWorkspaceDetection(fixture.ctx, workspace); err != nil {
		t.Fatal(err)
	}
	now := fixture.service.now().UTC()
	model := domain.Model{
		ID: domain.ClaudeNativeModelID(wireModel), DisplayName: "Claude " + wireModel,
		ProviderID: domain.OfficialClaudeProviderID, Source: domain.ModelSourceClaudeNative,
		Backend: "claude", WireModel: wireModel, WireAPI: "anthropic_messages",
		DefaultEnvGroupID: domain.ClaudeNativeEnvGroupID, CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.UpsertModel(fixture.ctx, model); err != nil {
		t.Fatal(err)
	}
	return model
}

// M4: Claude Official declares its tiers through the Workspace probe; pet
// create, review and the pet model catalog all read that list.
func TestPetToolsUseClaudeOfficialDeclaredEfforts(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	opus := setClaudeEfforts(t, fixture, workspace.ID, "opus", []string{"low", "high"})
	create := func(effort string) (domain.Task, error) {
		return fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
			ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "claude " + effort,
			Request: "Claude 官方档位", ModelID: opus.ID, ReasoningEffort: effort, Start: boolPointer(false),
		})
	}
	if _, err := create("persistent"); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("Claude tier missing from the probe accepted: %v", err)
	}
	if _, err := create("high"); err != nil {
		t.Fatalf("declared Claude tier rejected: %v", err)
	}
	source, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "待评审", Request: "改动代码", Start: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{
		TaskID: source.ID, ReviewModelID: opus.ID, ReasoningEffort: "persistent",
	}); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("review accepted a tier the Claude model does not declare: %v", err)
	}
	if _, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{
		TaskID: source.ID, ReviewModelID: opus.ID, ReasoningEffort: "low",
	}); err == nil || !strings.Contains(err.Error(), "high") {
		t.Fatalf("review accepted a low Claude tier: %v", err)
	}

	// The pet model catalog reports the same list from the pet's Workspace.
	view, err := fixture.service.OwnerAssistant(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	setClaudeEfforts(t, fixture, view.Assistant.PetWorkspaceID, "opus", []string{"low", "high", "max"})
	catalog, err := fixture.service.PetModelCatalog(fixture.ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, model := range catalog.Models {
		if model.ID == opus.ID {
			found = true
			if !reflect.DeepEqual(model.ReasoningEfforts, []string{"low", "high", "max"}) {
				t.Fatalf("pet catalog Claude tiers = %#v", model.ReasoningEfforts)
			}
		}
	}
	if !found || view.Assistant.PetWorkspaceID == "" {
		t.Fatalf("pet catalog has no Claude entry (pet workspace %q): %#v", view.Assistant.PetWorkspaceID, catalog.Models)
	}
}

// S1: an omitted tier follows the model's list instead of a fixed high.
func TestPetToolsDefaultEffortFollowsDeclaredTiers(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	xhighOnly := upsertEffortModel(t, fixture, "model-xhigh-only", []string{"medium", "xhigh", "max"})
	lowOnly := upsertEffortModel(t, fixture, "model-low-only", []string{"minimal", "low", "medium"})
	effortOf := func(task domain.Task) string {
		agents, err := fixture.service.TaskAgents(fixture.ctx, task.ID)
		if err != nil || len(agents) == 0 {
			t.Fatalf("agents=%#v err=%v", agents, err)
		}
		return agents[0].ReasoningEffort
	}
	for _, tc := range []struct{ model, want string }{
		{xhighOnly.ID, "xhigh"}, {lowOnly.ID, "medium"}, {fixture.model.ID, "high"},
	} {
		task, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
			ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "默认档位 " + tc.model,
			Request: "省略推理强度", ModelID: tc.model, Start: boolPointer(false),
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.model, err)
		}
		if got := effortOf(task); got != tc.want {
			t.Fatalf("%s default effort = %q, want %q", tc.model, got, tc.want)
		}
	}
	source, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "待评审", Request: "改动代码", Start: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	review, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{TaskID: source.ID, ReviewModelID: xhighOnly.ID})
	if err != nil {
		t.Fatalf("review without high in the list failed: %v", err)
	}
	if got := effortOf(domain.Task{ID: review.ID}); got != "xhigh" {
		t.Fatalf("review default effort = %q, want xhigh", got)
	}
	if _, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{TaskID: source.ID, ReviewModelID: lowOnly.ID}); err == nil || !strings.Contains(err.Error(), "不低于 high") {
		t.Fatalf("review picked a tier below high: %v", err)
	}
}

func TestDefaultReasoningEffort(t *testing.T) {
	for _, tc := range []struct {
		declared []string
		review   bool
		want     string
		ok       bool
	}{
		{nil, true, "high", true},
		{[]string{"low", "high", "max"}, true, "high", true},
		{[]string{"low", "max", "xhigh"}, true, "xhigh", true},
		{[]string{"low", "medium"}, true, "", false},
		{[]string{"low", "medium"}, false, "medium", true},
		{[]string{"turbo"}, false, "turbo", true},
		// Malformed catalog entries never become the default.
		{[]string{"high max"}, false, "high", true},
		{[]string{"high max"}, true, "high", true},
		{[]string{"high max", "low"}, false, "low", true},
		{[]string{"high max", " XHigh "}, true, "xhigh", true},
	} {
		got, ok := defaultReasoningEffort(tc.declared, tc.review)
		if got != tc.want || ok != tc.ok {
			t.Errorf("defaultReasoningEffort(%v, %v) = %q, %v; want %q, %v", tc.declared, tc.review, got, ok, tc.want, tc.ok)
		}
	}
}

// M6: the official runtime model records whether the catalog offers Fast so
// execution can drop a stored Fast choice for a model without it.
func TestOfficialCodexRuntimeModelRecordsFastSupport(t *testing.T) {
	fixture, project, workspace := petReviewFixture(t)
	now := fixture.service.now().UTC()
	account := domain.CodexAccount{
		ID: "account-fast", Label: "Fast", Status: "ready", CredentialConfigured: true,
		AvailableModels: []domain.CodexModelOption{
			{WireModel: "gpt-fast", DisplayName: "Fast", ServiceTiers: []domain.CodexServiceTier{{ID: "priority", Name: "Fast"}}},
			{WireModel: "gpt-slow", DisplayName: "Slow", ServiceTiers: []domain.CodexServiceTier{}},
			{WireModel: "gpt-unknown", DisplayName: "Unknown"},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := fixture.database.UpsertCodexAccount(fixture.ctx, account); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		wire        string
		want, known bool
	}{{"gpt-fast", true, true}, {"gpt-slow", false, true}, {"gpt-unknown", false, false}} {
		modelID := domain.OfficialCodexModelID(account.ID, tc.wire)
		if err := fixture.database.UpsertModel(fixture.ctx, domain.Model{
			ID: modelID, DisplayName: tc.wire, ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
			CodexAccountID: account.ID, Backend: "codex", WireModel: tc.wire, WireAPI: "responses", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
			ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "fast " + tc.wire, Request: "Fast 档位",
			ModelID: modelID, Start: boolPointer(false),
		}); err != nil {
			t.Fatal(err)
		}
		model, err := fixture.database.Model(fixture.ctx, modelID)
		if err != nil {
			t.Fatal(err)
		}
		value, known := model.Capabilities["supports_fast_mode"].(bool)
		if known != tc.known || value != tc.want {
			t.Fatalf("%s supports_fast_mode = %v (known %v), want %v (known %v)", tc.wire, value, known, tc.want, tc.known)
		}
	}
}

// S1: a catalog holding only malformed entries declares nothing, so an omitted
// reasoning_effort falls back to high and the malformed string is never saved.
func TestPetToolsDefaultEffortIgnoresMalformedTiers(t *testing.T) {
	if got := cleanReasoningEfforts([]string{"high max", " High ", "x!", "", "ultra", "HIGH"}); !slices.Equal(got, []string{"high", "ultra"}) {
		t.Fatalf("cleanReasoningEfforts = %v", got)
	}
	fixture, project, workspace := petReviewFixture(t)
	malformed := upsertEffortModel(t, fixture, "model-malformed-tiers", []string{"high max"})
	task, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "非法目录", Request: "省略推理强度",
		ModelID: malformed.ID, Start: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	agents, err := fixture.service.TaskAgents(fixture.ctx, task.ID)
	if err != nil || len(agents) == 0 {
		t.Fatalf("agents=%#v err=%v", agents, err)
	}
	if got := agents[0].ReasoningEffort; got != "high" {
		t.Fatalf("default effort for a malformed catalog = %q, want high", got)
	}
	source, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "待评审", Request: "改动代码", Start: boolPointer(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	review, err := fixture.service.PetRequestCodeReview(fixture.ctx, PetRequestCodeReviewInput{TaskID: source.ID, ReviewModelID: malformed.ID})
	if err != nil {
		t.Fatal(err)
	}
	reviewAgents, err := fixture.service.TaskAgents(fixture.ctx, review.ID)
	if err != nil || len(reviewAgents) == 0 {
		t.Fatalf("agents=%#v err=%v", reviewAgents, err)
	}
	if got := reviewAgents[0].ReasoningEffort; got != "high" {
		t.Fatalf("review default effort for a malformed catalog = %q, want high", got)
	}
	if _, err := fixture.service.PetCreateTask(fixture.ctx, PetCreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "显式非法", Request: "x",
		ModelID: malformed.ID, ReasoningEffort: "high max", Start: boolPointer(false),
	}); err == nil {
		t.Fatal("an explicit malformed reasoning_effort was accepted")
	}
}
