import {createLatestLoader, layoutPixels, layoutRect, layoutViewportWidth, layoutViewportHeight} from "./ui_helpers.js";
import {api} from "./api.js";
import {renderMarkdown} from "./markdown.js";
import {t, tr} from "./i18n.js";
import {icon} from "./icons.js";
import {computeSpeechBubblePlacement} from "./pet_bubble.js";
import {isPetNoCharacter, PET_NO_CHARACTER, shouldRenderPetAvatar} from "./pet_character.js";
import {createPetNavigationClaimer} from "./pet_navigation.js";
import type {ModelSourceSelection} from "./model_source_picker.js";
import type {AgyAccount, AssistantHint, AssistantMessage, AssistantToolEvent, ClaudeAccount, CodexAccount, FallbackModel, Model, OwnerAssistantView, PetBrainAction, PetLayout, PetResetResult, PetState, PetStatePatch, Workspace} from "./types.js";

const PET_SIZE = 64;
const PET_RESET_CONFIRM = "重置宠物";
const HINT_POLL_MS = 15000;
const ROAM_MIN_MS = 6000;
const ROAM_MAX_MS = 12000;
const ROAM_INITIAL_MS = 1800;
const DEFAULT_CHARACTER = "gugugaga";
const HINTS_ENABLED = false;
const PET_POSITION_KEY = "aha2.pet.position.v1";
const PET_QUIET_START = 23;
const PET_QUIET_END = 8;

// The pet's free-time allowance is counted per local day on the server; the
// stored day tells whether the count is today's or a stale one.
export function petFreeUsedLabel(assistant: {pet_free_daily_turns?: number; pet_free_day?: string; pet_free_used?: number}, today = new Date()): string {
  const limit = assistant.pet_free_daily_turns ?? 0;
  if (limit <= 0) return "";
  const day = `${today.getFullYear()}-${String(today.getMonth() + 1).padStart(2, "0")}-${String(today.getDate()).padStart(2, "0")}`;
  const used = assistant.pet_free_day === day ? (assistant.pet_free_used ?? 0) : 0;
  return `今天已用 ${used}/${limit} 次`;
}
type MotionName = "idle" | "walk" | "run" | "jump" | "crouch" | "stand" | "turn" | "happy" | "angry" | "sad" | "joy";

const MOTION_LABELS: Array<[MotionName, string]> = [
  ["walk", "走"], ["jump", "跳"], ["happy", "喜"], ["angry", "怒"],
];

const MOTION_NAMES = new Set<MotionName>(["idle", "walk", "jump", "happy", "angry"]);

interface AssistantCharacter {
  id: string;
  name: string;
  nickname: string;
  description: string;
  kind: "svg" | "image" | "video" | "none";
  svg?: string;
  src?: string;
  headSrc?: string;
  moveSrc?: string;
}

const ASSISTANT_CHARACTERS: AssistantCharacter[] = [
  {id: "gugugaga", name: "咕咕嘎嘎", nickname: "咕咕嘎嘎", description: "3D 原版企鹅娘", kind: "image", src: "/assets/assistant/gugu-3d.png", headSrc: "/assets/assistant/gugu-head.png"},
  {id: "deepseek_fish", name: "DeepSeek 大肥鱼", nickname: "大肥鱼", description: "原版鲸鱼娘", kind: "image", src: "/assets/assistant/fish-3d.png", headSrc: "/assets/assistant/fish-head.png"},
  {id: PET_NO_CHARACTER, name: "无形象", nickname: "小A", description: "隐藏桌面小人，宠物功能照常", kind: "none"},
];

let mounted = false;
let visible = true;
let layer: HTMLDivElement;
let pet: HTMLButtonElement;
let petArt: HTMLElement;
let miniAvatar: HTMLElement;
let characterButton: HTMLButtonElement;
let assistantName: HTMLElement;
let characterMini: HTMLElement;
let characterMenu: HTMLElement;
let characterOptions: HTMLElement;
let motionButton: HTMLButtonElement;
let motionMenu: HTMLElement;
let motionOptions: HTMLElement;
let bubble: HTMLDivElement;
let trailLayer: HTMLElement;
let bubbleTitle: HTMLElement;
let bubbleBody: HTMLElement;
let panel: HTMLElement;
let modelLabel: HTMLElement;
let view: OwnerAssistantView | null = null;
// claudeAccounts is undefined when the account list could not be read; the
// picker then offers the Workspace login only, as before managed accounts.
let petModelContext: {models: Model[]; accounts: CodexAccount[]; claudeAccounts?: ClaudeAccount[]; agyAccounts?: AgyAccount[]; workspaces: Workspace[]} | null = null;
let petModelContextLoading: Promise<void> | null = null;
let petModelPicker: typeof import("./model_source_picker.js") | null = null;

async function loadPetModelPicker(): Promise<typeof import("./model_source_picker.js")> {
  if (petModelPicker) return petModelPicker;
  petModelPicker = await import("./model_source_picker.js");
  return petModelPicker;
}
let hints: AssistantHint[] = [];
let activeHint: AssistantHint | null = null;
let sending = false;
let panelOpen = false;
let petX = 0;
let petY = 0;
let lastInteraction = Date.now();
let hintTimer = 0;
let roamTimer = 0;
let petMoving = false;
let moveRAF = 0;
let motionAnimation: Animation | null = null;
let petState: PetState | null = null;
let cachedCharacter = "";
let characterReady = false;
let applyingRemote = false;
let petSyncTimer = 0;
let pendingPetPatch: PetStatePatch = {};
let lastPetBrain = 0;
let petBrainInFlight = false;
let speechTimer = 0;
let speechTypeTimer = 0;
let speechPageTimer = 0;
let petFrozen = false;
let actionMoveUntil = 0;
const toolEventsByMessage = new Map<string, AssistantToolEvent[]>();
const recentActionKeys = new Map<string, number>();
const rawReplyByMessage = new Map<string, string>();
const noticeMessageIDs = new Set<string>();
const errorMessageIDs = new Set<string>();
let typingMessageID = "";
let messageTypeTimer = 0;
let settingsPanel: HTMLElement;
let settingsEnabled: HTMLInputElement;
let thinkingEl: HTMLElement;
let panelThinkingEl: HTMLElement;
let settingsIdleMinutes: HTMLInputElement;
let inspectionSettings: typeof import("./pet_inspection_settings.js");
let settingsWakeMode: HTMLSelectElement | undefined;
let settingsHourlyLimit: HTMLInputElement;
let settingsFreeDailyTurns: HTMLInputElement;
let settingsFreeUsed: HTMLElement;
let settingsQuietStart: HTMLInputElement;
let settingsQuietEnabled: HTMLInputElement;
let settingsQuietEnd: HTMLInputElement;
let settingsCharacters: HTMLElement;
let settingsChatModel: HTMLInputElement;
let settingsPetModelHost: HTMLElement;
let settingsPetFallbackHost: HTMLElement;
let settingsPetFallbackAdd: HTMLButtonElement;
let settingsBrainStatus: HTMLElement;
let settingsError: HTMLElement;
let settingsAllowViewTasks: HTMLInputElement;
let settingsAllowCreateTasks: HTMLInputElement;
let settingsAllowCreateWorkspaces: HTMLInputElement;
let settingsAllowMessageTasks: HTMLInputElement;
let settingsAllowDelegateAnswers: HTMLInputElement;
let settingsAllowManageModels: HTMLInputElement;
let settingsAllowManageKnowledge: HTMLInputElement;
let settingsAllowManageChannels: HTMLInputElement;
let settingsAllowManageSystem: HTMLInputElement;
let resetOpenButton: HTMLButtonElement;
let resetDialog: HTMLDialogElement;
let resetConfirmInput: HTMLInputElement;
let resetExecuteButton: HTMLButtonElement;
let resetCancelButton: HTMLButtonElement;
let resetCloseButton: HTMLButtonElement;
let resetError: HTMLElement;
let resetRunning = false;
let currentMotionName: MotionName = "idle";
let facing = 1;
let motionIdleTimer = 0;
let roamPausedUntil = 0;
let dragging = false;
let dragMoved = false;
let dragStartX = 0;
let dragStartY = 0;
let dragOriginX = 0;
let dragOriginY = 0;

