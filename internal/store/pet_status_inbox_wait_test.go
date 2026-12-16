package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// insertPetWaitRow writes one inbox row with an explicit payload, for wakes
// the producers never write (legacy, forged or misaddressed rows).
func insertPetWaitRow(t *testing.T, database *Store, taskID, roundID, targetAgentID, sourceKind, payload string) string {
	t.Helper()
	id := domain.NewID("inbox")
	if _, err := database.db.ExecContext(context.Background(), `
		INSERT INTO agent_inbox(
			id,task_id,round_id,target_agent_id,source_agent_id,source_kind,source_turn_id,message_id,
			content,payload_json,status,batch_id,created_at,claimed_at,processed_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, taskID, roundID, targetAgentID, "aha", sourceKind, "", "",
		"row "+id, payload, "pending", "", timeString(time.Now().UTC()), "", "",
	); err != nil {
		t.Fatal(err)
	}
	return id
}

func inboxIDs(items []domain.AgentInboxItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

type petWaitRow struct {
	status, deliveredTurnID, deliveredAt, steeredAt, processedAt string
}

func readPetWaitRow(t *testing.T, database *Store, id string) petWaitRow {
	t.Helper()
	var row petWaitRow
	if err := database.db.QueryRowContext(context.Background(), `
		SELECT status,delivered_turn_id,delivered_at,steered_at,processed_at FROM agent_inbox WHERE id=?`, id,
	).Scan(&row.status, &row.deliveredTurnID, &row.deliveredAt, &row.steeredAt, &row.processedAt); err != nil {
		t.Fatal(err)
	}
	return row
}

// The pet's Main on a backend that cannot stream input reads live input only
// through inbox_wait. A status note queued in the running Turn's Round reaches
// it there in sequence with the Owner's input. Everything else keeps its rule:
// approval results, autonomous and legacy wakes, forged kinds, other Tasks,
// other Agents, other Rounds and a finalizing Turn. The cursor still confirms
// only sub-agent results, and the end of the Turn settles the note once.
func TestPetTaskStatusReachesInboxWait(t *testing.T) {
	ctx := t.Context()
	database := openDataRetentionTestStore(t)
	ordinary, ordinaryRound, ordinaryTurn := liveInboxTestTurn(t, database)
	snapshot, err := database.RuntimeSnapshot(ctx, ordinary.RuntimeConfigSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	pet := ordinary
	pet.ID, pet.Code = domain.PetTaskID, ""
	snapshot.ID = domain.NewID("runtime")
	pet.RuntimeConfigSnapshotID = snapshot.ID
	if pet, err = database.CreateTaskWithSnapshot(ctx, snapshot, pet); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	enqueue := func(task domain.Task, content, kind string) (domain.TaskRound, domain.AgentInboxItem) {
		t.Helper()
		round, item, _, err := database.EnqueuePetWake(ctx, domain.Message{
			ID: domain.NewID("message"), TaskID: task.ID, Role: "user", Content: content, CreatedAt: now,
		}, "main", domain.PetWake{Kind: kind})
		if err != nil || item.Payload["wake_kind"] != kind {
			t.Fatalf("enqueue %s: %+v, %v", kind, item, err)
		}
		return round, item
	}
	wait := func(task domain.Task, turn domain.Turn, after int64) []domain.AgentInboxItem {
		t.Helper()
		items, err := database.ClaimOwnerInboxForTurn(ctx, task.ID, turn.AgentID, turn.RoundID, turn.ID, after, 100)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}

	// Not the pet's Task: a status-kind wake there is not live input.
	_, _ = enqueue(ordinary, "Not a pet Task", domain.PetWakeTaskStatus)
	if items := wait(ordinary, ordinaryTurn, 0); len(items) != 0 {
		t.Fatalf("ordinary Task inbox_wait took a pet wake: %+v (round %s)", items, ordinaryRound.ID)
	}

	round, start := enqueue(pet, "Start the pet turn", domain.PetWakeAutonomous)
	newTurn := func() domain.Turn {
		return domain.Turn{
			ID: domain.NewID("turn"), TaskID: pet.ID, RoundID: round.ID, AgentID: "main", InputMessageID: start.MessageID,
			Status: domain.TurnRunning, Attempt: 1, Required: true, QueuedAt: now,
			RuntimeConfigSnapshotID: pet.RuntimeConfigSnapshotID, InboxBatchID: domain.NewID("batch"),
		}
	}
	turn, _, err := database.ClaimInboxAndCreateTurn(ctx, newTurn(), []domain.AgentInboxItem{start}, nil)
	if err != nil || turn.ID == "" {
		t.Fatalf("start pet = %+v, %v", turn, err)
	}
	if _, err := database.UpsertTaskAgent(ctx, domain.TaskAgent{
		TaskID: pet.ID, AgentID: "helper", Role: "worker", Status: "idle", RuntimeConfigSnapshotID: pet.RuntimeConfigSnapshotID,
	}); err != nil {
		t.Fatal(err)
	}
	other := insertLiveInboxTestRound(t, database, pet)

	owner := insertLiveInboxItemWithSource(t, database, pet, round.ID, "owner", "owner_message", "pending", "Owner in the same batch")
	_, status := enqueue(pet, "Watched Task finished", domain.PetWakeTaskStatus)
	_, approval := enqueue(pet, "Approved", domain.PetWakeApprovalResult)
	_, autonomous := enqueue(pet, "Autonomous", domain.PetWakeAutonomous)
	legacy := insertPetWaitRow(t, database, pet.ID, round.ID, "main", domain.PetWakeSourceKind, `{}`)
	forgedKind := insertPetWaitRow(t, database, pet.ID, round.ID, "main", domain.PetWakeSourceKind, `{"wake_kind":"Task_Status"}`)
	delegateWithKind := insertPetWaitRow(t, database, pet.ID, round.ID, "main", "pet_delegate_message", `{"wake_kind":"task_status"}`)
	helper := insertPetWaitRow(t, database, pet.ID, round.ID, "helper", domain.PetWakeSourceKind, `{"wake_kind":"task_status"}`)
	otherRound := insertPetWaitRow(t, database, pet.ID, other.ID, "main", domain.PetWakeSourceKind, `{"wake_kind":"task_status"}`)
	stale, err := database.PendingAgentInbox(ctx, pet.ID, "main")
	if err != nil {
		t.Fatal(err)
	}

	// A non-main Agent's inbox_wait never takes pet wakes.
	if items, err := database.ClaimOwnerInboxForTurn(ctx, pet.ID, "helper", round.ID, turn.ID, 0, 100); err != nil || len(items) != 0 {
		t.Fatalf("helper inbox_wait = %+v, %v", items, err)
	}

	// A cursor above the note does not return it; it stays queued.
	if items := wait(pet, turn, status.Sequence); len(items) != 0 {
		t.Fatalf("inbox_wait above the note = %+v", items)
	}
	if row := readPetWaitRow(t, database, status.ID); row.status != "pending" || row.deliveredTurnID != "" {
		t.Fatalf("note skipped by a high cursor = %+v", row)
	}
	// The Owner's message and the note arrive together, in sequence.
	items := wait(pet, turn, 0)
	if got, want := inboxIDs(items), []string{owner, status.ID}; !slices.Equal(got, want) {
		t.Fatalf("inbox_wait = %v, want Owner then note %v", got, want)
	}
	for _, id := range []string{owner, status.ID} {
		row := readPetWaitRow(t, database, id)
		if row.status != "delivered_in_turn" || row.deliveredTurnID != turn.ID || row.deliveredAt == "" ||
			row.steeredAt != "" || row.processedAt != "" {
			t.Fatalf("delivery of %s = %+v", id, row)
		}
	}
	// A later note is taken with a cursor below it.
	_, later := enqueue(pet, "Watched Task failed", domain.PetWakeTaskStatus)
	if got := inboxIDs(wait(pet, turn, status.Sequence)); !slices.Equal(got, []string{later.ID}) {
		t.Fatalf("inbox_wait below the later note = %v", got)
	}
	// The streaming claim can no longer take a note inbox_wait delivered; it
	// still takes the approval and the pet-delegated message it always took.
	claimed, err := database.ClaimOwnerInboxForLiveInjection(ctx, pet.ID, "main", round.ID, turn.ID, 20)
	if err != nil || !slices.Equal(inboxIDs(claimed), []string{approval.ID, delegateWithKind}) {
		t.Fatalf("live claim after inbox_wait = %v, %v", inboxIDs(claimed), err)
	}

	// Sub-agent results keep their cursor: an old cursor replays the result
	// only, and its confirmation does not settle the notes.
	result := insertLiveInboxItemWithSource(t, database, pet, round.ID, "helper", "agent_result", "pending", "helper result")
	if got := inboxIDs(wait(pet, turn, later.Sequence)); !slices.Equal(got, []string{result}) {
		t.Fatalf("result inbox_wait = %v", got)
	}
	if got := inboxIDs(wait(pet, turn, 0)); !slices.Equal(got, []string{result}) {
		t.Fatalf("old cursor replay = %v, want only the unconfirmed result", got)
	}
	resultSeq := wait(pet, turn, later.Sequence)[0].Sequence
	if items := wait(pet, turn, resultSeq); len(items) != 0 {
		t.Fatalf("confirming cursor returned %+v", items)
	}
	if row := readPetWaitRow(t, database, result); row.status != "processed" {
		t.Fatalf("confirmed result = %+v", row)
	}
	for _, id := range []string{status.ID, later.ID} {
		if row := readPetWaitRow(t, database, id); row.status != "delivered_in_turn" {
			t.Fatalf("cursor settled the note %s early: %+v", id, row)
		}
	}

	// A finalizing Turn takes nothing more.
	if _, err := database.db.ExecContext(ctx, `UPDATE turns SET backend_finished_at=? WHERE id=?`, timeString(now), turn.ID); err != nil {
		t.Fatal(err)
	}
	_, finalizing := enqueue(pet, "Arrived while finalizing", domain.PetWakeTaskStatus)
	if items := wait(pet, turn, 0); len(items) != 0 {
		t.Fatalf("finalizing inbox_wait = %+v", items)
	}

	for _, id := range []string{approval.ID, autonomous.ID, legacy, forgedKind, delegateWithKind, helper, otherRound, finalizing.ID} {
		if row := readPetWaitRow(t, database, id); row.status == "delivered_in_turn" {
			t.Fatalf("inbox_wait delivered %s: %+v", id, row)
		}
	}

	// The Turn ends: the unacknowledged injection claims return, delivered
	// notes become processed, and the next Turn does not repeat them even
	// from a scheduler snapshot read before they were delivered.
	finishLiveInboxTurnRow(t, database, turn.ID)
	if count, err := database.RequeueClaimedInboxForTurn(ctx, turn.ID); err != nil || count != 2 {
		t.Fatalf("requeue = %d, %v", count, err)
	}
	if err := database.MarkLiveInboxProcessedForTurn(ctx, turn.ID, now); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{owner, status.ID, later.ID} {
		if row := readPetWaitRow(t, database, id); row.status != "processed" {
			t.Fatalf("delivered %s after the Turn = %+v", id, row)
		}
	}
	sameRound := []domain.AgentInboxItem{}
	for _, item := range append(stale, finalizing) {
		if item.RoundID == round.ID {
			sameRound = append(sameRound, item)
		}
	}
	_, next, err := database.ClaimInboxAndCreateTurn(ctx, newTurn(), sameRound, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := inboxIDs(next)
	for _, id := range []string{owner, status.ID, later.ID} {
		if slices.Contains(got, id) {
			t.Fatalf("next Turn repeated %s: %v", id, got)
		}
	}
	for _, id := range []string{approval.ID, autonomous.ID, legacy, forgedKind, delegateWithKind, finalizing.ID} {
		if !slices.Contains(got, id) {
			t.Fatalf("next Turn lost %s: %v", id, got)
		}
	}
}

// A note delivered through inbox_wait counts as received by its Turn, but,
// like an injected note, its items are not confirmed by it. A failed claim
// leaves the note queued for the next inbox_wait, and a restart during the
// Turn returns it to the queue for the next Turn.
func TestPetTaskStatusInboxWaitSettlesAndRecovers(t *testing.T) {
	ctx := context.Background()
	a1, a2 := petOrderItem("task:a", "a1"), petOrderItem("task:a", "a2")
	setup := func(t *testing.T) (*petWakeFixture, domain.Turn, domain.AgentInboxItem) {
		f := newPetTaskWakeFixture(t)
		f.sync(petOrderObservation("task:a", "a1"))
		turn := f.turn("turn-a1", "batch-a1", domain.TurnRunning, 1, f.enqueue("wake-a1", a1))
		note := f.enqueueSeen("note-a2", domain.PetWakeTaskStatus, 0, a2)
		return f, turn, note
	}
	wait := func(f *petWakeFixture, turn domain.Turn) ([]domain.AgentInboxItem, error) {
		return f.db.ClaimOwnerInboxForTurn(ctx, f.task.ID, "main", turn.RoundID, turn.ID, 0, 100)
	}

	t.Run("delivered-not-confirmed", func(t *testing.T) {
		f, turn, note := setup(t)
		items, err := wait(f, turn)
		if err != nil || !slices.Equal(inboxIDs(items), []string{note.ID}) {
			t.Fatalf("inbox_wait = %v, %v", inboxIDs(items), err)
		}
		f.end(turn, domain.TurnSucceeded)
		if status := f.wakeStatus(note.ID); status != PetWorkWakeMixed {
			t.Fatalf("note settled as %s, want mixed (received, not confirmed)", status)
		}
		if got := f.item("task:a"); got.Fingerprint != "a2" || got.HandledFingerprint != "a1" {
			t.Fatalf("inbox_wait delivery confirmed the note's version: %+v", got)
		}
		if status := f.inboxStatus(note.ID); status != "processed" {
			t.Fatalf("note after the Turn = %s", status)
		}
		if pending, err := f.db.PendingAgentInbox(ctx, f.task.ID, "main"); err != nil || len(pending) != 0 {
			t.Fatalf("note queued again for the next Turn: %+v, %v", pending, err)
		}
	})

	t.Run("claim-fails", func(t *testing.T) {
		f, turn, note := setup(t)
		if _, err := f.db.db.ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER fail_wait_claim BEFORE UPDATE OF status ON agent_inbox
			WHEN NEW.id='%s' AND NEW.status='delivered_in_turn' BEGIN SELECT RAISE(ABORT,'injected claim failure'); END`, note.ID)); err != nil {
			t.Fatal(err)
		}
		if _, err := wait(f, turn); err == nil || !strings.Contains(err.Error(), "injected claim failure") {
			t.Fatalf("failed claim = %v", err)
		}
		if row := readPetWaitRow(t, f.db, note.ID); row.status != "pending" || row.deliveredTurnID != "" {
			t.Fatalf("note after a failed claim = %+v", row)
		}
		if _, err := f.db.db.ExecContext(ctx, `DROP TRIGGER fail_wait_claim`); err != nil {
			t.Fatal(err)
		}
		if items, err := wait(f, turn); err != nil || !slices.Equal(inboxIDs(items), []string{note.ID}) {
			t.Fatalf("retry after a failed claim = %v, %v", inboxIDs(items), err)
		}
	})

	t.Run("restart-during-turn", func(t *testing.T) {
		f, turn, note := setup(t)
		if items, err := wait(f, turn); err != nil || len(items) != 1 {
			t.Fatalf("inbox_wait = %v, %v", inboxIDs(items), err)
		}
		f.clock = f.clock.Add(time.Minute)
		if _, err := f.db.RecoverInterrupted(ctx, f.clock); err != nil {
			t.Fatal(err)
		}
		if row := readPetWaitRow(t, f.db, note.ID); row.status != "pending" || row.deliveredTurnID != "" {
			t.Fatalf("note after a restart = %+v", row)
		}
		f.reconcile()
		if status := f.wakeStatus(note.ID); status != PetWorkWakeQueued {
			t.Fatalf("interrupted Turn settled the note: %s", status)
		}
		if pending, err := f.db.PendingAgentInbox(ctx, f.task.ID, "main"); err != nil || !slices.Contains(inboxIDs(pending), note.ID) {
			t.Fatalf("next Turn cannot receive the note: %v, %v", inboxIDs(pending), err)
		}
	})
}

