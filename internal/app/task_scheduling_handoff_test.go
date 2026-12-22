package app

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

// These tests fix how an ordinary owner message is handed from one Main Turn
// to the next: who may start a Turn, which Turn owns each inbox row, and
// which Round may change the Task. docs/architecture-task-scheduling.md
// records the owners and the four deviations (D1–D4) now fixed and verified here.

// handoffGate stops one production goroutine at a named point until the test
// lets it continue.
type handoffGate struct {
	reached chan struct{}
	open    chan struct{}
	once    sync.Once
	fired   atomic.Bool
}

func (g *handoffGate) wait(t *testing.T, what string) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s was not reached", what)
	}
}

func (g *handoffGate) let() { g.once.Do(func() { close(g.open) }) }

// handoffHoldClock stops the first Service clock read made directly by each
// named Service method. Three methods read the clock exactly where a
// competing request matters, so no production seam is added:
//
//   - afterTurnTerminal: first statement, after the Turn's terminal row is
//     committed and before any of the callback's own writes;
//   - closeRoundLocked: inside settleMu, after the Round was found closable
//     and before SettleRound writes it;
//   - interruptTurn: before the interrupted status is stored.
//
// Install it before the Task's first Turn starts. Renaming the method makes
// wait fail with "was not reached".
func handoffHoldClock(t *testing.T, s *Service, methods ...string) map[string]*handoffGate {
	t.Helper()
	gates := make(map[string]*handoffGate, len(methods))
	for _, method := range methods {
		gate := &handoffGate{reached: make(chan struct{}), open: make(chan struct{})}
		gates[method] = gate
		t.Cleanup(gate.let)
	}
	base := s.now
	s.now = func() time.Time {
		var pcs [1]uintptr
		if runtime.Callers(2, pcs[:]) == 1 {
			frame, _ := runtime.CallersFrames(pcs[:]).Next()
			for method, gate := range gates {
				if strings.HasSuffix(frame.Function, "(*Service)."+method) && gate.fired.CompareAndSwap(false, true) {
					close(gate.reached)
					<-gate.open
				}
			}
		}
		return base()
	}
	return gates
}

