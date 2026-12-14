package channel

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// finishedMixedFixture is a normal Task bound to the Owner private chat and
// groups A and B. The private chat had its own Task (assistant mode) before
// the binding. The terminal cleanup loop is not running: each test decides
// when cleanup happens.
type finishedMixedFixture struct {
	t        *testing.T
	service  *Service
	instance domain.ChannelInstance
	claims   RuntimeClaims
	dm       domain.ChannelConversation
	dmHostID string
	groupA   domain.ChannelConversation
	groupB   domain.ChannelConversation
	project  domain.Project
	work     domain.Task
}

func newFinishedMixedFixture(t *testing.T, groups bool) *finishedMixedFixture {
	t.Helper()
	ctx := context.Background()
	service, instance, claims := mediaTestService(t)
	f := &finishedMixedFixture{t: t, service: service, instance: instance, claims: claims}
	seed := f.privateChat("seed", "你好")
	stored, err := service.store.ChannelInboxReceipt(ctx, instance.ID, seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if f.dm, err = service.store.ChannelConversation(ctx, stored.ConversationID); err != nil || f.dm.HostTaskID == "" {
		t.Fatalf("private chat has no Task of its own: %+v err=%v", f.dm, err)
	}
	f.dmHostID = f.dm.HostTaskID
	now := time.Now().UTC()
	f.project = domain.Project{ID: "mixed-project", Name: "Mixed", ProjectType: "folder", DefaultWorkspaceID: "mixed-workspace", KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now}
	if err := service.store.CreateProject(ctx, f.project); err != nil {
		t.Fatal(err)
	}
	workspace := domain.Workspace{ID: "mixed-workspace", ProjectID: f.project.ID, Name: "Mixed", Locality: "local", Transport: "native", RootPath: t.TempDir(), Health: "ready", CreatedAt: now, UpdatedAt: now, AgentAPIMode: "global", AgentAPIStatus: "unknown"}
	if err := service.store.CreateWorkspace(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	f.work = f.newTask("混合绑定的工作")
	f.bind(f.work.ID, f.dm.ID)
	if groups {
		f.groupA = startFeishuMentionHost(t, service, instance, claims, "oc_mixed_a", now)
		f.groupB = startFeishuMentionHost(t, service, instance, claims, "oc_mixed_b", now)
		f.bind(f.work.ID, f.groupA.ID)
		f.bind(f.work.ID, f.groupB.ID)
	}
	return f
}

func (f *finishedMixedFixture) newTask(title string) domain.Task {
	f.t.Helper()
	ctx := context.Background()
	task, err := f.service.application.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: f.project.ID, WorkspaceID: f.project.DefaultWorkspaceID, Title: title, Request: title,
		Isolation: "inplace", Backend: "stub", ModelID: "model-stub", CollaborationMode: "single",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return task
}

func (f *finishedMixedFixture) bind(taskID, conversationID string) {
	f.t.Helper()
	if _, err := f.service.store.ActivateOwnerChannelTaskRoute(context.Background(), f.instance.ID, conversationID, taskID, time.Now().UTC()); err != nil {
		f.t.Fatalf("bind %s to %s: %v", conversationID, taskID, err)
	}
}

func (f *finishedMixedFixture) privateChat(id, content string) domain.ChannelInboxReceipt {
	f.t.Helper()
	envelope := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, InstanceID: f.instance.ID, EventType: "message", OccurredAt: time.Now().UTC(),
		ChatType: "p2p", ExternalChatID: "owner-chat", ExternalSenderID: "owner-open",
		ExternalEventID: "dm-" + id, ExternalMessageID: "om_dm_" + id, Content: content,
	}
	receipt, _, err := f.service.ReceiveInbound(context.Background(), f.claims, envelope)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.service.processInboundBatch(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	return receipt
}

func (f *finishedMixedFixture) groupMention(chat, id, content string) domain.ChannelInboxReceipt {
	f.t.Helper()
	envelope := domain.ChannelInboundEnvelope{
		SchemaVersion: 1, InstanceID: f.instance.ID, EventType: "message", ChatType: "group",
		ExternalChatID: chat, ExternalSenderID: "ou_human", ExternalEventID: "group-" + id,
		ExternalMessageID: "om_group_" + id, Content: content, MentionedBot: true,
		SenderType: "user", OccurredAt: time.Now().UTC(), ThreadID: "omt_" + id,
	}
	receipt, _, err := f.service.ReceiveInbound(context.Background(), f.claims, envelope)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.service.processInboundBatch(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	return receipt
}

func (f *finishedMixedFixture) complete() {
	f.t.Helper()
	if err := f.service.application.CompleteTask(context.Background(), f.work.ID); err != nil {
		f.t.Fatal(err)
	}
}

func (f *finishedMixedFixture) cleanup() {
	f.t.Helper()
	if err := f.service.reconcileTerminalTaskRoutes(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

// receivedBy names every Task holding the message once per copy.
func (f *finishedMixedFixture) receivedBy(content string, taskIDs ...string) map[string]int {
	f.t.Helper()
	got := map[string]int{}
	for _, taskID := range taskIDs {
		messages, err := f.service.store.ListMessages(context.Background(), taskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			f.t.Fatal(err)
		}
		for _, message := range messages {
			if message.Content == content {
				got[taskID]++
			}
		}
	}
	return got
}

func (f *finishedMixedFixture) routeOf(conversationID string) string {
	f.t.Helper()
	route, err := f.service.store.ActiveChannelTaskRoute(context.Background(), conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return route.TargetTaskID
}

// expectBackInPrivateChatTask checks that a private chat message after the
// work Task completed went to the private chat's own Task, once, in
// assistant mode, and that the completed Task was left as it was.
func (f *finishedMixedFixture) expectBackInPrivateChatTask(receipt domain.ChannelInboxReceipt, content string, turns int) {
	f.t.Helper()
	ctx := context.Background()
	continuationID := store.ChannelContinuationTaskID(f.work.ID, receipt.ID)
	got := f.receivedBy(content, f.dmHostID, f.work.ID, continuationID)
	stored, err := f.service.store.ChannelInboxReceipt(ctx, f.instance.ID, receipt.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	host, err := f.service.store.Task(ctx, f.dmHostID)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Logf("evidence %q -> received by %v; receipt %s/%s; private chat bound to %q; private chat Task %s (project %s)",
		content, got, stored.State, stored.Outcome, f.routeOf(f.dm.ID), host.ID, host.ProjectID)
	if len(got) != 1 || got[f.dmHostID] != 1 || stored.State != "processed" || stored.AHAMessageID == "" {
		f.t.Errorf("%q did not reach the private chat's own Task %s once: %v (receipt %s/%s)", content, f.dmHostID, got, stored.State, stored.Outcome)
	}
	if host.ProjectID != f.instance.HostProjectID || f.routeOf(f.dm.ID) != "" {
		f.t.Errorf("private chat is not in assistant mode: Task project %s, bound to %q", host.ProjectID, f.routeOf(f.dm.ID))
	}
	if _, err := f.service.store.Task(ctx, continuationID); !errors.Is(err, sql.ErrNoRows) {
		f.t.Errorf("a continuation of the completed Task was created for the private chat: err=%v", err)
	}
	f.expectWorkUntouched(turns)
}

func (f *finishedMixedFixture) expectWorkUntouched(turns int) {
	f.t.Helper()
	ctx := context.Background()
	work, err := f.service.store.Task(ctx, f.work.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	listed, err := f.service.store.ListTurns(ctx, f.work.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if work.Status != domain.TaskCompleted || len(listed) != turns {
		f.t.Errorf("completed Task changed: status=%s turns=%d, want completed and %d", work.Status, len(listed), turns)
	}
}

func (f *finishedMixedFixture) turns(taskID string) int {
	f.t.Helper()
	listed, err := f.service.store.ListTurns(context.Background(), taskID)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(listed)
}

// The Owner decided that once a normal Task bound to the private chat and to
// groups is completed, a new private chat message goes back to the private
// chat's own Task (assistant mode), the one it had before the binding. That
// is where it went after terminal cleanup; it now goes there whether the
// message arrives before cleanup, after it, or while cleanup runs. The
// completed Task is not resumed and no continuation of it is made for the
// private chat. Groups A and B still continue on their own, each in its own
// continuation holding only its own group.
func TestPrivateChatGoesBackToItsOwnTaskAfterAMixedTaskCompletes(t *testing.T) {
	t.Parallel() // every case has its own database and channel service
	for _, when := range []string{"before cleanup", "after cleanup", "cleanup in between", "cleanup right after", "groups continued first"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			f := newFinishedMixedFixture(t, true)
			turns := f.turns(f.work.ID)
			f.complete()
			switch when {
			case "after cleanup":
				f.cleanup()
			case "cleanup in between":
				f.service.beforeFinishedPrivateChatRelease = func() {
					f.service.beforeFinishedPrivateChatRelease = nil
					f.cleanup()
				}
			case "groups continued first":
				// Both groups have left the completed Task already; only the
				// private chat is still bound to it.
				for _, chat := range []string{"oc_mixed_a", "oc_mixed_b"} {
					mention := f.groupMention(chat, chat+"-first", chat+"：先续接")
					continued := store.ChannelContinuationTaskID(f.work.ID, mention.ID)
					if got := f.receivedBy(chat+"：先续接", continued, f.work.ID); len(got) != 1 || got[continued] != 1 {
						t.Fatalf("%s did not continue first: %v", chat, got)
					}
				}
				if f.routeOf(f.dm.ID) != f.work.ID {
					t.Fatalf("private chat is not still bound to the completed Task: %q", f.routeOf(f.dm.ID))
				}
			}
			receipt := f.privateChat("after-1", "私聊：完成后的新问题")
			f.expectBackInPrivateChatTask(receipt, "私聊：完成后的新问题", turns)
			if when == "cleanup right after" {
				f.cleanup()
				second := f.privateChat("after-2", "私聊：再问一句")
				f.expectBackInPrivateChatTask(second, "私聊：再问一句", turns)
				f.expectBackInPrivateChatTask(receipt, "私聊：完成后的新问题", turns)
			}

			if when == "groups continued first" {
				return
			}
			// The groups continue on their own, before or after cleanup.
			beforeA := f.routeOf(f.groupB.ID)
			mentionA := f.groupMention("oc_mixed_a", "a-after", "A：完成后继续")
			continuationA := store.ChannelContinuationTaskID(f.work.ID, mentionA.ID)
			if f.routeOf(f.groupA.ID) != continuationA || f.routeOf(f.groupB.ID) != beforeA {
				t.Errorf("group A did not continue on its own: A bound to %q (want %s), B bound to %q (was %q)",
					f.routeOf(f.groupA.ID), continuationA, f.routeOf(f.groupB.ID), beforeA)
			}
			mentionB := f.groupMention("oc_mixed_b", "b-after", "B：完成后继续")
			continuationB := store.ChannelContinuationTaskID(f.work.ID, mentionB.ID)
			if f.routeOf(f.groupB.ID) != continuationB || f.routeOf(f.groupA.ID) != continuationA {
				t.Errorf("group B did not continue on its own: B bound to %q (want %s), A bound to %q", f.routeOf(f.groupB.ID), continuationB, f.routeOf(f.groupA.ID))
			}
			gotA := f.receivedBy("A：完成后继续", continuationA, continuationB, f.dmHostID, f.work.ID)
			gotB := f.receivedBy("B：完成后继续", continuationA, continuationB, f.dmHostID, f.work.ID)
			t.Logf("evidence group A -> %v, group B -> %v", gotA, gotB)
			if len(gotA) != 1 || gotA[continuationA] != 1 || len(gotB) != 1 || gotB[continuationB] != 1 {
				t.Errorf("each group's message did not reach only its own continuation: A=%v B=%v", gotA, gotB)
			}
			f.expectWorkUntouched(turns)
		})
	}
}

// What is not "a new private chat message after a mixed Task completed"
// keeps its existing route.
func TestPrivateChatRoutingThatIsNotAfterAMixedTaskCompleted(t *testing.T) {
	t.Parallel() // every case has its own database and channel service
	t.Run("waiting for the Owner", func(t *testing.T) {
		t.Parallel()
		f := newFinishedMixedFixture(t, true)
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if err := f.service.store.UpdateTaskStatus(context.Background(), f.work.ID, domain.TaskActive, domain.TaskWaitingUser, now, ""); err != nil {
			t.Fatal(err)
		}
		receipt := f.privateChat("waiting", "私聊：还在进行中")
		got := f.receivedBy("私聊：还在进行中", f.dmHostID, f.work.ID)
		t.Logf("evidence waiting_user -> %v, private chat bound to %q", got, f.routeOf(f.dm.ID))
		if len(got) != 1 || got[f.work.ID] != 1 || f.routeOf(f.dm.ID) != f.work.ID {
			t.Fatalf("a Task waiting for the Owner lost the private chat message %s: %v", receipt.ID, got)
		}
	})
	t.Run("Owner binds the private chat again after completion", func(t *testing.T) {
		t.Parallel()
		f := newFinishedMixedFixture(t, true)
		next := f.newTask("完成后新绑定的任务")
		turns := f.turns(f.work.ID)
		f.complete()
		f.bind(next.ID, f.dm.ID)
		f.privateChat("rebound", "私聊：交给新任务")
		f.cleanup()
		got := f.receivedBy("私聊：交给新任务", f.dmHostID, f.work.ID, next.ID)
		t.Logf("evidence rebound -> %v, private chat bound to %q", got, f.routeOf(f.dm.ID))
		if len(got) != 1 || got[next.ID] != 1 || f.routeOf(f.dm.ID) != next.ID {
			t.Fatalf("the Owner's new binding was not kept: %v, bound to %q", got, f.routeOf(f.dm.ID))
		}
		f.expectWorkUntouched(turns)
	})
	t.Run("Owner binds the private chat again while it is being released", func(t *testing.T) {
		t.Parallel()
		f := newFinishedMixedFixture(t, true)
		next := f.newTask("释放时新绑定的任务")
		turns := f.turns(f.work.ID)
		f.complete()
		f.service.beforeFinishedPrivateChatRelease = func() {
			f.service.beforeFinishedPrivateChatRelease = nil
			f.bind(next.ID, f.dm.ID)
		}
		f.privateChat("rebound-gap", "私聊：释放时改绑")
		f.cleanup()
		got := f.receivedBy("私聊：释放时改绑", f.dmHostID, f.work.ID, next.ID)
		t.Logf("evidence rebound in the gap -> %v, private chat bound to %q", got, f.routeOf(f.dm.ID))
		if len(got) != 1 || got[next.ID] != 1 || f.routeOf(f.dm.ID) != next.ID {
			t.Fatalf("a late release overrode the Owner's new binding: %v, bound to %q", got, f.routeOf(f.dm.ID))
		}
		f.expectWorkUntouched(turns)
	})
	t.Run("a group the Owner unbound before completion", func(t *testing.T) {
		t.Parallel()
		// The Task no longer held a group when it finished: private chat alone.
		f := newFinishedMixedFixture(t, true)
		for _, group := range []domain.ChannelConversation{f.groupA, f.groupB} {
			route, err := f.service.store.ActiveChannelTaskRoute(context.Background(), group.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.service.store.ExitOwnerChannelTaskRoute(context.Background(), route.ID, f.work.ID, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}
		f.complete()
		receipt := f.privateChat("unbound-groups", "私聊：群先解绑再完成")
		continuationID := store.ChannelContinuationTaskID(f.work.ID, receipt.ID)
		got := f.receivedBy("私聊：群先解绑再完成", f.dmHostID, f.work.ID, continuationID)
		t.Logf("evidence groups unbound before completion -> %v", got)
		if len(got) != 1 || got[continuationID] != 1 {
			t.Fatalf("a Task that held only the private chat at completion changed its route: %v", got)
		}
	})
	t.Run("the private chat's own Task is finished too", func(t *testing.T) {
		t.Parallel()
		// No usable private chat Task: the rule after cleanup applies, which
		// continues that private chat Task, never the completed work.
		f := newFinishedMixedFixture(t, true)
		ctx := context.Background()
		host, err := f.service.store.Task(ctx, f.dmHostID)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if err := f.service.store.UpdateTaskStatus(ctx, host.ID, host.Status, domain.TaskCompleted, now, now); err != nil {
			t.Fatal(err)
		}
		turns := f.turns(f.work.ID)
		f.complete()
		receipt := f.privateChat("host-finished", "私聊：原私聊任务也结束了")
		hostContinuation := store.ChannelContinuationTaskID(f.dmHostID, receipt.ID)
		workContinuation := store.ChannelContinuationTaskID(f.work.ID, receipt.ID)
		got := f.receivedBy("私聊：原私聊任务也结束了", f.dmHostID, f.work.ID, hostContinuation, workContinuation)
		t.Logf("evidence private chat Task finished -> %v (continuation of the private chat Task %s)", got, hostContinuation)
		if len(got) != 1 || got[hostContinuation] != 1 {
			t.Fatalf("without a usable private chat Task the message did not follow the rule after cleanup: %v", got)
		}
		f.expectWorkUntouched(turns)
	})
	for _, when := range []string{"before cleanup", "after cleanup"} {
		t.Run("cleanup moves the private chat's own Task, "+when, func(t *testing.T) {
			t.Parallel()
			// The private chat was bound to a private-chat Task of the channel
			// before the work Task. The rule after cleanup moves the private
			// chat back to that Task; before cleanup the message must reach
			// the same one.
			f := newFinishedMixedFixture(t, true)
			ctx := context.Background()
			earlier, err := f.service.application.CreateTask(ctx, app.CreateTaskInput{
				ProjectID: f.instance.HostProjectID, WorkspaceID: f.instance.HostWorkspaceID, Title: "私聊里早先绑定的任务",
				Request: "私聊里早先绑定的任务", Isolation: "inplace", Backend: "stub", ModelID: "model-stub",
				CollaborationMode: "single", AllowSystemProject: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			f.bind(earlier.ID, f.dm.ID)
			f.bind(f.work.ID, f.dm.ID)
			f.complete()
			if when == "after cleanup" {
				f.cleanup()
			}
			f.privateChat("moved-host", "私聊：回到早先的任务")
			conversation, err := f.service.store.ChannelConversation(ctx, f.dm.ID)
			if err != nil {
				t.Fatal(err)
			}
			got := f.receivedBy("私聊：回到早先的任务", f.dmHostID, earlier.ID, f.work.ID)
			t.Logf("evidence private chat Task moved by cleanup (%s) -> %v, private chat Task now %s", when, got, conversation.HostTaskID)
			if len(got) != 1 || got[earlier.ID] != 1 || conversation.HostTaskID != earlier.ID || f.routeOf(f.dm.ID) != "" {
				t.Fatalf("the message did not reach the Task cleanup moved the private chat to (%s): %v, host %s", earlier.ID, got, conversation.HostTaskID)
			}
		})
	}
	t.Run("a Task bound to the private chat alone", func(t *testing.T) {
		t.Parallel()
		// Not part of the decision: before cleanup it still continues.
		f := newFinishedMixedFixture(t, false)
		f.complete()
		receipt := f.privateChat("alone", "私聊：单独绑定完成后")
		continuationID := store.ChannelContinuationTaskID(f.work.ID, receipt.ID)
		got := f.receivedBy("私聊：单独绑定完成后", f.dmHostID, f.work.ID, continuationID)
		t.Logf("evidence private chat alone -> %v", got)
		if len(got) != 1 || got[continuationID] != 1 {
			t.Fatalf("private-chat-only Task changed its route: %v", got)
		}
	})
}
