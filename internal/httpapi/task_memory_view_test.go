package httpapi

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/prompt"
)

// The matching browser test consumes the projected response, not a parallel
// JS fixture. Only synthetic card data and the rendered card fragment are logged.
func TestMemoryHandoffExamples(t *testing.T) {
	for _, example := range []string{"A", "B", "C", "D", "E"} {
		t.Run(example, func(t *testing.T) {
			f := newTaskDetailFixture(t, false)
			db, ctx := f.database, t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			task := f.task
			if task.Status == domain.TaskDraft {
				var err error
				task, err = f.app.StartTask(ctx, task.ID)
				must(err)
			}
			// Keep synthetic review times before the service's real completion.
			task.ID = "memory-" + example
			task.CurrentGoal = map[string]string{"A": "1244 确认复审与合入结果", "B": "1182 确认发布范围", "C": "1122 核对设备限制", "D": "874 温控验收", "E": "重开后重新安排"}[example]
			task.CreatedAt = time.Now().UTC().Add(-3 * time.Hour)
			task.UpdatedAt = task.CreatedAt
			must(db.CreateTask(ctx, task))
			f.task = task
			at := task.CreatedAt.Add(time.Minute)
			first := lifecycleTestTurn(t, f, task, "main", "old", "", "", "", at, 1)
			stamp := func(turn domain.Turn) *domain.MemoryWrite {
				return &domain.MemoryWrite{TurnID: turn.ID, Sequence: turn.Sequence, At: turn.StartedAt}
			}
			card := domain.TaskMemory{TaskID: task.ID, CurrentGoal: task.CurrentGoal, UpdatedAt: at, StatusTurnID: first.ID, StatusUpdatedAt: at,
				Writes: domain.MemoryWrites{Last: stamp(first), Status: stamp(first)}}
			var lines []domain.TaskLinePatch
			line := func(title, owner, who, state, step, blocker, plan string) {
				lines = append(lines, domain.TaskLinePatch{ID: "check", Title: &title, Owner: &owner, Who: &who, State: &state, Step: &step, Blocker: &blocker, Plan: &plan})
			}
			var want, omit []string
			head := strings.Repeat("a", 40)
			switch example {
			case "A":
				card.Status = "1244 等待 1247 复审"
				card.NextSteps = []string{"重新派审"}
				card.OpenQuestions = []string{"要再派审吗"}
				card.Writes.NextSteps, card.Writes.OpenQuestions = stamp(first), stamp(first)
				line("等待复审", "other", "1247", "waiting", "", "等待结论", "再次派单")
				review := task
				review.ID, review.Status = "review-1247", domain.TaskCompleted
				must(db.CreateTask(ctx, review))
				lifecycleTestTurn(t, f, review, "main", "verdict", "", "Verdict: APPROVE\nPrivate review body", "", at.Add(time.Minute), 1)
				must(db.CreatePetCodeReviewLinkAtHead(ctx, review.ID, task.ID, head))
				want = []string{"review-1247", "APPROVE", head, "fast_forward", "completed"}
				omit = []string{"派审", "等待复审", "再次派单", "Private review body", "已上线"}
			case "B":
				later := lifecycleTestTurn(t, f, task, "main", "new", "", "", "", at.Add(time.Minute), 1)
				card.Status = "1182 等 owner 明确发布对象"
				card.StatusTurnID, card.StatusUpdatedAt = later.ID, later.StartedAt
				card.NextSteps = []string{"等待抓包"}
				card.OpenQuestions = []string{"发布哪个组件和版本？"}
				card.Writes = domain.MemoryWrites{Last: stamp(later), Status: stamp(later), NextSteps: stamp(first), OpenQuestions: stamp(later)}
				line("没有新需求", "self", "", "open", "先等抓包", "", "")
				want = []string{"发布哪个组件和版本", "待复核", "等待抓包", "没有新需求", "等 owner 决定"}
				omit = []string{"\n- 下一步：", "\n- 未闭环分线："}
			case "C":
				card.Status = "1122 只核对授权范围"
				card.Constraints = []domain.TaskMemoryNote{
					{Text: "禁止连接设备", TurnID: first.ID, CreatedAt: at},
					{Text: "例外仅限模拟器 S1 的只读检查", TurnID: first.ID, CreatedAt: at.Add(time.Second)},
				}
				want = []string{"禁止连接设备", "例外仅限模拟器 S1 的只读检查"}
			case "D":
				card.Status = "874 等 QA 给出测试窗口"
				line("温控回归", "other", "QA", "waiting", "阈值 75°C", "等待 25°C 环境", "连续 10 分钟低于阈值通过，失败改用模拟负载")
				want = []string{"QA", "75°C", "25°C", "10 分钟", "失败改用模拟负载", "未闭环分线"}
			case "E":
				card.Status = "旧进度"
				card.NextSteps = []string{"关闭前待办"}
				card.Constraints = []domain.TaskMemoryNote{{Text: "限制保留"}}
				line("旧分线", "self", "", "open", "", "", "旧方案")
				want = []string{"限制保留", "原待办已归档"}
				omit = []string{"旧进度", "旧分线", "关闭前待办", "旧方案"}
			}
			must(db.UpsertTaskMemory(ctx, card))
			must(db.UpdateTaskMemory(ctx, task.ID, first, at, lines, keepLifecycleCard))
			if example == "A" || example == "E" {
				must(db.UpdateTaskGoalWithEvent(ctx, domain.TaskGoalChange{TaskID: task.ID, TurnID: first.ID, ChangeType: "complete", GoalAfter: task.CurrentGoal, Reason: "Agent 验收完成", CreatedAt: at}))
				must(f.app.CompleteTask(ctx, task.ID))
				if example == "A" {
					must(db.AppendAudit(ctx, "", "pet.worktree.finalize", "task", task.ID, map[string]any{
						"source_head": head, "target_head_before": strings.Repeat("b", 40), "target_head_after": head, "commits": 2, "merge_strategy": "fast_forward", "extra": "private audit",
					}, time.Now().UTC().Format(time.RFC3339Nano)))
				} else {
					must(f.app.ReopenTask(ctx, task.ID))
				}
			}
			var err error
			task, err = db.Task(ctx, task.ID)
			must(err)
			current := domain.Turn{ID: "new-main", TaskID: task.ID, AgentID: "main", Status: domain.TurnRunning, Sequence: 3, RoundID: "new-round", RuntimeConfigSnapshotID: task.RuntimeConfigSnapshotID}
			if example != "A" {
				msg := domain.Message{ID: "now", TaskID: task.ID, Role: "user", Sender: "owner", Content: "continue", CreatedAt: time.Now().UTC()}
				current.InputMessageID = msg.ID
				current.QueuedAt = msg.CreatedAt
				_, current, err = db.CreateMessageRoundAndTurn(ctx, msg, domain.TaskRound{ID: current.RoundID, TaskID: task.ID, InputMessageID: msg.ID, CreatedAt: msg.CreatedAt, Status: domain.RoundRunning}, current)
				must(err)
			}
			sections := getTaskDetailSections(t, f)
			var web domain.TaskMemory
			must(json.Unmarshal(sections["memory"], &web))
			if web.View == nil || web.View.LastMain == nil || web.View.Stale || web.Extra != nil {
				t.Fatalf("view %+v", web.View)
			}
			if example != "A" && (web.View.CurrentMain == nil || strings.Contains(string(sections["turns"]), first.ID)) {
				t.Fatal("expected latest round only, with prior Main provided separately")
			}
			if example == "A" && (web.View.NextSteps != domain.MemoryHistory || len(web.GoalHistory) != 3 || len(web.NextSteps) == 0 || web.View.Merge == nil || web.View.Review == nil) {
				t.Fatalf("history/facts missing: %+v", web)
			}
			if example == "B" && (web.View.Lines["check"] != domain.MemoryReviewNeeded || web.View.OpenQuestions != domain.MemoryCurrent) {
				t.Fatalf("partial update = %+v", web.View)
			}
			turns, err := db.TurnHistoryForPrompt(ctx, current, nil)
			must(err)
			m, err := app.TaskMemoryForRead(ctx, db, task, turns)
			must(err)
			if !reflect.DeepEqual(web.View, m.View) {
				t.Fatalf("web %+v != handoff %+v", web.View, m.View)
			}
			built, err := prompt.NewEngine(db).Build(ctx, prompt.BuildInput{Task: task, Agent: domain.TaskAgent{AgentID: "main", Role: "main"}, Snapshot: domain.RuntimeConfigSnapshot{Backend: "stub"}, Workspace: domain.Workspace{RootPath: "/fixture", Transport: "native"}, Language: domain.LanguageSimplified,
				Turns: turns, CurrentTurnID: current.ID, CurrentRoundID: current.RoundID, Memory: m, UserMessage: "continue"})
			must(err)
			_, part, found := strings.Cut(built.EffectivePrompt, "## 任务状态卡")
			part, _, _ = strings.Cut(part, "## ")
			if !found {
				t.Fatal("missing state card")
			}
			for _, s := range want {
				if !strings.Contains(part, s) {
					t.Errorf("missing %s in %s", s, part)
				}
			}
			for _, s := range omit {
				if strings.Contains(part, s) {
					t.Errorf("unexpected %s in %s", s, part)
				}
			}
			if strings.Contains(string(sections["memory"]), "private audit") || strings.Contains(string(sections["memory"]), "Private review body") {
				t.Fatal("raw evidence leaked")
			}
			if testing.Verbose() {
				t.Logf("memory-example-%s %s", example, sections["memory"])
				t.Logf("handoff-%s %s", example, part)
			}
		})
	}
}
