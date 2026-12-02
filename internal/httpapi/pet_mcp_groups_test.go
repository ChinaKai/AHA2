package httpapi

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPetMCPGroupedAndLegacyCallsUseSameHTTPGates(t *testing.T) {
	h := newCoreMCPHarness(t)
	base := createHardwareAPITask(t, h.database)
	pet := createPetDomainHTTPTask(t, h, base)
	turn := createCoreTurn(t, h.database, pet, "main", "pet-grouped-discovery")
	token := h.issue(pet.ID, "main", turn.ID)
	url := h.server.URL + "/api/v1/pet/mcp"
	group := "aha_project"
	legacy := "aha_list_projects"
	args := map[string]any{"action": "list"}

	status, names, _ := coreMCPToolsList(t, url, token)
	if status != http.StatusOK || !slices.Contains(names, group) || slices.Contains(names, legacy) {
		t.Fatalf("discovery status=%d grouped=%v legacy=%v", status, slices.Contains(names, group), slices.Contains(names, legacy))
	}
	compare := func(wantError bool) {
		t.Helper()
		old := coreMCPCallTool(t, url, token, legacy, map[string]any{})
		current := coreMCPCallTool(t, url, token, group, args)
		if current.Status != http.StatusOK || current.Status != old.Status ||
			current.IsError != wantError || old.IsError != wantError || current.Text != old.Text {
			t.Fatalf("group and alias differ: %#v / %#v", current, old)
		}
	}
	compare(false)
	bad := coreMCPCallTool(t, url, token, group, map[string]any{"action": legacy})
	if !bad.IsError || !strings.Contains(bad.Text, "valid action") {
		t.Fatalf("legacy name accepted in action selector: %#v", bad)
	}

	now := time.Now().UTC()
	assistant, err := h.database.EnsureOwnerAssistant(h.ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.database.UpdateOwnerPetPermissions(h.ctx, assistant.ID, false, false, false, false, false, false, false, false, now); err != nil {
		t.Fatal(err)
	}
	compare(true)
	_, after, _ := coreMCPToolsList(t, url, token)
	if !slices.Contains(after, group) || slices.Contains(after, legacy) {
		t.Fatal("grouped discovery changed with permission revocation")
	}

	foreign := createCoreTurn(t, h.database, base, "main", "")
	foreignToken := h.issue(base.ID, "main", foreign.ID)
	for _, name := range []string{group, legacy} {
		if result := coreMCPCallTool(t, url, foreignToken, name, args); result.Status != http.StatusForbidden {
			t.Fatalf("foreign Task reached %s: %#v", name, result)
		}
	}
}