// inbox_wait and the streaming claim may run together on a backend that
// supports both. Whatever the interleaving, every note is received exactly
// once, a rolled-back injection is taken again, and nothing is left behind.
func TestPetTaskStatusInboxWaitRacesLiveInjection(t *testing.T) {
	ctx := t.Context()
	f := newPetTaskWakeFixture(t)
	start := f.enqueue("wake-start")
	turn := f.turn("turn-race", "batch-race", domain.TurnRunning, 1, start)
	const notes = 60
	var (
		mu       sync.Mutex
		received = map[string]int{}
		failure  error
	)
	record := func(source string, items []domain.AgentInboxItem) {
		mu.Lock()
		defer mu.Unlock()
		for _, item := range items {
			received[item.ID]++
			if received[item.ID] > 1 && failure == nil {
				failure = fmt.Errorf("%s received %s twice", source, item.ID)
			}
		}
	}
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if failure == nil {
			failure = err
		}
	}
	done := make(chan struct{})
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		for round := 0; ; round++ {
			select {
			case <-done:
				return
			default:
			}
			claimed, err := f.db.ClaimOwnerInboxForLiveInjection(ctx, f.task.ID, "main", turn.RoundID, turn.ID, 5)
			if err != nil {
				fail(fmt.Errorf("live claim: %w", err))
				return
			}
			if len(claimed) == 0 {
				time.Sleep(time.Millisecond)
				continue
			}
			delivered := round%3 != 0
			if _, err := f.db.AckLiveInboxForTurn(ctx, f.task.ID, "main", turn.ID, inboxIDs(claimed), delivered, time.Now().UTC()); err != nil {
				fail(fmt.Errorf("live ack: %w", err))
				return
			}
			if delivered {
				record("injection", claimed)
			}
		}
	}()
	go func() {
		defer workers.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			items, err := f.db.ClaimOwnerInboxForTurn(ctx, f.task.ID, "main", turn.RoundID, turn.ID, 0, 3)
			if err != nil {
				fail(fmt.Errorf("inbox_wait: %w", err))
				return
			}
			record("inbox_wait", items)
			if len(items) == 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}()
	ids := make([]string, 0, notes)
	for index := range notes {
		round, item, _, err := f.db.EnqueuePetWake(ctx, domain.Message{
			ID: fmt.Sprintf("race-note-%d", index), TaskID: f.task.ID, Role: "user", Sender: "aha",
			Content: fmt.Sprintf("status %d", index), CreatedAt: time.Now().UTC(),
		}, "main", domain.PetWake{Kind: domain.PetWakeTaskStatus})
		if err != nil || round.ID != turn.RoundID {
			close(done)
			workers.Wait()
			t.Fatalf("enqueue note %d: round %s, %v", index, round.ID, err)
		}
		ids = append(ids, item.ID)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		mu.Lock()
		count, err := len(received), failure
		mu.Unlock()
		if err != nil || count == notes || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(done)
	workers.Wait()
	if failure != nil {
		t.Fatal(failure)
	}
	viaWait, viaInjection := 0, 0
	for _, id := range ids {
		if received[id] != 1 {
			t.Fatalf("note %s received %d times", id, received[id])
		}
		row := readPetWaitRow(t, f.db, id)
		if row.status != "delivered_in_turn" || row.deliveredTurnID != turn.ID {
			t.Fatalf("note %s = %+v", id, row)
		}
		if row.steeredAt == "" {
			viaWait++
		} else {
			viaInjection++
		}
	}
	t.Logf("notes received through inbox_wait=%d, injection=%d", viaWait, viaInjection)
	if pending, err := f.db.PendingAgentInbox(ctx, f.task.ID, "main"); err != nil || len(pending) != 0 {
		t.Fatalf("left behind: %v, %v", inboxIDs(pending), err)
	}
}
