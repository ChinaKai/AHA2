package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// newPetMCPAuthServer builds the real HTTP handler with an in-memory capability
// store, so the pet MCP tests exercise the route middleware as production does.
func newPetMCPAuthServer(t *testing.T) (*Server, *agentapi.Capabilities, string) {
	t.Helper()
	capabilities := agentapi.NewCapabilities()
	token, err := capabilities.Issue("task_pet", "main", "turn-pet", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{AgentCapabilities: capabilities}), capabilities, token
}

func TestPetMCPNotificationsAreAcceptedWithoutJSON(t *testing.T) {
	server, _, token := newPetMCPAuthServer(t)
	for _, method := range []string{
		"notifications/initialized",
		"notifications/cancelled",
		"notifications/progress",
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/pet/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","method":"`+method+`"}`))
		request.RemoteAddr = "127.0.0.1:12345"
		request.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusAccepted || recorder.Body.Len() != 0 {
			t.Fatalf("%s: status=%d body=%q", method, recorder.Code, recorder.Body.String())
		}
	}
}

func TestPetMCPRequestLimitCoversBase64Attachment(t *testing.T) {
	t.Parallel()
	// base64 expands 3 bytes to 4; the request limit must leave room for the
	// encoded 200MiB storage cap plus JSON overhead.
	if petMCPMaxRequestBytes < maxAttachmentBytes*4/3 {
		t.Fatalf("petMCPMaxRequestBytes = %d, want at least %d", petMCPMaxRequestBytes, maxAttachmentBytes*4/3)
	}
}

func TestPetMCPPingReturnsResult(t *testing.T) {
	server, _, token := newPetMCPAuthServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/pet/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"ping"}`))
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"result"`) {
		t.Fatalf("status=%d body=%q", recorder.Code, recorder.Body.String())
	}
}

func TestPetMCPTaskResultPagination(t *testing.T) {
	fixture := newTaskDetailFixture(t, false)
	ctx := context.Background()
	now := time.Now().UTC()
	assistant, err := fixture.database.EnsureOwnerAssistant(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	setViewTasks := func(allow bool) {
		t.Helper()
		if err := fixture.database.UpdateOwnerPetPermissions(ctx, assistant.ID, allow, false, false, false, false, false, false, false, now); err != nil {
			t.Fatal(err)
		}
	}
	setViewTasks(true)
	input := domain.Message{
		ID: domain.NewID("message"), TaskID: fixture.task.ID, Role: "user", Sender: "owner", Content: "go", CreatedAt: now,
	}
	if err := fixture.database.AddMessage(ctx, input); err != nil {
		t.Fatal(err)
	}
	result := "首🚀\n" + strings.Repeat("结果", 1800)
	turn := domain.Turn{
		ID: domain.NewID("turn"), TaskID: fixture.task.ID, AgentID: "main", Sequence: 1, InputMessageID: input.ID,
		Status: domain.TurnSucceeded, Result: result, RuntimeConfigSnapshotID: fixture.task.RuntimeConfigSnapshotID,
		QueuedAt: now, FinishedAt: now,
	}
	if err := fixture.database.CreateTurn(ctx, turn); err != nil {
		t.Fatal(err)
	}

	_, capabilities, token := newPetMCPAuthServer(t)
	server := New(Config{Store: fixture.database, App: fixture.app, AgentCapabilities: capabilities})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/pet/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":8,"method":"tools/list"}`))
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	var list struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema struct {
					Properties map[string]struct {
						Type             string
						Minimum, Maximum *int
					}
				}
			}
		}
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("tools/list status=%d, err=%v", recorder.Code, err)
	}
	found := 0
	for _, tool := range list.Result.Tools {
		var limitName string
		var cap int
		switch tool.Name {
		case "aha_task_detail":
			limitName, cap = "limit", 2000
		case "aha_task_turns":
			limitName, cap = "result_limit", 3000
			if legacyLimit := tool.InputSchema.Properties["limit"]; legacyLimit.Maximum == nil || *legacyLimit.Maximum != 50 {
				t.Fatalf("legacy turns limit: %+v", legacyLimit)
			}
		default:
			continue
		}
		found++
		properties := tool.InputSchema.Properties
		offset, limit := properties["offset"], properties[limitName]
		if properties["turn_id"].Type != "string" || offset.Type != "integer" || offset.Minimum == nil || *offset.Minimum != 0 ||
			limit.Type != "integer" || limit.Minimum == nil || *limit.Minimum != 1 || limit.Maximum == nil || *limit.Maximum != cap {
			t.Fatalf("%s paging schema: %+v", tool.Name, properties)
		}
	}
	if found != 2 {
		t.Fatalf("paging tools found = %d, want 2", found)
	}

	args := `{"task_id":"` + fixture.task.ID + `","turn_id":"` + turn.ID + `","offset":1`
	detail := callPetMCPTool(t, server, token, "aha_task_detail", args+`,"limit":2}`)
	turns := callPetMCPTool(t, server, token, "aha_task_turns", args+`,"result_limit":2}`)
	var taskResult app.PetTaskDetail
	var turnResults []app.PetTurnBrief
	if detail.Status != http.StatusOK || detail.IsError || json.Unmarshal([]byte(detail.Text), &taskResult) != nil ||
		taskResult.TurnID != turn.ID || taskResult.LastResult == nil || *taskResult.LastResult != "🚀\n" {
		t.Fatalf("detail result: %+v", detail)
	}
	if turns.Status != http.StatusOK || turns.IsError || json.Unmarshal([]byte(turns.Text), &turnResults) != nil ||
		len(turnResults) != 1 || turnResults[0].ID != turn.ID || turnResults[0].Result == nil || *turnResults[0].Result != "🚀\n" {
		t.Fatalf("turn result: %+v", turns)
	}
	for _, meta := range []*app.PetTurnResultMeta{taskResult.PetTurnResultMeta, turnResults[0].PetTurnResultMeta} {
		if meta == nil || !meta.Truncated || meta.TotalChars != 3603 || meta.Offset != 1 || meta.NextOffset == nil || *meta.NextOffset != 3 {
			t.Fatalf("unexpected page metadata: %+v", meta)
		}
	}
	invalid := callPetMCPTool(t, server, token, "aha_task_turns", args+`,"result_limit":0}`)
	if invalid.Status != http.StatusOK || !invalid.IsError || !strings.Contains(invalid.Text, "result_limit must be") {
		t.Fatalf("invalid limit: %+v", invalid)
	}
	setViewTasks(false)
	denied := callPetMCPTool(t, server, token, "aha_task_detail", args+`}`)
	if denied.Status != http.StatusOK || !denied.IsError || denied.Text != app.ErrCodePetPermissionDenied+": owner 未开启该工具权限" {
		t.Fatalf("view_tasks denial: %+v", denied)
	}
}
