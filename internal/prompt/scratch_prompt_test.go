package prompt

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestBuildExposesAgentScratchDirectory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	engine := NewEngine(database)
	workDir := filepath.Join("repo", ".worktree")
	input := BuildInput{
		Project:   domain.Project{Name: "Project"},
		Workspace: domain.Workspace{Name: "Workspace", RootPath: filepath.Join("repo"), Transport: "native"},
		Task: domain.Task{
			ID: "task-scratch", Code: "task-001", Title: "Scratch", TaskWorkspacePath: workDir,
			CollaborationMode: "single", MaxAgents: 1,
		},
		Agent:       domain.TaskAgent{AgentID: "main", Role: "main"},
		Snapshot:    domain.RuntimeConfigSnapshot{Backend: "codex"},
		UserMessage: "hello",
		Language:    domain.LanguageEnglish,
	}
	result, err := engine.Build(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(workDir, ".aha2-context", "task-scratch", "scratch", "main")
	for _, expected := range []string{
		"- scratch dir: " + want,
		"scratch is the only writable AHA context directory",
		"`AHA2_SCRATCH_DIR`",
		"never write them to the workspace root",
		"stays writable across Turns",
		"Clean scratch before finishing",
	} {
		if !strings.Contains(result.EffectivePrompt, expected) {
			t.Fatalf("English prompt is missing %q:\n%s", expected, result.EffectivePrompt)
		}
	}

	input.Language = domain.LanguageSimplified
	result, err = engine.Build(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"- scratch 目录：" + want,
		"scratch 是唯一可写的 AHA 上下文目录",
		"`AHA2_SCRATCH_DIR`",
		"不要写入 workspace 根目录",
		"跨 Turn 保留",
		"最终答复前清理 scratch 目录",
	} {
		if !strings.Contains(result.EffectivePrompt, expected) {
			t.Fatalf("Chinese prompt is missing %q:\n%s", expected, result.EffectivePrompt)
		}
	}
}

func TestBuildKeepsEachAgentScratchSeparate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "aha2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	engine := NewEngine(database)
	base := BuildInput{
		Project:   domain.Project{Name: "Project"},
		Workspace: domain.Workspace{Name: "Workspace", RootPath: "/repo", Transport: "native"},
		Task: domain.Task{
			ID: "task-scratch", Code: "task-001", Title: "Scratch", TaskWorkspacePath: "/repo",
			CollaborationMode: "auto", MaxAgents: 2,
		},
		Snapshot:    domain.RuntimeConfigSnapshot{Backend: "codex"},
		UserMessage: "hello",
	}
	for _, agent := range []domain.TaskAgent{
		{AgentID: "main", Role: "main"},
		{AgentID: "sub-001", Role: "sub"},
	} {
		input := base
		input.Agent = agent
		result, err := engine.Build(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join("/repo", ".aha2-context", "task-scratch", "scratch", agent.AgentID)
		if !strings.Contains(result.EffectivePrompt, want) {
			t.Fatalf("%s prompt does not expose its own scratch path %q", agent.AgentID, want)
		}
		if agent.AgentID != "main" {
			mainScratch := filepath.Join("/repo", ".aha2-context", "task-scratch", "scratch", "main")
			if strings.Contains(result.EffectivePrompt, mainScratch) {
				t.Fatalf("%s prompt reused the Main scratch path:\n%s", agent.AgentID, result.EffectivePrompt)
			}
		}
	}
}