export function mountAssistant(): void {
  if (mounted) {
    if (layer) layer.hidden = false;
    return;
  }
  if (!document.body) return;
  mounted = true;
  layer = document.createElement("div");
  layer.id = "assistant-layer";
  layer.className = "assistant-layer";
  layer.innerHTML = `
    <aside id="assistant-panel" class="assistant-panel" hidden aria-label="小A 助手">
      <header class="assistant-panel-head">
        <button class="assistant-identity" id="assistant-identity-button" type="button" aria-label="打开宠物设置">
          <span class="assistant-mini-avatar" id="assistant-mini-avatar" aria-hidden="true"></span>
          <span class="assistant-identity-copy"><strong id="assistant-name">小A</strong><small id="assistant-model-name">正在加载模型…</small><span id="assistant-panel-thinking" class="assistant-panel-thinking" hidden><i></i><i></i><i></i></span></span>
        </button>
        <div class="assistant-panel-actions">
          <button id="assistant-motion-button" class="assistant-character-button assistant-motion-button" type="button" aria-label="动作" title="动作">动</button>
          <button id="assistant-character-button" class="assistant-character-button" type="button" aria-label="更换形象" title="更换形象">
            <span id="assistant-character-mini" class="assistant-character-mini" aria-hidden="true"></span>
            <span class="assistant-character-badge" aria-hidden="true">✦</span>
          </button>
          <button id="assistant-close" class="icon-button" type="button" aria-label="收起小A">×</button>
        </div>
      </header>
      <div id="assistant-character-menu" class="assistant-character-menu" hidden>
        <div class="assistant-character-menu-head"><strong>换个形象</strong><small>只改外观，不改能力</small></div>
        <div id="assistant-character-options" class="assistant-character-options"></div>
      </div>
      <div id="assistant-motion-menu" class="assistant-character-menu assistant-motion-menu" hidden>
        <div class="assistant-character-menu-head"><strong>动作</strong><small>模型也可调用</small></div>
        <div id="assistant-motion-options" class="assistant-motion-options"></div>
      </div>
    </aside>
    <div id="assistant-trail" class="assistant-trail" aria-hidden="true"></div>
    <div id="assistant-bubble" class="assistant-bubble" role="status" aria-live="polite" hidden>
      <div class="assistant-bubble-head">
        <strong id="assistant-bubble-title"></strong>
        <span class="assistant-bubble-typing" aria-hidden="true"><i></i><i></i><i></i></span>
      </div>
      <p id="assistant-bubble-body"></p>
      <div class="assistant-bubble-actions">
        <button type="button" data-assistant-hint-open>查看</button>
        <button type="button" data-assistant-hint-dismiss>知道了</button>
      </div>
    </div>
    <button id="assistant-pet" class="assistant-pet" type="button" aria-label="打开小A助手" aria-expanded="false">
      <span class="assistant-pet-shadow" aria-hidden="true"></span>
      <span id="assistant-pet-art" class="assistant-pet-art" aria-hidden="true"></span>
      <span class="assistant-pet-dot" aria-hidden="true"></span>
      <span id="assistant-thinking" class="assistant-thinking" aria-hidden="true"><b>?</b></span>
    </button>
    <div id="assistant-settings" class="assistant-settings" hidden>
      <div class="assistant-settings-card" role="dialog" aria-modal="true" aria-labelledby="assistant-settings-title">
        <header class="assistant-settings-head">
          <strong id="assistant-settings-title">宠物设置</strong>
          <button id="assistant-settings-close" class="icon-button" type="button" aria-label="关闭宠物设置">×</button>
        </header>
        <div class="assistant-settings-body">
          <div class="pet-settings-column">
            <section><h3>${t("pet.settings.pet")}</h3><label class="assistant-settings-switch"><input type="checkbox" id="pet-enabled" aria-describedby="pet-enabled-details"><span><b id="pet-enabled-label"></b><small id="pet-enabled-details"></small></span></label></section>
            <section><h3>形象</h3><div id="pet-character-options" class="pet-character-options"></div></section>
          <section><h3>模型</h3>
            <label class="assistant-settings-field">${tr("运行工作区")}<select id="pet-runtime-workspace"></select></label>
            <p class="assistant-settings-note">${tr("切换工作区时，pet-lab/ 留在原工作区。")}</p>
            <label class="assistant-settings-field">助手聊天模型<input id="pet-chat-model" type="text" readonly aria-describedby="pet-chat-model-help"></label>
            <div id="pet-model-source-host"></div>
            <p class="assistant-settings-note" id="pet-chat-model-help">聊天和自主行为使用同一个模型；下面的「模型来源 / 模型账号」是唯一修改入口。主模型不会自动换成其他来源；需要兜底请配置备用模型。</p>
            <div class="model-fallback-block" id="pet-fallback-models">
              <div class="model-fallback-head"><strong>${tr("备用模型（最多 3 个）")}</strong><button type="button" id="pet-fallback-add">${tr("添加备用模型")}</button></div>
              <p class="assistant-settings-note">${tr("主模型因认证或限速失败时按顺序自动兜底切换，不会改写主模型设置。")}</p>
              <div id="pet-fallback-models-host"></div>
            </div>
          </section>
          </div>
          <div class="pet-settings-column">
            <section id="pet-inspection-settings"></section>
          <section class="assistant-settings-danger"><h3>恢复出厂设置</h3>
            <p class="assistant-settings-note">只清理内置本地宠物 Workspace、Task、工作记录/身份设定、审批与活动记录、聊天记录，并停用本机宠物。宠物项目、同步镜像和其他设备的宠物不受影响；模型、形象和权限设置会保留。</p>
            <button type="button" id="pet-reset-open" class="assistant-settings-trigger danger">恢复出厂设置…</button>
          </section>
          </div>
          <div class="pet-settings-column">
          <section><h3>权限</h3>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-view-tasks"><span><b>查看其他任务信息</b><small>只读巡检；关闭后只能看到汇总数量</small></span></label>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-message-tasks"><span><b>给其他任务发消息</b><small>内部消息显示为 pet；对外渠道仍需审批</small></span></label>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-delegate-answers" aria-describedby="pet-delegate-help pet-delegate-lock"><span><b>${t("pet.settings.delegateLabel")}</b><small id="pet-delegate-help">仅限有明确依据的内部任务决定</small><small id="pet-delegate-lock" hidden>${t("pet.settings.delegateLocked")}</small></span></label>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-create-tasks"><span><b>主动创建/管理任务</b><small>创建、启动、完成、重开、中断和修改普通 AHA Task</small></span></label>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-create-workspaces"><span><b>主动管理项目/Workspace</b><small>创建、修改、删除和检测本地项目及 Workspace</small></span></label>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-manage-models"><span><b>管理模型/Provider</b><small>创建、修改、删除模型/Provider/Env Group；不读取凭据值</small></span></label>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-manage-knowledge"><span><b>管理知识/Skill/Prompt</b><small>提交知识候选、维护 Skill、读取 Prompt；Prompt 修改和删除需要审批</small></span></label>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-manage-channels"><span><b>管理渠道</b><small>查看渠道实例、目的地和联系人；对外发送需要审批</small></span></label>
            <label class="assistant-settings-switch"><input type="checkbox" id="pet-allow-manage-system"><span><b>管理系统设置</b><small>查看安全/代理设置；安全设置修改需要审批</small></span></label>
            <p class="assistant-settings-note">权限变更立即生效，不重置会话；无权限的工具调用会被服务端拒绝。删除 Task/项目/Workspace 会先创建审批，owner 批准后才执行。</p>
          </section>
          </div>
        </div>
        <footer class="assistant-settings-foot">
          <div class="pet-settings-saving"><span id="pet-settings-draft" role="status"></span><span id="pet-settings-saved" role="status"></span>
            <p id="pet-settings-error" class="assistant-settings-error" role="alert" data-i18n-ignore hidden></p></div>
          <button id="pet-settings-back" type="button">返回高级设置</button>
          <button id="pet-settings-cancel" type="button">取消</button>
          <button id="pet-settings-save" type="button" class="primary">保存</button>
        </footer>
      </div>
    </div>
    <dialog id="pet-reset-dialog">
      <div class="dialog-head">
        <h2>确认恢复出厂设置</h2>
        <button id="pet-reset-close" class="icon-button" type="button" aria-label="关闭">×</button>
      </div>
      <div class="dialog-body">
        <p>此操作不可恢复，将清理本机：</p>
        <ul>
          <li>宠物 Workspace 和宠物 Task</li>
          <li>工作记录、身份/原则与开放闭环</li>
          <li>审批、活动、任务关注和宠物聊天记录</li>
        </ul>
        <p class="assistant-settings-note">宠物项目、同步镜像和其他设备的宠物会保留；模型、形象和权限设置也会保留。本机宠物会被停用，重新启用后才会创建新的宠物 Task。</p>
        <label class="assistant-settings-field">请输入“重置宠物”以确认<input id="pet-reset-confirm" type="text" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="重置宠物"></label>
        <p id="pet-reset-error" class="assistant-settings-error" role="alert" data-i18n-ignore hidden></p>
        <div class="dialog-actions">
          <button id="pet-reset-cancel" type="button">取消</button>
          <button id="pet-reset-execute" type="button" class="danger" disabled>确认重置</button>
        </div>
      </div>
    </dialog>`;
  document.body.appendChild(layer);
  pet = layer.querySelector<HTMLButtonElement>("#assistant-pet")!;
  petArt = layer.querySelector<HTMLElement>("#assistant-pet-art")!;
  miniAvatar = layer.querySelector<HTMLElement>("#assistant-mini-avatar")!;
  characterButton = layer.querySelector<HTMLButtonElement>("#assistant-character-button")!;
  assistantName = layer.querySelector<HTMLElement>("#assistant-name")!;
  characterMini = layer.querySelector<HTMLElement>("#assistant-character-mini")!;
  characterMenu = layer.querySelector<HTMLElement>("#assistant-character-menu")!;
  characterOptions = layer.querySelector<HTMLElement>("#assistant-character-options")!;
  motionButton = layer.querySelector<HTMLButtonElement>("#assistant-motion-button")!;
  motionMenu = layer.querySelector<HTMLElement>("#assistant-motion-menu")!;
  motionOptions = layer.querySelector<HTMLElement>("#assistant-motion-options")!;
  settingsPanel = layer.querySelector<HTMLElement>("#assistant-settings")!;
  settingsEnabled = layer.querySelector<HTMLInputElement>("#pet-enabled")!;
  thinkingEl = layer.querySelector<HTMLElement>("#assistant-thinking")!;
  panelThinkingEl = layer.querySelector<HTMLElement>("#assistant-panel-thinking")!;
  settingsCharacters = layer.querySelector<HTMLElement>("#pet-character-options")!;
  settingsChatModel = layer.querySelector<HTMLInputElement>("#pet-chat-model")!;
  settingsPetModelHost = layer.querySelector<HTMLElement>("#pet-model-source-host")!;
  settingsPetFallbackHost = layer.querySelector<HTMLElement>("#pet-fallback-models-host")!;
  settingsPetFallbackAdd = layer.querySelector<HTMLButtonElement>("#pet-fallback-add")!;
  settingsError = layer.querySelector<HTMLElement>("#pet-settings-error")!;
  settingsAllowViewTasks = layer.querySelector<HTMLInputElement>("#pet-allow-view-tasks")!;
  settingsAllowCreateTasks = layer.querySelector<HTMLInputElement>("#pet-allow-create-tasks")!;
  settingsAllowCreateWorkspaces = layer.querySelector<HTMLInputElement>("#pet-allow-create-workspaces")!;
  settingsAllowDelegateAnswers = layer.querySelector<HTMLInputElement>("#pet-allow-delegate-answers")!;
  settingsAllowMessageTasks = layer.querySelector<HTMLInputElement>("#pet-allow-message-tasks")!;
  settingsAllowManageModels = layer.querySelector<HTMLInputElement>("#pet-allow-manage-models")!;
  settingsAllowManageKnowledge = layer.querySelector<HTMLInputElement>("#pet-allow-manage-knowledge")!;
  settingsAllowManageChannels = layer.querySelector<HTMLInputElement>("#pet-allow-manage-channels")!;
  settingsAllowManageSystem = layer.querySelector<HTMLInputElement>("#pet-allow-manage-system")!;
  resetOpenButton = layer.querySelector<HTMLButtonElement>("#pet-reset-open")!;
  resetDialog = layer.querySelector<HTMLDialogElement>("#pet-reset-dialog")!;
  resetConfirmInput = layer.querySelector<HTMLInputElement>("#pet-reset-confirm")!;
  resetExecuteButton = layer.querySelector<HTMLButtonElement>("#pet-reset-execute")!;
  resetCancelButton = layer.querySelector<HTMLButtonElement>("#pet-reset-cancel")!;
  resetCloseButton = layer.querySelector<HTMLButtonElement>("#pet-reset-close")!;
  resetError = layer.querySelector<HTMLElement>("#pet-reset-error")!;
  trailLayer = layer.querySelector<HTMLElement>("#assistant-trail")!;
  trailLayer.style.zIndex = "9";
  bubble = layer.querySelector<HTMLDivElement>("#assistant-bubble")!;
  pet.style.zIndex = "10";
  bubble.style.zIndex = "11";
  bubbleTitle = layer.querySelector<HTMLElement>("#assistant-bubble-title")!;
  bubbleBody = layer.querySelector<HTMLElement>("#assistant-bubble-body")!;
  panel = layer.querySelector<HTMLElement>("#assistant-panel")!;
  panel.style.zIndex = "4";
  modelLabel = layer.querySelector<HTMLElement>("#assistant-model-name")!;
  cachedCharacter = readCachedCharacter();
  characterReady = Boolean(cachedCharacter);
  if (!characterReady) {
    // Do not flash the default character while the saved appearance loads.
    pet.classList.add("character-loading");
    window.setTimeout(markCharacterReady, 2500);
  }
  renderCharacter();
  renderCharacterMenu();
  renderMotionMenu();
  bindEvents();
  // A BFCache restore keeps the page alive and must keep retrying claims; a
  // real unload stops them so no timer outlives the page.
  window.addEventListener("pagehide", event => {
    if (!event.persisted) disposePetNavigation();
  });
  void refreshPetState();
  // Pet events arrive on the page's single global event stream; see handlePetStreamEvent.
  // Autonomy is scheduled by the server; the UI only exposes a manual kick.
  (window as unknown as {AHA2Assistant?: unknown}).AHA2Assistant = {
    play: (name: string, options?: {duration?: number}) => playMotion(name, options),
    list: () => [...MOTION_NAMES],
    moveTo: (x: number, y: number) => positionAt({x, y}),
    brain: (force?: boolean) => maybeRunPetBrain(Boolean(force)),
  };
  positionAtDock(false);
  // mountAssistant runs before the first shell render, so neither the bottom
  // nav nor the lazy page content exists yet. After the boot/route cards are
  // gone, validate the restored point against the real layout: keep a saved
  // position only when it does not cover the heading, toolbar or empty state.
  // Roaming and completed moves persist coordinates, so a stale/old point is
  // common; a blocked one is re-docked and the safe point is saved instead.
  const restoredPosition = restoreLocalPetPosition();
  window.requestAnimationFrame(() => settleInitialDock(0, restoredPosition));
  void refreshAssistant();
  if (HINTS_ENABLED) {
    void refreshHints();
    hintTimer = window.setInterval(() => {
      if (!document.hidden) void refreshHints();
    }, HINT_POLL_MS);
  }
  scheduleRoam(ROAM_INITIAL_MS);
  window.addEventListener("resize", () => {
    if (activeHint) {
      const point = hintPoint(activeHint);
      positionAt(point || dockPoint());
    } else {
      positionAtDock(false);
    }
  });
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) void refreshHints();
  });
}

function setPetFrozen(frozen: boolean): void {
  if (petFrozen === frozen) return;
  petFrozen = frozen;
  if (frozen) {
    if (moveRAF) window.cancelAnimationFrame(moveRAF);
    moveRAF = 0;
    playMotion("idle");
    return;
  }
  scheduleRoam(1200);
}

function scheduleRoam(delay?: number): void {
  window.clearTimeout(roamTimer);
  const wait = delay ?? (ROAM_MIN_MS + Math.random() * (ROAM_MAX_MS - ROAM_MIN_MS));
  roamTimer = window.setTimeout(() => {
    if (visible && !document.hidden && !panelOpen && !activeHint && !sending && !dragging && !petFrozen && Date.now() >= roamPausedUntil && !isPetNoCharacter(currentCharacter().id)) {
      if (Date.now() - lastInteraction >= 1500 && !window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
        positionAt(safePoint());
      }
    }
    scheduleRoam();
  }, wait);
}

export function setAssistantVisible(next: boolean): void {
  if (!mounted || !layer || visible === next) return;
  visible = next;
  layer.hidden = !next;
  if (!next) {
    panelOpen = false;
    panel.hidden = true;
    bubble.hidden = true;
    characterMenu.hidden = true;
    motionMenu.hidden = true;
    activeHint = null;
    return;
  }
  void refreshAssistant();
  void refreshHints();
  scheduleRoam(1200);
}

