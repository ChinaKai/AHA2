package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/gateway"
	"github.com/ChinaKai/AHA2/internal/store"
)

type PetLayoutRect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type PetLayoutElement struct {
	Name string `json:"name"`
	PetLayoutRect
}

type PetLayout struct {
	ViewportWidth  int                `json:"viewport_width"`
	ViewportHeight int                `json:"viewport_height"`
	ScrollY        float64            `json:"scroll_y"`
	Pet            PetLayoutRect      `json:"pet"`
	Panel          *PetLayoutRect     `json:"panel,omitempty"`
	Elements       []PetLayoutElement `json:"elements,omitempty"`
}

type PetBrainContext struct {
	Page        string    `json:"page"`
	IdleSeconds int       `json:"idle_seconds"`
	DeviceID    string    `json:"device_id"`
	Layout      PetLayout `json:"layout"`
}

type PetPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type PetBrainAction struct {
	Type       string     `json:"type"`
	Name       string     `json:"name,omitempty"`
	Zone       string     `json:"zone,omitempty"`
	Task       string     `json:"task,omitempty"`
	X          *float64   `json:"x,omitempty"`
	Y          *float64   `json:"y,omitempty"`
	Points     []PetPoint `json:"points,omitempty"`
	Radius     float64    `json:"radius,omitempty"`
	Turns      float64    `json:"turns,omitempty"`
	DurationMS int        `json:"duration_ms,omitempty"`
	Active     bool       `json:"active,omitempty"`
	// NavigationID identifies the persisted navigation request for open_task.
	// Web clients must claim it before navigating, so one action reaches only
	// one session even when several tabs receive the live event.
	NavigationID string `json:"navigation_id,omitempty"`
}

type PetBrainResult struct {
	Say           string           `json:"say"`
	Actions       []PetBrainAction `json:"actions"`
	SilentSkipped bool             `json:"silent_skipped,omitempty"`
	// Navigation* describe the persisted open_task request. They are set only
	// when an action was queued, so callers can report the queued state instead
	// of assuming a fire-and-forget broadcast succeeded.
	NavigationID        string `json:"navigation_id,omitempty"`
	NavigationStatus    string `json:"navigation_status,omitempty"`
	NavigationExpiresAt string `json:"navigation_expires_at,omitempty"`
}

var petMoods = map[string]bool{"neutral": true, "happy": true, "worried": true, "angry": true, "sad": true, "sleepy": true}
var petActions = map[string]bool{"idle": true, "walk": true, "jump": true, "happy": true, "angry": true, "sleep": true}

func (s *Service) OwnerPetState(ctx context.Context) (domain.PetState, error) {
	state, err := s.store.EnsurePetState(ctx, s.now().UTC())
	if err != nil {
		return domain.PetState{}, err
	}
	assistant, err := s.store.EnsureOwnerAssistant(ctx, s.now().UTC())
	if err != nil {
		return domain.PetState{}, err
	}
	state.Character = assistant.Character
	return state, nil
}

func (s *Service) UpdateOwnerPetState(ctx context.Context, patch domain.PetStatePatch) (domain.PetState, error) {
	state, err := s.OwnerPetState(ctx)
	if err != nil {
		return domain.PetState{}, err
	}
	if patch.Mood != nil {
		mood := strings.TrimSpace(strings.ToLower(*patch.Mood))
		if !petMoods[mood] {
			return domain.PetState{}, fmt.Errorf("不支持的宠物心情：%s", mood)
		}
		state.Mood = mood
	}
	if patch.Action != nil {
		action := strings.TrimSpace(strings.ToLower(*patch.Action))
		if !petActions[action] {
			return domain.PetState{}, fmt.Errorf("不支持的宠物动作：%s", action)
		}
		state.Action = action
	}
	if patch.Zone != nil {
		zone := strings.TrimSpace(*patch.Zone)
		if len([]rune(zone)) > 40 {
			return domain.PetState{}, fmt.Errorf("宠物区域名称过长")
		}
		state.Zone = zone
	}
	if patch.X != nil {
		state.X = mathClamp(*patch.X, 0, 1)
	}
	if patch.Y != nil {
		state.Y = mathClamp(*patch.Y, 0, 1)
	}
	if patch.Facing != nil {
		if *patch.Facing < 0 {
			state.Facing = -1
		} else {
			state.Facing = 1
		}
	}
	if patch.Sleeping != nil {
		state.Sleeping = *patch.Sleeping
	}
	if patch.Quiet != nil {
		state.Quiet = *patch.Quiet
	}
	state.UpdatedAt = s.now().UTC()
	saved, err := s.store.SavePetState(ctx, state, patch.Version)
	if err != nil {
		return domain.PetState{}, err
	}
	saved.Character = state.Character
	s.publishPetState(saved)
	return saved, nil
}

func (s *Service) publishPetState(state domain.PetState) {
	s.hub.Publish("", domain.Event{
		ID:            domain.NewID("pet_event"),
		AggregateType: "pet",
		AggregateID:   state.ID,
		Type:          "pet_state",
		Data:          map[string]any{"state": state},
		OccurredAt:    s.now().UTC(),
	})
}

func mathClamp(value, min, max float64) float64 {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

type PetPromptView struct {
	Chat  string `json:"chat"`
	Brain string `json:"brain"`
}

func (s *Service) OwnerPetPrompts(ctx context.Context) (PetPromptView, error) {
	assistant, err := s.store.EnsureOwnerAssistant(ctx, s.now().UTC())
	if err != nil {
		return PetPromptView{}, err
	}
	chat, err := s.assistantSystemPrompt(ctx, "（运行时注入只读快照）", assistantNickname(&assistant), assistant.PetIdentity, assistant.PetPrinciples, PetLayout{})
	if err != nil {
		return PetPromptView{}, err
	}
	return PetPromptView{Chat: chat, Brain: chat}, nil
}

const petBrainCooldown = 30 * time.Second

// AskOwnerPetBrain serves both the background scheduler and the Web inspection
// button. Only a work or free-time wake needs a model or an hourly slot.
//
// Work is scheduled item by item: earlier wakes are settled from their Turn's
// outcome first, then the state is read, every item is recorded, and only new,
// changed, due or retried items wake the pet. The reply text plays no part.
func (s *Service) AskOwnerPetBrain(ctx context.Context, input PetBrainContext) (PetBrainResult, error) {
	s.petInspectionMu.Lock()
	defer s.petInspectionMu.Unlock()

	deviceID := strings.TrimSpace(input.DeviceID)
	if deviceID == "" {
		deviceID = "default"
	}
	if len(deviceID) > 80 {
		deviceID = deviceID[:80]
	}
	now := s.now().UTC()
	s.petBrainMu.Lock()
	if s.petBrainAt == nil {
		s.petBrainAt = map[string]time.Time{}
	}
	if last, ok := s.petBrainAt[deviceID]; ok && now.Sub(last) < petBrainCooldown {
		s.petBrainMu.Unlock()
		return PetBrainResult{}, fmt.Errorf("宠物刚刚动过，稍后再试")
	}
	s.petBrainAt[deviceID] = now
	s.petBrainMu.Unlock()

	assistant, err := s.store.EnsureOwnerAssistant(ctx, now)
	if err != nil {
		return PetBrainResult{}, err
	}
	if !assistant.PetEnabled {
		return PetBrainResult{}, errPetDisabled
	}
	if petQuietNow(assistant, now.Local()) {
		return PetBrainResult{}, fmt.Errorf("现在处于宠物安静时段")
	}
	taskID := assistant.PetTaskID
	if taskID == "" {
		taskID = petTaskID
	}
	if err := s.petBrainBusy(ctx, taskID); err != nil {
		return PetBrainResult{}, err
	}

	if err := s.reconcilePetWorkWakes(ctx, taskID); err != nil {
		// Without the settled outcome the same items would wake again.
		return PetBrainResult{}, fmt.Errorf("确认上次巡检结果失败：%w", err)
	}

	// The read is one numbered observation, so a status note that read the
	// Task before it never overrides it, and one that read the Task after
	// it is never overridden by it, whichever is written or settled first.
	var obs petObservation
	state, readErr := s.PetWorkStateWithOptions(ctx, PetWorkStateOptions{inspectionOnly: true, observation: &obs})
	observedAt := obs.at
	if observedAt.IsZero() {
		observedAt = s.now().UTC()
	}
	s.petWorkStage("read")
	var due petWorkDue
	if readErr == nil {
		due, readErr = s.petDueWork(ctx, observedAt, obs.seq, state)
	}
	if readErr != nil {
		// A failed read is its own item: the first one wakes the pet, a
		// lasting one backs off and comes back on its fallback, and the
		// other items keep their last known state until a full read.
		var recordErr error
		if due, recordErr = s.petReadFailureWork(ctx, observedAt, obs.seq, readErr); recordErr != nil {
			return PetBrainResult{}, fmt.Errorf("读取巡检状态失败：%v；登记这次故障也失败：%w", readErr, recordErr)
		}
		if len(due.items) == 0 {
			return PetBrainResult{}, fmt.Errorf("%w：%v", errPetReadFailureKnown, readErr)
		}
	}
	// The scheduled mode wakes on its interval whenever work exists, and
	// only spends an idle interval on free time.
	needsWork := len(due.items) > 0 || (assistant.PetWakeMode == domain.PetWakeScheduled && due.present > 0)
	freeDay := ""
	if !needsWork && assistant.PetFreeDailyTurns > 0 {
		day := now.Local().Format(time.DateOnly)
		claimed, claimErr := s.store.ClaimPetFreeTurn(ctx, assistant.ID, day)
		if claimErr != nil {
			return PetBrainResult{}, fmt.Errorf("预留宠物自由时间失败：%w", claimErr)
		}
		if claimed {
			freeDay = day
			defer func() {
				if freeDay != "" {
					_ = s.store.ReleasePetFreeTurn(context.WithoutCancel(ctx), assistant.ID, freeDay)
				}
			}()
		}
	}
	if !needsWork && freeDay == "" && assistant.PetWakeMode != domain.PetWakeScheduled {
		if due.covered {
			return s.recordPetCoveredInspection(ctx, taskID, now, state.Inspection)
		}
		return s.recordPetSilentInspection(ctx, taskID, now, state.Inspection)
	}

	idleMinutes := input.IdleSeconds / 60
	if idleMinutes < 1 {
		idleMinutes = 1
	}
	page := strings.TrimSpace(input.Page)
	if page == "" {
		page = "未知页面"
	}
	taskID, err = s.ensureOwnerPetTask(ctx, &assistant)
	if err != nil {
		return PetBrainResult{}, fmt.Errorf("确保宠物 Task 可用失败：%w", err)
	}
	if !assistant.PetEnabled {
		return PetBrainResult{}, errPetDisabled
	}
	if taskID == "" {
		return PetBrainResult{}, fmt.Errorf("宠物没有可用的模型")
	}
	if err := s.petBrainTaskReady(ctx, taskID); err != nil {
		return PetBrainResult{}, err
	}
	// Every gate above can reject a poll without doing any work. Only a run that
	// actually reaches SubmitMessage may consume the rolling-hour budget, and the
	// check-and-record below must stay atomic so the HTTP entry and the server
	// scheduler cannot both claim the last slot for a device.
	if err := s.reservePetBrainRun(deviceID, now, assistant.PetHourlyLimit); err != nil {
		return PetBrainResult{}, err
	}
	english := s.petUsesEnglish(ctx)
	intro := petAutonomousMessage(english, idleMinutes, page, input.Layout)
	message := intro + petWorkDeltaMessage(english, due.items, due.more, readErr)
	// The enqueue checks the items again, in its own transaction, against
	// the wakes already queued or running and what settled since the read:
	// a status note that read the same version and was queued or settled
	// first covers it. Render lists what is left.
	wake := domain.PetWake{Kind: domain.PetWakeAutonomous, Tracked: true, Items: due.items, WorkFingerprint: petWorkFingerprintOf(due.items),
		ObservedAt: observedAt, ObservedSeq: obs.seq, KeepEmpty: assistant.PetWakeMode == domain.PetWakeScheduled,
		Render: func(items []domain.PetWakeItem) (string, string) {
			return intro + petWorkDeltaMessage(english, items, due.more, readErr), petWorkFingerprintOf(items)
		}}
	if freeDay != "" {
		message = petFreeTimeMessage(english, assistant.PetFreeUsed, assistant.PetFreeDailyTurns, page, input.Layout)
		wake = domain.PetWake{Kind: domain.PetWakeAutonomous}
	}
	s.petWorkStage("enqueue")
	queued, err := s.submitPetWakeWithMode(ctx, message, freeDay != "", wake)
	if !queued {
		s.releasePetBrainRun(deviceID, now)
		if errors.Is(err, store.ErrPetWakeCovered) {
			// Everything due was already shown by another wake or settled
			// since the read: no Turn, no hourly slot, a silent poll, even
			// if the wake that covered it failed and left the pet Task
			// failed in the meantime.
			return s.recordPetCoveredInspection(ctx, taskID, now, state.Inspection)
		}
		return PetBrainResult{}, err
	}
	if freeDay != "" {
		s.recordPetWork(context.WithoutCancel(ctx), "free_time", freeDay, "")
		freeDay = ""
	}
	return PetBrainResult{}, err
}

func (s *Service) petBrainTaskReady(ctx context.Context, taskID string) error {
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return fmt.Errorf("宠物 Task 不存在：%w", err)
	}
	if task.Status == domain.TaskDraft {
		return fmt.Errorf("宠物 Task 尚未启动")
	}
	if task.Status != domain.TaskWaitingUser && task.Status != domain.TaskActive {
		return fmt.Errorf("宠物 Task 状态为 %s，暂时无法自主行动", task.Status)
	}
	return s.petBrainBusy(ctx, taskID)
}

var errPetBrainBusy = errors.New("宠物 Task 正在执行，跳过本次自主行为")

// errPetReadFailureKnown is an inspection that still cannot read its state
// after the pet was already woken for that failure.
var errPetReadFailureKnown = errors.New("巡检状态仍读取失败，已通知过宠物，等复查或重试")

func (s *Service) petBrainBusy(ctx context.Context, taskID string) error {
	if _, err := s.store.ActiveTurn(ctx, taskID); !errors.Is(err, sql.ErrNoRows) {
		if err == nil {
			return errPetBrainBusy
		}
		return err
	}
	pending, err := s.store.PendingInboxCount(ctx, taskID)
	if err == nil && pending > 0 {
		// A message may have been committed before the previous caller
		// lost its connection. Resume that message with no new reservation.
		if _, _, err := s.scheduleAgent(ctx, taskID, "main"); err != nil {
			return err
		}
		return errPetBrainBusy
	}
	return err
}

func (s *Service) recordPetSilentInspection(ctx context.Context, taskID string, now time.Time, snapshot PetInspection) (PetBrainResult, error) {
	return s.recordPetSilentPoll(ctx, taskID, now, snapshot, true)
}

// recordPetCoveredInspection records a poll whose due items another wake
// already showed or settled when it tried to queue them. That is the same
// silent outcome, whatever the pet Task's status: the covering wake may have
// failed and left the Task failed since this poll checked it.
func (s *Service) recordPetCoveredInspection(ctx context.Context, taskID string, now time.Time, snapshot PetInspection) (PetBrainResult, error) {
	return s.recordPetSilentPoll(ctx, taskID, now, snapshot, false)
}

func (s *Service) recordPetSilentPoll(ctx context.Context, taskID string, now time.Time, snapshot PetInspection, requireReady bool) (PetBrainResult, error) {
	s.petTaskMu.Lock()
	defer s.petTaskMu.Unlock()
	assistant, err := s.petAssistant(ctx)
	if err != nil {
		return PetBrainResult{}, err
	}
	if !assistant.PetEnabled {
		return PetBrainResult{}, errPetDisabled
	}
	if assistant.PetWakeMode == domain.PetWakeScheduled {
		return PetBrainResult{}, errPetWakeModeChanged
	}
	if requireReady {
		if err := s.petBrainTaskReady(ctx, taskID); err != nil {
			return PetBrainResult{}, err
		}
	}
	event, err := s.store.RecordPetSilentInspection(ctx, taskID, now, petBrainCooldown, store.PetSilentInspection{
		Health: snapshot.Health, TasksTotal: snapshot.TasksTotal, ChannelsTotal: snapshot.ChannelsTotal,
		DegradedChannelCount: snapshot.DegradedChannelCount, Version: snapshot.Version,
	})
	if errors.Is(err, store.ErrActiveTurn) {
		return PetBrainResult{}, errPetBrainBusy
	}
	if err != nil {
		return PetBrainResult{}, err
	}
	if event.Sequence != 0 {
		s.hub.Publish(taskID, event)
	}
	return PetBrainResult{SilentSkipped: true}, nil
}

// petFreeTimeMessage is the wake the pet gets when the Turn is its own. It
// deliberately asks for no deliverable: the work wake's "every wake must leave
// a verifiable result" is what kept an idle pet re-running the inspection.
func petFreeTimeMessage(english bool, used, limit int, page string, layout PetLayout) string {
	background := strings.Contains(page, "后台")
	if english {
		where := "You are in the Web foreground and may use the avatar tools."
		if background {
			where = "You are running in the background: do not use the avatar tools and do not disturb the Owner."
		}
		return fmt.Sprintf("[Free time %d/%d today] Nothing is waiting on you, so this Turn is yours. %s\n\nSpend it on what interests you: a hobby project, trying something in pet-lab/, reading into a topic, or rethinking your own principles from what the Owner recently corrected. It does not have to produce anything for work, and you do not need to inspect AHA first.\n\nThe hard lines still hold: nothing irreversible, nothing sent outside in the Owner's name, no change to your own permissions. Project source and other projects stay as they are; pet-lab/ and your core files are yours.\n\nAt the end, note in the worklog in a sentence or two what you did and anything you learned; no evidence trail is needed. If you would rather rest, say so and stop.", used, limit, where)
	}
	where := "你在 Web 前台，可以用形象相关的工具。"
	if background {
		where = "你在后台运行：不要用形象相关的工具，也不要打扰 owner。"
	}
	return fmt.Sprintf("[自由时间 今天第 %d/%d 次] 现在没有等你处理的事，这一轮归你自己。%s\n\n做你感兴趣的事：爱好项目、在 pet-lab/ 里试点东西、研究一个想弄明白的问题，或者根据 owner 最近纠正你的地方重新想想自己的准则。不需要为工作产出任何东西，也不用先巡检 AHA。\n\n硬线仍然有效：不做撤不回的事，不以 owner 的名义对外发送，不改自己的权限。项目源码和其他项目保持原样；pet-lab/ 和你的核心文档是你自己的。\n\n结束时在 worklog 里用一两句话记下做了什么、有什么收获，不需要留证据链。如果只想歇着，说一声就结束。", used, limit, where)
}

