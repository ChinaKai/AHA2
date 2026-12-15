package app

import (
	"sort"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

const (
	// The Owner set these thresholds on 2026-11-27. A Task qualifies
	// as soon as the full interval has elapsed, including the boundary.
	petStuckOwnerWait             = 30 * time.Minute
	petStuckOtherWait             = 2 * time.Hour
	petStuckTaskLimit             = 20
	petTaskMessageCooldownMinutes = 60
)

type PetStuckTaskLine struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Owner   string `json:"owner"`
	Who     string `json:"who,omitempty"`
	State   string `json:"state"`
	Step    string `json:"step,omitempty"`
	Blocker string `json:"blocker,omitempty"`
	Plan    string `json:"plan,omitempty"`
}

type PetStuckTask struct {
	ID                    string             `json:"id"`
	Code                  string             `json:"code"`
	Title                 string             `json:"title,omitempty"`
	StuckOn               string             `json:"stuck_on"`
	Who                   []string           `json:"who,omitempty"`
	WaitingMinutes        int                `json:"waiting_minutes"`
	Lines                 []PetStuckTaskLine `json:"lines,omitempty"`
	Questions             []string           `json:"questions,omitempty"`
	PendingApprovalID     string             `json:"pending_approval_id,omitempty"`
	LastPetMessageMinutes *int               `json:"last_pet_message_minutes,omitempty"`
	since                 time.Time
	pendingState          petPendingTaskState
}

func petStuckTask(task petOpenTaskCandidate, card store.TaskStateCard, wait taskLineWait, turn store.MainTurnBrief,
	goalChange, pendingID string, lastMessage, now time.Time, canViewTasks, underReview bool) (PetStuckTask, bool) {
	// A Task under review is moving: the desk files it under the review, and
	// the Owner has nothing to answer until the verdict is in.
	if task.Status != domain.TaskWaitingUser || turn.FinishedAt.IsZero() || goalChange == "complete" || goalChange == "pause" || underReview {
		return PetStuckTask{}, false
	}
	questions := petDeskQuestions(card.OpenQuestions)
	on := wait.on
	// Same rule as the desk: when no open line says who holds the Task, a
	// question on the state card means it waits for the Owner. That covers a
	// Task that never recorded lines and one whose lines are all closed.
	if (on == taskStuckUnknown || on == taskStuckNone) && len(questions) > 0 {
		on = taskStuckOwner
	}
	elapsed := now.Sub(turn.FinishedAt)
	switch on {
	case taskStuckOwner:
		if elapsed < petStuckOwnerWait {
			return PetStuckTask{}, false
		}
	case taskStuckOther:
		if elapsed < petStuckOtherWait {
			return PetStuckTask{}, false
		}
	default:
		return PetStuckTask{}, false
	}
	item := PetStuckTask{ID: task.ID, Code: task.Code, StuckOn: on, WaitingMinutes: int(elapsed / time.Minute), since: turn.FinishedAt}
	if canViewTasks || task.createdByPet {
		item.Title, item.Who, item.Questions = task.Title, wait.who, questions
		item.PendingApprovalID = pendingID
		item.LastPetMessageMinutes = petMessageAgeMinutes(lastMessage, now)
		for _, line := range card.Lines {
			if line.State == domain.TaskLineClosed {
				continue
			}
			item.Lines = append(item.Lines, PetStuckTaskLine{
				ID: line.ID, Title: line.Title, Owner: line.Owner, Who: line.Who,
				State: line.State, Step: line.Step, Blocker: line.Blocker, Plan: line.Plan,
			})
		}
	}
	return item, true
}

func petMessageAgeMinutes(lastMessage, now time.Time) *int {
	if lastMessage.IsZero() {
		return nil
	}
	minutes := max(0, int(now.Sub(lastMessage)/time.Minute))
	return &minutes
}

func oldestPetStuckTasks(tasks []PetStuckTask) []PetStuckTask {
	sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].since.Before(tasks[j].since) })
	return tasks[:min(len(tasks), petStuckTaskLimit)]
}

func petStalledAdvanceRule(english bool, assistant domain.OwnerAssistant) string {
	if english {
		if assistant.PetAllowMessageTasks {
			return "For stalled_tasks, send a short message to continue, or report why it should wait. In a nudge, name the workstream with line_title or line_id when available. Use last_pet_message_minutes and do not message the same Task again within 60 minutes."
		}
		return "For stalled_tasks, report what is waiting to move and that task messaging is off."
	}
	if assistant.PetAllowMessageTasks {
		return "stalled_tasks 逐个发一句继续，或者说明为什么不该继续。催促时用 line_title 或 line_id 点出是哪条线（字段存在时）。看 last_pet_message_minutes，同一个任务 60 分钟内不重复发消息。"
	}
	return "stalled_tasks 逐个汇报哪里停着，并说明给任务发消息的权限关着。"
}