function bindEvents(): void {
  pet.addEventListener("pointerdown", event => {
    if (event.pointerType === "mouse" && event.button !== 0) return;
    stopPetMove();
    dragging = true;
    dragMoved = false;
    dragStartX = event.clientX;
    dragStartY = event.clientY;
    dragOriginX = petX;
    dragOriginY = petY;
    pet.classList.add("dragging");
    pet.setPointerCapture(event.pointerId);
    lastInteraction = Date.now();
    event.preventDefault();
  });
  pet.addEventListener("pointermove", event => {
    if (!dragging) return;
    const dx = layoutPixels(event.clientX - dragStartX);
    const dy = layoutPixels(event.clientY - dragStartY);
    if (Math.abs(dx) + Math.abs(dy) > 4) dragMoved = true;
    petX = Math.max(4, Math.min(layoutViewportWidth() - PET_SIZE - 4, dragOriginX + dx));
    petY = Math.max(4, Math.min(layoutViewportHeight() - PET_SIZE - 4, dragOriginY + dy));
    pet.style.transform = `translate3d(${petX}px, ${petY}px, 0)`;
    positionBubble();
    lastInteraction = Date.now();
  });
  const endDrag = (event: PointerEvent) => {
    if (!dragging) return;
    dragging = false;
    pet.classList.remove("dragging");
    if (pet.hasPointerCapture(event.pointerId)) pet.releasePointerCapture(event.pointerId);
    lastInteraction = Date.now();
    if (!dragMoved) openPetDestination();
    saveLocalPetPosition();
    scheduleRoam();
  };
  pet.addEventListener("pointerup", endDrag);
  pet.addEventListener("pointercancel", endDrag);
  window.addEventListener("aha:pet-task-thinking", () => notifyPetTaskThinking());
  window.addEventListener("aha:pet-task-reply", event => notifyPetTaskReply(String((event as CustomEvent<string>).detail || "")));
  window.addEventListener("aha:pet-task-idle", () => notifyPetTaskIdle());
  pet.addEventListener("keydown", event => {
    if (event.key === "Enter" || event.key === " ") {
      event.preventDefault();
      openPetDestination();
    }
  });
  layer.querySelector<HTMLButtonElement>("#assistant-close")!.addEventListener("click", () => setPanelOpen(false));
  layer.querySelector<HTMLButtonElement>("[data-assistant-hint-dismiss]")!.addEventListener("click", () => {
    if (activeHint) void dismissHint(activeHint);
  });
  layer.querySelector<HTMLButtonElement>("[data-assistant-hint-open]")!.addEventListener("click", () => {
    if (!activeHint) return;
    if (activeHint.target_type === "task") {
      window.dispatchEvent(new CustomEvent("aha:assistant-open-task", {detail: activeHint.target_id}));
      hideBubble();
    } else {
      setPanelOpen(true);
    }
  });
  characterButton.addEventListener("click", event => {
    event.stopPropagation();
    void openPetSettings();
  });
  layer.querySelector<HTMLButtonElement>("#assistant-identity-button")!.addEventListener("click", event => {
    event.stopPropagation();
    void openPetSettings();
  });
  window.addEventListener("aha:pet-settings", () => { void openPetSettings(); });
  window.addEventListener("aha:accounts-changed", () => {
    void petAccountsChanged().catch(error => console.error("reload pet model catalog failed", error));
  });
  settingsPanel.querySelector("#assistant-settings-close")!.addEventListener("click", closePetSettings);
  settingsPanel.querySelector("#pet-settings-cancel")!.addEventListener("click", renderPetSettings);
  settingsPanel.querySelector<HTMLSelectElement>("#pet-runtime-workspace")!.addEventListener("change", () => {
    capturePetFallbackDraft();
    const selected = petModelPicker?.readModelSourceSelection("pet-model");
    if (selected) {
      renderPetModelPicker({
        source: selected.model_source, modelID: selected.model_id, wireModel: selected.wire_model,
        accountID: selected.model_source === "claude_native"
          ? petModelPicker!.readModelSourceClaudeAccount("pet-model")
          : selected.model_source === "agy_native" ? selected.agy_account_id : selected.codex_account_id,
      });
    }
    renderPetFallbackModels();
  });
  bindPetFallbackControls();
  settingsPanel.addEventListener("input", updatePetSettingsDraft);
  settingsPanel.addEventListener("change", updatePetSettingsDraft);
  settingsPanel.querySelector("#pet-settings-back")!.addEventListener("click", () => {
    closePetSettings();
    window.dispatchEvent(new CustomEvent("aha:open-advanced"));
  });
  settingsPanel.querySelector("#pet-settings-save")!.addEventListener("click", () => { void savePetSettings(); });
  resetOpenButton.addEventListener("click", openPetResetDialog);
  resetConfirmInput.addEventListener("input", syncPetResetButton);
  resetCancelButton.addEventListener("click", closePetResetDialog);
  resetCloseButton.addEventListener("click", closePetResetDialog);
  resetExecuteButton.addEventListener("click", () => { void executePetReset(); });
  resetDialog.addEventListener("cancel", event => {
    if (resetRunning) event.preventDefault();
  });
  settingsCharacters.addEventListener("click", event => {
    const option = (event.target as HTMLElement).closest<HTMLElement>("[data-pet-character]");
    if (!option) return;
    settingsCharacters.querySelectorAll("[data-pet-character]").forEach(item => {
      item.classList.toggle("active", item === option);
      item.setAttribute("aria-pressed", String(item === option));
    });
    updatePetSettingsDraft();
  });
  settingsPanel.addEventListener("pointerdown", event => event.stopPropagation());
  characterOptions.addEventListener("click", event => {
    const option = (event.target as HTMLElement).closest<HTMLElement>("[data-assistant-character]");
    if (!option) return;
    void chooseCharacter(option.dataset.assistantCharacter || "");
  });
  motionButton.addEventListener("click", event => {
    event.stopPropagation();
    renderMotionMenu();
    motionMenu.hidden = !motionMenu.hidden;
    characterMenu.hidden = true;
  });
  motionOptions.addEventListener("click", event => {
    const option = (event.target as HTMLElement).closest<HTMLElement>("[data-assistant-motion]");
    if (!option) return;
    const selected = option.dataset.assistantMotion || "idle";
    if (selected === "walk") positionAt(safePoint());
    else playMotion(selected);
    motionMenu.hidden = true;
  });
  document.addEventListener("pointerdown", event => {
    const target = event.target as HTMLElement;
    if (!characterMenu.hidden && !target.closest("#assistant-character-menu") && !target.closest("#assistant-character-button")) {
      characterMenu.hidden = true;
    }
    if (!motionMenu.hidden && !target.closest("#assistant-motion-menu") && !target.closest("#assistant-motion-button")) {
      motionMenu.hidden = true;
    }
  }, true);
  document.addEventListener("keydown", event => {
    if (event.key !== "Escape") return;
    if (!motionMenu.hidden) {
      event.preventDefault();
      motionMenu.hidden = true;
      return;
    }
    if (!characterMenu.hidden) {
      event.preventDefault();
      characterMenu.hidden = true;
      return;
    }
    if (panelOpen) {
      event.preventDefault();
      setPanelOpen(false);
    }
  });
  document.addEventListener("pointerdown", () => { lastInteraction = Date.now(); }, true);
  document.addEventListener("keydown", () => { lastInteraction = Date.now(); }, true);
}

async function refreshAssistant(): Promise<void> {
  try {
    const result = await api.ownerAssistant();
    view = {assistant: result.assistant, messages: result.messages || [], models: result.models || [], model_name: result.model_name, brain_model_name: result.brain_model_name, tools: result.tools || [],
      pet_model_id: result.pet_model_id, pet_model_source: result.pet_model_source,
      pet_wire_model: result.pet_wire_model, pet_codex_account_id: result.pet_codex_account_id,
      pet_claude_account_id: result.pet_claude_account_id,
      pet_agy_account_id: result.pet_agy_account_id,
      pet_model_name: result.pet_model_name, pet_account_name: result.pet_account_name,
      pet_model_label: result.pet_model_label, pet_model_available: result.pet_model_available,
      pet_model_unavailable_reason: result.pet_model_unavailable_reason,
      pet_workspace_id: result.pet_workspace_id,
      pet_last_brain_at: result.pet_last_brain_at, pet_next_brain_at: result.pet_next_brain_at, pet_brain_runs: result.pet_brain_runs};
    rememberCharacter(view.assistant.character);
    renderCharacter();
    renderCharacterMenu();
    markCharacterReady();
    renderModel();
    // The owner can disable the pet from this or another tab. Apply the stored
    // switch on every load, not only after saving the settings form.
    applyPetEnabled(view.assistant.pet_enabled !== false);
      if (view.models.length === 0 && view.messages.length === 0) {
      appendAssistantNotice("还没有可用于助手的 Provider 模型。请先到模型页配置一个 chat 或 anthropic 模型，我才能回答问题。");
    }
  } catch (error) {
    if (view) {
      appendLocalError("助手加载失败：" + (error instanceof Error ? error.message : String(error)));
    }
  }
}

async function refreshHints(): Promise<void> {
  if (!HINTS_ENABLED || !mounted || !visible || panelOpen) return;
  try {
    const result = await api.assistantHints();
    hints = result.hints || [];
    const next = hints[0] || null;
    if (!next) {
      if (activeHint) hideBubble();
      return;
    }
    if (activeHint && activeHint.kind === next.kind && activeHint.target_id === next.target_id
      && activeHint.title === next.title && activeHint.body === next.body) {
      return;
    }
    showHint(next);
  } catch {
    // Hints are optional; a network failure must never disturb the page.
  }
}

function showHint(hint: AssistantHint): void {
  if (!HINTS_ENABLED) return;
  if (!shouldRenderPetAvatar({
    character: currentCharacter().id,
    petEnabled: view?.assistant.pet_enabled !== false,
    assistantVisible: visible,
  })) return;
  activeHint = hint;
  bubbleTitle.textContent = hint.title;
  bubbleBody.textContent = hint.body;
  bubble.classList.remove("speech", "fade-out", "typing");
  clearBubbleTail();
  bubble.hidden = false;
  pet.classList.add("has-hint");
  const point = hintPoint(hint);
  if (point) positionAt(point);
  positionBubble();
}

function hideBubble(): void {
  activeHint = null;
  clearSpeechTimers();
  bubble.hidden = true;
  bubble.classList.remove("speech", "fade-out", "typing");
  clearBubbleTail();
  const actions = bubble.querySelector<HTMLElement>(".assistant-bubble-actions");
  if (actions) actions.hidden = false;
  pet.classList.remove("has-hint");
  setPetFrozen(false);
  positionAtDock(true);
}

async function dismissHint(hint: AssistantHint): Promise<void> {
  hideBubble();
  try {
    await api.dismissAssistantHint(hint.kind, hint.target_id);
  } catch {
    // Dismiss is best-effort; the hint will return after the server cooldown.
  }
}

function saveLocalPetPosition(): void {
  try {
    localStorage.setItem(PET_POSITION_KEY, JSON.stringify({
      x: Math.max(0, Math.min(1, petX / layoutViewportWidth())),
      y: Math.max(0, Math.min(1, petY / layoutViewportHeight())),
    }));
  } catch {
    // Private mode or a full quota should not break the pet.
  }
}

function restoreLocalPetPosition(): boolean {
  try {
    const raw = localStorage.getItem(PET_POSITION_KEY);
    if (!raw) return false;
    const point = JSON.parse(raw) as {x?: number; y?: number};
    if (typeof point.x !== "number" || typeof point.y !== "number") return false;
    setPetPosition(point.x * layoutViewportWidth(), point.y * layoutViewportHeight());
    return true;
  } catch {
    // Ignore malformed local state and keep the dock position.
    return false;
  }
}

function petModelSelection(): ModelSourceSelection {
  const source = view?.pet_model_source || "";
  return {
    source,
    modelID: view?.pet_model_id || "",
    wireModel: view?.pet_wire_model || "",
    // The picker's account is the one that belongs to the selected source.
    accountID: (source === "claude_native" ? view?.pet_claude_account_id
      : source === "agy_native" ? view?.pet_agy_account_id
        : view?.pet_codex_account_id) || "",
  };
}

// Opening pet settings and an account refresh can both reload the catalog; a
// slower older read must not overwrite the newer one.
const loadLatestPetModelContext = createLatestLoader(
  () => Promise.all([
    loadPetModelPicker(), api.models(), api.codexAccounts(), api.workspaces(),
    api.claudeAccounts().then(result => result.accounts || [], () => undefined),
    api.agyAccounts().then(result => result.accounts || [], () => undefined),
  ]),
  ([picker, models, accounts, workspaces, claudeAccounts, agyAccounts]) => {
    petModelPicker = picker;
    petModelContext = {
      models: models.models || [],
      accounts: accounts.accounts || [],
      claudeAccounts,
      agyAccounts,
      workspaces: workspaces.workspaces || [],
    };
  },
);

async function loadPetModelContext(force = false): Promise<void> {
  if (petModelContext && !force) return;
  if (petModelContextLoading && !force) return petModelContextLoading;
  const request = loadLatestPetModelContext();
  petModelContextLoading = request;
  try {
    await request;
  } finally {
    if (petModelContextLoading === request) petModelContextLoading = null;
  }
}

// An account was refreshed, added or removed elsewhere. Open pet settings
// reload the catalog now and redraw the pickers, unless the owner has already
// edited the model fields (their draft wins; the next open reads fresh data).
async function petAccountsChanged(): Promise<void> {
  if (!petModelContext && !petModelContextLoading) return;
  await loadPetModelContext(true);
  if (settingsPanel.hidden || !settingsPanel.isConnected) return;
  const current = savedPetSettings ? readPetSettings() : undefined;
  const modelEdited = current && savedPetSettings && PET_MODEL_KEYS.some(key => current[key] !== savedPetSettings?.[key]);
  if (!modelEdited) renderPetModelPicker();
  renderPetFallbackModels();
}