// reservePetBrainRun prunes the rolling-hour window, enforces the hourly limit
// and records the new run in one critical section. Callers must run it only
// after all other gates passed, immediately before submitting the autonomous
// turn, so rejected polls neither consume the budget nor inflate the count that
// used to starve every later poll.
func (s *Service) reservePetBrainRun(deviceID string, now time.Time, limit int) error {
	s.petBrainMu.Lock()
	defer s.petBrainMu.Unlock()
	if s.petBrainRuns == nil {
		s.petBrainRuns = map[string][]time.Time{}
	}
	cutoff := now.Add(-time.Hour)
	runs := s.petBrainRuns[deviceID][:0]
	for _, at := range s.petBrainRuns[deviceID] {
		if at.After(cutoff) {
			runs = append(runs, at)
		}
	}
	if limit > 0 && len(runs) >= limit {
		s.petBrainRuns[deviceID] = runs
		return fmt.Errorf("宠物这个小时已经够活跃了")
	}
	s.petBrainRuns[deviceID] = append(runs, now)
	return nil
}

// releasePetBrainRun removes a reservation whose submission failed, so a real
// error does not silently eat the device's hourly budget.
func (s *Service) releasePetBrainRun(deviceID string, at time.Time) {
	s.petBrainMu.Lock()
	defer s.petBrainMu.Unlock()
	runs := s.petBrainRuns[deviceID]
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Equal(at) {
			runs = append(runs[:i], runs[i+1:]...)
			break
		}
	}
	s.petBrainRuns[deviceID] = runs
}

func petActionsFromToolCalls(calls []gateway.ChatToolCall, limit int) []PetBrainAction {
	allowedPlay := map[string]bool{"walk": true, "jump": true, "happy": true, "angry": true}
	allowedZone := map[string]bool{"left": true, "right": true, "top": true, "bottom": true, "dock": true}
	allowedMood := map[string]bool{"neutral": true, "happy": true, "worried": true, "angry": true, "sad": true, "sleepy": true}
	actions := make([]PetBrainAction, 0, limit)
	for _, call := range calls {
		if len(actions) >= limit {
			break
		}
		action := PetBrainAction{}
		switch call.Name {
		case "pet_play":
			var args struct {
				Name string `json:"name"`
			}
			if json.Unmarshal([]byte(call.Arguments), &args) == nil && allowedPlay[args.Name] {
				action = PetBrainAction{Type: "play", Name: args.Name}
			}
		case "pet_move":
			var args struct {
				Zone string `json:"zone"`
			}
			if json.Unmarshal([]byte(call.Arguments), &args) == nil && allowedZone[args.Zone] {
				action = PetBrainAction{Type: "move_to", Zone: args.Zone}
			}
		case "pet_move_to":
			var args struct {
				X          float64 `json:"x"`
				Y          float64 `json:"y"`
				DurationMS int     `json:"duration_ms"`
			}
			if json.Unmarshal([]byte(call.Arguments), &args) == nil && args.X >= 0 && args.X <= 1 && args.Y >= 0 && args.Y <= 1 {
				x, y := args.X, args.Y
				action = PetBrainAction{Type: "move_to", X: &x, Y: &y, DurationMS: args.DurationMS}
			}
		case "pet_walk_path":
			var args struct {
				Points     []PetPoint `json:"points"`
				DurationMS int        `json:"duration_ms"`
			}
			if json.Unmarshal([]byte(call.Arguments), &args) == nil && len(args.Points) >= 2 && len(args.Points) <= 128 {
				valid := true
				for _, point := range args.Points {
					if point.X < 0 || point.X > 1 || point.Y < 0 || point.Y > 1 {
						valid = false
						break
					}
				}
				if valid {
					action = PetBrainAction{Type: "walk_path", Points: args.Points, DurationMS: args.DurationMS}
				}
			}
		case "pet_mood":
			var args struct {
				Mood string `json:"mood"`
			}
			if json.Unmarshal([]byte(call.Arguments), &args) == nil && allowedMood[args.Mood] {
				action = PetBrainAction{Type: "mood", Name: args.Mood}
			}
		case "pet_open_task":
			var args struct {
				Task string `json:"task"`
			}
			if json.Unmarshal([]byte(call.Arguments), &args) == nil && isPetTaskReference(args.Task) {
				action = PetBrainAction{Type: "open_task", Task: strings.TrimSpace(args.Task)}
			}
		case "pet_sleep":
			action = PetBrainAction{Type: "sleep"}
		case "pet_thinking":
			var args struct {
				Active bool `json:"active"`
			}
			if json.Unmarshal([]byte(call.Arguments), &args) == nil {
				action = PetBrainAction{Type: "thinking", Active: args.Active}
			}
		case "pet_wake":
			action = PetBrainAction{Type: "wake"}
		}
		if action.Type != "" {
			actions = append(actions, action)
		}
	}
	return actions
}

func petAutonomousMessage(english bool, idleMinutes int, page string, layout PetLayout) string {
	runtimeState := "Web 前台（你可以使用 pet MCP 控制形象和 owner 互动）"
	if strings.Contains(page, "后台") {
		runtimeState = "后台运行（不要调用 pet MCP 控制形象；专注推进自主议程）"
	}
	if !english {
		return fmt.Sprintf("[自主行为] 距上次自主复盘约 %d 分钟。运行位置：%s。请按宠物身份和自主议程决定要推进的事项；不要只汇报。想做什么就调用宠物工具，不要写代码。当前页面：%s。\n\n页面布局：\n%s", idleMinutes, runtimeState, page, petLayoutPrompt(layout))
	}
	if page == "未知页面" {
		page = "unknown page"
	}
	if strings.Contains(page, "后台") {
		page = "background (server scheduler)"
	}
	runtimeState = "web foreground (you may use pet MCP to control the avatar and interact with the owner)"
	if strings.Contains(page, "background") {
		runtimeState = "background run (do not use pet MCP to control the avatar; focus on advancing the agenda)"
	}
	return fmt.Sprintf("[Autonomous behavior] About %d minutes since the last autonomous review. Runtime: %s. Use your identity and agenda to decide what to advance; do not only report. Use pet tools for anything you want to do, and do not write code. Current page: %s.\n\nPage layout:\n%s", idleMinutes, runtimeState, page, petLayoutPromptEnglish(layout))
}

func (s *Service) petUsesEnglish(ctx context.Context) bool {
	settings, err := s.store.GeneralSettings(ctx)
	return err == nil && settings.Language == domain.LanguageEnglish
}

func petLayoutPromptEnglish(layout PetLayout) string {
	if layout.ViewportWidth <= 0 || layout.ViewportHeight <= 0 {
		return "Page layout unavailable; only zone movement is allowed."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Viewport %dx%d, scroll %.0f; pet rect x=%.0f y=%.0f w=%.0f h=%.0f.\n",
		layout.ViewportWidth, layout.ViewportHeight, layout.ScrollY,
		layout.Pet.X, layout.Pet.Y, layout.Pet.W, layout.Pet.H)
	if layout.Panel != nil {
		fmt.Fprintf(&b, "Chat panel x=%.0f y=%.0f w=%.0f h=%.0f.\n",
			layout.Panel.X, layout.Panel.Y, layout.Panel.W, layout.Panel.H)
	}
	for _, element := range layout.Elements {
		fmt.Fprintf(&b, "- %s: x=%.0f y=%.0f w=%.0f h=%.0f\n",
			element.Name, element.X, element.Y, element.W, element.H)
	}
	b.WriteString("When moving, use pet_move_to x/y viewport fractions; avoid covering inputs, buttons, and chat panel text.")
	return b.String()
}

func petLayoutPrompt(layout PetLayout) string {
	if layout.ViewportWidth <= 0 || layout.ViewportHeight <= 0 {
		return "页面布局未知；只能用区域移动。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "视口 %dx%d，滚动 %.0f；宠物矩形 x=%.0f y=%.0f w=%.0f h=%.0f。\n",
		layout.ViewportWidth, layout.ViewportHeight, layout.ScrollY,
		layout.Pet.X, layout.Pet.Y, layout.Pet.W, layout.Pet.H)
	if layout.Panel != nil {
		fmt.Fprintf(&b, "对话面板 x=%.0f y=%.0f w=%.0f h=%.0f。\n",
			layout.Panel.X, layout.Panel.Y, layout.Panel.W, layout.Panel.H)
	}
	for _, element := range layout.Elements {
		fmt.Fprintf(&b, "- %s: x=%.0f y=%.0f w=%.0f h=%.0f\n",
			element.Name, element.X, element.Y, element.W, element.H)
	}
	b.WriteString("移动时用 pet_move_to 的 x/y 视口比例；避免挡住输入框、按钮和对话面板正文。")
	return b.String()
}

func petPersonaPrompt(identity, principles string) string {
	result := ""
	if strings.TrimSpace(identity) != "" {
		result += "\n身份设定：\n" + identity + "\n"
	}
	if strings.TrimSpace(principles) != "" {
		result += "\n做事准则：\n" + principles + "\n"
	}
	return result
}

