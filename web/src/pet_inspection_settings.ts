import {currentLocale, t} from "./i18n.js";
import type {OwnerAssistantView} from "./types.js";

const copy = {
  "zh-CN": {
    mode: "唤醒模式", auto: "自动（推荐）", scheduled: "定时",
    autoHelp: "系统按间隔巡检。有待办或还有自由时间时才唤醒宠物，其余巡检只更新对话中的状态卡。",
    scheduledHelp: "每到巡检间隔就唤醒宠物。没有待办时优先使用自由时间额度。",
    checking: "正在巡检…", skipped: "巡检正常，已跳过模型唤醒。", submitted: "已请求唤醒，等待宠物处理。",
  },
  "en-US": {
    mode: "Wake mode", auto: "Auto (recommended)", scheduled: "Scheduled",
    autoHelp: "The server checks on schedule and wakes the pet for pending work or available free time. Other checks update a card in the conversation.",
    scheduledHelp: "Wake the pet at every inspection interval. If there is no pending work, available free time comes first.",
    checking: "Checking…", skipped: "Inspection passed. Model wake skipped.", submitted: "Wake requested. Waiting for the pet.",
  },
};

export function inspectionSettingsCopy() {
  return copy[currentLocale()];
}

function renderPetWakeMode(): string {
  const label = inspectionSettingsCopy();
  return `<label class="assistant-settings-field">
    ${label.mode}
    <select id="pet-wake-mode" aria-describedby="pet-wake-mode-help">
      <option value="auto">${label.auto}</option>
      <option value="scheduled">${label.scheduled}</option>
    </select>
  </label>
  <p class="assistant-settings-note" id="pet-wake-mode-help"></p>`;
}

export function renderPetInspectionSettings(): string {
  return `<h3>${t("pet.settings.inspect")}</h3>
${renderPetWakeMode()}
<div class="pet-budget-grid">
  <label class="assistant-settings-field">空闲触发（分钟，最低 5 分钟复盘）<input id="pet-idle-minutes" type="number" min="1" max="120"></label>
  <label class="assistant-settings-field">每小时上限（次，0=不限）<input id="pet-hourly-limit" type="number" min="0" max="60"></label>
  <label class="assistant-settings-field">每日自由活动（次，0=关闭）<input id="pet-free-daily-turns" type="number" min="0" max="48"><small id="pet-free-used"></small></label>
  <label class="assistant-settings-switch"><input type="checkbox" id="pet-quiet-enabled"><span><b>启用安静时段</b><small>关闭后任何时间都可能自主互动</small></span></label>
  <label class="assistant-settings-field">免打扰开始（点）<input id="pet-quiet-start" type="number" min="0" max="23"></label>
  <label class="assistant-settings-field">免打扰结束（点）<input id="pet-quiet-end" type="number" min="0" max="23"></label>
</div>
<div class="pet-settings-inspect"><button type="button" id="pet-brain-trigger" class="assistant-settings-trigger">${t("pet.settings.inspectNow")}</button>
<p id="pet-brain-status" class="assistant-settings-note" role="status">正在读取…</p>
<div id="pet-settings-sweep" data-i18n-ignore class="assistant-settings-note pet-document-markdown markdown-body" hidden></div></div>`;
}

export function petInspectionStatus(view: OwnerAssistantView, lastPetBrain: number, quiet: boolean): string {
  const idleMs = Math.max(1, Number(view.assistant.pet_idle_minutes) || 5) * 60_000;
  const serverLast = Date.parse(view.pet_last_brain_at || "");
  const last = Math.max(serverLast || 0, lastPetBrain);
  const serverNext = Date.parse(view.pet_next_brain_at || "");
  const next = serverNext > 0 ? serverNext : last + idleMs;
  const nextText = next > Date.now() ? new Date(next).toLocaleTimeString([], {hour: "2-digit", minute: "2-digit"}) : "等待下一次检查";
  const budget = view.pet_brain_runs ?? 0;
  const limit = view.assistant.pet_hourly_limit ?? 6;
  const hourly = limit === 0 ? `${budget} 次（不限）` : `${budget}/${limit}`;
  return `上次：${last ? new Date(last).toLocaleString() : "尚未运行"} · 下次预计：${nextText} · 本小时 ${hourly}${quiet ? " · 当前安静时段" : ""}`;
}