function petRuntimeWorkspaceSelect(): HTMLSelectElement {
  return settingsPanel.querySelector<HTMLSelectElement>("#pet-runtime-workspace")!;
}

function renderPetModelPicker(selection = petModelSelection()): void {
  if (!settingsPetModelHost) return;
  if (!petModelContext || !petModelPicker) {
    settingsPetModelHost.innerHTML = `<small class="field-help">读取中…</small>`;
    return;
  }
  const workspace = petModelContext.workspaces.find(item => item.id === petRuntimeWorkspaceSelect().value);
  const agyProbe = petModelPicker.petAgyProbe(petModelContext.workspaces, workspace);
  const options = petModelPicker.buildModelSourceOptions(
    petModelContext.models, petModelContext.accounts,
    petModelPicker.claudeCatalogFromWorkspace(workspace), selection,
    {workspace, agyProbe, claudeAccounts: petModelContext.claudeAccounts, agyAccounts: petModelContext.agyAccounts},
  );
  settingsPetModelHost.innerHTML = petModelPicker.modelSourceFieldsHTML("pet-model", options, selection);
  petModelPicker.bindModelSourceFields("pet-model", options);
}

type PetFallbackEntry = {
  model_source: string;
  model_id: string;
  wire_model: string;
  codex_account_id: string;
  claude_account_id: string;
  agy_account_id: string;
  reasoning_effort: string;
};

let petFallbackDraft: PetFallbackEntry[] = [];

function petFallbackEntriesFromView(): PetFallbackEntry[] {
  return (view?.assistant.pet_fallback_models || []).slice(0, 3).map(item => ({
    model_source: String(item.model_source || "provider"),
    model_id: String(item.model_id || ""),
    wire_model: String(item.wire_model || ""),
    codex_account_id: String(item.codex_account_id || ""),
    claude_account_id: String(item.claude_account_id || ""),
    agy_account_id: String(item.agy_account_id || ""),
    reasoning_effort: String(item.reasoning_effort || ""),
  }));
}

function petFallbackSelection(entry: PetFallbackEntry): ModelSourceSelection {
  const source = entry.model_source || "provider";
  return {
    source,
    modelID: entry.model_id,
    wireModel: entry.wire_model,
    accountID: source === "claude_native" ? entry.claude_account_id
      : source === "official" ? entry.codex_account_id
        : source === "agy_native" ? entry.agy_account_id : "",
  };
}

function currentPetFallbackEntry(): PetFallbackEntry {
  const selected = petModelSelection();
  const picked = petModelPicker?.readModelSourceSelection("pet-model");
  const claudeAccount = petModelPicker?.readModelSourceClaudeAccount("pet-model") || "";
  const source = picked?.model_source || selected.source || "provider";
  return {
    model_source: source,
    model_id: picked?.model_id || (source === "provider" ? selected.modelID : ""),
    wire_model: picked?.wire_model || selected.wireModel,
    codex_account_id: source === "official" ? (picked?.codex_account_id || selected.accountID || "") : "",
    claude_account_id: source === "claude_native" ? claudeAccount : "",
    agy_account_id: source === "agy_native" ? (picked ? picked.agy_account_id : selected.accountID || "") : "",
    reasoning_effort: "",
  };
}

function capturePetFallbackDraft(): void {
  if (!petModelPicker || !settingsPetFallbackHost) return;
  if (settingsPetFallbackHost.querySelectorAll("[data-pet-fallback-row]").length !== petFallbackDraft.length) return;
  petFallbackDraft = petFallbackDraft.map((entry, index) => {
    const prefix = `pet-fallback-${index}`;
    const picked = petModelPicker!.readModelSourceSelection(prefix);
    return {
      ...entry,
      model_source: picked.model_source,
      model_id: picked.model_id,
      wire_model: picked.wire_model,
      codex_account_id: picked.codex_account_id,
      claude_account_id: petModelPicker!.readModelSourceClaudeAccount(prefix),
      agy_account_id: picked.agy_account_id,
    };
  });
}

function renderPetFallbackModels(): void {
  if (!settingsPetFallbackHost) return;
  if (!petModelContext || !petModelPicker) {
    settingsPetFallbackHost.innerHTML = `<small class="field-help">读取中…</small>`;
    return;
  }
  const workspace = petModelContext.workspaces.find(item => item.id === petRuntimeWorkspaceSelect().value);
  const agyProbe = petModelPicker.petAgyProbe(petModelContext.workspaces, workspace);
  const optionsFor = (entry: PetFallbackEntry) => petModelPicker!.buildModelSourceOptions(
    petModelContext!.models, petModelContext!.accounts,
    petModelPicker!.claudeCatalogFromWorkspace(workspace), petFallbackSelection(entry),
    {workspace, agyProbe, claudeAccounts: petModelContext!.claudeAccounts, agyAccounts: petModelContext!.agyAccounts},
  );
  settingsPetFallbackHost.innerHTML = petFallbackDraft.map((entry, index) => {
    const prefix = `pet-fallback-${index}`;
    return `<div class="model-fallback-row" data-pet-fallback-row="${index}">
      <span class="model-fallback-order" aria-hidden="true">${index + 1}</span>
      <div class="model-fallback-fields">${petModelPicker!.modelSourceFieldsHTML(prefix, optionsFor(entry), petFallbackSelection(entry))}</div>
      <div class="model-fallback-actions">
        <button type="button" data-pet-fallback-up="${index}" aria-label="${tr("上移")}" ${index === 0 ? "disabled" : ""}>↑</button>
        <button type="button" data-pet-fallback-down="${index}" aria-label="${tr("下移")}" ${index === petFallbackDraft.length - 1 ? "disabled" : ""}>↓</button>
        <button type="button" data-pet-fallback-remove="${index}" aria-label="${tr("删除")}">${tr("删除")}</button>
      </div>
    </div>`;
  }).join("") || `<small class="field-help">${tr("还没有备用模型。")}</small>`;
  petFallbackDraft.forEach((entry, index) => {
    petModelPicker!.bindModelSourceFields(`pet-fallback-${index}`, optionsFor(entry), updatePetSettingsDraft);
  });
  settingsPetFallbackAdd.disabled = petFallbackDraft.length >= 3;
}

function bindPetFallbackControls(): void {
  settingsPetFallbackAdd.addEventListener("click", () => {
    if (petFallbackDraft.length >= 3) return;
    capturePetFallbackDraft();
    petFallbackDraft.push(currentPetFallbackEntry());
    renderPetFallbackModels();
    updatePetSettingsDraft();
  });
  settingsPetFallbackHost.addEventListener("click", event => {
    const target = event.target as HTMLElement;
    const up = target.closest<HTMLElement>("[data-pet-fallback-up]");
    const down = target.closest<HTMLElement>("[data-pet-fallback-down]");
    const remove = target.closest<HTMLElement>("[data-pet-fallback-remove]");
    if (!up && !down && !remove) return;
    capturePetFallbackDraft();
    if (up) {
      const index = Number(up.dataset.petFallbackUp);
      if (index > 0) [petFallbackDraft[index - 1], petFallbackDraft[index]] = [petFallbackDraft[index], petFallbackDraft[index - 1]];
    } else if (down) {
      const index = Number(down.dataset.petFallbackDown);
      if (index >= 0 && index < petFallbackDraft.length - 1) [petFallbackDraft[index + 1], petFallbackDraft[index]] = [petFallbackDraft[index], petFallbackDraft[index + 1]];
    } else if (remove) {
      const index = Number(remove.dataset.petFallbackRemove);
      if (index >= 0) petFallbackDraft.splice(index, 1);
    }
    renderPetFallbackModels();
    updatePetSettingsDraft();
  });
}

function renderPetSettings(): void {
  if (!view) return;
  settingsEnabled.checked = Boolean(view.assistant.pet_enabled);
  settingsPanel.querySelector("#pet-enabled-label")!.textContent = t("pet.settings.enable");
  settingsPanel.querySelector("#pet-enabled-details")!.textContent = t("pet.settings.enableDetails");
  settingsCharacters.innerHTML = ASSISTANT_CHARACTERS.map(character => `<button type="button" class="pet-character-option ${character.id === view!.assistant.character ? "active" : ""}" data-pet-character="${escapeHTML(character.id)}" aria-pressed="${character.id === view!.assistant.character}">
    <span class="assistant-character-preview">${characterMarkup(character)}</span>
    <strong>${escapeHTML(isPetNoCharacter(character.id) ? character.name : character.nickname)}</strong>
  </button>`).join("");
  // Read-only mirror of the unified model. It is rendered from the same
  // pet_model_* fields that seed the source picker below, so the two cannot
  // show different values.
  settingsChatModel.value = String(view.pet_model_label || tr("未配置模型"));
  settingsChatModel.setAttribute("data-i18n-ignore", "");
  settingsChatModel.title = view.pet_model_available === false
    ? t("pet.settings.modelUnavailable", {reason: view.pet_model_unavailable_reason || t("pet.settings.reselect")})
    : tr("聊天和自主行为使用同一个模型；请用下面的「模型来源 / 模型账号」修改");
  settingsChatModel.classList.toggle("is-unavailable", view.pet_model_available === false);
  petRuntimeWorkspaceSelect().innerHTML = petModelPicker?.runtimeWorkspaceOptionsHTML(
    petModelContext?.workspaces || [], "project_pet", view.pet_workspace_id || "workspace_pet",
  ) || "";
  renderPetModelPicker();
  petFallbackDraft = petFallbackEntriesFromView();
  renderPetFallbackModels();
  if (settingsWakeMode) settingsWakeMode.value = view.assistant.pet_wake_mode === "scheduled" ? "scheduled" : "auto";
  settingsIdleMinutes.value = String(view.assistant.pet_idle_minutes || 5);
  settingsHourlyLimit.value = String(view.assistant.pet_hourly_limit ?? 6);
  settingsFreeDailyTurns.value = String(view.assistant.pet_free_daily_turns ?? 3);
  settingsFreeUsed.textContent = petFreeUsedLabel(view.assistant);
  settingsQuietEnabled.checked = view.assistant.pet_quiet_enabled !== false;
  settingsQuietStart.disabled = !settingsQuietEnabled.checked;
  settingsQuietEnd.disabled = !settingsQuietEnabled.checked;
  settingsQuietStart.value = String(view.assistant.pet_quiet_start ?? 23);
  settingsQuietEnd.value = String(view.assistant.pet_quiet_end ?? 8);
  settingsAllowViewTasks.checked = view.assistant.pet_allow_view_tasks !== false;
  settingsAllowCreateTasks.checked = Boolean(view.assistant.pet_allow_create_tasks);
  settingsAllowCreateWorkspaces.checked = Boolean(view.assistant.pet_allow_create_workspaces);
  settingsAllowDelegateAnswers.checked = view.assistant.pet_allow_delegate_answers ?? true;
  settingsAllowMessageTasks.checked = Boolean(view.assistant.pet_allow_message_tasks);
  settingsAllowManageModels.checked = Boolean(view.assistant.pet_allow_manage_models);
  settingsAllowManageKnowledge.checked = Boolean(view.assistant.pet_allow_manage_knowledge);
  settingsAllowManageChannels.checked = Boolean(view.assistant.pet_allow_manage_channels);
  settingsAllowManageSystem.checked = Boolean(view.assistant.pet_allow_manage_system);
  settingsBrainStatus.textContent = inspectionSettings.petInspectionStatus(view, lastPetBrain, inQuietHours());
  settingsError.hidden = true;
  savedPetSettings = readPetSettings();
  settingsPanel.querySelector("#pet-settings-saved")!.textContent = "";
  updatePetSettingsDraft();
}

// Each open starts async work; only the newest open may mount and render, so
// a slower earlier one cannot reset a form the owner is already editing.
let petSettingsOpens = 0;

export async function showPetSettings(lastSweep = ""): Promise<void> {
  if (!mounted || !layer) return;
  const open = ++petSettingsOpens;
  const current = () => open === petSettingsOpens;
  if (!view) {
    await refreshAssistant();
  }
  if (!view || !current()) return;
  characterMenu.hidden = true;
  motionMenu.hidden = true;
  [inspectionSettings] = await Promise.all([
    import("./pet_inspection_settings.js"),
    loadPetModelContext(true).catch(error => console.error("load pet model catalog failed", error)),
  ]);
  if (!current()) return;
  mountPetInspectionSettings();
  let attempts = 0;
  const mountInline = () => {
    if (!current()) return;
    const host = document.querySelector<HTMLElement>("#pet-settings-host");
    if (host) {
      host.replaceChildren(settingsPanel);
      settingsPanel.hidden = false;
      settingsPanel.removeAttribute("hidden");
      settingsPanel.classList.add("assistant-settings-inline");
      try { renderPetSettings(); } catch (error) { console.error("pet settings render failed", error); }
      void import("./pet_first_wake.js").then(m => m.mountPetFirstWake(settingsPanel, {read: readPetSettings, select: selection => { renderPetModelPicker(selection); updatePetSettingsDraft(); }, done: async () => { await refreshAssistant(); renderPetSettings(); }}));
      const card = settingsPanel.querySelector(".assistant-settings-card");
      card?.removeAttribute("role");
      card?.removeAttribute("aria-modal");
      const sweep = settingsPanel.querySelector<HTMLElement>("#pet-settings-sweep")!;
      sweep.innerHTML = renderMarkdown(lastSweep);
      sweep.hidden = !lastSweep;
      return;
    }
    if (attempts++ < 30) window.requestAnimationFrame(mountInline);
  };
  mountInline();
}

