package app

import (
	"reflect"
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
