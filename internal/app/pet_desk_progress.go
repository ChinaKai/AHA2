package app

import (
	"context"
	"sort"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const petDeskProgressLimit = 50

type PetDeskProgress struct {
	TaskID         string                   `json:"task_id"`
	TaskCode       string                   `json:"task_code"`
	Title          string                   `json:"title"`
	Project        string                   `json:"project"`
	State          string                   `json:"state"`
	Who            string                   `json:"who"`
	Since          time.Time                `json:"since"`
	LastActive     time.Time                `json:"last_active"`
	Now            string                   `json:"now"`
	Next           string                   `json:"next"`
	Questions      []string                 `json:"questions"`
	Error          string                   `json:"error,omitempty"`
	Lines          []PetDeskProgressLine    `json:"lines"`
	LinesRecorded  bool                     `json:"lines_recorded"`
	Approval       *PetDeskProgressApproval `json:"approval,omitempty"`
	PetLastMessage *store.PetTaskMessage    `json:"pet_last_message,omitempty"`
	Watched        bool                     `json:"watched"`
}

type PetDeskProgressLine struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Owner     string    `json:"owner"`
	Who       string    `json:"who"`
	State     string    `json:"state"`
	Step      string    `json:"step"`
	Blocker   string    `json:"blocker"`
	Plan      string    `json:"plan"`
	UpdatedAt time.Time `json:"updated_at"`
}

type PetDeskProgressApproval struct {
	ID       string                    `json:"id"`
	Kind     string                    `json:"kind"`
	Title    string                    `json:"title"`
	Risk     string                    `json:"risk"`
	Mentions *PetChannelMentionPreview `json:"mentions,omitempty"`
}

type PetDeskProgressCounts struct {
	NeedsOwner    int `json:"needs_owner"`
	Stalled       int `json:"stalled"`
	Trouble       int `json:"trouble"`
	WaitingOthers int `json:"waiting_others"`
	Running       int `json:"running"`
	Idle          int `json:"idle"`
}

var petDeskProgressRank = map[string]int{
	"needs_owner": 0, "stalled": 1, "blocked": 2, "failed": 2, "stopped": 2,
	"waiting_others": 3, "running": 4, "idle": 5,
}

// fillDeskProgress projects the classified lists before their independent
// display limits. Approval rows have precedence if a running Task also has
// an approval, even though the legacy board can display it in both places.
func (s *Service) fillDeskProgress(ctx context.Context, desk *PetDesk, eligible []domain.Task, input petDeskInput,
	projects map[string]string, cards map[string]store.TaskStateCard, turns map[string]store.MainTurnBrief,
	finishes map[string]time.Time, approvals map[string]string) error {
	tasks := make(map[string]domain.Task, len(eligible))
	for _, task := range eligible {
		tasks[task.ID] = task
	}
	seen := make(map[string]bool, len(tasks))
	desk.Progress = []PetDeskProgress{}
	add := func(id, state string, since time.Time, who string, approval *PetDeskProgressApproval) {
		task, ok := tasks[id]
		if !ok || seen[id] {
			return
		}
		last := task.UpdatedAt
		if finishes[id].After(last) {
			last = finishes[id]
		}
		_, watched := input.watches[id]
		if state == "idle" && !watched && last.Before(input.now.Add(-petDeskRecentWindow)) {
			return
		}
		seen[id] = true
		card := cards[id]
		row := PetDeskProgress{
			TaskID: id, TaskCode: task.Code, Title: task.Title, Project: projects[task.ProjectID],
			State: state, Who: who, Since: since, LastActive: last, Watched: watched, Approval: approval,
			Now:       truncateAssistantText(card.Status, petDeskDetailRunes),
			Next:      truncateAssistantText(petDeskFirst(card.NextSteps), petDeskDetailRunes),
			Questions: append([]string{}, petDeskQuestions(card.OpenQuestions)...),
			Lines:     []PetDeskProgressLine{}, LinesRecorded: card.LinesRecorded || len(card.Lines) != 0,
		}
		for _, line := range card.Lines {
			if line.State != domain.TaskLineClosed {
				row.Lines = append(row.Lines, PetDeskProgressLine{
					ID: line.ID, Title: line.Title, Owner: line.Owner, Who: line.Who, State: line.State,
					Step: line.Step, Blocker: line.Blocker, Plan: line.Plan, UpdatedAt: line.UpdatedAt,
				})
			}
		}
		switch state {
		case "needs_owner":
			desk.ProgressCounts.NeedsOwner++
		case "stalled":
			desk.ProgressCounts.Stalled++
		case "blocked", "failed", "stopped":
			desk.ProgressCounts.Trouble++
			row.Error = truncateAssistantText(turns[id].Error, petDeskDetailRunes)
		case "waiting_others":
			desk.ProgressCounts.WaitingOthers++
		case "running":
			desk.ProgressCounts.Running++
		case "idle":
			desk.ProgressCounts.Idle++
		}
		desk.Progress = append(desk.Progress, row)
	}
	for _, item := range desk.NeedsOwner {
		switch item.Kind {
		case PetDeskNeedApproval:
			if approvals[item.TaskID] == item.ApprovalID {
				add(item.TaskID, "needs_owner", item.Since, "", &PetDeskProgressApproval{ID: item.ApprovalID, Kind: item.ApprovalKind, Title: item.Title, Risk: item.Risk, Mentions: item.Mentions})
			}
		case PetDeskNeedQuestion:
			add(item.TaskID, "needs_owner", item.Since, "", nil)
		default:
			add(item.TaskID, item.Kind, item.Since, "", nil)
		}
	}
	for _, item := range desk.Later {
		if item.Kind == PetDeskLaterIdea && approvals[item.TaskID] == item.ApprovalID {
			add(item.TaskID, "needs_owner", item.Since, "", &PetDeskProgressApproval{ID: item.ApprovalID, Kind: item.ApprovalKind, Title: item.Title, Risk: item.Risk, Mentions: item.Mentions})
		}
	}
	for _, item := range desk.Stalled {
		add(item.TaskID, "stalled", item.Since, "", nil)
	}
	for _, item := range desk.WaitingOthers {
		if item.Kind == PetDeskWaitLine || item.Kind == PetDeskWaitReview {
			add(item.TaskID, "waiting_others", item.Since, item.On, nil)
		}
	}
	for _, item := range desk.Running {
		add(item.TaskID, "running", item.Since, "", nil)
	}
	for _, item := range desk.Later {
		if item.Kind == PetDeskLaterNextStep {
			add(item.TaskID, "idle", item.Since, "", nil)
		}
	}
	sort.SliceStable(desk.Progress, func(i, j int) bool {
		left, right := desk.Progress[i], desk.Progress[j]
		if petDeskProgressRank[left.State] != petDeskProgressRank[right.State] {
			return petDeskProgressRank[left.State] < petDeskProgressRank[right.State]
		}
		if left.State == "idle" {
			return left.LastActive.After(right.LastActive)
		}
		return left.Since.Before(right.Since)
	})
	desk.ProgressTotal = len(desk.Progress)
	desk.Progress = desk.Progress[:min(desk.ProgressTotal, petDeskProgressLimit)]
	ids := make([]string, 0, len(desk.Progress))
	for _, row := range desk.Progress {
		ids = append(ids, row.TaskID)
	}
	messages, err := s.store.LatestPetTaskMessages(ctx, ids)
	if err != nil {
		return err
	}
	for i := range desk.Progress {
		if message, ok := messages[desk.Progress[i].TaskID]; ok {
			desk.Progress[i].PetLastMessage = &message
		}
	}
	return nil
}
