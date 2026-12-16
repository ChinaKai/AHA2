package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/backend"
	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestPetTaskMemoryUpdatePreservesMissionAndOwnerGoal(t *testing.T) {
	f := newPetTaskFixture(t)
	task := f.createPetDraft(t, petTaskIntro)
	if _, err := f.service.StartTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	ownerGoal := "替主人跟踪发布节奏。"
	for _, goal := range []string{petTaskMissionGoal, ownerGoal} {
		if goal == ownerGoal {
			if err := f.database.UpdateTaskGoal(f.ctx, task.ID, goal, timeString(time.Now().UTC())); err != nil {
				t.Fatal(err)
			}
		}
		f.service.executor = workspaceLoginTestExecutor(func(ctx context.Context, request ExecutionRequest) (ExecutionResult, error) {
			claims := agentapi.Claims{TaskID: task.ID, AgentID: "main", TurnID: request.Turn.ID}
			obsolete, status := "已结束的单次任务", "正在更新状态"
			memory, err := f.service.UpdateAgentMemory(ctx, claims, MemoryUpdate{
				CurrentGoal: &obsolete, GoalChangeType: "revise", GoalReason: "临时工作", Status: &status,
			})
			if err != nil {
				return ExecutionResult{}, err
			}
			if memory.CurrentGoal != goal || memory.Status != status {
				return ExecutionResult{}, errors.New("memory update overwrote the pet mission or dropped the state")
			}
			return ExecutionResult{Reply: "状态已更新"}, nil
		})
		turn, err := f.service.SubmitMessage(f.ctx, task.ID, "记录当前状态")
		if err != nil {
			t.Fatal(err)
		}
		waitForTurn(t, f.database, turn.ID, domain.TurnSucceeded)
		waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
		if stored := f.petTask(t); stored.CurrentGoal != goal {
			t.Fatalf("task goal = %q, want %q", stored.CurrentGoal, goal)
		}
	}
}