function mountPetInspectionSettings(): void {
  const host = settingsPanel.querySelector<HTMLElement>("#pet-inspection-settings")!;
  host.innerHTML = inspectionSettings.renderPetInspectionSettings();
  settingsWakeMode = host.querySelector<HTMLSelectElement>("#pet-wake-mode")!;
  settingsIdleMinutes = host.querySelector<HTMLInputElement>("#pet-idle-minutes")!;
  settingsHourlyLimit = host.querySelector<HTMLInputElement>("#pet-hourly-limit")!;
  settingsFreeDailyTurns = host.querySelector<HTMLInputElement>("#pet-free-daily-turns")!;
  settingsFreeUsed = host.querySelector<HTMLElement>("#pet-free-used")!;
  settingsQuietEnabled = host.querySelector<HTMLInputElement>("#pet-quiet-enabled")!;
  settingsQuietStart = host.querySelector<HTMLInputElement>("#pet-quiet-start")!;
  settingsQuietEnd = host.querySelector<HTMLInputElement>("#pet-quiet-end")!;
  settingsBrainStatus = host.querySelector<HTMLElement>("#pet-brain-status")!;
  host.querySelector("#pet-brain-trigger")!.addEventListener("click", () => {
    const button = host.querySelector<HTMLButtonElement>("#pet-brain-trigger");
    if (button) button.disabled = true;
    settingsBrainStatus.textContent = inspectionSettings.inspectionSettingsCopy().checking;
    void maybeRunPetBrain(true).finally(() => { if (button) button.disabled = false; });
  });
  settingsQuietEnabled.addEventListener("change", () => {
    settingsQuietStart.disabled = !settingsQuietEnabled.checked;
    settingsQuietEnd.disabled = !settingsQuietEnabled.checked;
  });
}

function openPetSettings(): void {
  window.dispatchEvent(new CustomEvent("aha:open-pet-settings"));
}

function closePetSettings(): void {
  if (!settingsPanel) return;
  settingsPanel.hidden = true;
  settingsPanel.classList.remove("assistant-settings-inline");
  settingsPanel.removeAttribute("style");
  if (layer && settingsPanel.parentElement?.id === "pet-settings-host") layer.appendChild(settingsPanel);
}

function applyPetEnabled(enabled: boolean): void {
  if (!pet) return;
  if (!enabled) {
    visible = false;
    pet.hidden = true;
    panel.hidden = true;
    bubble.hidden = true;
    panelOpen = false;
    return;
  }
  visible = true;
  layer.hidden = false;
  // "无形象" keeps the pet enabled; the shared visibility check leaves the
  // avatar hidden while still allowing the panel and backend features to run.
  applyPetAvatarVisibility();
  scheduleRoam(1200);
}

function readPetSettings() {
  capturePetFallbackDraft();
  const selected = petModelSelection();
  const picked = petModelPicker?.readModelSourceSelection("pet-model");
  const petRuntime = picked ?? {
    model_source: selected.source, model_id: selected.modelID, wire_model: selected.wireModel,
    codex_account_id: selected.source === "claude_native" ? "" : selected.accountID,
  };
  // Always sent: "" is an explicit Workspace login, so switching back from a
  // managed account is a real change rather than "keep the stored account".
  const claudeAccountID = picked
    ? petModelPicker!.readModelSourceClaudeAccount("pet-model")
    : selected.source === "claude_native" ? selected.accountID || "" : "";
  const agyAccountID = picked
    ? picked.agy_account_id
    : selected.source === "agy_native" ? selected.accountID || "" : "";
  return {
      enabled: settingsEnabled.checked,
      character: settingsCharacters.querySelector<HTMLElement>(".active")?.dataset.petCharacter || view?.assistant.character || "",
      pet_workspace_id: petRuntimeWorkspaceSelect().value || undefined,
      pet_model_source: petRuntime.model_source, pet_model_id: petRuntime.model_id,
      pet_wire_model: petRuntime.wire_model, pet_codex_account_id: petRuntime.codex_account_id,
      pet_claude_account_id: claudeAccountID,
      pet_agy_account_id: agyAccountID,
      pet_fallback_models: petFallbackDraft.map(entry => ({...entry})),
      actions: ["walk", "jump", "happy", "angry"],
      idle_minutes: Number(settingsIdleMinutes.value) || 5,
      pet_wake_mode: settingsWakeMode?.value === "scheduled" ? "scheduled" as const : "auto" as const,
      hourly_limit: Number(settingsHourlyLimit.value) || 0,
      free_daily_turns: Math.max(0, Number(settingsFreeDailyTurns.value) || 0),
      quiet_enabled: settingsQuietEnabled.checked,
      quiet_start: Number(settingsQuietStart.value),
      quiet_end: Number(settingsQuietEnd.value),
      allow_view_tasks: settingsAllowViewTasks.checked,
      allow_create_tasks: settingsAllowCreateTasks.checked,
      allow_create_workspaces: settingsAllowCreateWorkspaces.checked,
      allow_message_tasks: settingsAllowMessageTasks.checked,
      allow_delegate_answers: settingsAllowDelegateAnswers.checked,
      allow_manage_models: settingsAllowManageModels.checked,
      allow_manage_knowledge: settingsAllowManageKnowledge.checked,
      allow_manage_channels: settingsAllowManageChannels.checked,
      allow_manage_system: settingsAllowManageSystem.checked,
  };
}

let savedPetSettings: ReturnType<typeof readPetSettings> | undefined;
const PET_MODEL_KEYS = ["pet_model_source", "pet_model_id", "pet_wire_model", "pet_codex_account_id", "pet_claude_account_id", "pet_agy_account_id"] as const;
let savingPetSettings = false;
function updatePetSettingsDraft(event?: Event): void {
  if (settingsWakeMode) {
    const label = inspectionSettings.inspectionSettingsCopy();
    settingsPanel.querySelector("#pet-wake-mode-help")!.textContent = settingsWakeMode.value === "scheduled" ? label.scheduledHelp : label.autoHelp;
  }
  settingsAllowDelegateAnswers.disabled = !settingsAllowMessageTasks.checked;
  settingsPanel.querySelector<HTMLElement>("#pet-delegate-lock")!.hidden = !settingsAllowDelegateAnswers.disabled;
  if (!savedPetSettings) return;
  const current = readPetSettings();
  const modelKeys: ReadonlySet<string> = new Set(PET_MODEL_KEYS);
  const changed = (Object.keys(current) as Array<keyof typeof current>)
    .filter(key => {
      if (key === "actions") return false;
      if (key === "pet_fallback_models") {
        return JSON.stringify(current[key] ?? []) !== JSON.stringify(savedPetSettings?.[key] ?? []);
      }
      return current[key] !== savedPetSettings?.[key];
    });
  const count = changed.filter(key => !modelKeys.has(key)).length + Number(changed.some(key => modelKeys.has(key)));
  settingsPanel.querySelector("#pet-settings-draft")!.textContent = count ? t("pet.settings.unsaved", {count}) : "";
  if (event) settingsPanel.querySelector("#pet-settings-saved")!.textContent = "";
  for (const button of settingsPanel.querySelectorAll<HTMLButtonElement>("#pet-settings-save, #pet-settings-cancel")) {
    button.disabled = savingPetSettings || count === 0;
  }
}

async function savePetSettings(): Promise<void> {
  if (!view || savingPetSettings) return;
  const inline = settingsPanel.classList.contains("assistant-settings-inline");
  savingPetSettings = true;
  updatePetSettingsDraft();
  settingsError.hidden = true;
  try {
    const previousWorkspaceID = view.pet_workspace_id;
    const result = await api.updatePetSettings(readPetSettings());
    if (result.pet_workspace_id && result.pet_workspace_id !== previousWorkspaceID) {
      window.dispatchEvent(new Event("aha:runtime-workspace-changed"));
    }
    view = {
      ...view, assistant: result.assistant, models: result.models || view.models,
      model_name: result.model_name ?? view.model_name, brain_model_name: result.brain_model_name ?? view.brain_model_name,
      pet_model_id: result.pet_model_id ?? view.pet_model_id, pet_model_source: result.pet_model_source ?? view.pet_model_source,
      pet_wire_model: result.pet_wire_model ?? view.pet_wire_model, pet_codex_account_id: result.pet_codex_account_id ?? view.pet_codex_account_id,
      pet_claude_account_id: result.pet_claude_account_id ?? view.pet_claude_account_id,
      pet_agy_account_id: result.pet_agy_account_id ?? view.pet_agy_account_id,
      pet_model_name: result.pet_model_name ?? view.pet_model_name, pet_account_name: result.pet_account_name ?? view.pet_account_name,
      pet_model_label: result.pet_model_label ?? view.pet_model_label,
      pet_model_available: result.pet_model_available ?? view.pet_model_available,
      pet_model_unavailable_reason: result.pet_model_unavailable_reason ?? view.pet_model_unavailable_reason,
      pet_workspace_id: result.pet_workspace_id ?? view.pet_workspace_id,
      pet_last_brain_at: result.pet_last_brain_at ?? view.pet_last_brain_at,
      pet_next_brain_at: result.pet_next_brain_at ?? view.pet_next_brain_at,
      pet_brain_runs: result.pet_brain_runs ?? view.pet_brain_runs,
    };
    rememberCharacter(view.assistant.character);
    renderCharacter();
    markCharacterReady();
    renderModel();
    applyPetEnabled(result.assistant.pet_enabled);
    if (inline) {
      renderPetSettings();
      settingsPanel.querySelector("#pet-settings-saved")!.textContent = t("pet.settings.saved");
    } else {
      closePetSettings();
      window.dispatchEvent(new CustomEvent("aha:open-advanced"));
    }
    characterButton.title = "宠物设置";
  } catch (error) {
    settingsError.textContent = error instanceof Error ? error.message : String(error);
    settingsError.hidden = false;
  } finally {
    savingPetSettings = false;
    updatePetSettingsDraft();
  }
}

function openPetResetDialog(): void {
  resetRunning = false;
  resetConfirmInput.value = "";
  resetExecuteButton.textContent = "确认重置";
  resetExecuteButton.disabled = true;
  resetError.hidden = true;
  resetDialog.showModal();
  window.setTimeout(() => resetConfirmInput.focus(), 0);
}

function syncPetResetButton(): void {
  resetExecuteButton.disabled = resetRunning || resetConfirmInput.value.trim() !== PET_RESET_CONFIRM;
}

function closePetResetDialog(): void {
  if (resetRunning) return;
  resetDialog.close();
}

async function executePetReset(): Promise<void> {
  if (resetRunning || resetConfirmInput.value.trim() !== PET_RESET_CONFIRM) return;
  resetRunning = true;
  resetExecuteButton.disabled = true;
  resetExecuteButton.textContent = "重置中…";
  resetError.hidden = true;
  try {
    const response = await api.resetPet(PET_RESET_CONFIRM);
    resetRunning = false;
    resetDialog.close();
    view = null;
    applyPetEnabled(false);
    closePetSettings();
    window.dispatchEvent(new CustomEvent<PetResetResult>("aha:pet-reset", {detail: response.result}));
  } catch (error) {
    resetRunning = false;
    resetError.textContent = error instanceof Error ? error.message : String(error);
    resetError.hidden = false;
    resetExecuteButton.textContent = "确认重置";
    syncPetResetButton();
  }
}

function petDeviceID(): string {
  const key = "aha2.pet.device.v1";
  try {
    let id = localStorage.getItem(key) || "";
    if (!id) {
      id = "device_" + Math.random().toString(36).slice(2) + Date.now().toString(36);
      localStorage.setItem(key, id);
    }
    return id;
  } catch {
    return "device_default";
  }
}

function zonePoint(zone: string): {x: number; y: number} {
  const margin = 18;
  const width = layoutViewportWidth();
  const height = layoutViewportHeight();
  switch (zone) {
    case "left": return {x: margin, y: height * 0.55};
    case "right": return {x: width - PET_SIZE - margin, y: height * 0.55};
    case "top": return {x: width * 0.5 - PET_SIZE / 2, y: 72};
    case "bottom": return {x: width * 0.5 - PET_SIZE / 2, y: height - PET_SIZE - margin};
    default: return dockPoint();
  }
}

function inQuietHours(now = new Date()): boolean {
  if (view && view.assistant.pet_quiet_enabled === false) return false;
  const start = view?.assistant.pet_quiet_start ?? PET_QUIET_START;
  const end = view?.assistant.pet_quiet_end ?? PET_QUIET_END;
  if (start === end) return false;
  const hour = now.getHours();
  return start < end ? hour >= start && hour < end : hour >= start || hour < end;
}

