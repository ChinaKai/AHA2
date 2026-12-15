package domain

import "time"

const PetWakeSourceKind = "pet_wake"

const (
	PetTaskID             = "task_pet"
	PetWakeTaskStatus     = "task_status"
	PetWakeApprovalResult = "approval_result"
	PetWakeAutonomous     = "autonomous"
)

type PetWake struct {
	Kind            string
	WorkFingerprint string
	// Tracked records Items with the inbox row in the same transaction. A
	// successful, unmixed Turn for that row confirms exactly these versions.
	Tracked bool
	Items   []PetWakeItem
	// ObservedAt is when Items were read, for display. ObservedSeq is the
	// read's observation number, which decides the order: a wake queued
	// later than its read, such as a status note held over quiet hours, still
	// never overrides a newer observation. Zero means "read when queued".
	ObservedAt  time.Time
	ObservedSeq int64
}

// PetWakeItem is one work item as the server saw it when the wake was queued.
type PetWakeItem struct {
	Key         string `json:"key"`
	Kind        string `json:"kind"`
	Subject     string `json:"subject,omitempty"`
	Label       string `json:"label,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Reason      string `json:"reason,omitempty"`
	// Detail is the item's own state in short form, e.g. why a Task is listed.
	Detail string `json:"detail,omitempty"`
	// Hold says why the pet should not repeat an action on this item even
	// though it changed: "approval" (one is pending) or "message_cooldown"
	// (the Task was messaged within the hour).
	Hold string `json:"hold,omitempty"`
	// RecheckSeconds is the fallback after a successful wake: work that needs
	// pushing is looked at again even when nothing changed.
	RecheckSeconds int64 `json:"recheck_seconds,omitempty"`
}

// Follow-up responsibility for a Task is separate from who created it and
// from status notifications. A handed-back Task is owned by its own Agent or
// the Owner; the pet's inspection no longer nudges it.
const (
	PetFollowupPet        = "pet"
	PetFollowupHandedBack = "handed_back"
)

type PetTaskHandback struct {
	TaskID    string    `json:"task_id"`
	Actor     string    `json:"actor"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func ValidPetWakeKind(kind string) bool {
	return kind == PetWakeTaskStatus || kind == PetWakeApprovalResult || kind == PetWakeAutonomous
}

// PetState is the owner-scoped, server-authoritative state of the web pet.
// Position is stored as a normalized viewport coordinate plus a semantic zone
// so desktop and mobile clients can render the same pet without sharing pixels.
type PetState struct {
	ID        string    `json:"id"`
	Character string    `json:"character"`
	Mood      string    `json:"mood"`
	Action    string    `json:"action"`
	Zone      string    `json:"zone"`
	X         float64   `json:"x"`
	Y         float64   `json:"y"`
	Facing    int       `json:"facing"`
	Sleeping  bool      `json:"sleeping"`
	Quiet     bool      `json:"quiet"`
	Version   int64     `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
}

type PetStatePatch struct {
	Mood     *string  `json:"mood,omitempty"`
	Action   *string  `json:"action,omitempty"`
	Zone     *string  `json:"zone,omitempty"`
	X        *float64 `json:"x,omitempty"`
	Y        *float64 `json:"y,omitempty"`
	Facing   *int     `json:"facing,omitempty"`
	Sleeping *bool    `json:"sleeping,omitempty"`
	Quiet    *bool    `json:"quiet,omitempty"`
	Version  int64    `json:"version,omitempty"`
}