func TestImageFollowupUsesImmediatelyPrecedingResult(t *testing.T) {
	f, project, workspace, _ := petGitFixture(t)
	f.service.executor = workspaceLoginTestExecutor(func(_ context.Context, request ExecutionRequest) (ExecutionResult, error) {
		switch request.Turn.Sequence {
		case 1:
			return ExecutionResult{Reply: "older-result-marker"}, nil
		case 2:
			return ExecutionResult{Reply: "adjacent-result-marker " + strings.Repeat("x", 650) + "oversize-tail-marker"}, nil
		default:
			return ExecutionResult{Reply: "image checked"}, nil
		}
	})
	task, err := f.service.CreateTask(f.ctx, CreateTaskInput{
		ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Follow-up",
		Request: "old task goal", ModelID: f.model.ID, Isolation: "inplace",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range []string{"第一轮", "第二轮"} {
		turn, err := f.service.SubmitMessage(f.ctx, task.ID, message)
		if err != nil {
			t.Fatal(err)
		}
		waitForTurn(t, f.database, turn.ID, domain.TurnSucceeded)
		waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
	}
	image, err := f.database.CreateAttachment(f.ctx, task.ID, "followup.png", "image/png", []byte("test image bytes"), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	turn, err := f.service.SubmitAgentMessageWithAttachments(f.ctx, task.ID, "main", "", []string{image.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, f.database, turn.ID, domain.TurnSucceeded)
	turn, err = f.database.Turn(f.ctx, turn.ID)
	if err != nil || !strings.Contains(turn.PromptSnapshot, "紧邻上一轮结果锚点") ||
		!strings.Contains(turn.Instruction, "adjacent-result-marker") || !strings.Contains(turn.Instruction, "先确认") ||
		strings.Contains(turn.Instruction, "older-result-marker") || strings.Contains(turn.Instruction, "oversize-tail-marker") {
		t.Fatalf("unexpected image follow-up instruction %q, err=%v", turn.Instruction, err)
	}
	if anchor := imageFollowupAnchor(turn, domain.Turn{Status: domain.TurnInterrupted, Result: "old"}, []domain.AgentInboxItem{
		{SourceKind: "owner_message", Payload: map[string]any{"attachments": []string{image.ID}}},
	}, domain.LanguageSimplified); anchor != "" {
		t.Fatalf("interrupted preceding Turn supplied an anchor: %q", anchor)
	}
}

func TestNoReplyAfterChannelCloseout(t *testing.T) {
	for _, result := range []string{"end", "reply", "no_action", "runtime_error"} {
		t.Run(result, func(t *testing.T) {
			f := newPetTaskFixture(t)
			task := f.createPetDraft(t, petTaskMissionGoal)
			if _, err := f.service.StartTask(f.ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			const receipt = "fixture-channel-receipt"
			f.service.executor = workspaceLoginTestExecutor(func(ctx context.Context, request ExecutionRequest) (ExecutionResult, error) {
				claims := agentapi.Claims{TaskID: task.ID, AgentID: "main", TurnID: request.Turn.ID}
				switch result {
				case "end", "runtime_error":
					if err := f.service.SetAgentChannelReplyDecision(ctx, claims, "end", receipt, "主人要求保持静默"); err != nil {
						return ExecutionResult{}, err
					}
				case "reply":
					// This is the durable status card written by EnqueueAgentChannelReply.
					_, err := f.database.AddConversationItem(ctx, domain.ConversationItem{
						ID: domain.NewID("conversation"), TaskID: task.ID, TurnID: request.Turn.ID,
						AgentID: "aha", StreamAgentID: "main", Category: "update", Kind: "agent_channel_route", CreatedAt: time.Now().UTC(),
						Payload: map[string]any{"status_card": true, "message_status": "replied", "delivery_id": "fixture-delivery", "inbound_receipt_id": receipt},
					})
					if err != nil {
						return ExecutionResult{}, err
					}
				}
				if result == "runtime_error" {
					return ExecutionResult{}, errors.New("stream failed")
				}
				return ExecutionResult{ProviderSessionID: "codex-fixture-session"}, backend.ErrNoAgentMessage
			})
			now := time.Now().UTC()
			round, _, _, err := f.database.EnqueueOwnerMessage(f.ctx, domain.Message{
				ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Sender: "owner", Content: "处理消息", CreatedAt: now,
			}, "main", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.database.EnqueueAgentRoute(f.ctx, domain.AgentInboxItem{
				ID: domain.NewID("inbox"), TaskID: task.ID, RoundID: round.ID,
				TargetAgentID: "main", SourceAgentID: "owner", SourceKind: "owner_message", Content: "处理渠道消息",
				Payload: map[string]any{"channel_receipt_id": receipt, "channel_context": map[string]any{
					"endpoint": domain.ChannelEndpointAssistantDM, "route": map[string]any{"mode": "task_route"},
				}},
				Status: "pending", CreatedAt: now,
			})
			if err != nil {
				t.Fatal(err)
			}
			turn, _, err := f.service.scheduleAgent(f.ctx, task.ID, "main")
			if err != nil {
				t.Fatal(err)
			}
			want := domain.TurnSucceeded
			if result == "no_action" || result == "runtime_error" {
				want = domain.TurnFailed
			}
			waitForTurn(t, f.database, turn.ID, want)
			turn, err = f.database.Turn(f.ctx, turn.ID)
			if err != nil {
				t.Fatal(err)
			}
			if want == domain.TurnSucceeded {
				waitForRoundSettled(t, f.database, round.ID)
				raw, err := sql.Open("sqlite", f.databasePath+"?_pragma=busy_timeout(5000)")
				if err != nil {
					t.Fatal(err)
				}
				defer raw.Close()
				if m, i, n := replyCounts(t, raw, turn.ID); m != 1 || i != 1 || n != 0 {
					t.Fatalf("web-only closeout: messages=%d items=%d channel replies=%d", m, i, n)
				}
				var webOnly bool
				if err := raw.QueryRow(`SELECT json_extract(payload_json,'$.web_only') FROM conversation_items
					WHERE turn_id=? AND route_kind='turn_result' AND category='chat'`, turn.ID).Scan(&webOnly); err != nil || !webOnly {
					t.Fatalf("web-only payload: %v %v", webOnly, err)
				}
			}
			switch result {
			case "end":
				if !strings.Contains(turn.Result, "保持静默") {
					t.Fatalf("silent closeout result = %q", turn.Result)
				}
			case "reply":
				if !strings.Contains(turn.Result, "提交回复") {
					t.Fatalf("channel reply result = %q", turn.Result)
				}
			case "no_action":
				if !strings.Contains(turn.Error, "returned no agent message") {
					t.Fatalf("unexplained empty reply error = %q", turn.Error)
				}
			case "runtime_error":
				if turn.Error != "stream failed" {
					t.Fatalf("runtime failure was hidden: %q", turn.Error)
				}
			}
		})
	}
}

func TestClaudeBillingPausesAutomaticWakesUntilExplicitRecovery(t *testing.T) {
	for _, recovery := range []string{"owner_message", "session_reset", "model_change"} {
		t.Run(recovery, func(t *testing.T) {
			f, project, workspace, _ := petGitFixture(t)
			waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
			var runs atomic.Int32
			allowBilling := make(chan struct{})
			f.service.executor = workspaceLoginTestExecutor(func(ctx context.Context, request ExecutionRequest) (ExecutionResult, error) {
				if request.Task.ID == petTaskID {
					return ExecutionResult{Reply: "宠物已启动"}, nil
				}
				if runs.Add(1) == 1 {
					select {
					case <-allowBilling:
					case <-ctx.Done():
						return ExecutionResult{}, ctx.Err()
					}
					return ExecutionResult{ProviderSessionID: "claude-billing-session"}, backend.ErrClaudeBilling
				}
				return ExecutionResult{ProviderSessionID: "claude-healthy-session", Reply: "恢复"}, nil
			})
			env := f.modelEnv
			env.ID, env.Backend = "env-claude-billing", "claude"
			if err := f.database.UpsertEnvGroup(f.ctx, env); err != nil {
				t.Fatal(err)
			}
			model := f.model
			model.ID, model.Backend, model.WireModel, model.DefaultEnvGroupID = "model-claude-billing", "claude", "claude-one", env.ID
			if err := f.database.UpsertModel(f.ctx, model); err != nil {
				t.Fatal(err)
			}
			task, err := f.service.CreateTask(f.ctx, CreateTaskInput{
				ProjectID: project.ID, WorkspaceID: workspace.ID, Title: "Claude wake",
				Request: "检查", Backend: "claude", ModelID: model.ID, Isolation: "inplace",
			})
			if err != nil {
				t.Fatal(err)
			}
			if queued, err := f.service.enqueuePetWake(f.ctx, task.ID, "start wake", domain.PetWake{Kind: domain.PetWakeAutonomous}); err != nil || !queued {
				t.Fatalf("first wake: %t, %v", queued, err)
			}
			first, err := f.database.LatestTurnForAgent(f.ctx, task.ID, "main")
			if err != nil {
				t.Fatal(err)
			}
			if queued, err := f.service.enqueuePetWake(f.ctx, task.ID, "queued before billing failed", domain.PetWake{Kind: domain.PetWakeAutonomous}); err != nil || !queued {
				t.Fatalf("race-test wake: %t, %v", queued, err)
			}
			close(allowBilling)
			waitForTurn(t, f.database, first.ID, domain.TurnFailed)
			waitForTask(t, f.database, task.ID, domain.TaskFailed)
			interrupted := first
			interrupted.ID, interrupted.Sequence, interrupted.Status = domain.NewID("turn"), first.Sequence+1, domain.TurnInterrupted
			interrupted.InboxBatchID = ""
			if err := f.database.CreateTurn(f.ctx, interrupted); err != nil {
				t.Fatal(err)
			}
			if queued, err := f.service.enqueuePetWake(f.ctx, task.ID, "blocked wake", domain.PetWake{Kind: domain.PetWakeAutonomous}); err != nil || queued {
				t.Fatalf("billing wake: %t, %v", queued, err)
			}
			if pending, err := f.database.PendingAgentInbox(f.ctx, task.ID, "main"); err != nil || len(pending) != 0 || runs.Load() != 1 {
				t.Fatalf("blocked wake polluted the inbox or session: pending=%d runs=%d err=%v", len(pending), runs.Load(), err)
			}
			switch recovery {
			case "owner_message":
				turn, err := f.service.SubmitMessage(f.ctx, task.ID, "余额已恢复，重试")
				if err != nil {
					t.Fatal(err)
				}
				waitForTurn(t, f.database, turn.ID, domain.TurnSucceeded)
				waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
			case "session_reset":
				if _, err := f.service.ResetAgentSession(f.ctx, task.ID, "main"); err != nil {
					t.Fatal(err)
				}
			case "model_change":
				model.ID, model.WireModel = "model-claude-healthy", "claude-two"
				if err := f.database.UpsertModel(f.ctx, model); err != nil {
					t.Fatal(err)
				}
				if _, err := f.service.UpdateAgentConfig(f.ctx, task.ID, "main", UpdateAgentConfigInput{Backend: "claude", ModelID: model.ID}); err != nil {
					t.Fatal(err)
				}
			}
			if queued, err := f.service.enqueuePetWake(f.ctx, task.ID, "wake after recovery", domain.PetWake{Kind: domain.PetWakeAutonomous}); err != nil || !queued {
				t.Fatalf("recovery wake: %t, %v", queued, err)
			}
			latest, err := f.database.LatestTurnForAgent(f.ctx, task.ID, "main")
			if err != nil || latest.Sequence <= interrupted.Sequence {
				t.Fatalf("recovered wake did not create a Turn: %v", err)
			}
			waitForTurn(t, f.database, latest.ID, domain.TurnSucceeded)
		})
	}
}
