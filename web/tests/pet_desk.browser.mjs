// Browser verification for the pet desk overview (task-813, design doc
// section 10 items 1, 4, 5, 10, 12, 13 and 15; section 11.2 items 2, 4, 5, 6
// and 7).
//
// Checks against the real built Web bundle with a stubbed API:
//   - with `desk` the overview renders the desk blocks in order, the waiting
//     and running columns sit side by side on a wide screen and stack on a
//     phone, and the English UI shows no Chinese interface copy;
//   - a task title opens its lifecycle, an approval row and an idea open the existing
//     approval detail (also when the approval is older than the loaded page),
//     a channel row jumps to the channel cards and "see all" opens Records;
//   - the desk buttons still work after the body is repainted;
//   - without `desk` the overview falls back to the pre-desk layout.
//
// Dependencies stay in .tools/web-validation; a machine without that directory
// can point AHA_PLAYWRIGHT_MODULE / AHA_BROWSER_EXECUTABLE at a local install.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {mkdir} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = resolve(root, ".tools/web-validation");
const playwrightModule = process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools, "node_modules/playwright/index.mjs");
const {chromium} = await import(pathToFileURL(playwrightModule));
const launchOptions = process.env.AHA_BROWSER_EXECUTABLE
  ? {executablePath: process.env.AHA_BROWSER_EXECUTABLE, args: ["--no-sandbox"]}
  : await (async () => {
      const {default: binary} = await import(pathToFileURL(resolve(tools, "node_modules/@sparticuz/chromium/build/index.js")));
      return {executablePath: await binary.executablePath(), args: binary.args};
    })();
