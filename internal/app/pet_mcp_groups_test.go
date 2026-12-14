package app

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
)

func TestPetMCPGroupsKeepEveryAliasAndSchemaField(t *testing.T) {
	legacy := map[string]gateway.ChatTool{}
	for _, tool := range allPetMCPTools() {
		legacy[tool.Name] = tool
	}
	published := map[string]gateway.ChatTool{}
	for _, tool := range advertisedPetMCPTools() {
		if _, exists := published[tool.Name]; exists {
			t.Fatalf("duplicate tool %s", tool.Name)
		}
		published[tool.Name] = tool
	}
	if len(legacy) != 123 || len(published) != 56 {
		t.Fatalf("legacy=%d published=%d", len(legacy), len(published))
	}
	allowed := petMCPAllowedTools(domain.Task{ID: petTaskID})
	checkAllowed := func(name string) {
		t.Helper()
		if !slices.Contains(allowed, "mcp__aha2-pet__"+name) {
			t.Errorf("Claude permission list is missing %s", name)
		}
	}

	moved := map[string]bool{"aha_pet_permissions": true}
	for _, group := range petMCPGroups {
		checkAllowed(group.name)
		if _, exists := legacy[group.name]; exists {
			t.Fatalf("group %s shadows a legacy tool", group.name)
		}
		tool := published[group.name]
		properties := tool.Parameters["properties"].(map[string]any)
		actions := properties["action"].(map[string]any)["enum"].([]string)
		fields := properties["input"].(map[string]any)["properties"].(map[string]any)
		if len(actions) != len(group.actions) {
			t.Fatalf("%s advertised actions %v", group.name, actions)
		}
		seen := map[string]bool{}
		for _, action := range group.actions {
			t.Run(group.name+"/"+action.action, func(t *testing.T) {
				original := legacy[action.tool].Parameters
				if original == nil {
					original = petMCPGroupedInputs[action.tool]
					if direct, _, err := resolvePetMCPCall(action.tool, json.RawMessage(`{}`)); err == nil || direct != "" {
						t.Fatalf("grouped-only handler is callable directly: %s", action.tool)
					}
				}
				if seen[action.action] || moved[action.tool] || original == nil {
					t.Fatalf("duplicate action, duplicate target or unknown handler: %#v", action)
				}
				seen[action.action] = true
				moved[action.tool] = true
				if !slices.Contains(actions, action.action) {
					t.Fatal("action is missing from the enum")
				}
				required, _ := original["required"].([]string)
				if got, want := petMCPRequiredHints(tool.Description)[action.action], strings.Join(required, ","); got != want {
					t.Fatalf("requirement of %s is %q, want %q", action.action, got, want)
				}
				for name, field := range original["properties"].(map[string]any) {
					want := maps.Clone(field.(map[string]any))
					got, _ := fields[name].(map[string]any)
					got = maps.Clone(got)
					delete(want, "description")
					delete(got, "description")
					if !reflect.DeepEqual(got, want) {
						t.Errorf("input.%s: %v, want %v", name, got, want)
					}
				}
				raw := json.RawMessage(`{"test_marker": [null, false, 0, {"unknown":"passed to the handler"}]}`)
				args := json.RawMessage(`{"action":"` + action.action + `","input":` + string(raw) + `}`)
				name, inputs, err := resolvePetMCPCall(group.name, args)
				if err != nil || name != action.tool || string(inputs) != string(raw) {
					t.Fatalf("resolved %s/%s: %v", name, inputs, err)
				}
			})
		}
	}
	for name := range legacy {
		checkAllowed(name)
		if _, visible := published[name]; visible == moved[name] {
			t.Errorf("%s visible=%v moved=%v", name, visible, moved[name])
		}
		// Legacy names bypass the envelope and keep their existing arguments.
		raw := json.RawMessage(`{"old":"shape"}`)
		got, args, err := resolvePetMCPCall(name, raw)
		if got != name || string(args) != string(raw) || err != nil {
			t.Errorf("legacy %s changed at dispatch", name)
		}
	}
}

// petMCPRequiredHints reads "Required: a/b(x,y) c(z)." back into the
// required fields of each action.
func petMCPRequiredHints(description string) map[string]string {
	hints := map[string]string{}
	_, summary, found := strings.Cut(description, " Required: ")
	if !found {
		return hints
	}
	for _, entry := range strings.Fields(strings.TrimSuffix(summary, ".")) {
		names, fields, ok := strings.Cut(strings.TrimSuffix(entry, ")"), "(")
		if !ok {
			continue
		}
		for _, name := range strings.Split(names, "/") {
			hints[name] = fields
		}
	}
	return hints
}

