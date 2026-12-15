package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/secrets"
	"github.com/ChinaKai/AHA2/internal/store"
)

// petWorkStatusGate holds the real status listener for one Task inside its
// handler, after the change was committed and numbered and before the
// handler reads the Task, until the gate opens.
type petWorkStatusGate struct {
	received chan struct{}
	open     chan struct{}
	opened   sync.Once
	done     chan error
}

func petWorkGateStatus(t *testing.T, f *petDeskFixture) *petWorkStatusGate {
	t.Helper()
	g := &petWorkStatusGate{received: make(chan struct{}), open: make(chan struct{}), done: make(chan error, 1)}
	var once sync.Once
	prev := f.service.petWorkInspectionHook
	f.service.petWorkInspectionHook = func(stage string) {
		if stage == "status-note" {
			once.Do(func() {
				close(g.received)
				<-g.open
			})
		}
		if prev != nil {
			prev(stage)
		}
	}
	f.service.StartPetTaskNotifications()
	t.Cleanup(g.release)
	return g
}

func (g *petWorkStatusGate) release() { g.opened.Do(func() { close(g.open) }) }

// failTask changes the followed Task to a new version that failed, the way
// petWorkFailTask does, in the background (the gated listener holds the
// writer), and waits until the listener has the change.
func (g *petWorkStatusGate) failTask(t *testing.T, f *petDeskFixture, task domain.Task) {
	t.Helper()
	f.lines(task, stallPatch("deploy", "owner", "blocked", ""))
	go func() {
		var err error
		for _, step := range [][2]domain.TaskStatus{{domain.TaskWaitingUser, domain.TaskActive}, {domain.TaskActive, domain.TaskFailed}} {
			if err = f.database.UpdateTaskStatus(f.ctx, task.ID, step[0], step[1], timeString(f.service.now().UTC()), ""); err != nil {
				break
			}
		}
		g.done <- err
	}()
	select {
	case <-g.received:
	case err := <-g.done:
		t.Fatalf("the change did not reach the listener: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the change did not reach the listener")
	}
}

// let opens the gate and waits until the change was written and handled.
func (g *petWorkStatusGate) let(t *testing.T) {
	t.Helper()
	g.release()
	select {
	case err := <-g.done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the status change did not finish")
	}
}

// waitPetWorkSeen waits until an observation numbered above seq recorded the
// item. A status note records its read in the enqueue transaction, queued or
// not, so this is where its delivery has decided.
func waitPetWorkSeen(t *testing.T, f *petDeskFixture, key string, seq int64) store.PetWorkItem {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if item := petWorkItem(t, f, key); item.SeenSeq > seq {
			return item
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no observation after %d recorded %s", seq, key)
	return store.PetWorkItem{}
}

// petWorkRaw is a second connection to the fixture's database, for reading
// rows no store method returns and for writing a crash's leftovers.
func petWorkRaw(t *testing.T, f *petDeskFixture) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", f.databasePath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return raw
}

func petWorkAutonomousWakes(t *testing.T, f *petDeskFixture) []store.PetWorkWakeResult {
	t.Helper()
	rows, err := petWorkRaw(t, f).QueryContext(f.ctx, `SELECT inbox_id,items_json FROM pet_work_wakes WHERE task_id=? AND wake_kind=? ORDER BY created_at,inbox_id`,
		petTaskID, domain.PetWakeAutonomous)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var wakes []store.PetWorkWakeResult
	for rows.Next() {
		var wake store.PetWorkWakeResult
		var itemsJSON string
		if err := rows.Scan(&wake.InboxID, &itemsJSON); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(itemsJSON), &wake.Items); err != nil {
			t.Fatal(err)
		}
		wakes = append(wakes, wake)
	}
	return wakes
}

func (f *petDeskFixture) petBrainRunsFor(device string) int {
	f.service.petBrainMu.Lock()
	defer f.service.petBrainMu.Unlock()
	return len(f.service.petBrainRuns[device])
}

