package channel

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
)

// A group card approval is decided with the Task's state and the group's
// binding as they are when the approval is written. Each case checks the
// request on file, whether a continuation Turn exists and, when it does,
// which binding it continues on.
func TestTaskPermissionCardApprovalIsDecidedWithTheBindingItWrites(t *testing.T) {
	type outcome struct {
		err    error
		status string
	}
	type setup struct {
		f        *permissionCardFixture
		executor permissionCardBlockingExecutor
		route    domain.ChannelTaskRoute
		request  domain.TaskPermissionRequest
		actionID string
	}
	start := func(t *testing.T) *setup {
		t.Helper()
		executor := permissionCardBlockingExecutor{started: make(chan struct{})}
		f := newPermissionCardFixture(t, executor)
		route, err := f.database.ActivateOwnerChannelTaskRoute(f.ctx, f.instance.ID, f.conversation.ID, f.task.ID, f.now)
		if err != nil {
			t.Fatal(err)
		}
		applicant := f.groupReceipt(t, "applicant", route)
		if err := f.database.FinishChannelInbox(f.ctx, applicant.ID, applicant.LeaseID, "processed", f.conversation.ID, "", "delivered_to_task", f.now); err != nil {
			t.Fatal(err)
		}
		request, err := f.appService.CreateTaskPermissionRequest(f.ctx, app.TaskPermissionRequestInput{
			TaskID: f.task.ID, ChannelInstanceID: f.instance.ID, ChannelConversationID: f.conversation.ID,
			InboundReceiptID: applicant.ID, ApplicantIdentityLinkID: "member-1", ApplicantName: "申请人",
			Action: "push release", Reason: "联调", Risk: "medium",
		})
		if err != nil {
			t.Fatal(err)
		}
		actionID, err := f.service.SendTaskPermissionRequestCard(f.ctx, f.instance.ID, f.conversation.ID, request)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.appService.SetTaskPermissionRequestChannelAction(f.ctx, request.ID, actionID); err != nil {
			t.Fatal(err)
		}
		if err := f.database.BindChannelActionProviderMessage(f.ctx, actionID, f.instance.ID, f.conversation.ID, "card"); err != nil {
			t.Fatal(err)
		}
		if current, err := f.database.TaskPermissionRequest(f.ctx, request.ID); err != nil || current.Status != "pending" {
			t.Fatalf("request before the decision=%#v err=%v", current, err)
		}
		return &setup{f: f, executor: executor, route: route, request: request, actionID: actionID}
	}
	// beforeTheWrite runs change once, on the first clock read after the card
	// click was claimed: the read that stamps the approval, right before the
	// store transaction that writes it.
	beforeTheWrite := func(s *setup, change func()) *bool {
		fired := false
		s.f.service.now = func() time.Time {
			if !fired {
				if action, err := s.f.database.ChannelPendingAction(s.f.ctx, s.actionID); err == nil && action.Status == "executing" {
					fired = true
					change()
				}
			}
			return s.f.now
		}
		return &fired
	}
	click := func(t *testing.T, s *setup, receiptID, decision string) outcome {
		t.Helper()
		err := s.f.service.processCardAction(s.f.ctx, s.f.processingReceipt(t, receiptID), s.f.instance, domain.ChannelInboundEnvelope{
			ExternalChatID: s.f.conversation.ExternalChatID, ExternalSenderID: s.f.identity.ExternalUserID,
			CardAction: map[string]any{"action_id": s.actionID, "provider_message_id": "card", "decision": decision},
		})
		current, lookupErr := s.f.database.TaskPermissionRequest(s.f.ctx, s.request.ID)
		if lookupErr != nil {
			t.Fatal(lookupErr)
		}
		return outcome{err: err, status: current.Status}
	}
	noContinuation := func(t *testing.T, s *setup) {
		t.Helper()
		if turn, err := s.f.database.LatestTurnForAgent(s.f.ctx, s.f.task.ID, "main"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("a continuation exists: turn=%s status=%s err=%v", turn.ID, turn.Status, err)
		}
		select {
		case <-s.executor.started:
			t.Fatal("a continuation reached the executor")
		default:
		}
	}
	// anyItems counts conversation items of any kind mentioning text: an
	// approval result is a message, a rejection on an active Task a wake-up.
	anyItems := func(t *testing.T, s *setup, text string) int {
		t.Helper()
		page, err := s.f.database.ConversationPage(s.f.ctx, s.f.task.ID, 0, 0, 200, nil)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, item := range page.Items {
			if strings.Contains(item.Summary, text) {
				count++
			}
		}
		return count
	}
	refusedAndPending := func(t *testing.T, s *setup, got outcome, want string) {
		t.Helper()
		if got.err == nil || !strings.Contains(got.err.Error(), want) || got.status != "pending" {
			t.Fatalf("approval err=%v status=%s, want a refusal (%s) that leaves the request pending", got.err, got.status, want)
		}
		if count := anyItems(t, s, "owner 已批准"); count != 0 {
			t.Fatalf("a refused approval wrote %d result messages", count)
		}
		noContinuation(t, s)
		// It can still be rejected, which clears the way for a new request.
		// The rejection's result message wakes the Task; no approval does.
		if got := click(t, s, "reject", "cancel"); got.err != nil || got.status != "rejected" {
			t.Fatalf("rejection after the refusal err=%v status=%s", got.err, got.status)
		}
		if approved, rejected := anyItems(t, s, "owner 已批准"), anyItems(t, s, "owner 已拒绝"); approved != 0 || rejected != 1 {
			t.Fatalf("result messages after the rejection: approved=%d rejected=%d", approved, rejected)
		}
	}

	t.Run("task read fails", func(t *testing.T) {
		s := start(t)
		raw, err := sql.Open("sqlite", s.f.path)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		if _, err := raw.Exec(`ALTER TABLE tasks RENAME TO tasks_unreadable`); err != nil {
			t.Fatal(err)
		}
		got := click(t, s, "approve", "confirm")
		if _, err := raw.Exec(`ALTER TABLE tasks_unreadable RENAME TO tasks`); err != nil {
			t.Fatal(err)
		}
		if got.err == nil || got.status != "pending" {
			t.Fatalf("approval while the Task cannot be read: err=%v status=%s, want an error and the request pending", got.err, got.status)
		}
		if count := anyItems(t, s, "owner 已批准"); count != 0 {
			t.Fatalf("an approval that could not read the Task wrote %d result messages", count)
		}
		noContinuation(t, s)
		// Once the Task reads again, the same card approves and continues.
		if got := click(t, s, "approve-again", "confirm"); got.err != nil || got.status != "approved" {
			t.Fatalf("approval after the Task reads again err=%v status=%s", got.err, got.status)
		}
		select {
		case <-s.executor.started:
		case <-time.After(5 * time.Second):
			t.Fatal("the approval's continuation did not start")
		}
	})

	t.Run("group bound again before the write", func(t *testing.T) {
		s := start(t)
		var rebound domain.ChannelTaskRoute
		fired := beforeTheWrite(s, func() {
			if err := s.f.database.ExitOwnerChannelTaskRoute(s.f.ctx, s.route.ID, s.f.task.ID, s.f.now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			var err error
			if rebound, err = s.f.database.ActivateOwnerChannelTaskRoute(s.f.ctx, s.f.instance.ID, s.f.conversation.ID, s.f.task.ID, s.f.now.Add(2*time.Second)); err != nil {
				t.Fatal(err)
			}
		})
		got := click(t, s, "approve", "confirm")
		if !*fired {
			t.Fatal("the binding was not changed before the write")
		}
		if active, err := s.f.database.ActiveChannelTaskRoute(s.f.ctx, s.f.conversation.ID); err != nil || active.ID != rebound.ID || rebound.ID == s.route.ID {
			t.Fatalf("binding after the change=%#v err=%v", active, err)
		}
		refusedAndPending(t, s, got, "无法确认这条权限申请属于该群的当前绑定")
	})

	t.Run("group taken over before the write", func(t *testing.T) {
		s := start(t)
		other := s.f.task
		other.ID, other.Title = "task-card-other", "Other"
		if err := s.f.database.CreateTask(s.f.ctx, other); err != nil {
			t.Fatal(err)
		}
		fired := beforeTheWrite(s, func() {
			if err := s.f.database.ExitOwnerChannelTaskRoute(s.f.ctx, s.route.ID, s.f.task.ID, s.f.now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.f.database.ActivateOwnerChannelTaskRoute(s.f.ctx, s.f.instance.ID, s.f.conversation.ID, other.ID, s.f.now.Add(2*time.Second)); err != nil {
				t.Fatal(err)
			}
		})
		got := click(t, s, "approve", "confirm")
		if !*fired {
			t.Fatal("the binding was not changed before the write")
		}
		refusedAndPending(t, s, got, "这个群已不再绑定该任务")
		if turn, err := s.f.database.LatestTurnForAgent(s.f.ctx, other.ID, "main"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("the new holder got a continuation: turn=%s err=%v", turn.ID, err)
		}
	})

	t.Run("binding unchanged", func(t *testing.T) {
		s := start(t)
		got := click(t, s, "approve", "confirm")
		if got.err != nil || got.status != "approved" {
			t.Fatalf("approval err=%v status=%s", got.err, got.status)
		}
		select {
		case <-s.executor.started:
		case <-time.After(5 * time.Second):
			t.Fatal("the approval's continuation did not start")
		}
		turn, err := s.f.database.LatestTurnForAgent(s.f.ctx, s.f.task.ID, "main")
		if err != nil {
			t.Fatal(err)
		}
		channelCtx, err := s.f.database.ChannelContextForReceipt(s.f.ctx, s.f.task.ID, turn.ID, "approve")
		if err != nil {
			t.Fatal(err)
		}
		route, _ := channelCtx["route"].(map[string]any)
		if route["route_id"] != s.route.ID || route["target_task_id"] != s.f.task.ID {
			t.Fatalf("the continuation's binding=%v, want the checked route %s", route, s.route.ID)
		}
	})

	t.Run("terminal Task", func(t *testing.T) {
		s := start(t)
		at := time.Now().UTC().Format(time.RFC3339Nano)
		if err := s.f.database.UpdateTaskStatus(s.f.ctx, s.f.task.ID, domain.TaskActive, domain.TaskCompleted, at, at); err != nil {
			t.Fatal(err)
		}
		// Not continued, so the binding is not consulted: the decision is
		// recorded even with the group unbound.
		if err := s.f.database.ExitOwnerChannelTaskRoute(s.f.ctx, s.route.ID, s.f.task.ID, s.f.now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		got := click(t, s, "approve", "confirm")
		if got.err != nil || got.status != "approved" {
			t.Fatalf("terminal approval err=%v status=%s", got.err, got.status)
		}
		if count := s.f.resultCount(t, "owner 已批准"); count != 1 {
			t.Fatalf("terminal approval result messages=%d, want 1", count)
		}
		noContinuation(t, s)
		if task, err := s.f.database.Task(s.f.ctx, s.f.task.ID); err != nil || task.Status != domain.TaskCompleted {
			t.Fatalf("terminal Task after the approval=%s err=%v", task.Status, err)
		}
	})
}