func parsePetBrain(text string) PetBrainResult {
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return PetBrainResult{}
	}
	var raw struct {
		Say     string           `json:"say"`
		Actions []PetBrainAction `json:"actions"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &raw); err != nil {
		return PetBrainResult{}
	}
	result := PetBrainResult{Say: strings.TrimSpace(raw.Say)}
	if len([]rune(result.Say)) > 120 {
		result.Say = string([]rune(result.Say)[:120])
	}
	allowedPlay := map[string]bool{"walk": true, "jump": true, "happy": true, "angry": true}
	allowedZone := map[string]bool{"left": true, "right": true, "top": true, "bottom": true, "dock": true}
	for _, action := range raw.Actions {
		if len(result.Actions) >= 2 {
			break
		}
		action.Type = strings.TrimSpace(strings.ToLower(action.Type))
		switch action.Type {
		case "play":
			if allowedPlay[action.Name] {
				result.Actions = append(result.Actions, action)
			}
		case "move_to":
			if allowedZone[action.Zone] {
				result.Actions = append(result.Actions, action)
			} else if action.X != nil && action.Y != nil && *action.X >= 0 && *action.X <= 1 && *action.Y >= 0 && *action.Y <= 1 {
				result.Actions = append(result.Actions, action)
			}
		case "open_task":
			if isPetTaskReference(action.Task) {
				result.Actions = append(result.Actions, action)
			}
		}
	}
	return result
}

type PetSettingsInput struct {
	Enabled   bool   `json:"enabled"`
	Character string `json:"character"`
	// ChatModelID is the legacy single-model field. It is only consulted when
	// no source-first pet selection is present, and it then selects the one
	// unified Provider model. A value that disagrees with the pet selection is
	// ignored: the chat model can no longer move independently.
	ChatModelID string `json:"chat_model_id"`
	// BrainModelID is the legacy pet runtime field. New callers select a
	// source-first runtime with the four PetModel* fields; the catalog model ID
	// is then derived server-side and stored in BrainModelID.
	WorkspaceID       string `json:"pet_workspace_id"`
	BrainModelID      string `json:"brain_model_id"`
	PetModelSource    string `json:"pet_model_source"`
	PetModelID        string `json:"pet_model_id"`
	PetWireModel      string `json:"pet_wire_model"`
	PetCodexAccountID string `json:"pet_codex_account_id"`
	// PetClaudeAccountID picks a managed Claude official account for a
	// claude_native pet runtime; "" selects the runtime Workspace's Claude
	// Code login. nil keeps the stored choice, so older clients that never
	// send the field cannot drop an account they do not know about.
	PetClaudeAccountID *string `json:"pet_claude_account_id"`
	// PetAgyAccountID picks a managed Antigravity CLI account for an
	// agy_native pet runtime; "" selects the runtime Workspace's agy login.
	// nil keeps the stored choice, so older clients that never send the field
	// cannot drop an account they do not know about.
	PetAgyAccountID *string `json:"pet_agy_account_id"`
	// PetFallbackModels is the ordered auth/rate-limit failover chain. nil keeps
	// the stored list (older clients never send it); an empty list clears it.
	PetFallbackModels *[]domain.FallbackModel `json:"pet_fallback_models"`
	Actions           []string                `json:"actions"`
	Identity          string                  `json:"identity"`
	Principles        string                  `json:"principles"`
	IdleMinutes       int                     `json:"idle_minutes"`
	WakeMode          domain.PetWakeMode      `json:"pet_wake_mode"`
	QuietEnabled      *bool                   `json:"quiet_enabled"`
	QuietStart        int                     `json:"quiet_start"`
	QuietEnd          int                     `json:"quiet_end"`
	HourlyLimit       int                     `json:"hourly_limit"`
	// FreeDailyTurns is the pet's daily free-time allowance in Turns; nil keeps
	// the stored value, 0 turns free time off.
	FreeDailyTurns *int `json:"free_daily_turns"`

	AllowViewTasks        *bool `json:"allow_view_tasks"`
	AllowCreateTasks      *bool `json:"allow_create_tasks"`
	AllowCreateWorkspaces *bool `json:"allow_create_workspaces"`
	AllowDelegateAnswers  *bool `json:"allow_delegate_answers"`
	AllowMessageTasks     *bool `json:"allow_message_tasks"`
	AllowManageModels     *bool `json:"allow_manage_models"`
	AllowManageKnowledge  *bool `json:"allow_manage_knowledge"`
	AllowManageChannels   *bool `json:"allow_manage_channels"`
	AllowManageSystem     *bool `json:"allow_manage_system"`
}

// UpdateOwnerPetSettings saves the pet settings page. It shares the setup
// guide's first-wake boundary (onboardingPetMu): a save that arrives while a
// wake sits between its "still asleep?" check and its own save waits for it
// and then applies, and a wake that starts after the save finds the pet
// awake and saves nothing. Neither overwrites the other's newer choice.
func (s *Service) UpdateOwnerPetSettings(ctx context.Context, input PetSettingsInput) (OwnerAssistantView, error) {
	s.onboardingPetMu.Lock()
	defer s.onboardingPetMu.Unlock()
	return s.updateOwnerPetSettingsLocked(ctx, input)
}

// updateOwnerPetSettingsLocked is UpdateOwnerPetSettings for a caller that
// holds onboardingPetMu.
func (s *Service) updateOwnerPetSettingsLocked(ctx context.Context, input PetSettingsInput) (OwnerAssistantView, error) {
	if input.WakeMode != "" && !input.WakeMode.Valid() {
		return OwnerAssistantView{}, fmt.Errorf("pet_wake_mode 必须为 auto 或 scheduled")
	}
	s.petTaskMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.petTaskMu.Unlock()
		}
	}()
	if _, err := s.ensurePetWorkspace(ctx); err != nil {
		return OwnerAssistantView{}, err
	}
	assistant, err := s.store.EnsureOwnerAssistant(ctx, s.now().UTC())
	if err != nil {
		return OwnerAssistantView{}, err
	}
	before := assistant
	workspaceID := strings.TrimSpace(input.WorkspaceID)
	if workspaceID == "" {
		workspaceID = assistant.PetWorkspaceID
	}
	workspace, err := s.store.Workspace(ctx, workspaceID)
	if err != nil || workspace.ProjectID != petProjectID || workspace.ReadOnly {
		return OwnerAssistantView{}, store.ErrInvalidRuntimeWorkspace
	}
	if character := strings.TrimSpace(input.Character); character != "" {
		if !assistantCharacterAllowed(character) {
			return OwnerAssistantView{}, fmt.Errorf("不支持的形象：%s", character)
		}
		assistant.Character = character
	}
	models, err := s.assistantModelOptions(ctx)
	if err != nil {
		return OwnerAssistantView{}, err
	}
	validModel := func(id string) bool {
		for _, model := range models {
			if model.ID == id {
				return true
			}
		}
		return false
	}
	// One model fact: the source-first pet selection below is the only write
	// path. The legacy chat_model_id/brain_model_id inputs are accepted for old
	// clients but map onto the same unified field instead of creating a second
	// chat model. pet_brain_model_id is authoritative; model_id is its mirror.
	petSelectionProvided := strings.TrimSpace(input.PetModelSource) != "" ||
		strings.TrimSpace(input.PetModelID) != "" ||
		strings.TrimSpace(input.PetWireModel) != "" ||
		strings.TrimSpace(input.PetCodexAccountID) != "" ||
		(input.PetClaudeAccountID != nil && strings.TrimSpace(*input.PetClaudeAccountID) != "") ||
		(input.PetAgyAccountID != nil && strings.TrimSpace(*input.PetAgyAccountID) != "")
	if petSelectionProvided {
		if s.petSelectionMatchesStored(ctx, assistant, input) {
			// The submitted runtime is already in effect. Re-resolving it would
			// turn a deleted account or model into a hard failure that blocks
			// unrelated settings such as disabling the pet or changing
			// permissions, so keep the stored selection as-is.
		} else {
			model, resolveErr := s.resolvePetRuntimeSelection(ctx,
				input.PetModelSource, input.PetModelID, input.PetWireModel, input.PetCodexAccountID, stringPointerValue(input.PetAgyAccountID), workspaceID)
			if resolveErr != nil {
				return OwnerAssistantView{}, fmt.Errorf("宠物模型不可用：%w", resolveErr)
			}
			assistant.BrainModelID = model.ID
		}
	} else if brainModelID := strings.TrimSpace(input.BrainModelID); brainModelID != "" {
		if brainModelID == strings.TrimSpace(assistant.BrainModelID) {
			// Legacy field naming the current runtime; nothing to re-resolve.
		} else {
			model, resolveErr := s.resolvePetRuntimeSelection(ctx, "", brainModelID, "", "", "", workspaceID)
			if resolveErr != nil {
				return OwnerAssistantView{}, fmt.Errorf("宠物模型不可用：%w", resolveErr)
			}
			assistant.BrainModelID = model.ID
		}
	} else if chatModelID := strings.TrimSpace(input.ChatModelID); chatModelID != "" {
		// Compatibility with the old single-model setting: an old client that
		// only sent chat_model_id selects that Provider model for chat and
		// autonomy together.
		if !validModel(chatModelID) {
			return OwnerAssistantView{}, fmt.Errorf("聊天模型不可用，请选择 Provider 模型")
		}
		model, resolveErr := s.resolvePetRuntimeSelection(ctx, domain.ModelSourceProvider, chatModelID, "", "", "", workspaceID)
		if resolveErr != nil {
			return OwnerAssistantView{}, fmt.Errorf("宠物模型不可用：%w", resolveErr)
		}
		assistant.BrainModelID = model.ID
	}
	if strings.TrimSpace(assistant.BrainModelID) == "" {
		assistant.BrainModelID = strings.TrimSpace(assistant.ModelID)
	}
	assistant.ModelID = strings.TrimSpace(assistant.BrainModelID)
	claudeAccountID, err := s.petClaudeAccountForSettings(ctx, assistant, input.PetClaudeAccountID)
	if err != nil {
		return OwnerAssistantView{}, fmt.Errorf("宠物模型不可用：%w", err)
	}
	assistant.PetClaudeAccountID = claudeAccountID
	agyAccountID, err := s.petAgyAccountForSettings(ctx, assistant, input.PetAgyAccountID)
	if err != nil {
		return OwnerAssistantView{}, fmt.Errorf("宠物模型不可用：%w", err)
	}
	assistant.PetAgyAccountID = agyAccountID
	if input.PetFallbackModels != nil {
		fallbacks, fallbackErr := s.normalizePetFallbackModelsInput(ctx, assistant.PetFallbackModels, *input.PetFallbackModels, workspaceID)
		if fallbackErr != nil {
			return OwnerAssistantView{}, fallbackErr
		}
		assistant.PetFallbackModels = fallbacks
	}
	allowed := map[string]bool{"walk": true, "jump": true, "happy": true, "angry": true}
	actions := []string{}
	seen := map[string]bool{}
	for _, action := range input.Actions {
		action = strings.TrimSpace(strings.ToLower(action))
		if allowed[action] && !seen[action] {
			seen[action] = true
			actions = append(actions, action)
		}
	}
	if len(actions) == 0 {
		return OwnerAssistantView{}, fmt.Errorf("至少保留一个动作")
	}
	assistant.PetActions = actions
	assistant.PetEnabled = input.Enabled
	idleMinutes := input.IdleMinutes
	if idleMinutes == 0 {
		idleMinutes = 5
	}
	quietStart := input.QuietStart
	quietEnd := input.QuietEnd
	hourlyLimit := input.HourlyLimit
	if idleMinutes < 1 || idleMinutes > 120 {
		return OwnerAssistantView{}, fmt.Errorf("空闲触发时间需在 1–120 分钟")
	}
	if quietStart < 0 || quietStart > 23 || quietEnd < 0 || quietEnd > 23 {
		return OwnerAssistantView{}, fmt.Errorf("免打扰时间需在 0–23 点")
	}
	if hourlyLimit < 0 || hourlyLimit > 60 {
		return OwnerAssistantView{}, fmt.Errorf("每小时上限需在 0–60 次")
	}
	assistant.PetIdleMinutes = idleMinutes
	if input.QuietEnabled != nil {
		assistant.PetQuietEnabled = *input.QuietEnabled
	}
	assistant.PetQuietStart = quietStart
	assistant.PetQuietEnd = quietEnd
	assistant.PetHourlyLimit = hourlyLimit
	if input.FreeDailyTurns != nil {
		if *input.FreeDailyTurns < 0 || *input.FreeDailyTurns > 48 {
			return OwnerAssistantView{}, fmt.Errorf("每日自由活动需在 0–48 次")
		}
		assistant.PetFreeDailyTurns = *input.FreeDailyTurns
	}
	if input.AllowViewTasks != nil {
		assistant.PetAllowViewTasks = *input.AllowViewTasks
	}
	if input.AllowCreateTasks != nil {
		assistant.PetAllowCreateTasks = *input.AllowCreateTasks
	}
	if input.AllowCreateWorkspaces != nil {
		assistant.PetAllowCreateWorkspaces = *input.AllowCreateWorkspaces
	}
	if input.AllowMessageTasks != nil {
		assistant.PetAllowMessageTasks = *input.AllowMessageTasks
	}
	if input.AllowManageModels != nil {
		assistant.PetAllowManageModels = *input.AllowManageModels
	}
	if input.AllowManageKnowledge != nil {
		assistant.PetAllowManageKnowledge = *input.AllowManageKnowledge
	}
	if input.AllowManageChannels != nil {
		assistant.PetAllowManageChannels = *input.AllowManageChannels
	}
	if input.AllowManageSystem != nil {
		assistant.PetAllowManageSystem = *input.AllowManageSystem
	}
	// Identity/principles are system-managed for now; user-supplied values
	// are ignored until the write permission is explicitly enabled.
	assistant.UpdatedAt = s.now().UTC()
	// The creation and notification paths take petTaskMu before scheduling.
	// Holding scheduleMu here also makes pending-wake cancellation atomic with
	// claiming the next Turn after a running one settles.
	s.scheduleMu.Lock()
	settingsErr := s.store.UpdateOwnerPetRuntimeAccounts(ctx, assistant.ID, assistant.PetEnabled, assistant.BrainModelID, assistant.PetClaudeAccountID, assistant.PetAgyAccountID, assistant.PetActions, assistant.UpdatedAt, strings.TrimSpace(input.WorkspaceID))
	if settingsErr == nil && input.WakeMode != "" {
		settingsErr = s.store.UpdateOwnerPetWakeMode(ctx, assistant.ID, input.WakeMode, assistant.UpdatedAt)
	}
	if settingsErr == nil && assistant.PetEnabled {
		// The pet Task keeps the model it currently runs on (possibly a
		// fallback after a failover) until the owner changes the primary
		// model 0. Then the new primary applies from the next Turn, exactly
		// like a manual model change on the Task page; a running Turn is not
		// interrupted. Enabling the pet also applies the saved primary.
		primaryChanged := !before.PetEnabled ||
			strings.TrimSpace(before.BrainModelID) != strings.TrimSpace(assistant.BrainModelID) ||
			strings.TrimSpace(before.PetClaudeAccountID) != strings.TrimSpace(assistant.PetClaudeAccountID) ||
			strings.TrimSpace(before.PetAgyAccountID) != strings.TrimSpace(assistant.PetAgyAccountID)
		if err := s.syncPetTaskRuntime(ctx, assistant.BrainModelID, assistant.PetClaudeAccountID, assistant.PetAgyAccountID, primaryChanged); err != nil {
			settingsErr = fmt.Errorf("宠物 Task 模型同步失败：%w", err)
		}
	}
	s.scheduleMu.Unlock()
	if settingsErr != nil {
		return OwnerAssistantView{}, settingsErr
	}
	if err := s.store.UpdateOwnerAssistant(ctx, assistant); err != nil {
		return OwnerAssistantView{}, err
	}
	if err := s.store.UpdateOwnerPetBudget(ctx, assistant.ID, assistant.PetIdleMinutes, assistant.PetQuietEnabled, assistant.PetQuietStart, assistant.PetQuietEnd, assistant.PetHourlyLimit, assistant.UpdatedAt); err != nil {
		return OwnerAssistantView{}, err
	}
	if err := s.store.UpdateOwnerPetFreeDailyTurns(ctx, assistant.ID, assistant.PetFreeDailyTurns, assistant.UpdatedAt); err != nil {
		return OwnerAssistantView{}, err
	}
	if err := s.store.UpdateOwnerPetPermissions(ctx, assistant.ID,
		assistant.PetAllowViewTasks, assistant.PetAllowCreateTasks,
		assistant.PetAllowCreateWorkspaces, assistant.PetAllowMessageTasks,
		assistant.PetAllowManageModels, assistant.PetAllowManageKnowledge, assistant.PetAllowManageChannels, assistant.PetAllowManageSystem, assistant.UpdatedAt); err != nil {
		return OwnerAssistantView{}, err
	}
	if input.AllowDelegateAnswers != nil {
		if err := s.store.UpdateOwnerPetDelegateAnswers(ctx, assistant.ID, *input.AllowDelegateAnswers, assistant.UpdatedAt); err != nil {
			return OwnerAssistantView{}, err
		}
	}
	if input.PetFallbackModels != nil {
		if err := s.store.UpdateOwnerPetFallbackModels(ctx, assistant.ID, assistant.PetFallbackModels, assistant.UpdatedAt); err != nil {
			return OwnerAssistantView{}, err
		}
	}
	if err := s.store.UpdateOwnerPetIdentity(ctx, assistant.ID, assistant.PetIdentity, assistant.PetPrinciples, assistant.UpdatedAt); err != nil {
		return OwnerAssistantView{}, err
	}
	if state, stateErr := s.OwnerPetState(ctx); stateErr == nil {
		s.publishPetState(state)
	}
	locked = false
	s.petTaskMu.Unlock()
	if !assistant.PetEnabled && workspaceID != assistant.PetWorkspaceID {
		// A queued wake-only Turn may have been cancelled by the switch.
		// Explicit owner messages still need a scheduler pass on the new host.
		if _, _, err := s.scheduleAgent(ctx, petTaskID, "main"); err != nil {
			return OwnerAssistantView{}, err
		}
	}
	return s.OwnerAssistant(ctx)
}

// petClaudeAccountForSettings decides the managed Claude account stored with
// the pet model. Only a claude_native runtime carries one; any other source
// clears it so a stale account cannot resurface when the owner later switches
// back. A newly chosen account is validated here, while an unchanged one is
// kept as-is for the same reason petSelectionMatchesStored keeps an unchanged
// model: a since-deleted account must not block unrelated settings.
func (s *Service) petClaudeAccountForSettings(ctx context.Context, assistant domain.OwnerAssistant, submitted *string) (string, error) {
	stored := strings.TrimSpace(assistant.PetClaudeAccountID)
	model, err := s.store.Model(ctx, strings.TrimSpace(assistant.BrainModelID))
	if err != nil || model.Source != domain.ModelSourceClaudeNative {
		return "", nil
	}
	if submitted == nil {
		return stored, nil
	}
	accountID := strings.TrimSpace(*submitted)
	if accountID == "" || accountID == stored {
		return accountID, nil
	}
	if err := s.claudeAccountAvailable(ctx, accountID); err != nil {
		return "", fmt.Errorf("所选 Claude 官方账号不可用，请重新选择账号")
	}
	return accountID, nil
}

// petClaudeAccountFor is the managed Claude account the pet runtime uses for
// model. It is empty (Workspace login) for every non-claude_native model.
func petClaudeAccountFor(assistant domain.OwnerAssistant, model domain.Model) string {
	if model.Source != domain.ModelSourceClaudeNative {
		return ""
	}
	return strings.TrimSpace(assistant.PetClaudeAccountID)
}

// petAgyAccountForSettings decides the managed Antigravity account stored with
// the pet model. Only an agy_native runtime carries one; any other source
// clears it so a stale account cannot resurface when the owner later switches
// back. A newly chosen account is validated here, while an unchanged one is
// kept as-is so a since-deleted account cannot block unrelated settings.
func (s *Service) petAgyAccountForSettings(ctx context.Context, assistant domain.OwnerAssistant, submitted *string) (string, error) {
	stored := strings.TrimSpace(assistant.PetAgyAccountID)
	model, err := s.store.Model(ctx, strings.TrimSpace(assistant.BrainModelID))
	if err != nil || model.Source != domain.ModelSourceAgyNative {
		return "", nil
	}
	if submitted == nil {
		return stored, nil
	}
	accountID := strings.TrimSpace(*submitted)
	if accountID == "" || accountID == stored {
		return accountID, nil
	}
	if err := s.validatePetAgyAccount(ctx, accountID); err != nil {
		return "", err
	}
	return accountID, nil
}

// petAgyAccountFor is the managed Antigravity account the pet runtime uses for
// model. It is empty (Workspace login) for every non-agy_native model.
func petAgyAccountFor(assistant domain.OwnerAssistant, model domain.Model) string {
	if model.Source != domain.ModelSourceAgyNative {
		return ""
	}
	return strings.TrimSpace(assistant.PetAgyAccountID)
}

// validatePetAgyAccount reports why a chosen Antigravity account cannot run.
// The account must still exist and have a stored credential; an empty ID is
// the Workspace login and never reaches this check.
func (s *Service) validatePetAgyAccount(ctx context.Context, accountID string) error {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil
	}
	account, err := s.store.AgyAccount(ctx, accountID)
	if err != nil || account.DeletionPending || account.Status == domain.AgyAccountDeleted {
		return fmt.Errorf("所选 Antigravity 账号已不存在，请重新选择账号")
	}
	if !account.CredentialConfigured {
		return fmt.Errorf("所选 Antigravity 账号尚未配置凭据，请重新选择账号")
	}
	if s.agyAccounts != nil {
		if err := s.agyAccounts.Select(ctx, accountID); err != nil {
			return fmt.Errorf("所选 Antigravity 账号当前不可用，请重新选择账号")
		}
	}
	return nil
}

func stringPointerValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

// petSelectionMatchesStored reports whether the submitted pet runtime selection
// already names the stored one. The Web picker sends an empty model_id for
// official and claude_native sources and relies on the server to derive the
// catalog id, so an empty id is matched by deriving the expected id from the
// submitted source/wire/account (or from the stored model row when a field is
// omitted). A provider selection's empty model_id means "automatic" and is a
// real change, never an unchanged value. The legacy brain_model_id field is
// still accepted as an exact id comparison.
func (s *Service) petSelectionMatchesStored(ctx context.Context, assistant domain.OwnerAssistant, input PetSettingsInput) bool {
	currentID := strings.TrimSpace(assistant.BrainModelID)
	submittedID := strings.TrimSpace(input.PetModelID)
	if submittedID == "" {
		if legacyID := strings.TrimSpace(input.BrainModelID); legacyID != "" {
			return legacyID == currentID
		}
	}

	stored, storedErr := s.store.Model(ctx, currentID)
	storedFound := storedErr == nil

	source := strings.TrimSpace(input.PetModelSource)
	if source == "" && storedFound {
		source = strings.TrimSpace(stored.Source)
	}
	if source == "" {
		// Without a source or a stored row there is nothing to derive. An
		// exact id match is still the same selection.
		return submittedID != "" && submittedID == currentID
	}
	normalized, ok := domain.NormalizeModelSource(source)
	if !ok {
		return false
	}
	inherit := func(submitted, storedValue string) string {
		if submitted != "" {
			return submitted
		}
		return strings.TrimSpace(storedValue)
	}
	switch normalized {
	case domain.ModelSourceProvider:
		// Empty model_id is the explicit automatic choice. Provider ids are
		// stored literally, so both sides must agree, not inherit.
		if submittedID == "" || submittedID != currentID {
			return false
		}
		if storedFound {
			storedSource := strings.TrimSpace(stored.Source)
			if normalizedStored, normalizedOK := domain.NormalizeModelSource(storedSource); normalizedOK {
				storedSource = normalizedStored
			}
			if storedSource == "" {
				storedSource = domain.ModelSourceProvider
			}
			if storedSource != domain.ModelSourceProvider {
				return false
			}
		}
		return true
	case domain.ModelSourceOfficial:
		wireModel := strings.TrimSpace(input.PetWireModel)
		accountID := strings.TrimSpace(input.PetCodexAccountID)
		if storedFound {
			wireModel = inherit(wireModel, stored.WireModel)
			accountID = inherit(accountID, stored.CodexAccountID)
		}
		if wireModel == "" || accountID == "" {
			return false
		}
		if submittedID != "" && submittedID != currentID {
			return false
		}
		return domain.OfficialCodexModelID(accountID, wireModel) == currentID
	case domain.ModelSourceClaudeNative:
		wireModel := strings.TrimSpace(input.PetWireModel)
		if storedFound {
			wireModel = inherit(wireModel, stored.WireModel)
		}
		if wireModel == "" {
			return false
		}
		if submittedID != "" && submittedID != currentID {
			return false
		}
		return domain.ClaudeNativeModelID(wireModel) == currentID
	case domain.ModelSourceAgyNative:
		if strings.TrimSpace(input.PetCodexAccountID) != "" || (submittedID != "" && submittedID != currentID) {
			return false
		}
		// The managed account is not part of the model identity: switching it is
		// handled by petAgyAccountForSettings and the Task runtime sync, so an
		// account-only change does not need to re-resolve the model.
		wireModel := inherit(strings.TrimSpace(input.PetWireModel), stored.WireModel)
		return storedFound && stored.Source == normalized && wireModel != "" && domain.AgyNativeModelID(wireModel) == currentID
	default:
		return false
	}
}

// petCodexAccountForWireModel resolves an account for an official wire model
// with the same rules as the channel runtime: only configured, ready accounts
// count, one candidate is auto-selected, and an ambiguous match must be made
// explicit instead of silently taking the first row.
func (s *Service) petCodexAccountForWireModel(ctx context.Context, wireModel string) (string, error) {
	accounts, err := s.store.ListCodexAccounts(ctx)
	if err != nil {
		return "", err
	}
	candidates := make([]domain.CodexAccount, 0, len(accounts))
	for _, account := range accounts {
		if !account.CredentialConfigured || account.Status != "ready" {
			continue
		}
		if codexAccountOffersWireModel(account, wireModel) {
			candidates = append(candidates, account)
		}
	}
	switch len(candidates) {
	case 0:
		return "", fmt.Errorf("没有可用的 Codex 官方账号提供模型 %q", wireModel)
	case 1:
		return candidates[0].ID, nil
	default:
		return "", fmt.Errorf("多个 Codex 官方账号提供模型 %q，请明确选择账号", wireModel)
	}
}

// codexAccountOffersWireModel reports whether one Codex account lists a wire
// model in its probed catalog.
func codexAccountOffersWireModel(account domain.CodexAccount, wireModel string) bool {
	for _, option := range account.AvailableModels {
		if option.WireModel == wireModel {
			return true
		}
	}
	return false
}

// resolvePetRuntimeSelection turns the pet settings selection into a catalog
// model. An empty source is inferred from model_id; an official selection
// without an explicit account is resolved only when exactly one configured
// account offers that wire model.
func (s *Service) resolvePetRuntimeSelection(ctx context.Context, source, modelID, wireModel, accountID, agyAccountID string, executionWorkspaceID ...string) (domain.Model, error) {
	workspaceID := petWorkspaceID
	if len(executionWorkspaceID) > 0 {
		workspaceID = executionWorkspaceID[0]
	}
	normalized, ok := domain.NormalizeModelSource(source)
	if !ok {
		return domain.Model{}, fmt.Errorf("model_source 必须是 provider、official、claude_native 或 agy_native")
	}
	modelID = strings.TrimSpace(modelID)
	wireModel = strings.TrimSpace(wireModel)
	accountID = strings.TrimSpace(accountID)
	agyAccountID = strings.TrimSpace(agyAccountID)
	// An agy selection may carry its synthetic catalog ID before any Task has
	// materialized that model row; the wire model is the real identity.
	if modelID != "" && !(normalized == domain.ModelSourceAgyNative && wireModel != "" && modelID == domain.AgyNativeModelID(wireModel)) {
		model, err := s.store.Model(ctx, modelID)
		if err != nil {
			return domain.Model{}, fmt.Errorf("所选模型不存在或已删除")
		}
		modelSource := strings.TrimSpace(model.Source)
		if modelSource == "" {
			modelSource = domain.ModelSourceProvider
		}
		if normalized != "" && normalized != modelSource {
			return domain.Model{}, fmt.Errorf("模型 %q 属于模型源 %s，不能通过 model_source=%s 选择", modelID, modelSource, normalized)
		}
		if normalized == "" {
			normalized = modelSource
		}
		if wireModel == "" {
			wireModel = model.WireModel
		}
		if normalized == domain.ModelSourceAgyNative && wireModel != model.WireModel {
			return domain.Model{}, fmt.Errorf("所选 agy 模型与 wire_model 不一致")
		}
		if accountID == "" {
			accountID = model.CodexAccountID
		}
	}
	if normalized == "" {
		normalized = domain.ModelSourceProvider
	}
	if normalized == domain.ModelSourceProvider && modelID == "" {
		return domain.Model{}, fmt.Errorf("请选择 Provider 宠物运行时模型")
	}
	if normalized == domain.ModelSourceOfficial && wireModel == "" {
		return domain.Model{}, fmt.Errorf("请选择 Codex 官方宠物运行时模型")
	}
	if normalized == domain.ModelSourceAgyNative {
		if accountID != "" {
			return domain.Model{}, fmt.Errorf("Antigravity CLI 不能绑定 Codex 官方账号")
		}
		if wireModel == "" {
			wireModel = "default"
		}
		if err := s.checkPetAgyModel(ctx, workspaceID, wireModel); err != nil {
			return domain.Model{}, err
		}
		if err := s.validatePetAgyAccount(ctx, agyAccountID); err != nil {
			return domain.Model{}, err
		}
	} else if agyAccountID != "" {
		return domain.Model{}, fmt.Errorf("Antigravity 账号只能用于 agy_native 来源")
	}
	if normalized == domain.ModelSourceOfficial && accountID == "" && wireModel != "" {
		resolved, err := s.petCodexAccountForWireModel(ctx, wireModel)
		if err != nil {
			return domain.Model{}, err
		}
		accountID = resolved
	}
	if normalized == domain.ModelSourceOfficial {
		// Validate the official account here so every failure reaches the
		// settings page as business Chinese instead of a storage error.
		account, err := s.store.CodexAccount(ctx, accountID)
		if err != nil {
			return domain.Model{}, fmt.Errorf("所选 Codex 官方账号已删除，请重新选择账号")
		}
		if !account.CredentialConfigured {
			return domain.Model{}, fmt.Errorf("所选 Codex 官方账号尚未配置凭据，请重新选择账号")
		}
		if status := strings.TrimSpace(account.Status); status != "" && status != "ready" {
			return domain.Model{}, fmt.Errorf("所选 Codex 官方账号当前不可用（%s），请重新选择账号", status)
		}
		if !codexAccountOffersWireModel(account, wireModel) {
			return domain.Model{}, fmt.Errorf("所选模型不在该 Codex 官方账号的可用模型列表中")
		}
	}
	model, _, accountID, err := s.resolveRuntimeSelection(ctx, runtimeSelectionInput{
		WorkspaceID: workspaceID, ModelSource: normalized, ModelID: modelID,
		WireModel: wireModel, CodexAccountID: accountID, AgyAccountID: agyAccountID,
	})
	if err != nil {
		return domain.Model{}, petRuntimeSelectionError(normalized, err)
	}
	if model.Source == "" {
		model.Source = normalized
	}
	if accountID != "" && model.CodexAccountID == "" {
		model.CodexAccountID = accountID
	}
	return model, nil
}

// petRuntimeSelectionError replaces storage-level not-found errors with the
// business wording the settings page can show. sql: no rows must never reach
// the owner.
func petRuntimeSelectionError(source string, err error) error {
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if source == domain.ModelSourceOfficial {
		return fmt.Errorf("所选 Codex 官方账号已删除，请重新选择账号")
	}
	return fmt.Errorf("所选模型已删除，请重新选择模型")
}

func (s *Service) OwnerPetActivity(ctx context.Context, limit int) ([]domain.PetEvent, error) {
	return s.store.ListPetEvents(ctx, limit)
}

type PetControlRequest struct {
	Say     string           `json:"say"`
	Actions []PetBrainAction `json:"actions"`
	Actor   string           `json:"actor"`
}

// ControlOwnerPet is the owner/model-facing pet control API. It validates
// intent-level actions and broadcasts them to connected Web clients; it never
// mutates tasks or exposes general AHA operations.
func (s *Service) ControlOwnerPet(ctx context.Context, input PetControlRequest) (PetBrainResult, error) {
	allowedPlay := map[string]bool{"walk": true, "jump": true, "happy": true, "angry": true}
	allowedZone := map[string]bool{"left": true, "right": true, "top": true, "bottom": true, "dock": true}
	allowedMood := map[string]bool{"neutral": true, "happy": true, "worried": true, "angry": true, "sad": true, "sleepy": true}
	result := PetBrainResult{Say: strings.TrimSpace(input.Say)}
	if len([]rune(result.Say)) > 120 {
		return PetBrainResult{}, fmt.Errorf("宠物说话不能超过 120 个字符")
	}
	for _, action := range input.Actions {
		if len(result.Actions) >= 3 {
			break
		}
		action.Type = strings.TrimSpace(strings.ToLower(action.Type))
		action.Name = strings.TrimSpace(strings.ToLower(action.Name))
		action.Zone = strings.TrimSpace(strings.ToLower(action.Zone))
		action.Task = strings.TrimSpace(action.Task)
		switch action.Type {
		case "play":
			if allowedPlay[action.Name] {
				result.Actions = append(result.Actions, action)
			}
		case "move_to":
			if allowedZone[action.Zone] {
				result.Actions = append(result.Actions, action)
			} else if action.X != nil && action.Y != nil && *action.X >= 0 && *action.X <= 1 && *action.Y >= 0 && *action.Y <= 1 {
				result.Actions = append(result.Actions, action)
			}
		case "walk_path":
			if len(action.Points) >= 2 && len(action.Points) <= 32 {
				valid := true
				for _, point := range action.Points {
					if point.X < 0 || point.X > 1 || point.Y < 0 || point.Y > 1 {
						valid = false
						break
					}
				}
				if valid {
					result.Actions = append(result.Actions, action)
				}
			}
		case "mood":
			if allowedMood[action.Name] {
				result.Actions = append(result.Actions, action)
			}
		case "open_task":
			// Accept the internal id and the human-facing code; a background
			// Turn usually sees the code in open_tasks while the Web UI routes
			// by the internal id.
			task, err := s.resolvePetOpenTask(ctx, action.Task)
			if err != nil {
				return PetBrainResult{}, err
			}
			action.Task = task.ID
			result.Actions = append(result.Actions, action)
		case "sleep", "wake", "thinking":
			result.Actions = append(result.Actions, action)
		}
	}
	if result.Say == "" && len(result.Actions) == 0 {
		return PetBrainResult{}, fmt.Errorf("没有可执行的宠物动作")
	}
	// Persist open_task before publishing. A connected Web client still gets
	// the live event, but a background Turn with no client attached now leaves
	// a durable, single-use navigation request instead of losing the action.
	for i := range result.Actions {
		if result.Actions[i].Type != "open_task" {
			continue
		}
		queued, err := s.QueuePetNavigation(ctx, result.Actions[i].Task)
		if err != nil {
			return PetBrainResult{}, fmt.Errorf("排队打开 Task 失败：%w", err)
		}
		result.Actions[i].NavigationID = queued.ID
		result.NavigationID = queued.ID
		result.NavigationStatus = queued.Status
		result.NavigationExpiresAt = queued.ExpiresAt.Format(time.RFC3339)
	}
	s.hub.Publish("", domain.Event{
		ID: domain.NewID("pet_event"), AggregateType: "pet", AggregateID: "owner_pet",
		Type: "pet_action", OccurredAt: s.now().UTC(),
		Data: map[string]any{"say": result.Say, "actions": result.Actions},
	})
	actor := strings.TrimSpace(input.Actor)
	if actor == "" {
		actor = "api"
	}
	detail, _ := json.Marshal(map[string]any{"say": result.Say, "actions": result.Actions})
	_ = s.store.AppendPetEvent(ctx, domain.PetEvent{
		ID: domain.NewID("pet_event"), At: s.now().UTC(), Actor: actor, Kind: "control",
		Detail: string(detail), Status: "acted",
	})
	return result, nil
}

func (s *Service) PetMCPTools(ctx context.Context) []gateway.ChatTool {
	// Tools are always advertised so a permission change takes effect without a
	// backend-session reset; PetMCPTool enforces the switch on every call.
	return advertisedPetMCPTools()
}

func allPetMCPTools() []gateway.ChatTool {
	tools := append([]gateway.ChatTool(nil), assistantPetTools()...)
	return append(tools, ahaPetTools()...)
}

func petToolAllowed(assistant domain.OwnerAssistant, name string) bool {
	switch name {
	case "aha_overview", "aha_pet_work_state", "aha_pet_permissions", "aha_request_permission_change", "aha_capabilities", "pet_request_approval", "pet_list_approvals", "pet_submit_idea", "aha_ack_knowledge_sync_notification", "aha_recover_knowledge_sync":
		return true
	case "pet_recheck_work", "pet_hand_back_task", "pet_reclaim_task":
		// Follow-up of a Task the pet did not create still needs view_tasks;
		// the handler checks it per Task.
		return true
	case "pet_say", "pet_play", "pet_move_to", "pet_walk_path", "pet_mood", "pet_open_task", "pet_thinking", "pet_sleep", "pet_wake",
		"pet_update_core", "pet_write_worklog":
		return true
	case "aha_task_detail", "aha_task_conversation", "aha_task_turns", "aha_model_catalog", "aha_list_task_attachments", "aha_hardware_resources", "aha_task_hardware", "aha_task_channel_route", "aha_list_remote_tasks", "pet_watch_task", "pet_unwatch_task":
		return assistant.PetAllowViewTasks
	case "aha_list_knowledge", "aha_knowledge_detail", "aha_skill_detail", "aha_list_prompt_templates":
		return assistant.PetAllowViewTasks || assistant.PetAllowManageKnowledge
	case "aha_list_skills":
		// create_tasks may attach Skill IDs to aha_create_task/aha_update_task, so
		// it must be able to discover them. Mutating Skill tools stay behind
		// manage_knowledge.
		return assistant.PetAllowViewTasks || assistant.PetAllowManageKnowledge || assistant.PetAllowCreateTasks
	case "aha_submit_knowledge", "aha_create_skill", "aha_update_skill", "aha_delete_skill", "aha_delete_knowledge", "aha_prompt_template_detail", "aha_update_prompt_template", petKnowledgeMove, petKnowledgeArchive, petKnowledgeCreateTopic:
		return assistant.PetAllowManageKnowledge
	case "aha_list_channels", "aha_channel_detail", "aha_list_channel_destinations", "aha_channel_contacts", ChannelDocumentToolName:
		return assistant.PetAllowViewTasks || assistant.PetAllowManageChannels
	case "aha_send_channel_message", "aha_set_channel_enabled", "aha_reset_channel_binding", "aha_archive_channel", "aha_purge_channel", ChannelDocumentWriteToolName:
		return assistant.PetAllowManageChannels
	case "aha_system_settings":
		return assistant.PetAllowViewTasks || assistant.PetAllowManageSystem
	case "aha_update_security_settings", "aha_delete_hardware_resource",
		"aha_create_hardware_resource", "aha_update_hardware_resource",
		"aha_mail_resources", "aha_create_mail_account", "aha_update_mail_account",
		"aha_create_mail_template", "aha_update_mail_template",
		"aha_create_mail_binding", "aha_update_mail_binding",
		"aha_delete_mail_resource", "aha_task_mail", "aha_update_task_mail",
		"aha_list_mcp_servers", "aha_test_mcp_server", "aha_list_task_mcp_servers",
		"aha_set_task_mcp_servers", "aha_request_mcp_server_create",
		"aha_request_mcp_server_update", "aha_request_mcp_server_delete":
		return assistant.PetAllowManageSystem
	case "aha_list_projects":
		return assistant.PetAllowViewTasks || assistant.PetAllowCreateTasks || assistant.PetAllowCreateWorkspaces
	case "aha_create_task", "aha_start_task", "aha_takeover_remote_task", "aha_complete_task", "aha_finalize_task_worktree", "aha_request_code_review", "aha_delete_task", "aha_reopen_task", "aha_interrupt_task", "aha_update_task", "aha_update_task_agent", "aha_upload_task_attachment", "aha_delete_task_attachment", "aha_copy_task_attachment", "aha_update_task_hardware", "aha_bind_task_channel", "aha_unbind_task_channel", "aha_retire_remote_task_mirror", "aha_compact_task_session", "aha_reset_task_session",
		petTaskCancelDraft:
		return assistant.PetAllowCreateTasks
	case "aha_create_project", "aha_create_workspace", "aha_takeover_remote_workspace", "aha_update_project", "aha_delete_project", "aha_update_workspace", "aha_delete_workspace", "aha_detect_workspace", "aha_retire_remote_workspace_mirror":
		return assistant.PetAllowCreateWorkspaces
	case "aha_send_task_message":
		return assistant.PetAllowMessageTasks
	case "aha_create_provider", "aha_update_provider", "aha_delete_provider", "aha_detect_models",
		"aha_create_model", "aha_update_model", "aha_delete_model", "aha_delete_models",
		"aha_create_env_group", "aha_update_env_group", "aha_delete_env_group", "aha_restore_previous_credential":
		return assistant.PetAllowManageModels
	default:
		return false
	}
}

func isAhaPetTool(name string) bool {
	for _, tool := range ahaPetTools() {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func ahaPetTools() []gateway.ChatTool {
	return []gateway.ChatTool{
		ChannelDocumentTool(),
		ChannelDocumentWriteTool(),
		{Name: "aha_overview", Description: "Summarize AHA projects, Tasks, channels and items needing attention.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_pet_work_state", Description: "Read work state, approvals and agenda on wake. Inspection: waiting_user_total is global; pet_* counts followed Tasks.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"history_limit": map[string]any{
					"type": "integer", "minimum": 0, "maximum": 50, "description": "Per list. Default 8; 0 omits.",
				},
				"include_turn_results": map[string]any{"type": "boolean"},
				"turn_result_chars": map[string]any{
					"type": "integer", "minimum": 0, "maximum": 20000, "description": "Code points per result; 0 = unlimited.",
				},
			},
		}},
		{Name: "aha_ack_knowledge_sync_notification", Description: "Acknowledge sync notices without repairing or resuming sync.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"ids": map[string]any{
					"type": "array", "minItems": 1, "items": map[string]any{"type": "string"}, "description": "IDs from aha_pet_work_state.notifications.",
				},
			}, "required": []string{"ids"},
		}},
		{Name: "aha_recover_knowledge_sync", Description: "Resume paused auto-sync after repair. Does not run Git, enable sync or clear notices.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_pet_permissions", Description: "Read the pet permission switches.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_capabilities", Description: "List allowed tools, actions and live pet permissions.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_request_permission_change", Description: "Request owner approval to change a pet permission. Never self-grants.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"permission": map[string]any{"type": "string", "enum": []string{
					"view_tasks", "create_tasks", "create_workspaces", "message_tasks",
					"manage_models", "manage_knowledge", "manage_channels", "manage_system",
				}},
				"enabled": map[string]any{"type": "boolean"},
				"reason":  map[string]any{"type": "string"},
			}, "required": []string{"permission", "enabled", "reason"},
		}},
		{Name: "aha_task_detail", Description: "Read Task, agents, state card and Turn result. Continue with turn_id and offset=next_offset.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id": map[string]any{"type": "string"},
				"turn_id": map[string]any{"type": "string", "description": "Default: latest Turn."},
				"offset":  map[string]any{"type": "integer", "minimum": 0, "description": "Code-point offset. Default 0."},
				"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": petTaskDetailResultLimit, "description": "Code points. Default 2000."},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_list_projects", Description: "List projects and their Workspaces.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_list_remote_tasks", Description: "List read-only remote Task mirrors.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"project_id": map[string]any{"type": "string"},
			},
		}},
		{Name: "aha_list_knowledge", Description: "List project/global knowledge.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"scope":      map[string]any{"type": "string", "enum": []string{"project", "global"}},
				"project_id": map[string]any{"type": "string"},
				"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
				"query":      map[string]any{"type": "string"},
				"offset":     map[string]any{"type": "integer", "minimum": 0},
			},
		}},
		{Name: "aha_knowledge_detail", Description: "Read one knowledge entry by ID, or by slug or relative .md link in scope.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"knowledge_id": map[string]any{"type": "string"},
				"slug":         map[string]any{"type": "string"},
				"scope":        map[string]any{"type": "string", "enum": []string{"project", "global"}},
				"project_id":   map[string]any{"type": "string"},
			},
		}},
		{Name: "aha_submit_knowledge", Description: "Submit knowledge candidates for owner review.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"scope":      map[string]any{"type": "string", "enum": []string{"project", "global"}},
				"project_id": map[string]any{"type": "string", "description": "Required for project."},
				"candidates": map[string]any{"type": "array", "items": map[string]any{
					"type": "object", "properties": map[string]any{
						"entry_id":        map[string]any{"type": "string", "description": "For revisions."},
						"base_revision":   map[string]any{"type": "integer"},
						"parent_id":       map[string]any{"type": "string"},
						"slug":            map[string]any{"type": "string"},
						"sort_order":      map[string]any{"type": "integer"},
						"is_index":        map[string]any{"type": "boolean"},
						"type":            map[string]any{"type": "string", "enum": []string{"practice", "diagnostic"}},
						"title":           map[string]any{"type": "string"},
						"body":            map[string]any{"type": "string"},
						"confidence":      map[string]any{"type": "number", "minimum": 0, "maximum": 1},
						"product_line_id": map[string]any{"type": "string"},
						"reason":          map[string]any{"type": "string"},
					}, "required": []string{"title", "body"},
				}},
			}, "required": []string{"candidates"},
		}},
		{Name: "aha_list_skills", Description: "List project/global Skills.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"scope":      map[string]any{"type": "string", "enum": []string{"project", "global"}},
				"project_id": map[string]any{"type": "string"},
				"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
			},
		}},
		{Name: "aha_skill_detail", Description: "Read a Skill and optionally its files.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"skill_id":      map[string]any{"type": "string"},
				"include_files": map[string]any{"type": "boolean", "description": "Read files before editing them."},
			}, "required": []string{"skill_id"},
		}},
		{Name: "aha_create_skill", Description: "Create a project/global Skill; supplied files must include SKILL.md.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"scope":        map[string]any{"type": "string", "enum": []string{"project", "global"}},
				"project_id":   map[string]any{"type": "string", "description": "Required for project scope."},
				"name":         map[string]any{"type": "string"},
				"description":  map[string]any{"type": "string"},
				"instructions": map[string]any{"type": "string"},
				"status":       map[string]any{"type": "string", "enum": []string{"active", "draft", "disabled"}},
				"enabled":      map[string]any{"type": "boolean"},
				"files": map[string]any{
					"type": "array", "description": "Full package including SKILL.md. Omit to keep other files.",
					"items": map[string]any{
						"type": "object", "properties": map[string]any{
							"path":    map[string]any{"type": "string"},
							"content": map[string]any{"type": "string"},
						}, "required": []string{"path", "content"},
					},
				},
			}, "required": []string{"name", "instructions"},
		}},
		{Name: "aha_update_skill", Description: "Update a Skill; supplied files replace its package.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"skill_id":     map[string]any{"type": "string"},
				"name":         map[string]any{"type": "string"},
				"description":  map[string]any{"type": "string"},
				"instructions": map[string]any{"type": "string"},
				"status":       map[string]any{"type": "string", "enum": []string{"active", "draft", "disabled"}},
				"enabled":      map[string]any{"type": "boolean"},
				"files": map[string]any{
					"type": "array", "description": "Full package including SKILL.md. Omit to keep other files.",
					"items": map[string]any{
						"type": "object", "properties": map[string]any{
							"path":    map[string]any{"type": "string"},
							"content": map[string]any{"type": "string"},
						}, "required": []string{"path", "content"},
					},
				},
			}, "required": []string{"skill_id"},
		}},
		{Name: "aha_delete_skill", Description: "Request owner approval to delete a Skill.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"skill_id": map[string]any{"type": "string"},
				"reason":   map[string]any{"type": "string"},
			}, "required": []string{"skill_id", "reason"},
		}},
		{Name: "aha_delete_knowledge", Description: "Request owner approval to delete knowledge.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"knowledge_id": map[string]any{"type": "string"},
				"reason":       map[string]any{"type": "string"},
			}, "required": []string{"knowledge_id", "reason"},
		}},
		{Name: "aha_list_prompt_templates", Description: "List Prompt template metadata.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_prompt_template_detail", Description: "Read a Prompt template. Protected templates are read-only.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"template_id": map[string]any{"type": "string"}}, "required": []string{"template_id"},
		}},
		{Name: "aha_update_prompt_template", Description: "Request owner approval to edit a non-protected Prompt template.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"template_id": map[string]any{"type": "string"},
				"content":     map[string]any{"type": "string"},
				"reason":      map[string]any{"type": "string"},
			}, "required": []string{"template_id", "content", "reason"},
		}},
		{Name: "aha_list_channels", Description: "List channel instances and health without credentials.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_channel_detail", Description: "Read a channel and its endpoints without credentials.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"instance_id": map[string]any{"type": "string"}}, "required": []string{"instance_id"},
		}},
		{Name: "aha_list_channel_destinations", Description: "List channel destinations.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_channel_contacts", Description: "List a conversation's contacts and mention IDs.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"conversation_id": map[string]any{"type": "string"}}, "required": []string{"conversation_id"},
		}},
		{Name: "aha_send_channel_message", Description: "Request Owner approval to send. Groups use mention_identity_link_ids or mention_none. Typed names do not mention people.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":                   map[string]any{"type": "string"},
				"conversation_id":           map[string]any{"type": "string"},
				"message":                   map[string]any{"type": "string"},
				"reason":                    map[string]any{"type": "string", "description": "At least 8 characters."},
				"mention_identity_link_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"mention_none":              map[string]any{"type": "boolean", "description": "For untargeted group announcements."},
				"attachment_ids":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "required": []string{"task_id", "message", "reason"},
		}},
		{Name: "aha_set_channel_enabled", Description: "Request owner approval to enable or disable a channel.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"instance_id": map[string]any{"type": "string"},
				"enabled":     map[string]any{"type": "boolean"},
			}, "required": []string{"instance_id", "enabled"},
		}},
		{Name: "aha_reset_channel_binding", Description: "Request owner approval to reset bindings and credentials.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"instance_id": map[string]any{"type": "string"},
				"reason":      map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"instance_id", "reason"},
		}},
		{Name: "aha_archive_channel", Description: "Request owner approval to stop and archive a channel.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"instance_id": map[string]any{"type": "string"},
				"reason":      map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"instance_id", "reason"},
		}},
		{Name: "aha_purge_channel", Description: "Request owner approval to permanently purge an archived channel.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"instance_id": map[string]any{"type": "string"},
				"reason":      map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"instance_id", "reason"},
		}},
		{Name: "aha_system_settings", Description: "Read redacted security and proxy settings.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_update_security_settings", Description: "Request owner approval to change access scope and Origin validation.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"validate_origin": map[string]any{"type": "boolean"},
				"access_scope":    map[string]any{"type": "string", "enum": []string{"local", "lan"}},
				"reason":          map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"validate_origin", "reason"},
		}},
		{Name: "aha_model_catalog", Description: "List models, providers and env groups without credentials. Adds Codex/Agy account summaries with manage_models.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_create_provider", Description: "Create a model provider. API key is never returned.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"name":               map[string]any{"type": "string"},
				"base_url":           map[string]any{"type": "string"},
				"anthropic_base_url": map[string]any{"type": "string"},
				"auth_style":         map[string]any{"type": "string"},
				"api_key":            map[string]any{"type": "string"},
			}, "required": []string{"name", "base_url"},
		}},
		{Name: "aha_update_provider", Description: "Update a provider. Omit API key to keep it.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"provider_id":        map[string]any{"type": "string"},
				"name":               map[string]any{"type": "string"},
				"base_url":           map[string]any{"type": "string"},
				"anthropic_base_url": map[string]any{"type": "string"},
				"auth_style":         map[string]any{"type": "string"},
				"api_key":            map[string]any{"type": "string"},
				"reason":             map[string]any{"type": "string", "description": "At least 8 characters for credential changes or deletion."},
			}, "required": []string{"provider_id", "name", "base_url"},
		}},
		{Name: "aha_delete_provider", Description: "Request owner approval to delete a provider with no model references.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"provider_id": map[string]any{"type": "string"},
				"reason":      map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"provider_id", "reason"},
		}},
		{Name: "aha_detect_models", Description: "Detect models from a provider without returning credentials.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"provider_id": map[string]any{"type": "string"}}, "required": []string{"provider_id"},
		}},
		{Name: "aha_create_model", Description: "Create a provider model.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"display_name":             map[string]any{"type": "string"},
				"provider_id":              map[string]any{"type": "string"},
				"backend":                  map[string]any{"type": "string"},
				"wire_model":               map[string]any{"type": "string"},
				"wire_api":                 map[string]any{"type": "string"},
				"context_window":           map[string]any{"type": "integer"},
				"max_output_tokens":        map[string]any{"type": "integer"},
				"auto_compact_window":      map[string]any{"type": "integer"},
				"default_reasoning_effort": map[string]any{"type": "string"},
				"default_env_group_id":     map[string]any{"type": "string"},
			}, "required": []string{"display_name", "provider_id", "backend", "wire_model"},
		}},
		{Name: "aha_update_model", Description: "Patch a model.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"model_id":                 map[string]any{"type": "string"},
				"display_name":             map[string]any{"type": "string"},
				"provider_id":              map[string]any{"type": "string"},
				"backend":                  map[string]any{"type": "string"},
				"wire_model":               map[string]any{"type": "string"},
				"wire_api":                 map[string]any{"type": "string"},
				"context_window":           map[string]any{"type": "integer"},
				"max_output_tokens":        map[string]any{"type": "integer"},
				"auto_compact_window":      map[string]any{"type": "integer"},
				"default_reasoning_effort": map[string]any{"type": "string"},
				"default_env_group_id":     map[string]any{"type": "string"},
			}, "required": []string{"model_id"},
		}},
		{Name: "aha_delete_model", Description: "Request owner approval to delete one model.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"model_id": map[string]any{"type": "string"},
				"reason":   map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"model_id", "reason"},
		}},
		{Name: "aha_delete_models", Description: "Request one owner approval for atomic deletion. A missing model aborts the batch.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"model_ids": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 100,
				},
				"reason": map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"model_ids", "reason"},
		}},
		{Name: "aha_create_env_group", Description: "Create an env group. Environment values are not returned.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"name":        map[string]any{"type": "string"},
				"provider_id": map[string]any{"type": "string"},
				"backend":     map[string]any{"type": "string"},
				"environment": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			}, "required": []string{"name", "provider_id", "backend"},
		}},
		{Name: "aha_update_env_group", Description: "Patch an env group. Supplied environment replaces the prior set and preserves one rollback generation.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"env_group_id": map[string]any{"type": "string"},
				"name":         map[string]any{"type": "string"},
				"provider_id":  map[string]any{"type": "string"},
				"backend":      map[string]any{"type": "string"},
				"environment":  map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
				"reason":       map[string]any{"type": "string", "description": "At least 8 characters for environment changes or deletion."},
			}, "required": []string{"env_group_id"},
		}},
		{Name: "aha_restore_previous_credential", Description: "Swap a Provider key or Env Group environment with its previous version. Returns no secret values.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"target": map[string]any{"type": "string", "enum": []string{"provider", "env_group"}},
				"id":     map[string]any{"type": "string", "description": "Provider or Env Group ID."},
			}, "required": []string{"target", "id"},
		}},
		{Name: "aha_delete_env_group", Description: "Request owner approval to delete an env group.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"env_group_id": map[string]any{"type": "string"},
				"reason":       map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"env_group_id", "reason"},
		}},
		{Name: "aha_create_task", Description: "Create Task. Defaults: start, high, full access, never, Git worktree/non-Git inplace. Infer source from catalog. agy_native: wire_model or CLI default. Others: pet model. Official may select one ready account. Empty agy/Claude IDs use host login. Add skill_ids to defaults. Invalid IDs fail.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"project_id":        map[string]any{"type": "string"},
				"workspace_id":      map[string]any{"type": "string"},
				"title":             map[string]any{"type": "string"},
				"request":           map[string]any{"type": "string"},
				"model_id":          map[string]any{"type": "string"},
				"model_source":      map[string]any{"type": "string", "enum": []string{"provider", "official", "claude_native", "agy_native"}},
				"wire_model":        map[string]any{"type": "string"},
				"codex_account_id":  map[string]any{"type": "string"},
				"agy_account_id":    map[string]any{"type": "string"},
				"claude_account_id": map[string]any{"type": "string"},
				"reasoning_effort":  map[string]any{"type": "string", "description": "Model-declared tier."},
				"filesystem":        map[string]any{"type": "string", "enum": []string{"read-only", "workspace-write", "danger-full-access"}},
				"approval":          map[string]any{"type": "string", "enum": []string{"never", "auto"}},
				"isolation":         map[string]any{"type": "string", "enum": []string{"worktree", "inplace"}},
				"base_ref":          map[string]any{"type": "string", "description": "Worktree base branch, tag or commit."},
				"start":             map[string]any{"type": "boolean"},
				"skill_ids":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "required": []string{"project_id", "workspace_id", "title", "request"},
		}},
		{Name: "aha_start_task", Description: "Start a draft Task.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id": map[string]any{"type": "string"},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_takeover_remote_task", Description: "Take over a read-only Task locally in its Project. Confirm all hardware groups.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":            map[string]any{"type": "string"},
				"workspace_id":       map[string]any{"type": "string"},
				"title":              map[string]any{"type": "string"},
				"request":            map[string]any{"type": "string"},
				"backend":            map[string]any{"type": "string"},
				"model_source":       map[string]any{"type": "string"},
				"model_id":           map[string]any{"type": "string"},
				"wire_model":         map[string]any{"type": "string"},
				"codex_account_id":   map[string]any{"type": "string"},
				"reasoning_effort":   map[string]any{"type": "string"},
				"filesystem":         map[string]any{"type": "string", "enum": []string{"read-only", "workspace-write", "danger-full-access"}},
				"approval":           map[string]any{"type": "string", "enum": []string{"never", "auto"}},
				"proxy_enabled":      map[string]any{"type": "boolean"},
				"fast_mode":          map[string]any{"type": "boolean"},
				"collaboration_mode": map[string]any{"type": "string", "enum": []string{"single", "auto"}},
				"max_agents":         map[string]any{"type": "integer", "minimum": 1, "maximum": 3},
				"groups": map[string]any{"type": "array", "items": map[string]any{
					"type": "object", "properties": map[string]any{
						"id":          map[string]any{"type": "string"},
						"description": map[string]any{"type": "string"},
						"mode":        map[string]any{"type": "string", "enum": []string{"off", "serial", "network", "both"}},
						"serial": map[string]any{"type": "object", "properties": map[string]any{
							"device":   map[string]any{"type": "string"},
							"baudrate": map[string]any{"type": "integer"},
						}},
						"network": map[string]any{"type": "object", "properties": map[string]any{
							"host":           map[string]any{"type": "string"},
							"port":           map[string]any{"type": "integer"},
							"protocol":       map[string]any{"type": "string", "enum": []string{"telnet", "raw", "ssh", "adb"}},
							"ssh_auth":       map[string]any{"type": "string", "enum": []string{"auto", "password", "key"}},
							"adb_connection": map[string]any{"type": "string", "enum": []string{"wireless", "tcp", "usb"}},
							"adb_serial":     map[string]any{"type": "string"},
						}},
						"username":                map[string]any{"type": "string"},
						"password":                map[string]any{"type": "string"},
						"reuse_remote_credential": map[string]any{"type": "boolean"},
					}, "required": []string{"id"},
				}},
			}, "required": []string{"task_id", "workspace_id"},
		}},
		{Name: "aha_create_project", Description: "Create a project.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"name":                map[string]any{"type": "string"},
				"description":         map[string]any{"type": "string"},
				"project_type":        map[string]any{"type": "string", "enum": []string{"folder", "git"}},
				"repository_identity": map[string]any{"type": "string"},
				"default_branch":      map[string]any{"type": "string"},
				"knowledge_policy":    map[string]any{"type": "string", "enum": []string{"enabled", "disabled"}},
			}, "required": []string{"name"},
		}},
		{Name: "aha_create_workspace", Description: "Create a Workspace in an existing project. Native paths must exist.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"project_id":   map[string]any{"type": "string"},
				"name":         map[string]any{"type": "string"},
				"transport":    map[string]any{"type": "string", "enum": []string{"native", "wsl", "ssh"}},
				"root_path":    map[string]any{"type": "string"},
				"distro":       map[string]any{"type": "string"},
				"ssh_host":     map[string]any{"type": "string"},
				"ssh_user":     map[string]any{"type": "string"},
				"ssh_port":     map[string]any{"type": "integer"},
				"ssh_auth":     map[string]any{"type": "string", "enum": []string{"auto", "password", "key"}},
				"ssh_password": map[string]any{"type": "string"},
			}, "required": []string{"project_id", "name", "root_path"},
		}},
		{Name: "aha_takeover_remote_workspace", Description: "Take over a read-only Workspace mirror with explicit local path and transport.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"workspace_id":            map[string]any{"type": "string"},
				"name":                    map[string]any{"type": "string"},
				"locality":                map[string]any{"type": "string"},
				"transport":               map[string]any{"type": "string", "enum": []string{"native", "wsl", "ssh"}},
				"root_path":               map[string]any{"type": "string"},
				"distro":                  map[string]any{"type": "string"},
				"ssh_host":                map[string]any{"type": "string"},
				"ssh_user":                map[string]any{"type": "string"},
				"ssh_port":                map[string]any{"type": "integer"},
				"ssh_auth":                map[string]any{"type": "string", "enum": []string{"auto", "password", "key"}},
				"ssh_password":            map[string]any{"type": "string"},
				"reuse_remote_credential": map[string]any{"type": "boolean"},
			}, "required": []string{"workspace_id", "transport", "root_path"},
		}},
		{Name: "aha_update_project", Description: "Patch project metadata and policy.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"project_id":          map[string]any{"type": "string"},
				"name":                map[string]any{"type": "string"},
				"description":         map[string]any{"type": "string"},
				"project_type":        map[string]any{"type": "string", "enum": []string{"folder", "git"}},
				"repository_identity": map[string]any{"type": "string"},
				"default_branch":      map[string]any{"type": "string"},
				"knowledge_policy":    map[string]any{"type": "string", "enum": []string{"enabled", "disabled"}},
			}, "required": []string{"project_id"},
		}},
		{Name: "aha_delete_project", Description: "Request owner approval to delete a project and its local Tasks and Workspaces.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"project_id": map[string]any{"type": "string"},
				"reason":     map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"project_id", "reason"},
		}},
		{Name: "aha_update_workspace", Description: "Patch a Workspace.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"workspace_id":       map[string]any{"type": "string"},
				"name":               map[string]any{"type": "string"},
				"root_path":          map[string]any{"type": "string"},
				"transport":          map[string]any{"type": "string", "enum": []string{"native", "wsl", "ssh"}},
				"distro":             map[string]any{"type": "string"},
				"ssh_host":           map[string]any{"type": "string"},
				"ssh_user":           map[string]any{"type": "string"},
				"ssh_port":           map[string]any{"type": "integer"},
				"ssh_auth":           map[string]any{"type": "string", "enum": []string{"auto", "password", "key"}},
				"ssh_password":       map[string]any{"type": "string"},
				"clear_ssh_password": map[string]any{"type": "boolean"},
			}, "required": []string{"workspace_id"},
		}},
		{Name: "aha_delete_workspace", Description: "Request owner approval to delete a Workspace and its local Tasks.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"workspace_id": map[string]any{"type": "string"},
				"reason":       map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"workspace_id", "reason"},
		}},
		{Name: "aha_detect_workspace", Description: "Detect Workspace environment and health.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"workspace_id": map[string]any{"type": "string"}}, "required": []string{"workspace_id"},
		}},
		{Name: "aha_retire_remote_task_mirror", Description: "Retire a remote read-only Task mirror.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_retire_remote_workspace_mirror", Description: "Retire a remote read-only Workspace mirror.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"workspace_id": map[string]any{"type": "string"}}, "required": []string{"workspace_id"},
		}},
		{Name: "aha_send_task_message", Description: "Send as pet to another Task with message_tasks permission. Copies pet attachments and returns target IDs.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":        map[string]any{"type": "string"},
				"content":        map[string]any{"type": "string"},
				"attachment_ids": map[string]any{"type": "array", "maxItems": 8, "items": map[string]any{"type": "string"}, "description": "Pet attachments or target Task's unbound attachments. Copies up to 200 MiB each. Use returned IDs at the target."},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_list_task_attachments", Description: "List Task attachment metadata.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_upload_task_attachment", Description: "Upload a base64 attachment. Stored file limit: 200 MiB.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":        map[string]any{"type": "string"},
				"name":           map[string]any{"type": "string"},
				"media_type":     map[string]any{"type": "string"},
				"content_base64": map[string]any{"type": "string"},
			}, "required": []string{"task_id", "content_base64"},
		}},
		{Name: "aha_delete_task_attachment", Description: "Delete an unbound Task attachment.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":       map[string]any{"type": "string"},
				"attachment_id": map[string]any{"type": "string"},
			}, "required": []string{"task_id", "attachment_id"},
		}},
		{Name: "aha_copy_task_attachment", Description: "Copy an attachment within its Task to a new unbound ID for resend after a failed or interrupted Turn. The original message keeps its attachment.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":       map[string]any{"type": "string"},
				"attachment_id": map[string]any{"type": "string"},
			}, "required": []string{"task_id", "attachment_id"},
		}},
		{Name: "aha_hardware_resources", Description: "List bindable hardware without credentials.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_delete_hardware_resource", Description: "Request owner approval to delete hardware.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"resource_id": map[string]any{"type": "string"},
				"reason":      map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"resource_id", "reason"},
		}},
		{Name: "aha_create_hardware_resource", Description: "Create serial or network hardware. Defaults to read_write. Owner sets credentials in Web.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"id":          map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"notes":       map[string]any{"type": "string"},
				"mode": map[string]any{"type": "string", "enum": []string{
					domain.HardwareModeSerial, domain.HardwareModeNetwork,
				}},
				"access": map[string]any{"type": "string", "enum": []string{
					domain.HardwareAccessReadOnly, domain.HardwareAccessReadWrite,
				}},
				"serial": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"device":   map[string]any{"type": "string"},
						"baudrate": map[string]any{"type": "integer", "minimum": 1},
					},
				},
				"network": map[string]any{
					"type": "object", "description": "ADB: owner pairs wireless in Web. TCP needs network ADB (default 5555). USB uses adb_serial.",
					"properties": map[string]any{
						"host": map[string]any{"type": "string"},
						"port": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535},
						"protocol": map[string]any{"type": "string", "enum": []string{
							domain.HardwareProtocolTelnet, domain.HardwareProtocolRaw,
							domain.HardwareProtocolSSH, domain.HardwareProtocolADB,
						}},
						"ssh_auth": map[string]any{"type": "string", "enum": []string{
							domain.HardwareSSHAuthAuto, domain.HardwareSSHAuthPassword, domain.HardwareSSHAuthKey,
						}},
						"adb_connection": map[string]any{"type": "string", "enum": []string{
							domain.HardwareADBConnectionWireless, domain.HardwareADBConnectionTCP, domain.HardwareADBConnectionUSB,
						}},
						"adb_serial": map[string]any{"type": "string"},
					},
				},
				"username": map[string]any{"type": "string"},
			}, "required": []string{"mode"},
		}},
		{Name: "aha_update_hardware_resource", Description: "Patch hardware. Empty notes clear them. Owner sets credentials in Web.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"resource_id": map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"notes":       map[string]any{"type": "string"},
				"mode": map[string]any{"type": "string", "enum": []string{
					domain.HardwareModeSerial, domain.HardwareModeNetwork,
				}},
				"access": map[string]any{"type": "string", "enum": []string{
					domain.HardwareAccessReadOnly, domain.HardwareAccessReadWrite,
				}},
				"serial": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"device":   map[string]any{"type": "string"},
						"baudrate": map[string]any{"type": "integer", "minimum": 1},
					},
				},
				"network": map[string]any{
					"type": "object", "description": "ADB: owner pairs wireless in Web. TCP needs network ADB (default 5555). USB uses adb_serial.",
					"properties": map[string]any{
						"host": map[string]any{"type": "string"},
						"port": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535},
						"protocol": map[string]any{"type": "string", "enum": []string{
							domain.HardwareProtocolTelnet, domain.HardwareProtocolRaw,
							domain.HardwareProtocolSSH, domain.HardwareProtocolADB,
						}},
						"ssh_auth": map[string]any{"type": "string", "enum": []string{
							domain.HardwareSSHAuthAuto, domain.HardwareSSHAuthPassword, domain.HardwareSSHAuthKey,
						}},
						"adb_connection": map[string]any{"type": "string", "enum": []string{
							domain.HardwareADBConnectionWireless, domain.HardwareADBConnectionTCP, domain.HardwareADBConnectionUSB,
						}},
						"adb_serial": map[string]any{"type": "string"},
					},
				},
				"username": map[string]any{"type": "string"},
			}, "required": []string{"resource_id"},
		}},
		{Name: "aha_task_hardware", Description: "Read Task hardware bindings and groups.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_update_task_hardware", Description: "Replace the full Task hardware binding set.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":      map[string]any{"type": "string"},
				"resource_ids": map[string]any{"type": "array", "maxItems": MaxTaskHardwareResources, "uniqueItems": true, "items": map[string]any{"type": "string"}},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_mail_resources", Description: "List mail accounts, templates and bindings without credentials or secret references.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id": map[string]any{"type": "string", "description": "Include effective Task bindings."},
			},
		}},
		{Name: "aha_create_mail_account", Description: "Create an unverified mail account. Only the owner can set credentials.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"id":            map[string]any{"type": "string", "description": "Generated if omitted."},
				"name":          map[string]any{"type": "string"},
				"from_address":  map[string]any{"type": "string"},
				"display_name":  map[string]any{"type": "string"},
				"provider":      map[string]any{"type": "string", "enum": []string{domain.MailProviderNeteaseQiye}},
				"smtp_host":     map[string]any{"type": "string", "enum": []string{domain.MailDefaultSMTPHost, domain.MailBackupSMTPHost}},
				"smtp_port":     map[string]any{"type": "integer", "enum": []int{domain.MailDefaultSMTPPort}},
				"smtp_security": map[string]any{"type": "string", "enum": []string{domain.MailSMTPSecuritySSL}},
				"smtp_username": map[string]any{"type": "string"},
				"aliases":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "required": []string{"name", "from_address"},
		}},
		{Name: "aha_update_mail_account", Description: "Patch mail account metadata. Owner credentials lock SMTP target, TLS and sender.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"account_id":    map[string]any{"type": "string"},
				"name":          map[string]any{"type": "string"},
				"from_address":  map[string]any{"type": "string"},
				"display_name":  map[string]any{"type": "string"},
				"provider":      map[string]any{"type": "string", "enum": []string{domain.MailProviderNeteaseQiye}},
				"smtp_host":     map[string]any{"type": "string", "enum": []string{domain.MailDefaultSMTPHost, domain.MailBackupSMTPHost}},
				"smtp_port":     map[string]any{"type": "integer", "enum": []int{domain.MailDefaultSMTPPort}},
				"smtp_security": map[string]any{"type": "string", "enum": []string{domain.MailSMTPSecuritySSL}},
				"smtp_username": map[string]any{"type": "string"},
				"aliases":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "required": []string{"account_id"},
		}},
		{Name: "aha_create_mail_template", Description: "Create mail template version 1. Guide mode treats content as examples.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"id":                 map[string]any{"type": "string", "description": "Generated if omitted."},
				"scope":              map[string]any{"type": "string", "enum": []string{string(domain.MailTemplateScopeGlobal), string(domain.MailTemplateScopeProject)}},
				"project_id":         map[string]any{"type": "string", "description": "Required for project scope."},
				"name":               map[string]any{"type": "string"},
				"description":        map[string]any{"type": "string", "description": "Guide instructions or checklist."},
				"mode":               map[string]any{"type": "string", "enum": []string{string(domain.MailTemplateModeGuide), string(domain.MailTemplateModeRender)}, "description": "Default guide. Render substitutes variables."},
				"subject_template":   map[string]any{"type": "string"},
				"body_text_template": map[string]any{"type": "string"},
				"body_html_template": map[string]any{"type": "string", "description": "Provide text or HTML."},
				"default_to":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"default_cc":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"required_variables": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "required": []string{"name", "subject_template"},
		}},
		{Name: "aha_update_mail_template", Description: "Create a new immutable template version. Scope and project are fixed.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"template_id":        map[string]any{"type": "string"},
				"expected_version":   map[string]any{"type": "integer", "minimum": 1},
				"name":               map[string]any{"type": "string"},
				"description":        map[string]any{"type": "string"},
				"mode":               map[string]any{"type": "string", "enum": []string{string(domain.MailTemplateModeGuide), string(domain.MailTemplateModeRender)}},
				"subject_template":   map[string]any{"type": "string"},
				"body_text_template": map[string]any{"type": "string"},
				"body_html_template": map[string]any{"type": "string"},
				"default_to":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"default_cc":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"required_variables": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "required": []string{"template_id"},
		}},
		{Name: "aha_create_mail_binding", Description: "Create a project, Workspace or Task mail binding. Sends always need approval.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"scope_type":          map[string]any{"type": "string", "enum": []string{string(domain.MailBindingScopeProject), string(domain.MailBindingScopeWorkspace), string(domain.MailBindingScopeTask)}},
				"scope_id":            map[string]any{"type": "string"},
				"account_id":          map[string]any{"type": "string"},
				"default_template_id": map[string]any{"type": "string"},
				"approval_mode":       map[string]any{"type": "string", "enum": []string{string(domain.MailApprovalAlways)}},
				"allowed_recipients":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"enabled":             map[string]any{"type": "boolean"},
			}, "required": []string{"scope_type", "scope_id", "account_id"},
		}},
		{Name: "aha_update_mail_binding", Description: "Patch a mail binding. Deletion requires owner approval.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"binding_id":          map[string]any{"type": "string"},
				"account_id":          map[string]any{"type": "string"},
				"default_template_id": map[string]any{"type": "string"},
				"approval_mode":       map[string]any{"type": "string", "enum": []string{string(domain.MailApprovalAlways)}},
				"allowed_recipients":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"enabled":             map[string]any{"type": "boolean"},
			}, "required": []string{"binding_id"},
		}},
		{Name: "aha_delete_mail_resource", Description: "Request owner approval to delete a mail resource. Templates are archived with version history.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"kind":        map[string]any{"type": "string", "enum": []string{"account", "template", "binding"}},
				"resource_id": map[string]any{"type": "string"},
				"reason":      map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"kind", "resource_id", "reason"},
		}},
		{Name: "aha_task_mail", Description: "Read explicit and effective Task mail bindings.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_update_task_mail", Description: "Explicitly create or update a Task mail binding without deleting others.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":             map[string]any{"type": "string"},
				"account_id":          map[string]any{"type": "string", "description": "Required when creating a Task binding."},
				"binding_id":          map[string]any{"type": "string", "description": "Select an existing Task binding."},
				"default_template_id": map[string]any{"type": "string"},
				"approval_mode":       map[string]any{"type": "string", "enum": []string{string(domain.MailApprovalAlways)}},
				"allowed_recipients":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"enabled":             map[string]any{"type": "boolean"},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_task_channel_route", Description: "Read a Task's channel routes.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_bind_task_channel", Description: "Add a channel conversation to a Task; others stay bound.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":                     map[string]any{"type": "string"},
				"instance_id":                 map[string]any{"type": "string"},
				"conversation_id":             map[string]any{"type": "string"},
				"takeover_from_task_id":       map[string]any{"type": "string"},
				"shared_context_acknowledged": map[string]any{"type": "boolean"},
			}, "required": []string{"task_id", "instance_id", "conversation_id"},
		}},
		{Name: "aha_unbind_task_channel", Description: "Remove a Task's channel route.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":  map[string]any{"type": "string"},
				"route_id": map[string]any{"type": "string"},
			}, "required": []string{"task_id", "route_id"},
		}},
		{Name: "aha_complete_task", Description: "Complete Task with review decision. Review Tasks need a verdict without recursive review.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":         map[string]any{"type": "string"},
				"review_decision": map[string]any{"type": "string", "enum": []string{"required", "skipped"}},
				"review_reason":   map[string]any{"type": "string", "description": "Required for skipped. Prefer 8+ chars."},
				"review_task_id":  map[string]any{"type": "string", "description": "For required: linked completed independent review, Verdict: APPROVE, different model, high+, never, inplace, no source writes."},
			}, "required": []string{"task_id", "review_decision"},
		}},
		{Name: "aha_finalize_task_worktree", Description: "Merge and clean up completed Task worktree. Dirty trees or conflicts stop cleanup. Returns strategy and heads.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id": map[string]any{"type": "string"},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_request_code_review", Description: "Independent review Task. Defaults: read-only, high, never, inplace. Inspect and test. No source writes, commits, merges or deploy.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":           map[string]any{"type": "string"},
				"review_model_id":   map[string]any{"type": "string", "description": "Stronger, different model from aha_model catalog."},
				"claude_account_id": map[string]any{"type": "string", "description": "Claude Official ID. Omit to inherit from source Task. Empty uses host login."},
				"focus":             map[string]any{"type": "string"},
				"filesystem":        map[string]any{"type": "string", "enum": []string{"read-only", "workspace-write", "danger-full-access"}},
				"reasoning_effort":  map[string]any{"type": "string", "description": "Model-declared tier, high or above."},
				"skill_ids":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Empty uses tiered-code-review if available, else warns."},
			}, "required": []string{"task_id", "review_model_id"},
		}},
		{Name: "aha_delete_task", Description: "Request owner approval to delete a Task.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id": map[string]any{"type": "string"},
				"reason":  map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"task_id", "reason"},
		}},
		{Name: "aha_reopen_task", Description: "Reopen a terminal or blocked Task.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_interrupt_task", Description: "Interrupt the active Turn or Round.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_update_task", Description: "Patch Task settings and Skill selection.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":            map[string]any{"type": "string"},
				"title":              map[string]any{"type": "string"},
				"current_goal":       map[string]any{"type": "string"},
				"collaboration_mode": map[string]any{"type": "string", "enum": []string{"single", "auto"}},
				"max_agents":         map[string]any{"type": "integer", "minimum": 1, "maximum": 3},
				"skill_ids":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Replace enabled project/global Skill IDs. Empty clears. Invalid IDs abort."},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_update_task_agent", Description: "Change future runtime settings on a manageable Task. Omit agent_id for Main. For an idle sub, set only model fields or inherit_main.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":  map[string]any{"type": "string"},
				"agent_id": map[string]any{"type": "string", "description": "Default: main."},
				"model_source": map[string]any{
					"type": "string", "enum": []string{"provider", "official", "claude_native", "agy_native", "env", "codex_official"},
				},
				"model_id":          map[string]any{"type": "string"},
				"wire_model":        map[string]any{"type": "string"},
				"codex_account_id":  map[string]any{"type": "string"},
				"agy_account_id":    map[string]any{"type": "string"},
				"claude_account_id": map[string]any{"type": "string"},
				"account_mode":      map[string]any{"type": "string", "enum": []string{"workspace", "managed"}},
				"backend":           map[string]any{"type": "string"},
				"reasoning_effort":  map[string]any{"type": "string"},
				"filesystem":        map[string]any{"type": "string", "enum": []string{"read-only", "workspace-write", "danger-full-access"}},
				"approval":          map[string]any{"type": "string", "enum": []string{"never", "auto"}},
				"fast_mode":         map[string]any{"type": "boolean"},
				"inherit_main":      map[string]any{"type": "boolean", "description": "Sub only."},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_compact_task_session", Description: "Compact and reset the Main Agent session.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_reset_task_session", Description: "Reset the Main Agent session without compaction.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "aha_task_conversation", Description: "Read Task messages and routed results. For truncation, call aha_task_turns with turn_id and offset=next_offset (code points).", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id": map[string]any{"type": "string"},
				"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_task_turns", Description: "Read Turn status, errors and results. Pin turn_id. Use offset=next_offset (code points). Past total_chars is empty.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":      map[string]any{"type": "string"},
				"limit":        map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Default 20; turn_id selects one."},
				"turn_id":      map[string]any{"type": "string"},
				"offset":       map[string]any{"type": "integer", "minimum": 0, "description": "Code-point offset. Default 0."},
				"result_limit": map[string]any{"type": "integer", "minimum": 1, "maximum": petTaskTurnsResultLimit, "description": "Code points per result. Default 3000."},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_list_mcp_servers", Description: "List MCP metadata, health and tool counts. Credential keys only.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{},
		}},
		{Name: "aha_test_mcp_server", Description: "Probe MCP connection and tools/list without changing config. Errors are redacted.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"server_id": map[string]any{"type": "string"},
			}, "required": []string{"server_id"},
		}},
		{Name: "aha_list_task_mcp_servers", Description: "Read configured and effective Task MCP bindings. No credential values.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id": map[string]any{"type": "string"},
			}, "required": []string{"task_id"},
		}},
		{Name: "aha_set_task_mcp_servers", Description: "Set enabled, non-auto-injected Task MCP servers. Other Tasks need owner approval.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"task_id":    map[string]any{"type": "string"},
				"server_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"reason":     map[string]any{"type": "string", "description": "Required for other Tasks, 8+ characters."},
			}, "required": []string{"task_id", "server_ids"},
		}},
		{Name: "aha_request_mcp_server_create", Description: "Request owner approval to create an external MCP. No secret values or shell wrappers; env/header keys only. Verify source before approval.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"name":        map[string]any{"type": "string"},
				"server_id":   map[string]any{"type": "string", "description": "Generated if omitted."},
				"description": map[string]any{"type": "string"},
				"transport":   map[string]any{"type": "string", "enum": []string{"http", "stdio"}},
				"command":     map[string]any{"type": "string", "description": "Stdio binary only. No shells or script hosts."},
				"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"url":         map[string]any{"type": "string", "description": "HTTP(S), no credentials or query string."},
				"env_keys":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"header_keys": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"enabled":     map[string]any{"type": "boolean"},
				"reason":      map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"name", "transport", "reason"},
		}},
		{Name: "aha_request_mcp_server_update", Description: "Request owner approval to patch an external MCP. Built-ins and credential values are excluded.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"server_id":   map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"transport":   map[string]any{"type": "string", "enum": []string{"http", "stdio"}},
				"command":     map[string]any{"type": "string"},
				"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"url":         map[string]any{"type": "string"},
				"env_keys":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"header_keys": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"enabled":     map[string]any{"type": "boolean"},
				"reason":      map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"server_id", "reason"},
		}},
		{Name: "aha_request_mcp_server_delete", Description: "Request owner approval to delete an external MCP. Built-ins are excluded.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"server_id": map[string]any{"type": "string"},
				"reason":    map[string]any{"type": "string", "description": "At least 8 characters."},
			}, "required": []string{"server_id", "reason"},
		}},
		{Name: "pet_watch_task", Description: "Follow Task changes and receive status notifications.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "pet_unwatch_task", Description: "Unfollow a Task. Owner holds apply.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "pet_hand_back_task", Description: "Stop nudging a Task that follows itself up. Watch and Task unchanged.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "pet_reclaim_task", Description: "Follow up a handed-back Task again.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string"}}, "required": []string{"task_id"},
		}},
		{Name: "pet_recheck_work", Description: "In a wake Turn: once it succeeds cleanly, count the item handled; wake again after minutes unless it changes.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"item": map[string]any{"type": "string"}, "minutes": map[string]any{"type": "integer"},
			}, "required": []string{"item", "minutes"},
		}},
		{Name: "pet_submit_idea", Description: "Submit an idea for owner review. Approval grants neither execution nor permissions.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"title":              map[string]any{"type": "string"},
				"summary":            map[string]any{"type": "string"},
				"reason":             map[string]any{"type": "string"},
				"plan":               map[string]any{"type": "string"},
				"expected_outcome":   map[string]any{"type": "string"},
				"risk":               map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}},
				"permissions_needed": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "required": []string{"title", "summary", "reason"},
		}},
		{Name: "pet_request_approval", Description: "Request owner approval without executing. Use dedicated tools for external sends and MCP admin.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"kind":    map[string]any{"type": "string", "description": "E.g. owner_decision. External sends use aha_send_channel_message."},
				"title":   map[string]any{"type": "string"},
				"summary": map[string]any{"type": "string"},
				"reason":  map[string]any{"type": "string", "description": "Required for high risk."},
				"risk":    map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}},
				"payload": map[string]any{"type": "object", "description": "Task approvals include task_id. owner_decision can add line_id, options[], recommended (one option), reason."},
			}, "required": []string{"kind", "title", "summary"},
		}},
		{Name: "pet_list_approvals", Description: "List pet approvals.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
			},
		}},
	}
}

// IsPetTaskID reports whether taskID is the system Pet Task. The pet MCP
// endpoint authenticates every call against this identity; loopback alone is
// never treated as a caller.
func IsPetTaskID(taskID string) bool {
	return strings.TrimSpace(taskID) == petTaskID
}

// PetMCPTool dispatches tools that don't require a caller identity.
func (s *Service) PetMCPTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	return s.petMCPTool(ctx, agentapi.Claims{}, name, args)
}

// PetMCPToolForTask is for in-process callers with a Task identity only.
func (s *Service) PetMCPToolForTask(ctx context.Context, taskID, name string, args json.RawMessage) (string, error) {
	return s.PetMCPToolForTurn(ctx, agentapi.Claims{TaskID: strings.TrimSpace(taskID)}, name, args)
}

// PetMCPToolForTurn dispatches with the authenticated pet capability from the
// transport. Tools that mutate vault files also validate its live Turn.
func (s *Service) PetMCPToolForTurn(ctx context.Context, claims agentapi.Claims, name string, args json.RawMessage) (string, error) {
	if !IsPetTaskID(claims.TaskID) {
		// The rejection carries the stable code the MCP client and tests expect.
		return "", codedErrorf(
			ErrCodePetIdentityRequired, http.StatusForbidden,
			"只有携带宠物 Task capability 的调用可以访问宠物 MCP 工具",
		)
	}
	return s.petMCPTool(ctx, claims, name, args)
}

const petChannelContactsTimeout = 3 * time.Second

func (s *Service) petMCPTool(ctx context.Context, claims agentapi.Claims, name string, args json.RawMessage) (_ string, err error) {
	name = strings.TrimSpace(strings.ToLower(name))
	name, args, err = resolvePetMCPCall(name, args)
	if err != nil {
		return "", err
	}
	if name == "aha_channel_contacts" {
		// Include the shared permission lookup in this tool's SQLite budget.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, petChannelContactsTimeout)
		defer cancel()
		defer func() {
			if errors.Is(err, context.DeadlineExceeded) || store.IsSQLiteBusy(err) {
				err = newCodedError("channel_contacts_unavailable", "本地渠道联系人查询超时或数据库繁忙", http.StatusServiceUnavailable)
			}
		}()
	}
	switch name {
	case petKnowledgeMove, petKnowledgeArchive, petKnowledgeCreateTopic:
		return s.petKnowledgeTriage(ctx, claims, name, args)
	case petTaskCancelDraft:
		return s.petCancelDraftTool(ctx, args)
	}
	if isAhaPetTool(name) {
		assistant, err := s.petAssistant(ctx)
		if err != nil {
			return "", err
		}
		if !petToolAllowed(assistant, name) {
			return "", codedErrorf(ErrCodePetPermissionDenied, http.StatusForbidden, "owner 未开启该工具权限")
		}
	}
	switch name {
	case "aha_overview":
		overview, err := s.PetAHAOverview(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(overview)
		return string(data), nil
	case "aha_pet_work_state":
		var input struct {
			HistoryLimit       *int `json:"history_limit"`
			IncludeTurnResults bool `json:"include_turn_results"`
			TurnResultChars    int  `json:"turn_result_chars"`
		}
		if len(args) > 0 {
			if err := json.Unmarshal(args, &input); err != nil {
				return "", fmt.Errorf("invalid work state request")
			}
		}
		opts := defaultPetWorkStateOptions()
		if input.HistoryLimit != nil {
			opts.HistoryLimit = *input.HistoryLimit
		}
		opts.IncludeTurnResults = input.IncludeTurnResults
		opts.TurnResultChars = input.TurnResultChars
		state, err := s.PetWorkStateWithOptions(ctx, opts)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(state)
		return string(data), nil
	case "aha_ack_knowledge_sync_notification":
		// Notifications describe background sync state for the whole install,
		// so only a call carrying the pet Task's own Turn capability may clear
		// them. The HTTP endpoint is loopback-only but that alone does not
		// identify the caller.
		if claims.TaskID != petTaskID {
			return "", fmt.Errorf("只有宠物 Task 可以处理知识库自动同步通知")
		}
		var input struct {
			IDs []string `json:"ids"`
		}
		if len(args) > 0 {
			if err := json.Unmarshal(args, &input); err != nil {
				return "", fmt.Errorf("invalid notification acknowledgement request")
			}
		}
		acknowledged, err := s.AcknowledgeKnowledgeSyncNotifications(ctx, input.IDs)
		if err != nil {
			return "", err
		}
		remaining, _ := s.KnowledgeSyncNotifications(ctx)
		data, _ := json.Marshal(map[string]any{
			"ok": true, "acknowledged": acknowledged, "remaining": remaining,
			"note": "只标记通知已处理，不会恢复自动同步，也不解决 Git 分叉；确认分叉已解决后仍需手动 pull/push/sync。",
		})
		return string(data), nil
	case "aha_recover_knowledge_sync":
		// Recovery changes install-wide background sync state, so it is gated
		// exactly like the ack tool: only the pet Task's own Turn capability.
		if claims.TaskID != petTaskID {
			return "", fmt.Errorf("只有宠物 Task 可以恢复知识库自动同步")
		}
		result, err := s.RecoverKnowledgeSyncAutoSync(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_pet_permissions":
		permissions, err := s.PetPermissions(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(permissions)
		return string(data), nil
	case "aha_capabilities":
		capabilities, err := s.PetCapabilities(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(capabilities)
		return string(data), nil
	case "aha_request_permission_change":
		var input PetPermissionChangeInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid permission change request")
		}
		approval, err := s.PetRequestPermissionChange(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_task_detail":
		var input struct {
			TaskID string          `json:"task_id"`
			TurnID string          `json:"turn_id"`
			Offset json.RawMessage `json:"offset"`
			Limit  json.RawMessage `json:"limit"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid task_id")
		}
		page, err := parsePetTurnResultPage(input.Offset, input.Limit, petTaskDetailResultLimit, "limit")
		if err != nil {
			return "", err
		}
		detail, err := s.petTaskDetail(ctx, input.TaskID, input.TurnID, page)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(detail)
		return string(data), nil
	case "aha_list_mcp_servers":
		view, err := s.PetListMCPServers(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_test_mcp_server":
		var input struct {
			ServerID string `json:"server_id"`
		}
		if err := decodePetMCPAdminJSON(args, &input); err != nil {
			return "", err
		}
		result, err := s.PetTestMCPServer(ctx, input.ServerID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_list_task_mcp_servers":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := decodePetMCPAdminJSON(args, &input); err != nil {
			return "", err
		}
		view, err := s.PetListTaskMCPServers(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_set_task_mcp_servers":
		var input PetSetTaskMCPServersInput
		if err := decodePetMCPAdminJSON(args, &input); err != nil {
			return "", err
		}
		view, err := s.PetSetTaskMCPServers(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_request_mcp_server_create":
		var input PetMCPServerCreateInput
		if err := decodePetMCPAdminJSON(args, &input); err != nil {
			return "", err
		}
		approval, err := s.PetRequestMCPServerCreate(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_request_mcp_server_update":
		var input PetMCPServerUpdateInput
		if err := decodePetMCPAdminJSON(args, &input); err != nil {
			return "", err
		}
		approval, err := s.PetRequestMCPServerUpdate(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_request_mcp_server_delete":
		var input PetMCPServerDeleteInput
		if err := decodePetMCPAdminJSON(args, &input); err != nil {
			return "", err
		}
		approval, err := s.PetRequestMCPServerDelete(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_list_projects":
		projects, err := s.PetProjectCatalog(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(projects)
		return string(data), nil
	case "aha_list_remote_tasks":
		var input struct {
			ProjectID string `json:"project_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid list remote tasks request")
		}
		tasks, err := s.PetRemoteTaskMirrors(ctx, input.ProjectID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(tasks)
		return string(data), nil
	case "aha_list_knowledge":
		var input PetKnowledgeListInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid list knowledge request")
		}
		view, err := s.PetSearchKnowledge(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_knowledge_detail":
		var input PetKnowledgeLookupInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid knowledge detail request")
		}
		detail, err := s.PetKnowledgeLookup(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(detail)
		return string(data), nil
	case "aha_submit_knowledge":
		var input struct {
			Scope      string               `json:"scope"`
			ProjectID  string               `json:"project_id"`
			Candidates []KnowledgeCandidate `json:"candidates"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid submit knowledge request")
		}
		result, err := s.PetSubmitKnowledge(ctx, input.Scope, input.ProjectID, input.Candidates)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_list_skills":
		var input struct {
			Scope     string `json:"scope"`
			ProjectID string `json:"project_id"`
			Limit     int    `json:"limit"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid list skills request")
		}
		items, err := s.PetListSkills(ctx, input.Scope, input.ProjectID, input.Limit)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "aha_skill_detail":
		var input struct {
			SkillID      string `json:"skill_id"`
			IncludeFiles bool   `json:"include_files"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid skill detail request")
		}
		detail, err := s.PetSkillDetailWithFiles(ctx, input.SkillID, input.IncludeFiles)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(detail)
		return string(data), nil
	case "aha_create_skill":
		var input PetSkillInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid create skill request")
		}
		detail, err := s.PetCreateSkill(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(detail)
		return string(data), nil
	case "aha_update_skill":
		var input PetSkillInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update skill request")
		}
		detail, err := s.PetUpdateSkill(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(detail)
		return string(data), nil
	case "aha_delete_skill":
		var input struct {
			SkillID string `json:"skill_id"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete skill request")
		}
		approval, err := s.PetDeleteSkill(ctx, input.SkillID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_delete_knowledge":
		var input struct {
			KnowledgeID string `json:"knowledge_id"`
			Reason      string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete knowledge request")
		}
		approval, err := s.PetDeleteKnowledge(ctx, input.KnowledgeID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_list_prompt_templates":
		items, err := s.PetListPromptTemplates(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "aha_prompt_template_detail":
		var input struct {
			TemplateID string `json:"template_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid prompt template detail request")
		}
		detail, err := s.PetPromptTemplateDetail(ctx, input.TemplateID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(detail)
		return string(data), nil
	case "aha_update_prompt_template":
		var input struct {
			TemplateID string `json:"template_id"`
			Content    string `json:"content"`
			Reason     string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update prompt template request")
		}
		approval, err := s.PetRequestPromptUpdate(ctx, input.TemplateID, input.Content, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_list_channels":
		items, err := s.PetListChannels(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "aha_channel_detail":
		var input struct {
			InstanceID string `json:"instance_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid channel detail request")
		}
		detail, err := s.PetChannelDetail(ctx, input.InstanceID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(detail)
		return string(data), nil
	case "aha_list_channel_destinations":
		items, err := s.PetListChannelDestinations(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "aha_channel_contacts":
		var input struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid channel contacts request")
		}
		view, err := s.PetChannelContacts(ctx, input.ConversationID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_send_channel_message":
		var input PetChannelSendInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid channel send request")
		}
		approval, err := s.PetRequestChannelSend(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_set_channel_enabled":
		var input struct {
			InstanceID string `json:"instance_id"`
			Enabled    bool   `json:"enabled"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid set channel enabled request")
		}
		approval, err := s.PetRequestChannelEnabled(ctx, input.InstanceID, input.Enabled)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_reset_channel_binding", "aha_archive_channel", "aha_purge_channel":
		var input struct {
			InstanceID string `json:"instance_id"`
			Reason     string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid channel lifecycle request")
		}
		action := strings.TrimPrefix(name, "aha_")
		action = strings.TrimSuffix(action, "_channel_binding")
		action = strings.TrimSuffix(action, "_channel")
		approval, err := s.PetRequestChannelLifecycle(ctx, input.InstanceID, action, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_system_settings":
		view, err := s.PetSystemSettings(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_update_security_settings":
		var input struct {
			ValidateOrigin bool   `json:"validate_origin"`
			AccessScope    string `json:"access_scope"`
			Reason         string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update security settings request")
		}
		approval, err := s.PetRequestSecuritySettingsUpdate(ctx, input.ValidateOrigin, input.AccessScope, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_model_catalog":
		catalog, err := s.PetModelCatalog(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(catalog)
		return string(data), nil
	case "aha_create_provider":
		var input PetProviderInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid create provider request")
		}
		provider, err := s.PetCreateProvider(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(provider)
		return string(data), nil
	case "aha_update_provider":
		var input PetProviderInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update provider request")
		}
		provider, err := s.PetUpdateProvider(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(provider)
		return string(data), nil
	case "aha_delete_provider":
		var input struct {
			ProviderID string `json:"provider_id"`
			Reason     string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete provider request")
		}
		approval, err := s.PetRequestDeleteProvider(ctx, input.ProviderID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_detect_models":
		var input struct {
			ProviderID string `json:"provider_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid detect models request")
		}
		result, err := s.PetDetectModels(ctx, input.ProviderID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_create_model":
		var input PetModelInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid create model request")
		}
		model, err := s.PetCreateModel(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(model)
		return string(data), nil
	case "aha_update_model":
		var input PetModelInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update model request")
		}
		model, err := s.PetUpdateModel(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(model)
		return string(data), nil
	case "aha_delete_model":
		var input struct {
			ModelID string `json:"model_id"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete model request")
		}
		approval, err := s.PetRequestDeleteModel(ctx, input.ModelID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_delete_models":
		var input struct {
			ModelIDs []string `json:"model_ids"`
			Reason   string   `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete models request")
		}
		approval, err := s.PetRequestDeleteModels(ctx, input.ModelIDs, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_create_env_group":
		var input PetEnvGroupInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid create env group request")
		}
		group, err := s.PetCreateEnvGroup(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(group)
		return string(data), nil
	case "aha_restore_previous_credential":
		var input struct {
			Target string `json:"target"`
			ID     string `json:"id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid restore previous credential request")
		}
		result, err := s.PetRestorePreviousCredential(ctx, input.Target, input.ID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_update_env_group":
		var input PetEnvGroupInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update env group request")
		}
		group, err := s.PetUpdateEnvGroup(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(group)
		return string(data), nil
	case "aha_delete_env_group":
		var input struct {
			EnvGroupID string `json:"env_group_id"`
			Reason     string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete env group request")
		}
		approval, err := s.PetRequestDeleteEnvGroup(ctx, input.EnvGroupID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_create_task":
		var input PetCreateTaskInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid create task request")
		}
		task, err := s.PetCreateTask(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(task)
		return string(data), nil
	case "aha_start_task":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid start task request")
		}
		task, err := s.PetStartTask(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(task)
		return string(data), nil
	case "aha_takeover_remote_task":
		var input PetTakeoverTaskInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid takeover remote task request")
		}
		task, groups, err := s.PetTakeoverRemoteTask(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(map[string]any{"task": task, "hardware": groups})
		return string(data), nil
	case "aha_create_project":
		var input PetCreateProjectInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid create project request")
		}
		project, err := s.PetCreateProject(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(project)
		return string(data), nil
	case "aha_create_workspace":
		var input PetCreateWorkspaceInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid create workspace request")
		}
		workspace, err := s.PetCreateWorkspace(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(workspace)
		return string(data), nil
	case "aha_takeover_remote_workspace":
		var input PetTakeoverWorkspaceInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid takeover remote workspace request")
		}
		workspace, err := s.PetTakeoverRemoteWorkspace(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(workspace)
		return string(data), nil
	case "aha_update_project":
		var input PetUpdateProjectInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update project request")
		}
		project, err := s.PetUpdateProject(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(project)
		return string(data), nil
	case "aha_delete_project":
		var input struct {
			ProjectID string `json:"project_id"`
			Reason    string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete project request")
		}
		approval, err := s.PetDeleteProject(ctx, input.ProjectID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_update_workspace":
		var input PetUpdateWorkspaceInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update workspace request")
		}
		workspace, err := s.PetUpdateWorkspace(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(workspace)
		return string(data), nil
	case "aha_delete_workspace":
		var input struct {
			WorkspaceID string `json:"workspace_id"`
			Reason      string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete workspace request")
		}
		approval, err := s.PetDeleteWorkspace(ctx, input.WorkspaceID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_detect_workspace":
		var input struct {
			WorkspaceID string `json:"workspace_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid detect workspace request")
		}
		workspace, err := s.PetDetectWorkspace(ctx, input.WorkspaceID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(workspace)
		return string(data), nil
	case "aha_retire_remote_task_mirror":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid retire remote task request")
		}
		result, err := s.PetRetireRemoteTaskMirror(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_retire_remote_workspace_mirror":
		var input struct {
			WorkspaceID string `json:"workspace_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid retire remote workspace request")
		}
		result, err := s.PetRetireRemoteWorkspaceMirror(ctx, input.WorkspaceID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_send_task_message":
		var input PetSendTaskMessageInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid task message request")
		}
		result, err := s.petSendTaskMessage(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_list_task_attachments":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid list attachments request")
		}
		items, err := s.PetTaskAttachments(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "aha_upload_task_attachment":
		var input PetUploadAttachmentInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid upload attachment request")
		}
		item, err := s.PetUploadTaskAttachment(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(item)
		return string(data), nil
	case "aha_delete_task_attachment":
		var input struct {
			TaskID       string `json:"task_id"`
			AttachmentID string `json:"attachment_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete attachment request")
		}
		if err := s.PetDeleteTaskAttachment(ctx, input.TaskID, input.AttachmentID); err != nil {
			return "", err
		}
		return `{"ok":true}`, nil
	case "aha_copy_task_attachment":
		var input PetCopyAttachmentInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid copy attachment request")
		}
		item, err := s.PetCopyTaskAttachment(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(item)
		return string(data), nil
	case "aha_delete_hardware_resource":
		var input struct {
			ResourceID string `json:"resource_id"`
			Reason     string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete hardware resource request")
		}
		approval, err := s.PetRequestDeleteHardwareResource(ctx, input.ResourceID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_create_hardware_resource":
		input, err := decodePetHardwareResourceInput(args)
		if err != nil {
			return "", err
		}
		view, err := s.PetCreateHardwareResource(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_update_hardware_resource":
		input, err := decodePetHardwareResourceInput(args)
		if err != nil {
			return "", err
		}
		view, err := s.PetUpdateHardwareResource(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_hardware_resources":
		items, err := s.PetHardwareResources(ctx)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "aha_task_hardware":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid task hardware request")
		}
		view, err := s.PetTaskHardware(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_update_task_hardware":
		var input PetUpdateTaskHardwareInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update task hardware request")
		}
		view, err := s.PetUpdateTaskHardware(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_mail_resources":
		var input PetMailResourcesInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		view, err := s.PetMailResources(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_create_mail_account":
		var input PetMailAccountInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		view, err := s.PetCreateMailAccount(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_update_mail_account":
		var input PetMailAccountInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		view, err := s.PetUpdateMailAccount(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_create_mail_template":
		var input PetMailTemplateInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		item, err := s.PetCreateMailTemplate(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(item)
		return string(data), nil
	case "aha_update_mail_template":
		var input PetMailTemplateInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		item, err := s.PetUpdateMailTemplate(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(item)
		return string(data), nil
	case "aha_create_mail_binding":
		var input PetMailBindingInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		item, err := s.PetCreateMailBinding(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(item)
		return string(data), nil
	case "aha_update_mail_binding":
		var input PetMailBindingInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		item, err := s.PetUpdateMailBinding(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(item)
		return string(data), nil
	case "aha_delete_mail_resource":
		var input PetDeleteMailResourceInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		approval, err := s.PetRequestDeleteMailResource(ctx, input.Kind, input.ResourceID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_task_mail":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		view, err := s.PetTaskMail(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_update_task_mail":
		var input PetUpdateTaskMailInput
		if err := decodePetMailArgs(args, &input); err != nil {
			return "", err
		}
		view, err := s.PetUpdateTaskMail(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(view)
		return string(data), nil
	case "aha_task_channel_route":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid task channel route request")
		}
		route, err := s.PetTaskChannelRoute(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(route)
		return string(data), nil
	case "aha_bind_task_channel":
		var input PetBindTaskChannelInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid bind task channel request")
		}
		route, err := s.PetBindTaskChannel(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(route)
		return string(data), nil
	case "aha_unbind_task_channel":
		var input struct {
			TaskID  string `json:"task_id"`
			RouteID string `json:"route_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid unbind task channel request")
		}
		if err := s.PetUnbindTaskChannel(ctx, input.TaskID, input.RouteID); err != nil {
			return "", err
		}
		return `{"ok":true}`, nil
	case "aha_complete_task":
		var input struct {
			TaskID         string `json:"task_id"`
			ReviewDecision string `json:"review_decision"`
			ReviewReason   string `json:"review_reason"`
			ReviewTaskID   string `json:"review_task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid complete task request")
		}
		task, err := s.PetCompleteTaskWithDecision(ctx, input.TaskID, input.ReviewDecision, input.ReviewReason, input.ReviewTaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(task)
		return string(data), nil
	case "aha_finalize_task_worktree":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid finalize task worktree request")
		}
		result, err := s.PetFinalizeTaskWorktree(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "aha_request_code_review":
		var input PetRequestCodeReviewInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid code review request")
		}
		task, err := s.PetRequestCodeReview(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(task)
		return string(data), nil
	case "aha_delete_task":
		var input struct {
			TaskID string `json:"task_id"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid delete task request")
		}
		approval, err := s.PetDeleteTask(ctx, input.TaskID, input.Reason)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "aha_reopen_task":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid reopen task request")
		}
		task, err := s.PetReopenTask(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(task)
		return string(data), nil
	case "aha_interrupt_task":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid interrupt task request")
		}
		task, err := s.PetInterruptTask(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(task)
		return string(data), nil
	case "aha_update_task":
		var input PetUpdateTaskInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update task request")
		}
		task, err := s.PetUpdateTask(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(task)
		return string(data), nil
	case "aha_update_task_agent":
		var request struct {
			PetUpdateTaskAgentInput
			InheritMain json.RawMessage `json:"inherit_main"`
		}
		if err := json.Unmarshal(args, &request); err != nil {
			return "", fmt.Errorf("invalid update task agent request")
		}
		input := request.PetUpdateTaskAgentInput
		if len(request.InheritMain) > 0 {
			input.inheritMainPresent = true
			if err := json.Unmarshal(request.InheritMain, &input.InheritMain); err != nil {
				return "", fmt.Errorf("invalid update task agent request")
			}
		}
		if id := strings.TrimSpace(input.AgentID); id != "" && id != "main" {
			// Check the actual keys as well as the decoded values. Even an empty
			// or null permission field is outside the sub-agent contract.
			var subInput struct {
				TaskID  string `json:"task_id"`
				AgentID string `json:"agent_id"`
				AgentModelConfigInput
			}
			decoder := json.NewDecoder(bytes.NewReader(args))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&subInput); err != nil {
				return "", petSubAgentConfigFieldsError()
			}
		}
		result, err := s.PetApplyTaskAgent(ctx, claims.TaskID, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(struct {
			domain.TaskAgent
			OK      bool   `json:"ok"`
			Status  string `json:"status"`
			Changed bool   `json:"changed"`
		}{TaskAgent: result.Agent, OK: true, Status: result.Status, Changed: result.Changed})
		return string(data), nil
	case "aha_compact_task_session":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid compact session request")
		}
		session, err := s.PetCompactTaskSession(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(session)
		return string(data), nil
	case "aha_reset_task_session":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid reset session request")
		}
		session, err := s.PetResetTaskSession(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(session)
		return string(data), nil
	case "aha_task_conversation":
		var input struct {
			TaskID string `json:"task_id"`
			Limit  int    `json:"limit"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid task conversation request")
		}
		items, err := s.PetTaskConversation(ctx, input.TaskID, input.Limit)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "aha_task_turns":
		var input struct {
			TaskID      string          `json:"task_id"`
			Limit       int             `json:"limit"`
			TurnID      string          `json:"turn_id"`
			Offset      json.RawMessage `json:"offset"`
			ResultLimit json.RawMessage `json:"result_limit"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid task turns request")
		}
		page, err := parsePetTurnResultPage(input.Offset, input.ResultLimit, petTaskTurnsResultLimit, "result_limit")
		if err != nil {
			return "", err
		}
		items, err := s.petTaskTurns(ctx, input.TaskID, input.Limit, input.TurnID, page)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "pet_update_core":
		var input struct {
			Document string `json:"document"`
			Content  string `json:"content"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid update core request")
		}
		if err := s.PetUpdateCore(ctx, input.Document, input.Content); err != nil {
			return "", err
		}
		return `{"ok":true}`, nil
	case "pet_write_worklog":
		var input struct {
			Date    string `json:"date"`
			Content string `json:"content"`
			Append  bool   `json:"append"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid write worklog request")
		}
		if err := s.writePetWorklog(ctx, input.Date, input.Content, input.Append); err != nil {
			return "", err
		}
		return `{"ok":true}`, nil
	case "pet_submit_idea":
		var input PetIdeaInput
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid idea request")
		}
		approval, err := s.PetSubmitIdea(ctx, input)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(approval)
		return string(data), nil
	case "pet_request_approval":
		var input struct {
			Kind    string          `json:"kind"`
			Title   string          `json:"title"`
			Summary string          `json:"summary"`
			Reason  string          `json:"reason"`
			Risk    string          `json:"risk"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid approval request")
		}
		if strings.EqualFold(strings.TrimSpace(input.Kind), "external_channel_send") {
			return "", fmt.Errorf("对外渠道发送审批请使用 aha_send_channel_message，并明确要 @ 的联系人")
		}
		// MCP management kinds are reserved for the dedicated tools below. They
		// create server-side titles/summaries/risk and enforce manage_system;
		// letting the generic entry forge them would bypass both.
		if isPetMCPApprovalKind(input.Kind) {
			return "", fmt.Errorf("MCP 管理审批只允许通过专用工具 aha_request_mcp_server_* 或 aha_set_task_mcp_servers 提交")
		}
		if strings.EqualFold(strings.TrimSpace(input.Risk), "high") {
			reason, reasonErr := requirePetApprovalReason(input.Reason)
			if reasonErr != nil {
				return "", reasonErr
			}
			input.Reason = reason
		}
		payload := "{}"
		if len(input.Payload) > 0 && string(input.Payload) != "null" {
			payload = string(input.Payload)
		}
		item, err := s.CreatePetApproval(ctx, PetApprovalInput{
			Kind: input.Kind, Title: input.Title, Summary: input.Summary, Reason: input.Reason,
			Risk: input.Risk, Payload: payload,
		})
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(item)
		return string(data), nil
	case "pet_list_approvals":
		var input struct {
			Limit int `json:"limit"`
		}
		_ = json.Unmarshal(args, &input)
		items, err := s.PetApprovals(ctx, input.Limit)
		if err != nil {
			return "", err
		}
		// Update approvals can contain command/args/URL fragments. The pet only
		// needs the decision and the server-side summary, so do not echo the
		// stored payload back. This also contains legacy approvals created
		// before update payloads were reduced to a field diff.
		for index := range items {
			if strings.EqualFold(strings.TrimSpace(items[index].Kind), petMCPServerUpdateKind) {
				items[index].Payload = "{}"
			}
		}
		data, _ := json.Marshal(items)
		return string(data), nil
	case "pet_watch_task":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid watch task request")
		}
		watch, err := s.PetWatchTask(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(watch)
		return string(data), nil
	case "pet_unwatch_task":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid unwatch task request")
		}
		if err := s.PetUnwatchTask(ctx, input.TaskID); err != nil {
			return "", err
		}
		return `{"ok":true}`, nil
	case "pet_hand_back_task", "pet_reclaim_task":
		var input struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid task follow-up request")
		}
		apply := s.PetReclaimTask
		if name == "pet_hand_back_task" {
			apply = s.PetHandBackTask
		}
		result, err := apply(ctx, input.TaskID)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	case "pet_recheck_work":
		var input struct {
			Item    string `json:"item"`
			Minutes int    `json:"minutes"`
		}
		if err := json.Unmarshal(args, &input); err != nil {
			return "", fmt.Errorf("invalid recheck request")
		}
		result, err := s.RecheckPetWork(ctx, input.Item, input.Minutes)
		if err != nil {
			return "", err
		}
		data, _ := json.Marshal(result)
		return string(data), nil
	}
	result, err := s.ControlOwnerPetTool(ctx, name, args)
	if err != nil {
		return "", err
	}
	if result.NavigationID != "" {
		taskID := ""
		for _, action := range result.Actions {
			if action.Type == "open_task" {
				taskID = action.Task
				break
			}
		}
		data, _ := json.Marshal(map[string]any{
			"ok":            true,
			"status":        result.NavigationStatus,
			"navigation_id": result.NavigationID,
			"task_id":       taskID,
			"expires_at":    result.NavigationExpiresAt,
			"message":       "已排队：Web 前端连接后会打开一次，不要重复调用",
		})
		return string(data), nil
	}
	data, _ := json.Marshal(result.Actions)
	return "ok " + string(data), nil
}

// ControlOwnerPetTool maps one MCP tool call to a validated pet action.
func (s *Service) ControlOwnerPetTool(ctx context.Context, name string, args json.RawMessage) (PetBrainResult, error) {
	name = strings.TrimSpace(strings.ToLower(name))
	if name == "pet_say" {
		var input struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(args, &input); err != nil || strings.TrimSpace(input.Text) == "" {
			return PetBrainResult{}, fmt.Errorf("pet_say 需要非空 text")
		}
		return s.ControlOwnerPet(ctx, PetControlRequest{Say: strings.TrimSpace(input.Text), Actor: "mcp"})
	}
	actions := petActionsFromToolCalls([]gateway.ChatToolCall{{Name: name, Arguments: string(args)}}, 1)
	if len(actions) == 0 {
		return PetBrainResult{}, fmt.Errorf("pet tool %q rejected its arguments", name)
	}
	return s.ControlOwnerPet(ctx, PetControlRequest{Actions: actions, Actor: "mcp"})
}

func petToolInfos() []PetToolInfo {
	tools := assistantPetTools()
	infos := make([]PetToolInfo, 0, len(tools))
	for _, tool := range tools {
		infos = append(infos, PetToolInfo{Name: tool.Name, Description: tool.Description})
	}
	return infos
}

func assistantPetTools() []gateway.ChatTool {
	return []gateway.ChatTool{
		{Name: "pet_say", Description: "Show a short speech bubble in Web foreground.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"text": map[string]any{"type": "string", "description": "Up to 120 characters."},
			}, "required": []string{"text"},
		}},
		{Name: "pet_update_core", Description: "Write a pet core document here. Keep open loops in loops and actionable work in agenda.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"document": map[string]any{"type": "string", "enum": []string{"identity", "principles", "loops", "agenda"}},
				"content":  map[string]any{"type": "string"},
			}, "required": []string{"document", "content"},
		}},
		{Name: "pet_write_worklog", Description: "Write worklog/YYYY-MM-DD.md.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"date":    map[string]any{"type": "string", "description": "YYYY-MM-DD, defaults to host date."},
				"content": map[string]any{"type": "string"},
				"append":  map[string]any{"type": "boolean", "description": "Append instead of replacing."},
			}, "required": []string{"content"},
		}},
		{Name: "pet_play", Description: "Play a Web pet animation.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string", "enum": []string{"walk", "jump", "happy", "angry"}}},
			"required": []string{"name"},
		}},
		{Name: "pet_move_to", Description: "Move the pet center to viewport fractions x and y.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"x":           map[string]any{"type": "number", "minimum": 0, "maximum": 1},
				"y":           map[string]any{"type": "number", "minimum": 0, "maximum": 1},
				"duration_ms": map[string]any{"type": "integer", "minimum": 300, "maximum": 10000},
			},
			"required": []string{"x", "y"},
		}},
		{Name: "pet_walk_path", Description: "Walk through points given as viewport fractions.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{
				"points": map[string]any{"type": "array", "minItems": 2, "maxItems": 128, "items": map[string]any{
					"type": "object", "properties": map[string]any{
						"x": map[string]any{"type": "number", "minimum": 0, "maximum": 1},
						"y": map[string]any{"type": "number", "minimum": 0, "maximum": 1},
					}, "required": []string{"x", "y"},
				}},
				"duration_ms": map[string]any{"type": "integer", "minimum": 1000, "maximum": 30000},
			}, "required": []string{"points"},
		}},
		{Name: "pet_mood", Description: "Set the Web pet mood.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"mood": map[string]any{"type": "string", "enum": []string{"neutral", "happy", "worried", "angry", "sad", "sleepy"}}},
			"required": []string{"mood"},
		}},
		{Name: "pet_open_task", Description: "Open a Task by ID or code. Queues once if Web is offline.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"task": map[string]any{"type": "string"}}, "required": []string{"task"},
		}},
		{Name: "pet_thinking", Description: "Show or hide the pet thinking indicator.", Parameters: map[string]any{
			"type": "object", "properties": map[string]any{"active": map[string]any{"type": "boolean"}}, "required": []string{"active"},
		}},
		{Name: "pet_sleep", Description: "Put the Web pet to sleep.", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "pet_wake", Description: "Wake the Web pet.", Parameters: map[string]any{"type": "object", "properties": map[string]any{}}},
	}
}

func petQuietNow(assistant domain.OwnerAssistant, now time.Time) bool {
	if !assistant.PetQuietEnabled {
		return false
	}
	start, end := assistant.PetQuietStart, assistant.PetQuietEnd
	if start == end {
		return false
	}
	hour := now.Hour()
	if start < end {
		return hour >= start && hour < end
	}
	return hour >= start || hour < end
}
