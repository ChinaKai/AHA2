package store

import (
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// task-1203: the message cooldown delays the fallback check and a reclaim's
// look of a confirmed version, never the recheck the pet asked for. An
// approval hold still waits for the result event, and a recheck not yet due
// stays quiet. The enqueue reads the same inputs back from the listed item
// (petWakeDueInput), so the inspection and the enqueue agree.
func TestPetWorkDueReasonAgentRecheckIgnoresTheMessageCooldown(t *testing.T) {
	now := time.Date(2026, 12, 18, 11, 11, 36, 0, time.UTC)
	confirmed := PetWorkItem{Key: "task:a", Fingerprint: "a1", HandledFingerprint: "a1", HandledAt: now.Add(-11 * time.Minute),
		Disposition: PetWorkDispositionDeferred, SeenSeq: 10, HandledSeq: 10, NextCheckSeq: 10, ChangedSeq: 5}
	agent := func(at time.Time) func(*PetWorkItem) {
		return func(i *PetWorkItem) { i.NextCheckSource, i.NextCheckAt = PetWorkNextCheckAgent, at }
	}
	for _, c := range []struct {
		name string
		edit func(*PetWorkItem)
		hold string
		want string
	}{
		{"agent-due-cooling", agent(now.Add(-113 * time.Second)), domain.PetWakeHoldCooldown, PetWorkReasonDue},
		{"agent-due-exactly-cooling", agent(now), domain.PetWakeHoldCooldown, PetWorkReasonDue},
		{"agent-due", agent(now.Add(-time.Minute)), "", PetWorkReasonDue},
		{"agent-not-due-cooling", agent(now.Add(time.Second)), domain.PetWakeHoldCooldown, ""},
		{"agent-due-approval-hold", agent(now.Add(-time.Minute)), domain.PetWakeHoldApproval, ""},
		{"agent-due-cooling-backing-off", func(i *PetWorkItem) {
			agent(now.Add(-time.Minute))(i)
			i.Failures, i.FailedSeq, i.RetryAt = 1, 11, now.Add(time.Minute)
		}, domain.PetWakeHoldCooldown, ""},
		{"policy-due-cooling", func(i *PetWorkItem) {
			i.NextCheckSource, i.NextCheckAt = PetWorkNextCheckPolicy, now.Add(-time.Minute)
		}, domain.PetWakeHoldCooldown, ""},
		{"reclaim-due-cooling", func(i *PetWorkItem) {
			i.NextCheckSource, i.NextCheckAt, i.NextCheckSeq = PetWorkNextCheckReclaim, now.Add(-time.Minute), 11
		}, domain.PetWakeHoldCooldown, ""},
		{"nothing-scheduled-cooling", func(*PetWorkItem) {}, domain.PetWakeHoldCooldown, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			item := confirmed
			c.edit(&item)
			in := petWakeDueInput(domain.PetWakeItem{Key: item.Key, Fingerprint: "a1", Hold: c.hold})
			if got := PetWorkDueReason(item, in, now); got != c.want {
				t.Fatalf("due = %q, want %q for %+v (%+v)", got, c.want, item, in)
			}
		})
	}
}