// The Task state card is the handoff note between Turns. A Task Agent must see
// what the last Turn left, must be warned when that Turn skipped the update,
// and a Task with no history must not be shown an empty card.
func TestTaskStateCardRendersInTheTaskSection(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "memory-card.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	engine := NewEngine(db)
	finished := time.Now().UTC()
	base := BuildInput{
		Project:   domain.Project{Name: "Fixture"},
		Workspace: domain.Workspace{Name: "Workspace", RootPath: "/repo", Transport: "native"},
		Task: domain.Task{
			ID: "task-card", Code: "task-001", Title: "Card", TaskWorkspacePath: "/repo",
			CollaborationMode: "single", MaxAgents: 1,
		},
		Agent:    domain.TaskAgent{AgentID: "main", Role: "main"},
		Snapshot: domain.RuntimeConfigSnapshot{Backend: "codex"}, UserMessage: "continue",
		Language: domain.LanguageEnglish, CurrentTurnID: "turn-3",
	}
	build := func(input BuildInput) string {
		t.Helper()
		result, err := engine.Build(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		return result.EffectivePrompt
	}

	if prompt := build(base); strings.Contains(prompt, "## Task state card") {
		t.Fatalf("a Task with no earlier Turn was shown an empty card:\n%s", prompt)
	} else if !strings.Contains(prompt, "update the Task state card with `memory_update`") {
		t.Fatal("Main is not told to maintain the state card")
	}

	fresh := base
	fresh.Turns = []domain.Turn{
		{ID: "turn-1", AgentID: "main", Sequence: 1, FinishedAt: finished},
		{ID: "turn-2", AgentID: "main", Sequence: 2, FinishedAt: finished},
		{ID: "turn-sub", AgentID: "sub-001", Sequence: 3, FinishedAt: finished},
		{ID: "turn-3", AgentID: "main", Sequence: 4},
	}
	written := &domain.MemoryWrite{TurnID: "turn-2", Sequence: 2, At: finished}
	fresh.Memory = domain.TaskMemory{
		Writes: domain.MemoryWrites{Status: written, NextSteps: written, OpenQuestions: written},
		Status: "Fix written; integration tests pending.", StatusTurnID: "turn-2",
		NextSteps: []string{"Run integration tests"}, OpenQuestions: []string{"Fix the log leak too?"},
		Constraints: []domain.TaskMemoryNote{{Text: "Do not change the public API"}},
		Lines: []domain.TaskLine{
			{ID: "lab-run", TurnID: "turn-2", UpdatedAt: finished, Title: "Device verification", Owner: "other", Who: "QA team", State: "waiting", Step: "Build is ready", Blocker: "Waiting for the bench", Plan: "QA will reserve the next slot"},
			{ID: "done-line", Title: "Completed handoff", Owner: "self", State: "closed"},
		},
	}
	prompt := build(fresh)
	for _, expected := range []string{
		"## Task state card", "where things stand: Fix written; integration tests pending.",
		"Run integration tests", "Do not change the public API", "Fix the log leak too?",
		"Give each parallel effort a `lines` entry", "The Owner and pet use them", "Skip lines for one piece of work", "Use `plan` for how to clear a blocker and who must act",
		"Keep working on your own lines this Turn when you can. Do not stop after one and wait.",
		"\n- First send quick asks others must act on (nudges, approvals, Owner questions), then do your own work, then revisit blockers.\n",
		"Mark your own line `waiting` or `blocked` only if its blocker names what and whom you await. Otherwise keep going.",
		"lab-run: Device verification (owner: other / QA team, state: waiting) | step: Build is ready | blocker: Waiting for the bench | plan: QA will reserve the next slot",
	} {
		if !strings.Contains(prompt, expected) {
			t.Fatalf("state card is missing %q:\n%s", expected, prompt)
		}
	}
	if strings.Contains(prompt, "ended without updating this card") {
		t.Fatal("a card written by the latest Main Turn was reported stale")
	}
	assertLinePlacement := func(prompt, cardHeading, linesHeading, inboxHeading string) {
		t.Helper()
		cardAt := strings.Index(prompt, cardHeading)
		linesAt := strings.Index(prompt, linesHeading)
		inboxAt := strings.Index(prompt, inboxHeading)
		if cardAt < 0 || linesAt < 0 || inboxAt < 0 {
			t.Fatalf("missing state card, lines or Inbox anchor: card=%d lines=%d inbox=%d", cardAt, linesAt, inboxAt)
		}
		if !(cardAt < linesAt && linesAt < inboxAt) {
			t.Fatal("the lines must appear within the state card before the Inbox")
		}
		if strings.Contains(prompt, "Completed handoff") || strings.Contains(prompt, "done-line") {
			t.Fatal("closed work appeared in the active lines")
		}
	}
	assertLinePlacement(prompt, "## Task state card", "- active lines:", "## Current Inbox Batch")

	zh := fresh
	zh.Language = domain.LanguageSimplified
	zhPrompt := build(zh)
	for _, expected := range []string{
		"同时在推进几件事时，用 `lines` 分开记", "做完一条就标为 `closed`", "只有一件事时不用分线", "有卡点时，用 `plan` 写打算怎么解、需要谁做什么",
		"自己负责的线，这一轮能做就接着做，不要做完一条就停下等人开口。",
		"\n- 顺序：先用一两句把要别人做的请求发出去（催人、提审批、问 owner），再埋头做自己能独立推进的线，最后回头看还卡着的。\n",
		"自己负责的线要标成 `waiting` 或 `blocked`，必须在卡点里写清在等什么、等谁。写不出来就是能做，接着做。",
		"owner 和宠物靠这些记录判断", "lab-run：Device verification（负责方：other / QA team，状态：waiting）｜进展：Build is ready｜卡点：Waiting for the bench｜怎么解：QA will reserve the next slot",
	} {
		if !strings.Contains(zhPrompt, expected) {
			t.Fatalf("Chinese prompt is missing %q:\n%s", expected, zhPrompt)
		}
	}
	assertLinePlacement(zhPrompt, "## 任务状态卡", "- 未闭环分线：", "## 当前 Inbox 批次")

	linesOnly := fresh
	linesOnly.Memory = domain.TaskMemory{Lines: fresh.Memory.Lines}
	if linesPrompt := build(linesOnly); !strings.Contains(linesPrompt, "## Task state card") || !strings.Contains(linesPrompt, "lab-run") {
		t.Fatal("a state card containing only lines was omitted")
	}

	stale := fresh
	stale.Memory.StatusTurnID = "turn-1"
	if !strings.Contains(build(stale), "ended without updating this card") {
		t.Fatal("a card the previous Main Turn skipped was not flagged as stale")
	}

	// The card belongs to Task Agents: a channel host Task and the pet keep
	// their state elsewhere and must not be asked to maintain one.
	host := fresh
	host.ChannelContext = map[string]any{"endpoint": domain.ChannelEndpointAssistantDM}
	if hostPrompt := build(host); strings.Contains(hostPrompt, "## Task state card") || strings.Contains(hostPrompt, "update the Task state card") {
		t.Fatal("a channel host Task was given the Task state card")
	}
}