function petIdleMinutes(): number {
  return view?.assistant.pet_idle_minutes || 5;
}

async function maybeRunPetBrain(force = false): Promise<void> {
  if (!mounted || (!force && !visible) || sending || petBrainInFlight) return;
  const now = Date.now();
  if (!force && now - lastPetBrain < petIdleMinutes() * 60_000) return;
  if (!force && inQuietHours()) return;
  petBrainInFlight = true;
  try {
    const result = await api.petBrain({
      page: location.pathname + location.hash,
      idle_seconds: Math.floor((now - lastInteraction) / 1000),
      device_id: petDeviceID(),
      layout: currentPetLayout(),
    });
    lastPetBrain = Date.now();
    if (force && inspectionSettings) {
      const label = inspectionSettings.inspectionSettingsCopy();
      settingsBrainStatus.textContent = result.silent_skipped ? label.skipped
        : result.ok ? label.submitted : tr(result.message || "");
    }
    if (!result.ok || result.silent_skipped) return;
    if (result.say) showPetSpeech(result.say);
    for (const action of (result.actions || []).slice(0, 2)) {
      applyPetBrainAction(action);
    }
  } catch (error) {
    if (force && settingsBrainStatus) settingsBrainStatus.textContent = error instanceof Error ? error.message : String(error);
  } finally {
    petBrainInFlight = false;
  }
}

let webSessionID = "";

function petWebSessionID(): string {
  if (!webSessionID) {
    webSessionID = "web_" + Math.random().toString(36).slice(2) + Date.now().toString(36);
  }
  return webSessionID;
}

// open_task is persisted server-side and claimed here. The claim is atomic, so
// several open tabs can receive the same live event while only one navigates.
// The claimer retries transient failures with bounded backoff so a 5xx or
// network blip does not strand the queued navigation until its TTL expires.
const petNavigationClaimer = createPetNavigationClaimer({
  claim: payload => api.claimPetNavigation(payload),
  sessionID: () => petWebSessionID(),
  onNavigate: taskID => {
    if (taskID) window.dispatchEvent(new CustomEvent("aha:assistant-open-task", {detail: taskID}));
  },
});

function claimPetNavigation(ids?: string[]): Promise<void> {
  return petNavigationClaimer.claim(ids).then(() => undefined);
}

export function resumePetNavigation(): void {
  void claimPetNavigation();
}

function disposePetNavigation(): void {
  petNavigationClaimer.dispose();
}

function applyPetControl(payload: {say?: string; actions?: PetBrainAction[]}): void {
  if (payload.say) showPetSpeech(payload.say);
  for (const action of (payload.actions || []).slice(0, 3)) applyPetBrainAction(action, true);
}

function applyPetBrainAction(action: PetBrainAction, forceMove = false): void {
  if (!action || !action.type) return;
  const key = JSON.stringify([action.type, action.name || "", action.zone || "", action.task || "", action.x ?? null, action.y ?? null]);
  const now = Date.now();
  if ((recentActionKeys.get(key) || 0) > now - 1500) return;
  recentActionKeys.set(key, now);
  switch (action.type) {
    case "play":
      if (action.name) {
        const duration = action.name === "happy" ? 1500 : action.name === "angry" ? 1000 : 3000;
        playMotion(action.name, {once: true, duration});
      }
      break;
    case "move_to":
      if (action.x != null && action.y != null) {
        const x = action.x * layoutViewportWidth() - PET_SIZE / 2;
        const y = action.y * layoutViewportHeight() - PET_SIZE / 2;
        positionAt({x, y}, forceMove, 3000);
      } else {
        positionAt(zonePoint(action.zone || "dock"), forceMove, 3000);
      }
      break;
    case "walk_path":
      if (action.points && action.points.length >= 2) walkPath(action.points, action.duration_ms || 6000);
      break;
    case "open_task":
      if (action.task) {
        if (action.navigation_id) void claimPetNavigation([action.navigation_id]);
        else window.dispatchEvent(new CustomEvent("aha:assistant-open-task", {detail: action.task}));
      }
      break;
    case "mood":
      if (action.name) pet.dataset.mood = action.name;
      break;
    case "sleep":
      pet.classList.add("pet-sleeping");
      break;
    case "wake":
      pet.classList.remove("pet-sleeping");
      break;
  }
}

export function notifyPetTaskThinking(): void {
  if (!pet) return;
  pet.classList.add("thinking");
  setThinking(true);
}

export function notifyPetTaskReply(text: string): void {
  if (!pet) return;
  pet.classList.remove("thinking");
  setThinking(false);
  const content = String(text || "").trim();
  if (content) showPetSpeech(content, {holdMs: 3000, fade: true});
}

export function notifyPetTaskIdle(): void {
  if (!pet) return;
  pet.classList.remove("thinking");
  setThinking(false);
}

function setThinking(active: boolean): void {
  if (!thinkingEl) return;
  thinkingEl.classList.toggle("active", active);
  thinkingEl.hidden = !active;
  if (panelThinkingEl) {
    panelThinkingEl.classList.toggle("active", active);
    panelThinkingEl.hidden = !active;
  }
}

function clearSpeechTimers(): void {
  window.clearTimeout(speechTimer);
  window.clearInterval(speechTypeTimer);
  window.clearTimeout(speechPageTimer);
}

function clearBubbleTail(): void {
  if (!bubble) return;
  bubble.classList.remove("tail-left", "tail-right", "tail-top", "tail-bottom");
}

function showPetSpeech(text: string, options: {holdMs?: number; fade?: boolean} = {}): void {
  if (!bubble || panelOpen || !text) return;
  // A disabled pet or "无形象" must not paint a speech bubble without an
  // avatar. The backend still emits the same events; they simply stay visual.
  if (!shouldRenderPetAvatar({
    character: currentCharacter().id,
    petEnabled: view?.assistant.pet_enabled !== false,
    assistantVisible: visible,
  })) return;
  clearSpeechTimers();
  setPetFrozen(true);
  activeHint = null;
  bubbleTitle.textContent = nickname();
  bubbleBody.textContent = "";
  bubble.classList.remove("fade-out");
  bubble.classList.add("speech", "typing");
  clearBubbleTail();
  const actions = bubble.querySelector<HTMLElement>(".assistant-bubble-actions");
  if (actions) actions.hidden = true;
  bubble.hidden = false;
  pet.classList.add("pet-typing");
  pet.classList.remove("has-hint");
  positionBubble();
  const holdMs = options.holdMs ?? 3000;
  const content = Array.from(text.replace(/\s+/g, " ").trim());
  const finish = () => {
    if (activeHint) return;
    pet.classList.remove("pet-typing");
    bubble.classList.remove("typing");
    if (options.fade === false) {
      bubble.hidden = true;
      bubble.classList.remove("speech");
      clearBubbleTail();
      if (actions) actions.hidden = false;
      setPetFrozen(false);
      return;
    }
    bubble.classList.add("fade-out");
    window.setTimeout(() => {
      if (activeHint) return;
      bubble.hidden = true;
      bubble.classList.remove("speech", "fade-out");
      clearBubbleTail();
      if (actions) actions.hidden = false;
      setPetFrozen(false);
    }, 360);
  };
  {
    let index = 0;
    speechTypeTimer = window.setInterval(() => {
      index += 1;
      bubbleBody.textContent = content.slice(0, index).join("");
      bubbleBody.scrollTop = bubbleBody.scrollHeight;
      positionBubble();
      if (index < content.length) return;
      window.clearInterval(speechTypeTimer);
      speechTimer = window.setTimeout(finish, holdMs);
    }, 32);
  }
}

async function refreshPetState(): Promise<void> {
  try {
    const result = await api.petState();
    applyPetState(result.state);
  } catch {
    // Pet state is an enhancement; the local pet still works without it.
  }
}

// The global /api/v1/events stream carries every hub event, including pet_state
// and pet_action. Handling them here avoids a second long-lived SSE connection
// per page, which otherwise counts against the browser's per-origin limit.
export function handlePetStreamEvent(type: string, data: unknown): void {
  try {
    if (type === "pet_state") {
      const state = (data as {state?: PetState} | undefined)?.state;
      if (state) applyPetState(state);
      return;
    }
    if (type === "pet_action") {
      applyPetControl((data || {}) as {say?: string; actions?: PetBrainAction[]});
    }
  } catch {
    // Ignore malformed pushes and keep the last good state.
  }
}

function applyPetState(state: PetState): void {
  if (!state || !state.id) return;
  petState = state;
  applyingRemote = true;
  if (state.character) rememberCharacter(state.character);
  if (view && state.character && state.character !== view.assistant.character) {
    view = {...view, assistant: {...view.assistant, character: state.character}};
  }
  if (state.character && pet.dataset.character !== state.character) renderCharacter();
  markCharacterReady();
  pet.dataset.mood = state.mood || "neutral";
  pet.classList.toggle("pet-sleeping", Boolean(state.sleeping));
  pet.classList.toggle("pet-quiet", Boolean(state.quiet));
  window.setTimeout(() => { applyingRemote = false; }, 0);
}

function schedulePetSync(patch: PetStatePatch): void {
  if (applyingRemote || !petState) return;
  pendingPetPatch = {...pendingPetPatch, ...patch};
  window.clearTimeout(petSyncTimer);
  petSyncTimer = window.setTimeout(async () => {
    const next = {...pendingPetPatch, version: petState?.version || 0};
    pendingPetPatch = {};
    try {
      const result = await api.updatePetState(next);
      if (result.state) petState = result.state;
    } catch {
      void refreshPetState();
    }
  }, 240);
}

function renderModel(): void {
  if (!view) return;
  // One model for chat and autonomy: the panel shows the unified selection and
  // offers no independent chooser. The source picker in pet settings is the
  // only place that writes it.
  const label = String(view.pet_model_label || view.model_name || "").trim();
  modelLabel.textContent = label || "未配置模型";
  modelLabel.title = view.pet_model_available === false
    ? `当前配置不可用：${view.pet_model_unavailable_reason || "请重新选择"}`
    : label;
}

function nickname(): string {
  return currentCharacter().nickname;
}

const PET_CHARACTER_KEY = "aha2.pet.character.v1";

function readCachedCharacter(): string {
  try {
    const id = localStorage.getItem(PET_CHARACTER_KEY) || "";
    return ASSISTANT_CHARACTERS.some(character => character.id === id) ? id : "";
  } catch {
    return "";
  }
}

function rememberCharacter(id: string): void {
  if (!id || id === cachedCharacter || !ASSISTANT_CHARACTERS.some(character => character.id === id)) return;
  cachedCharacter = id;
  try { localStorage.setItem(PET_CHARACTER_KEY, id); } catch {}
}

function markCharacterReady(): void {
  if (!mounted || characterReady || !pet) return;
  characterReady = true;
  pet.classList.remove("character-loading");
  renderCharacter();
}

function currentCharacter(): AssistantCharacter {
  const id = view?.assistant.character || petState?.character || cachedCharacter || DEFAULT_CHARACTER;
  return ASSISTANT_CHARACTERS.find(character => character.id === id) || ASSISTANT_CHARACTERS[0];
}

function motionElement(): HTMLElement | null {
  return petArt?.querySelector<HTMLElement>(".pet-motion") || null;
}

function motionBase(): string {
  return `scale(${facing}, 1)`;
}