func TestPetMCPGroupEnvelopeValidation(t *testing.T) {
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"action":false}`, `{"action":"create_or_update"}`,
		`{"action":"list","input":null}`, `{"action":"list","input":[]}`,
		`{"action":"list","resource_id":"flat"}`, `{"action":"list"}{}`,
	} {
		if name, _, err := resolvePetMCPCall("aha_hardware_resource", json.RawMessage(raw)); err == nil || name != "" {
			t.Errorf("invalid envelope was dispatched: %s", raw)
		}
	}
	name, args, err := resolvePetMCPCall("aha_hardware_resource", json.RawMessage(`{"action":"list"}`))
	if err != nil || name != "aha_hardware_resources" || string(args) != "{}" {
		t.Fatalf("argumentless action = %s %s %v", name, args, err)
	}
}

func TestPetMCPGroupsRespectLivePermissionsAndApprovalKinds(t *testing.T) {
	f := newPetTaskFixture(t)
	assistant, err := f.database.EnsureOwnerAssistant(f.ctx, f.createdAt)
	if err != nil {
		t.Fatal(err)
	}
	permissions := func(view, models, system bool) {
		t.Helper()
		if err := f.database.UpdateOwnerPetPermissions(f.ctx, assistant.ID, view, false, false, false, models, false, false, system, f.createdAt); err != nil {
			t.Fatal(err)
		}
	}
	call := func(tool, action, args string) (string, error) {
		return f.service.PetMCPToolForTask(f.ctx, petTaskID, tool,
			json.RawMessage(`{"action":"`+action+`","input":`+args+`}`))
	}
	permissions(false, false, false)
	for _, group := range petMCPGroups {
		for _, action := range group.actions {
			if _, groupedOnly := petMCPGroupedInputs[action.tool]; groupedOnly {
				continue // The grouped-only Turn and live permission checks have their own regression test.
			}
			if petToolAllowed(domain.OwnerAssistant{}, action.tool) {
				continue
			}
			t.Run(group.name+"/"+action.action, func(t *testing.T) {
				_, original := f.service.PetMCPToolForTask(f.ctx, petTaskID, action.tool, json.RawMessage(`{}`))
				_, grouped := call(group.name, action.action, `{}`)
				if original == nil || grouped == nil || original.Error() != grouped.Error() {
					t.Fatalf("permission results differ: %v / %v", original, grouped)
				}
			})
		}
	}
	permissions(true, true, true)
	for _, tc := range []struct {
		tool, action, args string
	}{
		{"aha_hardware_resource", "update", `{"mode":"serial"}`}, // No implicit create.
		{"aha_hardware_resource", "create", `{"mode":"serial","password":"test-marker"}`},
		{"aha_mail_account", "create", `{"name":"test","from_address":"test@example.test","auth_code":"test-marker"}`},
		{"aha_mcp_server", "request_create", `{"name":"test","transport":"http","url":"https://example.test/mcp","reason":"test approval","headers":{"X-Test":"test-marker"}}`},
		{"aha_model", "request_delete", `{"model_ids":["` + f.model.ID + `"]}`}, // Missing reason.
	} {
		result, err := call(tc.tool, tc.action, tc.args)
		if err == nil || strings.Contains(err.Error(), "test-marker") || result != "" {
			t.Errorf("%s/%s must fail without echoing any value: %v", tc.tool, tc.action, err)
		}
	}
	if pending, err := f.database.CountPendingPetApprovals(f.ctx); err != nil || pending != 0 {
		t.Fatalf("invalid calls created %d approvals: %v", pending, err)
	}
	for _, tc := range []struct{ action, args, kind string }{
		{"request_delete_one", `{"model_id":"` + f.model.ID + `","reason":"isolated approval test"}`, "delete_model"},
		{"request_delete", `{"model_ids":["` + f.model.ID + `"],"reason":"isolated approval test"}`, "delete_models"},
	} {
		raw, err := call("aha_model", tc.action, tc.args)
		var approval domain.PetApproval
		if err != nil || json.Unmarshal([]byte(raw), &approval) != nil || approval.Kind != tc.kind || approval.Status != petApprovalPending {
			t.Fatalf("%s did not create the original pending approval kind: %v", tc.action, err)
		}
		if _, err := f.database.Model(f.ctx, f.model.ID); err != nil {
			t.Fatalf("model was deleted without approval: %v", err)
		}
	}
	permissions(true, false, false)
	before, err := f.service.PetCapabilities(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range before.Tools {
		switch tool.Name {
		case "aha_model":
			if !slices.Equal(tool.Actions, []string{"catalog"}) {
				t.Errorf("model capability directory includes ungranted actions: %v", tool.Actions)
			}
		case "aha_mcp_server":
			t.Error("capabilities listed MCP admin without manage_system")
		}
	}
	if _, err := call("aha_model", "request_delete_one", `{}`); err == nil {
		t.Fatal("revoked permission stayed effective through the grouped name")
	}
}