const csp = (await readFile(resolve(root, "internal/httpapi/server.go"), "utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];

const minutesAgo = minutes => new Date(Date.now() - minutes * 60_000).toISOString();
// The newest approval page holds only the idea; the desk approval a-old is
// older than that page, so opening it must read the wider approval list.
const pageApprovals = [
  {id: "idea-1", task_id: "pet-task", kind: "idea", title: "整理渠道联系人", summary: "想法说明", risk: "low", status: "pending", created_at: minutesAgo(10)},
];
const allApprovals = [
  ...pageApprovals,
  {id: "a-old", task_id: "pet-task", kind: "owner_decision", title: "是否合并 task-801 的候选", summary: "宠物的理由摘要", risk: "high", status: "pending", created_at: minutesAgo(60)},
];
// ?history=1 serves an approval history of 44 rows in mixed states, paged 30
// at a time like the server: the records tab's history group must show every
// status newest first, filter by kind and status, and load the next page.
const historyApprovals = Array.from({length: 44}, (_, i) => ({
  id: `h-${String(i).padStart(2, "0")}`, task_id: "pet-task", kind: i % 4 === 0 ? "idea" : "owner_decision",
  title: `历史审批 ${i}`, summary: "历史", risk: "low",
  status: ["approved", "rejected", "cancelled", "pending"][i % 4],
  created_at: minutesAgo(1000 + i * 60), resolved_at: i % 4 === 3 ? "" : minutesAgo(900 + i * 60),
}));
const desk = {
  needs_owner: [
    {kind: "blocked", task_id: "t-790", task_code: "task-790", title: "需要一个权限才能继续", detail: "缺少权限", since: minutesAgo(90)},
    {kind: "approval", approval_id: "a-old", approval_kind: "owner_decision", risk: "high", task_id: "t-801", task_code: "task-801", title: "是否合并 task-801 的候选", detail: "宠物的理由摘要", since: minutesAgo(60)},
    {kind: "question", task_id: "t-813", task_code: "task-813", title: "宠物工作台改造计划", questions: ["先只做第一步？", "只出计划？"], since: minutesAgo(45)},
  ],
  needs_owner_total: 3,
  later: [
    {kind: "idea", approval_id: "idea-1", title: "整理渠道联系人", since: minutesAgo(10)},
    {kind: "next_step", task_id: "t-3", task_code: "task-3", title: "做完一轮的任务", detail: "等评审意见", since: minutesAgo(200)},
  ],
  later_total: 2,
  waiting_others: [
    {kind: "review", task_id: "t-805", task_code: "task-805", title: "评审中的任务", on: "task-806", since: minutesAgo(50)},
    {kind: "channel", title: "飞书群 A", on: "c-1", count: 3, since: minutesAgo(4)},
  ],
  waiting_others_total: 2,
  running: [
    {task_id: "t-811", task_code: "task-811", title: "跑过夜稳定性对比", status: "active", turn_status: "running", detail: "正在对比", hardware: ["调试板 1"], since: minutesAgo(12)},
  ],
  running_total: 1,
  corrections: [{at: minutesAgo(300), approval_id: "a-9", kind: "delete_workspace", title: "删除工作区 X", owner_note: "这个还要留着对比"}],
  open_loops: ["跟进合作方答复"], open_loops_total: 5,
  agenda: ["整理渠道"], agenda_total: 3,
  last_reply: {text: "推进了 task-790，等 owner 批权限", finished_at: minutesAgo(20), noop: false, from_wake: true},
};
desk.waiting_others.push({kind: "loop", title: "等合作方答复接口格式", detail: "周五再问一次", on: "core/loops.md", since: "0001-01-01T00:00:00Z"});
desk.waiting_others_total = desk.waiting_others.length;
// Layout fixtures (owner's 2026-11-26 screenshot): "owner" has the same
// amount of content as the live desk, "large" is the server's upper bound.
const longReply = `这轮把 0.5.577 的来源查清了，不用你再解释：它的 commit \`061d1cf\` 就是 **task-813「宠物工作台改造计划」三步的合并提交**——那个 Task 13:53 说三步都合进 main、可以部署体验，14:18 就有人用同一个部署 Skill 把它装上了。已把这层关系记进 loops 和 worklog，0.5.577 运行正常（health ok，渠道 ready）。\n\n另外做了一件小事：**watch 了 task-813**。它改的是我的工作台（近 7 天、宠物上一轮、等待项、记录页），和我直接相关，但现在是你在推动、Opus 在做台账修复，我不插手，只在它收尾或部署后按真实数据体验并反馈。task-276 仍等王小二修两处统计问题；__其余项目__没有新的异常，渠道都在线，下一轮继续看部署后的真实数据和台账修复的评审结论，有变化再提给你。`.padEnd(400, "。");
const ownerDesk = {
  needs_owner: [{kind: "question", task_id: "t-276", task_code: "task-276", title: "Bulbcam本地录制改标志MP4+录制音频开关", questions: ["App 原因码与文案未定：只新增设备内部详情，不改现有异常 3/格式化 4。", "退避例外及 SD/云警检出帧口径、容差与降级，默认开关和直播影响阈值待确认。", "Wi-Fi 产测 FEATURE_ID 与低内存 RX 策略待正式整合前确定。"], since: minutesAgo(11)}],
  needs_owner_total: 1, later: [], later_total: 0, waiting_others: [], waiting_others_total: 0,
  running: [{task_id: "t-813", task_code: "task-813", title: "宠物工作台改造计划", status: "active", turn_status: "running", since: minutesAgo(11),
    detail: "owner 说“删除并修复”：原任务分支已删除（已全部在 main 里）；宠物接口覆盖台账生成器的修复已派给 Opus，批次 collaboration_batch_996a7a35db9d7209c7a6，在新分支 aha/task_e40adf343e3e375b5f7c-coverage（从 main 061d1cf 建）上做，进行中。要修的是：扫描器不认裸函数名的 handler（server.go 三处 workspaceViewerMethodNotAllowed），之后还卡在 registerWorkspaceTerminalRoutes 未分类；修好后用 -update 重新生成三份台账。"}],
  running_total: 1, corrections: [], open_loops: [], open_loops_total: 0, agenda: [], agenda_total: 0,
  last_reply: {text: longReply, finished_at: minutesAgo(5), noop: false, from_wake: true},
};
const largeDesk = {
  ...ownerDesk,
  needs_owner: Array.from({length: 50}, (_, i) => ({kind: i % 2 ? "blocked" : "question", task_id: `t-n${i}`, task_code: `task-n${i}`, title: `要你定的第 ${i + 1} 件事`, detail: "说明文字".repeat(30), questions: ["问题一？", "问题二？"], since: minutesAgo(100 - i)})),
  needs_owner_total: 50,
  waiting_others: Array.from({length: 30}, (_, i) => ({kind: "review", task_id: `t-w${i}`, task_code: `task-w${i}`, title: `等别人的第 ${i + 1} 件`, on: "task-999", since: minutesAgo(40 + i)})),
  waiting_others_total: 30,
  running: Array.from({length: 30}, (_, i) => ({...ownerDesk.running[0], task_id: `t-r${i}`, task_code: `task-r${i}`})),
  running_total: 30,
};
const ownerInsights = {
  from: minutesAgo(7 * 24 * 60), to: minutesAgo(0), actions: 311,
  approvals: {total: 67, approved: 40, rejected: 14, cancelled: 3, pending: 10, ideas: 1},
  corrections: 14, wakes: {turns: 1497, noop: 194, tokens: 98765432, token_scope: "window"},
};
const insights = {
  from: minutesAgo(8 * 24 * 60), to: minutesAgo(0), actions: 12,
  approvals: {total: 5, approved: 2, rejected: 1, cancelled: 1, pending: 1, ideas: 3},
  corrections: 2, wakes: {turns: 40, noop: 31, tokens: 123456, token_scope: "window"},
};
const watches = [
  {task_id: "t-w", code: "task-9", title: "关注的任务", status: "active", watched: true, ignored: false, reason: "manual", created_at: minutesAgo(600), updated_at: minutesAgo(30)},
];
// The layout desks also carry ignored and unfollowed tasks, so all three
// follow lists render.
const layoutWatches = [
  ...watches,
  ...Array.from({length: 20}, (_, i) => ({task_id: `t-ig${i}`, code: `task-ig${i}`, title: `忽略的任务 ${i}`, status: "active", watched: true, ignored: true, reason: "auto", created_at: minutesAgo(900), updated_at: minutesAgo(60 + i)})),
  ...Array.from({length: 20}, (_, i) => ({task_id: `t-un${i}`, code: `task-un${i}`, title: `未关注的任务 ${i}`, status: "active", watched: false, ignored: false, reason: "auto", created_at: minutesAgo(900), updated_at: minutesAgo(80 + i)})),
];

// Follow-list sizes for the always-open lists: ?watches=small is watched 1 /
// ignored 2 / unfollowed 1, ?watches=huge is 200 / 300 / 50.
const watchSet = (watched, ignored, unfollowed) => [
  ...Array.from({length: watched}, (_, i) => ({task_id: `t-fw${i}`, code: `task-fw${i}`, title: `关注 ${i}`, status: "active", watched: true, ignored: false, reason: "manual", created_at: minutesAgo(900), updated_at: minutesAgo(30 + i)})),
  ...Array.from({length: ignored}, (_, i) => ({task_id: `t-fi${i}`, code: `task-fi${i}`, title: `忽略 ${i}`, status: "active", watched: true, ignored: true, reason: "auto", created_at: minutesAgo(900), updated_at: minutesAgo(60 + i)})),
  ...Array.from({length: unfollowed}, (_, i) => ({task_id: `t-fu${i}`, code: `task-fu${i}`, title: `未关注 ${i}`, status: "active", watched: false, ignored: false, reason: "auto", created_at: minutesAgo(900), updated_at: minutesAgo(80 + i)})),
];
const watchSets = {small: watchSet(1, 2, 1), huge: watchSet(200, 300, 50)};

// ?decide=1: approvals of every inline shape on the desk.
const decideApprovals = [
  {id: "d-low", task_id: "pet-task", kind: "permission_change", title: "开启渠道管理权限", summary: "低风险", risk: "low", status: "pending", created_at: minutesAgo(50)},
  {id: "d-high", task_id: "pet-task", kind: "owner_decision", title: "合并高风险分支", summary: "高风险", risk: "high", status: "pending", created_at: minutesAgo(40)},
  {id: "d-delete", task_id: "pet-task", kind: "delete_workspace", title: "删除旧工作区", summary: "删除", risk: "medium", status: "pending", created_at: minutesAgo(30)},
  {id: "d-choice", task_id: "pet-task", kind: "owner_decision", title: "选一个方案", summary: "要选", risk: "low", status: "pending", payload: JSON.stringify({options: ["plan_a", "plan_b"]}), created_at: minutesAgo(20)},
  {id: "d-idea", task_id: "pet-task", kind: "idea", title: "整理想法", summary: "想法", risk: "low", status: "pending", created_at: minutesAgo(10)},
];
const decideNeed = item => ({kind: item.kind === "idea" ? "idea" : "approval", approval_id: item.id, approval_kind: item.kind, risk: item.risk, title: item.title, detail: item.summary, since: item.created_at});

const recommendationValue = 'Proceed <keep "this">';
const longRecommendation = 'Keep ' + 'this-phase-'.repeat(75);
const recommendationApprovals = ["d-recommended", "d-recommended-high", "d-invalid"].map((id, index) => ({
  id, task_id: "pet-task", kind: "owner_decision", status: "pending", created_at: minutesAgo(40 - index),
  title: "Choose " + id, summary: "Compare plans", risk: index === 1 ? "high" : "low",
  payload: JSON.stringify({
    options: ["Later", index === 1 ? longRecommendation : recommendationValue],
    recommended: index === 2 ? "not offered" : index === 1 ? longRecommendation : recommendationValue,
    reason: 'Recommendation for <img src=x onerror="window.__unsafe = true">',
  }),
}));

const zeroTime = "0001-01-01T00:00:00Z";
const continueEN = "Continue with the next step on your status card. If you cannot proceed, say what is blocking you.";
const continueZH = "继续：按状态卡上的下一步往下做；做不了就说明卡在哪。";
const markup = '<img src=x onerror="window.__unsafe = true">评审材料';
const workstreamDesk = {
  ...desk,
  corrections: [{at: minutesAgo(80), title: "Archive stale build notes", owner_note: "Keep the latest installation notes."}],
  open_loops: ["Check the export format with Design"], open_loops_total: 1,
  agenda: ["Compare the next stability run"], agenda_total: 1,
  last_reply: {text: "The review is ready. I will check the export after design replies.", finished_at: minutesAgo(4), noop: false, from_wake: true},
  needs_owner: [
    {kind: "question", task_id: "t-813", task_code: "task-813", title: "Pet workbench refresh", stuck_on: "owner",
      questions: ["This unrelated question must stay hidden"], since: minutesAgo(49),
      lines: [{id: "release", title: "Release order", state: "waiting", step: "Choose a rollout window", blocker: "Owner approval"}]},
    {kind: "question", task_id: "t-790", task_code: "task-790", title: "Update workspace access", stuck_on: "unknown",
      questions: ["Keep access restricted to the build server?"], since: minutesAgo(25)},
  ],
  needs_owner_total: 2,
  later: [{kind: "next_step", task_id: "t-later", task_code: "task-814", title: "Update the installation notes", detail: "Confirm the new command", stuck_on: "unknown", since: minutesAgo(5)},
    {kind: "question", task_id: "t-empty-lines", task_code: "task-815", title: "No active workstreams", lines: [], questions: ["This obsolete question must stay hidden"], since: zeroTime}],
  later_total: 2,
  stalled: [
    {task_id: "t-stall-one", task_code: "task-816", title: "Recheck webhook delivery", line_id: "replay", line_title: "Retry audit", detail: "Compare delivery logs from the last run", since: minutesAgo(68)},
    {task_id: "t-stall-two", task_code: "task-817", title: "Check the migration fixture", detail: "Run the database upgrade tests", since: minutesAgo(27)},
  ],
  stalled_total: 2,
  waiting_others: [
    {kind: "line", task_id: "t-line", task_code: "task-819", title: "Finish the API guide", on: "Design, Docs", since: minutesAgo(35),
      lines: [{id: "diagram", title: "Navigation diagram", who: "Design", state: "waiting", step: "Waiting for revised assets"}, {id: "edit", title: "Docs pass", who: "Docs", state: "waiting"}]},
    {kind: "review", task_id: "t-805", task_code: "task-805", title: "Check installer packaging", on: "task-818", since: minutesAgo(18)},
  ],
  waiting_others_total: 2,
  running: [{task_id: "t-811", task_code: "task-811", title: "Overnight stability run", status: "active", detail: "Comparing the last two runs", since: minutesAgo(12)}],
  running_total: 1,
  recent: [
    {task_id: "t-recent-done", task_code: "task-820", title: "Profiled the task list", status: "completed", watched: false, last_active: minutesAgo(4)},
    {task_id: "t-recent-watched", task_code: "task-821", title: "Rotate test credentials", status: "waiting_user", watched: true, last_active: minutesAgo(6)},
    {task_id: "t-recent-cancelled", task_code: "task-822", title: "Retire obsolete test job", status: "cancelled", watched: false, last_active: minutesAgo(30)},
  ],
  recent_total: 5,
};
const workstreamWatches = [
  {...watches[0], title: "Audit the installer"},
  {...layoutWatches[1], title: "Old synchronization trial"},
];
const lifecycleFixture = {
  task: {id: "t-813", code: "task-813", title: "Pet workbench refresh", status: "waiting_user", project: "AHA2",
    created_at: minutesAgo(400), updated_at: minutesAgo(15), current_goal: "Keep the desk on one screen"},
  now: {status: "The approval flow is ready for review.", next_steps: ["Verify the merged build"], open_questions: ["Which rollout window?"],
    updated_at: minutesAgo(20), stuck_on: "other", stuck_who: ["Release team"], idle_since: minutesAgo(20), lines_recorded: true},
  // Deliberately put the closed workstream first to verify grouping.
  lines: [
    {id: "layout", title: "One-screen layout", owner: "self", state: "closed", step: "Checked all viewports", updated_at: minutesAgo(70), opened_at: minutesAgo(90), closed_at: minutesAgo(70)},
    {id: "release", title: "Release order", owner: "owner", state: "waiting", step: "Choose a rollout window", blocker: "Owner approval", updated_at: minutesAgo(20), opened_at: minutesAgo(40), closed_at: zeroTime},
    {id: "notes", title: "Release notes", owner: "other", who: "Docs", state: "waiting", step: "Draft shared", updated_at: zeroTime, opened_at: minutesAgo(40), closed_at: zeroTime},
  ],
  parallel: {
    subs: [{agent_id: "sub-001", title: "Desk interface", status: "running", started_at: minutesAgo(45), finished_at: zeroTime}],
    reviews: [{task_id: "t-review", code: "task-819", status: "completed", decision: "Approved with comments", reason: "Layout and keyboard checks passed.", decided_at: minutesAgo(15)}],
  },
  timeline: [
    {at: minutesAgo(400), kind: "created"},
    {at: minutesAgo(250), kind: "goal", title: "revise", detail: "Add the lifecycle while keeping the one-screen board."},
    {at: minutesAgo(245), kind: "constraint", detail: "Keep the task links on every supporting row."},
    {at: minutesAgo(90), kind: "line_opened", title: "One-screen layout"},
    {at: minutesAgo(80), kind: "approval_requested", title: "Allow fixture updates", ref_id: "a-23"},
    {at: minutesAgo(78), kind: "approval_resolved", title: "approved", detail: "The fixtures are local.", ref_id: "a-23"},
    {at: minutesAgo(70), kind: "line_closed", title: "One-screen layout"},
    {at: minutesAgo(50), kind: "line_reopened", title: "One-screen layout"},
    {at: minutesAgo(35), kind: "line_updated", title: "Release order", detail: "Owner needs to pick a date."},
    {at: minutesAgo(15), kind: "review", title: "Approved with comments", detail: "Retest when merged."},
    {at: minutesAgo(10), kind: "future_event", title: markup},
    ...Array.from({length: 8}, (_, index) => ({at: minutesAgo(9 - index), kind: "line_updated", title: "Release notes",
      detail: `Editor update ${index + 1}: reviewed the list of changes for the release.`})),
  ],
  turns: [{id: "turn-3", sequence: 3, status: "succeeded", started_at: minutesAgo(25), finished_at: minutesAgo(20),
    duration_seconds: 300, summary: "The interface is ready for review.", error: ""}],
  stats: {turns: 3, duration_seconds: 780, tokens: 12345},
};
const compactLifecycle = {...lifecycleFixture, timeline: lifecycleFixture.timeline.filter(event => ["created", "goal", "approval_resolved", "line_closed"].includes(event.kind))};
const progressLine = (id, title, owner, step, blocker = "", plan = "", who = "") => ({
  id, title, owner, step, blocker, plan, who, state: owner === "self" ? "open" : "waiting", updated_at: minutesAgo(8),
});
const progressRow = (id, title, state, age, details = {}) => ({
  task_id: "t-" + id, task_code: "task-" + id, title, state, project: "AHA2",
  who: "", since: minutesAgo(age), last_active: minutesAgo(age), watched: false,
  now: "", next: "", questions: [], lines: [], lines_recorded: false, ...details,
});
const progressRows = [
  progressRow("813", "宠物工作台改造计划", "needs_owner", 10, {
    now: "内容上的三处毛病已修好；版面改成进展表，设计图已出，等你看。",
    lines_recorded: true,
    lines: [progressLine("push", "宠物主动推进", "self", "已派工，实现中"),
      progressLine("desk", "概览版面调整", "owner", "设计图已发给你", "版面没定，前端不能开工", "你回一句“可以”，或者指出要改的地方"),
      progressLine("fix", "内容三处修复", "self", "评审通过，等和版面一起合并")],
  }),
  progressRow("790", "更新工作区访问控制", "stalled", 42, {
    now: "白名单已改完，还差回归测试。", next: "跑一遍访问控制的回归用例。",
  }),
  progressRow("276", "BulbCam 本地录制改标志 MP4 + 录制音频开关", "waiting_others", 105, {
    now: "四条线并行，都在等现场和合作方的结果。", who: "现场人员、王小二、产品", watched: true, lines_recorded: true,
    lines: [
      progressLine("card", "实体换卡", "other", "等现场安排并回传换卡结果", "要人到现场换卡，远端没法代做", "请现场今天换卡并回传日志", "现场人员"),
      progressLine("fault", "同一挂载下 record_fault 恢复", "other", "还没测", "没有可靠的触发方法，也没有自然故障样本", "拿到触发方法或自然样本后再验证", "现场或合作方测试"),
      progressLine("board", "王小二侧整合、遗留改动和板测", "other", "等 6a01747 上板核对", "缺带统计的原始块计数和小时行证据", "请上板后回传计数", "王小二"),
      progressLine("report", "关录像后 NOWORK 的上报口径", "other", "两种情况已经区分开", "口径没定", "等产品定口径", "产品"),
    ],
    pet_last_message: {at: minutesAgo(12), text: "已提审批，批准后在群里催现场换卡。"},
  }),
  progressRow("811", "通宵稳定性测试", "running", 12, {now: "对比最近两次运行的丢帧数。"}),
  progressRow("801", "T32BV2（BulbCam v1.2）镜像瘦身", "idle", 1440),
];
const progressDesk = {
  ...desk, progress: progressRows, progress_total: 5,
  progress_counts: {needs_owner: 1, stalled: 1, trouble: 0, waiting_others: 1, running: 1, idle: 1},
  needs_owner: [{kind: "approval", approval_id: "cleanup", approval_kind: "delete_workspace", title: "清理 30 天前的任务工作区", detail: "预计释放 12 GB", risk: "medium", since: minutesAgo(120)}],
  later: [], stalled: [{task_id: "t-790"}], stalled_total: 1, corrections: [], open_loops: ["等待合作方"], open_loops_total: 1, agenda: ["核对渠道"], agenda_total: 1,
  recent: [{task_id: "t-801", task_code: "task-801", title: "T32BV2 镜像瘦身", status: "waiting_user", watched: false, last_active: minutesAgo(80)}], recent_total: 1,
  last_reply: {text: "给 task-276 提了催办审批，给 task-790 发了“继续”", finished_at: minutesAgo(12), noop: false, from_wake: true},
};
const progressInsights = {...ownerInsights, actions: 283, corrections: 17,
  approvals: {...ownerInsights.approvals, total: 60, approved: 29, rejected: 22}, wakes: {...ownerInsights.wakes, turns: 1479}};
const moreProgress = {
  ...progressDesk, progress_total: 50, progress_counts: {...progressDesk.progress_counts, trouble: 3, idle: 43},
  progress: [...progressRows, ...["blocked", "failed", "stopped"].map(state => progressRow(state, "Problem " + state, state, 200, {error: "Failure <img src=x>"})),
    ...Array.from({length: 42}, (_, i) => progressRow("extra-" + i, "Extra work " + i, "idle", 7))],
};
const longText = "VeryLongServerValue".repeat(22);
const longProgress = {
  ...progressDesk, progress_total: 1,
  progress: [progressRow("813", "Long workstreams <img src=x>", "needs_owner", 10, {
    approval: {id: "attached", title: "Attached approval", kind: "create_task", risk: "low"},
    now: longText, lines_recorded: true,
    lines: Array.from({length: 8}, (_, i) => progressLine(String(i), longText, i === 7 ? "owner" : "other", longText, longText, longText, longText)),
  })],
};
const overviewEleven = {...progressDesk, open_loops_total:15, ledger_waits_total:33, progress_total:2, progress:[
  progressRow("mixed-11", "Mixed workstreams", "needs_owner", 10, {lines_recorded:true, lines:[
    {...progressLine("other-open", "Other open", "other", "Working"), state:"open"},
    {...progressLine("self-block", "Self waiting with blocker", "self", "Investigating", "Out of capacity"), state:"waiting"},
    progressLine("owner", "Owner without blocker", "owner", "Awaiting reply"),
    progressLine("other-wait", "Other waiting", "other", "Waiting"),
    {...progressLine("other-block", "Other blocked", "other", "Waiting"), state:"blocked"},
    {...progressLine("self-wait", "Self waiting without blocker", "self", "Ready to continue", " "), state:"waiting"},
    progressLine("self", "Self open", "self", "Working"),
  ],pet_last_message:{at:minutesAgo(1439),text:"Recent pet note"}}),
  progressRow("fallback-11", "Fallback workstreams", "running", 10, {lines_recorded:true, lines:[
    progressLine("one", "Fall back to all", "self", "Working"),
    {...progressLine("two", "No attention needed", "other", "Working"), state:"open"},
  ],pet_last_message:{at:minutesAgo(1441),text:"Old pet note"}}),
]};
const overviewElevenReplies = {
  period:"**巡检完成。** 后面不是结论。\n\n- **完整内容** with `code` and [guide](https://example.com)\n\n" +
    "正文".repeat(250) + " 尾部 <script>unsafe</script> <img src=x onerror=unsafe()> [blocked](javascript:ignored)",
  newline:"First line\nSecond line is not a summary.",
  limit:"🐾".repeat(64),
  noop:"NOOP · read all tasks.",
};
const footerReply = {text:"巡检完成。已经核对任务状态和 owner 的决定，跟进安装器配置、渠道回执和 Windows 本地部署。这一轮没有新增的任务需要打扰 owner，等待现有反馈再继续。" + "后续只在结果发生变化时更新清单。".repeat(8) + " <img src=x> 完整巡检尾句。",
  finished_at:minutesAgo(7),from_wake:true,noop:false};
const footerEmpty = {...progressDesk,open_loops:[],open_loops_total:0,agenda:[],agenda_total:0,corrections:[],last_reply:undefined};
const fixtureLoops = [
  "waiting | 2026-09-03 | Win10 本地改造 | 等 owner 在新机器实测反馈，启动后核对 WSL 后端与数据目录 | 未部署",
  "waiting | 2026-09-04 | 安装器 0.5.1x | 等 owner 安排重新注册系统安装器，保留原有的备份目录和运行日志 | 未重新注册",
  "blocked | 2026-09-05 | 低内存部署健康余量 | 等 owner 确认取舍。后续只在诊断接口和预检。 | 未改动源码",
];
const ledgerInline = "See `record_fault` with **logs** and *notes*: [guide](https://example.com)";
const ledgerUnsafe = " [blocked](javascript:alert(1)) <script>probe</script> <img src=x onerror=probe()>";
const footerFew = {...footerEmpty,open_loops:[fixtureLoops[0]+" · "+ledgerInline+ledgerUnsafe,"无法拆分的旧条目 <script>"],open_loops_total:2,
  agenda:["next | 核对渠道 | 先检查消息回执"],agenda_total:1,
  corrections:[{title:"需要纠正的建议 <img src=x>",owner_note:"沿用 owner 的表述 <script>"}],last_reply:footerReply};
const footerDigest = {...footerEmpty,open_loops:fixtureLoops,open_loops_total:15,last_reply:footerReply};
const footerLong = {...footerDigest,open_loops:[...fixtureLoops,...Array.from({length:12},(_,i)=>"waiting | 2026-09-10 | 跟进现场 "+(i+1)+" | " + "长说明要在卡片内部换行滚动。".repeat(18) + "…")]};
const overviewApprovals = Array.from({length:9}, (_,i) => ({
  kind:i===8 ? "idea" : "approval", approval_id:"overview-"+i, approval_kind:"owner_decision",
  title:["确认今晚的自动巡检时间","核对新机器安装结果","确认渠道的催办消息","更新归档保留时间",
    "确认测试用例的范围","是否导出本周进展","检查知识库条目","审阅部署前的提示","把进展汇总到任务页"][i],
  detail:"请确认是否按任务里记录的方案继续", risk:"low", since:minutesAgo(155+i),
}));
const overviewTwo = [progressRows[0],progressRows[2]];
const footerFewTasks = {...footerLong,progress:overviewTwo,progress_total:2,needs_owner:overviewApprovals.slice(0,8),later:overviewApprovals.slice(8)};
const footerManyTasks = {...footerFewTasks,progress:moreProgress.progress.slice(0,15),progress_total:15};
const footerNoApprovals = {...footerFewTasks,needs_owner:[],later:[]};
const footerApprovalOnly = {...footerFewTasks,progress:[],progress_total:0};
const footerWeek = {...progressInsights,from:"2026-11-20T10:00:00Z",to:"2026-11-27T10:00:00Z",
  approvals:{total:61,approved:29,rejected:22,cancelled:9,pending:1,ideas:1},wakes:{turns:1497,noop:273,tokens:50000,token_scope:"window"}};

const watch8Named = [
  ...progressRows.map(row => ({task_id: row.task_id, code: row.task_code, title: row.title, status: "waiting_user",
    state: row.watched ? "followed" : "unfollowed", watched: row.watched, ignored: false, reason: row.watched ? "manual" : "",
    created_at: row.last_active, updated_at: row.last_active})),
  ...watchSet(3, 3, 3).map((row, i) => ({...row, code: "task-" + (823 + i),
    title: ["核对发布窗口", "验收本地录制", "跟进渠道可用性", "过时的同步试验", "旧工作区整理", "关闭的迁移提案", "检查构建日志", "清理旧镜像", "补齐打包说明"][i],
    ignored_at: row.ignored ? row.updated_at : undefined})),
];
const watch8Sample = {...progressDesk,
  recent: [...watch8Named].sort((a,b) => b.updated_at.localeCompare(a.updated_at)).map(row => ({task_id: row.task_id, task_code: row.code, title: row.title,
    status: row.status, last_active: row.updated_at, watched: row.watched, ignored: row.ignored})),
  recent_total: watch8Named.length,
};
const watch8Desk = {
  empty: progressDesk, one: progressDesk, many: progressDesk, sample: watch8Sample,
  busy: {...progressDesk, progress: moreProgress.progress.slice(0, 15), progress_total: 15},
};
const watch8Many = watchSet(30, 30, 30).map((row, i) => !row.ignored ? row : {
  ...row, ignored_at: row.updated_at, watched: i % 2 === 0, reason: i % 2 === 0 ? "auto" : "ignored",
});
const watch8Sets = {empty: [], one: watchSet(1, 1, 1), many: watch8Many, busy: watch8Many, sample: watch8Named};
const phase7Core = [
  {name:"identity.md",content:"# 身份\n\n我是 AHA 的宠物，负责协助巡检和跟进任务。"},
  {name:"principles.md",content:"# 做事准则\n\n" + "遇到卡点先保留证据，下一轮沿着已有结果继续。\n".repeat(180)},
  {name:"changes.md",content:"# 变更\n\n2026-11-26 记录新的巡检原则。"},
  {name:"loops.md",content:"# 未闭环\n\n- waiting | 等现场回传日志 | 明天再问"},
  {name:"agenda.md",content:"# 议程\n\n- next | 核对下周发布计划 | 看评审记录"},
];
const phase7Log = Array.from({length:26},(_,i)=>({
  date: "2026-11-" + String(26-i).padStart(2,"0"),
  content: "# 工作记录\n\n跟进 BulbCam 上板验收和宠物工作台。" + (i ? "" : "\n\n当日工作证据。"),
}));
const phase7Approvals = Array.from({length:60}, (_, i)=>({
  id:"phase7-"+i, task_id:"task_pet", kind:i%9===7?"idea":"owner_decision",
  title: [
    "task-276 PC 实播归属：本方接原片还是合作方本地验",
    "task-276：容量误报与 record_fault 调试",
    "task-276 V2 收口：安排现场验证窗口？",
    "task-276：5166 停在 debug 模式，需现场清 .debug_flag",
    "task-276：实板验收怎么走", "测试审批，看概览效果",
  ][i%6], summary:"验证消息", risk:i%4===3?"medium":"low",
  status:i%10===9?"pending":i%6===2?"rejected":i%6===5?"cancelled":"approved",
  decision_reason:i%3===0?"按建议：本方接原片":"",
  created_at:minutesAgo(120+i*30), resolved_at:i%10===9?"":minutesAgo(100+i*30),
}));
const phase7Watches = [
  {task_id:"t-813",code:"task-813",title:"很长的任务标题 record_fault ".repeat(30), status:"waiting_user",watched:true,ignored:false,updated_at:minutesAgo(17),created_at:minutesAgo(100),reason:"manual"},
  {task_id:"t-276",code:"task-276",title:"BulbCam 录像问题",status:"waiting_user",watched:false,ignored:true,updated_at:minutesAgo(4),created_at:minutesAgo(110),reason:"manual"},
];
const phase7Desk = {...progressDesk, recent: Array.from({length:12},(_,i)=>({
  task_id:"recent-"+i,task_code:"task-"+(801+i),title:i===0?"很长的最近活动标题 "+"long_".repeat(80):"较新的工作 "+i,
  watched:false,status:"waiting_user",last_active:minutesAgo(30+i),
})),recent_total:12};
const records9LongNote = "等待 owner 在新机器实测反馈，结果补到任务 276，按回传日志核对重启和录像行为。".repeat(10);
const records9Loops = "# 未闭环\n\n格式提示：状态 | 事项 | 下一步 | 关闭条件\n\n## 工作\n- waiting | 2026-09-03 | Win10 本地改造 | " + records9LongNote + " | 未部署\n- open | 更新验收说明 | 补截图\n\n## 之后再看\n说明：现场回传后再排后续工作。\n- blocked | 合作方板测 | 等板卡借出";
const records9Agenda = "# 议程\n\n## 本周\n- next | 核对渠道设置 | 看评审记录\n- in_progress | 2026-11-28 | 记录发布窗口 | "+ledgerInline;
const records9Markup = "# 2026-11-27\n\n## 00:07 自由时间\n\n- **task-813 进入运行中**，已核对 `record_fault`。\n- 验收本地录制，保留现场日志。";
const records9Unsafe = "\n\n<script>window.__recordScriptRan = true</script> <img src=x onerror=window.__recordScriptRan=true> [Bad JS](javascript:alert(1)) [Bad data](data:text/html,probe) [Safe](https://example.com)";
const records9Approvals = [
  ...Array.from({length:9},(_,i)=>({id:"records9-pending-"+i,task_id:"task_pet",kind:"owner_decision",
    title:["确认现场实测范围","审议发布窗口","归档已结束任务"][i%3]+" · "+(i+1),status:"pending",risk:"medium",
    created_at:minutesAgo(220+i),resolved_at:zeroTime})),
  ...phase7Approvals.filter(row => row.status !== "pending"),
];
const records9Desk = {...phase7Desk,
  needs_owner:records9Approvals.slice(0,9).map(decideNeed), needs_owner_total:9,
  last_reply:{text:records9Markup,finished_at:minutesAgo(4),from_wake:true},
  recent:phase7Desk.recent.map((row,i)=>({...row,
    title:["完成宠物工作台布局回归","检查本地录制日志","回传渠道检查结果","归档部署说明"][i%4],
    status:["completed","failed","waiting_user","cancelled"][i%4],
    state:["unfollowed","followed","unfollowed","ignored"][i%4],
    watched:i%4===1, ignored:i%4===3,
  })),
};
const speedLedger = "# Open\n- waiting | 2026-09-03 | Waiting probe\n";
const speedClosed = "# Open\n\n## 已关闭\n- done | 2026-09-03 | Waiting probe\n";
const bootstrap = `
const json = (value, status = 200) => new Response(JSON.stringify(value), {status, headers: {"Content-Type": "application/json"}});
const params = new URLSearchParams(location.search);
const phase7 = params.get("phase7");
const phase7Empty = phase7 === "empty";
const speed11 = phase7 === "speed11";
window.__speedReads = [];
window.__speedWrites = [];
let speedClosed = false;
let speedHash = "snapshot-1";
const records9 = phase7 === "records9";
const records9Security = records9 && params.get("security") === "1";
const records9Probe = records9Security ? ${JSON.stringify(records9Unsafe)} : "";
const phaseCore = records9 ? [
  {name:"loops.md",content:${JSON.stringify(records9Loops)} + (records9Security ? ${JSON.stringify("\n- open | Safety probe | <script>window.__recordScriptRan = true</script>")} : "")},
  {name:"agenda.md",content:${JSON.stringify(records9Agenda)} + (records9Security ? ${JSON.stringify(ledgerUnsafe)} : "")},
  {name:"identity.md",content:${JSON.stringify(records9Markup)} + records9Probe},
] : ${JSON.stringify(phase7Core)};
const phaseLog = records9 ? [{date:"2026-11-27",content:${JSON.stringify(records9Markup)} + records9Probe}] : ${JSON.stringify(phase7Log)};
const phase7Assistant = {id:"assistant",character:params.get("character") || "gugugaga",name:"AHA",nickname:"AHA",pet_enabled:true,enabled:true,
  pet_idle_minutes:5,pet_hourly_limit:phase7 === "unlimited" ? 0 : 6,pet_free_daily_turns:3,pet_quiet_enabled:true,pet_quiet_start:23,pet_quiet_end:8,
  pet_allow_view_tasks:true,pet_allow_message_tasks:true,pet_allow_delegate_answers:true,pet_allow_create_tasks:true,
  pet_allow_manage_knowledge:true,pet_allow_manage_channels:true};
window.__settingsWrites = [];
window.__brainCalls = 0;
window.__resetWrites = [];
const phase7Approvals = records9 ? ${JSON.stringify(records9Approvals)} : ${JSON.stringify(phase7Approvals)};

const layoutDesks = {workstreams: ${JSON.stringify(workstreamDesk)}, owner: ${JSON.stringify(ownerDesk)}, large: ${JSON.stringify(largeDesk)}, progress: ${JSON.stringify(progressDesk)}, progressMany: ${JSON.stringify(moreProgress)}, progressLong: ${JSON.stringify(longProgress)}, footerEmpty:${JSON.stringify(footerEmpty)}, footerFew:${JSON.stringify(footerFew)}, footerLong:${JSON.stringify(footerLong)}, footerDigest:${JSON.stringify(footerDigest)},footerFewTasks:${JSON.stringify(footerFewTasks)},footerManyTasks:${JSON.stringify(footerManyTasks)},footerNoApprovals:${JSON.stringify(footerNoApprovals)},footerApprovalOnly:${JSON.stringify(footerApprovalOnly)}};
const watchSets = ${JSON.stringify({...watchSets, progress: [...watches, ...watch8Named]})};
const workstreamWatches = ${JSON.stringify(workstreamWatches)};
window.__desk = params.get("desk") === "0" ? undefined : layoutDesks[params.get("desk")] || ${JSON.stringify(desk)};
if (params.get("desk") === "overview11") {
  const replies = ${JSON.stringify(overviewElevenReplies)};
  const mode = params.get("reply11") || "period";
  window.__desk = ${JSON.stringify(overviewEleven)};
  window.__desk.last_reply = {text:mode==="period" ? "巡检完成。旧预览。" : replies[mode],finished_at:"2026-11-27T12:30:00Z",
    full_text:mode==="period" ? replies[mode] : undefined,from_wake:true,noop:mode==="noop"};
}
if (phase7 && phase7 !== "overview9") window.__desk = phase7Empty ? {...window.__desk, recent:[],recent_total:0} : ${JSON.stringify(phase7Desk)};
if (records9) {
  window.__desk = ${JSON.stringify(records9Desk)};
  window.__desk.last_reply.text += records9Probe;
}
const mobile11 = params.has("mobile11");
if (mobile11) {
  const tasks = ${JSON.stringify(overviewEleven.progress)};
  const titles = ["已交给现场核对","巡检卡在回传日志","等你确认验收范围","等现场反馈","等协作者解除阻塞","等输入但没有卡点","正在整理检查结果"];
  tasks[0].title = "宠物工作台手机宽度验收";
  tasks[0].lines.forEach((line,i)=>Object.assign(line,{
    title:titles[i],step:"核对安装和回执，记录现场反馈。",blocker:line.blocker.trim() ? "还缺本次回归的原始日志。" : "",
    who:line.owner==="other"?"现场人员":"",plan:i===2?"先确定本轮验收范围，再开始截图。":"补齐现场信息之后继续验证。",
  }));
  tasks[0].pet_last_message.text = "已发出催办审批，等主人确认。";
  tasks[1].title = "调整本地录制的验收说明";
  tasks[1].lines.forEach((line,i)=>Object.assign(line,{title:["补流程截图","补回归说明"][i],step:"正在按记录逐条核对。"}));
  Object.assign(window.__desk.needs_owner[0], {task_id:"completed-task",task_code:"task-830"});
  window.__desk = {...window.__desk,progress:tasks,progress_total:tasks.length,open_loops:["waiting | 2026-11-20 | 回传截图 | 核对移动端样式"],open_loops_total:1,ledger_waits_total:2};
}
const overview10 = params.get("overview10");
const standalone10 = overview10 === "mixed" || overview10 === "standalone";
const attached10 = overview10 === "mixed" || overview10 === "attached";
if (overview10) {
  const independent = ${JSON.stringify([overviewApprovals[0], overviewApprovals.at(-1)])};
  const task = ${JSON.stringify(progressRows[0])};
  const needs = standalone10 ? [independent[0]] : [];
  if (overview10 === "mixed") {
    Object.assign(independent[0], {task_id:"completed-task",task_code:"task-830"});
    Object.assign(independent[1], {task_id:task.task_id,task_code:task.task_code});
  }
  if (attached10) {
    task.approval = {id:"attached-10",kind:"send_channel_message",title:"任务里的审批"};
    needs.push({kind:"approval",approval_id:task.approval.id,approval_kind:task.approval.kind,title:task.approval.title,task_id:task.task_id});
  }
  window.__desk = {...window.__desk, progress:[task],progress_total:1,
    needs_owner:needs, later:standalone10 ? [independent[1]] : []};
}
const countGate = overview10 === "mixed" ? new Promise(resolve => { window.__releaseApprovalCount = resolve; }) : null;
const mentionProbe = params.has("mention19");
const mentionCases = [
  ["named", {mention_identity_link_ids:["first","second"],mention_display_names:["王小二","<img src=x onerror=alert(1)>"]},
    {count:2,names:["王小二","<img src=x onerror=alert(1)>"]}],
  ["none", {mention_none:true,mention_identity_link_ids:[]}, {count:0}],
  ["legacy", {mention_identity_link_ids:["first","second"]}, {count:2}],
  ["old-empty", {}, {count:0}],
];
const mentionApprovals = [];
if (mentionProbe) {
  window.__desk = {...window.__desk, needs_owner:[], later:[], progress:[], progress_total:mentionCases.length};
  for (const [kind, payload, mentions] of mentionCases) {
    for (const area of ["standalone","task"]) {
      const id = area+"-"+kind;
      const approval = {id,kind:"external_channel_send",title:id,summary:"Send to the channel",risk:"high",
        status:"pending",payload:JSON.stringify(payload),created_at:new Date().toISOString()};
      mentionApprovals.push(approval);
      if (area === "standalone") window.__desk.needs_owner.push({
        kind:"approval",approval_id:id,approval_kind:approval.kind,title:id,since:approval.created_at,mentions});
      else window.__desk.progress.push({task_id:"mention-"+kind,state:"needs_owner",title:"Task "+kind,
        since:approval.created_at,lines_recorded:false,approval:{...approval,mentions}});
    }
  }
}
const watch8 = params.get("watch8");
const watch8Desks = ${JSON.stringify(watch8Desk)};
const watch8Lists = ${JSON.stringify(watch8Sets)};
if (watch8) window.__desk = watch8Desks[watch8];
const watchRows = mobile11 ? ${JSON.stringify(watch8Named.slice(5))} : phase7 === "overview9" ? ${JSON.stringify(layoutWatches)} : watch8 ? watch8Lists[watch8] : (phase7 ? (phase7Empty ? [] : ${JSON.stringify(phase7Watches)}) :
  (params.get("desk") === "workstreams" ? workstreamWatches : watchSets[params.get("watches")]) ||
  (layoutDesks[params.get("desk")] ? ${JSON.stringify(layoutWatches)} : ${JSON.stringify(watches)}));
window.__watchReadWaiters = [];
const weekInsights = mobile11 ? ${JSON.stringify(footerWeek)} : params.get("desk") === "overview11"
  ? {wakes:{turns:40,noop:2,tokens:123456,token_scope:params.get("token11") || "window"}}
  : params.get("desk")?.startsWith("footer") ? ${JSON.stringify(footerWeek)} : params.get("desk")?.startsWith("progress") ? ${JSON.stringify(progressInsights)} :
  layoutDesks[params.get("desk")] ? ${JSON.stringify(ownerInsights)} : ${JSON.stringify(insights)};
window.__workbenchQueries = [];
window.__taskReads = [];
window.__lifecycleReads = [];
window.__lifecycleWaiters = new Map();
window.__lifecycleMode = "ok";
window.__continueWrites = [];
const lifecycleFixture = ${JSON.stringify(lifecycleFixture)};
const compactLifecycle = ${JSON.stringify(compactLifecycle)};
window.__approvalReads = [];
window.__insightReads = 0;
// insights=fail answers 500, insights=old answers 404 like a server without
// the route, insights=slow holds the response until __releaseInsights().
window.__insightsMode = params.get("insights") || "ok";
window.__recordsMode = params.get("records") || "ok";
window.__recordsData = {
  correction_history: params.get("corrections") === "none" ? [] : [
    {at: new Date(Date.now() - 3600e3).toISOString(), approval_id: "a-9", kind: "delete_workspace", title: "删除工作区 X", owner_note: "这个还要留着对比", state: "open"},
    {at: new Date(Date.now() - 3 * 86400e3).toISOString(), approval_id: "a-8", kind: "owner_decision", title: "合并 task-700", owner_note: "先评审再合", state: "absorbed"},
    {at: new Date(Date.now() - 9 * 86400e3).toISOString(), approval_id: "a-7", kind: "owner_decision", title: "换模型", owner_note: "等下个月", state: "expired"},
  ],
  ledgers: records9
    ? [{name:"loops.md",counts:{open:records9Security?2:1,blocked:1,waiting:1},total:records9Security?4:3}, {name:"agenda.md",counts:{next:1,in_progress:1},total:2}]
    : [{name:"loops.md",counts:{open:2,waiting:1},total:3}, {name:"agenda.md",counts:{next:1},total:1}],
};
window.__insightWaiters = [];
window.__releaseInsights = () => { for (const resolve of window.__insightWaiters.splice(0)) resolve(); };
const pageApprovals = ${JSON.stringify(pageApprovals)};
const allApprovals = ${JSON.stringify(allApprovals)};
const historyApprovals = ${JSON.stringify(historyApprovals)};
const recommend = params.get("recommend") === "1";
window.__decide = params.get("decide") === "1" || recommend;
window.__decideApprovals = recommend ? ${JSON.stringify(recommendationApprovals)} : ${JSON.stringify(decideApprovals)};
window.__resolves = [];
window.__resolveFailNext = false;
window.__resolveHold = false;
window.__resolveWaiters = [];
const decideNeed = ${decideNeed.toString()};
const decideDesk = () => {
  const pending = window.__decideApprovals.filter(item => item.status === "pending");
  // A task with questions sits among the approvals, as on a real desk.
  const question = ${JSON.stringify(desk.needs_owner.find(item => item.kind === "question"))};
  return {...${JSON.stringify(desk)}, needs_owner: [question, ...pending.filter(item => item.kind !== "idea").map(decideNeed)], needs_owner_total: pending.filter(item => item.kind !== "idea").length + 1,
    later: pending.filter(item => item.kind === "idea").map(decideNeed), later_total: pending.filter(item => item.kind === "idea").length};
};
window.fetch = async (input, init = {}) => {
  const url = new URL(typeof input === "string" ? input : input.url, location.origin);
  const path = url.pathname;
  if (path === "/api/v1/auth/status") return json({authenticated: true, csrf_token: "csrf", owner: {id: "owner-1", username: "owner"}});
  if (path === "/api/v1/settings/general") return json({ok: true, general: {language: params.get("language") || "en-US"}});
  if (path === "/api/v1/system") return json({system: {web_version: "test", version: "test", started_at: new Date().toISOString()}});
  if (phase7 && path === "/api/v1/assistant") return json({
    assistant:phase7Assistant,messages:[],models:[],tools:[],pet_model_source:"official",
    pet_model_label:"gpt-6.2-sol",pet_wire_model:"gpt-6.2-sol",pet_model_available:true,pet_last_brain_at:phase7 === "never-run" ? "0001-01-01T00:00:00Z" : "2026-11-26T21:16:00Z",
    pet_brain_runs:phase7 === "unlimited" ? 7 : undefined,
  });
  if (phase7 && path === "/api/v1/pet/settings") {
    if (window.__settingsFailure) return json({ok:false,message:"Settings rejected"},400);
    const values=JSON.parse(init.body);
    window.__settingsWrites.push(values);
    for (const [key,value] of Object.entries(values)) phase7Assistant[key.startsWith("allow_") || /^(idle_minutes|hourly_limit|quiet_|free_daily_turns)/.test(key) || key === "enabled" ? "pet_"+key : key] = value;
    return json({ok:true,assistant:phase7Assistant,models:[],pet_model_source:"official",pet_model_label:"gpt-6.2-sol",pet_wire_model:"gpt-6.2-sol"});
  }
  if (phase7 && path === "/api/v1/pet/brain") {
    window.__brainCalls++;
    return json({ok:true,say:"巡检完成",actions:[]});
  }
  if (phase7 && path === "/api/v1/pet/reset") {
    window.__resetWrites.push(JSON.parse(init.body));
    return json({ok:true,result:{}});
  }
  if (path === "/api/v1/assistant") return json({assistant: {character: "gugugaga", name: "AHA", nickname: "AHA", enabled: false, pet_enabled: params.get("desk")?.startsWith("footer")}, messages: [], models: [], tools: []});
  if (path === "/api/v1/pet") return json({state:{id:"pet",mood:"neutral",action:"idle",zone:"desk"}});
  if (path === "/api/v1/pet/approvals/pending-count") {
    if (countGate) await countGate;
    const desk = params.get("desk");
    const previousSpaceFixture = ["footerFewTasks","footerManyTasks","footerNoApprovals","footerApprovalOnly"].includes(desk);
    const pending = mobile11 ? 9 : overview10 ? Number(standalone10)*2 + Number(attached10)
      : previousSpaceFixture ? window.__desk.needs_owner.length + window.__desk.later.length : 2;
    return json({ok: true, pending});
  }
  if (path.startsWith("/api/v1/pet/workbench/core/") && (init.method || "GET").toUpperCase() === "PUT") {
    if (window.__docFailure) return json({ok:false,message:"Document save rejected"},400);
    const name = decodeURIComponent(path.split("/").pop());
    window.__savedDocs = [...(window.__savedDocs || []), name];
    const file = phaseCore.find(item => item.name === name);
    if (file) file.content = JSON.parse(init.body).content;
    return json({ok: true});
  }
  if (path.startsWith("/api/v1/pet/watches/")) {
    const id = decodeURIComponent(path.split("/").pop());
    const method = init.method || "GET";
    (window.__watchWrites ||= []).push([method, id]);
    const recent = window.__desk?.recent?.find(item => item.task_id === id);
    const progress = window.__desk?.progress?.find(item => item.task_id === id);
    const watched = method === "POST";
    const ignored = method === "PATCH" && JSON.parse(init.body).ignored;
    const state = watched ? "followed" : ignored ? "ignored" : "unfollowed";
    const flags = {state, watched, ignored};
    let row = watchRows.find(item => item.task_id === id);
    if (!row && (recent || progress)) {
      row = {task_id:id, code:(recent || progress).task_code, title:(recent || progress).title,
        status:recent?.status ?? "waiting_user", created_at:(recent || progress).last_active,
        updated_at:(recent || progress).last_active};
      watchRows.push(row);
    }
    if (row) Object.assign(row, flags, {reason: watched ? "manual" : ignored ? "ignored" : "", ignored_at: ignored ? row.updated_at : undefined});
    if (recent) Object.assign(recent, flags);
    if (progress) {
      progress.watched = watched;
      if (ignored) {
        window.__desk.progress = window.__desk.progress.filter(item => item !== progress);
        window.__desk.progress_total--;
        const count = ["failed","blocked","stopped"].includes(progress.state) ? "trouble" : progress.state;
        window.__desk.progress_counts[count]--;
      }
    }
    return json({ok:true, watch:row});
  }
  if (path.startsWith("/api/v1/pet/approvals/") && path.endsWith("/resolve")) {
    const id = decodeURIComponent(path.split("/")[5]);
    const body = JSON.parse(init.body || "{}");
    window.__resolves.push({id, decision: body.decision, note: body.note || ""});
    if (window.__resolveHold) await new Promise(resolve => window.__resolveWaiters.push(resolve));
    if (window.__resolveFailNext) { window.__resolveFailNext = false; return json({ok: false, error: "pet_approval_resolve_failed", message: "执行失败：测试"}, 400); }
    const item = window.__decideApprovals.find(approval => approval.id === id);
    if (item) item.status = body.decision === "approve" ? "approved" : "rejected";
    return json({ok: true, status: item?.status});
  }
  if (path.startsWith("/api/v1/pet/approvals/") && (init.method || "GET").toUpperCase() === "GET") {
    const id = decodeURIComponent(path.split("/")[5]);
    window.__approvalReads.push(id);
    const item = (mentionProbe ? mentionApprovals : records9 ? phase7Approvals : allApprovals).find(approval => approval.id === id);
    return item ? json({ok: true, approval: item}) : json({ok: false, error: "pet_approval_not_found"}, 404);
  }
  if (path === "/api/v1/pet/workbench/insights" && url.searchParams.get("records") === "1") {
    // The records tab's read (task-813 step three). Counted apart so the
    // overview's insights checks keep their meaning.
    window.__recordsReads = (window.__recordsReads || 0) + 1;
    if (window.__recordsMode === "fail") return json({ok: false, error: "pet_insights_failed"}, 500);
    if (window.__recordsMode === "slow") {
      (window.__recordsSignals ||= []).push(init.signal);
      await new Promise(resolve => (window.__recordsWaiters ||= []).push(resolve));
    }
    if (phase7Empty) return json({ok:true,insights:{correction_history:[],ledgers:[]}});
    return json({ok: true, insights: {...${JSON.stringify(insights)}, ...window.__recordsData}});
  }
  if (path === "/api/v1/pet/workbench/insights") {
    window.__insightReads++;
    if (window.__insightsMode === "fail") return json({ok: false, error: "pet_insights_failed"}, 500);
    if (window.__insightsMode === "old") return new Response("404 page not found", {status: 404});
    if (window.__insightsMode === "slow") {
      (window.__insightSignals ||= []).push(init.signal);
      await new Promise(resolve => window.__insightWaiters.push(resolve));
    }
    return json({ok: true, insights: weekInsights});
  }
  if (speed11 && path === "/api/v1/pet/workbench/core/loops.md/close-entry") {
    const change = JSON.parse(init.body);
    window.__speedWrites.push(change);
    if (window.__speedConflict) {
      window.__speedConflict = false;
      speedHash = "snapshot-2";
      return json({ok:false,error:"pet_ledger_changed"},409);
    }
    speedClosed = change.hash === speedHash && change.line === 2 && change.status === "done";
    return json({ok:speedClosed},speedClosed ? 200 : 400);
  }
  if (path === "/api/v1/pet/workbench") {
    const limit = Number(url.searchParams.get("approval_limit") || 50);
    window.__workbenchQueries.push(limit);
    if (speed11) {
      const light = url.searchParams.get("view") === "overview";
      window.__speedReads.push(light ? "overview" : "records");
      if (window.__speedHold) await new Promise(resolve => window.__speedRelease = resolve);
      const source = {hash:speedHash,lines:speedClosed ? [] : [2]};
      const desk = {...window.__desk,open_loops:speedClosed?[]:["waiting | 2026-09-03 | Waiting probe"],
        open_loops_total:speedClosed?0:1,open_loop_source:source};
      return json({ok:true,core:light?[]:[{name:"loops.md",content:speedClosed?${JSON.stringify(speedClosed)}:${JSON.stringify(speedLedger)},ledger:source}],
        worklog:light?[]:phaseLog,worklog_total:phaseLog.length,desk,approvals:light?[]:phase7Approvals.slice(0,limit),approval_total:60,
        watches:watchRows,channels:[],updated_at:new Date().toISOString()});
    }
    if (window.__holdWatchReads) {
      const snapshot = json({ok:true, core:[], worklog:[], approvals:[], watches:watchRows, desk:window.__desk,
        updated_at:new Date().toISOString(), inspection:{health:"ok"}});
      await new Promise(resolve => window.__watchReadWaiters.push(resolve));
      return snapshot;
    }
    if (phase7 === "fail") return json({ok:false,message:"Workbench unavailable"},400);
    if (phase7 === "loading") await new Promise(() => {});
    if (phase7) {
      const approvals = phase7Empty ? [] : phase7Approvals.slice(0,limit);
      const log = phase7Empty ? [] : [...phaseLog];
      if (phase7 === "paging") {
        log[0] = {...log[0], content:log[0].content + "\\n\\n- A work log entry with enough text to read. ".repeat(80)};
        if (Number(url.searchParams.get("worklog_limit")) > 30) {
          for (let i=1;i<=5;i++) log.push({date:"2026-10-0"+i,content:"Earlier log"});
        }
      }

      return json({ok:true,core:phase7Empty ? [] : phaseCore,worklog:log,
        worklog_total:phase7 === "paging" ? 31 : log.length,desk:window.__desk,approvals,approval_total:phase7Empty?0:phase7Approvals.length,
        watches:watchRows,channels:[],updated_at:new Date().toISOString()});
    }
    if (window.__workbenchFailAfter && window.__workbenchQueries.length > 1) return json({ok: false, error: "workbench_refresh_failed"}, 500);
    const history = params.get("history") === "1";
    // Simulate the cards coming from the desk beyond the approval details page.
    const approvals = mentionProbe ? [] : window.__decide ? window.__decideApprovals.filter(item => !recommend || item.id !== "d-recommended-high").slice(0, limit) : history ? historyApprovals.slice(0, limit) : limit >= 200 ? allApprovals : pageApprovals;
    if (window.__decide) window.__desk = decideDesk();
    return json({
      ok: true, core: [{name: "loops.md", content: "loops"}, {name: "identity.md", content: "identity"}, {name: "principles.md", content: "principles"}, {name: "agenda.md", content: "agenda"}], worklog: [{date: "2026-11-25", content: "做了一件事"}], worklog_total: 1, approvals, approval_total: history ? historyApprovals.length : allApprovals.length,
      approval_counts: history ? Object.values(historyApprovals.reduce((groups, item) => { const key = (item.kind === "idea" ? "idea" : "owner_decision") + item.status; groups[key] = groups[key] || {kind: item.kind, status: item.status, count: 0}; groups[key].count++; return groups; }, {})) : [{kind: "idea", status: "pending", count: 1}, {kind: "owner_decision", status: "pending", count: 1}],
      watches: watchRows, updated_at: new Date().toISOString(),
      inspection: {health: "ok", version: "9.9.9", web_version: "web-1", uptime_minutes: 125, checked_at: new Date().toISOString(), pending_approvals: overview10 ? 99 : 2},
      channels: [{id: "c-1", name: "Mail", status: "degraded", pending: 3, degraded: true}], channel_total: 1,
      ...(window.__desk ? {desk: window.__desk} : {}),
      ...(recommend ? {desk_approval_recommendations: {"d-recommended-high": ${JSON.stringify(longRecommendation)}}} : {}),
    });
  }
  const lifecycle = path.match(/^\\/api\\/v1\\/tasks\\/([^/]+)\\/lifecycle$/);
  if (lifecycle) {
    const id = decodeURIComponent(lifecycle[1]);
    window.__lifecycleReads.push({id, signal: init.signal});
    if (window.__lifecycleMode === "old") return new Response("404 page not found", {status: 404});
    if (window.__lifecycleMode === "missing") return json({ok: false, error: "task_not_found"}, 404);
    if (window.__lifecycleMode === "fail") return json({ok: false, message: "Read interrupted"}, 500);
    if (window.__lifecycleMode === "slow") await new Promise(resolve => window.__lifecycleWaiters.set(id, resolve));
    const source = window.__lifecycleCompact ? compactLifecycle : lifecycleFixture;
    if (params.get("desk")?.startsWith("progress")) {
      source.lines[0].plan = "Reserve a bench <img src=x>";
      source.timeline = [...source.timeline, {kind:"line_updated",title:"New plan",at:new Date().toISOString(),line:{owner:"owner",state:"waiting",plan:"Reserve a bench"}},
        {kind:"pet_message",detail:"Pet ping <script>",at:new Date().toISOString()}];
    }
    const fixture = id === "t-813" ? source : {...source, task: {...source.task, id, code: id, title: "Lifecycle for " + id}};
    if (window.__lifecycleMode === "empty") return json({ok: true, lifecycle: {...fixture,
      now: {status: "", next_steps: [], open_questions: [], updated_at: "${zeroTime}", idle_since: "${zeroTime}", lines_recorded: false},
      lines: null, parallel: {subs: null, reviews: []}, timeline: null, turns: []}});
    return json({ok: true, lifecycle: fixture});
  }
  const messages = path.match(/^\\/api\\/v1\\/tasks\\/([^/]+)\\/messages$/);
  if (messages && init.method === "POST") {
    const id = decodeURIComponent(messages[1]);
    window.__continueWrites.push({id, content: JSON.parse(init.body).content});
    const mode = window.__continueMode;
    if (mode === "slow") await new Promise(resolve => { window.__releaseContinue = resolve; });
    if (mode === "fail") return json({ok: false, message: ${JSON.stringify("Send rejected: " + markup)}}, 400);
    window.__desk.stalled = window.__desk.stalled.filter(item => item.task_id !== id);
    window.__desk.stalled_total--;
    if (window.__desk.progress) {
      window.__desk.progress = window.__desk.progress.filter(item => item.task_id !== id);
      window.__desk.progress_total--;
      window.__desk.progress_counts.stalled--;
    }
    return json({ok: true, turn: {id: "new-turn"}});
  }
  // The records nav probes the pet workspace's viewer before enabling its link;
  // ?petws=fail answers like a server that cannot open it.
  if (path === "/api/v1/workspaces/workspace_pet/viewer/state") {
    return params.get("petws") === "fail" ? json({ok: false, error: "workspace_viewer_unavailable"}, 404) : json({available: true});
  }
  if (path.startsWith("/api/v1/tasks/")) {
    window.__taskReads.push(path.split("/")[4]);
    return json({ok: false, error: "task_stub"}, 404);
  }
  if (path === "/api/v1/tasks") return json({tasks: [], has_more: false});
  if (path === "/api/v1/projects") return json({projects: [], has_more: false});
  if (path === "/api/v1/workspaces") return json({workspaces: []});
  if (path === "/api/v1/models") return json({models: []});
  if (path === "/api/v1/skills") return json({skills: []});
  if (path === "/api/v1/codex-accounts") return json({accounts: []});
  if (path.startsWith("/api/v1/")) return json({ok: true});
  return json({});
};
// The global stream can be driven from the test: __emit(type) sends an
// "update" event, __reopen() fires "open" as after a reconnect.
window.__sources = [];
window.EventSource = class {
  constructor(url) { this.url = String(url); this.listeners = {}; window.__sources.push(this); }
  close() { this.closed = true; }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
};
window.__emit = type => { for (const source of window.__sources) if (!source.closed && source.url.startsWith("/api/v1/events")) for (const fn of source.listeners.update || []) fn({data: JSON.stringify({type, data: {}})}); };
window.__reopen = () => { for (const source of window.__sources) if (!source.closed && source.url.startsWith("/api/v1/events")) for (const fn of source.listeners.open || []) fn({}); };
// ?workbench=fail-after makes every workbench read after the first fail.
window.__workbenchFailAfter = params.get("workbench") === "fail-after";
sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "pet-workbench"}));
`;

const html = `<!doctype html><html lang="en-US"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="stylesheet" href="/styles.css"><script src="/assets/assistant/ui-scale.js"></script></head><body><div id="app"></div><div id="app-status" class="visually-hidden" role="status" aria-live="polite" aria-atomic="true"></div><script src="/fixture.js"></script><script type="module" src="/app.js"></script></body></html>`;

// While deskChunkFailures > 0 the server refuses the lazy desk module, so the
// test can prove a failed chunk shows a retry card instead of a blank tab.
let deskChunkFailures = 0;
let deskChunkRequests = 0;
const server = createServer(async (request, response) => {
  const name = new URL(request.url, "http://localhost").pathname;
  try {
    if (name === "/pet_desk.js") {
      deskChunkRequests++;
      if (deskChunkFailures > 0) {
        deskChunkFailures--;
        response.writeHead(503).end();
        return;
      }
    }
    response.setHeader("Content-Security-Policy", csp);
    if (name.startsWith("/qa-font/") && process.env.AHA_PET_PROGRESS_FONT_DIR) {
      const file = name.slice("/qa-font/".length);
      if (!/^(?:400\.css|700\.css|files\/[a-z0-9.-]+\.(?:woff|woff2))$/.test(file)) {
        response.writeHead(404).end();
        return;
      }
      response.setHeader("Content-Type", file.endsWith(".css") ? "text/css" : file.endsWith(".woff2") ? "font/woff2" : "font/woff");
      response.end(await readFile(resolve(process.env.AHA_PET_PROGRESS_FONT_DIR, file)));
    } else if (name === "/" || name === "/index.html") {
      response.setHeader("Content-Type", "text/html");
      response.end(html);
    } else if (name === "/fixture.js") {
      response.setHeader("Content-Type", "text/javascript");
      response.end(bootstrap);
    } else if (name === "/favicon.ico") {
      response.writeHead(204).end();
    } else if (name.startsWith("/assets/")) {
      response.setHeader("Content-Type", name.endsWith(".js") ? "text/javascript" : name.endsWith(".svg") ? "image/svg+xml" : "image/png");
      response.end(await readFile(resolve(root, "web/build", name.replace(/^\//, ""))));
    } else {
      if (!/^\/[a-z0-9_]+\.(?:js|css)$/.test(name)) { response.writeHead(404).end(); return; }
      response.setHeader("Content-Type", name.endsWith(".css") ? "text/css" : "text/javascript");
      response.end(await readFile(resolve(root, "web/build", name.slice(1))));
    }
  } catch { response.writeHead(404).end(); }
});
await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
const url = `http://127.0.0.1:${server.address().port}`;

// Same scan as pet_i18n.browser.mjs: interface copy must be English; server
// content is marked data-i18n-ignore by the desk renderer.
const untranslated = page => page.evaluate(() => {
  const body = document.querySelector("dialog.pet-lifecycle-dialog[open]") || document.querySelector("#pet-workbench-body");
  // .pet-approval-row-main strong is the approval title (server text) in the
  // shared approval row, skipped the same way in pet_i18n.browser.mjs.
  const skip = "[data-i18n-ignore],.pet-watch-row strong,.pet-approval-row-main strong,pre,code,textarea,input";
  const out = [];
  const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
  while (walker.nextNode()) {
    const el = walker.currentNode.parentElement;
    if (!el || el.closest(skip)) continue;
    const text = (walker.currentNode.nodeValue || "").trim();
    if (text && /[一-鿿]/.test(text)) out.push(text);
  }
  for (const el of body.querySelectorAll("[title],[aria-label]")) {
    if (el.closest(skip)) continue;
    for (const name of ["title", "aria-label"]) {
      const value = el.getAttribute(name);
      if (value && /[一-鿿]/.test(value)) out.push(`${name}=${value}`);
    }
  }
  return out;
});

const openOverview = async (page, query = "") => {
  await page.goto(`${url}/${query}`, {waitUntil: "domcontentloaded"});
  await page.waitForSelector("#pet-workbench-body .pet-overview", {timeout: 20000});
};
const backToOverview = async page => {
  await page.click('[data-pet-workbench-tab="overview"]');
  await page.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 15000});
};
const closeDialog = async page => {
  await page.click("dialog.pet-approval-detail-dialog [data-pet-approval-detail-close]");
  await page.waitForSelector("dialog.pet-approval-detail-dialog", {state: "detached"});
};

async function checkOverviewSpace(browser) {
  const shots = process.env.AHA_PET_SPACE9_SCREENSHOT_DIR;
  const page = await browser.newPage({locale: shots ? "zh-CN" : "en-US", reducedMotion: "reduce"});
  const viewports = [[1920,1080],[1440,900],[1280,720],[1100,640]];
  const open = async (mode, extra = "") => {
    await openOverview(page, `?desk=${mode}&language=${shots ? "zh-CN" : "en-US"}${extra}`);
    await page.locator(".pet-progress-desk").waitFor();
    await page.evaluate(() => document.fonts.ready);
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(resolve)));
  };
  const metrics = () => page.evaluate(() => {
    const select = selector => document.querySelector(selector);
    const rect = node => node?.getBoundingClientRect();
    const complete = (row, list) => row.top >= list.top - 1 && row.bottom <= list.bottom + 1;
    const approvals = select(".pet-progress-approvals .pet-desk-scroll");
    const table = select(".pet-progress-table");
    const tasks = select(".pet-progress-list");
    const footer = select(".pet-progress-footer");
    const tableRight = rect(table).right - parseFloat(getComputedStyle(table).paddingRight) - table.clientLeft;
    const ignored = select("#pet-overview-ignored");
    const ignoredRow = ignored.querySelector(".pet-watch-row");
    const watchPadding = ignoredRow ? parseFloat(getComputedStyle(ignoredRow).paddingRight) : 0;
    const cornerButton = select(footer.open ? ".pet-progress-collapse" : ".pet-progress-expand");
    const avatar = rect(select(".assistant-pet:not([hidden], .character-loading)"));
    const button = rect(cornerButton);
    const documentScroll = document.scrollingElement;
    const workspace = select(".workspace");
    const body = select(".pet-workbench-body");
    return {
      scroll: Math.max(documentScroll.scrollHeight-documentScroll.clientHeight, workspace.scrollHeight-workspace.clientHeight, body.scrollHeight-body.clientHeight),
      horizontal: workspace.scrollWidth-workspace.clientWidth,
      approvals: approvals ? [...approvals.children].filter(el => complete(rect(el), rect(approvals))).length : 0,
      approvalGeometry: approvals ? [rect(approvals).height, approvals.parentElement.style.getPropertyValue("--pet-approval-room"), rect(tasks).height, rect(tasks.firstElementChild).height,[...approvals.children].map(el=>[rect(el).height,rect(el).top-rect(approvals).top])] : null,
      approvalCap: !approvals || rect(approvals.parentElement).height <= rect(select(".pet-progress-desk")).height/3 + 1,
      firstTask: !tasks.firstElementChild.matches(".pet-progress-task") || complete(rect(tasks.firstElementChild), rect(tasks)),
      alignButton: Math.abs(tableRight - button.right),
      alignCard: footer.open ? Math.abs(tableRight - rect(select("#pet-desk-insights")).right) : null,
      alignWatch: footer.open ? null : Math.abs(rect(table).right - rect(ignored).right),
      watchPadding,
      avatar: Boolean(avatar?.width),
      buttonClear: !avatar?.width || button.right <= avatar.left || button.bottom <= avatar.top || button.top >= avatar.bottom,
      watchHidden: getComputedStyle(select(".pet-desk-follows")).display === "none",
      footerLabels: select("#pet-progress-toggle").innerText,
      cardTopDiff: Math.abs(rect(select("#pet-desk-pet")).top - rect(select("#pet-desk-insights")).top),
      cardHeightDiff: rect(select("#pet-desk-pet")).height - rect(select("#pet-desk-insights")).height,
      cardAlign: getComputedStyle(select("#pet-desk-insights")).alignSelf,
    };
  });
  const modeName = tasks => tasks === 0 ? "footerNoApprovals" : tasks === 2 ? "footerFewTasks" : "footerManyTasks";
  for (const [width,height] of viewports) {
    await page.setViewportSize({width,height});
    for (const tasks of [0,2,15]) {
      await open(modeName(tasks));
      const label = `${width}×${height}, ${tasks || 2} tasks and ${tasks ? 9 : 0} approvals`;
      const m = await metrics();
      assert.ok(m.scroll <= 1 && m.horizontal <= 1 && m.firstTask && m.approvalCap, label+" "+JSON.stringify(m));
      if (!tasks) {
        assert.equal(await page.locator(".pet-progress-approvals").count(),0);
        assert.doesNotMatch(await page.locator(".pet-desk-status-counts").innerText(), /to approve|条要你批/);
      } else {
        const minimum = tasks === 2 ? (width === 1100 ? 3 : 5) : (width === 1100 ? 2 : 3);
        assert.ok(m.approvals >= minimum && m.approvals <= 5, label+" "+JSON.stringify(m));
        assert.equal(await page.locator(".pet-progress-approvals h3 small").innerText(), "9");
        const approvalCount = page.locator(".pet-desk-status-counts").getByText(/9 to approve|9 条要你批/);
        await approvalCount.waitFor();
        const list = page.locator(".pet-progress-approvals .pet-desk-scroll");
        await list.focus();
        await page.keyboard.press("End");
        await page.waitForFunction(() => document.querySelector(".pet-progress-approvals .pet-desk-scroll").scrollTop > 0);
      }
      await page.locator("#pet-progress-toggle").focus();
      await page.keyboard.press("Enter");
      const week = page.locator("#pet-desk-insights");
      await week.locator(".pet-week-grid").waitFor();
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      const expanded = await metrics();
      assert.ok(expanded.firstTask && expanded.watchHidden && expanded.scroll <= 1, label+" expanded "+JSON.stringify(expanded));
      assert.match(expanded.footerLabels.trim(), /^(Collapse|收起)$/);
      assert.ok(expanded.cardTopDiff <= 1 && expanded.cardAlign === "start" && (height < 900 || expanded.cardHeightDiff > 5), label+" shorter week card "+JSON.stringify(expanded));
      assert.equal(await page.locator("#pet-desk-pet .pet-ledger-entry").count(),15);
    }
  }

  await page.setViewportSize({width:1100,height:640});
  await open("footerApprovalOnly");
  await page.locator(".pet-progress-approvals").evaluate(el => el.style.setProperty("--pet-approval-row-height","56px"));
  assert.ok((await metrics()).approvalCap, "taller approval rows with no competing tasks still use at most one third");

  await page.setViewportSize({width:2552,height:1227});
  await open("footerFewTasks", "&phase7=overview9");
  await page.locator(".assistant-pet:not([hidden], .character-loading)").waitFor();
  const withAvatar = await metrics();
  assert.ok(withAvatar.buttonClear && withAvatar.avatar && withAvatar.alignButton > 40 && withAvatar.watchPadding > 40);
  // Change the real setting in the same document. Layout must follow the
  // avatar element's visibility as soon as the save response is applied.
  await page.evaluate(() => { window.__layoutOwnerDocument = true; });
  await page.locator('[data-pet-workbench-tab="settings"]').click();
  await page.locator('[data-pet-character="none"]').click();
  await page.locator("#pet-settings-save").click();
  await page.waitForFunction(() => window.__settingsWrites.some(item => item.character === "none"));
  await backToOverview(page);
  await page.locator(".assistant-pet").waitFor({state:"hidden"});
  assert.equal(await page.evaluate(() => window.__layoutOwnerDocument),true);
  const withoutAvatar = await metrics();
  assert.ok(!withoutAvatar.avatar && withoutAvatar.alignButton <= 2 && withoutAvatar.alignWatch <= 2 && withoutAvatar.watchPadding < 20, JSON.stringify(withoutAvatar));
  if (shots) {
    await mkdir(shots,{recursive:true});
    await page.screenshot({path:resolve(shots,"overview-2552x1227-collapsed.png"),animations:"disabled"});
  }
  await page.locator("#pet-progress-toggle").click();
  await page.locator("#pet-desk-insights .pet-week-grid").waitFor();
  const openWithoutAvatar = await metrics();
  assert.ok(openWithoutAvatar.alignButton <= 2 && openWithoutAvatar.alignCard <= 2, JSON.stringify(openWithoutAvatar));
  if (shots) {
    await page.screenshot({path:resolve(shots,"overview-2552x1227-expanded.png"),animations:"disabled"});
    await page.setViewportSize({width:1920,height:1080});
    await open("footerManyTasks", "&phase7=overview9&character=none");
    await page.screenshot({path:resolve(shots,"overview-1920x1080-15-tasks.png"),animations:"disabled"});
    await page.setViewportSize({width:3440,height:1440});
    await open("footerFewTasks", "&phase7=overview9&character=none");
    await page.screenshot({path:resolve(shots,"pet-workbench-3440x1440.png"),animations:"disabled"});
  }
  await page.close();
  console.log("pet overview spacing browser checks passed");
}

// Step eight: watch panels, canonical actions and a last-7-days records pane.
async function checkWatchLists(browser) {
  const shots = process.env.AHA_PET_WATCH_SCREENSHOT_DIR;
  if (shots) await mkdir(shots, {recursive:true});
  const page = await browser.newPage({viewport:{width:1920,height:1080},locale:shots ? "zh-CN" : "en-US", reducedMotion:"reduce"});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  const open = (mode, hash = "") => openOverview(page, `?watch8=${mode}&language=${shots ? "zh-CN" : "en-US"}${hash}`);
  const geom = () => page.evaluate(() => {
    const doc = document.scrollingElement, work = document.querySelector(".workspace");
    const list = document.querySelector(".pet-progress-list");
    const task = list.firstElementChild;
    const scale = Number(document.documentElement.style.getPropertyValue("--ui-scale")) || 1;
    const bounds = node => node.getBoundingClientRect();
    const groups = [...document.querySelectorAll(".pet-desk-follows > section")].map(section => {
      const body = section.querySelector(".pet-follow-body");
      const r = bounds(section);
      return {title:section.querySelector("h3").innerText, count:body.querySelectorAll("article").length,
        x:r.x/scale, y:r.y/scale, width:r.width/scale, height:r.height/scale,
        visible:r.height>0 && r.top>=0 && r.bottom<=innerHeight+1 && body.clientHeight>0,
        scroll:body.scrollHeight-body.clientHeight};
    });
    return {
      pageOverflow:[doc.scrollHeight-doc.clientHeight, doc.scrollWidth-doc.clientWidth,
        work.scrollHeight-work.clientHeight, work.scrollWidth-work.clientWidth],
      complete:bounds(task).top>=bounds(list).top-1 && bounds(task).bottom<=bounds(list).bottom+1,
      groups, scale, visibleTaskCount:list.querySelectorAll(".pet-progress-task").length,
      mainHeight:bounds(list).height/scale,
    };
  });
  const titles = shots ? ["关注","非关注","忽略"] : ["Following","Not following","Ignored"];
  const verify = async (width, height, mode, count) => {
    const label = `${width}×${height} ${mode}`;
    const m = await geom();
    assert.ok(m.pageOverflow.every(x => x <= 1), label + " document/workspace " + m.pageOverflow);
    assert.ok(m.complete, label + " first progress task must fit");
    assert.deepEqual(m.groups.map(group => group.count), [count,count,count], label);
    assert.deepEqual(m.groups.map(group => group.title),
      titles.map(title => shots ? title + "（" + count + "）" : title + " (" + count + ")"), label);
    assert.ok(m.groups.every(group => group.visible && group.y === m.groups[0].y &&
      Math.abs(group.width - m.groups[0].width) <= 1), label + " three equal-width, visible headings");
    if (count === 30) assert.ok(m.groups.every(group => group.scroll > 0), label + " three independent scrollers");
    if (mode === "busy") assert.equal(m.visibleTaskCount, 15);
    return m;
  };
  if (!shots) {
    for (const [width,height] of [[1920,1080],[1440,900],[1280,720],[1100,640]]) {
      await page.setViewportSize({width,height});
      let smallHeight = 0;
      for (const [mode,count] of [["empty",0],["one",1],["many",30],["busy",30]]) {
        await open(mode);
        const m = await verify(width,height,mode,count);
        if (mode === "one") {
          smallHeight = m.groups[0].height;
          assert.ok(m.groups.every(group => group.scroll <= 1), "one row per group fits without scrolling");
        }
        if (mode === "many") assert.ok(smallHeight < m.groups[0].height, `${width}×${height}: short lists shrink with their content (${smallHeight} vs ${m.groups[0].height})`);
      }
    }
    let normalized;
    for (const [width,height,scale] of [[1920,1080,1],[2560,1440,4/3],[3840,2160,2]]) {
      await page.setViewportSize({width,height});
      await open("busy");
      const m = await verify(width,height,"busy",30);
      assert.ok(Math.abs(m.scale-scale)<.001);
      const sizes = [m.mainHeight, ...m.groups.flatMap(group => [group.x,group.y,group.width,group.height])];
      normalized ??= sizes;
      assert.ok(sizes.every((size,i) => Math.abs(size-normalized[i])<=4), "scaled geometry " + sizes + " vs " + normalized);
    }
    await page.setViewportSize({width:390,height:844});
    await open("busy");
    const narrow = await geom();
    assert.ok(narrow.pageOverflow[0]>0 || narrow.pageOverflow[2]>0);
    assert.ok(narrow.pageOverflow[1]<=1 && narrow.pageOverflow[3]<=1);
    assert.ok(narrow.groups.every((group,i) => i===0 || group.y>narrow.groups[i-1].y));

    await page.setViewportSize({width:1920,height:1080});
    await open("sample");
    const row = (section,id) => page.locator(section).locator("article, .pet-progress-task").filter({has:page.locator(`[data-pet-task-lifecycle="${id}"]`)});
    const actions = (section,id) => row(section,id).locator("[data-pet-watch-task]");
    const click = async button => {
      await button.evaluate(el => el.focus({preventScroll:true}));
      await page.keyboard.press("Enter");
    };
    assert.deepEqual(await actions("#pet-overview-ignored","t-fi0").allInnerTexts(), ["Follow","Stop ignoring"]);
    const groups = ["#pet-overview-follows", "#pet-overview-unfollowed", "#pet-overview-ignored"];
    const groupTitles = () => page.locator(".pet-desk-follows h3").allInnerTexts();
    assert.deepEqual(await groupTitles(), ["Following (4)", "Not following (7)", "Ignored (3)"]);
    for (const [section, id, controls] of [
      [groups[0], "t-276", ["Unfollow","Ignore"]],
      [groups[1], "t-813", ["Follow","Ignore"]],
    ]) {
      assert.deepEqual(await actions(section,id).allInnerTexts(), controls);
      assert.equal(await row(".pet-progress-list",id).count(), 1);
    }
    assert.equal(await page.locator(".pet-progress-list [data-pet-watch-task]").count(), 0);
    assert.match(await row(groups[2],"t-fi0").innerText(), /Ignored at/);
    const list = page.locator(".pet-progress-list");
    const scrollTop = await list.evaluate(el => { el.scrollTop = 10; return el.scrollTop; });
    assert.ok(scrollTop > 0, "the progress list was scrolled before the watch action");
    // Start a GET with an old snapshot before the mutation. The action must
    // move the task between groups immediately and survive that response.
    await page.evaluate(() => {
      window.__holdWatchReads = true;
      window.__emit("task_status_changed");
    });
    await page.waitForFunction(() => window.__watchReadWaiters.length > 0);
    await click(actions(groups[1],"t-813").first());
    await row(groups[0],"t-813").getByText("Unfollow", {exact: true}).waitFor();
    assert.equal(await row(groups[1],"t-813").count(), 0);
    assert.equal(await row(".pet-progress-list","t-813").count(), 1);
    assert.deepEqual(await groupTitles(), ["Following (5)", "Not following (6)", "Ignored (3)"]);
    assert.equal(await page.locator(':focus[data-pet-task-lifecycle="t-813"]').count(), 1);
    assert.equal(await list.evaluate(el => el.scrollTop), scrollTop);
    await page.evaluate(() => window.__watchReadWaiters.shift()());
    await page.waitForFunction(() => window.__watchReadWaiters.length > 0);
    assert.deepEqual(await actions(groups[0],"t-813").allInnerTexts(), ["Unfollow","Ignore"]);
    assert.equal(await list.evaluate(el => el.scrollTop), scrollTop);
    await page.evaluate(() => {
      window.__holdWatchReads = false;
      window.__watchReadWaiters.shift()();
    });
    await actions(groups[0],"t-813").first().click();
    await row(groups[1],"t-813").waitFor();
    assert.equal(await row(".pet-progress-list","t-813").count(), 1);
    assert.deepEqual(await groupTitles(), ["Following (4)", "Not following (7)", "Ignored (3)"]);
    await actions(groups[1],"t-813").last().click();
    await row(groups[2],"t-813").waitFor();
    assert.deepEqual(await groupTitles(), ["Following (4)", "Not following (6)", "Ignored (4)"]);
    assert.equal(await row(".pet-progress-list","t-813").count(), 0);
    assert.deepEqual(await actions("#pet-overview-ignored","t-813").allInnerTexts(), ["Follow","Stop ignoring"]);
    await actions("#pet-overview-ignored","t-813").last().click();
    await row("#pet-overview-unfollowed","t-813").waitFor();
    await actions("#pet-overview-ignored","t-fi0").first().click();
    await row("#pet-overview-follows","t-fi0").waitFor();
    assert.doesNotMatch(await page.locator(".pet-progress-desk").innerText(), /\b(?:Restore|Resume)\b/);
    assert.deepEqual(await untranslated(page), []);

    await page.goto(`${url}/?watch8=sample&language=en-US#pet-workbench?tab=records&group=tasks`);
    const recent = page.locator("#pet-record-tasks");
    await recent.locator("table").waitFor();
    assert.equal(await recent.locator("h3").innerText(), "Recent activity");
    assert.equal(await recent.locator(".pet-follow-list").count(), 0);
    assert.equal(await page.locator('[data-pet-record-count="tasks"]').innerText(), String(watch8Named.length));
    assert.equal(await recent.locator("thead th[scope=col]").count(), 5);
    const recentRow = recent.locator("tbody tr").filter({has:page.locator('[data-pet-task-lifecycle="t-fi1"]')});
    assert.equal(await recentRow.locator("th[scope=row]").evaluate(el => getComputedStyle(el).textTransform), "none");
    await page.evaluate(() => { window.__holdWatchReads = true; });
    await click(recentRow.locator('[data-pet-watch-ignore="false"]'));
    await recentRow.getByText("Not following",{exact:true}).waitFor();
    assert.deepEqual(await recentRow.locator("[data-pet-watch-task]").allInnerTexts(), ["Follow","Ignore"]);
    assert.equal(await recentRow.locator(':focus[data-pet-task-lifecycle="t-fi1"]').count(), 1);
    assert.equal(await recent.locator(".pet-record-scroll").getAttribute("tabindex"), "0");
    assert.deepEqual(await untranslated(page), []);
    await page.evaluate(() => {
      window.__holdWatchReads = false;
      window.__watchReadWaiters.splice(0).forEach(resolve => resolve());
    });
    // Reserve enough clearance for the default pet at the bottom right.
    await open("many");
    const ignored = page.locator("#pet-overview-ignored .pet-follow-body");
    await ignored.focus();
    await page.keyboard.press("End");
    await page.waitForFunction(() => document.querySelector("#pet-overview-ignored .pet-follow-body").scrollTop > 100);
    const lastButton = ignored.locator("[data-pet-watch-ignore]").last();
    await lastButton.click({trial:true});
  } else {
    for (const [width,height,mode,name] of [
      [1920,1080,"sample","overview-1920x1080"],[1920,1080,"many","overview-30-each-1920x1080"],
      [1100,640,"sample","overview-1100x640"],
    ]) {
      await page.setViewportSize({width,height});
      await open(mode);
      if (mode === "many") await verify(width,height,mode,30);
      else assert.ok((await geom()).complete, name + " first progress task must fit");
      await page.evaluate(() => document.fonts.ready);
      await page.screenshot({path:resolve(shots,name+".png"),animations:"disabled"});
    }
    await page.setViewportSize({width:1920,height:1080});
    await page.goto(`${url}/?watch8=sample&language=zh-CN#pet-workbench?tab=records&group=tasks`);
    await page.locator("#pet-record-tasks .pet-recent-table").waitFor();
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({path:resolve(shots,"records-recent-1920x1080.png"),animations:"disabled"});
  }
  assert.deepEqual(errors, []);
  await page.close();
  console.log("pet watch browser checks passed");
}

const assertLedgerInline = async row => {
  const detail = row.locator(".pet-ledger-detail");
  assert.equal(await detail.locator("code").innerText(),"record_fault");
  assert.equal(await detail.locator("strong").innerText(),"logs");
  assert.equal(await detail.locator("em").innerText(),"notes");
  assert.equal(await detail.locator("a").getAttribute("href"),"https://example.com");
  assert.equal(await detail.locator('script,img,[href^="javascript:"]').count(),0);
  assert.equal(await detail.getAttribute("data-i18n-ignore"),"");
};

// task-1083: the records nav ends with a link that opens the control-plane pet
// workspace in the Workspace Viewer (new tab), once the viewer probe succeeds.
async function checkPetWorkspaceEntry(browser) {
  const context = await browser.newContext({viewport:{width:1440,height:900},reducedMotion:"reduce"});
  const page = await context.newPage();
  page.setDefaultTimeout(9000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  const link = page.locator("#pet-record-toc-nav a.pet-record-workspace");
  for (const [language, label] of [["en-US","Browse pet workspace"],["zh-CN","浏览宠物工作区"]]) {
    await page.goto(`${url}/?phase7=records9&language=${language}#pet-workbench?tab=records&group=judgment`);
    await page.locator("#pet-record-toc-nav a.pet-record-workspace[href]").waitFor();
    assert.equal(await link.getAttribute("href"), "/workspace-viewer?workspace=workspace_pet");
    assert.equal(await link.getAttribute("target"), "_blank");
    assert.equal(await link.getAttribute("rel"), "noopener");
    assert.equal(await link.getAttribute("aria-disabled"), null);
    assert.equal((await link.innerText()).trim(), label);
    assert.equal(await link.getAttribute("aria-label"), label);
    assert.equal(await link.getAttribute("title"), label);
    // The link sits after the six groups, outside their arrow-key loop.
    assert.equal(await page.locator("#pet-record-toc-nav > *").last().evaluate(el => el.classList.contains("pet-record-workspace")), true);
    assert.equal(await page.locator("#pet-record-toc-nav [data-pet-record-group]").count(), 6);
  }
  const [popup] = await Promise.all([context.waitForEvent("page"), link.click()]);
  const opened = new URL(popup.url());
  assert.equal(opened.pathname + opened.search, "/workspace-viewer?workspace=workspace_pet");
  await popup.close();
  // Switching groups repaints the nav without a full render; the new link is
  // probed and enabled again.
  await page.locator('[data-pet-record-group="worklog"]').click();
  await page.locator("#pet-record-worklog").waitFor();
  await page.locator("#pet-record-toc-nav a.pet-record-workspace[href]").waitFor();
  // A viewer that cannot open the workspace leaves the link disabled and says why.
  await page.goto(`${url}/?phase7=records9&language=en-US&petws=fail#pet-workbench?tab=records&group=judgment`);
  await link.locator("[data-workspace-entry-reason]:not([hidden])").waitFor();
  assert.equal(await link.getAttribute("href"), null);
  assert.equal(await link.getAttribute("aria-disabled"), "true");
  assert.match(await link.getAttribute("aria-label"), /^Browse pet workspace — \S/);
  assert.equal(await link.evaluate(el => getComputedStyle(el).cursor), "not-allowed");
  assert.deepEqual(errors, [], `page errors: ${errors.join(" | ")}`);
  await context.close();
  console.log("pet workspace entry browser checks passed");
}

// Step nine: direct entry to each record group, document rendering and the
// records/overview agreement on the pending approval clock.
async function checkRecordsNine(browser) {
  const shots = process.env.AHA_PET_RECORDS9_SCREENSHOT_DIR;
  const page = await browser.newPage({viewport:{width:1920,height:1080},locale:shots?"zh-CN":"en-US",reducedMotion:"reduce"});
  page.setDefaultTimeout(9000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  const groups = ["tasks","approvals","corrections","judgment","promises","worklog"];
  const open = async (group, extra = "") => {
    const hash = group === "settings" ? "#pet-workbench?tab=settings" : group === "overview" ? "" : "#pet-workbench?tab=records&group=" + group;
    await page.goto(url + "/?phase7=records9&entry=" + group + "&language=" + (shots?"zh-CN":"en-US") + extra + hash);
    const panel = page.locator(group === "settings" ? "#pet-settings-sweep" : group === "overview" ? ".pet-progress-desk" : "#pet-record-" + group);
    await panel.waitFor();
    return panel;
  };
  const totals = () => page.waitForFunction(() =>
    document.querySelector('[data-pet-record-count="corrections"]')?.textContent === "3");
  const reads = () => page.evaluate(() => window.__recordsReads ?? 0);
  if (shots) {
    await mkdir(shots,{recursive:true});
    for (const [group,selector] of [
      ["approvals",".pet-record-approval-table"], ["promises",".pet-record-ledger-counts"],
      ["worklog",".pet-document-markdown h2"], ["tasks",".pet-recent-table"], ["settings","#pet-settings-sweep h1"],
    ]) {
      const panel = await open(group);
      const content = group === "settings" ? page.locator(selector) : panel.locator(selector);
      await content.first().waitFor();
      if (group !== "settings") await totals();
      if (group === "worklog") await panel.locator("[data-pet-doc-edit]").waitFor();
      await page.evaluate(() => document.fonts.ready);
      if (group === "promises") await panel.locator(".pet-record-ledger-toggle:visible").first().waitFor();
      await page.screenshot({path:resolve(shots,group+"-1920x1080.png"),animations:"disabled"});
    }
  } else {
    for (const group of groups) {
      await open(group);
      await totals();
      assert.equal(await reads(),1,group);
      assert.deepEqual(await untranslated(page),[],group);
    }
    const overview = await open("overview");
    const approvalID = "records9-pending-0";
    const need = overview.locator('[data-pet-approval-open="' + approvalID + '"] small');
    await need.waitFor();
    const minutes = value => {
      const hour = value.match(/(\d+) h\b/);
      const minute = value.match(/(\d+) min\b/);
      assert.ok(hour && minute,value);
      return 60*Number(hour[1])+Number(minute[1]);
    };
    const overviewWait = minutes(await need.innerText());
    assert.ok(overviewWait>=220);
    assert.equal(await reads(),0,"overview has no records request");

    const approvals = await open("approvals");
    const rows = approvals.locator("tbody tr");
    assert.equal(await rows.count(),30);
    const pending = rows.filter({has:page.locator('[data-pet-approval-open="' + approvalID + '"]')});
    const pendingWait = minutes(await pending.locator("td").nth(4).innerText());
    assert.ok(Math.abs(overviewWait-pendingWait)<=1);
    assert.equal(await rows.filter({has:page.locator('[data-pet-approval-open="phase7-1"]')}).locator("td").nth(4).innerText(),"20 min");
    await approvals.locator('[data-pet-load-more="approval"]').click();
    await page.waitForFunction(() => document.querySelectorAll(".pet-record-approval-table tbody tr").length === 60);
    assert.deepEqual(await page.evaluate(() => window.__workbenchQueries),[30,60]);
    assert.equal(await reads(),1,"paging reuses the counts");
    await approvals.locator('[data-pet-approval-filters-open]').click();
    const filters = page.locator("dialog.pet-approval-filter-dialog");
    await filters.locator('[data-pet-approval-status-filter="pending"]').click();
    await filters.locator("[data-pet-approval-filters-close]").click();
    assert.equal(await rows.count(),9);
    await pending.locator("th button").press("Enter");
    const approvalDetail = page.locator("dialog.pet-approval-detail-dialog[open]");
    await approvalDetail.waitFor();
    await page.keyboard.press("Escape");
    await approvalDetail.waitFor({state:"detached"});

    for (const hash of ["#pet/records/knowledge", "#pet-workbench?tab=records&group=knowledge"]) {
      await page.goto(new URL(hash, page.url()).href);
      await page.locator('#pet-record-tasks').waitFor();
      assert.equal(new URL(page.url()).hash, "#pet-workbench?tab=records&group=tasks");
      assert.equal(await page.locator('[data-pet-record-group="knowledge"]').count(), 0);
    }

    await open("approvals","&records=fail");
    await page.waitForFunction(() => window.__recordsReads === 1);
    assert.equal(await page.locator('[data-pet-record-count="corrections"]').innerText(),"—");
    assert.equal(await rows.count(),30);
    await page.locator('[data-pet-record-group="corrections"]').click();
    await page.getByText("Corrections are not available right now.").waitFor();
    assert.equal(await reads(),1,"failure is reused when switching groups");

    const promises = await open("promises","&security=1");
    const loops = promises.locator(".pet-record-document").filter({has:page.getByRole("heading",{name:"loops.md",exact:true})});
    await loops.locator(".pet-record-ledger-counts").waitFor();
    assert.match(await loops.locator(".pet-record-ledger-counts").innerText(),/Open 2 · Blocked 1 · Waiting 1/);
    assert.deepEqual(await loops.locator("h5").allInnerTexts(),["未闭环","工作","之后再看"]);
    const agenda = promises.locator(".pet-record-document").filter({has:page.getByRole("heading",{name:"agenda.md",exact:true})});
    assert.match(await agenda.locator(".pet-record-ledger-counts").innerText(),/In progress 1 · Next 1/);
    const doing = agenda.locator('.pet-ledger-entry').filter({has:page.locator('[data-ledger-state="doing"]')});
    assert.equal(await doing.locator('[data-ledger-state="doing"]').innerText(),"In progress");
    await assertLedgerInline(doing);
    assert.match(await loops.locator(".pet-record-ledger-prose").first().innerText(),/格式提示：状态 \| 事项/);
    assert.match(await loops.locator(".pet-record-ledger-prose").last().innerText(),/现场回传后再排后续工作/);
    const long = loops.locator(".pet-ledger-entry").first();
    assert.deepEqual(await long.locator("[data-ledger-state], strong, time").allInnerTexts(),["Waiting","Win10 本地改造","2026-09-03"]);
    assert.doesNotMatch(await loops.locator(".pet-record-ledger").innerText(),/^- waiting \|/m);
    assert.equal(await loops.locator(".pet-record-ledger script").count(),0);
    const note = long.locator(".pet-ledger-detail"), toggle = long.locator("button");
    await toggle.waitFor();
    const noteSize = () => note.evaluate(el => [el.clientHeight,el.scrollHeight]);
    const [short,full] = await noteSize();
    assert.ok(short < full && short > 0);
    assert.match(await toggle.innerText(),/Expand details/);
    await toggle.press("Enter");
    assert.equal(await toggle.getAttribute("aria-expanded"),"true");
    assert.match(await toggle.innerText(),/Collapse details/);
    assert.ok((await noteSize())[0]>short);
    await toggle.press("Enter");
    assert.deepEqual(await noteSize(),[short,full]);
    assert.equal(await loops.locator(".pet-ledger-entry").nth(1).locator("button:visible").count(),0);
    await loops.locator("[data-pet-doc-edit]").click();
    const raw = loops.locator("textarea");
    assert.match(await raw.inputValue(), /^# 未闭环[\s\S]*- waiting \| 2026-09-03/);
    await raw.fill((await raw.inputValue())+"\n- open | Saved ledger item | Keep original text");
    await loops.locator("button.primary").click();
    await loops.getByText("Saved ledger item",{exact:true}).waitFor();
    assert.equal(await page.evaluate(() => window.__savedDocs.at(-1)),"loops.md");
    assert.deepEqual(await untranslated(page),[]);

    for (const group of ["worklog","judgment","settings"]) {
      const panel = await open(group,"&security=1");
      const document = group === "settings" ? panel : panel.locator(".pet-document-markdown");
      if (group === "worklog") {
        assert.equal(await document.locator("h1").count(),0);
        assert.equal(await panel.locator(".pet-record-document > header h4").innerText(),"2026-11-27");
      } else assert.equal(await document.locator("h1").innerText(),"2026-11-27");
      assert.match(await document.locator("h2").innerText(),/00:07 自由时间/);
      assert.match(await document.locator("li strong").innerText(),/task-813 进入运行中/);
      assert.equal(await document.locator("code").innerText(),"record_fault");
      assert.equal(await document.locator('script,img,a[href^="javascript:"],a[href^="data:"]').count(),0,group);
      assert.equal(await document.locator("a").getAttribute("href"),"https://example.com");
      assert.equal(await page.evaluate(() => Boolean(window.__recordScriptRan)),false);
      assert.equal(await document.getAttribute("data-i18n-ignore"),"");
      assert.ok(await document.locator("h2").evaluate(el => parseFloat(getComputedStyle(el).fontSize) <
        parseFloat(getComputedStyle(el.closest("section").querySelector("header h4, h3")).fontSize)),group);
      if (group !== "settings") {
        await panel.locator("[data-pet-doc-edit]").click();
        assert.equal(await panel.locator("textarea").inputValue(),records9Markup+records9Unsafe);
      }
    }

    const recent = await open("tasks");
    const recentRows = recent.locator("tbody tr");
    assert.equal(await recentRows.first().locator("[data-pet-watch-task]").count(),0);
    assert.equal(await recentRows.first().locator("[data-pet-overview-task]").count(),1);
    assert.equal(await recentRows.nth(1).locator("[data-pet-watch-task]:enabled").count(),2);
    assert.equal(await recentRows.nth(2).locator("[data-pet-watch-task]:enabled").count(),2);
    assert.equal(await recentRows.nth(3).locator("[data-pet-watch-task]:enabled").count(),2);
    const workspaceScale = () => page.evaluate(() => Number(document.documentElement.style.getPropertyValue("--ui-scale")) || 1);
    assert.ok((await recentRows.first().boundingBox()).height / await workspaceScale() < 41,"recent rows are compact");
    await recent.locator(".pet-record-scroll").focus();
    assert.equal(await recent.locator(".pet-record-scroll:focus").count(),1);
    await recentRows.first().locator("[data-pet-overview-task]").focus();
    assert.equal(await recentRows.first().locator("[data-pet-overview-task]:focus").count(),1);
  }
  assert.deepEqual(errors,[]);
  await page.close();
  console.log("pet records step nine browser checks passed");
}

async function checkWorklogLayout(browser) {
  const page = await browser.newPage({viewport:{width:1366,height:768}, locale:"en-US"});
  const worklog = page.locator("#pet-record-worklog");
  const outer = worklog.locator(".pet-record-scroll");
  const dates = worklog.locator(".pet-record-dates");
  const article = worklog.locator(".pet-record-document");
  const open = () => page.goto(url + "/?phase7=paging&language=en-US#pet-workbench?tab=records&group=worklog");
  await open();
  await worklog.waitFor();
  await page.addStyleTag({content:".pet-record-dates::-webkit-scrollbar { width: 17px; }"});
  assert.equal(await dates.evaluate(el => el.offsetWidth - el.clientWidth), 17, "classic scrollbar consumes 17px of layout");
  for (const pane of [dates, article]) {
    assert.ok(await pane.evaluate(el => el.scrollHeight > el.clientHeight), "long content needs to scroll");
    assert.equal(await pane.evaluate(el => getComputedStyle(el).overscrollBehaviorY), "contain");
  }
  const outerBox = await outer.boundingBox();
  const dateBox = await dates.boundingBox();
  const docBox = await article.boundingBox();
  assert.ok(dateBox.x + dateBox.width <= docBox.x && Math.abs(dateBox.y - docBox.y) <= 1, "panes sit side by side");
  assert.ok(Math.abs(dateBox.height - docBox.height) <= 1 &&
    Math.abs((dateBox.y + dateBox.height) - (outerBox.y + outerBox.height)) <= 1, "both panes reach the bottom of the card");
  assert.ok(await outer.evaluate(el => el.scrollHeight <= el.clientHeight + 1), "the outer region does not scroll");

  const scrollTop = pane => pane.evaluate(el => el.scrollTop);
  await article.hover();
  await page.mouse.wheel(0, 250);
  await page.waitForFunction(() => document.querySelector("#pet-record-worklog .pet-record-document").scrollTop > 0);
  assert.equal(await scrollTop(dates), 0, "scrolling the document keeps dates still");
  const documentTop = await scrollTop(article);
  await dates.hover();
  await page.mouse.wheel(0, 250);
  await page.waitForFunction(() => document.querySelector(".pet-record-dates").scrollTop > 0);
  assert.equal(await scrollTop(article), documentTop, "scrolling dates keeps the document still");
  await dates.evaluate(el => { el.scrollTop = el.scrollHeight; });
  await page.mouse.wheel(0, 500);
  assert.equal(await scrollTop(article), documentTop, "wheeling past the final date keeps the document still");
  assert.equal(await scrollTop(outer), 0, "wheeling past the final date keeps the outer region still");

  const dateButtons = dates.locator("[data-pet-record-date]");
  const assertDatesFit = async () => {
    const clipped = await dateButtons.evaluateAll(buttons => buttons.filter(button => {
      const range = window.document.createRange();
      range.selectNodeContents(button);
      const boxes = range.getClientRects();
      const bounds = button.getBoundingClientRect();
      return boxes.length !== 1 || boxes[0].left < bounds.left || boxes[0].right > bounds.right ||
        !/^\d{4}-\d{2}-\d{2}$/.test(button.textContent);
    }).map(button => button.textContent));
    assert.deepEqual(clipped, [], "every date fits on one line next to the classic scrollbar");
    assert.ok(await dates.evaluate(el => el.scrollWidth <= el.clientWidth + 1), "the dates pane has no horizontal overflow");
  };
  await assertDatesFit();
  await dateButtons.last().click();
  assert.equal(await dateButtons.last().getAttribute("aria-pressed"), "true");
  await assertDatesFit();
  await dates.locator('[data-pet-load-more="worklog"]').click();
  await page.waitForFunction(() => document.querySelectorAll("[data-pet-record-date]").length === 31);
  await assertDatesFit();
  assert.equal((await dates.boundingBox()).width, dateBox.width, "finishing pagination keeps the dates pane's width");

  await page.goto(url + "/?phase7=records9&language=en-US#pet-workbench?tab=records&group=worklog");
  await dates.waitFor();
  await page.addStyleTag({content:".pet-record-dates::-webkit-scrollbar { width: 17px; }"});
  assert.ok(await dates.evaluate(el => el.scrollHeight <= el.clientHeight), "a single date needs no scrolling");
  assert.equal((await dates.boundingBox()).width, dateBox.width, "the dates pane keeps its width without a visible scrollbar");
  await assertDatesFit();

  for (const [width,height] of [[1099,768],[1366,639],[390,844]]) {
    await page.setViewportSize({width,height});
    await open();
    await dates.waitFor();
    const layout = await worklog.evaluate(el => {
      const dates = el.querySelector(".pet-record-dates");
      const body = el.querySelector(".pet-record-document");
      const picker = getComputedStyle(dates.firstElementChild);
      return {
        stacked: body.getBoundingClientRect().top >= dates.getBoundingClientRect().bottom,
        wraps: picker.flexDirection === "row" && picker.flexWrap === "wrap",
        natural: [dates,body].every(pane => getComputedStyle(pane).overflowY === "visible"),
      };
    });
    assert.deepEqual(layout, {stacked:true,wraps:true,natural:true}, `${width}x${height} worklog flows down the page`);
  }
  await page.close();
  console.log("pet worklog layout checks passed");
}

async function checkOverviewTen(browser) {
  const page = await browser.newPage({viewport:{width:1440,height:900}});
  const badge = page.locator('.sidebar [data-view="pet-workbench"] .task-tool-badge');
  const status = page.locator(".pet-desk-status-counts");
  const approvals = page.locator("#pet-progress-approvals-title");
  const attachedHint = approvals.locator("[data-pet-progress-attached]");
  for (const language of ["zh-CN","en-US"]) {
    const chinese = language === "zh-CN";
    for (const [mode, independent, attached] of [["mixed",2,1],["standalone",2,0],["empty",0,0],["attached",0,1]]) {
      await openOverview(page, `?overview10=${mode}&language=${language}`);
      const total = independent + attached;
      if (mode === "mixed") {
        // The desk arrives while pending-count is still in flight. They must
        // start and update together even though inspection reports 99.
        assert.equal(await badge.count(),0);
        assert.doesNotMatch(await status.innerText(), /to approve|条要你批/);
        await page.evaluate(() => window.__releaseApprovalCount());
      }
      if (total) {
        await status.getByText(chinese ? `${total} 条要你批` : `${total} to approve`,{exact:true}).waitFor();
        assert.equal(await badge.innerText(),String(total));
        assert.equal(await approvals.locator("small").first().innerText(),String(independent));
        assert.equal(await page.locator(".pet-progress-approvals li").count(),independent);
      } else {
        assert.equal(await badge.count(),0);
        assert.equal(await approvals.count(),0);
        assert.doesNotMatch(await status.innerText(), /to approve|条要你批/);
      }
      if (attached) {
        assert.equal(await attachedHint.count(),1);
        assert.match(await attachedHint.innerText(),chinese ? /另 1 条在下面的任务里/ : /1 more in the tasks below/);
        assert.equal(await page.locator('.pet-progress-task [data-pet-approval-open="attached-10"]').count(),1);
      } else assert.equal(await attachedHint.count(),0);
    }
    await page.goto(url + `/?phase7=unlimited&character=none&language=${language}#pet-workbench?tab=settings`);
    const brainStatus = page.locator("#pet-brain-status");
    await brainStatus.waitFor();
    await page.waitForFunction(chinese => {
      const text = document.querySelector("#pet-brain-status")?.textContent ?? "";
      return text.startsWith(chinese ? "上次：" : "Last:");
    },chinese);
    const brainText = await brainStatus.innerText();
    assert.match(brainText, chinese ? /本小时 7 次（不限）/ : /This hour: 7 \(unlimited\)/);
    assert.doesNotMatch(brainText, /7\/0|尚未运行|Not run yet/i);
  }
  await page.goto(url + "/?phase7=never-run&character=none&language=zh-CN#pet-workbench?tab=settings");
  const neverRun = page.locator("#pet-brain-status").getByText(/^上次：尚未运行 ·/);
  await neverRun.waitFor();
  await page.close();
  console.log("pet overview step ten browser checks passed");
}

async function checkChannelMentions(browser) {
  const page = await browser.newPage({viewport:{width:1440,height:900}});
  const dialog = page.locator("dialog.pet-approval-detail-dialog");
  for (const language of ["zh-CN","en-US"]) {
    await openOverview(page, `?mention19=1&language=${language}`);
    const zh = language === "zh-CN";
    for (const area of ["standalone","task"]) {
      for (const kind of ["named","legacy","none","old-empty"]) {
        const row = page.locator(`[data-pet-desk-approval="${area}-${kind}"]`);
        assert.equal(await row.count(),1);
        const check = async host => {
          const preview = host.locator(".pet-approval-mentions");
          assert.equal(await preview.count(),1, area+"/"+kind+" "+language);
          const text = await preview.innerText();
          if (kind === "named") {
            assert.ok(text.startsWith(zh ? "会 @：" : "Will mention:"));
            assert.match(text,/王小二/);
            assert.match(text,/<img src=x onerror=alert\(1\)>/);
            assert.match(await preview.locator("[data-i18n-ignore]").innerText(),/王小二/);
            assert.equal(await preview.locator("img").count(),0);
          } else if (kind === "legacy") {
            assert.equal(text,zh ? "会 @ 2 人" : "People mentioned: 2");
          } else {
            assert.equal(text,zh ? "不会 @ 任何人，只发到群里" : "No one will be mentioned. The message only goes to the group.");
            assert.equal(await preview.evaluate(el=>el.classList.contains("warning")),true);
          }
        };
        await check(row);
        await row.locator("button[data-pet-approval-open]").first().press("Enter");
        await dialog.locator(".pet-approval-card").waitFor();
        await check(dialog);
        await closeDialog(page);
      }
    }
  }
  await page.close();
  console.log("pet channel mention browser checks passed");
}

async function checkOverviewEleven(browser) {
  const page = await browser.newPage({viewport:{width:1440,height:900},timezoneId:"UTC"});
  const footer = page.locator("#pet-progress-footer");
  const conclusion = footer.locator(".pet-progress-summary-text").first();
  const tokenNote = footer.locator(".pet-week-wake-tokens");
  const go = (language, extra = "") => openOverview(page, `?desk=overview11&language=${language}${extra}`);
  for (const language of ["zh-CN","en-US"]) {
    const zh = language === "zh-CN";
    await go(language);
    const mixed = page.locator('.pet-progress-task[aria-labelledby$="mixed-11"]');
    const fallback = page.locator('.pet-progress-task[aria-labelledby$="fallback-11"]');
    const visibleLines = host => host.locator(".pet-progress-lines tbody tr:visible th").allTextContents();
    const ordered = [
      "Owner without blocker","Self waiting without blocker","Self open",
      "Self waiting with blocker","Other waiting","Other blocked","Other open",
    ];
    assert.deepEqual(await visibleLines(mixed),ordered);
    assert.deepEqual(await visibleLines(fallback),["Fall back to all","No attention needed"]);
    assert.equal(await page.locator(".pet-progress-task details").count(),0);
    assert.match(await mixed.locator(".pet-progress-note").innerText(),/Recent pet note/);
    assert.equal(await fallback.locator(".pet-progress-note").count(),0);
    const pending = mixed.locator(".pet-progress-self-pending");
    const toDo = zh ? "任务自己（待做）" : "Task itself (to do)";
    const doing = zh ? "任务自己（在做）" : "Task itself (doing)";
    assert.deepEqual(await pending.allTextContents(),[toDo,toDo,toDo]);
    assert.notEqual(await pending.first().evaluate(el=>getComputedStyle(el).backgroundColor),"rgba(0, 0, 0, 0)");
    assert.equal(await fallback.getByText(doing,{exact:true}).count(),1);
    assert.equal(await fallback.locator(".pet-progress-self-pending").count(),0);

    const taskTitle = mixed.locator("h4 button");
    await taskTitle.focus();
    await page.evaluate(() => {
      document.querySelector("#pet-progress-table").dataset.step12Probe = "old";
      window.__desk.progress.find(task=>task.task_id==="t-mixed-11").state = "running";
      window.__emit("task_status_changed");
    });
    await page.waitForFunction(() => !document.querySelector("#pet-progress-table[data-step12-probe]"));
    assert.deepEqual(await visibleLines(mixed),ordered);
    assert.equal(await mixed.getByText(doing,{exact:true}).count(),3);
    assert.equal(await pending.count(),0);
    assert.equal(await taskTitle.evaluate(node=>document.activeElement === node),true);
    assert.ok(await page.evaluate(() =>
      [document.scrollingElement,document.querySelector(".workspace"),document.querySelector(".pet-workbench-body")]
        .every(el=>el.scrollHeight<=el.clientHeight+1)));

    assert.equal(await conclusion.innerText(),"巡检完成。");
    assert.equal(await conclusion.locator("[data-i18n-ignore]").count(),1);
    await footer.locator("summary").press("Enter");
    const full = footer.locator(".pet-sweep-markdown[data-i18n-ignore]");
    assert.equal(await full.locator("strong").count(),2);
    assert.equal(await full.locator("strong").last().innerText(),"完整内容");
    assert.equal(await full.locator("code").innerText(),"code");
    assert.equal(await full.locator('a[href="https://example.com"]').count(),1);
    assert.equal(await full.locator('script,img,a[href^="javascript:"]').count(),0);
    assert.match(await full.innerText(),/尾部/);
    assert.match(await footer.locator(".pet-ledger-wait-total").innerText(),zh ? /承诺和议程里仍在等 33 条/ : /Waiting entries in open loops and agenda: 33/);
    await tokenNote.waitFor();
    assert.equal(await tokenNote.innerText(),zh ? "用了约 12.35 万 token" : "About 123.46k tokens");
    assert.equal(await tokenNote.locator("xpath=..").locator("strong").innerText(),"40");

    await go(language,"&reply11=noop&token11=cumulative");
    assert.match(await conclusion.innerText(),zh ? /上次巡检（.+）：没有要动的事/ : /Last check \(.+\): Nothing needed attention/);
    await footer.locator("summary").press("Enter");
    await tokenNote.waitFor();
    assert.equal(await tokenNote.innerText(),zh ? "用了约 12.35 万 token（全部历史）" : "About 123.46k tokens (all history)");
  }
  await go("en-US","&reply11=newline");
  assert.equal(await conclusion.innerText(),"First line");
  await go("zh-CN","&reply11=limit");
  assert.equal(await conclusion.innerText(),"🐾".repeat(59)+"…");
  await page.close();
  console.log("pet overview step eleven browser checks passed");
}

async function checkMobileEleven(browser) {
  const screenshots = process.env.AHA_PET_MOBILE11_SCREENSHOT_DIR;
  if (screenshots) await mkdir(screenshots,{recursive:true});
  const page = await browser.newPage({locale:"zh-CN",reducedMotion:"reduce"});
  page.setDefaultTimeout(7500);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  const tab = key => page.locator(`[data-pet-workbench-tab="${key}"]`);
  const groups = ["tasks","approvals","corrections","judgment","promises","worklog"];
  const open = async (group = "overview") => {
    const hash = group === "settings" ? "#pet-workbench?tab=settings" :
      group === "overview" ? "" : "#pet-workbench?tab=records&group="+group;
    await page.goto(url+"/?phase7=records9&mobile11=1&language=zh-CN"+hash);
    const panel = page.locator(group === "settings" ? ".assistant-settings-inline" :
      group === "overview" ? ".pet-progress-desk" : "#pet-record-"+group);
    await panel.waitFor();
    return panel;
  };
  const noOverflow = async label => {
    const geometry = await page.evaluate(()=>{
      const root = document.querySelector(".pet-workbench-page");
      const r = root.getBoundingClientRect();
      const boxes = [...root.querySelectorAll("button,input,summary,.pet-ledger-entry,.pet-mobile-table tbody tr")].map(node=>[node,node.getBoundingClientRect()]);
      const escaped = boxes.filter(([,box])=>box.width > 0 && (box.left < r.left-1 || box.right > r.right+1))
        .map(([node])=>node.textContent.trim().slice(0,36) || node.id);
      const workspace = root.closest(".workspace");
      const doc = document.scrollingElement;
      return {page:doc.scrollWidth-doc.clientWidth,work:workspace.scrollWidth-workspace.clientWidth,panel:root.scrollWidth-root.clientWidth,escaped};
    });
    assert.ok(geometry.page<=1 && geometry.work<=1 && geometry.panel<=1 && !geometry.escaped.length,`${label}: ${JSON.stringify(geometry)}`);
  };
  const card = async row => {
    await row.waitFor();
    return row.evaluate(node=>{
      const cells = [...node.cells].sort((a,b)=>a.getBoundingClientRect().top-b.getBoundingClientRect().top);
      const labels = [...node.querySelectorAll(".pet-mobile-cell-label")].filter(el=>el.getBoundingClientRect().height>0);
      const labelsFit = labels.every(label=>{
        const r = label.getBoundingClientRect();
        return r.right<=label.nextElementSibling.getBoundingClientRect().left && r.height>0 && label.scrollWidth<=label.clientWidth+1;
      });
      const stack = cells.every((cell,i)=>!i || cell.getBoundingClientRect().top>=cells[i-1].getBoundingClientRect().bottom-.5);
      return {display:getComputedStyle(node).display,stack,labelsFit,labels:labels.map(label=>label.textContent)};
    });
  };
  const screen = async (w,h,name) => {
    if (!screenshots) return;
    await page.evaluate(async()=>{await document.fonts.ready; window.scrollTo(0,0);});
    await page.screenshot({path:resolve(screenshots,`${w}x${h}-${name}.png`),fullPage:true,animations:"disabled"});
  };
  const checkCard = async (panel,label) => {
    const rows = panel.locator(".pet-mobile-table > tbody > tr");
    const layout = await card(rows.first());
    assert.equal(layout.display,"grid",label);
    assert.ok(layout.stack && layout.labelsFit && layout.labels.length>=3,label+" "+JSON.stringify(layout));
    const widths = await rows.evaluateAll(rows => rows.flatMap(row => {
      const style = getComputedStyle(row);
      const contentWidth = row.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight);
      return [...row.cells].map(cell => Math.abs(cell.getBoundingClientRect().width - contentWidth));
    }));
    assert.ok(widths.every(delta => delta <= 1), label + " every cell fills the card");
    if (await panel.getAttribute("id") === "pet-record-tasks") {
      const fields = await rows.first().locator(".pet-mobile-cell-value").evaluateAll(values => values.slice(0,3).map(value => {
        const range = document.createRange();
        range.selectNodeContents(value);
        return new Set([...range.getClientRects()].map(rect => rect.top)).size;
      }));
      assert.deepEqual(fields, [1,1,1], label + " status, time and watch state each fit on one line");
    }
  };
  const dialog = page.locator("dialog.pet-approval-detail-dialog[open]");
  const approvalClick = async button => {
    await button.click();
    await dialog.waitFor();
    await dialog.locator("button").first().click();
    await dialog.waitFor({state:"detached"});
  };
  for (const [width,height] of [[390,844],[430,932],[768,1024]]) {
    await page.setViewportSize({width,height});
    const overview = await open();
    await tab("records").click({trial:true});
    const task = overview.locator(".pet-progress-task").first();
    assert.deepEqual(await card(task.locator(".pet-progress-lines tbody tr").first()),{
      display:"grid",stack:true,labelsFit:true,labels:["谁负责","走到哪","卡点","怎么解"],
    });
    assert.match(await task.locator("h4").innerText(),/宠物工作台手机宽度验收/);
    assert.deepEqual(await task.locator(".pet-progress-lines tbody tr:visible th").allTextContents(),[
      "等你确认验收范围","等输入但没有卡点","正在整理检查结果","巡检卡在回传日志","等现场反馈","等协作者解除阻塞","已交给现场核对",
    ]);
    assert.equal(await task.locator("details").count(),0);
    assert.deepEqual(await task.locator(".pet-progress-self-pending").allTextContents(),Array(3).fill("任务自己（待做）"));
    assert.equal(await overview.locator(".pet-progress-task").nth(1).getByText("任务自己（在做）",{exact:true}).count(),1);
    assert.equal(await task.locator(".pet-progress-clamp").first().evaluate(node=>getComputedStyle(node).webkitLineClamp),"2");
    assert.equal(await task.locator("[data-pet-watch-task]").count(), 0);
    const completedApproval = overview.locator('.pet-progress-approvals [data-pet-approval-open="records9-pending-0"]');
    assert.match(await completedApproval.innerText(), /task-830/);
    await approvalClick(completedApproval);
    for (const id of ["#pet-overview-follows","#pet-overview-unfollowed","#pet-overview-ignored"]) {
      const list = overview.locator(id);
      await list.waitFor();
      await list.locator("[data-pet-watch-task]:enabled").first().click({trial:true});
    }
    await overview.locator("#pet-progress-toggle").click();
    await overview.locator(".pet-week-grid").waitFor();
    await overview.locator("#pet-desk-pet [data-pet-overview-jump]").click({trial:true});
    await noOverflow(width+" 概览展开");
    await screen(width,height,"overview");

    for (const group of groups) {
      const section = await open(group);
      const selector = {tasks:".pet-recent-table",approvals:".pet-record-approval-table",corrections:".pet-record-correction",
        judgment:".pet-document-markdown",promises:".pet-record-ledger",worklog:".pet-document-markdown"}[group];
      await section.locator(selector).first().waitFor();
      await page.locator('[data-pet-record-group="'+group+'"]').click({trial:true});
      if (["tasks","approvals","corrections"].includes(group)) await checkCard(section,width+" "+group);
      if (group==="tasks") await section.locator("[data-pet-watch-follow]:enabled").first().click({trial:true});
      if (group==="approvals") {
        await section.locator("[data-pet-approval-filters-open]").click({trial:true});
        await approvalClick(section.locator("[data-pet-approval-open]").first());
      }
      if (["judgment","promises","worklog"].includes(group)) await section.locator("[data-pet-doc-edit]").first().click({trial:true});
      if (group==="promises") {
        await section.locator(".pet-record-ledger-toggle:visible").first().click({trial:true});
        await screen(width,height,"promises");
      }
      await noOverflow(width+" "+group);
    }
    const settings = await open("settings");
    await settings.locator('[data-pet-character="none"]').click({trial:true});
    await settings.locator("#pet-idle-minutes").fill("6");
    await settings.locator("#pet-settings-save").click({trial:true});
    await settings.locator("#pet-settings-cancel").click();
    await noOverflow(width+" 设置");
    await screen(width,height,"settings");
  }

  // The same populated progress view must still fit the desktop workspace.
  for (const [width,height] of [[1920,1080],[2560,1440],[3840,2160],[2552,1227]]) {
    await page.setViewportSize({width,height});
    const overview = await open();
    const row = overview.locator(".pet-progress-lines tbody tr").first();
    assert.equal(await row.evaluate(node=>getComputedStyle(node).display),"table-row");
    assert.equal(await row.locator(".pet-mobile-cell-label:visible").count(),0);
    const layout = await page.evaluate(()=>{
      const doc = document.scrollingElement;
      const work = document.querySelector(".workspace");
      const panel = document.querySelector(".pet-workbench-body");
      const pageRect = panel.parentElement.getBoundingClientRect();
      const workRect = work.getBoundingClientRect();
      const list = document.querySelector(".pet-progress-list");
      const first = list.firstElementChild.getBoundingClientRect();
      const visible = list.getBoundingClientRect();
      return {fills:Math.abs(pageRect.right-workRect.right)<=1,
        oneTask:first.top>=visible.top-.5 && first.bottom<=visible.bottom+1,
        noScroll:[doc,work,panel].every(el=>el.scrollHeight<=el.clientHeight+1)};
    });
    assert.deepEqual(layout,{fills:true,oneTask:true,noScroll:true},`${width}×${height}`);
  }
  assert.deepEqual(errors,[]);
  await page.close();
  console.log("pet workbench mobile checks passed");
}

async function checkSpeedEleven(browser) {
  const page = await browser.newPage({viewport:{width:1920,height:1080},locale:"en-US"});
  page.setDefaultTimeout(9000);
  const requests = [];
  const errors = [];
  page.on("request", request => requests.push(new URL(request.url()).pathname));
  page.on("pageerror", error => errors.push(error.message));
  await page.goto(url + "/?phase7=speed11#projects");
  const workbench = page.locator('.sidebar [data-view="pet-workbench"]');
  await workbench.waitFor();
  await page.waitForFunction(() => performance.getEntriesByType("resource").some(entry => new URL(entry.name).pathname === "/pet_desk.js"));
  assert.ok(requests.includes("/pet_desk.js"),"the idle app prefetched the renderer");
  assert.equal(await page.evaluate(() => window.__speedReads.length),0,"idle prefetch is code only");

  await page.evaluate(() => { window.__speedHold = true; });
  await workbench.click();
  await page.locator(".pet-workbench-skeleton").waitFor();
  await page.waitForFunction(() => typeof window.__speedRelease === "function");
  assert.deepEqual(await page.evaluate(() => window.__speedReads),["overview"]);
  await page.evaluate(() => { window.__speedHold = false; window.__speedRelease(); window.__speedRelease = null; });
  await page.locator(".pet-progress-desk").waitFor();

  await page.locator('.sidebar [data-view="projects"]').click();
  await page.locator(".pet-workbench-page").waitFor({state:"detached"});
  await page.evaluate(() => {
    window.__speedHold = true;
    window.__speedEntered = performance.now();
    document.querySelector('.sidebar [data-view="pet-workbench"]').click();
  });
  await page.locator(".pet-progress-desk").waitFor({timeout:300});
  const elapsed = await page.evaluate(() => performance.now() - window.__speedEntered);
  assert.ok(elapsed<300,`cache re-entry: ${elapsed.toFixed(1)}ms`);
  await page.locator("[data-pet-desk-updated]").getByText("Updating…",{exact:true}).waitFor();
  await page.waitForFunction(() => typeof window.__speedRelease === "function");
  assert.deepEqual(await page.evaluate(() => window.__speedReads),["overview","overview"]);
  await page.evaluate(() => { window.__speedHold = false; window.__speedRelease(); window.__speedRelease = null; });
  await page.locator("[data-pet-desk-updated]").getByText(/Updated /).waitFor();

  await page.locator("#pet-progress-footer summary").click();
  const row = page.locator("#pet-progress-footer .pet-ledger-entry").filter({hasText:"Waiting probe"});
  await row.locator(".pet-ledger-age.overdue").waitFor();
  await page.evaluate(() => { window.__speedConflict = true; });
  await row.locator('[data-pet-ledger-close="done"]').click();
  await page.getByText("The ledger changed and was reloaded.").waitFor();
  assert.equal(await row.locator(".pet-ledger-controls").getAttribute("data-ledger-hash"),"snapshot-2");
  assert.deepEqual(await page.evaluate(() => window.__speedReads),["overview","overview","overview"]);

  await page.locator('[data-pet-workbench-tab="records"]').click();
  await page.locator('[data-pet-record-group="promises"]').click();
  const record = page.locator("#pet-record-promises .pet-ledger-entry").filter({hasText:"Waiting probe"});
  await record.locator('[data-pet-ledger-close="done"]').press("Enter");
  await page.waitForFunction(() => window.__speedWrites.length === 2);
  await page.locator("#pet-record-promises h5").getByText("已关闭",{exact:true}).waitFor();
  assert.equal(await record.locator("[data-pet-ledger-close]").count(),0);
  assert.match(await record.innerText(),/Done/);
  assert.deepEqual(await page.evaluate(() => window.__speedWrites),[
    {hash:"snapshot-1",line:2,status:"done"}, {hash:"snapshot-2",line:2,status:"done"},
  ]);
  assert.deepEqual((await page.evaluate(() => window.__speedReads)).slice(-2),["records","records"]);
  assert.deepEqual(errors,[]);
  await page.close();
  console.log(`pet desk speed and closing checks passed, warmed content ${elapsed.toFixed(1)}ms`);
}

let browser;
try {
  browser = await chromium.launch({...launchOptions, headless: true});
  const mobileOnly = process.env.AHA_PET_MOBILE11_CHECK_ONLY;
  const overviewElevenOnly = process.env.AHA_PET_OVERVIEW11_CHECK_ONLY;
  const mentionOnly = process.env.AHA_PET_MENTION_CHECK_ONLY;
  const overviewTenOnly = process.env.AHA_PET_OVERVIEW10_CHECK_ONLY;
  const recordsOnly = process.env.AHA_PET_RECORDS9_SCREENSHOT_DIR || process.env.AHA_PET_RECORDS9_CHECK_ONLY;
  const watchOnly = process.env.AHA_PET_WATCH_SCREENSHOT_DIR || process.env.AHA_PET_WATCH_CHECK_ONLY;
  const spaceOnly = process.env.AHA_PET_SPACE9_CHECK_ONLY;
  const speedOnly = process.env.AHA_PET_SPEED11_CHECK_ONLY;
  if (speedOnly || (!mobileOnly && !mentionOnly && !overviewElevenOnly && !overviewTenOnly && !recordsOnly && !watchOnly && !spaceOnly)) await checkSpeedEleven(browser);
  if (!speedOnly) {
  if (mobileOnly || (!mentionOnly && !overviewElevenOnly && !overviewTenOnly && !recordsOnly && !watchOnly && !spaceOnly)) await checkMobileEleven(browser);
  if (!mobileOnly && !mentionOnly && !overviewTenOnly && !recordsOnly && !watchOnly && !spaceOnly) await checkOverviewEleven(browser);
  if (!mobileOnly && !overviewElevenOnly && !overviewTenOnly && !recordsOnly && !watchOnly && !spaceOnly) await checkChannelMentions(browser);
  if (!mobileOnly && !overviewElevenOnly && !mentionOnly && !recordsOnly && !watchOnly && !spaceOnly) await checkOverviewTen(browser);
  if (!mobileOnly && !overviewElevenOnly && !mentionOnly && !overviewTenOnly && !watchOnly && !spaceOnly) {
    await checkPetWorkspaceEntry(browser);
    await checkWorklogLayout(browser);
    await checkRecordsNine(browser);
  }
  if (!mobileOnly && !overviewElevenOnly && !mentionOnly && !overviewTenOnly && !recordsOnly && !spaceOnly) await checkWatchLists(browser);
  if (!mobileOnly && !overviewElevenOnly && !mentionOnly && !overviewTenOnly && !recordsOnly && !watchOnly) await checkOverviewSpace(browser);
  if (!mobileOnly && !overviewElevenOnly && !mentionOnly && !overviewTenOnly && !recordsOnly && !watchOnly && !spaceOnly) {
  const page = await browser.newPage({viewport: {width: 1400, height: 1000}, locale: "en-US"});
  const errors = [];
  // The Task stub answers 404 on purpose: this test only proves the click asks
  // for the right Task. The task page's own handling of that 404 is not under
  // test here, so its stub error is not a desk failure.
  page.on("pageerror", error => { if (error.message !== "task_stub") errors.push(error.message); });

  await openOverview(page);
  const body = page.locator("#pet-workbench-body");
  await body.locator(".pet-desk").waitFor();

  // Item 1: block order; cards and recent activity are gone.
  const blocks = await page.evaluate(() => [...document.querySelector("#pet-workbench-body .pet-desk").children].map(el => el.className));
  assert.deepEqual(blocks, ["pet-desk-status", "pet-desk-reply", "pet-desk-board", "pet-desk-follows"]);
  const columnBlocks = await page.evaluate(() => [...document.querySelectorAll("#pet-workbench-body .pet-desk-col")].map(col => [col.classList[1], [...col.children].map(el => el.id)]));
  assert.deepEqual(columnBlocks, [["pet-desk-col-main", ["pet-desk-needs"]], ["pet-desk-col-side", ["pet-desk-waiting", "pet-desk-pet"]], ["pet-desk-col-run", ["pet-desk-running", "pet-desk-insights"]]]);
  // Step two, item 4: the last reply sits under the status row.
  assert.match(await body.locator(".pet-desk-reply").innerText(), /Pet's last check[\s\S]*推进了 task-790/);
  // Item 2: the last 7 days fill in after the desk.
  await body.locator("#pet-desk-insights .pet-desk-insights-list").waitFor({timeout: 15000});
  const week = await body.locator("#pet-desk-insights").innerText();
  assert.match(week, /Handled by the pet: 12/);
  assert.match(week, /\d{4}-\d\d-\d\d to today/, "the range shows dates only");
  assert.doesNotMatch(week, /\d\d:\d\d:\d\d/);
  assert.match(week, /Put to you: 5\s+approved 2 · rejected 1 · cancelled 1 · still waiting 1/);
  assert.match(week, /Wake-ups: 40, 31 with nothing to move\s+Tokens in these 7 days: 123,456/);
  // Item 5: the pet's own waiting note shows with its next step.
  const loopRow = body.locator("#pet-desk-waiting .pet-desk-item.kind-loop");
  assert.match(await loopRow.innerText(), /等合作方答复接口格式[\s\S]*Waiting \(pet's notes\)[\s\S]*core\/loops\.md[\s\S]*Next: 周五再问一次/);
  assert.equal(await body.locator(".pet-overview-cards, .pet-overview-recent").count(), 0);
  assert.equal(await body.locator("#pet-overview-follows, #pet-overview-ignored").count(), 2);
  // Wide screen: waiting and running side by side; phone: stacked.
  const columns = () => page.evaluate(() => {
    const box = id => document.getElementById(id).getBoundingClientRect();
    const waiting = box("pet-desk-waiting");
    const running = box("pet-desk-running");
    return {sameRow: Math.abs(waiting.top - running.top) < 2 && running.left > waiting.right - 1, stacked: running.top >= waiting.bottom - 1};
  });
  assert.equal((await columns()).sameRow, true, "wide screen puts the two columns side by side");
  await page.setViewportSize({width: 390, height: 844});
  assert.equal((await columns()).stacked, true, "a phone stacks the two columns");
  const overflow = await page.evaluate(() => document.querySelector("#pet-workbench-body").scrollWidth - document.querySelector("#pet-workbench-body").clientWidth);
  assert.ok(overflow <= 1, `the desk must not scroll sideways on a phone (${overflow}px)`);
  await page.setViewportSize({width: 1400, height: 1000});

  // Item 13: the English desk has no Chinese interface copy.
  await body.locator("#pet-desk-later summary").click();
  assert.deepEqual(await untranslated(page), [], "English desk left untranslated Chinese");
  const status = await body.locator(".pet-desk-status").innerText();
  assert.match(status, /3 for you/);
  assert.match(status, /3 waiting on others/);
  assert.match(status, /1 running/);
  assert.match(await body.locator(".pet-desk-status").getAttribute("title"), /Version: 9\.9\.9/);
  // Item 3: numbering from ① in response order.
  assert.deepEqual(await body.locator("#pet-desk-needs .pet-desk-index").allInnerTexts(), ["①", "②", "③"]);
  // Item 5: the later list starts folded on every fresh render.
  await page.click('[data-pet-workbench-tab="records"]');
  await backToOverview(page);
  assert.equal(await body.locator("#pet-desk-later").getAttribute("open"), null, "later starts collapsed");

  // Item 4 (step two, item 7): an approval older than the loaded approval
  // page opens its detail through GET /api/v1/pet/approvals/{id}, without
  // re-reading the whole workbench.
  const queriesBefore = await page.evaluate(() => window.__workbenchQueries.length);
  await body.locator('#pet-desk-needs [data-pet-approval-open="a-old"].pet-desk-item-main').click();
  await page.waitForSelector("dialog.pet-approval-detail-dialog[open]", {timeout: 15000});
  assert.match(await page.locator("dialog.pet-approval-detail-dialog").innerText(), /是否合并 task-801 的候选/);
  assert.deepEqual(await page.evaluate(() => window.__approvalReads), ["a-old"]);
  assert.equal(await page.evaluate(() => window.__workbenchQueries.length), queriesBefore, "no whole-page re-read");
  await closeDialog(page);
  assert.equal(await page.locator('[data-pet-workbench-tab="overview"]').getAttribute("class"), "active", "still on the overview");
  // An idea from the folded later list opens from the loaded page directly.
  const queriesBeforeIdea = await page.evaluate(() => window.__workbenchQueries.length);
  await body.locator("#pet-desk-later summary").click();
  await body.locator('#pet-desk-later [data-pet-approval-open="idea-1"].pet-desk-item-main').click();
  await page.waitForSelector("dialog.pet-approval-detail-dialog[open]");
  assert.match(await page.locator("dialog.pet-approval-detail-dialog").innerText(), /整理渠道联系人/);
  assert.equal(await page.evaluate(() => window.__workbenchQueries.length), queriesBeforeIdea, "a loaded approval needs no extra read");
  assert.deepEqual(await page.evaluate(() => window.__approvalReads), ["a-old"], "nor a by-id read");
  await closeDialog(page);
  // No approve/reject buttons on the desk itself.
  assert.equal(await body.locator("[data-pet-approval-decision]").count(), 0);

  // Item 12: after a repaint (tab round trip) the desk buttons still work.
  await page.click('[data-pet-workbench-tab="records"]');
  await page.locator('[data-pet-record-group="approvals"]').click();
  await page.waitForSelector("#pet-record-approvals [data-pet-approval-filters-open]");
  await backToOverview(page);
  await body.locator("#pet-desk-pet [data-pet-overview-jump=\"records\"]").click();
  await page.waitForSelector('[data-pet-workbench-tab="records"].active');
  await body.locator("#pet-record-promises").waitFor();
  await backToOverview(page);

  // A channel row jumps to the channel cards.
  await body.locator('#pet-desk-waiting [data-pet-overview-jump="channels"]').click();
  await page.waitForSelector(".pet-workbench-page", {state: "detached", timeout: 15000});
  await page.waitForSelector('.sidebar [data-view="channels"].active', {timeout: 15000});
  await page.locator('.sidebar [data-view="pet-workbench"]').click();
  await page.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 20000});

  // The explicit Open task button still opens the Task.
  await page.locator('#pet-desk-needs [data-pet-overview-task="t-790"]').click();
  await page.waitForFunction(() => window.__taskReads.includes("t-790"), null, {timeout: 15000});
  await page.waitForSelector(".pet-workbench-page", {state: "detached"});

  // Item 10: without desk the pre-desk overview comes back.
  await openOverview(page, "?desk=0");
  assert.equal(await body.locator(".pet-desk").count(), 0);
  assert.equal(await body.locator(".pet-overview-cards").count(), 1);
  assert.equal(await body.locator(".pet-overview-recent").count(), 1);
  assert.deepEqual(await untranslated(page).then(items => items.filter(text => !/整理渠道联系人|关注的任务/.test(text))), []);

  // The Chinese desk renders the same structure.
  await openOverview(page, "?language=zh-CN");
  await body.locator(".pet-desk").waitFor();
  assert.match(await body.locator("#pet-desk-needs h3").innerText(), /要你定（3）/);
  assert.match(await body.locator("#pet-desk-later summary").innerText(), /不急的还有 2 件/);

  // Step two, item 6: a same-view full render (a hash change re-runs render()
  // for the same view) keeps the lazily loaded page working, and a slow
  // insights read that lands after the render fills the live block.
  await openOverview(page, "?insights=slow");
  await body.locator(".pet-desk").waitFor();
  await page.waitForFunction(() => window.__insightReads === 1);
  const bodyHandle = await page.evaluateHandle(() => document.querySelector("#pet-workbench-body"));
  for (let round = 1; round <= 3; round++) {
    await page.evaluate(round => { location.hash = `#pet-workbench?render=${round}`; }, round);
    await page.waitForFunction(round => location.hash.endsWith(String(round)), round);
  }
  await page.waitForTimeout(200);
  assert.equal(await page.evaluate(body => body === document.querySelector("#pet-workbench-body") && body.isConnected, bodyHandle), true, "the page survives same-view renders");
  assert.equal(await page.evaluate(() => window.__insightReads), 1, "renders do not restart the insights read");
  await page.evaluate(() => window.__releaseInsights());
  await body.locator("#pet-desk-insights .pet-desk-insights-list").waitFor({timeout: 15000});
  // Buttons rendered by the lazy chunk still work after those renders.
  await body.locator("#pet-desk-pet [data-pet-overview-jump=\"records\"]").click();
  await body.locator(".pet-records").waitFor();
  await backToOverview(page);
  // The finished result is reused: a repaint paints it at once and does not
  // read again.
  assert.equal(await body.locator("#pet-desk-insights .pet-desk-insights-list").count(), 1, "repaint shows the cached block immediately");
  await page.waitForTimeout(300);
  assert.equal(await page.evaluate(() => window.__insightReads), 1, "repaint does not read again");

  // A tab switch while insights are still loading aborts that read; coming
  // back starts one new read and only it fills the block.
  await openOverview(page, "?insights=slow");
  await page.waitForFunction(() => window.__insightReads === 1);
  await page.click('[data-pet-workbench-tab="settings"]');
  await page.waitForSelector("#pet-settings-host");
  assert.equal(await page.evaluate(() => window.__insightSignals.at(-1)?.aborted), true, "leaving the overview aborts the insights read");
  await backToOverview(page);
  await page.waitForFunction(() => window.__insightReads === 2);
  assert.equal(await page.evaluate(() => window.__insightSignals.at(-1)?.aborted), false);
  await page.evaluate(() => window.__releaseInsights());
  await body.locator("#pet-desk-insights .pet-desk-insights-list").waitFor({timeout: 15000});
  assert.equal(await body.locator("#pet-desk-insights").count(), 1);

  // Item 2: a failing insights endpoint or an older server without it shows
  // "not available" in the block; the rest of the desk is untouched.
  for (const mode of ["fail", "old"]) {
    await openOverview(page, `?insights=${mode}`);
    await body.locator(".pet-desk").waitFor();
    await page.waitForFunction(() => document.querySelector("#pet-desk-insights")?.textContent.includes("not available"), null, {timeout: 15000});
    assert.equal(await body.locator("#pet-desk-needs .pet-desk-index").count(), 3, `${mode}: the desk still renders`);
    assert.deepEqual(await untranslated(page), [], `${mode}: English only`);
  }

  // Item 6: a desk chunk that fails to load shows a retry card, and retry
  // brings the overview back without a page reload.
  deskChunkFailures = 1;
  const requestsBefore = deskChunkRequests;
  await page.goto(`${url}/`, {waitUntil: "domcontentloaded"});
  await page.waitForSelector("#pet-workbench-body .chunk-state-error", {timeout: 20000});
  assert.equal(deskChunkRequests, requestsBefore + 1);
  assert.match(await body.innerText(), /The workbench page failed to load/);
  assert.deepEqual(await untranslated(page), []);
  await body.locator("[data-chunk-retry]").click();
  await body.locator(".pet-desk").waitFor({timeout: 15000});
  // The settings tab does not need the chunk at all.
  deskChunkFailures = 1;
  await page.goto(`${url}/`, {waitUntil: "domcontentloaded"});
  await page.waitForSelector("#pet-workbench-body .chunk-state-error", {timeout: 20000});
  await page.click('[data-pet-workbench-tab="settings"]');
  await page.waitForSelector("#pet-settings-host", {timeout: 15000});

  // Round 4, item 2: the approvals tab is gone. Its history is a group of the
  // records tab, after the corrections, with the same filters and paging;
  // it shows every status, newest first.
  const historyPage = await browser.newPage({viewport: {width: 1400, height: 1000}, locale: "en-US"});
  historyPage.on("pageerror", error => errors.push(error.message));
  await historyPage.goto(`${url}/?history=1`, {waitUntil: "domcontentloaded"});
  await historyPage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 20000});
  assert.deepEqual(await historyPage.locator("[data-pet-workbench-tab]").evaluateAll(tabs => tabs.map(tab => tab.dataset.petWorkbenchTab)), ["overview", "records", "settings"]);
  await historyPage.click('[data-pet-workbench-tab="records"]');
  await historyPage.locator('[data-pet-record-group="approvals"]').click();
  const history = historyPage.locator("#pet-record-approvals");
  await history.locator("[data-pet-approval-open]").first().waitFor({timeout: 15000});
  assert.equal(await historyPage.locator(".pet-record-section").count(), 1);
  assert.equal(await history.locator("thead th").count(), 7);
  assert.match(await history.locator(".pet-record-intro").innerText(), /Pending ones are on the overview under “For you”/);
  const historyIDs = () => history.locator("[data-pet-approval-open]").evaluateAll(rows => rows.map(row => row.dataset.petApprovalOpen));
  // Thirty per page, every status, newest first by when the pet raised it,
  // which is the time column: pending h-03 and h-07 stay in creation order even
  // though h-04 and h-08 were resolved more recently than they were raised.
  assert.equal((await historyIDs()).length, 30);
  assert.deepEqual((await historyIDs()).slice(0,10), ["h-00", "h-01", "h-02", "h-03", "h-04", "h-05", "h-06", "h-07", "h-08", "h-09"]);
  assert.match(await history.locator(".pet-approval-filter-count").innerText(), /^0$/, "no filter by default");
  await history.locator("[data-pet-load-more=\"approval\"]").click();
  await historyPage.waitForFunction(() => document.querySelectorAll("#pet-record-approvals [data-pet-approval-open]").length === 44);
  // Filter: ideas only, then also pending only.
  await history.locator("[data-pet-approval-filters-open]").click();
  await historyPage.click('dialog.pet-approval-filter-dialog [data-pet-approval-filter="idea"]');
  assert.deepEqual(await historyIDs(), historyApprovals.filter(row => row.kind === "idea").map(row => row.id));
  await historyPage.click('dialog.pet-approval-filter-dialog [data-pet-approval-status-filter="rejected"]');
  assert.deepEqual(await historyIDs(), [], "no rejected ideas");
  assert.match(await history.innerText(), /No matching records\./);
  await historyPage.click('dialog.pet-approval-filter-dialog [data-pet-approval-filter="all"]');
  assert.deepEqual(await historyIDs(), historyApprovals.filter(row => row.status === "rejected").map(row => row.id));
  await historyPage.click("dialog.pet-approval-filter-dialog [data-pet-approval-filters-close]");
  await historyPage.waitForSelector("dialog.pet-approval-filter-dialog", {state: "detached"});
  assert.equal(await history.locator(".pet-approval-filter-count").innerText(), "1");
  // A row opens the existing detail dialog.
  await history.locator('[data-pet-approval-open="h-05"]').click();
  await historyPage.waitForSelector("dialog.pet-approval-detail-dialog[open]");
  assert.match(await historyPage.locator("dialog.pet-approval-detail-dialog").innerText(), /历史审批 5/);
  await historyPage.click("dialog.pet-approval-detail-dialog [data-pet-approval-detail-close]");
  assert.deepEqual(await untranslated(historyPage), [], "English approval history");
  // Old entry points. The command palette's "Open approvals" and the
  // workbench page entry mean handle what is pending: the overview, with
  // focus in "For you". "Approval history" opens the records group.
  const palette = async query => {
    await historyPage.keyboard.press("Control+k");
    await historyPage.waitForSelector("#command-palette-input:focus");
    await historyPage.keyboard.type(query);
    await historyPage.waitForTimeout(200);
    await historyPage.keyboard.press("Enter");
    await historyPage.waitForFunction(() => !document.querySelector("dialog[open]"), null, {timeout: 5000});
  };
  await palette("Open approvals");
  await historyPage.waitForSelector('[data-pet-workbench-tab="overview"].active');
  await historyPage.waitForFunction(() => document.activeElement?.closest("#pet-desk-needs") !== null);
  await palette("Approval history");
  await historyPage.waitForSelector('[data-pet-workbench-tab="records"].active');
  await historyPage.waitForFunction(() => document.activeElement?.id === "pet-record-approvals-title");
  // From another page the workbench entry still lands on the overview.
  await historyPage.locator('.sidebar [data-view="projects"]').click();
  await historyPage.waitForSelector(".pet-workbench-page", {state: "detached"});
  await palette("Approvals (Pet workbench)");
  await historyPage.waitForSelector('#pet-workbench-body .pet-desk', {timeout: 15000});
  assert.equal(await historyPage.locator('[data-pet-workbench-tab="overview"]').getAttribute("class"), "active");
  await historyPage.close();

  // Round 4, item 4: Alt+P opens the workbench overview. It works on another
  // page and inside a text field, does nothing while a dialog (the command
  // palette) is open or while an IME composes, and prevents the default.
  const keyPage = await browser.newPage({viewport: {width: 1400, height: 1000}, locale: "en-US"});
  keyPage.on("pageerror", error => errors.push(error.message));
  await keyPage.goto(`${url}/`, {waitUntil: "domcontentloaded"});
  await keyPage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 20000});
  // The shortcut is discoverable: the nav button's name and the palette item.
  const petNav = keyPage.locator('.sidebar [data-view="pet-workbench"]');
  assert.match(await petNav.getAttribute("title"), /\(Alt\+P\)$/);
  assert.equal(await petNav.getAttribute("aria-keyshortcuts"), "Alt+P");
  await keyPage.click('[data-pet-workbench-tab="records"]');
  await keyPage.keyboard.press("Alt+KeyP");
  await keyPage.waitForSelector('[data-pet-workbench-tab="overview"].active', {timeout: 5000});
  await keyPage.locator('.sidebar [data-view="projects"]').click();
  await keyPage.waitForSelector(".pet-workbench-page", {state: "detached"});
  await keyPage.keyboard.press("Alt+KeyP");
  await keyPage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 15000});
  // Inside a text field.
  await keyPage.locator('.sidebar [data-view="projects"]').click();
  await keyPage.waitForSelector(".pet-workbench-page", {state: "detached"});
  await keyPage.evaluate(() => { const input = document.createElement("input"); input.id = "probe-input"; document.body.append(input); input.focus(); });
  const prevented = await keyPage.evaluate(() => {
    const event = new KeyboardEvent("keydown", {key: "p", code: "KeyP", altKey: true, bubbles: true, cancelable: true});
    document.getElementById("probe-input").dispatchEvent(event);
    return event.defaultPrevented;
  });
  assert.equal(prevented, true, "the shortcut prevents the default in a text field");
  await keyPage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 15000});
  // A dialog is open: nothing happens.
  await keyPage.locator('.sidebar [data-view="projects"]').click();
  await keyPage.waitForSelector(".pet-workbench-page", {state: "detached"});
  await keyPage.keyboard.press("Control+k");
  await keyPage.waitForSelector("#command-palette-input:focus");
  await keyPage.keyboard.press("Alt+KeyP");
  await keyPage.waitForTimeout(300);
  assert.equal(await keyPage.locator(".pet-workbench-page").count(), 0, "no navigation behind an open dialog");
  assert.equal(await keyPage.evaluate(() => document.querySelector("dialog#command-palette")?.open), true);
  await keyPage.keyboard.press("Escape");
  // IME composition: nothing happens.
  const composing = await keyPage.evaluate(() => {
    const event = new KeyboardEvent("keydown", {key: "Process", code: "KeyP", altKey: true, isComposing: true, bubbles: true, cancelable: true});
    document.body.dispatchEvent(event);
    return event.defaultPrevented;
  });
  await keyPage.waitForTimeout(300);
  assert.equal(composing, false);
  assert.equal(await keyPage.locator(".pet-workbench-page").count(), 0, "no navigation while composing");
  // The palette item names the shortcut.
  await keyPage.keyboard.press("Control+k");
  await keyPage.keyboard.type("Open pet workbench");
  await keyPage.waitForTimeout(200);
  assert.match(await keyPage.locator(".command-palette-option").first().innerText(), /Pet workbench · Alt\+P/);
  await keyPage.keyboard.press("Escape");
  await keyPage.close();

  // Round 4, item 5: the overview follows the system. The page's clock is
  // installed before the app loads so timers can be driven without waiting.
  const livePage = await browser.newPage({viewport: {width: 1920, height: 912}, locale: "en-US"});
  livePage.on("pageerror", error => errors.push(error.message));
  await livePage.clock.install();
  await livePage.goto(`${url}/?desk=large&watches=huge`, {waitUntil: "domcontentloaded"});
  await livePage.clock.runFor(2000);
  await livePage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 20000});
  const reads = () => livePage.evaluate(() => window.__workbenchQueries.length);
  assert.match(await livePage.locator("[data-pet-desk-updated]").innerText(), /^Updated \d\d:\d\d:\d\d$/, "the status row shows when the data was fetched");
  // State the owner made: a scrolled block, an open "later" list, an open
  // reply, a scrolled follow list.
  await livePage.locator("#pet-desk-needs .pet-desk-scroll").evaluate(el => { el.scrollTop = 200; });
  await livePage.locator("#pet-overview-ignored .pet-follow-body").evaluate(el => { el.scrollTop = 300; });
  await livePage.locator("#pet-desk-later summary").click();
  await livePage.locator("[data-pet-desk-reply-toggle]").click();
  const baseReads = await reads();
  // A burst of ten events (and events the desk ignores) is one read after
  // the debounce.
  await livePage.evaluate(() => { for (let i = 0; i < 10; i++) window.__emit(i % 2 ? "turn_running" : "task_status_changed"); window.__emit("pet_state"); window.__emit("pet_action"); });
  await livePage.clock.runFor(500);
  assert.equal(await reads(), baseReads, "inside the debounce");
  await livePage.clock.runFor(1000);
  await livePage.waitForFunction(base => window.__workbenchQueries.length === base + 1, baseReads);
  await livePage.clock.runFor(4000);
  assert.equal(await reads(), baseReads + 1, "one read for the burst");
  // The repaint kept the owner's state.
  assert.equal(await livePage.locator("#pet-desk-needs .pet-desk-scroll").evaluate(el => el.scrollTop), 200, "block scroll kept");
  assert.equal(await livePage.locator("#pet-overview-ignored .pet-follow-body").evaluate(el => el.scrollTop), 300, "follow list scroll kept");
  assert.equal(await livePage.locator("#pet-desk-later").evaluate(el => el.open), true, "later list stays open");
  assert.equal(await livePage.locator("[data-pet-desk-reply-toggle]").getAttribute("aria-expanded"), "true", "reply stays open");
  // A dialog stays open through a refresh: the default desk's idea.
  await livePage.goto(`${url}/`, {waitUntil: "domcontentloaded"});
  await livePage.clock.runFor(2000);
  await livePage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 20000});
  await livePage.locator("#pet-desk-later summary").click();
  await livePage.locator('#pet-desk-later .pet-desk-item-main[data-pet-approval-open="idea-1"]').click();
  await livePage.waitForSelector("dialog.pet-approval-detail-dialog[open]");
  const dialogReads = await reads();
  await livePage.evaluate(() => window.__emit("pet_approval"));
  await livePage.clock.runFor(5000);
  await livePage.waitForFunction(base => window.__workbenchQueries.length > base, dialogReads);
  assert.equal(await livePage.locator("dialog.pet-approval-detail-dialog[open]").count(), 1, "the detail dialog survives a refresh");
  await livePage.click("dialog.pet-approval-detail-dialog [data-pet-approval-detail-close]");
  // The one-minute fallback poll, and reconnect, focus and visibility wakes.
  let before = await reads();
  await livePage.clock.runFor(61_000);
  await livePage.waitForFunction(base => window.__workbenchQueries.length > base, before);
  before = await reads();
  await livePage.evaluate(() => window.__reopen());
  await livePage.clock.runFor(4000);
  await livePage.waitForFunction(base => window.__workbenchQueries.length > base, before);
  before = await reads();
  await livePage.evaluate(() => window.dispatchEvent(new Event("focus")));
  await livePage.clock.runFor(4000);
  await livePage.waitForFunction(base => window.__workbenchQueries.length > base, before);
  // Elapsed labels tick in place. Reconnect just before measuring so the
  // next one-minute poll cannot replace the element in our 31-second window.
  const firstWait = livePage.locator("#pet-desk-needs .pet-desk-elapsed").first();
  const waitedBefore = await firstWait.innerText();
  await livePage.clock.runFor(10 * 60_000);
  assert.notEqual(await firstWait.innerText(), waitedBefore);
  await firstWait.evaluate(el => { el.dataset.probe = "old"; });
  await livePage.evaluate(() => window.__reopen());
  await livePage.clock.runFor(4000);
  await livePage.waitForFunction(() => !document.querySelector('[data-probe="old"]'));
  await firstWait.evaluate(el => { el.dataset.probe = "tick"; el.textContent = "Tick pending"; });
  await livePage.clock.runFor(31_000);
  const ticked = await livePage.evaluate(() => document.querySelector('.pet-desk-elapsed[data-probe="tick"]')?.textContent ?? null);
  assert.ok(ticked && ticked !== "Tick pending", "the tick updates the existing node without a repaint");
  // The records and settings tabs do not refresh on a timer.
  await livePage.click('[data-pet-workbench-tab="settings"]');
  await livePage.waitForSelector("#pet-settings-host");
  before = await reads();
  await livePage.clock.runFor(180_000);
  await livePage.evaluate(() => window.__emit("task_status_changed"));
  await livePage.clock.runFor(5000);
  assert.equal(await reads(), before, "no overview refresh from the settings tab");
  await livePage.close();
  // A failing refresh keeps the desk and says so; the next try runs again.
  const failPage = await browser.newPage({viewport: {width: 1920, height: 912}, locale: "en-US"});
  failPage.on("pageerror", error => errors.push(error.message));
  await failPage.clock.install();
  await failPage.goto(`${url}/?workbench=fail-after`, {waitUntil: "domcontentloaded"});
  await failPage.clock.runFor(2000);
  await failPage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 20000});
  const stamp = await failPage.locator("[data-pet-desk-updated]").innerText();
  await failPage.evaluate(() => window.__emit("task_status_changed"));
  await failPage.clock.runFor(3000);
  await failPage.waitForFunction(() => document.querySelector("[data-pet-desk-updated]")?.classList.contains("failed"), null, {timeout: 10000});
  assert.match(await failPage.locator("[data-pet-desk-updated]").innerText(), new RegExp(`^Refresh failed, will retry; showing data from ${stamp.replace("Updated ", "")}$`));
  assert.equal(await failPage.locator("#pet-workbench-body .pet-desk").count(), 1, "the desk stays on screen");
  await failPage.close();

  // Step 6: each tab shares the full sidebar, including the saved width.
  const railPage = await browser.newPage({viewport: {width: 1440, height: 900}, locale: "en-US"});
  railPage.on("pageerror", error => errors.push(error.message));
  await railPage.addInitScript(() => {
    if (!sessionStorage.getItem("rail-seeded")) {
      localStorage.setItem("aha2.sidebar-layout", JSON.stringify({width: 300, memoCollapsed: true, memoColor: "graphite"}));
      sessionStorage.setItem("rail-seeded", "1");
    }
  });
  await railPage.goto(`${url}/`, {waitUntil: "domcontentloaded"});
  await railPage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 20000});
  const shellState = () => railPage.evaluate(() => {
    const shell = document.querySelector(".app-shell");
    const sidebar = document.querySelector(".sidebar");
    const visible = el => Boolean(el) && getComputedStyle(el).display !== "none" && el.getBoundingClientRect().width > 0;
    const pet = document.querySelector('.sidebar [data-view="pet-workbench"]');
    return {
      rail: shell.classList.contains("rail-shell"), task: shell.classList.contains("task-shell"),
      width: Math.round(sidebar.getBoundingClientRect().width), resizer: Boolean(document.querySelector("#sidebar-resizer")),
      band: Boolean(document.querySelector(".task-band")), memo: visible(document.querySelector(".sidebar-memo")),
      memoCollapsed: document.querySelector(".sidebar-memo")?.classList.contains("collapsed") ?? null,
      petActive: pet?.classList.contains("active"), petBadge: pet?.querySelector(".task-tool-badge")?.textContent ?? "", petTitle: pet?.getAttribute("title") || "",
      labels: [...document.querySelectorAll(".sidebar nav button > span:not(.task-tool-badge)")].some(visible),
    };
  });
  let rail = await shellState();
  assert.deepEqual([rail.rail, rail.task, rail.width, rail.resizer, rail.band, rail.memo, rail.labels], [false, false, 300, true, false, true, true], `the workbench shows the saved full sidebar: ${JSON.stringify(rail)}`);
  assert.equal(rail.petActive, true, "the pet entry stays selected");
  assert.equal(rail.petBadge, "2", "the pending badge stays");
  assert.match(rail.petTitle, /2 pending approvals \(Alt\+P\)/);
  // Every workbench tab sits right after the sidebar (the board fills the
  // viewport; records and settings are ordinary pages in the same column).
  for (const tab of ["records", "settings", "overview"]) {
    await railPage.click(`[data-pet-workbench-tab="${tab}"]`);
    await railPage.waitForTimeout(150);
    const box = await railPage.evaluate(() => { const ws = document.querySelector(".workspace").getBoundingClientRect(); return {left: Math.round(ws.left), width: Math.round(ws.width)}; });
    assert.deepEqual(box, {left: 308, width: 1440 - 308}, `${tab}: the workspace starts right after the sidebar`);
  }
  await railPage.locator('.sidebar [data-view="projects"]').click();
  await railPage.waitForSelector(".pet-workbench-page", {state: "detached"});
  rail = await shellState();
  assert.deepEqual([rail.rail, rail.width, rail.resizer, rail.labels, rail.memoCollapsed], [false, 300, true, true, true], `leaving restores the sidebar width and notes state: ${JSON.stringify(rail)}`);
  await railPage.locator('.sidebar [data-view="pet-workbench"]').click();
  await railPage.waitForSelector("#pet-workbench-body .pet-desk", {timeout: 15000});
  assert.equal((await shellState()).width, 300);
  // Phone: the bottom navigation, no rail.
  await railPage.setViewportSize({width: 390, height: 844});
  assert.equal(await railPage.locator(".bottom-nav").isVisible(), true);
  assert.equal(await railPage.locator(".sidebar").isVisible(), false);
  assert.equal(await railPage.locator('.bottom-nav [data-view="pet-workbench"].active').count(), 1);
  await railPage.close();
  // The board and the shared sidebar fit without page-level scrolling.
  const boardPage = await browser.newPage({viewport: {width: 1920, height: 912}, locale: "en-US"});
  for (const [width, height] of [[1920, 912], [1440, 900], [1366, 768], [1100, 640]]) {
    await boardPage.setViewportSize({width, height});
    await boardPage.goto(`${url}/?desk=large&watches=huge`, {waitUntil: "domcontentloaded"});
    await boardPage.waitForSelector("#pet-desk-insights .pet-desk-insights-list", {timeout: 20000});
    const m = await boardPage.evaluate(() => {
      const workspace = document.querySelector(".workspace");
      return {doc: document.documentElement.scrollHeight - innerHeight, workspace: workspace.scrollHeight - workspace.clientHeight, sideways: document.documentElement.scrollWidth - document.documentElement.clientWidth,
        rail: Math.round(document.querySelector(".sidebar").getBoundingClientRect().width), page: Math.round(document.querySelector(".pet-workbench-page").getBoundingClientRect().width)};
    });
    assert.ok(m.doc <= 0 && m.workspace <= 0 && m.sideways <= 0, `${width}x${height} with the full sidebar does not scroll: ${JSON.stringify(m)}`);
    assert.equal(m.rail, 228);
    assert.equal(m.page, width - 236, `${width}x${height}: the board uses the common page width`);
  }
  await boardPage.close();

  // Round 4, item 3: approve and reject on the desk.
  const decidePage = await browser.newPage({viewport: {width: 1920, height: 912}, locale: "en-US"});
  decidePage.on("pageerror", error => errors.push(error.message));
  await decidePage.clock.install();
  await decidePage.goto(`${url}/?decide=1`, {waitUntil: "domcontentloaded"});
  await decidePage.clock.runFor(2000);
  await decidePage.waitForSelector('#pet-desk-needs [data-pet-desk-approval="d-low"]', {timeout: 20000});
  const deskRow = id => decidePage.locator(`[data-pet-desk-approval="${id}"]`);
  const resolves = () => decidePage.evaluate(() => window.__resolves);
  // The choice approval only offers Review; everything else has both buttons.
  assert.equal(await deskRow("d-choice").locator("[data-pet-desk-approve], [data-pet-desk-reject]").count(), 0);
  assert.equal(await deskRow("d-choice").locator('button[data-pet-approval-open="d-choice"]', {hasText: "Review"}).count(), 1);
  for (const id of ["d-low", "d-high", "d-delete"]) assert.equal(await deskRow(id).locator("[data-pet-desk-approve]").count(), 1, id);
  // The title still opens the detail.
  await deskRow("d-low").locator(".pet-desk-item-main").click();
  await decidePage.waitForSelector("dialog.pet-approval-detail-dialog[open]");
  await decidePage.click("dialog.pet-approval-detail-dialog [data-pet-approval-detail-close]");
  // Approve failure: the row says why and the buttons come back.
  await decidePage.evaluate(() => { window.__resolveFailNext = true; });
  await deskRow("d-low").locator("[data-pet-desk-approve]").click();
  await decidePage.waitForFunction(() => document.querySelector('[data-pet-desk-status="d-low"]')?.classList.contains("failed"));
  assert.match(await deskRow("d-low").locator("[data-pet-desk-status]").innerText(), /^That did not work: 执行失败：测试$/);
  assert.equal(await deskRow("d-low").locator("[data-pet-desk-approve]").isEnabled(), true, "buttons come back after a failure");
  // Approve while busy: buttons disabled, "Working…", then the row leaves.
  await decidePage.evaluate(() => { window.__resolveHold = true; });
  await deskRow("d-low").locator("[data-pet-desk-approve]").click();
  await decidePage.waitForFunction(() => document.querySelector('[data-pet-desk-approval="d-low"]')?.getAttribute("aria-busy") === "true");
  assert.equal(await deskRow("d-low").locator("[data-pet-desk-approve]").isDisabled(), true);
  assert.equal(await deskRow("d-low").locator("[data-pet-desk-status]").innerText(), "Working…");
  await deskRow("d-low").locator("[data-pet-desk-approve]").click({force: true});
  await decidePage.evaluate(() => { window.__resolveHold = false; for (const resolve of window.__resolveWaiters.splice(0)) resolve(); });
  await decidePage.clock.runFor(4000);
  await decidePage.waitForFunction(() => !document.querySelector('[data-pet-desk-approval="d-low"]'), null, {timeout: 10000});
  assert.deepEqual((await resolves()).map(item => `${item.id}:${item.decision}`), ["d-low:approve", "d-low:approve"], "one failed and one successful approve, no double submit");
  // High risk: the first click asks, the confirmation folds back by itself.
  await deskRow("d-high").locator("[data-pet-desk-approve]").click();
  assert.equal(await deskRow("d-high").locator("[data-pet-desk-confirm-yes]").isVisible(), true);
  assert.equal(await deskRow("d-high").locator("[data-pet-desk-status]").innerText(), "Approve?");
  assert.equal(await decidePage.evaluate(() => document.activeElement?.hasAttribute("data-pet-desk-confirm-yes")), true, "focus moves to Confirm");
  await decidePage.clock.runFor(5100);
  assert.equal(await deskRow("d-high").locator("[data-pet-desk-confirm-yes]").count(), 0, "the confirmation folds back after five seconds");
  assert.equal(await deskRow("d-high").locator("[data-pet-desk-approve]").isVisible(), true);
  assert.equal((await resolves()).filter(item => item.id === "d-high").length, 0, "no decision without the second click");
  // "Never mind", then a real confirmation with the keyboard.
  await deskRow("d-delete").locator("[data-pet-desk-approve]").click();
  await deskRow("d-delete").locator("[data-pet-desk-confirm-no]").click();
  assert.equal((await resolves()).filter(item => item.id === "d-delete").length, 0);
  await deskRow("d-delete").locator("[data-pet-desk-approve]").focus();
  await decidePage.keyboard.press("Enter");
  await decidePage.keyboard.press("Enter");
  await decidePage.clock.runFor(4000);
  await decidePage.waitForFunction(() => !document.querySelector('[data-pet-desk-approval="d-delete"]'), null, {timeout: 10000});
  assert.deepEqual((await resolves()).filter(item => item.id === "d-delete").map(item => item.decision), ["approve"]);
  // Reject: the reason form, Escape folds it, Enter confirms it.
  await deskRow("d-high").locator("[data-pet-desk-reject]").click();
  const reason = deskRow("d-high").locator("[data-pet-desk-reject-reason]");
  assert.equal(await decidePage.evaluate(() => document.activeElement?.hasAttribute("data-pet-desk-reject-reason")), true, "focus moves to the reason");
  assert.equal(await deskRow("d-high").locator("[data-pet-desk-reject-confirm]").isDisabled(), true, "no reject without a reason");
  await decidePage.keyboard.press("Enter");
  assert.equal((await resolves()).filter(item => item.id === "d-high").length, 0, "Enter without a reason does not reject");
  await decidePage.keyboard.press("Escape");
  assert.equal(await deskRow("d-high").locator("[data-pet-desk-reject-form]").count(), 0, "Escape folds the form");
  assert.equal(await decidePage.evaluate(() => document.activeElement?.hasAttribute("data-pet-desk-reject")), true, "focus returns to Reject");
  await decidePage.keyboard.press("Enter");
  await reason.fill("先等评审");
  // A background refresh while typing keeps the form, the text and the focus.
  const readsBefore = await decidePage.evaluate(() => window.__workbenchQueries.length);
  await decidePage.evaluate(() => window.__emit("task_status_changed"));
  await decidePage.clock.runFor(4000);
  await decidePage.waitForFunction(base => window.__workbenchQueries.length > base, readsBefore);
  assert.equal(await deskRow("d-high").locator("[data-pet-desk-reject-reason]").inputValue(), "先等评审", "the reason survives a refresh");
  assert.equal(await decidePage.evaluate(() => document.activeElement?.hasAttribute("data-pet-desk-reject-reason")), true, "and keeps the focus");
  await decidePage.keyboard.type("，下周再说");
  await decidePage.keyboard.press("Enter");
  await decidePage.clock.runFor(4000);
  await decidePage.waitForFunction(() => !document.querySelector('[data-pet-desk-approval="d-high"]'), null, {timeout: 10000});
  assert.deepEqual((await resolves()).filter(item => item.id === "d-high"), [{id: "d-high", decision: "reject", note: "先等评审，下周再说"}]);
  // An idea is approved with one click from the later list.
  await decidePage.locator("#pet-desk-later summary").click();
  await deskRow("d-idea").locator("[data-pet-desk-approve]").click();
  await decidePage.clock.runFor(4000);
  await decidePage.waitForFunction(() => !document.querySelector('[data-pet-desk-approval="d-idea"]'), null, {timeout: 10000});
  assert.deepEqual(await untranslated(decidePage), [], "English inline controls");
  await decidePage.close();

  const recommendedPage = await browser.newPage({viewport: {width: 1920, height: 912}, locale: "en-US"});
  recommendedPage.on("pageerror", error => errors.push(error.message));
  await recommendedPage.clock.install();
  await openOverview(recommendedPage, "?recommend=1");
  const recommendationRow = id => recommendedPage.locator(`[data-pet-desk-approval="${id}"]`);
  const recommended = recommendationRow("d-recommended");
  const highRecommendation = recommendationRow("d-recommended-high");
  const badRecommendation = recommendationRow("d-invalid");
  const approveRecommendation = row => row.locator("[data-pet-desk-approve-option]");
  const decisions = () => recommendedPage.evaluate(() => window.__resolves);
  assert.equal(await approveRecommendation(badRecommendation).count(), 0);
  assert.equal(await badRecommendation.locator("button[data-pet-approval-open]", {hasText: "Review"}).count(), 1);
  const direct = approveRecommendation(recommended);
  assert.equal(await direct.innerText(), "Approve recommendation: " + recommendationValue);
  assert.equal(await direct.getAttribute("data-pet-desk-approve-option"), recommendationValue);
  await recommended.locator("button[data-pet-approval-open]", {hasText: "Review"}).click();
  const details = recommendedPage.locator("dialog.pet-approval-detail-dialog");
  const select = details.locator("select[data-pet-approval-option]");
  await select.waitFor();
  assert.equal(await select.inputValue(), recommendationValue);
  assert.match(await select.locator("option:checked").textContent(), /Pet recommendation/);
  assert.match(await details.innerText(), /Recommendation for <img/);
  assert.equal(await details.locator("img").count(), 0);
  await closeDialog(recommendedPage);

  await recommendedPage.evaluate(() => { window.__resolveFailNext = true; });
  await direct.click();
  await recommended.locator("[data-pet-desk-status].failed").waitFor();
  assert.equal(await direct.isEnabled(), true);
  await recommendedPage.evaluate(() => { window.__resolveHold = true; });
  await direct.click();
  await recommendedPage.waitForFunction(() => window.__resolveWaiters.length === 1);
  assert.equal(await direct.isDisabled(), true);
  await direct.evaluate(button => button.dispatchEvent(new MouseEvent("click", {bubbles: true})));
  assert.equal((await decisions()).length, 2, "a held request prevents a second submission");
  await recommendedPage.evaluate(() => {
    window.__resolveHold = false;
    for (const done of window.__resolveWaiters.splice(0)) done();
  });
  await recommended.waitFor({state: "detached"});
  assert.deepEqual((await decisions()).map(item => item.note), [recommendationValue, recommendationValue]);

  // The client can use the server's recommendation even when that old
  // approval is outside the loaded history page.
  assert.ok((await approveRecommendation(highRecommendation).boundingBox()).width <= 240);
  await approveRecommendation(highRecommendation).click();
  assert.match(await highRecommendation.locator("[data-pet-desk-status]").innerText(), /Approve the recommendation/);
  assert.equal((await decisions()).length, 2);
  await highRecommendation.locator("[data-pet-desk-confirm-yes]").click();
  await highRecommendation.waitFor({state: "detached"});
  assert.equal((await decisions()).at(-1).note, longRecommendation);
  await openOverview(recommendedPage, "?recommend=1&language=zh-CN");
  assert.equal(await approveRecommendation(recommended).innerText(), "按建议办：" + recommendationValue);
  await recommendedPage.close();

  // Grouped Records still show the contents and reuse the existing readers.
  const group = (key, target = page) => target.locator('[data-pet-record-group="' + key + '"]').click();
  const openRecords = async (query = "") => {
    await openOverview(page, query);
    await page.click('[data-pet-workbench-tab="records"]');
    await body.locator(".pet-records").waitFor();
  };
  await openRecords();
  assert.deepEqual(await body.locator("[data-pet-record-group]").evaluateAll(buttons => buttons.map(button => button.dataset.petRecordGroup)),
    ["tasks", "approvals", "corrections", "judgment", "promises", "worklog"]);
  assert.equal(await body.locator(".pet-record-section").count(), 1);
  await page.waitForFunction(() => document.querySelector('[data-pet-record-count="corrections"]')?.textContent === "3");
  assert.equal(await page.evaluate(() => window.__recordsReads), 1);
  await group("corrections");
  await body.locator(".pet-record-correction").first().waitFor();
  assert.deepEqual(await body.locator(".pet-record-correction-state").allInnerTexts(), ["Not absorbed yet", "In its principles", "Expired"]);
  assert.match(await body.locator(".pet-record-correction").first().innerText(), /删除工作区 X[\s\S]*这个还要留着对比/);
  await group("promises");
  assert.match(await body.locator('[data-pet-ledger-counts="loops.md"]').innerText(), /Open 2 · Waiting 1/);
  assert.match(await body.locator('[data-pet-ledger-counts="agenda.md"]').innerText(), /Next 1/);
  const agenda = body.locator(".pet-record-document").filter({has: page.getByRole("heading",{name:"agenda.md",exact:true})});
  await agenda.locator("[data-pet-doc-edit]").click();
  await agenda.locator("textarea").fill("新的议程");
  await agenda.locator("button.primary").click();
  await page.waitForFunction(() => (window.__savedDocs || []).includes("agenda.md"));
  await body.locator('[data-pet-doc-name="agenda.md"]').waitFor();
  assert.deepEqual(await untranslated(page), []);


  await openRecords("?records=fail");
  await group("corrections");
  await body.getByText("Corrections are not available right now.").waitFor();
  await group("promises");
  await body.getByText("Status counts are not available right now.").first().waitFor();
  assert.equal(await body.locator("[data-pet-doc-edit]").count(), 2);
  assert.deepEqual(await untranslated(page), []);

  await openRecords("?corrections=none");
  await group("corrections");
  await body.getByText("You have not corrected the pet yet.").waitFor();

  await openRecords();
  await group("corrections");
  await body.locator(".pet-record-correction").first().waitFor();
  await page.click('[data-pet-workbench-tab="overview"]');
  await page.click('[data-pet-workbench-tab="records"]');
  await body.locator(".pet-record-correction").first().waitFor();
  assert.equal(await body.locator(".pet-record-correction").count(), 3);
  assert.equal(await page.evaluate(() => window.__recordsReads), 2);

  await openRecords("?records=slow");
  await group("corrections");
  await page.waitForFunction(() => (window.__recordsSignals || []).length === 1);
  await page.click('[data-pet-workbench-tab="overview"]');
  assert.equal(await page.evaluate(() => window.__recordsSignals[0].aborted), true);
  await page.evaluate(() => { for (const resolve of window.__recordsWaiters.splice(0)) resolve(); });
  await page.waitForTimeout(200);
  assert.equal(await body.locator(".pet-desk").count(), 1);
  assert.deepEqual(errors, [], "page errors: " + errors.join(" | "));

  // Layout (owner, 2026-11-26): on a wide screen the overview is one board
  // that fills the viewport. Neither the document nor the workspace scrolls;
  // the blocks scroll inside. Narrow or short screens keep the page scroll.
  const layout = page => page.evaluate(() => {
    const doc = document.documentElement;
    const workspace = document.querySelector(".workspace");
    const box = selector => document.querySelector(selector)?.getBoundingClientRect();
    const inView = rect => Boolean(rect) && rect.top >= 0 && rect.bottom <= innerHeight + 0.5 && rect.height > 0;
    const scroller = id => { const el = document.querySelector(`#${id} .pet-desk-scroll`); return el ? {scroll: el.scrollHeight, client: el.clientHeight} : null; };
    return {
      docScroll: doc.scrollHeight - doc.clientHeight,
      workspaceScroll: workspace.scrollHeight - workspace.clientHeight,
      sideways: doc.scrollWidth - doc.clientWidth,
      board: getComputedStyle(document.querySelector(".pet-desk-col")).display !== "contents",
      headers: ["pet-desk-needs", "pet-desk-waiting", "pet-desk-pet", "pet-desk-running", "pet-desk-insights"].map(id => inView(box(`#${id} > header`))),
      follows: [...document.querySelectorAll(".pet-desk-follows > .pet-follow-list > .pet-follow-title")].map(el => inView(el.getBoundingClientRect())),
      columns: ["pet-desk-col-side", "pet-desk-col-main", "pet-desk-col-run"].map(name => Math.round(document.querySelector(`.${name} > section`).getBoundingClientRect().left)),
      stackOrder: [box("#pet-desk-waiting").bottom <= box("#pet-desk-pet").top, box("#pet-desk-running").bottom <= box("#pet-desk-insights").top],
      needs: scroller("pet-desk-needs"), waiting: scroller("pet-desk-waiting"), running: scroller("pet-desk-running"),
    };
  });
  const fitsBoard = (m, label) => {
    assert.equal(m.board, true, `${label}: board layout`);
    assert.ok(m.docScroll <= 0, `${label}: the document must not scroll (${m.docScroll}px)`);
    assert.ok(m.workspaceScroll <= 0, `${label}: the workspace must not scroll (${m.workspaceScroll}px)`);
    assert.ok(m.sideways <= 0, `${label}: no sideways scroll (${m.sideways}px)`);
    assert.deepEqual(m.headers, [true, true, true, true, true], `${label}: every block header is on screen`);
    assert.deepEqual(m.follows, [true, true, true], `${label}: the three follow titles are on screen`);
    assert.ok(m.columns[0] < m.columns[1] && m.columns[1] < m.columns[2], `${label}: waiting | for you | running, left to right`);
    assert.deepEqual(m.stackOrder, [true, true], `${label}: waiting above the pet's side, running above the last 7 days`);
  };
  const layoutPage = await browser.newPage({viewport: {width: 1920, height: 912}, locale: "en-US"});
  layoutPage.on("pageerror", error => errors.push(error.message));
  const shots = process.env.AHA_PET_DESK_SCREENSHOT_DIR;
  if (shots) await mkdir(shots, {recursive: true});
  const openLayout = async (width, height, query) => {
    await layoutPage.setViewportSize({width, height});
    await layoutPage.goto(`${url}/?desk=${query}`, {waitUntil: "domcontentloaded"});
    await layoutPage.waitForSelector("#pet-workbench-body #pet-desk-insights .pet-desk-insights-list", {timeout: 20000});
  };
  for (const [width, height] of [[1920, 912], [1440, 900]]) {
    const label = `${width}x${height}`;
    await openLayout(width, height, "owner");
    fitsBoard(await layout(layoutPage), `${label} owner`);
    if (shots) await layoutPage.screenshot({path: resolve(shots, `pet-desk-${label}.png`)});
    // The last reply is one line; expanding shows the original text and the
    // page still does not scroll. Opening a follow list keeps it that way.
    const reply = layoutPage.locator(".pet-desk-reply");
    assert.ok((await reply.boundingBox()).height < 48, `${label}: the last reply is one line`);
    assert.doesNotMatch(await reply.locator(".pet-desk-reply-text").innerText(), /\*\*|__|`/, "the preview drops Markdown markers");
    const toggle = reply.locator("[data-pet-desk-reply-toggle]");
    assert.equal(await toggle.getAttribute("aria-expanded"), "false");
    await toggle.click();
    assert.equal(await toggle.getAttribute("aria-expanded"), "true");
    assert.equal(await toggle.innerText(), "Collapse");
    assert.match(await reply.locator(".pet-desk-reply-full").innerText(), /\*\*task-813[\s\S]*__其余项目__/, "the full text is the original");
    let m = await layout(layoutPage);
    fitsBoard(m, `${label} expanded`);
    assert.ok(await layoutPage.locator("#pet-overview-ignored .pet-overview-other-body").evaluate(el => el.scrollHeight > el.clientHeight && el.getBoundingClientRect().bottom <= innerHeight), `${label}: the follow list scrolls inside`);
    await toggle.click();
    assert.equal(await toggle.getAttribute("aria-expanded"), "false");
    assert.equal(await reply.locator(".pet-desk-reply-full").isHidden(), true);
    // Long text: a running row's note is two lines until it gets focus.
    const note = layoutPage.locator("#pet-desk-running .pet-desk-detail").first();
    const clamped = (await note.boundingBox()).height;
    assert.ok(clamped < 2.6 * 13 * 1.6, `${label}: the note is at most two lines (${clamped}px)`);
    assert.match(await note.locator("[title]").getAttribute("title"), /registerWorkspaceTerminalRoutes/, "the hint holds the full note");
    await note.focus();
    assert.ok((await note.boundingBox()).height > clamped, `${label}: focus shows the whole note`);

    await openLayout(width, height, "large");
    m = await layout(layoutPage);
    fitsBoard(m, `${label} large`);
    for (const name of ["needs", "waiting", "running"]) assert.ok(m[name].scroll > m[name].client, `${label}: ${name} scrolls inside its block`);
    // The keyboard reaches a block's scroll area and scrolls it; the header stays.
    const needs = layoutPage.locator("#pet-desk-needs .pet-desk-scroll");
    assert.equal(await needs.getAttribute("tabindex"), "0");
    await needs.focus();
    await layoutPage.keyboard.press("PageDown");
    await layoutPage.waitForFunction(() => document.querySelector("#pet-desk-needs .pet-desk-scroll").scrollTop > 0);
    fitsBoard(await layout(layoutPage), `${label} large scrolled`);
    await layoutPage.locator("[data-pet-desk-reply-toggle]").click();
    fitsBoard(await layout(layoutPage), `${label} large expanded`);
  }
  // The three follow lists are always open (owner, 2026-11-26). Two data
  // sizes: watched 1 / ignored 2 / unfollowed 1, and 200 / 300 / 50. The
  // page never scrolls, each list scrolls under its own title, the longest
  // list sets the strip height (capped), the shorter lists keep their own
  // height instead of a mostly empty scroll area, and the three boards above
  // still show each block's title and at least two rows.
  const followStrip = page => page.evaluate(() => {
    const lists = [...document.querySelectorAll(".pet-desk-follows > .pet-follow-list")].map(list => {
      const body = list.querySelector(".pet-follow-body");
      const rows = body.querySelectorAll(".pet-watch-row").length;
      return {height: Math.round(list.getBoundingClientRect().height), rows, scrolls: body.scrollHeight > body.clientHeight + 1, empty: body.scrollHeight - body.clientHeight, title: list.querySelector(".pet-follow-title").getBoundingClientRect().top};
    });
    const rowsShown = id => {
      const scroll = document.querySelector(`#${id} .pet-desk-scroll`);
      if (!scroll) return 99;
      const bottom = scroll.getBoundingClientRect().bottom;
      return [...scroll.querySelectorAll(":scope > ol > li, :scope > ul > li")].filter(li => li.getBoundingClientRect().bottom <= bottom + 1).length;
    };
    return {strip: Math.round(document.querySelector(".pet-desk-follows").getBoundingClientRect().height), details: document.querySelectorAll(".pet-desk-follows details, .pet-desk-follows summary").length, lists,
      shown: ["pet-desk-needs", "pet-desk-waiting", "pet-desk-running", "pet-desk-insights"].map(rowsShown)};
  });
  for (const [width, height] of [[1920, 912], [1440, 900], [1366, 768], [1100, 640]]) {
    for (const set of ["small", "huge"]) {
      const label = `${width}x${height} follows ${set}`;
      await layoutPage.setViewportSize({width, height});
      await layoutPage.goto(`${url}/?desk=large&watches=${set}`, {waitUntil: "domcontentloaded"});
      await layoutPage.waitForSelector("#pet-desk-insights .pet-desk-insights-list", {timeout: 20000});
      fitsBoard(await layout(layoutPage), label);
      const f = await followStrip(layoutPage);
      assert.equal(f.details, 0, `${label}: no collapse control`);
      assert.ok(f.strip <= Math.max(150, (height - 210) / 4) + 2, `${label}: the strip stays within its cap (${f.strip}px)`);
      // The legacy board is the fallback for a server without desk.progress.
      // With the full sidebar back (step six) its columns are 228px narrower:
      // at the smallest one-screen viewport the running block keeps its title
      // and one row and scrolls for the rest.
      const rowsRequired = width === 1100 ? 1 : 2;
      assert.ok(f.shown.every(rows => rows >= rowsRequired), `${label}: every block above shows its title and ${rowsRequired} row(s) (${f.shown})`);
      const tallest = Math.max(...f.lists.map(list => list.height));
      assert.equal(f.strip, tallest, `${label}: the longest list sets the strip height`);
      for (const list of f.lists) {
        // A list either fits (no scroll area) or fills the strip and scrolls.
        assert.ok(!list.scrolls || list.height === tallest, `${label}: a scrolling list is the full strip height`);
      }
      if (set === "small") {
        assert.deepEqual(f.lists.map(list => list.rows), [1, 1, 2]);
        assert.ok(f.lists[0].height < tallest && f.lists[1].height < tallest || width < 1366, `${label}: the one-row lists are shorter than the two-row list`);
      } else {
        assert.deepEqual(f.lists.map(list => list.rows), [200, 50, 300]);
        assert.ok(f.lists.every(list => list.scrolls), `${label}: every long list scrolls inside`);
        // Scrolling a list keeps its title where it is and the page still.
        const ignoredBody = layoutPage.locator("#pet-overview-ignored .pet-follow-body");
        await ignoredBody.focus();
        await layoutPage.keyboard.press("End");
        await layoutPage.waitForFunction(() => document.querySelector("#pet-overview-ignored .pet-follow-body").scrollTop > 0);
        const after = await followStrip(layoutPage);
        assert.equal(after.lists[2].title, f.lists[2].title, `${label}: the title does not scroll away`);
        fitsBoard(await layout(layoutPage), `${label} scrolled`);
      }
    }
  }
  // A follow action still works from the board's follow lists.
  await openLayout(1920, 912, "owner");
  await layoutPage.locator('#pet-overview-unfollowed [data-pet-watch-follow][data-pet-watch-task="t-un0"]').click();
  await layoutPage.waitForFunction(() => (window.__watchWrites || []).some(([method, id]) => method === "POST" && id === "t-un0"));
  await openLayout(1366, 768, "owner");
  fitsBoard(await layout(layoutPage), "1366x768");
  await openLayout(1366, 768, "large");
  fitsBoard(await layout(layoutPage), "1366x768 large");
  // Narrow or phone: the pre-board flow and a page that scrolls.
  for (const [width, height] of [[900, 700], [390, 844]]) {
    await openLayout(width, height, "owner");
    const m = await layout(layoutPage);
    assert.equal(m.board, false, `${width}x${height}: no board`);
    assert.ok(m.docScroll > 0 || m.workspaceScroll > 0, `${width}x${height}: the page scrolls`);
    assert.ok(m.sideways <= 1, `${width}x${height}: no sideways scroll (${m.sideways}px)`);
    const order = await layoutPage.evaluate(() => ["pet-desk-needs", "pet-desk-waiting", "pet-desk-pet", "pet-desk-insights"].map(id => document.getElementById(id).getBoundingClientRect().top));
    assert.deepEqual([...order].sort((a, b) => a - b), order, `${width}x${height}: for you, waiting, the pet's side, last 7 days top to bottom`);
    // Stacked: the follow lists are open too, each capped and scrolling
    // inside, so 550 rows do not stretch the page.
    await layoutPage.goto(`${url}/?desk=owner&watches=huge`, {waitUntil: "domcontentloaded"});
    await layoutPage.waitForSelector("#pet-desk-insights .pet-desk-insights-list", {timeout: 20000});
    const stacked = await layoutPage.evaluate(() => [...document.querySelectorAll(".pet-desk-follows .pet-follow-body")].map(body => [body.clientHeight <= innerHeight * 0.4 + 1, body.scrollHeight > body.clientHeight]));
    assert.deepEqual(stacked, [[true, true], [true, true], [true, true]], `${width}x${height}: stacked lists are capped and scroll inside`);
  }
  assert.deepEqual(await untranslated(layoutPage), [], "English board left untranslated Chinese");
  await layoutPage.close();

  // 4B/4C use the 12.9 response shapes until the real routes are available.
  const streamsPage = await browser.newPage({viewport: {width: 1920, height: 912}, locale: "en-US"});
  streamsPage.on("pageerror", error => { if (error.message !== "task_stub") errors.push(error.message); });
  await streamsPage.clock.install();
  await openOverview(streamsPage, "?desk=workstreams");
  await streamsPage.locator("#pet-desk-insights .pet-desk-insights-list").waitFor();
  const locator = selector => streamsPage.locator(selector);
  const stalled = locator(".pet-desk-stalled");
  assert.equal(await stalled.locator("li.pet-desk-stalled-item").count(), 2);
  assert.equal(await stalled.locator(".pet-desk-index").count(), 0);
  assert.match(await stalled.innerText(), /Retry audit[\s\S]+waited[\s\S]+Compare delivery logs/);
  assert.match(await locator(".pet-desk-status-counts").innerText(), /2 for you\s+2 stalled\s+2 waiting on others/);
  const ownerLine = locator("#pet-desk-needs .pet-desk-scroll > .pet-desk-list > .kind-question").first();
  assert.match(await ownerLine.innerText(), /Release order[\s\S]+Choose a rollout window[\s\S]+Owner approval/);
  assert.doesNotMatch(await ownerLine.innerText(), /unrelated question/);
  assert.match(await locator("#pet-desk-needs .pet-desk-scroll > .pet-desk-list > .kind-question").last().innerText(), /No workstreams recorded[\s\S]+Keep access restricted/);
  await locator("#pet-desk-later summary").click();
  assert.match(await locator("#pet-desk-later").innerText(), /No workstreams recorded[\s\S]+Confirm the new command/);
  assert.doesNotMatch(await locator("#pet-desk-later").innerText(), /obsolete question/);
  await locator("#pet-desk-later summary").click();
  assert.match(await locator("#pet-desk-waiting .kind-line").innerText(), /Waiting for Design, Docs[\s\S]+Navigation diagram[\s\S]+Docs pass/);
  assert.deepEqual(await locator(".pet-desk-follows > section").evaluateAll(el => el.map(node => node.id)),
    ["pet-overview-follows", "pet-overview-unfollowed", "pet-overview-ignored"]);
  assert.equal(await locator(".pet-recent-table").count(), 0);
  assert.deepEqual(await untranslated(streamsPage), []);
  assert.equal(await streamsPage.evaluate(() => window.__lifecycleReads.length), 0, "zero lifecycle reads on overview load");

  const lifecycle = locator("dialog.pet-lifecycle-dialog");
  const closeLifecycle = () => lifecycle.locator("[data-pet-lifecycle-close]").click();
  const refreshLifecycle = () => lifecycle.locator("[data-pet-lifecycle-refresh]").click();
  const launchLifecycle = async trigger => {
    await trigger.click();
    await lifecycle.locator(".pet-lifecycle-scroll section").first().waitFor();
  };
  const ownerTrigger = ownerLine.locator("[data-pet-task-lifecycle]");
  const phase4Shots = process.env.AHA_PET_LIFECYCLE_SCREENSHOT_DIR;
  if (phase4Shots) {
    await mkdir(phase4Shots, {recursive: true});
    await streamsPage.screenshot({path: resolve(phase4Shots, "overview-1920x912.png")});
    await streamsPage.evaluate(() => { window.__lifecycleCompact = true; });
    await launchLifecycle(ownerTrigger);
    await lifecycle.locator(".pet-lifecycle-scroll > details").last().evaluate(el => { el.open = true; });
    await streamsPage.screenshot({path: resolve(phase4Shots, "lifecycle-1920x912.png")});
    await closeLifecycle();
    await streamsPage.evaluate(() => { window.__lifecycleCompact = false; });
  }

  await ownerTrigger.focus();
  await streamsPage.keyboard.press("Enter");
  await lifecycle.locator(".pet-lifecycle-scroll section").first().waitFor();
  assert.equal(await lifecycle.getAttribute("aria-modal"), "true");
  assert.equal(await lifecycle.locator("[data-pet-lifecycle-close]:focus").count(), 1, "focus enters the dialog");
  assert.match(await lifecycle.locator("header").innerText(), /task-813 · Pet workbench refresh[\s\S]+AHA2/);
  assert.deepEqual(await lifecycle.locator(".pet-lifecycle-scroll > section > h3, .pet-lifecycle-scroll > details > summary").allInnerTexts(), ["Now", "Workstreams", "Parallel work", "Turning points", "Turns", "Totals"]);
  const modalText = await lifecycle.innerText();
  for (const text of ["The approval flow is ready for review.", "Verify the merged build", "Release team", "Idle for", "Choose a rollout window",
    "Approved with comments", "Desk interface", "Task created", "Goal revised", "Owner constraint", "Approval requested", "Approval granted",
    "Review decision", "Workstream opened", "Workstream closed", "Workstream reopened", "Workstream updated", "Task event", "12,345"]) {
    assert.ok(modalText.includes(text), text);
  }
  assert.doesNotMatch(modalText, /undefined|0001-01-01/);
  assert.equal(await lifecycle.locator("img, script").count(), 0);
  assert.equal(await lifecycle.locator("[data-i18n-ignore]").filter({hasText: "评审材料"}).count(), 1);
  assert.deepEqual(await untranslated(streamsPage), []);
  const closed = lifecycle.locator("section details").filter({hasText: "1 closed"});
  assert.equal(await closed.getAttribute("open"), null);
  assert.deepEqual(await lifecycle.locator("table").first().locator("tbody th").allInnerTexts(), ["Release order", "Release notes"]);
  const round = lifecycle.locator(".pet-lifecycle-scroll > details").last();
  assert.equal(await round.getAttribute("open"), null);
  assert.equal(await lifecycle.locator(".pet-lifecycle-scroll > details").first().getAttribute("open"), "");
  await round.locator("summary").click();
  assert.match(await round.innerText(), /Turn 3[\s\S]+05:00[\s\S]+The interface is ready for review/);
  const modalReads = await streamsPage.evaluate(() => window.__lifecycleReads.length);
  const backgroundRefresh = async () => {
    const old = await streamsPage.evaluate(() => {
      document.querySelector('[data-pet-task-lifecycle="t-813"]').dataset.refreshProbe = "old";
      return window.__workbenchQueries.length;
    });
    await streamsPage.evaluate(() => window.__emit("task_status_changed"));
    await streamsPage.clock.runFor(5000);
    await streamsPage.waitForFunction(count => window.__workbenchQueries.length > count &&
      !document.querySelector('[data-pet-task-lifecycle="t-813"][data-refresh-probe]'), old);
  };
  await backgroundRefresh();
  assert.equal(await round.getAttribute("open"), "");
  assert.equal(await streamsPage.evaluate(() => window.__lifecycleReads.length), modalReads);
  for (const [width, height] of [[1920, 912], [1440, 900], [1366, 768], [1100, 640]]) {
    await streamsPage.setViewportSize({width, height});
    fitsBoard(await layout(streamsPage), `lifecycle ${width}x${height}`);
    const canScroll = await lifecycle.locator(".pet-lifecycle-scroll").evaluate(el => el.clientHeight > 0 && el.scrollHeight > el.clientHeight);
    assert.ok(canScroll, "the lifecycle body scrolls independently");
  }
  await streamsPage.setViewportSize({width: 1920, height: 912});
  await streamsPage.keyboard.press("Escape");
  await lifecycle.waitFor({state: "detached"});
  await locator('#pet-desk-needs [data-pet-task-lifecycle="t-813"]:focus').waitFor();

  await locator("#pet-desk-later summary").click();
  for (const id of ["t-later", "t-line", "t-805", "t-811", "t-stall-one", "t-w", "t-ig0"]) {
    const trigger = locator(`[data-pet-task-lifecycle="${id}"]`);
    await launchLifecycle(trigger);
    assert.ok((await lifecycle.locator("h2").innerText()).includes(id), id);
    await closeLifecycle();
    await locator(`[data-pet-task-lifecycle="${id}"]:focus`).waitFor();
  }
  await locator("#pet-desk-later summary").click();

  await streamsPage.evaluate(() => { window.__lifecycleMode = "slow"; });
  await ownerTrigger.click();
  assert.match(await lifecycle.locator(".pet-lifecycle-scroll").innerText(), /Loading task lifecycle/);
  const slowRead = await streamsPage.evaluate(() => window.__lifecycleReads.length);
  await locator('[data-pet-task-lifecycle="t-811"]').evaluate(button => button.click());
  await streamsPage.waitForFunction(count => window.__lifecycleReads.length === count + 1 && window.__lifecycleReads.at(-2).signal.aborted, slowRead);
  await streamsPage.evaluate(() => window.__lifecycleWaiters.get("t-811")());
  await lifecycle.locator("h2").filter({hasText: "Lifecycle for t-811"}).waitFor();
  await streamsPage.evaluate(() => window.__lifecycleWaiters.get("t-813")());
  assert.match(await lifecycle.locator("h2").innerText(), /Lifecycle for t-811/);
  await streamsPage.evaluate(() => { window.__lifecycleMode = "fail"; });
  await refreshLifecycle();
  await lifecycle.locator(".pet-lifecycle-scroll").getByText(/Read interrupted/).waitFor();
  assert.match(await lifecycle.locator(".pet-lifecycle-scroll").innerText(), /Could not load.*Read interrupted/);
  assert.equal(await lifecycle.locator("[data-pet-lifecycle-refresh]").innerText(), "Retry");
  await streamsPage.evaluate(() => { window.__lifecycleMode = "empty"; });
  await refreshLifecycle();
  await lifecycle.locator(".pet-lifecycle-scroll").getByText("No current status recorded.").waitFor();
  const emptyRead = await lifecycle.textContent();
  for (const text of ["No current status recorded", "no recorded workstreams", "No sub-agents", "No related reviews", "No turning points", "No approval events", "No turns recorded"]) {
    assert.ok(emptyRead.includes(text), text);
  }
  await streamsPage.evaluate(() => { window.__lifecycleMode = "missing"; });
  await refreshLifecycle();
  await lifecycle.locator(".pet-lifecycle-scroll").getByText(/task no longer exists/i).waitFor();
  await streamsPage.evaluate(() => { window.__lifecycleMode = "old"; });
  await refreshLifecycle();
  await lifecycle.locator(".pet-lifecycle-scroll").getByText(/unavailable on this server/).waitFor();
  await closeLifecycle();
  await streamsPage.evaluate(() => { window.__lifecycleMode = "slow"; });
  await ownerTrigger.click();
  await closeLifecycle();
  await streamsPage.waitForFunction(() => window.__lifecycleReads.at(-1).signal.aborted);
  await streamsPage.evaluate(() => window.__lifecycleWaiters.get("t-813")());
  await ownerTrigger.click();
  await streamsPage.clock.runFor(12_001);
  await lifecycle.locator(".pet-lifecycle-scroll").getByText(/request timed out/i).waitFor();
  assert.equal(await streamsPage.evaluate(() => window.__lifecycleReads.at(-1).signal.aborted), true);
  await streamsPage.evaluate(() => window.__lifecycleWaiters.get("t-813")());
  await closeLifecycle();

  const stalledRow = locator('[data-pet-desk-stalled="t-stall-one"]');
  const toggleContinue = stalledRow.locator("[data-pet-desk-continue]");
  const sendContinue = stalledRow.locator("[data-pet-desk-send]");
  await toggleContinue.click();
  assert.equal(await stalledRow.locator("[data-pet-desk-continue-message]").innerText(), continueEN);
  await stalledRow.locator("[data-pet-desk-cancel-continue]").click();
  assert.equal(await toggleContinue.getAttribute("aria-expanded"), "false");
  await toggleContinue.click();
  await backgroundRefresh();
  assert.equal(await stalledRow.locator("[data-pet-desk-continue-message]").innerText(), continueEN);
  await stalledRow.locator("[data-pet-desk-send]:focus").waitFor();
  await streamsPage.evaluate(() => { window.__continueMode = "fail"; });
  await sendContinue.click();
  await stalledRow.locator('[role="status"]').getByText(/Could not send: Send rejected/).waitFor();
  assert.equal(await stalledRow.locator("img").count(), 0);
  assert.deepEqual(await untranslated(streamsPage), []);
  await streamsPage.evaluate(() => { window.__continueMode = "slow"; });
  await sendContinue.click();
  await stalledRow.locator("[data-pet-desk-send]:disabled").waitFor();
  assert.match(await stalledRow.locator('[role="status"]').innerText(), /Sending…/);
  await sendContinue.evaluate(el => { el.dispatchEvent(new MouseEvent("click", {bubbles: true})); });
  assert.deepEqual(await streamsPage.evaluate(() => window.__continueWrites), [{id: "t-stall-one", content: continueEN}, {id: "t-stall-one", content: continueEN}]);
  const preSendReads = await streamsPage.evaluate(() => window.__workbenchQueries.length);
  await streamsPage.evaluate(() => window.__releaseContinue());
  await stalledRow.waitFor({state: "detached"});
  assert.match(await locator(".pet-desk-status-counts").innerText(), /2 for you\s+1 stalled/);
  await streamsPage.clock.runFor(5000);
  await streamsPage.waitForFunction(count => window.__workbenchQueries.length > count, preSendReads);
  // The records table preserves the server's order even for older payloads.
  await streamsPage.evaluate(() => window.__desk.recent.reverse());
  await backgroundRefresh();
  await streamsPage.locator('[data-pet-workbench-tab="records"]').click();
  const recent = locator(".pet-recent-table");
  await recent.waitFor();
  assert.deepEqual(await recent.locator("[data-pet-task-lifecycle]").evaluateAll(el => el.map(node => node.dataset.petTaskLifecycle)), ["t-recent-cancelled", "t-recent-watched", "t-recent-done"]);
  assert.match(await locator("#pet-record-tasks").innerText(), /Recent activity[\s\S]+Profiled the task list[\s\S]+Completed[\s\S]+\d{4}-\d{2}-\d{2}[\s\S]+2 more not shown/i);
  assert.equal(await recent.locator('tr').filter({has:streamsPage.locator('[data-pet-task-lifecycle="t-recent-done"]')}).locator("[data-pet-watch-task]").count(), 0);
  await streamsPage.evaluate(() => { window.__lifecycleMode = "ok"; });
  await launchLifecycle(recent.locator('[data-pet-task-lifecycle="t-recent-done"]'));
  assert.match(await lifecycle.locator("h2").innerText(), /t-recent-done/);
  await closeLifecycle();
  await recent.locator('[data-pet-task-lifecycle="t-recent-done"]:focus').waitFor();
  await recent.locator('[data-pet-watch-ignore][data-pet-watch-task="t-recent-watched"]').click();
  await recent.locator('[data-pet-watch-ignore="false"][data-pet-watch-task="t-recent-watched"]').waitFor();
  assert.deepEqual(await streamsPage.evaluate(() => window.__watchWrites), [["PATCH", "t-recent-watched"]]);
  await backToOverview(streamsPage);

  await streamsPage.evaluate(() => { window.__lifecycleMode = "old"; });
  await ownerTrigger.click();
  await lifecycle.locator("[data-pet-lifecycle-open]").click();
  await streamsPage.waitForFunction(() => window.__taskReads.includes("t-813"));
  await openOverview(streamsPage, "?desk=workstreams&language=zh-CN");
  await locator('[data-pet-desk-stalled="t-stall-two"] [data-pet-desk-continue]').click();
  assert.equal(await locator('[data-pet-desk-stalled="t-stall-two"] [data-pet-desk-continue-message]').innerText(), continueZH);
  await streamsPage.close();


  // Chinese records page.
  await openOverview(page, "?language=zh-CN");
  await page.click('[data-pet-workbench-tab="records"]');
  await group("corrections");
  await body.locator(".pet-record-correction").first().waitFor({timeout: 15000});
  assert.deepEqual(await body.locator(".pet-record-section h3").allInnerTexts(), ["你的纠正"]);
  assert.deepEqual(await body.locator(".pet-record-correction-state").allInnerTexts(), ["还没消化", "已写进原则", "已过期"]);

  const progress = await browser.newPage({viewport: {width: 1920, height: 912}, locale: "en-US"});
  const measure = () => progress.evaluate(() => {
    const doc = document.scrollingElement;
    const work = document.querySelector(".workspace");
    const list = document.querySelector(".pet-progress-list");
    return [doc.scrollHeight-doc.clientHeight, doc.scrollWidth-doc.clientWidth, work.scrollHeight-work.clientHeight,
      work.scrollWidth-work.clientWidth, list.scrollHeight-list.clientHeight];
  });
  for (const [width, height] of [[1920,912], [1440,900], [1366,768], [1100,640]]) {
    await progress.setViewportSize({width,height});
    for (const mode of ["progressMany", "progressLong", "progress"]) {
      await openOverview(progress, "?desk=" + mode);
      if (mode === "progress") {
        await progress.locator("#pet-progress-toggle").click();
        assert.ok((await progress.locator("#pet-progress-footer").boundingBox()).height <= height * 0.4 + 1);
        const left = await progress.locator("#pet-desk-pet").boundingBox();
        const right = await progress.locator("#pet-desk-insights").boundingBox();
        // Side by side means the two columns overlap vertically. The left one
        // starts lower by however many lines the pet's last reply wraps to.
        assert.ok(right.y < left.y + left.height && left.y < right.y + right.height && right.x > left.x + left.width,
          `${width}x${height}: expanded summary columns must be side by side and stay on the same row (${JSON.stringify(left)} ${JSON.stringify(right)})`);
      }
      const dimensions = await measure();
      assert.ok(dimensions.slice(0,4).every(size => size <= 1), `${width}×${height} ${mode} overflow ${dimensions}`);
      if (mode === "progressMany") {
        assert.equal(await progress.locator(".pet-progress-task").count(), 50);
        assert.ok(dimensions[4] > 10, "main list must scroll");
      }
      if (mode === "progressLong") {
        assert.equal(await progress.locator(".pet-progress-lines tbody tr").count(), 8);
        assert.equal(await progress.locator(".pet-progress-lines tbody tr").first().getAttribute("class"), "pet-progress-owner");
        const cell = progress.locator(".pet-progress-lines .pet-progress-clamp").first();
        assert.ok(await cell.evaluate(node => node.scrollHeight > node.clientHeight), "long text is clamped");
        assert.equal(await cell.getAttribute("title"), longText);
      }
    }
  }
  await progress.setViewportSize({width:390,height:844});
  await openOverview(progress, "?desk=progressMany");
  const phone = await measure();
  assert.ok(phone[0] > 0 || phone[2] > 0, "narrow layout must scroll as one flow");
  assert.ok(phone[1] <= 1 && phone[3] <= 1, "narrow layout must not overflow horizontally");
  await progress.setViewportSize({width:1440,height:900});
  await openOverview(progress, "?desk=progressMany&watches=progress");
  for (const state of ["needs_owner","stalled","blocked","failed","stopped","waiting_others","running","idle"]) {
    assert.ok(await progress.locator(`[data-progress-state="${state}"]`).count(), state);
  }
  assert.match(await progress.locator('[data-progress-state="stalled"]').innerText(), /No workstreams recorded/);
  assert.match(await progress.locator('[data-progress-state="blocked"]').innerText(), /Failure <img src=x>/);
  assert.equal(await progress.locator(".pet-progress-list").getAttribute("tabindex"), "0");
  assert.deepEqual(await untranslated(progress), []);
  await progress.locator('.pet-progress-table [data-pet-task-lifecycle="t-813"]').click();
  const modal = progress.locator("dialog.pet-lifecycle-dialog");
  await modal.getByText("Message from the pet").waitFor();
  assert.match(await modal.innerText(), /How to unblock[\s\S]*Reserve a bench/);
  assert.equal(await modal.locator("img, script").count(), 0);
  assert.deepEqual(await untranslated(progress), []);
  await progress.keyboard.press("Escape");
  const standalone = progress.locator("#pet-desk-needs");
  const repaintProgress = async () => {
    await progress.evaluate(() => {
      document.querySelector("#pet-progress-table").dataset.progressProbe = "old";
      window.__emit("task_status_changed");
    });
    await progress.waitForFunction(() => !document.querySelector("#pet-progress-table[data-progress-probe]"));
  };
  await standalone.locator("[data-pet-desk-approve]").click();
  await repaintProgress();
  assert.equal(await standalone.locator("[data-pet-desk-confirm-yes]:focus").count(), 1);
  await standalone.locator("[data-pet-desk-confirm-yes]").click();
  await progress.waitForFunction(() => window.__resolves.some(row => row.decision === "approve"));
  await standalone.locator("[data-pet-desk-reject]").click();
  await standalone.locator("[data-pet-desk-reject-reason]").fill("wait for owner input");
  await progress.evaluate(() => {
    document.querySelector("#pet-progress-footer").open = true;
    document.querySelector(".pet-progress-list").scrollTop = 200;
    document.querySelector("#pet-progress-table").dataset.progressProbe = "old";
    window.__emit("task_status_changed");
  });
  await progress.waitForFunction(() => !document.querySelector("#pet-progress-table[data-progress-probe]"));
  assert.equal(await progress.locator("#pet-progress-footer").getAttribute("open"), "");
  assert.equal(await progress.locator(".pet-progress-list").evaluate(el => el.scrollTop), 200);
  assert.equal(await standalone.locator("[data-pet-desk-reject-reason]:focus").inputValue(), "wait for owner input");
  await standalone.locator("[data-pet-desk-reject-confirm]").click();
  await progress.waitForFunction(() => window.__resolves.some(row => row.decision === "reject" && row.note === "wait for owner input"));
  await progress.locator('[data-pet-desk-continue="t-790"]').click();
  await repaintProgress();
  assert.equal(await progress.locator('[data-pet-desk-send="t-790"]:focus').count(), 1);
  await progress.locator('[data-pet-desk-send="t-790"]').click();
  await progress.waitForFunction(() => window.__continueWrites.length === 1);
  await progress.locator('[data-pet-desk-stalled="t-790"]').waitFor({state:"detached"});
  await progress.locator("#pet-progress-toggle").click();
  assert.equal(await progress.locator(".pet-progress-table [data-pet-watch-task]").count(), 0);
  for (const [section, control, method] of [["unfollowed", "follow", "POST"], ["follows", "ignore","PATCH"]]) {
    await progress.locator(`#pet-overview-${section} [data-pet-watch-${control}][data-pet-watch-task="t-813"]`).click();
    await progress.waitForFunction(expected => window.__watchWrites?.some(([verb,id]) => verb === expected && id === "t-813"), method);
  }
  await progress.locator('[data-pet-workbench-tab="records"]').click();
  await progress.locator("#pet-record-tasks").waitFor();
  assert.equal(await progress.locator(".pet-record-section h3").first().innerText(), "Recent activity");
  assert.equal(await progress.locator('#pet-record-toc-nav [data-pet-record-group]').first().getAttribute("data-pet-record-group"), "tasks");
  assert.equal(await progress.locator("#pet-record-tasks .pet-follow-list").count(), 0);
  assert.equal(await progress.locator("#pet-record-tasks .pet-recent-table").count(), 1);
  await progress.locator('#pet-record-tasks [data-pet-watch-follow][data-pet-watch-task="t-801"]').click();
  await progress.waitForFunction(() => window.__watchWrites?.some(([method,id]) => method === "POST" && id === "t-801"));

  const progressShots = process.env.AHA_PET_PROGRESS_SCREENSHOT_DIR;
  if (progressShots) {
    assert.ok(process.env.AHA_PET_PROGRESS_FONT_DIR, "Chinese screenshots need the scratch font package");
    await mkdir(progressShots, {recursive: true});
    const setupChinese = async (width, height) => {
      await progress.setViewportSize({width,height});
      await openOverview(progress, "?desk=progress&language=zh-CN");
      for (const weight of [400,700]) await progress.addStyleTag({url: url + `/qa-font/${weight}.css`});
      await progress.addStyleTag({content:'body,button {font-family:"Noto Sans SC",sans-serif!important}'});
      await progress.evaluate(async () => {
        await document.fonts.load('400 13px "Noto Sans SC"', "宠物工作台");
        await document.fonts.ready;
      });
      await progress.waitForFunction(() => document.querySelector("[data-pet-progress-week]")?.textContent);
    };
    await setupChinese(1920,912);
    await progress.screenshot({path:resolve(progressShots,"progress-1920x912.png")});
    await progress.locator("#pet-progress-toggle").click();
    await progress.screenshot({path:resolve(progressShots,"progress-expanded-1920x912.png")});
    await setupChinese(1100,640);
    await progress.screenshot({path:resolve(progressShots,"progress-1100x640.png")});
  }
  // Step eight footer. Keep these fixtures local to the footer checks.
  const footerPage = await browser.newPage({viewport:{width:1920,height:1080},locale:"en-US"});
  footerPage.on("pageerror", error => errors.push(error.message));
  const footer = footerPage.locator("#pet-progress-footer");
  const footerToggle = footer.locator("summary");
  const petSide = footer.locator("#pet-desk-pet");
  const weekSide = footer.locator("#pet-desk-insights");
  const petScroll = petSide.locator(".pet-desk-scroll");
  const openFooter = async (mode, lang = "en-US") => {
    await openOverview(footerPage, "?desk=" + mode + "&language=" + lang);
    await footerToggle.click();
    await weekSide.locator(".pet-week-grid").waitFor();
  };
  const checkFooterLayout = async (label, scrollExpected) => {
    const layout = await footer.evaluate(el => {
      const workspace = document.querySelector(".workspace");
      const doc = document.scrollingElement;
      const card = id => {
        const section = el.querySelector(id);
        const box = section.getBoundingClientRect();
        const scroll = section.querySelector(".pet-desk-scroll");
        return {x:box.x,y:box.y,w:box.width,h:box.height,overflow:scroll ? scroll.scrollHeight-scroll.clientHeight : 0};
      };
      const box = el.getBoundingClientRect();
      const collapse = el.querySelector(".pet-progress-collapse").getBoundingClientRect();
      const wakes = el.querySelector(".pet-week-grid li:last-child strong");
      return {left:card("#pet-desk-pet"),right:card("#pet-desk-insights"),bottom:box.bottom,
        rightGutter:box.right-Math.max(collapse.right,card("#pet-desk-insights").x+card("#pet-desk-insights").w),
        countFits:wakes.getBoundingClientRect().height<=parseFloat(getComputedStyle(wakes).lineHeight)+1,
        page:doc.scrollHeight-doc.clientHeight,workspace:workspace.scrollHeight-workspace.clientHeight,
        horizontal:doc.scrollWidth-doc.clientWidth,
        firstTask:(() => {
          const list = document.querySelector("#pet-progress-table .pet-progress-list").getBoundingClientRect();
          const first = document.querySelector("#pet-progress-table .pet-progress-list > *")?.getBoundingClientRect();
          return !first || (first.top>=list.top-1 && first.bottom<=list.bottom+1);
        })()};
    });
    assert.ok(layout.firstTask, label+" keeps one whole task in the progress table");
    assert.ok(Math.abs(layout.left.y-layout.right.y)<=1, label+" card tops align");
    assert.ok(Math.abs(layout.left.w/layout.right.w-1.5)<.03, label+" 3:2");
    assert.ok(layout.page<=1 && layout.workspace<=1 && layout.horizontal<=1 && layout.bottom<=await footerPage.evaluate(()=>innerHeight)+1, label+" one screen");
    assert.ok(layout.rightGutter>=64, label+" keep the pet corner clear");
    assert.ok(layout.countFits, label+" keep the wake count on one line");
    if(scrollExpected) assert.ok(layout.left.overflow>20, label+" scroll inside pet card");
  };
  for (const [width,height] of [[1920,1080],[1440,900],[1280,720],[1100,640]]) {
    await footerPage.setViewportSize({width,height});
    for (const mode of ["footerEmpty","footerFew","footerLong"]) {
      await openFooter(mode);
      await checkFooterLayout(width+"×"+height+" "+mode,mode==="footerLong");
      assert.equal(await footer.locator(".pet-progress-summary:visible").count(),0);
      assert.equal(await footer.locator(".pet-desk-reply:not(.pet-side-sweep)").count(),0);
      assert.equal(await petSide.locator(".pet-side-sweep").count(),mode==="footerEmpty" ? 0 : 1);
      assert.equal(await petSide.locator(".pet-desk-ledger-group").count(),mode==="footerEmpty" ? 0 : mode==="footerFew" ? 3 : 1);
      assert.equal(await petSide.locator(".pet-ledger-entry").count(),mode==="footerEmpty" ? 0 : mode==="footerFew" ? 2 : 15);
    }
  }
  await openFooter("footerFew");
  assert.match(await petSide.locator(".pet-ledger-entry").first().innerText(),/Waiting[\s\S]+Win10[\s\S]+2026-09-03[\s\S]+新机器/);
  assert.doesNotMatch(await petSide.locator(".pet-ledger-entry").first().innerText(),/\|/);
  await assertLedgerInline(petSide.locator(".pet-ledger-entry").first());
  assert.match(await petSide.locator(".pet-desk-ledger li[data-i18n-ignore]").innerText(),/无法拆分的旧条目 <script>/);
  assert.ok((await petSide.locator(".pet-side-sweep").innerText()).startsWith("Last check"));
  assert.equal(await petSide.locator("img,script").count(),0);
  assert.deepEqual(await untranslated(footerPage),[]);
  assert.deepEqual(await weekSide.locator(".pet-week-grid li > strong").allTextContents(),["283","61","17","1497"]);
  assert.equal(await weekSide.locator(".pet-week-extras").innerText(),"Ideas: 1");
  assert.equal(await weekSide.locator(".pet-week-wake-tokens").innerText(),"About 50k tokens");
  assert.match(await weekSide.locator(".pet-week-outcomes").textContent(),/approved 29 · rejected 22 · cancelled 9 · still waiting 1/);
  assert.match(await weekSide.locator(".pet-week-grid li").nth(3).innerText(),/273 with nothing to move/);
  assert.equal(await weekSide.locator("header .pet-desk-insights-range").count(),1);
  await footerToggle.focus();
  // Header jump, both scroll regions, and the ledger link are reachable.
  const visited = await (async () => {
    const values = [];
    for(let n=0;n<4;n++) {
      await footerPage.keyboard.press("Tab");
      values.push(await footerPage.evaluate(()=>[
        document.activeElement?.dataset.petOverviewJump,
        document.activeElement?.getAttribute("aria-labelledby"),
        document.activeElement?.id,
        document.activeElement?.getAttribute("href"),
      ].filter(Boolean).join(" ")));
    }
    return values;
  })();
  assert.deepEqual(visited,["records","pet-desk-pet-title","https://example.com","pet-desk-insights-title"]);
  assert.match(await petSide.locator(".pet-sweep-markdown").innerText(),/完整巡检尾句/);
  await footerToggle.click();
  assert.equal(await footer.locator(".pet-progress-summary:visible").count(),2);
  assert.match(await footer.locator("[data-pet-progress-week]").textContent(),/283/);

  await openFooter("footerLong");
  assert.match(await petSide.locator(".pet-ledger-empty").textContent(),/No pending corrections · No agenda items/);
  await petScroll.focus();
  await footerPage.keyboard.press("PageDown");
  await footerPage.waitForFunction(()=>document.querySelector("#pet-desk-pet .pet-desk-scroll").scrollTop>0);
  // The three watch lists sit between the progress table and this footer.
  // While the footer is open they step aside so the table keeps its room,
  // and they come back when it closes.
  const stripState = () => footer.evaluate(el=>{
    const lists = el.previousElementSibling;
    return {isStrip:lists?.classList.contains("pet-desk-follows"),columns:lists?.querySelectorAll(":scope > .pet-follow-list").length,
      height:Math.round(lists?.getBoundingClientRect().height ?? -1)};
  });
  let strip = await stripState();
  assert.ok(strip.isStrip && strip.columns===3, "the watch lists sit right above the footer");
  assert.equal(strip.height,0,"an open footer hides the watch lists");
  await checkFooterLayout("with the watch lists stepping aside",true);
  await footerToggle.click();
  strip = await stripState();
  assert.ok(strip.height>40,"the watch lists return when the footer closes");
  await footerToggle.click();
  await weekSide.locator(".pet-week-grid").waitFor();

  await footerPage.setViewportSize({width:1920,height:1080});
  await openFooter("footerDigest");
  await footerPage.addScriptTag({url:url+"/assets/assistant/ui-scale.js"});
  const dimensionsAtScale = scale => footer.evaluate((el, scale)=>{
    const box = el.getBoundingClientRect();
    const children = [...el.querySelectorAll(".pet-progress-foot-body > section")].map(section => section.getBoundingClientRect());
    return [box, ...children].flatMap(rect=>[rect.x,rect.y,rect.width,rect.height].map(value=>value/scale));
  },scale);
  const expectedFooter = await dimensionsAtScale(1);
  for(const [width,height,scale] of [[2560,1440,4/3],[3840,2160,2]]) {
    await footerPage.setViewportSize({width,height});
    await footerPage.waitForFunction(value=>Math.abs(+document.documentElement.style.getPropertyValue("--ui-scale")-value)<.001,scale);
    const actual = await dimensionsAtScale(scale);
    assert.ok(actual.every((value,i)=>Math.abs(value-expectedFooter[i])<=3), JSON.stringify({expectedFooter,actual}));
  }

  const footerShots = process.env.AHA_PET_FOOTER_SCREENSHOT_DIR;
  if (footerShots) {
    await mkdir(footerShots,{recursive:true});
    await footerPage.setViewportSize({width:1920,height:1080});
    await openFooter("footerDigest","zh-CN");
    await footerPage.screenshot({path:resolve(footerShots,"footer-expanded-1920x1080.png")});
    await footerToggle.click();
    await footerPage.screenshot({path:resolve(footerShots,"footer-collapsed-1920x1080.png")});
    await openFooter("footerEmpty","zh-CN");
    await footerPage.screenshot({path:resolve(footerShots,"footer-empty-1920x1080.png")});
    await footerPage.setViewportSize({width:1100,height:640});
    await openFooter("footerDigest","zh-CN");
    await footerPage.screenshot({path:resolve(footerShots,"footer-expanded-1100x640.png")});
  }
  await footerPage.close();
  await progress.close();

  // Step seven covers the selected pane, deep links, the reused settings form,
  // and scroll geometry with content that exceeds a viewport.
  const phasePage = await browser.newPage({viewport:{width:1920,height:912},locale:"en-US"});
  phasePage.on("pageerror", error => errors.push(error.message));
  const phaseGroups = ["tasks","approvals","corrections","judgment","promises","worklog"];
  const phaseURL = (mode, hash, language = "en-US") => url + "/?phase7=" + mode + "&language=" + language + "#" + hash;
  const route = group => "pet-workbench?tab=records&group=" + group;
  const phaseGroup = async key => {
    await phasePage.locator('[data-pet-record-group="' + key + '"]').click();
    await phasePage.locator("#pet-record-" + key).waitFor();
  };
  await phasePage.goto(phaseURL("big", route("tasks")), {waitUntil:"domcontentloaded"});
  await phasePage.locator("#pet-record-tasks").waitFor();
  assert.equal(await phasePage.locator("[data-pet-record-count]").count(), 7);
  await phasePage.locator('[data-pet-record-group="tasks"]').focus();
  await phasePage.keyboard.press("ArrowDown");
  assert.equal(await phasePage.locator('[data-pet-record-group="approvals"]:focus').count(), 1);
  await phasePage.keyboard.press("Enter");
  await phasePage.locator("#pet-record-approvals").waitFor();
  assert.equal(new URL(phasePage.url()).hash, "#" + route("approvals"));
  await phasePage.reload();
  await phasePage.locator("#pet-record-approvals").waitFor();
  await phaseGroup("judgment");
  await phasePage.goBack();
  await phasePage.locator("#pet-record-approvals").waitFor();
  await phasePage.goForward();
  await phasePage.locator("#pet-record-judgment").waitFor();
  for (const old of ["approvals","ideas"]) {
    await phasePage.goto(phaseURL("big", "pet-workbench?tab=" + old));
    await phasePage.locator("#pet-record-approvals").waitFor();
    assert.equal(new URL(phasePage.url()).hash, "#" + route("approvals"));
  }
  await phasePage.locator('[data-pet-approval-open="phase7-1"]').focus();
  await phasePage.keyboard.press("Enter");
  await phasePage.locator("dialog.pet-approval-detail-dialog[open]").waitFor();
  await phasePage.keyboard.press("Escape");
  await phasePage.locator("dialog.pet-approval-detail-dialog").waitFor({state:"detached"});
  await phasePage.locator('[data-pet-record-approval-row]').first().locator("td").first().click();
  await phasePage.locator("dialog.pet-approval-detail-dialog[open]").waitFor();
  await phasePage.keyboard.press("Escape");
  const rows = phasePage.locator(".pet-record-approval-table tbody tr");
  assert.equal(await phasePage.locator(".pet-record-approval-table thead th").count(), 7);
  assert.match(await rows.first().locator("td").nth(4).innerText(), /^20 min$/);
  assert.doesNotMatch(await rows.first().locator("td").nth(4).innerText(), /waiting|waited/i);
  assert.match(await rows.filter({has:phasePage.locator('[data-level="pending"]')}).first().locator("td").nth(4).innerText(), /waiting|waited/i);
  const mixed = rows.filter({hasText:"record_fault"}).first().locator("th");
  assert.equal(await mixed.evaluate(el => getComputedStyle(el).textTransform), "none");
  assert.equal(await mixed.evaluate(el => getComputedStyle(el).fontSize), "14px");
  assert.equal(await mixed.locator("button").evaluate(el => getComputedStyle(el).textAlign), "start");
  assert.match(await mixed.innerText(), /record_fault/);
  assert.equal(await rows.count(), 30);
  await phasePage.locator('[data-pet-load-more="approval"]').click();
  await phasePage.waitForFunction(() => document.querySelectorAll(".pet-record-approval-table tbody tr").length === 60);
  await phaseGroup("judgment");
  const principle = phasePage.locator('[data-pet-record-file="principles.md"]');
  await principle.focus();
  await phasePage.keyboard.press("Enter");
  assert.equal(await principle.getAttribute("aria-pressed"), "true");
  const editor = phasePage.locator(".pet-record-document");
  await editor.locator("[data-pet-doc-edit]").click();
  await editor.locator("textarea").fill("temporary note");
  await phasePage.evaluate(() => window.__docFailure = true);
  await editor.locator("button.primary").click();
  await editor.getByText("Document save rejected").waitFor();
  await editor.getByRole("button",{name:"Cancel",exact:true}).click();
  assert.match(await editor.locator(".pet-document-markdown").innerText(), /做事准则/);
  await phasePage.evaluate(() => window.__docFailure = false);
  await editor.locator("[data-pet-doc-edit]").click();
  await editor.locator("button.primary").click();
  await phasePage.waitForFunction(() => window.__savedDocs?.includes("principles.md"));
  await editor.locator(".pet-document-markdown").waitFor();
  await phaseGroup("worklog");
  const date = phasePage.locator('[data-pet-record-date="2026-11-25"]');
  await date.focus();
  await phasePage.keyboard.press("Enter");
  assert.equal(await date.getAttribute("aria-pressed"), "true");

  const size = () => phasePage.evaluate(() => {
    const doc = document.scrollingElement, space = document.querySelector(".workspace");
    return [doc.scrollHeight-doc.clientHeight, doc.scrollWidth-doc.clientWidth, space.scrollHeight-space.clientHeight, space.scrollWidth-space.clientWidth];
  });
  const fullScreen = async (width,height,label) => {
    const overflow = await size();
    assert.ok(overflow.every(value => value <= 1), width + "x" + height + " " + label + " overflow " + overflow);
  };
  for (const [width,height] of [[1920,912],[1440,900],[1366,768],[1100,640]]) {
    await phasePage.setViewportSize({width,height});
    for (const key of phaseGroups) {
      await phaseGroup(key);
      if (key === "approvals") {
        assert.equal(await rows.count(), 60);
        const canScroll = await phasePage.locator(".pet-record-scroll").evaluate(el => {
          el.scrollTop = 25;
          const moved = el.scrollTop > 0;
          el.scrollTop = 0;
          return moved && el.scrollHeight > el.clientHeight;
        });
        assert.equal(canScroll, true, "approval pane owns its scrolling");
      }
      if (key === "judgment") await phasePage.locator('[data-pet-record-file="principles.md"]').click();
      if (key === "worklog") assert.equal(await phasePage.locator("[data-pet-record-date]").count(), 26);
      assert.equal(await phasePage.locator(".pet-record-section").count(), 1);
      await fullScreen(width,height,key);
    }
    await phasePage.locator('[data-pet-workbench-tab="settings"]').click();
    await phasePage.locator("#pet-settings-host #pet-enabled").waitFor();
    assert.equal(await phasePage.locator(".pet-settings-column").count(), 3);
    assert.equal(await phasePage.locator(".pet-settings-column section").count(), 6);
    const firstCard = await phasePage.locator(".pet-settings-column section").first().boundingBox();
    // Not stretched to the column: the card is as tall as its text. With the
    // full sidebar the columns are about 260px wide at 1100px, so the same
    // text wraps onto more lines there.
    assert.ok(firstCard && firstCard.height < (width === 1100 ? 240 : 170), `${width}x${height}: small cards keep their content height (${JSON.stringify(firstCard)})`);
    assert.equal(await phasePage.locator("#pet-settings-back").isVisible(), false);
    await fullScreen(width,height,"settings");
    const bar = await phasePage.locator(".assistant-settings-foot").boundingBox();
    assert.ok(bar && bar.y + bar.height <= height, "save bar stays in viewport");
    if (width === 1920) {
      const cardBottom = await phasePage.locator(".pet-settings-column section")
        .evaluateAll(cards => Math.max(...cards.map(card => card.getBoundingClientRect().bottom)));
      assert.ok(bar.y - cardBottom < 24, "unused height stays below the save bar");
    }
    await phasePage.locator('[data-pet-workbench-tab="records"]').click();
    await phasePage.locator(".pet-record-toc").waitFor();
  }
  await phasePage.setViewportSize({width:390,height:844});
  await phaseGroup("approvals");
  const narrow = await size();
  assert.ok(narrow[0] > 0 || narrow[2] > 0, "the narrow view can page-scroll");
  assert.ok(narrow[1] <= 1 && narrow[3] <= 1, "narrow approval table fits without overflow: " + narrow);
  await phasePage.locator('[data-pet-workbench-tab="settings"]').click();
  await phasePage.locator("#pet-settings-save").waitFor();
  const narrowSettings = await size();
  assert.ok((narrowSettings[0] > 0 || narrowSettings[2] > 0) && narrowSettings[1] <= 1 && narrowSettings[3] <= 1, "single-column phone settings fit: " + narrowSettings);
  await phasePage.setViewportSize({width:1440,height:900});
  const saveSettings = phasePage.locator("#pet-settings-save"), cancelSettings = phasePage.locator("#pet-settings-cancel");
  await phasePage.waitForFunction(() => document.querySelector("#pet-idle-minutes")?.value === "5");
  assert.equal(await saveSettings.isDisabled(), true);
  assert.equal(await cancelSettings.isDisabled(), true);
  assert.deepEqual(await phasePage.locator("#pet-settings-host [id^=pet-allow-]").evaluateAll(inputs => inputs.map(input => input.id)),
    ["pet-allow-view-tasks","pet-allow-message-tasks","pet-allow-delegate-answers","pet-allow-create-tasks","pet-allow-create-workspaces",
      "pet-allow-manage-models","pet-allow-manage-knowledge","pet-allow-manage-channels","pet-allow-manage-system"]);
  for (const id of ["pet-enabled","pet-chat-model","pet-model-source-host","pet-idle-minutes","pet-hourly-limit","pet-free-daily-turns",
    "pet-free-used","pet-quiet-enabled","pet-quiet-start","pet-quiet-end","pet-character-options","pet-brain-status","pet-brain-trigger","pet-reset-open"]) {
    assert.equal(await phasePage.locator("#pet-settings-host #" + id).count(),1,id);
  }
  await phasePage.locator("#pet-quiet-enabled").focus();
  await phasePage.keyboard.press("Space");
  assert.equal(await phasePage.locator("#pet-quiet-start").isDisabled(), true);
  await phasePage.keyboard.press("Space");
  assert.equal(await phasePage.locator("#pet-quiet-start").isDisabled(), false);
  await phasePage.locator("#pet-allow-message-tasks").uncheck();
  assert.equal(await phasePage.locator("#pet-allow-delegate-answers").isDisabled(), true);
  await phasePage.getByText("Turn on task messaging first.").waitFor();
  await phasePage.locator("#pet-idle-minutes").fill("9");
  assert.equal(await phasePage.locator("#pet-settings-draft").innerText(), "Unsaved changes: 2");
  await cancelSettings.click();
  assert.equal(await phasePage.locator("#pet-idle-minutes").inputValue(), "5");
  assert.equal(await phasePage.locator("#pet-allow-message-tasks").isChecked(), true);
  assert.equal(await phasePage.locator("#pet-allow-delegate-answers").isDisabled(), false);
  await phasePage.locator("#pet-allow-delegate-answers").uncheck();
  await phasePage.evaluate(() => window.__settingsFailure = true);
  await saveSettings.click();
  await phasePage.getByText("Settings rejected").waitFor();
  assert.equal(await phasePage.locator("#pet-allow-delegate-answers").isChecked(), false);
  await phasePage.evaluate(() => window.__settingsFailure = false);
  await saveSettings.click();
  await phasePage.getByText("Settings saved.").waitFor();
  assert.equal(await phasePage.evaluate(() => window.__settingsWrites[0].allow_delegate_answers), false);
  assert.equal(await saveSettings.isDisabled(), true);
  await phasePage.locator("#pet-brain-trigger").click();
  await phasePage.waitForFunction(() => window.__brainCalls > 0);
  await phasePage.locator("#pet-reset-open").click();
  assert.equal(await phasePage.locator("#pet-reset-execute").isDisabled(), true);
  await phasePage.locator("#pet-reset-confirm").fill("重置宠物");
  await phasePage.locator("#pet-reset-execute").click();
  await phasePage.waitForFunction(() => window.__resetWrites.some(item => item.confirm === "重置宠物"));
  await phasePage.goto(phaseURL("advanced", "pet-settings"), {waitUntil:"domcontentloaded"});
  await phasePage.locator(".pet-settings-page #pet-settings-back").waitFor();
  await phasePage.locator(".pet-settings-page #pet-settings-back").click();
  await phasePage.locator(".pet-settings-page").waitFor({state:"detached"});

  for (const key of phaseGroups) {
    await phasePage.goto(phaseURL("loading", route(key)), {waitUntil:"domcontentloaded"});
    await phasePage.locator("#pet-workbench-body").getByText("Loading…",{exact:true}).waitFor();
    await phasePage.goto(phaseURL("fail", route(key)), {waitUntil:"domcontentloaded"});
    await phasePage.locator("[data-pet-workbench-retry]").waitFor();
    await phasePage.goto(phaseURL("empty", route(key)), {waitUntil:"domcontentloaded"});
    await phasePage.locator("#pet-record-" + key).waitFor();
    assert.equal(await phasePage.locator(".pet-record-section").count(),1);
    for (const empty of ({
      tasks:["No recent activity"],approvals:["No approvals yet"],corrections:["You have not corrected"],
      judgment:["No core"],promises:["No core"],worklog:["No work"],
    })[key]) {
      await phasePage.locator(".pet-record-scroll").getByText(new RegExp(empty,"i")).first().waitFor();
    }
  }

  await phasePage.goto(phaseURL("paging", route("worklog")), {waitUntil:"domcontentloaded"});
  await phasePage.locator('[data-pet-load-more="worklog"]').click();
  await phasePage.waitForFunction(() => document.querySelectorAll("[data-pet-record-date]").length === 31);

  const recordShots = process.env.AHA_PET_RECORDS_SCREENSHOT_DIR;
  if (recordShots) {
    await mkdir(recordShots,{recursive:true});
    const snap = async (width,height,key) => {
      await phasePage.setViewportSize({width,height});
      await phasePage.goto(phaseURL("big", key === "settings" ? "pet-workbench?tab=settings" : route(key), "zh-CN"), {waitUntil:"domcontentloaded"});
      await phasePage.locator(key === "settings" ? "#pet-settings-save" : ("#pet-record-" + key)).waitFor();
      if (key === "corrections") await phasePage.locator(".pet-record-correction").first().waitFor();
      if (key === "promises") await phasePage.locator(".pet-record-ledger-counts").first().waitFor();
      if (key === "approvals") await phasePage.locator(".pet-record-approval-table").waitFor();
      if (key === "settings") await phasePage.locator("#pet-idle-minutes").fill("6");
      await phasePage.evaluate(() => document.fonts.ready);
      await phasePage.screenshot({path:resolve(recordShots,key+"-"+width+"x"+height+".png")});
    };
    for (const key of [...phaseGroups,"settings"]) await snap(1920,912,key);
    for (const key of ["approvals","settings"]) await snap(1100,640,key);
  }
  await phasePage.close();
  assert.deepEqual(errors, [], `page errors: ${errors.join(" | ")}`);
  console.log("pet desk browser checks passed");
  }
  }
} finally {
  await browser?.close();
  server.close();
}