// handoffState renders who owns what for one Task: the Task status, the Main
// Agent status, every Round with its unfinished Task write, every Turn, and
// every inbox row with the Turn whose batch claimed it (turn0: none).
func handoffState(t *testing.T, f *petDeskFixture, taskID string) string {
	t.Helper()
	db := petWorkRaw(t, f)
	defer db.Close()
	var b strings.Builder
	var task, agent string
	if err := db.QueryRow(`SELECT t.status,a.status FROM tasks t JOIN task_agents a ON a.task_id=t.id AND a.agent_id='main' WHERE t.id=?`, taskID).Scan(&task, &agent); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&b, "task=%s\nmain=%s\n", task, agent)
	query := func(statement string, line func(scan func(...any) error) string) {
		rows, err := db.Query(statement, taskID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			b.WriteString(line(rows.Scan))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	query(`SELECT sequence,status,pending_task_status FROM task_rounds WHERE task_id=? ORDER BY sequence`, func(scan func(...any) error) string {
		var seq int
		var status, pending string
		if err := scan(&seq, &status, &pending); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("round%d=%s pending=%q\n", seq, status, pending)
	})
	query(`SELECT t.sequence,t.status,r.sequence FROM turns t JOIN task_rounds r ON r.id=t.round_id WHERE t.task_id=? ORDER BY t.sequence`, func(scan func(...any) error) string {
		var seq, round int
		var status string
		if err := scan(&seq, &status, &round); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("turn%d=%s round%d\n", seq, status, round)
	})
	query(`SELECT i.content,i.status,r.sequence,COALESCE((SELECT sequence FROM turns WHERE inbox_batch_id=i.batch_id AND i.batch_id<>''),0)
		FROM agent_inbox i JOIN task_rounds r ON r.id=i.round_id WHERE i.task_id=? ORDER BY i.sequence`, func(scan func(...any) error) string {
		var content, status string
		var round, turn int
		if err := scan(&content, &status, &round, &turn); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("inbox %q=%s round%d turn%d\n", content, status, round, turn)
	})
	return b.String()
}

// handoffWant compares the whole state. A want without a "main=" line
// ignores the Main Agent status, which is display-only.
func handoffWant(t *testing.T, f *petDeskFixture, taskID, at string, want ...string) {
	t.Helper()
	expected := strings.Join(want, "\n") + "\n"
	got := handoffState(t, f, taskID)
	if !strings.Contains(expected, "\nmain=") {
		lines := strings.SplitN(got, "\n", 3)
		got = lines[0] + "\n" + lines[2]
	}
	if got != expected {
		t.Fatalf("%s:\n--- got\n%s--- want\n%s", at, got, expected)
	}
}

// handoffCallbackDone waits until the Turn's goroutine has left runTurn,
// which is after its whole terminal callback.
func handoffCallbackDone(t *testing.T, f *petDeskFixture, turnID string) {
	t.Helper()
	waitRoundReceipt(t, "terminal callback of "+turnID, func() bool {
		f.service.mu.Lock()
		defer f.service.mu.Unlock()
		return f.service.cancels[turnID] == nil
	})
}

type handoffRun struct {
	started chan string
	release chan struct{}
	once    sync.Once
}

func (r *handoffRun) finish() { r.once.Do(func() { close(r.release) }) }

// handoffNext makes the next executor call wait for finish and then return
// text, or fail with err.
func handoffNext(t *testing.T, ex *petWorkTestExecutor, text string, err error) *handoffRun {
	t.Helper()
	run := &handoffRun{started: make(chan string, 1), release: make(chan struct{})}
	ex.next.Store(&petWorkTestReply{text: text, err: err, started: run.started, release: run.release})
	t.Cleanup(run.finish)
	return run
}

type handoffFixture struct {
	*petDeskFixture
	ex       *petWorkTestExecutor
	task     domain.Task
	first    domain.Turn
	firstRun *handoffRun
	gate     *handoffGate
	clocks   map[string]*handoffGate
	stage    *petWorkStageHold
}

// handoffStart runs "first input" on an ordinary, unwatched Task up to the
// executor and installs the requested stop, if any, before that Turn starts.
func handoffStart(t *testing.T, firstErr error, clockMethod, stage string, extraClocks ...string) *handoffFixture {
	t.Helper()
	f, ex := newPetWorkPollFixture(t)
	h := &handoffFixture{petDeskFixture: f, ex: ex, task: f.task("handoff", domain.TaskWaitingUser, time.Hour)}
	if clockMethod != "" {
		h.clocks = handoffHoldClock(t, f.service, append([]string{clockMethod}, extraClocks...)...)
		h.gate = h.clocks[clockMethod]
	}
	if stage != "" {
		h.stage = petWorkHoldStage(t, f, stage, 1)
	}
	h.firstRun = handoffNext(t, ex, "first reply", firstErr)
	first, err := f.service.SubmitMessage(f.ctx, h.task.ID, "first input")
	if err != nil || first.ID == "" {
		t.Fatalf("first submit: %+v %v", first, err)
	}
	h.first = first
	if id := petWorkStarted(t, h.firstRun.started, "first Turn"); id != first.ID {
		t.Fatalf("executor ran %s, want %s", id, first.ID)
	}
	return h
}

func (h *handoffFixture) submit(t *testing.T, content string) domain.Turn {
	t.Helper()
	turn, err := h.service.SubmitMessage(h.ctx, h.task.ID, content)
	if err != nil {
		t.Fatalf("submit %q: %v", content, err)
	}
	return turn
}

func (h *handoffFixture) executions(parts ...string) int {
	return petWorkPromptsWith(h.ex, parts...)
}

// restart replaces the service and the SQLite pools with a new process on
// the fixture's current database file and runs startup recovery.
func (h *handoffFixture) restart(t *testing.T) {
	t.Helper()
	petWorkRestartAfterNote(t, h.petDeskFixture, h.ex)
	if _, err := h.database.RecoverInterrupted(h.ctx, h.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := h.service.ResumePending(h.ctx); err != nil {
		t.Fatal(err)
	}
}

// A second owner message arrives at each point of the first Turn's ending.
// Whatever the order, each message is executed once, by the Turn that owns
// its inbox row; one Main Turn runs at a time; and the first Round changes
// the Task only while it is still the latest Round.
func TestSchedulingHandoffInputOrder(t *testing.T) {
	for _, older := range []domain.TurnStatus{domain.TurnSucceeded, domain.TurnFailed} {
		for _, at := range []string{"running", "terminal-commit", "closing", "closed", "settled"} {
			t.Run(fmt.Sprintf("%s/%s", older, at), func(t *testing.T) {
				var firstErr error
				closedRound, settledTask, settledAgent := domain.RoundCompleted, domain.TaskWaitingUser, "idle"
				if older == domain.TurnFailed {
					firstErr = errors.New("first failure")
					closedRound, settledTask, settledAgent = domain.RoundFailed, domain.TaskFailed, "failed"
				}
				clockMethod, stage := "", ""
				switch at {
				case "terminal-commit":
					clockMethod = "afterTurnTerminal"
				case "closing":
					clockMethod = "closeRoundLocked"
				case "closed":
					stage = "round-before-write"
				}
				h := handoffStart(t, firstErr, clockMethod, stage)
				turn1 := fmt.Sprintf("turn1=%s round1", older)
				secondRun := handoffNext(t, h.ex, "second reply", nil)
				var second domain.Turn
				sameRound := false
				switch at {
				case "running":
					sameRound = true
					second = h.submit(t, "second input")
					handoffWant(t, h.petDeskFixture, h.task.ID, "queued behind the running Turn",
						"task=active", "main=running",
						`round1=running pending=""`,
						"turn1=running round1",
						`inbox "first input"=claimed round1 turn1`,
						`inbox "second input"=pending round1 turn0`)
					h.firstRun.finish()
				case "terminal-commit":
					sameRound = true
					h.firstRun.finish()
					h.gate.wait(t, "the first Turn's terminal callback")
					handoffWant(t, h.petDeskFixture, h.task.ID, "terminal row committed, callback not started",
						"task=active", "main=running",
						`round1=running pending=""`,
						turn1,
						`inbox "first input"=claimed round1 turn1`)
					second = h.submit(t, "second input")
					h.gate.let()
				case "closing":
					h.firstRun.finish()
					h.gate.wait(t, "the first Round's close")
					// The close holds the admission lock, so the new input is
					// admitted only after the Round is closed.
					if h.service.settleMu.TryLock() {
						h.service.settleMu.Unlock()
						t.Fatal("a Round close in progress does not hold the admission lock")
					}
					handoffWant(t, h.petDeskFixture, h.task.ID, "close decided, not written",
						"task=active",
						`round1=running pending=""`,
						turn1,
						`inbox "first input"=processed round1 turn1`)
					submitted := make(chan domain.Turn, 1)
					go func() {
						turn, err := h.service.SubmitMessage(h.ctx, h.task.ID, "second input")
						if err != nil {
							t.Errorf("second submit: %v", err)
						}
						submitted <- turn
					}()
					h.gate.let()
					second = <-submitted
				case "closed":
					h.firstRun.finish()
					h.stage.wait(t, 0)
					handoffWant(t, h.petDeskFixture, h.task.ID, "Round closed, Task write pending",
						"task=active",
						fmt.Sprintf(`round1=%s pending="settle"`, closedRound),
						turn1,
						`inbox "first input"=processed round1 turn1`)
					second = h.submit(t, "second input")
					h.stage.let(0)
				case "settled":
					h.firstRun.finish()
					handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
					// With no later Turn, the first Turn's callback stores the
					// Agent status of its own outcome.
					handoffWant(t, h.petDeskFixture, h.task.ID, "first Round settled",
						"task="+string(settledTask), "main="+settledAgent,
						fmt.Sprintf(`round1=%s pending=""`, closedRound),
						turn1,
						`inbox "first input"=processed round1 turn1`)
					second = h.submit(t, "second input")
				}
				if (at == "running") != (second.ID == "") {
					t.Fatalf("second submit returned Turn %q", second.ID)
				}
				secondID := petWorkStarted(t, secondRun.started, "second Turn")
				if second.ID != "" && second.ID != secondID {
					t.Fatalf("executor ran %s, submit reported %s", secondID, second.ID)
				}
				handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
				// The first Turn's whole callback has run while the second Turn
				// is executing: the Task must still be active, and the Main
				// Agent status is the second Turn's, whichever of the two
				// wrote last.
				if sameRound {
					handoffWant(t, h.petDeskFixture, h.task.ID, "second Turn running",
						"task=active", "main=running",
						`round1=running pending=""`,
						turn1,
						"turn2=running round1",
						`inbox "first input"=processed round1 turn1`,
						`inbox "second input"=claimed round1 turn2`)
				} else {
					handoffWant(t, h.petDeskFixture, h.task.ID, "second Turn running",
						"task=active", "main=running",
						fmt.Sprintf(`round1=%s pending=""`, closedRound),
						`round2=running pending=""`,
						turn1,
						"turn2=running round2",
						`inbox "first input"=processed round1 turn1`,
						`inbox "second input"=claimed round2 turn2`)
				}
				secondRun.finish()
				waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
				handoffCallbackDone(t, h.petDeskFixture, secondID)
				if sameRound {
					// The latest Main Turn decides the Round: a failed first
					// Turn followed by a successful one closes it as completed.
					handoffWant(t, h.petDeskFixture, h.task.ID, "final",
						"task=waiting_user", "main=idle",
						`round1=completed pending=""`,
						turn1,
						"turn2=succeeded round1",
						`inbox "first input"=processed round1 turn1`,
						`inbox "second input"=processed round1 turn2`)
				} else {
					handoffWant(t, h.petDeskFixture, h.task.ID, "final",
						"task=waiting_user", "main=idle",
						fmt.Sprintf(`round1=%s pending=""`, closedRound),
						`round2=completed pending=""`,
						turn1,
						"turn2=succeeded round2",
						`inbox "first input"=processed round1 turn1`,
						`inbox "second input"=processed round2 turn2`)
				}
				if first, second := h.executions("first input"), h.executions("second input"); first != 1 || second != 1 {
					t.Fatalf("executions first=%d second=%d, want 1 and 1", first, second)
				}
			})
		}
	}
}

// Keep the interrupted Turn running until InterruptRound has checked its
// status. Otherwise it can commit early and the synchronous close consumes
// the pending "interrupt" receipt before the delayed callback is observed.
func (h *handoffFixture) interruptBeforeCommit(t *testing.T) {
	t.Helper()
	if err := h.service.InterruptRound(h.ctx, h.first.RoundID); err != nil {
		t.Fatal(err)
	}
	stop := h.clocks["interruptTurn"]
	stop.wait(t, "the stopped Turn before its terminal write")
	stop.let()
}

// The first Turn's terminal callback runs only after the same Agent's next
// Turn was started. The Agent status then belongs to the newer Turn: the
// late callback must not put idle, failed or interrupted over it, neither
// while the newer Turn is running nor after it has ended with a different
// outcome. (This was known gap D1: the callback wrote unconditionally.)
func TestSchedulingHandoffLateCallbackKeepsAgentStatus(t *testing.T) {
	for _, older := range []domain.TurnStatus{domain.TurnSucceeded, domain.TurnFailed, domain.TurnInterrupted} {
		for _, newer := range []string{"running", "finished"} {
			t.Run(fmt.Sprintf("%s/newer-%s", older, newer), func(t *testing.T) {
				var firstErr error
				if older == domain.TurnFailed {
					firstErr = errors.New("first failure")
				}
				h := handoffStart(t, firstErr, "afterTurnTerminal", "", "interruptTurn")
				turn1 := fmt.Sprintf("turn1=%s round1", older)
				// The Round the second Turn runs in, and the first Round's row
				// once the first callback is over.
				secondRound, firstInput, firstDone := 1, "claimed", "processed"
				var rounds func(open bool, second domain.RoundStatus) []string
				if older == domain.TurnInterrupted {
					secondRound, firstInput, firstDone = 2, "cancelled", "cancelled"
					h.interruptBeforeCommit(t)
					rounds = func(open bool, second domain.RoundStatus) []string {
						first := `round1=interrupted pending=""`
						if open {
							first = `round1=interrupted pending="interrupt"`
						}
						return []string{first, fmt.Sprintf(`round2=%s pending=""`, second)}
					}
				} else {
					h.firstRun.finish()
					rounds = func(_ bool, second domain.RoundStatus) []string {
						return []string{fmt.Sprintf(`round1=%s pending=""`, second)}
					}
				}
				h.gate.wait(t, "the first Turn's terminal callback")
				// The newer Turn ends with a status the first Turn's callback
				// would not write, so an overwrite after it ended is visible.
				var secondErr error
				secondTurn, secondAgent := domain.TurnSucceeded, "idle"
				secondRoundEnd, secondTask := domain.RoundCompleted, domain.TaskWaitingUser
				if newer == "finished" && older == domain.TurnSucceeded {
					secondErr = errors.New("second failure")
					secondTurn, secondAgent = domain.TurnFailed, "failed"
					secondRoundEnd, secondTask = domain.RoundFailed, domain.TaskFailed
				}
				secondRun := handoffNext(t, h.ex, "second reply", secondErr)
				second := h.submit(t, "second input")
				if id := petWorkStarted(t, secondRun.started, "second Turn"); id != second.ID {
					t.Fatalf("executor ran %s, want %s", id, second.ID)
				}
				state := func(openFirst bool, main string, task domain.TaskStatus, round domain.RoundStatus, turn2 domain.TurnStatus, first, secondInput string) []string {
					want := []string{"task=" + string(task), "main=" + main}
					want = append(want, rounds(openFirst, round)...)
					return append(want, turn1,
						fmt.Sprintf("turn2=%s round%d", turn2, secondRound),
						fmt.Sprintf(`inbox "first input"=%s round1 turn1`, first),
						fmt.Sprintf(`inbox "second input"=%s round%d turn2`, secondInput, secondRound))
				}
				handoffWant(t, h.petDeskFixture, h.task.ID, "second Turn running, first callback held",
					state(true, "running", domain.TaskActive, domain.RoundRunning, domain.TurnRunning, firstInput, "claimed")...)
				if newer == "running" {
					h.gate.let()
					handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
					handoffWant(t, h.petDeskFixture, h.task.ID, "first callback over while the second Turn runs",
						state(false, "running", domain.TaskActive, domain.RoundRunning, domain.TurnRunning, firstDone, "claimed")...)
					secondRun.finish()
					waitForTask(t, h.database, h.task.ID, secondTask)
					handoffCallbackDone(t, h.petDeskFixture, second.ID)
				} else {
					secondRun.finish()
					waitForTask(t, h.database, h.task.ID, secondTask)
					handoffCallbackDone(t, h.petDeskFixture, second.ID)
					handoffWant(t, h.petDeskFixture, h.task.ID, "second Turn over, first callback held",
						state(true, secondAgent, secondTask, secondRoundEnd, secondTurn, firstInput, "processed")...)
					h.gate.let()
					handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
				}
				handoffWant(t, h.petDeskFixture, h.task.ID, "final",
					state(false, secondAgent, secondTask, secondRoundEnd, secondTurn, firstDone, "processed")...)
				if first, second := h.executions("first input"), h.executions("second input"); first != 1 || second != 1 {
					t.Fatalf("executions first=%d second=%d, want 1 and 1", first, second)
				}
			})
		}
	}
}

// handoffLiveClaim makes the running first Turn claim the queued message
// through its live inbox without confirming it.
func (h *handoffFixture) handoffLiveClaim(t *testing.T, content string) {
	t.Helper()
	running, err := h.database.Turn(h.ctx, h.first.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.database.Task(h.ctx, h.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := turnLiveInbox{service: h.service, task: task, turn: running}.Claim(h.ctx)
	if err != nil || len(batch.IDs) != 1 || !strings.Contains(batch.Text, content) {
		t.Fatalf("live claim=%v %v", batch.IDs, err)
	}
}

// The owner stops a Round and sends a new message, before or after the
// stopped Turn has stored its terminal row. Stop cancels the input queued
// for that Round, including a live claim the stopped Turn never confirmed:
// its callback returns that claim to the queue of the closed Round, where
// the scheduler cancels it and goes on to the new message behind it. The new
// message opens the next Round and runs once, with no further message and
// no restart. (Before the scheduler read the queue again after such a
// cancel, the "live-claim/before-settle" case left the new message pending
// with no Turn.)
func TestSchedulingHandoffInputAfterStop(t *testing.T) {
	for _, liveClaim := range []bool{false, true} {
		for _, at := range []string{"before-settle", "after-settle"} {
			name := "no-live-claim/" + at
			if liveClaim {
				name = "live-claim/" + at
			}
			t.Run(name, func(t *testing.T) {
				h := handoffStart(t, nil, "interruptTurn", "")
				if queued := h.submit(t, "queued input"); queued.ID != "" {
					t.Fatalf("queued input started Turn %s", queued.ID)
				}
				queuedAtStop := `inbox "queued input"=cancelled round1 turn0`
				if liveClaim {
					h.handoffLiveClaim(t, "queued input")
					queuedAtStop = `inbox "queued input"=claimed_in_turn round1 turn0`
				}
				if err := h.service.InterruptRound(h.ctx, h.first.RoundID); err != nil {
					t.Fatal(err)
				}
				h.gate.wait(t, "the stopped Turn's settlement")
				handoffWant(t, h.petDeskFixture, h.task.ID, "stop accepted, Turn not settled",
					"task=active", "main=running",
					`round1=interrupted pending="interrupt"`,
					"turn1=running round1",
					`inbox "first input"=cancelled round1 turn1`,
					queuedAtStop)
				nextRun := handoffNext(t, h.ex, "next reply", nil)
				var next domain.Turn
				if at == "before-settle" {
					if next = h.submit(t, "after stop"); next.ID != "" {
						t.Fatalf("new input started Turn %s beside the stopped Turn", next.ID)
					}
					h.gate.let()
					handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
				} else {
					h.gate.let()
					handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
					handoffWant(t, h.petDeskFixture, h.task.ID, "stopped Turn settled, nothing queued",
						"task=waiting_user", "main=interrupted",
						`round1=interrupted pending=""`,
						"turn1=interrupted round1",
						`inbox "first input"=cancelled round1 turn1`,
						`inbox "queued input"=cancelled round1 turn0`)
					if next = h.submit(t, "after stop"); next.ID == "" {
						t.Fatal("new input after the stop settled did not start a Turn")
					}
				}
				// The stopped Turn's callback is over, and nothing else is
				// going to look at the queue: the Turn for the new input has
				// to exist by now.
				if state := handoffState(t, h.petDeskFixture, h.task.ID); !strings.Contains(state, "\nturn2=") {
					t.Fatalf("the new input has no Turn once the stopped Turn's callback ended:\n%s", state)
				}
				nextID := petWorkStarted(t, nextRun.started, "the Turn for the new input")
				if next.ID != "" && next.ID != nextID {
					t.Fatalf("executor ran %s, submit reported %s", nextID, next.ID)
				}
				handoffWant(t, h.petDeskFixture, h.task.ID, "new input running, stale claim not revived",
					"task=active", "main=running",
					`round1=interrupted pending=""`,
					`round2=running pending=""`,
					"turn1=interrupted round1",
					"turn2=running round2",
					`inbox "first input"=cancelled round1 turn1`,
					`inbox "queued input"=cancelled round1 turn0`,
					`inbox "after stop"=claimed round2 turn2`)
				nextRun.finish()
				waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
				handoffCallbackDone(t, h.petDeskFixture, nextID)
				handoffWant(t, h.petDeskFixture, h.task.ID, "final",
					"task=waiting_user", "main=idle",
					`round1=interrupted pending=""`,
					`round2=completed pending=""`,
					"turn1=interrupted round1",
					"turn2=succeeded round2",
					`inbox "first input"=cancelled round1 turn1`,
					`inbox "queued input"=cancelled round1 turn0`,
					`inbox "after stop"=processed round2 turn2`)
				if first, queued, next := h.executions("first input"), h.executions("queued input"), h.executions("after stop"); first != 1 || queued != 0 || next != 1 {
					t.Fatalf("executions first=%d queued=%d next=%d, want 1, 0 and 1", first, queued, next)
				}
			})
		}
	}
}

// Pending rows of two closed Rounds sit in front of a new message. The one
// scheduler call made by that message's submit cancels both Rounds'
// leftovers, in order, and starts the Turn for the new message. Input that a
// closed Round already ran is not run again.
func TestSchedulingHandoffConsecutiveClosedRounds(t *testing.T) {
	h := handoffStart(t, nil, "", "")
	h.firstRun.finish()
	handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
	second := h.submit(t, "second input")
	if second.ID == "" || second.RoundID == h.first.RoundID {
		t.Fatalf("second input: turn=%q round=%q", second.ID, second.RoundID)
	}
	waitForTurn(t, h.database, second.ID, domain.TurnSucceeded)
	handoffCallbackDone(t, h.petDeskFixture, second.ID)
	waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
	// Leftovers as a crash or a late requeue would leave them: pending again,
	// no longer owned by a batch, in Rounds that are already closed.
	db := petWorkRaw(t, h.petDeskFixture)
	result, err := db.Exec(`UPDATE agent_inbox SET status='pending',batch_id='',claimed_at='',processed_at='' WHERE task_id=?`, h.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rows, _ := result.RowsAffected(); rows != 2 {
		t.Fatalf("returned %d inbox rows to pending, want 2", rows)
	}
	db.Close()
	handoffWant(t, h.petDeskFixture, h.task.ID, "leftovers of two closed Rounds",
		"task=waiting_user", "main=idle",
		`round1=completed pending=""`,
		`round2=completed pending=""`,
		"turn1=succeeded round1",
		"turn2=succeeded round2",
		`inbox "first input"=pending round1 turn0`,
		`inbox "second input"=pending round2 turn0`)
	thirdRun := handoffNext(t, h.ex, "third reply", nil)
	third := h.submit(t, "third input")
	if third.ID == "" {
		t.Fatal("the submit that met two closed Rounds' leftovers did not start its Turn")
	}
	if id := petWorkStarted(t, thirdRun.started, "third Turn"); id != third.ID {
		t.Fatalf("executor ran %s, want %s", id, third.ID)
	}
	handoffWant(t, h.petDeskFixture, h.task.ID, "third Turn running",
		"task=active", "main=running",
		`round1=completed pending=""`,
		`round2=completed pending=""`,
		`round3=running pending=""`,
		"turn1=succeeded round1",
		"turn2=succeeded round2",
		"turn3=running round3",
		`inbox "first input"=cancelled round1 turn0`,
		`inbox "second input"=cancelled round2 turn0`,
		`inbox "third input"=claimed round3 turn3`)
	thirdRun.finish()
	waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
	handoffCallbackDone(t, h.petDeskFixture, third.ID)
	handoffWant(t, h.petDeskFixture, h.task.ID, "final",
		"task=waiting_user", "main=idle",
		`round1=completed pending=""`,
		`round2=completed pending=""`,
		`round3=completed pending=""`,
		"turn1=succeeded round1",
		"turn2=succeeded round2",
		"turn3=succeeded round3",
		`inbox "first input"=cancelled round1 turn0`,
		`inbox "second input"=cancelled round2 turn0`,
		`inbox "third input"=processed round3 turn3`)
	if first, second, third := h.executions("first input"), h.executions("second input"), h.executions("third input"); first != 1 || second != 1 || third != 1 {
		t.Fatalf("executions first=%d second=%d third=%d, want 1 each", first, second, third)
	}
}

// The cancel of a closed Round's leftover fails, or reports success without
// retiring the row. The scheduler returns the error, starts nothing and
// leaves both rows as they were; it neither runs the stale claim nor spins.
// A cancel that silently does nothing is tried twice per call, because the
// first one can miss for a legitimate reason (see
// TestSchedulingHandoffLiveClaimReturnsBetweenCancels), and never a third
// time. Once the fault is gone, concurrent scheduler calls start exactly one
// Turn for the new message, and further calls change nothing.
func TestSchedulingHandoffLeftoverCancelFailure(t *testing.T) {
	for _, fault := range []string{"abort", "ignore"} {
		t.Run(fault, func(t *testing.T) {
			h := handoffStart(t, nil, "interruptTurn", "")
			if queued := h.submit(t, "queued input"); queued.ID != "" {
				t.Fatalf("queued input started Turn %s", queued.ID)
			}
			h.handoffLiveClaim(t, "queued input")
			if err := h.service.InterruptRound(h.ctx, h.first.RoundID); err != nil {
				t.Fatal(err)
			}
			h.gate.wait(t, "the stopped Turn's settlement")
			// The stop has done its own cancels. From here every inbox
			// cancel fails, or is skipped without an error.
			db := petWorkRaw(t, h.petDeskFixture)
			action, wantErr := "RAISE(ABORT,'injected cancel failure')", "injected cancel failure"
			if fault == "ignore" {
				action, wantErr = "RAISE(IGNORE)", "of a closed round is still pending after"
			}
			// The trigger also records every attempt. An aborted statement
			// takes its record with it, so only the silent fault is counted.
			if _, err := db.Exec(`CREATE TABLE handoff_cancel_attempts (inbox_id TEXT NOT NULL)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`CREATE TRIGGER handoff_cancel_fault BEFORE UPDATE OF status ON agent_inbox
				WHEN NEW.status='cancelled' BEGIN
					INSERT INTO handoff_cancel_attempts VALUES (OLD.id);
					SELECT ` + action + `;
				END`); err != nil {
				t.Fatal(err)
			}
			wantAttempts := func(at string, calls int) {
				t.Helper()
				want := 0
				if fault == "ignore" {
					want = 2 * calls
				}
				var got int
				if err := db.QueryRow(`SELECT COUNT(*) FROM handoff_cancel_attempts`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("%s: %d recorded cancel attempts after %d scheduler calls, want %d", at, got, calls, want)
				}
			}
			nextRun := handoffNext(t, h.ex, "next reply", nil)
			if next := h.submit(t, "after stop"); next.ID != "" {
				t.Fatalf("new input started Turn %s beside the stopped Turn", next.ID)
			}
			h.gate.let()
			handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
			blocked := []string{
				"task=active", "main=interrupted",
				`round1=interrupted pending=""`,
				`round2=running pending=""`,
				"turn1=interrupted round1",
				`inbox "first input"=cancelled round1 turn1`,
				`inbox "queued input"=pending round1 turn0`,
				`inbox "after stop"=pending round2 turn0`,
			}
			handoffWant(t, h.petDeskFixture, h.task.ID, "cancel fault during the stopped Turn's callback", blocked...)
			wantAttempts("the stopped Turn's callback", 1)
			for call := 1; call <= 2; call++ {
				turn, started, err := h.service.scheduleAgent(h.ctx, h.task.ID, "main")
				if err == nil || !strings.Contains(err.Error(), wantErr) || started || turn.ID != "" {
					t.Fatalf("scheduler call %d under the fault: turn=%q started=%t err=%v", call, turn.ID, started, err)
				}
				handoffWant(t, h.petDeskFixture, h.task.ID, fmt.Sprintf("scheduler call %d under the fault", call), blocked...)
				wantAttempts(fmt.Sprintf("scheduler call %d under the fault", call), 1+call)
			}
			// The group maintenance loop reaches the scheduler through this
			// entry and retries on its next tick when it gets an error.
			if err := h.service.ScheduleChannelGroupInbox(h.ctx, h.task.ID); err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("group scheduling entry under the fault: %v", err)
			}
			handoffWant(t, h.petDeskFixture, h.task.ID, "group scheduling entry under the fault", blocked...)
			wantAttempts("group scheduling entry under the fault", 4)
			if _, err := db.Exec(`DROP TRIGGER handoff_cancel_fault`); err != nil {
				t.Fatal(err)
			}
			db.Close()
			const schedulers = 6
			var wait sync.WaitGroup
			var startedCalls atomic.Int32
			begin := make(chan struct{})
			for i := 0; i < schedulers; i++ {
				wait.Add(1)
				go func() {
					defer wait.Done()
					<-begin
					if i%2 == 1 {
						if err := h.service.ScheduleChannelGroupInbox(h.ctx, h.task.ID); err != nil {
							t.Errorf("group scheduling entry %d after the fault: %v", i, err)
						}
						return
					}
					_, started, err := h.service.scheduleAgent(h.ctx, h.task.ID, "main")
					if err != nil {
						t.Errorf("scheduler %d after the fault: %v", i, err)
					}
					if started {
						startedCalls.Add(1)
					}
				}()
			}
			close(begin)
			wait.Wait()
			// Half of the calls went through the group entry, which does not
			// report whether it started the Turn.
			if started := startedCalls.Load(); started > 1 {
				t.Fatalf("%d of %d concurrent scheduler calls started a Turn, want at most 1", started, schedulers)
			}
			nextID := petWorkStarted(t, nextRun.started, "the Turn for the new input")
			handoffWant(t, h.petDeskFixture, h.task.ID, "new input running",
				"task=active", "main=running",
				`round1=interrupted pending=""`,
				`round2=running pending=""`,
				"turn1=interrupted round1",
				"turn2=running round2",
				`inbox "first input"=cancelled round1 turn1`,
				`inbox "queued input"=cancelled round1 turn0`,
				`inbox "after stop"=claimed round2 turn2`)
			nextRun.finish()
			waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
			handoffCallbackDone(t, h.petDeskFixture, nextID)
			final := []string{
				"task=waiting_user", "main=idle",
				`round1=interrupted pending=""`,
				`round2=completed pending=""`,
				"turn1=interrupted round1",
				"turn2=succeeded round2",
				`inbox "first input"=cancelled round1 turn1`,
				`inbox "queued input"=cancelled round1 turn0`,
				`inbox "after stop"=processed round2 turn2`,
			}
			handoffWant(t, h.petDeskFixture, h.task.ID, "final", final...)
			if turn, started, err := h.service.scheduleAgent(h.ctx, h.task.ID, "main"); err != nil || started || turn.ID != "" {
				t.Fatalf("scheduler call with nothing queued: turn=%q started=%t err=%v", turn.ID, started, err)
			}
			handoffWant(t, h.petDeskFixture, h.task.ID, "after a scheduler call with nothing queued", final...)
			if first, queued, next := h.executions("first input"), h.executions("queued input"), h.executions("after stop"); first != 1 || queued != 0 || next != 1 {
				t.Fatalf("executions first=%d queued=%d next=%d, want 1, 0 and 1", first, queued, next)
			}
		})
	}
}

// handoffHoldQueueRead stops the scheduler just before a read of the pending
// inbox, once armed: after everything its previous pass wrote and before the
// next pass sees the queue. It uses the store's statement observer, which
// only reaches Stores opened while it is installed, so call it before the
// fixture is built and call the returned function right after.
func handoffHoldQueueRead(t *testing.T) (gate *handoffGate, arm func(), installed func()) {
	t.Helper()
	gate = &handoffGate{reached: make(chan struct{}), open: make(chan struct{})}
	var armed atomic.Bool
	store.SetSQLQueryObserverForTest(func(query string) {
		if !armed.Load() || !strings.Contains(query, "target_agent_id=? AND status='pending'") {
			return
		}
		var pcs [32]uintptr
		frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
		for {
			frame, more := frames.Next()
			if strings.HasSuffix(frame.Function, "(*Service).scheduleAgentOnce") {
				if armed.CompareAndSwap(true, false) {
					close(gate.reached)
					<-gate.open
				}
				return
			}
			if !more {
				return
			}
		}
	})
	t.Cleanup(func() { store.SetSQLQueryObserverForTest(nil) })
	t.Cleanup(gate.let)
	return gate, func() { armed.Store(true) }, func() { store.SetSQLQueryObserverForTest(nil) }
}

// A scheduler call reads a queued message while its Round's Turn is still
// running. Before the call looks for an active Turn, that Turn claims the
// message live and the owner stops the Round; the Turn stores its terminal
// row, and the owner sends a new message. The call now finds no active Turn
// and a closed Round at the head of its stale snapshot. Its cancel changes
// nothing, because the message is still claimed in the stopped Turn. Then
// the stopped Turn's callback returns the claim to the queue, and the call
// reads the same message at the head a second time.
//
// That second sighting is progress, not a stuck queue: the second cancel
// retires the message, and the same call goes on to start the new message.
// (Reporting "still pending after its cancel" at this point was wrong: the
// first cancel never had the row to cancel.)
func TestSchedulingHandoffLiveClaimReturnsBetweenCancels(t *testing.T) {
	read, armRead, installed := handoffHoldQueueRead(t)
	h := handoffStart(t, nil, "afterTurnTerminal", "", "interruptTurn")
	installed()
	if queued := h.submit(t, "queued input"); queued.ID != "" {
		t.Fatalf("queued input started Turn %s", queued.ID)
	}
	// Stop the next scheduler pass between its read of the queue and its
	// look for an active Turn.
	snapshot := &handoffGate{reached: make(chan struct{}), open: make(chan struct{})}
	t.Cleanup(snapshot.let)
	h.service.scheduleSnapshotHook = func() {
		h.service.scheduleSnapshotHook = nil
		close(snapshot.reached)
		<-snapshot.open
	}
	type scheduled struct {
		turn    domain.Turn
		started bool
		err     error
	}
	call := make(chan scheduled, 1)
	go func() {
		turn, started, err := h.service.scheduleAgent(h.ctx, h.task.ID, "main")
		call <- scheduled{turn, started, err}
	}()
	snapshot.wait(t, "the scheduler's snapshot of the queue")
	handoffWant(t, h.petDeskFixture, h.task.ID, "scheduler holds a snapshot with the queued message",
		"task=active", "main=running",
		`round1=running pending=""`,
		"turn1=running round1",
		`inbox "first input"=claimed round1 turn1`,
		`inbox "queued input"=pending round1 turn0`)
	h.handoffLiveClaim(t, "queued input")
	h.interruptBeforeCommit(t)
	h.gate.wait(t, "the stopped Turn's callback")
	nextRun := handoffNext(t, h.ex, "next reply", nil)
	// The new message is stored at once; its own scheduler call then waits
	// behind the one held above.
	submitted := make(chan error, 1)
	go func() {
		_, err := h.service.SubmitMessage(h.ctx, h.task.ID, "after stop")
		submitted <- err
	}()
	waitRoundReceipt(t, "the new input in the queue", func() bool {
		return strings.Contains(handoffState(t, h.petDeskFixture, h.task.ID), `inbox "after stop"=pending round2 turn0`)
	})
	stopped := []string{
		"task=active", "main=running",
		`round1=interrupted pending="interrupt"`,
		`round2=running pending=""`,
		"turn1=interrupted round1",
		`inbox "first input"=cancelled round1 turn1`,
		`inbox "queued input"=claimed_in_turn round1 turn0`,
		`inbox "after stop"=pending round2 turn0`,
	}
	handoffWant(t, h.petDeskFixture, h.task.ID, "Turn stopped, claim not returned yet", stopped...)
	armRead()
	snapshot.let()
	read.wait(t, "the scheduler's second read of the queue")
	handoffWant(t, h.petDeskFixture, h.task.ID, "first cancel found nothing to cancel", stopped...)
	h.gate.let()
	waitRoundReceipt(t, "the callback returning the live claim", func() bool {
		return strings.Contains(handoffState(t, h.petDeskFixture, h.task.ID), `inbox "queued input"=pending round1 turn0`)
	})
	read.let()
	var result scheduled
	select {
	case result = <-call:
	case <-time.After(10 * time.Second):
		t.Fatal("the scheduler call did not return")
	}
	if result.err != nil || !result.started || result.turn.ID == "" {
		t.Fatalf("scheduler call that met the returned claim: turn=%q started=%t err=%v, want the new input's Turn", result.turn.ID, result.started, result.err)
	}
	if id := petWorkStarted(t, nextRun.started, "the Turn for the new input"); id != result.turn.ID {
		t.Fatalf("executor ran %s, want %s", id, result.turn.ID)
	}
	select {
	case err := <-submitted:
		if err != nil {
			t.Fatalf("submit of the new input: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the submit of the new input did not return")
	}
	handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
	handoffWant(t, h.petDeskFixture, h.task.ID, "new input running, returned claim cancelled",
		"task=active",
		`round1=interrupted pending=""`,
		`round2=running pending=""`,
		"turn1=interrupted round1",
		"turn2=running round2",
		`inbox "first input"=cancelled round1 turn1`,
		`inbox "queued input"=cancelled round1 turn0`,
		`inbox "after stop"=claimed round2 turn2`)
	nextRun.finish()
	waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
	handoffCallbackDone(t, h.petDeskFixture, result.turn.ID)
	handoffWant(t, h.petDeskFixture, h.task.ID, "final",
		"task=waiting_user", "main=idle",
		`round1=interrupted pending=""`,
		`round2=completed pending=""`,
		"turn1=interrupted round1",
		"turn2=succeeded round2",
		`inbox "first input"=cancelled round1 turn1`,
		`inbox "queued input"=cancelled round1 turn0`,
		`inbox "after stop"=processed round2 turn2`)
	if first, queued, next := h.executions("first input"), h.executions("queued input"), h.executions("after stop"); first != 1 || queued != 0 || next != 1 {
		t.Fatalf("executions first=%d queued=%d next=%d, want 1, 0 and 1", first, queued, next)
	}
}

// The process stops right after a Turn committed its terminal row, before
// the callback ran. Startup recovery must close the finished Turn's claimed
// inbox batch as processed, must not run that Turn's input again, must run
// input still queued behind it exactly once, and a second start must change
// nothing. (This was known gap D3: the finished Turn's row stayed claimed.)
func TestSchedulingHandoffRestartAtTerminalCommit(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%t", queued), func(t *testing.T) {
			h := handoffStart(t, nil, "afterTurnTerminal", "")
			image := []string{
				"task=active", "main=running",
				`round1=running pending=""`,
				"turn1=succeeded round1",
				`inbox "first input"=claimed round1 turn1`,
			}
			recovered := []string{
				"task=waiting_user", "main=idle",
				`round1=completed pending=""`,
				"turn1=succeeded round1",
				`inbox "first input"=processed round1 turn1`,
			}
			wantSecond := 0
			if queued {
				if turn := h.submit(t, "second input"); turn.ID != "" {
					t.Fatalf("queued input started Turn %s", turn.ID)
				}
				wantSecond = 1
				image = append(image, `inbox "second input"=pending round1 turn0`)
				recovered = []string{
					"task=waiting_user", "main=idle",
					`round1=completed pending=""`,
					"turn1=succeeded round1",
					"turn2=succeeded round1",
					`inbox "first input"=processed round1 turn1`,
					`inbox "second input"=processed round1 turn2`,
				}
			}
			h.firstRun.finish()
			h.gate.wait(t, "the first Turn's terminal callback")
			crash := snapshotRoundTask(t, h.petDeskFixture)
			h.gate.let()
			waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
			firstBefore, secondBefore := h.executions("first input"), h.executions("second input")

			h.databasePath = crash
			petWorkRestartAfterNote(t, h.petDeskFixture, h.ex)
			handoffWant(t, h.petDeskFixture, h.task.ID, "crash image", image...)
			for start := 1; start <= 2; start++ {
				if start == 2 {
					petWorkRestartAfterNote(t, h.petDeskFixture, h.ex)
				}
				if _, err := h.database.RecoverInterrupted(h.ctx, h.now.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				if err := h.service.ResumePending(h.ctx); err != nil {
					t.Fatal(err)
				}
				waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
				handoffWant(t, h.petDeskFixture, h.task.ID, fmt.Sprintf("after start %d", start), recovered...)
				if first, second := h.executions("first input")-firstBefore, h.executions("second input")-secondBefore; first != 0 || second != wantSecond {
					t.Fatalf("start %d repeated work: first=+%d second=+%d, want +0 and +%d", start, first, second, wantSecond)
				}
			}
		})
	}
}

// Completing a Task is refused while a Turn runs and while queued input is
// still waiting to run in an open Round (including between a Turn's terminal
// row and its callback). Queued input stays pending and runs when the callback
// proceeds; only after it finishes is completion accepted, after which later
// input is rejected without writing anything and reopening accepts input again.
// (This was known gap D4: completion succeeded at the terminal commit and left
// the queued input stranded.)
func TestSchedulingHandoffCompleteAndReopen(t *testing.T) {
	h := handoffStart(t, nil, "afterTurnTerminal", "")
	if queued := h.submit(t, "second input"); queued.ID != "" {
		t.Fatalf("queued input started Turn %s", queued.ID)
	}
	if err := h.service.CompleteTask(h.ctx, h.task.ID); !errors.Is(err, store.ErrActiveTurn) {
		t.Fatalf("completing a Task with a running Turn: err=%v, want ErrActiveTurn", err)
	}
	h.firstRun.finish()
	h.gate.wait(t, "the first Turn's terminal callback")
	if err := h.service.CompleteTask(h.ctx, h.task.ID); !errors.Is(err, store.ErrPendingInbox) {
		t.Fatalf("completion at terminal commit with queued input: err=%v, want ErrPendingInbox", err)
	}
	// Pet completion through the review-decision path hits the same guard and
	// must neither complete the Task nor persist its audit declaration.
	if _, err := h.service.UpdateOwnerPetSettings(h.ctx, PetSettingsInput{
		Enabled: true, ChatModelID: h.model.ID, Actions: []string{"walk"},
		IdleMinutes: 5, QuietStart: 22, QuietEnd: 8, HourlyLimit: 2,
		AllowViewTasks: boolPointer(true), AllowCreateTasks: boolPointer(true),
		AllowCreateWorkspaces: boolPointer(true), AllowMessageTasks: boolPointer(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.PetCompleteTaskWithDecision(h.ctx, h.task.ID, "skipped", "不得绕过待执行输入", ""); !errors.Is(err, store.ErrPendingInbox) {
		t.Fatalf("pet completion with queued input: err=%v, want ErrPendingInbox", err)
	}
	if stored, err := h.database.Task(h.ctx, h.task.ID); err != nil || stored.Status != domain.TaskActive || stored.ReviewDecision != "" {
		t.Fatalf("refused completion mutated Task: status=%s decision=%q err=%v", stored.Status, stored.ReviewDecision, err)
	}
	handoffWant(t, h.petDeskFixture, h.task.ID, "refused completion keeps queued input intact",
		"task=active", "main=running",
		`round1=running pending=""`,
		"turn1=succeeded round1",
		`inbox "first input"=claimed round1 turn1`,
		`inbox "second input"=pending round1 turn0`)
	secondRun := handoffNext(t, h.ex, "second reply", nil)
	h.gate.let()
	if id := petWorkStarted(t, secondRun.started, "second Turn"); id == "" {
		t.Fatal("queued input did not start a second Turn after completion was refused")
	}
	handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
	secondRun.finish()
	waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
	turns, err := h.database.ListTurns(h.ctx, h.task.ID)
	if err != nil || len(turns) != 2 {
		t.Fatalf("turns=%d err=%v, want 2", len(turns), err)
	}
	handoffCallbackDone(t, h.petDeskFixture, turns[1].ID)
	settled := []string{
		`round1=completed pending=""`,
		"turn1=succeeded round1",
		"turn2=succeeded round1",
		`inbox "first input"=processed round1 turn1`,
		`inbox "second input"=processed round1 turn2`,
	}
	handoffWant(t, h.petDeskFixture, h.task.ID, "queued input finished before completion",
		append([]string{"task=waiting_user", "main=idle"}, settled...)...)
	if err := h.service.CompleteTask(h.ctx, h.task.ID); err != nil {
		t.Fatalf("completion after queued input finished: %v", err)
	}
	handoffWant(t, h.petDeskFixture, h.task.ID, "completed",
		append([]string{"task=completed", "main=idle"}, settled...)...)
	if turn, err := h.service.SubmitMessage(h.ctx, h.task.ID, "third input"); err == nil || !strings.Contains(err.Error(), "task is completed") {
		t.Fatalf("input to a completed Task: turn=%q err=%v", turn.ID, err)
	}
	draft := h.petDeskFixture.task("handoff-draft", domain.TaskDraft, time.Hour)
	if turn, err := h.service.SubmitMessage(h.ctx, draft.ID, "draft input"); err == nil {
		t.Fatalf("input to a draft Task started Turn %q", turn.ID)
	}
	handoffWant(t, h.petDeskFixture, draft.ID, "rejected draft input wrote nothing", "task=draft", "main=idle")
	handoffWant(t, h.petDeskFixture, h.task.ID, "rejected input wrote nothing",
		append([]string{"task=completed", "main=idle"}, settled...)...)
	if err := h.service.ReopenTask(h.ctx, h.task.ID); err != nil {
		t.Fatal(err)
	}
	handoffWant(t, h.petDeskFixture, h.task.ID, "reopened",
		append([]string{"task=waiting_user", "main=idle"}, settled...)...)
	fourthRun := handoffNext(t, h.ex, "fourth reply", nil)
	fourth := h.submit(t, "fourth input")
	if fourth.ID == "" || fourth.RoundID == h.first.RoundID {
		t.Fatalf("input after reopen: turn=%q round=%q (first round=%q)", fourth.ID, fourth.RoundID, h.first.RoundID)
	}
	if id := petWorkStarted(t, fourthRun.started, "fourth Turn"); id != fourth.ID {
		t.Fatalf("executor ran %s, want %s", id, fourth.ID)
	}
	fourthRun.finish()
	waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
	handoffCallbackDone(t, h.petDeskFixture, fourth.ID)
	handoffWant(t, h.petDeskFixture, h.task.ID, "final",
		"task=waiting_user", "main=idle",
		`round1=completed pending=""`,
		`round2=completed pending=""`,
		"turn1=succeeded round1",
		"turn2=succeeded round1",
		"turn3=succeeded round2",
		`inbox "first input"=processed round1 turn1`,
		`inbox "second input"=processed round1 turn2`,
		`inbox "fourth input"=processed round2 turn3`)
	if first, second, third, fourthCount := h.executions("first input"), h.executions("second input"), h.executions("third input"), h.executions("fourth input"); first != 1 || second != 1 || third != 0 || fourthCount != 1 {
		t.Fatalf("executions first=%d second=%d third=%d fourth=%d, want 1, 1, 0 and 1", first, second, third, fourthCount)
	}
}

// An unconfirmed live-inbox claim held by a Turn that has just written its
// terminal row will be requeued by afterTurnTerminal in the same open Round.
// Completion in that window must also be refused so the message is not
// stranded after the callback returns it to pending.
func TestSchedulingHandoffCompleteRefusesUnconfirmedLiveClaim(t *testing.T) {
	h := handoffStart(t, nil, "afterTurnTerminal", "")
	if queued := h.submit(t, "second input"); queued.ID != "" {
		t.Fatalf("queued input started Turn %s", queued.ID)
	}
	h.handoffLiveClaim(t, "second input")
	h.firstRun.finish()
	h.gate.wait(t, "the first Turn's terminal callback")
	if err := h.service.CompleteTask(h.ctx, h.task.ID); !errors.Is(err, store.ErrPendingInbox) {
		t.Fatalf("completion with unconfirmed live claim: err=%v, want ErrPendingInbox", err)
	}
	secondRun := handoffNext(t, h.ex, "second reply", nil)
	h.gate.let()
	if id := petWorkStarted(t, secondRun.started, "second Turn"); id == "" {
		t.Fatal("requeued live claim did not start a second Turn")
	}
	handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
	secondRun.finish()
	waitForTask(t, h.database, h.task.ID, domain.TaskWaitingUser)
	turns, err := h.database.ListTurns(h.ctx, h.task.ID)
	if err != nil || len(turns) != 2 {
		t.Fatalf("turns=%d err=%v, want 2", len(turns), err)
	}
	handoffCallbackDone(t, h.petDeskFixture, turns[1].ID)
	if err := h.service.CompleteTask(h.ctx, h.task.ID); err != nil {
		t.Fatalf("completion after requeued live claim finished: %v", err)
	}
	handoffWant(t, h.petDeskFixture, h.task.ID, "final",
		"task=completed", "main=idle",
		`round1=completed pending=""`,
		"turn1=succeeded round1",
		"turn2=succeeded round1",
		`inbox "first input"=processed round1 turn1`,
		`inbox "second input"=processed round1 turn2`)
	if first, second := h.executions("first input"), h.executions("second input"); first != 1 || second != 1 {
		t.Fatalf("executions first=%d second=%d, want 1 and 1", first, second)
	}
}

// CompleteTask and SubmitMessage racing on a waiting_user Task must strictly
// choose one outcome per round: either completion wins and the message is
// rejected without writing anything, or the message wins, completion is
// refused, and the message executes once.
func TestSchedulingHandoffCompleteAndSubmitRace(t *testing.T) {
	const iterations = 12
	executor := &handoffCountingExecutor{taskID: "handoff"}
	f := newPetDeskFixtureWithExecutor(t, executor)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	task := f.task("handoff", domain.TaskWaitingUser, time.Hour)
	for i := 0; i < iterations; i++ {
		content := fmt.Sprintf("race-submit-%d", i)
		start := make(chan struct{})
		var wg sync.WaitGroup
		var completeErr, submitErr error
		var turn domain.Turn
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			completeErr = f.service.CompleteTask(f.ctx, task.ID)
		}()
		go func() {
			defer wg.Done()
			<-start
			turn, submitErr = f.service.SubmitMessage(f.ctx, task.ID, content)
		}()
		close(start)
		wg.Wait()

		switch {
		case completeErr == nil:
			if submitErr == nil || !strings.Contains(submitErr.Error(), "task is completed") {
				t.Fatalf("iteration %d: complete won but submit turn=%q err=%v", i, turn.ID, submitErr)
			}
			stored, err := f.database.Task(f.ctx, task.ID)
			if err != nil || stored.Status != domain.TaskCompleted {
				t.Fatalf("iteration %d: complete won but status=%s err=%v", i, stored.Status, err)
			}
			if pending, err := f.database.PendingInboxCount(f.ctx, task.ID); err != nil || pending != 0 {
				t.Fatalf("iteration %d: completed task has pending=%d err=%v", i, pending, err)
			}
			if err := f.service.ReopenTask(f.ctx, task.ID); err != nil {
				t.Fatalf("iteration %d: reopen failed: %v", i, err)
			}
		case submitErr == nil:
			if completeErr == nil {
				t.Fatalf("iteration %d: both complete and submit succeeded", i)
			}
			if !errors.Is(completeErr, store.ErrPendingInbox) && !errors.Is(completeErr, store.ErrActiveTurn) && !strings.Contains(completeErr.Error(), "task status changed concurrently") {
				t.Fatalf("iteration %d: unexpected complete error when submit won: %v", i, completeErr)
			}
			waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
			if turn.ID != "" {
				handoffCallbackDone(t, f, turn.ID)
			}
			stored, err := f.database.Task(f.ctx, task.ID)
			if err != nil || stored.Status != domain.TaskWaitingUser {
				t.Fatalf("iteration %d: after submit won, status=%s err=%v", i, stored.Status, err)
			}
			if pending, err := f.database.PendingInboxCount(f.ctx, task.ID); err != nil || pending != 0 {
				t.Fatalf("iteration %d: pending=%d after submit finished, err=%v", i, pending, err)
			}
			prompts, _ := executor.requestHistory()
			var executed int
			for _, p := range prompts {
				executed += strings.Count(p, content)
			}
			if executed != 1 {
				t.Fatalf("iteration %d: message %q executed %d times, want 1", i, content, executed)
			}
		default:
			t.Fatalf("iteration %d: both failed: completeErr=%v submitErr=%v", i, completeErr, submitErr)
		}
	}
	if err := f.service.CompleteTask(f.ctx, task.ID); err != nil {
		t.Fatalf("final CompleteTask after race loop: %v", err)
	}
}

// handoffCountingExecutor records how many Turns of one Task execute at the
// same time and which prompts they received.
type handoffCountingExecutor struct {
	stubExecutor
	taskID       string
	active, peak atomic.Int32
	calls        atomic.Int32
}

func (e *handoffCountingExecutor) Execute(ctx context.Context, req ExecutionRequest, emit func(ExecutionEvent)) (ExecutionResult, error) {
	if req.Turn.TaskID == e.taskID {
		e.calls.Add(1)
		running := e.active.Add(1)
		for peak := e.peak.Load(); running > peak && !e.peak.CompareAndSwap(peak, running); peak = e.peak.Load() {
		}
		defer e.active.Add(-1)
		// Stay inside the executor long enough for a second Turn, were one
		// allowed to start, to overlap. This widens the window; no assertion
		// waits on it.
		time.Sleep(5 * time.Millisecond)
	}
	return e.stubExecutor.Execute(ctx, req, emit)
}

// Many submissions and bare scheduler calls race on one idle Task. One Main
// Turn runs at a time, every message is executed exactly once, and every
// inbox row ends processed by the Turn that claimed it.
func TestSchedulingHandoffConcurrentSubmits(t *testing.T) {
	const messages, schedulers = 8, 4
	executor := &handoffCountingExecutor{taskID: "handoff"}
	f := newPetDeskFixtureWithExecutor(t, executor)
	waitForTask(t, f.database, petTaskID, domain.TaskWaitingUser)
	task := f.task("handoff", domain.TaskWaitingUser, time.Hour)
	start := make(chan struct{})
	var wait sync.WaitGroup
	var startedBySubmit atomic.Int32
	for i := 0; i < messages; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			turn, err := f.service.SubmitMessage(f.ctx, task.ID, fmt.Sprintf("input <%02d>", i))
			if err != nil {
				t.Errorf("submit %d: %v", i, err)
			}
			if turn.ID != "" {
				startedBySubmit.Add(1)
			}
		}()
	}
	for i := 0; i < schedulers; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			if _, _, err := f.service.scheduleAgent(f.ctx, task.ID, "main"); err != nil {
				t.Errorf("schedule %d: %v", i, err)
			}
		}()
	}
	close(start)
	wait.Wait()
	// Every message is committed. The Task leaves active only when its last
	// Round closes, and a Round does not close over pending input.
	waitForTask(t, f.database, task.ID, domain.TaskWaitingUser)
	if peak := executor.peak.Load(); peak != 1 {
		t.Fatalf("%d Main Turns of one Task executed at the same time", peak)
	}
	turns, err := f.database.ListTurns(f.ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if calls := int(executor.calls.Load()); calls != len(turns) || len(turns) == 0 || len(turns) > messages {
		t.Fatalf("executor calls=%d turns=%d messages=%d", calls, len(turns), messages)
	}
	for _, turn := range turns {
		if turn.Status != domain.TurnSucceeded {
			t.Fatalf("turn %d ended %s: %s", turn.Sequence, turn.Status, turn.Error)
		}
	}
	prompts, _ := executor.requestHistory()
	for i := 0; i < messages; i++ {
		token, count := fmt.Sprintf("input <%02d>", i), 0
		for _, prompt := range prompts {
			count += strings.Count(prompt, token)
		}
		if count != 1 {
			t.Errorf("%s was delivered %d times", token, count)
		}
	}
	state := handoffState(t, f, task.ID)
	if got := strings.Count(state, "=processed "); got != messages || strings.Contains(state, "turn0") || strings.Contains(state, "=running") {
		t.Fatalf("processed=%d of %d, or unowned or open work left:\n%s", got, messages, state)
	}
	if pending, err := f.database.PendingRoundStatuses(f.ctx); err != nil || len(pending) != 0 {
		t.Fatalf("unfinished Task writes: %+v %v", pending, err)
	}
	if started := startedBySubmit.Load(); int(started) > len(turns) {
		t.Fatalf("%d submissions reported a started Turn, %d Turns exist", started, len(turns))
	}
}

// An empty claim is not sufficient reason to retry. Ignore the first
// cancellation of an unbound group message. A second pass would succeed,
// making a mistaken retry observable without hanging the test.
func TestSchedulingHandoffUnchangedGroupHead(t *testing.T) {
	h := handoffStart(t, nil, "", "")
	h.submit(t, "missing group route")
	h.submit(t, "later input")
	db := petWorkRaw(t, h.petDeskFixture)
	defer db.Close()
	if _, err := db.Exec(`UPDATE agent_inbox SET source_kind='channel_group_message'
		WHERE task_id=? AND content='missing group route' AND status='pending'`, h.task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE group_cancel_attempts(id TEXT);
		CREATE TRIGGER ignore_first_group_cancel BEFORE UPDATE OF status ON agent_inbox
		WHEN OLD.source_kind='channel_group_message' AND NEW.status='cancelled' BEGIN
			INSERT INTO group_cancel_attempts VALUES(OLD.id);
			SELECT RAISE(IGNORE) WHERE (SELECT COUNT(*) FROM group_cancel_attempts)=1;
		END`); err != nil {
		t.Fatal(err)
	}
	h.firstRun.finish()
	handoffCallbackDone(t, h.petDeskFixture, h.first.ID)
	var attempts int
	if err := db.QueryRow("SELECT COUNT(*) FROM group_cancel_attempts").Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("cancel attempts=%d, want one: %v", attempts, err)
	}
	handoffWant(t, h.petDeskFixture, h.task.ID, "unchanged group head",
		"task=active",
		`round1=running pending=""`,
		"turn1=succeeded round1",
		`inbox "first input"=processed round1 turn1`,
		`inbox "missing group route"=pending round1 turn0`,
		`inbox "later input"=pending round1 turn0`)
}
