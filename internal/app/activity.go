package app

import (
	"fmt"
	"sort"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// noteExecutionActivity keeps the minimal live tool state that the stored Turn
// cannot answer. Output is counted without retaining text.
// Command lines, tool arguments and output tails stay out of this tracker.
func (s *Service) noteExecutionActivity(turn domain.Turn, event ExecutionEvent) {
	switch event.Type {
	case "agent_command_started", "agent_command_finished", "agent_resumed", "agent_message", "agent_reasoning", "agent_usage":
	default:
		return
	}
	now := turn.LastActivityAt
	if now.IsZero() {
		now = s.now().UTC()
	}
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	state := s.activities[turn.ID]
	if state == nil {
		state = &domain.TurnActivityState{}
		s.activities[turn.ID] = state
	}
	switch event.Type {
	case "agent_message", "agent_reasoning":
		text, _ := event.Data["text"].(string)
		// Streaming placeholders contain the entire segment. Replace its estimate
		// until the durable message commits it once.
		var estimate float64
		for _, r := range text {
			if r < 128 {
				estimate += 0.25
			} else {
				estimate++
			}
		}
		if event.Type == "agent_message" && event.Data["streaming"] == true {
			state.StreamOutput = estimate
		} else {
			if event.Type == "agent_message" {
				state.StreamOutput = 0
			}
			state.EstimatedOutput += estimate
		}
		state.LastOutputAt = now
	case "agent_usage":
		state.LastOutputAt = now
	case "agent_command_started":
		if len(state.OpenTools) == 0 {
			state.ToolWaitStart = now
		}
		id := activityToolID(event.Data)
		// Some providers repeat a start for the same call. Replace instead of
		// stacking duplicates so one finish cannot leave a stale open call.
		if id != "" {
			state.OpenTools = removeActivityToolCall(state.OpenTools, id)
		}
		state.OpenTools = append(state.OpenTools, domain.ActivityToolCall{
			ID: id, Name: activityToolName(event.Data), Since: now,
		})
	case "agent_command_finished":
		id := activityToolID(event.Data)
		for i := len(state.OpenTools) - 1; i >= 0; i-- {
			call := state.OpenTools[i]
			if id != "" && call.ID != id {
				continue
			}
			if elapsed := now.Sub(call.Since); elapsed > state.LongestWait {
				state.LongestTool, state.LongestWait = call.Name, elapsed
			}
			break
		}
		state.OpenTools = removeActivityToolCall(state.OpenTools, id)
		if len(state.OpenTools) == 0 {
			state.ThinkingSince = now
			if !state.ToolWaitStart.IsZero() {
				state.ToolWait += max(0, now.Sub(state.ToolWaitStart))
				state.ToolWaitStart = time.Time{}
			}
		}
	case "agent_resumed":
		state.ThinkingSince = now
	}
}

func activityToolID(data map[string]any) string {
	// agy reports its ACP toolCallId as item_id.
	return firstText(data, "tool_call_id", "tool_use_id", "item_id")
}

func activityToolName(data map[string]any) string {
	value, ok := data["tool_name"]
	if !ok {
		return ""
	}
	return domain.NormalizeToolName(fmt.Sprint(value))
}

func removeActivityToolCall(tools []domain.ActivityToolCall, id string) []domain.ActivityToolCall {
	for index := len(tools) - 1; index >= 0; index-- {
		if tools[index].ID != id {
			continue
		}
		return append(tools[:index], tools[index+1:]...)
	}
	// Events without a provider call ID still close the most recent call, so a
	// provider that omits IDs cannot leave a stale tool phase behind forever.
	if id == "" && len(tools) > 0 {
		return tools[:len(tools)-1]
	}
	return tools
}

func (s *Service) activityState(turnID string) *domain.TurnActivityState {
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	state := s.activities[turnID]
	if state == nil {
		return nil
	}
	snapshot := *state
	snapshot.OpenTools = append([]domain.ActivityToolCall(nil), state.OpenTools...)
	return &snapshot
}

func (s *Service) clearActivity(turnID string) {
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	delete(s.activities, turnID)
}

func (s *Service) activitySnapshot(turn domain.Turn) domain.TaskActivity {
	return domain.DeriveActivity(turn, s.activityState(turn.ID), s.now().UTC())
}

// TaskActivity returns the activity snapshot for the Turn the Round card should
// describe: an unfinished Turn if one exists (Main first), otherwise the newest
// finished Turn. Task detail and SSE both go through this function so a refresh
// and a live event cannot disagree about the phase.
func (s *Service) TaskActivity(round domain.TaskRound, turns []domain.Turn) *domain.TaskActivity {
	candidates := make([]domain.Turn, 0, len(turns))
	for _, turn := range turns {
		if round.ID == "" || turn.RoundID == round.ID {
			candidates = append(candidates, turn)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.SliceStable(candidates, func(left, right int) bool {
		a, b := candidates[left], candidates[right]
		if a.Status.Terminal() != b.Status.Terminal() {
			return !a.Status.Terminal()
		}
		if (a.AgentID == "main") != (b.AgentID == "main") {
			return a.AgentID == "main"
		}
		if a.Generation != b.Generation {
			return a.Generation > b.Generation
		}
		if a.Attempt != b.Attempt {
			return a.Attempt > b.Attempt
		}
		if a.Sequence != b.Sequence {
			return a.Sequence > b.Sequence
		}
		return a.QueuedAt.After(b.QueuedAt)
	})
	activity := s.activitySnapshot(candidates[0])
	return &activity
}

// LongestToolWait reports a single observed call, separately from the
// union of overlapping calls. Never retain the command or its arguments.
func (s *Service) LongestToolWait(id string, now time.Time) (string, int64) {
	state := s.activityState(id)
	if state == nil {
		return "", 0
	}
	name, wait := state.LongestTool, state.LongestWait
	for _, call := range state.OpenTools {
		if elapsed := now.Sub(call.Since); elapsed > wait {
			name, wait = call.Name, elapsed
		}
	}
	return name, wait.Milliseconds()
}

// Count the union of outstanding tool intervals. Stop at the last model
// event so profile sync, CLI shutdown and reply persistence do not inflate it.
func (s *Service) TurnGeneration(turn domain.Turn, now time.Time) (activeMS, waitMS int64, estimated float64) {
	state := s.activityState(turn.ID)
	if state == nil || turn.FirstEventAt.IsZero() {
		return
	}
	if !turn.BackendFinishedAt.IsZero() {
		now = turn.BackendFinishedAt
		// A tool can be the last event before interruption or shutdown. An
		// earlier output must not truncate that wait or the subsequent silence.
		if !state.LastOutputAt.IsZero() && !state.LastOutputAt.Before(state.ThinkingSince) &&
			state.LastOutputAt.Before(now) && len(state.OpenTools) == 0 {
			now = state.LastOutputAt
		}
	}
	wait := state.ToolWait
	if !state.ToolWaitStart.IsZero() {
		wait += max(0, now.Sub(state.ToolWaitStart))
	}
	elapsed := max(0, now.Sub(turn.FirstEventAt))
	wait = min(wait, elapsed)
	return (elapsed - wait).Milliseconds(), wait.Milliseconds(), state.EstimatedOutput + state.StreamOutput
}