function playMotion(name: string, options: {duration?: number; once?: boolean} = {}): boolean {
  const normalized = String(name || "").trim().toLowerCase() as MotionName;
  if (!MOTION_NAMES.has(normalized)) return false;
  if (!applyingRemote && petState) {
    const mood = normalized === "happy" || normalized === "jump" ? "happy" : normalized === "angry" ? "angry" : "";
    if (mood) schedulePetSync({mood});
  }
  const element = motionElement();
  if (!element) return false;
  window.clearTimeout(motionIdleTimer);
  if (motionAnimation) {
    motionAnimation.cancel();
    motionAnimation = null;
  }
  element.style.transform = motionBase();
  element.style.filter = "";
  element.dataset.motion = normalized;
  if (normalized === "idle" || normalized === "stand") roamPausedUntil = 0;
  currentMotionName = normalized;
  const base = motionBase();
  let keyframes: Keyframe[] = [];
  let duration = options.duration || 600;
  let iterations = 1;
  let easing = "ease-in-out";
  let fill: FillMode = "both";
  let autoIdle = true;
  switch (normalized) {
    case "idle":
      keyframes = [
        {transform: `translateY(0) rotate(-1deg) rotateY(-2deg) ${base}`},
        {transform: `translateY(-3px) rotate(1deg) rotateY(2deg) ${base}`},
        {transform: `translateY(0) rotate(-1deg) rotateY(-2deg) ${base}`},
      ];
      duration = options.duration || 4200; iterations = Infinity; break;
    case "walk":
      keyframes = [
        {transform: `translateY(0) rotate(-4deg) rotateY(6deg) ${base}`},
        {transform: `translateY(-6px) rotate(4deg) rotateY(-6deg) ${base}`},
        {transform: `translateY(0) rotate(-4deg) rotateY(6deg) ${base}`},
      ];
      duration = options.duration || 380; iterations = options.once ? 1 : Infinity; break;
    case "run":
      keyframes = [
        {transform: `translateY(0) rotate(-8deg) rotateY(10deg) scale(${facing}, .98)`},
        {transform: `translateY(-10px) rotate(8deg) rotateY(-10deg) scale(${facing}, 1.03)`},
        {transform: `translateY(0) rotate(-8deg) rotateY(10deg) scale(${facing}, .98)`},
      ];
      duration = options.duration || 240; iterations = options.once ? 1 : Infinity; break;
    case "jump":
      keyframes = [
        {transform: `translateY(0) scale(${facing}, 1)`, offset: 0},
        {transform: `translateY(2px) rotateX(-5deg) scale(${facing}, .9)`, offset: .2},
        {transform: `translateY(-28px) scale(${facing}, 1.06)`, offset: .48},
        {transform: `translateY(-10px) scale(${facing}, 1)`, offset: .72},
        {transform: `translateY(0) scale(${facing}, 1)`, offset: 1},
      ];
      duration = options.duration || 760; easing = "ease-out"; break;
    case "crouch":
      keyframes = [
        {transform: base},
        {transform: `translateY(10px) rotateX(5deg) scale(${facing}, .78)`},
      ];
      duration = options.duration || 280; autoIdle = false;
      roamPausedUntil = Date.now() + 120000;
      if (options.once) motionIdleTimer = window.setTimeout(() => playMotion("idle"), 2400);
      break;
    case "stand":
      keyframes = [
        {transform: `translateY(10px) rotateX(5deg) scale(${facing}, .78)`},
        {transform: base},
      ];
      duration = options.duration || 320; break;
    case "turn": {
      const next = -facing;
      keyframes = [
        {transform: `scale(${facing}, 1) rotateY(0deg)`, offset: 0},
        {transform: `scale(0.06, 1) rotateY(18deg)`, offset: 0.38},
        {transform: `scale(${next}, 1) rotateY(0deg)`, offset: 1},
      ];
      facing = next;
      duration = options.duration || 220; easing = "ease-out"; break;
    }
    case "happy":
      keyframes = [
        {transform: `translateY(0) rotate(0deg) ${base}`},
        {transform: `translateY(-10px) rotate(5deg) ${base}`},
        {transform: `translateY(0) rotate(-2deg) ${base}`},
        {transform: `translateY(-6px) rotate(3deg) ${base}`},
        {transform: `translateY(0) rotate(0deg) ${base}`},
      ];
      duration = options.duration || 900; iterations = 2; break;
    case "angry":
      keyframes = [
        {transform: `translateX(-4px) rotate(-2deg) ${base}`, filter: "drop-shadow(0 0 7px rgba(239,68,68,.65))"},
        {transform: `translateX(4px) rotate(2deg) ${base}`, filter: "drop-shadow(0 0 9px rgba(239,68,68,.8))"},
        {transform: `translateX(-4px) rotate(-2deg) ${base}`, filter: "drop-shadow(0 0 7px rgba(239,68,68,.65))"},
      ];
      duration = options.duration || 420; iterations = 3; easing = "linear"; break;
    case "sad":
      keyframes = [
        {transform: base},
        {transform: `translateY(7px) rotate(-4deg) scale(${facing}, .9)`, filter: "saturate(.65)"},
      ];
      duration = options.duration || 1200; autoIdle = false;
      roamPausedUntil = Date.now() + 3200;
      motionIdleTimer = window.setTimeout(() => playMotion("idle"), 3200);
      break;
    case "joy":
      keyframes = [
        {transform: `translateY(0) rotate(0deg) ${base}`},
        {transform: `translateY(-22px) rotate(180deg) scale(${facing}, 1.04)`},
        {transform: `translateY(0) rotate(360deg) ${base}`},
      ];
      duration = options.duration || 900; easing = "ease-out"; break;
  }
  if (!keyframes.length) return false;
  roamPausedUntil = Math.max(roamPausedUntil, Date.now() + duration * (iterations === Infinity ? 1 : iterations) + 300);
  const animation = element.animate(keyframes, {duration, iterations, easing, fill});
  motionAnimation = animation;
  if (iterations === Infinity || !autoIdle) {
    return true;
  }
  animation.onfinish = () => {
    if (currentMotionName === normalized) playMotion("idle");
  };
  return true;
}

function characterMarkup(character: AssistantCharacter): string {
  if (character.kind === "none") {
    return `<span class="pet-none-mark" aria-hidden="true">${icon("eye")}</span>`;
  }
  if (character.kind === "image" && character.src) {
    return `<img class="pet-img" src="${escapeHTML(character.src)}" alt="" draggable="false">`;
  }
  if (character.kind === "video" && character.src) {
    return `<video class="pet-video" src="${escapeHTML(character.src)}" muted playsinline autoplay loop preload="auto"></video>`;
  }
  return character.svg || "";
}

function petMarkup(character: AssistantCharacter): string {
  if (character.kind === "image" && character.src && character.headSrc) {
    return `<span class="pet-2_5d">
      <img class="pet-img pet-body-layer" src="${escapeHTML(character.src)}" alt="">
      <img class="pet-img pet-head-layer" src="${escapeHTML(character.headSrc)}" alt="">
    </span>`;
  }
  return characterMarkup(character);
}

function assistantDisplayName(): string {
  return String(view?.assistant.name || "").trim() || "小A";
}

// applyPetAvatarVisibility is the only place that decides whether the floating
// avatar is in the DOM viewport. "无形象" hides it (and its bubble, thinking
// mark and character menu) without touching the pet's timers, SSE handling,
// navigation claims or backend calls.
function applyPetAvatarVisibility(): void {
  if (!pet) return;
  const show = shouldRenderPetAvatar({
    character: currentCharacter().id,
    petEnabled: view?.assistant.pet_enabled !== false,
    assistantVisible: visible,
  });
  pet.hidden = !show;
  if (show) return;
  stopPetMove();
  clearTrailGhosts();
  if (bubble) {
    bubble.hidden = true;
    bubble.classList.remove("speech", "fade-out", "typing");
    clearBubbleTail();
  }
  clearSpeechTimers();
  if (panelOpen) {
    panelOpen = false;
    panel.hidden = true;
    pet.setAttribute("aria-expanded", "false");
    pet.classList.remove("panel-open");
  }
}

function renderCharacter(): void {
  if (!petArt || !pet) return;
  const character = currentCharacter();
  const noAvatar = isPetNoCharacter(character.id);
  pet.dataset.character = character.id;
  pet.classList.toggle("has-video", character.kind === "video");
  pet.classList.toggle("no-character", noAvatar);
  if (motionAnimation) {
    motionAnimation.cancel();
    motionAnimation = null;
  }
  facing = 1;
  currentMotionName = "idle";
  if (noAvatar) {
    // Keep the pet button itself empty so no image, shadow or thinking mark is
    // left to paint even for one frame while the avatar is hidden.
    petArt.innerHTML = "";
    miniAvatar.innerHTML = "";
    characterMini.innerHTML = "";
  } else {
    petArt.innerHTML = `<span class="pet-motion">${petMarkup(character)}</span>`;
    miniAvatar.innerHTML = characterMarkup(character);
    characterMini.innerHTML = characterMarkup(character);
    playMotion("idle");
  }
  petMoving = false;
  const displayName = noAvatar ? assistantDisplayName() : character.nickname;
  if (assistantName) assistantName.textContent = displayName;
  panel.setAttribute("aria-label", `${displayName} 助手`);
  layer.querySelector<HTMLButtonElement>("#assistant-close")?.setAttribute("aria-label", `收起${displayName}`);
  pet.setAttribute("aria-label", `打开${displayName}助手`);
  characterButton.title = "宠物设置";
  characterButton.setAttribute("aria-label", "打开宠物设置");
  applyPetAvatarVisibility();
}

function renderCharacterMenu(): void {
  if (!characterOptions) return;
  const selected = currentCharacter().id;
  characterOptions.innerHTML = ASSISTANT_CHARACTERS.map(character => `<button type="button" class="assistant-character-option ${character.id === selected ? "active" : ""}" data-assistant-character="${escapeHTML(character.id)}">
    <span class="assistant-character-preview">${characterMarkup(character)}</span>
    <span class="assistant-character-copy"><strong>${escapeHTML(character.name)}</strong><small>${escapeHTML(character.description)}</small></span>
  </button>`).join("");
}

function renderMotionMenu(): void {
  if (!motionOptions) return;
  motionOptions.innerHTML = MOTION_LABELS.map(([id, label]) => `<button type="button" class="assistant-motion-option" data-assistant-motion="${id}">${label}</button>`).join("");
}

async function chooseCharacter(characterID: string): Promise<void> {
  if (!characterID || !view) return;
  if (characterID === view.assistant.character) {
    characterMenu.hidden = true;
    return;
  }
  try {
    const result = await api.updateOwnerAssistant({character: characterID});
    view = {
      ...view, assistant: result.assistant,
      models: result.models || view.models, model_name: result.model_name ?? view.model_name,
    };
    rememberCharacter(characterID);
    renderCharacter();
    renderCharacterMenu();
    markCharacterReady();
    characterMenu.hidden = true;
    pet.classList.add("character-changed");
    window.setTimeout(() => pet.classList.remove("character-changed"), 720);
  } catch (error) {
    appendLocalError("换形象失败：" + (error instanceof Error ? error.message : String(error)));
  }
}

function assistantReplyText(content: string): string {
  return String(content || "").trim();
}

function appendLocalError(message: string): void {
  if (settingsError) { settingsError.textContent = message; settingsError.hidden = false; }
}

function appendAssistantNotice(message: string): void {
  if (!view) return;
  const item: AssistantMessage = {
    id: "local-notice-" + Date.now(), assistant_id: view.assistant.id,
    role: "assistant", content: message, created_at: new Date().toISOString(),
  };
  noticeMessageIDs.add(item.id);
  view = {...view, messages: [...view.messages, item]};
}

function keepPetClearOfPanel(): void {
  if (panelOpen) positionAtDock(false);
}

export function assistantTaskID(): string | undefined {
  return view?.assistant.pet_task_id;
}

function openPetDestination(): void {
  const taskID = assistantTaskID();
  if (taskID) {
    window.dispatchEvent(new CustomEvent("aha:assistant-open-task", {detail: taskID}));
    setPanelOpen(false);
    return;
  }
  setPanelOpen(!panelOpen);
}

function setPanelOpen(open: boolean): void {
  panelOpen = open;
  panel.hidden = !open;
  characterMenu.hidden = true;
  motionMenu.hidden = true;
  pet.setAttribute("aria-expanded", String(open));
  pet.classList.toggle("panel-open", open);
  if (open) {
    hideBubble();
    if (bubble) bubble.hidden = true;
      // Keep the companion visible above the panel instead of letting the
    // opaque dialog cover it. Full-screen roaming resumes when it closes.
    positionAtDock(false);
    window.setTimeout(() => {
      if (panelOpen) positionAtDock(false);
      input.focus();
    }, 80);
  } else {
    positionAtDock(true);
    void refreshHints();
  }
}

function currentPetLayout(): PetLayout {
  const petRect = layoutRect(pet);
  const panelRect = panel && !panel.hidden ? layoutRect(panel) : null;
  const elements: Array<{name: string; x: number; y: number; w: number; h: number}> = [];
  const selectors: Array<[string, string]> = [
    [".mobile-header", "mobile_header"],
    [".sidebar", "sidebar"],
    [".bottom-nav", "bottom_nav"],
    [".assistant-panel", "chat_panel"],
    [".assistant-composer", "chat_composer"],
    ["#assistant-messages", "chat_messages"],
    ["#assistant-settings", "settings_panel"],
  ];
  for (const [selector, name] of selectors) {
    const element = document.querySelector<HTMLElement>(selector);
    if (!element || element.hidden) continue;
    const rect = layoutRect(element);
    if (rect.width < 1 || rect.height < 1) continue;
    elements.push({name, x: Math.round(rect.x), y: Math.round(rect.y), w: Math.round(rect.width), h: Math.round(rect.height)});
  }
  return {
    viewport_width: layoutViewportWidth(),
    viewport_height: layoutViewportHeight(),
    scroll_y: Math.round(window.scrollY),
    pet: {x: Math.round(petRect.x), y: Math.round(petRect.y), w: Math.round(petRect.width), h: Math.round(petRect.height)},
    panel: panelRect ? {x: Math.round(panelRect.x), y: Math.round(panelRect.y), w: Math.round(panelRect.width), h: Math.round(panelRect.height)} : undefined,
    elements,
  };
}

// The first dock runs before the shell and lazy route have painted. Wait out
// the boot/loading cards, then validate the restored position (or pick a
// corner when there is none) against the real layout. A saved position is kept
// only when it is clear; otherwise the pet is re-docked and the safe point is
// persisted so the next load does not restore the occluding one again.
// Bounded so a stuck loader cannot keep the pet pinned to a corner forever.
function settleInitialDock(attempt = 0, savedPosition = false): void {
  if (panelOpen || dragging) return;
  if (document.querySelector(".boot-loading, .chunk-state") && attempt < 25) {
    window.setTimeout(() => settleInitialDock(attempt + 1, savedPosition), 120);
    return;
  }
  if (savedPosition) {
    if (!blockedAt(petX, petY)) return;
    // Force the correction even if a queued brain move would otherwise make
    // positionAtDock() back off, and persist it so the next load starts here.
    const point = dockPoint();
    stopPetMove();
    setPetPosition(point.x, point.y);
    saveLocalPetPosition();
    return;
  }
  positionAtDock(false);
}

