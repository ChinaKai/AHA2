package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

type deadLetterSender struct {
	app.PetChannelSender
	sends atomic.Int32
}

func (s *deadLetterSender) SendPetTaskChannelMessage(context.Context, app.PetChannelSendRequest) (domain.ChannelDelivery, error) {
	s.sends.Add(1)
	return domain.ChannelDelivery{}, fmt.Errorf("unexpected send")
}

func TestChannelDeadLettersOwnerAndPet(t *testing.T) {
	f := newChannelApprovalFixture(t)
	ctx, db, instance, conv := context.Background(), f.database, f.instance.ID, f.conversation.ID
	fake := new(deadLetterSender)
	f.service.SetPetChannelSender(fake)
	now := time.Now().UTC()
	assistant, err := db.EnsureOwnerAssistant(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateOwnerPetSettings(ctx, assistant.ID, true, "", nil, now); err != nil {
		t.Fatal(err)
	}
	permission := func(enabled bool) {
		t.Helper()
		if err := db.UpdateOwnerPetPermissions(ctx, assistant.ID, true, false, false, false, false, false, enabled, false, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(task domain.Task) string {
		t.Helper()
		turn := createCoreTurn(t, db, task, "main", domain.NewID("test"))
		token, err := f.capabilities.Issue(task.ID, "main", turn.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	ordinary, pet := issue(f.base), issue(f.pet)
	// Local fixture: enqueue once to get a valid source, then simulate permanent
	// failures without starting a channel runtime.
	seed, _, _, err := db.EnqueueTaskChannelOutreach(ctx, f.base.ID, "fixture", "dead-source", "blocker", "private-marker", "", []string{f.participant.ID}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimChannelDeliveries(ctx, instance, 10, now.Add(time.Second), time.Minute)
	if err != nil || len(claimed) != 1 || claimed[0].ID != seed.ID {
		t.Fatalf("fixture claim %d %v", len(claimed), err)
	}
	if err := db.NackChannelDelivery(ctx, instance, seed.ID, claimed[0].LeaseID, "private-marker", "unknown", 0, true, "", now); err != nil {
		t.Fatal(err)
	}
	ids := []string{seed.ID}
	add := func(n int) string {
		t.Helper()
		d := seed
		d.ID = domain.NewID("channel_delivery")
		d.IdempotencyKey = d.ID
		d.State = "dead_letter"
		d.StreamSequence += int64(n)
		d.UpdatedAt = now.Add(time.Duration(n) * time.Millisecond)
		d.OutcomeCertainty = "confirmed_failure"
		if n < 5 {
			d.OutcomeCertainty = "unknown"
		}
		if _, err := db.EnqueueChannelDelivery(ctx, d); err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	for i := 1; i < 135; i++ {
		ids = append(ids, add(i))
	}
	url := f.server.URL + "/api/v1/channel-instances/" + instance + "/dead-letters"
	mcp := f.server.URL + "/api/v1/pet/mcp"
	const tool = "aha_channel_dead_letters"
	call := func(action string, input map[string]any) coreMCPToolCall {
		t.Helper()
		return coreMCPCallTool(t, mcp, pet, tool, map[string]any{"action": action, "input": input})
	}
	namesStatus, names, _ := coreMCPToolsList(t, mcp, pet)
	if namesStatus != http.StatusOK || !slices.Contains(names, tool) {
		t.Fatal("missing grouped tool")
	}
	foreign := coreMCPCallTool(t, mcp, ordinary, tool, map[string]any{"action": "list", "input": map[string]any{"instance_id": instance}})
	if foreign.Status != http.StatusForbidden {
		t.Fatal("ordinary task accepted")
	}
	check := func(r *http.Response, want ...int) {
		t.Helper()
		defer r.Body.Close()
		for _, status := range want {
			if r.StatusCode == status {
				return
			}
		}
		t.Fatalf("HTTP status %d, expected %v", r.StatusCode, want)
	}
	check(agentRequest(t, url, http.MethodGet, pet, nil), 401, 403)
	check(agentRequest(t, url+"/skip", http.MethodPost, pet, map[string]any{}), 401, 403)
	check(requestJSON(t, f.client, http.MethodPost, url+"/skip", map[string]any{}, ""), 403)
	check(requestJSON(t, f.client, http.MethodPost, url+"/skip", map[string]any{}, f.csrf), 400)
	check(requestJSON(t, f.client, http.MethodGet, url+"?limit=101", nil, ""), 400)
	list := map[string]any{"instance_id": instance, "conversation_id": conv, "limit": 100}
	permission(false)
	if !call("list", list).IsError {
		t.Fatal("view_tasks sufficed")
	}
	permission(true)
	first := call("list", list)
	var page store.DeadLetterPage
	decodeMCPText(t, first, &page)
	if page.Total != 135 || page.Unknown != 5 || len(page.Items) != 100 || page.Next == "" || strings.Contains(first.Text, "private-marker") {
		t.Fatal("inventory scope or privacy")
	}
	list["cursor"] = page.Next
	decodeMCPText(t, call("list", list), &page)
	if len(page.Items) != 35 {
		t.Fatal("pet pagination")
	}
	if !coreMCPCallTool(t, mcp, pet, "pet_request_approval", map[string]any{"kind": store.DeadLetterApprovalKind, "title": "forged", "summary": "forged"}).IsError {
		t.Fatal("forged specialized approval")
	}
	request := func() string {
		t.Helper()
		var approval struct {
			ID string `json:"approval_id"`
		}
		decodeMCPText(t, call("request_skip", map[string]any{"instance_id": instance, "conversation_id": conv, "delivery_ids": ids, "reason": "只跳过清单中的死信，不再发送"}), &approval)
		stored, err := db.PetApproval(ctx, approval.ID)
		if err != nil || stored.Kind != store.DeadLetterApprovalKind || !strings.Contains(stored.Summary, "135") || !strings.Contains(stored.Summary, "5 条结果未知") || strings.Contains(stored.Payload, "private-marker") {
			t.Fatal("approval content")
		}
		return approval.ID
	}
	resolveURL := func(id string) string { return f.server.URL + "/api/v1/pet/approvals/" + id + "/resolve" }
	resolve := func(id, decision string) {
		t.Helper()
		check(requestJSON(t, f.client, http.MethodPost, resolveURL(id), map[string]any{"decision": decision, "decision_reason": "test"}, f.csrf), 200)
	}
	execute := func(id string) coreMCPToolCall {
		return call("execute_skip", map[string]any{"instance_id": instance, "approval_id": id})
	}
	generic, err := f.service.CreatePetApproval(ctx, app.PetApprovalInput{Kind: "owner_decision", Title: "skip", Summary: "skip these", Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	resolve(generic.ID, "approve")
	if !execute(generic.ID).IsError {
		t.Fatal("generic decision accepted")
	}
	denied := request()
	resolve(denied, "reject")
	if !execute(denied).IsError {
		t.Fatal("rejected approval accepted")
	}
	id := request()
	check(agentRequest(t, resolveURL(id), http.MethodPost, pet, map[string]any{"decision": "approve"}), 401, 403)
	if !execute(id).IsError {
		t.Fatal("pending approval accepted")
	}
	resolve(id, "approve")
	later := add(136)
	permission(false)
	if !execute(id).IsError {
		t.Fatal("revoked permission ignored")
	}
	permission(true)
	if !call("execute_skip", map[string]any{"instance_id": "wrong", "approval_id": id}).IsError {
		t.Fatal("wrong instance")
	}
	if !call("execute_skip", map[string]any{"instance_id": instance, "approval_id": id, "delivery_ids": []string{later}}).IsError {
		t.Fatal("overridden selection")
	}
	var result store.DeadLetterSkipResult
	decodeMCPText(t, execute(id), &result)
	if result.Skipped != 135 || result.Rejected != 0 || result.Remaining != 1 {
		t.Fatalf("pet result %+v", result)
	}
	decodeMCPText(t, execute(id), &result)
	if result.Skipped != 0 || result.Already != 135 || result.Remaining != 1 {
		t.Fatal("non-idempotent retry")
	}
	r := requestJSON(t, f.client, http.MethodGet, url, nil, "")
	defer r.Body.Close()
	var remaining store.DeadLetterPage
	if err := json.NewDecoder(r.Body).Decode(&remaining); err != nil || remaining.Total != 1 || remaining.Items[0].ID != later {
		t.Fatal("unexpected Web page")
	}
	last := add(137)
	body := map[string]any{"conversation_id": conv, "items": []store.DeadLetterRef{remaining.Items[0].DeadLetterRef}, "confirm_skip_without_resend": true}
	r = requestJSON(t, f.client, http.MethodPost, url+"/skip", body, f.csrf)
	defer r.Body.Close()
	if err := json.NewDecoder(r.Body).Decode(&result); err != nil || result.Skipped != 1 || result.Remaining != 1 || result.Outcomes[later] != "skipped" {
		t.Fatal("Web fixed list")
	}
	if d, err := db.ChannelDelivery(ctx, last); err != nil || d.State != "dead_letter" || fake.sends.Load() != 0 {
		t.Fatal("new row changed or sender called")
	}
	if all, err := db.ChannelDeliveries(ctx, instance, 500); err != nil || len(all) != 137 {
		t.Fatal("history removed or replay added")
	}
	t.Log("pet 100+35, approved=135, unknown=5, retried=135, Web skipped=1, later untouched=1, fake sends=0")
}