// One real change of a followed Task (it runs again and fails) is read by
// an inspection and by the status listener at the same version, and the pet
// is woken for it once.
//
// note-first (1125's M1): the listener has the change; the inspection reads
// the failed Task first and stops before queuing; the note reads it second
// and its wake runs first. Whether the note's Turn is still running,
// succeeded or failed, the inspection's wake for the same version is not
// queued: no second Turn, no hourly slot, and the note's confirmation or
// backoff stands.
//
// inspection-first: the inspection reads and queues first; the note that
// reads the same version afterwards is not queued while the inspection's
// Turn runs, nor after it confirmed or backed off the version.
func TestPetWorkOneChangeWakesThePetOnce(t *testing.T) {
	for _, outcome := range []string{"running", "succeeded", "failed"} {
		t.Run("note-first/"+outcome, func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			petWorkWake(t, f, executor, "v1", "Asked the Owner.")
			advance(time.Minute)
			before, inspections := f.turnCount(t), len(petWorkAutonomousWakes(t, f))
			gate := petWorkGateStatus(t, f)
			gate.failTask(t, f, task)
			slow := petWorkPauseInspection(t, f, "enqueue", "slow")
			read := petWorkItem(t, f, key)
			if read.HandledFingerprint == read.Fingerprint {
				t.Fatalf("the inspection did not read the new version: %+v", read)
			}
			started, release := make(chan string, 1), make(chan struct{})
			reply := &petWorkTestReply{text: "Saw the failed deploy.", started: started, release: release}
			if outcome == "failed" {
				reply.err = errors.New("executor failed")
			}
			executor.next.Store(reply)
			gate.let(t)
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("the note did not wake the pet")
			}
			if outcome != "running" {
				close(release)
				if outcome == "failed" {
					waitForTask(t, f.database, petTaskID, domain.TaskFailed)
				}
				waitPetWorkIdle(t, f)
			}
			noted := petWorkItem(t, f, key)
			err := slow.finish(t)
			switch outcome {
			case "running":
				if !errors.Is(err, errPetBrainBusy) {
					t.Fatalf("the inspection while the note runs = %v", err)
				}
				close(release)
				waitPetWorkIdle(t, f)
			case "succeeded", "failed":
				// Covered is a silent skip, even with the pet Task failed
				// by the note's Turn.
				if err != nil {
					t.Fatalf("the inspection after the note = %v", err)
				}
			}
			waitPetWorkIdle(t, f)
			if got := f.turnCount(t); got != before+1 {
				t.Fatalf("one change woke the pet %d times", got-before)
			}
			if got := petWorkAutonomousWakes(t, f); len(got) != inspections {
				t.Fatalf("the inspection's wake for the noted version was queued: %+v", got)
			}
			if n := f.petBrainRunsFor("slow"); n != 0 {
				t.Fatalf("a wake that was not queued took %d hourly slots", n)
			}
			got := petWorkItem(t, f, key)
			switch outcome {
			case "failed":
				if got.Fingerprint != read.Fingerprint || got.Failures != 1 || !got.RetryAt.Equal(noted.RetryAt) || got.HandledFingerprint == got.Fingerprint {
					t.Fatalf("the note's backoff did not stand: %+v -> %+v", noted, got)
				}
			default:
				if got.Fingerprint != read.Fingerprint || got.HandledFingerprint != got.Fingerprint || got.Failures != 0 {
					t.Fatalf("the note did not confirm the version: %+v", got)
				}
				petWorkSilent(t, f, "after-the-note")
			}
		})
	}
	for _, outcome := range []string{"running", "succeeded", "failed"} {
		t.Run("inspection-first/"+outcome, func(t *testing.T) {
			f, executor := newPetWorkPollFixture(t)
			advance := petWorkClock(f)
			task := petWorkWatchedTask(t, f, "watched")
			key := "task:" + task.ID
			petWorkWake(t, f, executor, "v1", "Asked the Owner.")
			advance(time.Minute)
			before := f.turnCount(t)
			gate := petWorkGateStatus(t, f)
			gate.failTask(t, f, task)
			started, release := make(chan string, 1), make(chan struct{})
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			reply := &petWorkTestReply{text: "Saw the failed deploy.", started: started, release: release}
			if outcome == "failed" {
				reply.err = errors.New("executor failed")
			}
			executor.next.Store(reply)
			assertPetWorkPoll(t, f.service, f.ctx, "first", false)
			<-started
			if outcome != "running" {
				close(release)
				if outcome == "failed" {
					waitForTask(t, f.database, petTaskID, domain.TaskFailed)
				}
				waitPetWorkIdle(t, f)
			}
			inspected := petWorkItem(t, f, key)
			gate.let(t)
			waitPetWorkSeen(t, f, key, inspected.SeenSeq)
			if outcome == "running" {
				close(release)
			}
			waitPetWorkIdle(t, f)
			if got := f.turnCount(t); got != before+1 {
				t.Fatalf("one change woke the pet %d times", got-before)
			}
			got := petWorkItem(t, f, key)
			if got.Fingerprint != inspected.Fingerprint || (got.Failures == 1) != (outcome == "failed") ||
				(got.HandledFingerprint == got.Fingerprint) == (outcome == "failed") {
				t.Fatalf("the version the inspection showed: %+v", got)
			}
		})
	}
}

