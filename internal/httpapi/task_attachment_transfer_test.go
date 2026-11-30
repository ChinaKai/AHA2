package httpapi

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/auth"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func TestPetCannotUsePeerMessageForSameProjectAttachment(t *testing.T) {
	h := newCoreMCPHarness(t)
	base := createHardwareAPITask(t, h.database)
	pet := createPetTaskInStore(t, h.database, base)
	turn := createCoreTurn(t, h.database, pet, "main", "batch-pet-peer-guard")
	snapshot, err := h.database.RuntimeSnapshot(h.ctx, pet.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	target, err := h.service.CreateTask(h.ctx, app.CreateTaskInput{
		ProjectID: pet.ProjectID, WorkspaceID: pet.WorkspaceID, Title: "Same-project peer",
		Request: "fixture only", ModelID: snapshot.ModelID, AllowSystemProject: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	createCoreTurn(t, h.database, target, "main", "batch-pet-peer-target")
	attachment, err := h.database.CreateAttachment(h.ctx, pet.ID, "source.txt", "text/plain", []byte("fixture content"), time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Exercise the service guard directly. The HTTP core tool catalog already
	// filters task_message for the pet, and a cross-project target would be
	// rejected even if the service's pet-specific check disappeared.
	claims := agentapi.Claims{TaskID: pet.ID, AgentID: "main", TurnID: turn.ID}
	delivery, err := h.service.SubmitPeerTaskMessage(h.ctx, claims, target.ID, "", []string{attachment.ID})
	if !errors.Is(err, app.ErrAgentCallForbidden) {
		t.Fatalf("expected pet peer-message denial, got message_id=%q err=%v", delivery.MessageID, err)
	}
	if items, err := h.database.ListTaskAttachmentsIncludingDrafts(h.ctx, target.ID); err != nil || len(items) != 0 {
		t.Fatalf("target attachments after denial: %v, err=%v", items, err)
	}
	if inbox, err := h.database.PendingAgentInbox(h.ctx, target.ID, "main"); err != nil || len(inbox) != 0 {
		t.Fatalf("target inbox after denial: %v, err=%v", inbox, err)
	}
}

func TestPetTaskAttachmentTransfer(t *testing.T) {
	h := newCoreMCPHarness(t)
	target := createHardwareAPITask(t, h.database)
	foreign := createHardwareAPITask(t, h.database)
	pet := createPetTaskInStore(t, h.database, target)
	targetTurn := createCoreTurn(t, h.database, target, "main", "batch-transfer-target")
	oldTurn := createCoreTurn(t, h.database, pet, "main", "batch-transfer-old")
	oldToken := h.issue(pet.ID, "main", oldTurn.ID)
	petURL, coreURL := h.server.URL+"/api/v1/pet/mcp", h.server.URL+"/api/v1/agent/core/mcp"
	setMessagePermission := func(allowed bool) {
		t.Helper()
		now := time.Now()
		assistant, err := h.database.EnsureOwnerAssistant(h.ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		// The target is active. No task-management or view permission is needed.
		if err := h.database.UpdateOwnerPetPermissions(h.ctx, assistant.ID, false, false, false, allowed, false, false, false, false, now); err != nil {
			t.Fatal(err)
		}
	}
	setMessagePermission(true)
	data := make([]byte, 8<<20)
	upload := func(token, name string) domain.Attachment {
		t.Helper()
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		response := agentMultipartRequest(t, h.server.URL+"/api/v1/agent/turn/attachments", token, name, data)
		var result struct{ Attachment domain.Attachment }
		decodeResponse(t, response, &result)
		item := result.Attachment
		if response.StatusCode != http.StatusCreated || item.TaskID != pet.ID || item.Size != int64(len(data)) || item.SHA256 != hex.EncodeToString(digest[:]) {
			t.Fatalf("upload status=%d item=%+v", response.StatusCode, item)
		}
		return item
	}
	prior := upload(oldToken, "previous-turn.bin")
	bind := coreMCPCallTool(t, coreURL, oldToken, "attachment_bind", map[string]any{
		"message": "source binding", "attachment_ids": []string{prior.ID},
	})
	if bind.Status != http.StatusOK || bind.IsError {
		t.Fatalf("source bind: %+v", bind)
	}
	var err error
	prior, err = h.database.Attachment(h.ctx, pet.ID, prior.ID)
	if err != nil || prior.MessageID == "" {
		t.Fatalf("prior binding=%+v err=%v", prior, err)
	}
	oldTurn.Status = domain.TurnSucceeded
	if err := h.database.UpdateTurn(h.ctx, oldTurn, domain.TurnRunning); err != nil {
		t.Fatal(err)
	}
	oldRound, err := h.database.Round(h.ctx, oldTurn.RoundID)
	if err != nil {
		t.Fatal(err)
	}
	oldRound.Status = domain.RoundCompleted
	if err := h.database.UpdateRound(h.ctx, oldRound, domain.RoundRunning); err != nil {
		t.Fatal(err)
	}
	currentTurn := createCoreTurn(t, h.database, pet, "main", "batch-transfer-current")
	petToken := h.issue(pet.ID, "main", currentTurn.ID)
	current := upload(petToken, "current-turn.bin")
	seed := func(taskID, name string) domain.Attachment {
		t.Helper()
		item, err := h.database.CreateAttachment(h.ctx, taskID, name, "application/octet-stream", []byte(name), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	targetDraft := seed(target.ID, "target-draft.bin")
	foreignFile := seed(foreign.ID, "foreign.bin")
	tooLarge := seed(pet.ID, "legacy-oversize.bin")
	auditDB, err := sql.Open("sqlite", h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer auditDB.Close()
	if _, err := auditDB.Exec(`UPDATE attachments SET size_bytes=? WHERE id=?`, maxAttachmentBytes+1, tooLarge.ID); err != nil {
		t.Fatal(err)
	}
	send := func(token string, ids ...string) coreMCPToolCall {
		t.Helper()
		return coreMCPCallTool(t, petURL, token, "aha_send_task_message", map[string]any{
			"task_id": target.ID, "attachment_ids": ids,
		})
	}
	type deliveryState struct {
		attachments                                 []domain.Attachment
		messages, inbox, conversations, transferLog int
	}
	snapshot := func(taskID string) deliveryState {
		t.Helper()
		var state deliveryState
		var err error
		state.attachments, err = h.database.ListTaskAttachmentsIncludingDrafts(h.ctx, taskID)
		if err != nil {
			t.Fatal(err)
		}
		if err := auditDB.QueryRow(`SELECT
			(SELECT count(*) FROM messages WHERE task_id=?1),
			(SELECT count(*) FROM agent_inbox WHERE task_id=?1),
			(SELECT count(*) FROM conversation_items WHERE task_id=?1),
			(SELECT count(*) FROM audit_events WHERE action='attachment.transfer')`, taskID).
			Scan(&state.messages, &state.inbox, &state.conversations, &state.transferLog); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := snapshot(target.ID)
	foreignBefore := snapshot(foreign.ID)
	setMessagePermission(false)
	if denied := send(petToken, current.ID); !denied.IsError || !strings.Contains(denied.Text, "权限") {
		t.Fatalf("message_tasks denied: %+v", denied)
	}
	setMessagePermission(true)
	targetToken := h.issue(target.ID, "main", targetTurn.ID)
	if denied := send(targetToken, current.ID); denied.Status != http.StatusForbidden {
		t.Fatalf("ordinary caller used pet tool: %+v", denied)
	}
	if denied := send(oldToken, prior.ID); denied.Status != http.StatusConflict {
		t.Fatalf("inactive pet Turn used pet tool: %+v", denied)
	}
	if denied := coreMCPCallTool(t, coreURL, targetToken, "task_message", map[string]any{
		"target_task_id": foreign.ID, "attachment_ids": []string{targetDraft.ID},
	}); denied.Status != http.StatusForbidden {
		t.Fatalf("ordinary cross-project delivery: %+v", denied)
	}
	for _, test := range []struct {
		name string
		ids  []string
		want string
	}{
		{"third Task in another Project", []string{foreignFile.ID}, "attachment_not_found"},
		{"missing after valid files", []string{targetDraft.ID, current.ID, domain.NewID("attachment")}, "attachment_not_found"},
		{"file too large", []string{tooLarge.ID}, "attachment_too_large"},
		{"more than eight files", make([]string, 9), "at most 8 attachments"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if denied := send(petToken, test.ids...); !denied.IsError || !strings.HasPrefix(denied.Text, test.want) {
				t.Fatalf("want %q, got %+v", test.want, denied)
			}
		})
	}
	// Fail after the message, both types of attachment and the audit would
	// have been written, to verify their transaction rolls back together.
	if _, err := auditDB.Exec(`CREATE TRIGGER fail_pet_delivery BEFORE INSERT ON agent_inbox
		WHEN NEW.source_kind='pet_delegate_message' BEGIN SELECT RAISE(ABORT,'test rollback'); END;`); err != nil {
		t.Fatal(err)
	}
	if denied := send(petToken, targetDraft.ID, current.ID); !denied.IsError || !strings.Contains(denied.Text, "test rollback") {
		t.Fatalf("failed enqueue: %+v", denied)
	}
	if _, err := auditDB.Exec(`DROP TRIGGER fail_pet_delivery`); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(target.ID); !reflect.DeepEqual(before, after) {
		t.Fatalf("refused messages modified target state: before=%+v after=%+v", before, after)
	}
	if after := snapshot(foreign.ID); !reflect.DeepEqual(foreignBefore, after) {
		t.Fatalf("refused messages modified the foreign Task: before=%+v after=%+v", foreignBefore, after)
	}

	var receipt app.TaskMessageDelivery
	decodeMCPText(t, send(petToken, current.ID, prior.ID, targetDraft.ID), &receipt)
	if receipt.MessageID == "" || receipt.ID != "" || receipt.ScheduleFailed || len(receipt.AttachmentIDs) != 3 || receipt.AttachmentIDs[2] != targetDraft.ID {
		t.Fatalf("queued message receipt: %+v", receipt)
	}
	// Removing the original unbound attachment must leave the shared blob
	// available to the recipient. The already-bound source stays unchanged.
	if err := h.database.DeleteDraftAttachment(h.ctx, pet.ID, current.ID); err != nil {
		t.Fatal(err)
	}
	if item, err := h.database.Attachment(h.ctx, pet.ID, prior.ID); err != nil || item != prior {
		t.Fatalf("prior source changed: %+v err=%v", item, err)
	}
	bound, err := h.database.Workspace(h.ctx, target.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.EnsureScratchDir(h.ctx, bound, bound.RootPath, target.ID, "main"); err != nil {
		t.Fatal(err)
	}
	for i, source := range []domain.Attachment{current, prior} {
		id := receipt.AttachmentIDs[i]
		item, err := h.database.Attachment(h.ctx, target.ID, id)
		if err != nil || id == source.ID || item.SHA256 != source.SHA256 || item.Name != source.Name || item.MessageID != receipt.MessageID {
			t.Fatalf("target attachment=%+v err=%v", item, err)
		}
		response := agentRequest(t, h.server.URL+agentAttachmentMaterializeRoute, http.MethodPost, targetToken, materializeAttachmentInput{AttachmentID: id})
		var file app.AgentAttachmentMaterialization
		decodeResponse(t, response, &file)
		content, err := os.ReadFile(file.Path)
		digest := sha256.Sum256(content)
		if response.StatusCode != http.StatusOK || err != nil || file.Size != source.Size || file.SHA256 != source.SHA256 || hex.EncodeToString(digest[:]) != source.SHA256 {
			t.Fatalf("materializing %s: status=%d file=%+v err=%v", id, response.StatusCode, file, err)
		}
		var raw string
		if err := auditDB.QueryRow(`SELECT data_json FROM audit_events
			WHERE action='attachment.transfer' AND resource_id=? AND owner_id='pet'`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var audit map[string]any
		if err := json.Unmarshal([]byte(raw), &audit); err != nil || audit["source_task_id"] != pet.ID ||
			audit["target_task_id"] != target.ID || audit["source_attachment_id"] != source.ID ||
			audit["message_id"] != receipt.MessageID || audit["size"] != float64(source.Size) {
			t.Fatalf("transfer audit=%s err=%v", raw, err)
		}
	}
	if after := snapshot(target.ID); after.transferLog != 2 {
		t.Fatalf("want two transfer audit rows, got %d", after.transferLog)
	}

	ownerServer := httptest.NewServer(New(Config{
		Store: h.database, App: h.service, Auth: auth.NewService(h.database, "setup-test", time.Hour),
	}).Handler())
	defer ownerServer.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	registerOwner(t, client, ownerServer.URL)
	targetURL := ownerServer.URL + "/api/v1/tasks/" + target.ID
	response, err := client.Get(targetURL + "/conversation")
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Conversation struct {
			Items []struct {
				TaskID      string `json:"task_id"`
				RouteKind   string `json:"route_kind"`
				FromAgentID string `json:"from_agent_id"`
				Payload     struct{ Attachments []domain.Attachment }
			}
		}
	}
	decodeResponse(t, response, &page)
	var visibleIDs []string
	for _, row := range page.Conversation.Items {
		if row.RouteKind == "pet_delegate_message" && row.TaskID == target.ID && row.FromAgentID == "pet" {
			for _, item := range row.Payload.Attachments {
				visibleIDs = append(visibleIDs, item.ID)
			}
		}
	}
	if response.StatusCode != http.StatusOK || !reflect.DeepEqual(visibleIDs, receipt.AttachmentIDs) {
		t.Fatalf("Web conversation status=%d visible IDs=%v sent IDs=%v", response.StatusCode, visibleIDs, receipt.AttachmentIDs)
	}
	response, err = client.Get(targetURL + "/attachments/" + visibleIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, response.Body)
	if response.StatusCode != http.StatusOK || err != nil || size != current.Size || hex.EncodeToString(hash.Sum(nil)) != current.SHA256 {
		t.Fatalf("Web download status=%d size=%d err=%v", response.StatusCode, size, err)
	}
}