function dockPoint(): {x: number; y: number} {
  if (panelOpen && panel && !panel.hidden) {
    // Default: sit inside the chat panel, just under its header and clear of
    // the composer. The owner can drag the pet anywhere from there.
    const rect = layoutRect(panel);
    const x = Math.max(8, rect.right - PET_SIZE - 10);
    const y = Math.max(rect.top + 8, Math.min(rect.top + 58, rect.bottom - PET_SIZE - 76));
    return {x, y};
  }
  // On phones the bottom navigation owns the lowest strip. Dock above it so
  // the pet does not cover the nav or the last card's action row.
  const nav = document.querySelector<HTMLElement>(".bottom-nav");
  const navHeight = nav && window.getComputedStyle(nav).display !== "none"
    ? layoutRect(nav).height
    : 0;
  const maxY = Math.max(12, layoutViewportHeight() - navHeight - PET_SIZE - 12);
  const rightX = Math.max(12, layoutViewportWidth() - PET_SIZE - 22);
  const leftX = 12;
  // A short landscape window has content right up to the bottom-right corner.
  // Prefer the usual corner, then the opposite corner and the side edges,
  // instead of parking the pet on top of a heading or an action button.
  const candidates = [
    {x: rightX, y: maxY},
    {x: leftX, y: maxY},
    {x: rightX, y: Math.max(12, Math.round((layoutViewportHeight() - navHeight - PET_SIZE) / 2))},
    {x: leftX, y: Math.max(12, Math.round((layoutViewportHeight() - navHeight - PET_SIZE) / 2))},
    {x: rightX, y: 12},
    {x: leftX, y: 12},
  ];
  return candidates.find(point => !blockedAt(point.x, point.y)) || candidates[0];
}

function hintPoint(hint: AssistantHint): {x: number; y: number} | null {
  if (hint.target_type !== "task") return null;
  const target = document.querySelector<HTMLElement>(`[data-task="${CSS.escape(hint.target_id)}"]`);
  if (!target) return null;
  const rect = layoutRect(target);
  if (rect.bottom < 40 || rect.top > layoutViewportHeight() - 80) return null;
  const gap = 10;
  let x = rect.right + gap;
  if (x + PET_SIZE > layoutViewportWidth() - 12) x = rect.left - PET_SIZE - gap;
  if (x < 12) x = 12;
  const y = Math.max(12, Math.min(layoutViewportHeight() - PET_SIZE - 12, rect.top + 12));
  return {x, y};
}

function safePoint(): {x: number; y: number} {
  // Global bottom layer: roam the viewport, but never park on top of the page
  // heading, a resource toolbar/empty state or an actual control.
  const maxX = Math.max(1, layoutViewportWidth() - PET_SIZE - 16);
  const maxY = Math.max(1, layoutViewportHeight() - PET_SIZE - 16);
  for (let attempt = 0; attempt < 24; attempt++) {
    const point = {x: 8 + Math.random() * maxX, y: 8 + Math.random() * maxY};
    if (!blockedAt(point.x, point.y)) return point;
  }
  return dockPoint();
}

function blockedAt(x: number, y: number): boolean {
  // Check the whole pet, not only its top-left point: its body can cover a
  // control even when the anchor lands on empty text.
  const size = pet ? layoutRect(pet).width : PET_SIZE;
  const points = [
    [x + 2, y + 2],
    [x + size - 2, y + 2],
    [x + 2, y + size - 2],
    [x + size - 2, y + size - 2],
    [x + size / 2, y + size / 2],
  ];
  const controlSelector = "button,a,input,select,textarea,[contenteditable='true'],.sidebar,.bottom-nav,.mobile-header,dialog,.assistant-panel";
  // Page headings and the resource copy/CTA are what the Owner reported the
  // pet covering. Block their text boxes, but not the whole card: a short
  // landscape viewport leaves no clear edge, and the blank part of a centered
  // empty state is a perfectly good parking spot.
  const textSelector = ".page-head h1,.page-head p,.resource-panel-toolbar strong,.resource-panel-toolbar p,.empty-state strong,.empty-state > span,.empty-state > button,.resource-tabs";
  return points.some(([px, py]) => {
    // elementsFromPoint, not elementFromPoint: the pet itself is hit-testable
    // and would otherwise mask the content underneath its current position.
    const element = document.elementsFromPoint(px, py).find(item => !item.closest(".assistant-layer"));
    if (!element) return false;
    return Boolean(element.closest(controlSelector) || element.closest(textSelector));
  });
}

function setPetMotion(moving: boolean): void {
  const character = currentCharacter();
  if (character.kind !== "video" || !character.src || petMoving === moving) return;
  petMoving = moving;
  const video = petArt.querySelector<HTMLVideoElement>("video.pet-video");
  if (!video) return;
  const src = moving && character.moveSrc ? character.moveSrc : character.src;
  if (video.getAttribute("src") === src) {
    void video.play().catch(() => undefined);
    return;
  }
  video.src = src;
  video.load();
  void video.play().catch(() => undefined);
}

function stopPetMove(): void {
  pet?.classList.remove("pet-moving");
  if (moveRAF) window.cancelAnimationFrame(moveRAF);
  moveRAF = 0;
  clearTrailGhosts();
  playMotion("idle");
}

function setPetPosition(x: number, y: number): void {
  petX = x;
  petY = y;
  pet.style.transform = `translate3d(${petX}px, ${petY}px, 0)`;
  positionBubble();
}

function clearTrailGhosts(): void {
  if (!trailLayer) return;
  for (const ghost of [...trailLayer.children]) ghost.remove();
}

function spawnTrailGhost(x: number, y: number, remainingMs: number): void {
  if (!trailLayer || !petArt) return;
  while (trailLayer.childElementCount >= 80) trailLayer.firstElementChild?.remove();
  const ghost = document.createElement("div");
  ghost.className = "assistant-pet-ghost";
  ghost.style.position = "absolute";
  ghost.style.top = "0";
  ghost.style.left = "0";
  ghost.style.width = `${PET_SIZE}px`;
  ghost.style.height = `${PET_SIZE}px`;
  ghost.style.opacity = ".35";
  ghost.style.pointerEvents = "none";
  ghost.style.transition = `opacity ${Math.max(80, remainingMs)}ms ease`;
  ghost.style.transform = `translate3d(${x}px, ${y}px, 0)`;
  ghost.appendChild(petArt.cloneNode(true));
  trailLayer.appendChild(ghost);
  window.requestAnimationFrame(() => {
    ghost.style.opacity = "0";
    ghost.classList.add("trail-fade");
  });
}

function walkPath(points: Array<{x: number; y: number} | [number, number]>, durationMs: number): void {
  if (points.length < 2) return;
  clearTrailGhosts();
  const duration = Math.max(1000, Math.min(30000, durationMs));
  const normalized = points.map(point => Array.isArray(point) ? {x: point[0], y: point[1]} : point);
  const coords = normalized.map(point => ({
    x: Math.max(8, Math.min(layoutViewportWidth() - PET_SIZE - 8, point.x * layoutViewportWidth() - PET_SIZE / 2)),
    y: Math.max(8, Math.min(layoutViewportHeight() - PET_SIZE - 8, point.y * layoutViewportHeight() - PET_SIZE / 2)),
  }));
  // Start from the current center, then follow the requested points.
  coords.unshift({x: petX, y: petY});
  const lengths: number[] = [0];
  let total = 0;
  for (let index = 1; index < coords.length; index++) {
    total += Math.hypot(coords[index].x - coords[index - 1].x, coords[index].y - coords[index - 1].y);
    lengths.push(total);
  }
  if (total < 1) return;
  stopPetMove();
  playMotion("walk");
  actionMoveUntil = Math.max(actionMoveUntil, Date.now() + duration + 500);
  roamPausedUntil = Math.max(roamPausedUntil, Date.now() + duration + 500);
  const started = performance.now();
  let lastTrailAt = 0;
  const frame = (now: number) => {
    const progress = Math.min(1, (now - started) / duration);
    const distance = progress * total;
    let index = 1;
    while (index < lengths.length - 1 && lengths[index] < distance) index++;
    const from = coords[index - 1];
    const to = coords[index];
    const segment = Math.max(1, lengths[index] - lengths[index - 1]);
    const local = Math.max(0, Math.min(1, (distance - lengths[index - 1]) / segment));
    setPetPosition(from.x + (to.x - from.x) * local, from.y + (to.y - from.y) * local);
    if (now - lastTrailAt > 95) {
      lastTrailAt = now;
      spawnTrailGhost(petX, petY, Math.max(0, started + duration - now));
    }
    if (progress < 1) {
      moveRAF = window.requestAnimationFrame(frame);
    } else {
      moveRAF = 0;
      clearTrailGhosts();
      playMotion("idle");
    }
  };
  moveRAF = window.requestAnimationFrame(frame);
}

// Move the pet along the page instead of teleporting it. The duration scales
// with distance and the walking class drives a visible gait on top.
function positionAt(point: {x: number; y: number}, force = false, fixedDuration = 0): void {
  if (petFrozen && !force) return;
  if (fixedDuration > 0) actionMoveUntil = Math.max(actionMoveUntil, Date.now() + fixedDuration + 500);
  const target = {
    x: Math.max(8, Math.min(layoutViewportWidth() - PET_SIZE - 8, point.x)),
    y: Math.max(8, Math.min(layoutViewportHeight() - PET_SIZE - 8, point.y)),
  };
  const distance = Math.hypot(target.x - petX, target.y - petY);
  if (distance < 4) {
    pet.classList.remove("pet-moving");
    setPetPosition(target.x, target.y);
    return;
  }
  stopPetMove();
  pet.classList.add("pet-moving");
  if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
    setPetPosition(target.x, target.y);
    return;
  }
  const startX = petX;
  const startY = petY;
  if (Math.abs(target.x - startX) > 4) facing = target.x < startX ? -1 : 1;
  playMotion("walk");
  const duration = fixedDuration > 0 ? fixedDuration : Math.max(900, Math.min(3200, distance * 9));
  const start = performance.now();
  const steps = Math.max(4, Math.round(distance / 18));
  const frame = (now: number) => {
    const progress = Math.min(1, (now - start) / duration);
    const eased = progress < 0.5 ? 2 * progress * progress : 1 - Math.pow(-2 * progress + 2, 2) / 2;
    const x = startX + (target.x - startX) * eased;
    const y = startY + (target.y - startY) * eased;
    const bob = Math.sin(progress * Math.PI * steps) * (progress < 0.92 ? 2 : 0);
    setPetPosition(x, y + bob);
    if (progress < 1) {
      moveRAF = window.requestAnimationFrame(frame);
      return;
    }
    moveRAF = 0;
    pet.classList.remove("pet-moving");
    setPetPosition(target.x, target.y);
    playMotion("idle");
    saveLocalPetPosition();
  };
  moveRAF = window.requestAnimationFrame(frame);
}

function positionAtDock(animate: boolean): void {
  if (Date.now() < actionMoveUntil) return;
  if (!animate) {
    stopPetMove();
    const point = dockPoint();
    setPetPosition(point.x, point.y);
    return;
  }
  positionAt(dockPoint());
}

function positionBubble(): void {
  if (!bubble || bubble.hidden) return;
  const speech = bubble.classList.contains("speech");
  const rect = layoutRect(pet);
  if (speech) {
    const width = Math.min(264, layoutViewportWidth() - 24);
    bubble.style.width = width + "px";
    const height = Math.max(1, bubble.offsetHeight || 0);
    const placement = computeSpeechBubblePlacement(
      {left: rect.left, top: rect.top, width: rect.width, height: rect.height},
      width, height, layoutViewportWidth(), layoutViewportHeight(),
    );
    clearBubbleTail();
    bubble.classList.add(placement.tail);
    bubble.style.left = placement.left + "px";
    bubble.style.top = placement.top + "px";
    bubble.style.setProperty("--tail-y", placement.tailY + "px");
    bubble.style.setProperty("--tail-x", placement.tailX + "px");
    return;
  }
  const width = Math.min(280, layoutViewportWidth() - 24);
  const height = bubble.offsetHeight || 0;
  let left = rect.left + rect.width / 2 - width / 2;
  left = Math.max(12, Math.min(layoutViewportWidth() - width - 12, left));
  let top = rect.top - height - 10;
  if (top < 8) top = rect.bottom + 10;
  if (top + height > layoutViewportHeight() - 8) top = Math.max(8, layoutViewportHeight() - height - 8);
  clearBubbleTail();
  bubble.style.width = width + "px";
  bubble.style.left = left + "px";
  bubble.style.top = top + "px";
}

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}