// An inspection that lists two items, one of which a status note showed
// while the inspection waited to be queued, still wakes the pet for the
// other: the message, the inbox fingerprint and the wake snapshot list only
// that one, and the hourly slot is used.
func TestPetWorkInspectionKeepsWhatTheNoteDidNotShow(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	advance := petWorkClock(f)
	a := petWorkWatchedTask(t, f, "a")
	b := petWorkWatchedTask(t, f, "b")
	keyA, keyB := "task:"+a.ID, "task:"+b.ID
	petWorkWake(t, f, executor, "v1", "Asked about both.")
	advance(time.Minute)
	f.card(b.ID, "Waiting for a second choice", nil, []string{"C or D?"}, f.now)
	gate := petWorkGateStatus(t, f)
	gate.failTask(t, f, a)
	before, inspections := f.turnCount(t), len(petWorkAutonomousWakes(t, f))
	slow := petWorkPauseInspection(t, f, "enqueue", "slow")
	if got := petWorkItem(t, f, keyB); got.HandledFingerprint == got.Fingerprint {
		t.Fatalf("B did not change: %+v", got)
	}
	noteDone := petWorkNoteTurn(t, f, executor, "Saw the failed deploy.", nil)
	gate.let(t)
	noteDone()
	executor.next.Store(&petWorkTestReply{text: "Looked at B."})
	if err := slow.finish(t); err != nil {
		t.Fatalf("the inspection: %v", err)
	}
	waitPetWorkIdle(t, f)
	if got := f.turnCount(t); got != before+2 {
		t.Fatalf("got %d Turns, want the note's and the inspection's", got-before)
	}
	prompts, _ := executor.requestHistory()
	prompt := prompts[len(prompts)-1]
	if !strings.Contains(prompt, "key="+keyB) || strings.Contains(prompt, "key="+keyA) {
		t.Fatalf("the inspection's wake must list only B:\n%s", prompt)
	}
	assistant, err := f.service.petAssistant(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if contract := strings.TrimSpace(petWakeActionContract(f.service.petUsesEnglish(f.ctx), assistant)); !strings.Contains(prompt, contract) {
		t.Fatalf("the narrowed wake lost the action rules:\n%s", prompt)
	}
	wakes := petWorkAutonomousWakes(t, f)
	if len(wakes) != inspections+1 || len(wakes[len(wakes)-1].Items) != 1 || wakes[len(wakes)-1].Items[0].Key != keyB {
		t.Fatalf("the wake snapshot: %+v", wakes)
	}
	var fingerprint string
	if err := petWorkRaw(t, f).QueryRowContext(f.ctx, `SELECT pet_work_fingerprint FROM agent_inbox WHERE id=?`, wakes[len(wakes)-1].InboxID).Scan(&fingerprint); err != nil {
		t.Fatal(err)
	}
	if fingerprint != petWorkFingerprintOf(wakes[len(wakes)-1].Items) {
		t.Fatalf("the inbox fingerprint %q is not B's", fingerprint)
	}
	if n := f.petBrainRunsFor("slow"); n != 1 {
		t.Fatalf("the inspection that woke the pet used %d hourly slots", n)
	}
	for _, key := range []string{keyA, keyB} {
		if got := petWorkItem(t, f, key); got.HandledFingerprint != got.Fingerprint {
			t.Fatalf("%s was not confirmed: %+v", key, got)
		}
	}
	petWorkSilent(t, f, "after-both")
}

// A read that fails in part is not a complete read: it neither marks a
// present item gone nor counts as one more read that found a gone item
// still gone.
func TestPetWorkPartialReadDoesNotMoveAnAbsence(t *testing.T) {
	f, task, executor := newPetWorkWakeFixture(t)
	advance := petWorkClock(f)
	key := "task:" + task.ID
	petWorkWake(t, f, executor, "before", "Waiting for the Owner.")
	present := petWorkItem(t, f, key)
	agenda := f.service.petAgendaPath(f.ctx)
	breakAgenda := func() {
		t.Helper()
		if err := os.Remove(agenda); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Mkdir(agenda, 0700); err != nil {
			t.Fatal(err)
		}
	}
	breakAgenda()
	advance(time.Minute)
	executor.next.Store(&petWorkTestReply{text: "Looked at the read failure."})
	if _, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "partial-1", IdleSeconds: 300}); err != nil {
		t.Fatalf("the first read failure: %v", err)
	}
	waitPetWorkIdle(t, f)
	if got := petWorkItem(t, f, key); !got.AbsentSince.IsZero() || got.SeenSeq != present.SeenSeq {
		t.Fatalf("a partial read touched a present item: %+v -> %+v", present, got)
	}
	// Reads recover; the Task stops being followed, so a complete read
	// finds its item gone.
	if err := os.Remove(agenda); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RemovePetTaskFollow(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	advance(2 * time.Minute)
	if _, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "complete", IdleSeconds: 300}); err != nil && !IsPetBrainSkip(err) {
		t.Fatal(err)
	}
	waitPetWorkIdle(t, f)
	gone := petWorkItem(t, f, key)
	if gone.AbsentSince.IsZero() {
		t.Fatalf("a complete read did not mark the item gone: %+v", gone)
	}
	breakAgenda()
	advance(10 * time.Minute)
	if _, err := f.service.AskOwnerPetBrain(f.ctx, PetBrainContext{DeviceID: "partial-2", IdleSeconds: 300}); err != nil && !IsPetBrainSkip(err) {
		t.Fatal(err)
	}
	waitPetWorkIdle(t, f)
	if got := petWorkItem(t, f, key); !got.AbsentSince.Equal(gone.AbsentSince) || got.SeenSeq != gone.SeenSeq {
		t.Fatalf("a partial read counted as a read that found the item gone: %+v -> %+v", gone, got)
	}
}