// The same instructions guide a wake and the work-state read. The switch is
// evaluated on each call so the Owner can change what the next wake may do.
func petTaskAdvanceRules(english bool, assistant domain.OwnerAssistant) string {
	var rules []string
	canAnswer := assistant.PetAllowDelegateAnswers && assistant.PetAllowMessageTasks
	if english {
		if canAnswer {
			rules = append(rules, "Waiting for the Owner: if core/principles.md gives an explicit answer or the Owner clearly decided an equivalent case, and the decision is not reserved below, use aha_send_task_message. Start with 【宠物代答】, give the answer, cite the principle or decision, and say the Owner can override it.")
		}
		owner := "Waiting for the Owner: file one owner_decision via pet_request_approval."
		if canAnswer {
			owner = "For other Owner decisions, file one owner_decision via pet_request_approval."
		}
		rules = append(rules, owner+" Include task_id, line_id if known, options, recommended (one of the options), and reason in payload. Skip if pending_approval_id is set. For high risk, also supply top-level reason. Record the waiting item in core/agenda.md or core/loops.md.",
			"The Owner must decide personally: merging, deploying, publishing; deleting; spending money; external messages; changing permissions or security settings; changing a Task's goal or scope; and decisions reserved by the principles.",
			"Waiting for someone else: if the Task has a bound channel and the contact is in the group, request external-send approval once and @ the person you are following up with. If the contact is not in the group or unreachable, report who you are waiting for and for how long; do not send. Skip if an approval is pending.")
		rules = append(rules, petStalledAdvanceRule(english, assistant))
		rules = append(rules, "If stuck_task_details_truncated is set, read the full authorized details before deciding. For private rows, respect view permissions and report why you could not act. In the final inspection, say what you did with each stuck_tasks and stalled_tasks row this wake lists, or why you left it.")
	} else {
		if canAnswer {
			rules = append(rules, "等 owner 的事，如果 core/principles.md 有明确答案，或 owner 对同类问题有过明确决定，且不属于下列必须 owner 亲自定的事，用 aha_send_task_message 代答。以「【宠物代答】」开头，写清答案、引用的原则或决定，并说明 owner 可以推翻。")
		}
		owner := "等 owner 的事，用 pet_request_approval 提一次 owner_decision。"
		if canAnswer {
			owner = "其余等 owner 的事，用 pet_request_approval 提一次 owner_decision。"
		}
		rules = append(rules, owner+" payload 带 task_id、line_id（有的话）、options、recommended（必须是 options 之一）和 reason。有 pending_approval_id 就不再提。高风险另填顶层 reason。在 core/agenda.md 或 core/loops.md 记一条 waiting。",
			"必须 owner 亲自定的事：合并、部署、发布；删除；花钱；对外发消息；改权限或安全设置；改任务的目标或范围；以及原则里写明要 owner 定的。",
			"等别人的事，任务绑定了渠道且对方是群内联系人，就提一次对外发送审批去催，并 @ 被催的人。联系人不在群里或联系不到，就汇报在等谁、等了多久，不发消息。已有待处理审批就不再提。")
		rules = append(rules, petStalledAdvanceRule(english, assistant))
		rules = append(rules, "stuck_task_details_truncated 表示详情已精简，决定前先读取有权限查看的完整详情。看不到详情时遵守查看权限，说明为什么没动。最终巡检摘要逐条交代本轮列出的 stuck_tasks 和 stalled_tasks 做了什么，或为什么没动。")
	}
	return strings.Join(rules, "\n")
}

func petWakeActionContract(english bool, assistant domain.OwnerAssistant) string {
	rules := petTaskAdvanceRules(english, assistant)
	if english {
		return "\n\nThis is a work wake-up. Read aha_pet_work_state for inspection, stuck_tasks, stalled_tasks, open_tasks, approvals, active self/open/next in core/loops.md and next in core/agenda.md. Act on ignored_tasks only at the Owner's request.\n" +
			rules + "\nHandle events and pending work before starting anything new. Pick the oldest open Task with created_by_pet=true, including takeovers, that is not handed back (followup is not handed_back). Verify before completing or cancelling it. Escalate real blockers once and retry failed Tasks once before escalating. For followed Tasks with created_by_pet=false, leave completion or cancellation to the Owner.\n" +
			"Add a compact inspection line with scope, result, changes and unclosed work. Approvals and ideas go in the approval center once, agenda/loops keep references and status, and worklog keeps execution evidence. Do not invent work.\n" +
			petWorkScheduleRule(english)
	}
	return "\n\n工作唤醒：读 aha_pet_work_state 的 inspection、stuck_tasks、stalled_tasks、open_tasks 和待审批项，以及 core/loops.md 活跃区的 self/open/next 和 core/agenda.md 的 next。仅按 owner 要求处理 ignored_tasks。\n" +
		rules + "\n先处理事件和待办，再考虑新工作。挑出 created_by_pet=true、且没有交还（followup 不是 handed_back）的任务里最早还没闭环的一个（包括接管的任务），验证后再完成或取消。真实阻塞只升级一次，失败先重试一次再升级。created_by_pet=false 的关注任务由 owner 决定完成或取消。\n" +
		"巡检摘要附一行范围、结果、变化和未闭环情况。审批和想法只在审批中心建一次，agenda/loops 写引用和状态，worklog 留执行证据。不要没事找事。\n" +
		petWorkScheduleRule(english)
}

// petWorkScheduleRule explains how wakes are scheduled. The server decides
// from state and recorded actions, so the reply needs no special form.
func petWorkScheduleRule(english bool) string {
	if english {
		return "The server wakes you per item and confirms the items a wake listed once its Turn succeeds; no reply format is needed. " +
			"To look again later without a change, call aha_task_lifecycle recheck with the item key. " +
			"For a Task that follows itself up (for example it receives group messages on its own), use hand_back so inspections stop nudging it; reclaim undoes it. Unwatch only stops status notifications."
	}
	return "服务端按事项唤醒你，本轮成功结束后确认本轮列出的事项，回复不需要特定格式。" +
		"没有变化也想过段时间再看，用 aha_task_lifecycle 的 recheck 并带上事项 key。" +
		"能自己跟进的任务（比如自己接收群消息的常驻任务）用 hand_back 交还，巡检就不再催它；reclaim 撤销交还。unwatch 只取消状态通知。"
}
