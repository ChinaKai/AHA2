package domain

import "time"

// A write is recorded even for "" or []. A missing stamp means we don't know
// when this particular field was written. Older cards only dated the whole card.
type MemoryWrite struct {
	TurnID   string    `json:"turn_id,omitempty"`
	Sequence int       `json:"sequence,omitempty"`
	At       time.Time `json:"at"`
	Epoch    int64     `json:"epoch,omitempty"`
}

type MemoryWrites struct {
	Last          *MemoryWrite `json:"last,omitempty"`
	Status        *MemoryWrite `json:"status,omitempty"`
	NextSteps     *MemoryWrite `json:"next_steps,omitempty"`
	OpenQuestions *MemoryWrite `json:"open_questions,omitempty"`
}

type MemoryTurn struct {
	ID         string     `json:"id"`
	Sequence   int        `json:"sequence"`
	Status     TurnStatus `json:"status"`
	FinishedAt time.Time  `json:"finished_at"`
}

// Only the server's same-project review link and task-scoped finalize audit
// can supply these facts. Never copy review prose or audit payloads here.
type MemoryReview struct {
	TaskID  string     `json:"task_id"`
	Code    string     `json:"code"`
	Status  TaskStatus `json:"status"`
	Verdict string     `json:"verdict,omitempty"`
	Head    string     `json:"head,omitempty"`
	At      time.Time  `json:"at"`
}

type MemoryMerge struct {
	SourceHead string    `json:"source_head"`
	TargetHead string    `json:"target_head"`
	Strategy   string    `json:"strategy"`
	Commits    int       `json:"commits"`
	At         time.Time `json:"at"`
}

type MemoryFacts struct {
	Review *MemoryReview `json:"review,omitempty"`
	Merge  *MemoryMerge  `json:"merge,omitempty"`
}

// MemoryView classifies the existing fields without duplicating their text.
// History stays available to the owner, outside the actionable handoff.
type MemoryView struct {
	MemoryFacts

	ReviewDecision  string            `json:"review_decision,omitempty"`
	ReviewDecidedAt time.Time         `json:"review_decided_at,omitzero"`
	ReviewTaskID    string            `json:"review_task_id,omitempty"`
	TaskStatus      TaskStatus        `json:"task_status"`
	TaskAt          time.Time         `json:"task_at"`
	LastMain        *MemoryTurn       `json:"last_main,omitempty"`
	CurrentMain     *MemoryTurn       `json:"current_main,omitempty"`
	Stale           bool              `json:"stale,omitempty"`
	PetGoal         bool              `json:"pet_goal,omitempty"`
	Status          string            `json:"status"`
	NextSteps       string            `json:"next_steps"`
	OpenQuestions   string            `json:"open_questions"`
	Lines           map[string]string `json:"lines,omitempty"`
}

const (
	MemoryCurrent      = "current"
	MemoryReviewNeeded = "review"
	MemoryUnknown      = "unknown"
	MemoryHistory      = "history"
	MemoryMissing      = "missing"
)

func (m TaskMemory) Archived(task TaskStatus, epoch int64) bool {
	return task == TaskCompleted || task == TaskCancelled || m.Epoch != epoch
}

func (m TaskMemory) Project(task Task, turns []Turn, facts MemoryFacts) TaskMemory {
	v := &MemoryView{TaskStatus: task.Status, TaskAt: task.UpdatedAt, MemoryFacts: facts, PetGoal: task.ID == PetTaskID}
	if task.Status == TaskCompleted {
		v.TaskAt = task.CompletedAt
		if task.ReviewDecision == "required" || task.ReviewDecision == "skipped" {
			v.ReviewDecision = task.ReviewDecision
			v.ReviewDecidedAt = task.ReviewDecidedAt
			v.ReviewTaskID = task.ReviewTaskID
		}
	}
	if task.CurrentGoal != "" || task.ID != "" {
		m.CurrentGoal = task.CurrentGoal
	}
	if m.TaskID == "" {
		m.TaskID = task.ID
	}
	// Synced snapshots may predate the persisted boundary. A truncated
	// timeline with no known boundary cannot certify any pre-upgrade notes.
	var newer time.Time
	for _, event := range m.GoalHistory {
		if event.TurnID == "" && (event.ChangeType == "complete" || event.ChangeType == "reopen") {
			m.Epoch = max(m.Epoch, event.Sequence)
			if m.Epoch == 0 {
				m.Epoch = -1
			}
		}
		if event.ChangeType != "set" && event.CreatedAt.After(newer) {
			newer = event.CreatedAt
		}
	}
	if task.ReadOnly && !m.EpochKnown && len(m.GoalHistory) >= 20 {
		m.Epoch = -1
	}
	for _, turn := range turns {
		if turn.AgentID != "main" || turn.ID == "" || (turn.TaskID != "" && task.ID != "" && turn.TaskID != task.ID) {
			continue
		}
		t := MemoryTurn{turn.ID, turn.Sequence, turn.Status, turn.FinishedAt}
		if (turn.Status.Terminal() || turn.Status == "") && !turn.FinishedAt.IsZero() {
			if v.LastMain == nil || t.Sequence > v.LastMain.Sequence {
				v.LastMain = &t
			}
		} else if !turn.Status.Terminal() && turn.Status != "" && (v.CurrentMain == nil || t.Sequence > v.CurrentMain.Sequence) {
			v.CurrentMain = &t
		}
	}
	if v.LastMain != nil && v.CurrentMain != nil && v.CurrentMain.Sequence <= v.LastMain.Sequence {
		v.CurrentMain = nil
	}
	lastID := m.StatusTurnID
	if w := m.Writes.Last; w != nil {
		lastID = w.TurnID
		newer = maxTime(newer, w.At)
	}
	if facts.Review != nil {
		newer = maxTime(newer, facts.Review.At)
	}
	if facts.Merge != nil {
		newer = maxTime(newer, facts.Merge.At)
	}
	for _, note := range m.Constraints {
		newer = maxTime(newer, note.CreatedAt)
	}
	current := func(id string) bool { return v.CurrentMain != nil && v.CurrentMain.ID == id }
	v.Stale = v.LastMain != nil && lastID != v.LastMain.ID && !current(lastID)
	classify := func(w *MemoryWrite, present bool) string {
		if w == nil && !present {
			return MemoryMissing
		}
		if w == nil {
			w = &MemoryWrite{}
		}
		if m.Archived(task.Status, w.Epoch) {
			return MemoryHistory
		}
		if w.TurnID == "" || w.At.IsZero() {
			return MemoryUnknown
		}
		if newer.After(w.At) || (!current(w.TurnID) && (v.LastMain == nil || v.LastMain.ID != w.TurnID ||
			(v.LastMain.Status != "" && !v.LastMain.Status.EndedCleanly()))) {
			return MemoryReviewNeeded
		}
		return MemoryCurrent
	}
	v.Status = classify(m.Writes.Status, m.Status != "")
	v.NextSteps = classify(m.Writes.NextSteps, len(m.NextSteps) > 0)
	v.OpenQuestions = classify(m.Writes.OpenQuestions, len(m.OpenQuestions) > 0)
	if len(m.Lines) > 0 {
		v.Lines = make(map[string]string, len(m.Lines))
	}
	for _, line := range m.Lines {
		state := classify(&MemoryWrite{TurnID: line.TurnID, At: line.UpdatedAt, Epoch: line.Epoch}, true)
		if line.State == TaskLineClosed {
			state = MemoryHistory
		}
		v.Lines[line.ID] = state
	}
	m.View = v
	return m
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