// 1125's S: a followed Task the pet did not create fails while the pet's
// Turn runs. Its note is claimed for injection into that Turn, the Turn
// ends, and the service dies before the Turn's inbox sweep. After the
// restart the note is delivered in a Turn of its own and settles there,
// once: a second recovery returns nothing.
func TestPetWorkNoteClaimedBeforeACrashIsDeliveredAfterRestart(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	advance := petWorkClock(f)
	busy := petWorkWatchedTask(t, f, "busy")
	watched := f.task("watched-only", domain.TaskWaitingUser, time.Hour)
	f.lifecycleTurn(watched, "main", domain.TurnSucceeded, f.now)
	if err := f.database.UpsertPetTaskWatch(f.ctx, watched.ID, "manual", f.now); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	turnID := petWorkHeldWake(t, f, executor, "busy", "Looked at "+busy.ID+".", release)
	advance(time.Minute)
	f.service.StartPetTaskNotifications()
	petWorkFailTask(t, f, watched)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if pending, err := f.database.PendingInboxCount(f.ctx, petTaskID); err == nil && pending == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the note was not queued behind the running Turn")
		}
		time.Sleep(5 * time.Millisecond)
	}
	petTask, err := f.database.Task(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := f.database.Turn(f.ctx, turnID)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := (turnLiveInbox{service: f.service, task: petTask, turn: turn}).Claim(f.ctx)
	if err != nil || len(batch.IDs) != 1 || !strings.Contains(batch.Text, watched.ID) {
		t.Fatalf("live claim = %+v, %v", batch, err)
	}
	noteID := batch.IDs[0]
	// The Turn's end is written; the process dies before the sweep.
	f.service.StopPetTaskNotifications()
	f.service.mu.Lock()
	f.service.closing = true
	f.service.mu.Unlock()
	ended := timeString(f.service.now().UTC())
	if _, err := petWorkRaw(t, f).ExecContext(f.ctx, `UPDATE turns SET status='succeeded',finished_at=? WHERE id=?`, ended, turnID); err != nil {
		t.Fatal(err)
	}

	recovered, err := f.database.RecoverInterrupted(f.ctx, f.service.now().UTC())
	if err != nil || recovered.RequeuedInboxItems != 1 {
		t.Fatalf("recovery = %+v, %v", recovered, err)
	}
	secretStore, _ := f.service.secrets.(*secrets.FileStore)
	restartedExecutor := &petWorkTestExecutor{}
	restartedExecutor.next.Store(&petWorkTestReply{text: "Saw the failed Task."})
	restarted := NewService(f.database, secretStore, restartedExecutor)
	restarted.now = f.service.now
	t.Cleanup(func() { _ = restarted.Shutdown(context.Background()) })
	before := f.turnCount(t)
	if err := restarted.ResumePending(f.ctx); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		if prompts, _ := restartedExecutor.requestHistory(); len(prompts) == 1 {
			if !strings.Contains(prompts[0], watched.ID) {
				t.Fatalf("the restarted Turn did not carry the note:\n%s", prompts[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the note was not delivered after the restart")
		}
		time.Sleep(5 * time.Millisecond)
	}
	waitPetWorkIdle(t, f)
	var status, wake string
	if err := petWorkRaw(t, f).QueryRowContext(f.ctx, `SELECT i.status,COALESCE(w.status,'') FROM agent_inbox i LEFT JOIN pet_work_wakes w ON w.inbox_id=i.id WHERE i.id=?`, noteID).
		Scan(&status, &wake); err != nil {
		t.Fatal(err)
	}
	if status != "processed" || (wake != "" && wake != store.PetWorkWakeAcknowledged) {
		t.Fatalf("the note after its Turn: inbox %s, wake %q", status, wake)
	}
	again, err := f.database.RecoverInterrupted(f.ctx, f.service.now().UTC().Add(time.Minute))
	if err != nil || again.RequeuedInboxItems != 0 {
		t.Fatalf("a second recovery = %+v, %v", again, err)
	}
	if err := restarted.ResumePending(f.ctx); err != nil {
		t.Fatal(err)
	}
	waitPetWorkIdle(t, f)
	if got := f.turnCount(t); got != before+1 {
		t.Fatalf("the note was delivered %d times", got-before)
	}
}

// A note that is not queued because another wake already shows its version
// still counts as delivered: a final note's follow is removed as usual.
func TestPetWorkCoveredNoteStillCountsAsDelivered(t *testing.T) {
	f, executor := newPetWorkPollFixture(t)
	task := petWorkWatchedTask(t, f, "watched")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	petWorkHeldWake(t, f, executor, "running", "Looked at the Task.", release)
	pending, err := f.database.PendingInboxCount(f.ctx, petTaskID)
	if err != nil {
		t.Fatal(err)
	}
	note := f.service.petTaskStatusWake(f.ctx, task.ID, "[任务动态] watched")
	if len(note.wake.Items) != 1 {
		t.Fatalf("the note lists %+v", note.wake.Items)
	}
	f.service.deliverPetTaskStatusMessage(task.ID, note, true)
	if got, err := f.database.PendingInboxCount(f.ctx, petTaskID); err != nil || got != pending {
		t.Fatalf("the covered note was queued: %d -> %d, %v", pending, got, err)
	}
	if _, err := f.database.PetTaskWatch(f.ctx, task.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the final note's follow is still there: %v", err)
	}
}
