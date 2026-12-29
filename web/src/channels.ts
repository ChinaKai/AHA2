import {formatDateTime} from "./date_time.js";
import {api} from "./api.js";
import {icon} from "./icons.js";
import {currentLocale, t, tr} from "./i18n.js";
import {bindModelSourceFields, buildModelSourceOptions, claudeCatalogFromWorkspace, modelSourceFieldsHTML, readModelSourceClaudeAccount, readModelSourceSelection, runtimeWorkspaceOptionsHTML} from "./model_source_picker.js";
import type {ModelSourceSelection} from "./model_source_picker.js";
import type {AgyAccount, ChannelConversationSummary, ChannelDelivery, DeadLetter, DeadLetterPage, ChannelGroupAccess, ChannelGroupWorkspaceOption, ChannelInstance, ChannelOnboardingOptions, ChannelOnboardingSession, ChannelPlugin, CodexAccount, Model, Project, Workspace} from "./types.js";

interface ChannelUIContext {
	models: Model[];
	accounts: CodexAccount[];
	// Managed Antigravity CLI accounts. An empty array means none configured;
	// the channel page always loads the list with the rest of its data.
	agyAccounts: AgyAccount[];
	projects: Project[];
	workspaces: Workspace[];
}

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function pluginState(plugin: ChannelPlugin): string {
  if (plugin.install_state !== "installed") return plugin.install_state === "missing" ? "文件缺失" : plugin.install_state === "incompatible" ? "协议不兼容" : "安装无效";
  return plugin.enabled ? "可用" : "已停用";
}

function instanceState(instance: ChannelInstance): string {
  if (instance.status === "retired") return "已归档";
  if (instance.effective_availability === "unavailable") return "提供方不可用";
  const labels: Record<string, string> = {draft: "待绑定", onboarding: "绑定中", ready: "已就绪", degraded: "运行异常", disabled: "已停用", error: "错误", retired: "已归档"};
  return labels[instance.status] || instance.status;
}

function objectValue(value: unknown): Record<string, unknown> {
	return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};
}

function stringList(config: Record<string, unknown>, key: string, defaults: string[]): string[] {
	return Array.isArray(config[key]) ? (config[key] as unknown[]).map(String) : defaults;
}

function channelErrorMessage(error: unknown): string {
	const typed = error as Error & {code?: string};
	if (typed?.code === "channel_revision_conflict") return "渠道设置已被其他更新修改，页面已刷新，请重新操作。";
	return error instanceof Error ? error.message : String(error);
}

function refreshAfterChannelConflict(error: unknown, refresh: () => Promise<void>): void {
	if ((error as {code?: string})?.code === "channel_revision_conflict") void refresh().catch(() => undefined);
}

export function channelPurgePreviewMessage(preview: {name: string; tasks: number; conversations: number; messages: number; attachments: number}): string {
	return `将永久删除“${preview.name}”及其本地归档：${preview.tasks} 个任务、${preview.conversations} 个会话、${preview.messages} 条消息、${preview.attachments} 个附件。此操作不可恢复，飞书后台应用不会自动删除。`;
}

export async function purgeRetiredChannelInstance(instanceID: string, revision = 0): Promise<"cancelled" | "name_mismatch" | "purged"> {
	const [instanceResult, previewResult] = await Promise.all([
		revision > 0 ? Promise.resolve(null) : api.channelInstance(instanceID),
		api.channelInstancePurgePreview(instanceID),
	]);
	const preview = previewResult.preview;
	if (!window.confirm(channelPurgePreviewMessage(preview))) return "cancelled";
	const confirmationName = window.prompt(`请输入实例名“${preview.name}”确认永久删除：`);
	if (confirmationName === null) return "cancelled";
	if (confirmationName !== preview.name) return "name_mismatch";
	await api.purgeChannelInstance(instanceID, confirmationName, revision > 0 ? revision : Number(instanceResult?.instance.revision || 0));
	return "purged";
}

async function completeConversation(taskID: string): Promise<unknown[]> {
	const items: unknown[] = [];
	let before: number | undefined;
	for (;;) {
		const response = await api.conversation(taskID, {before, limit: 500});
		items.push(...response.conversation.items);
		if (!response.conversation.has_more || response.conversation.next_before === undefined || response.conversation.next_before === before) break;
		before = response.conversation.next_before;
	}
	return items;
}

export async function exportRetiredChannelInstance(instanceID: string): Promise<void> {
	const instanceResult = await api.channelInstance(instanceID);
	const instance = instanceResult.instance;
	const [projects, workspaces, tasks, handoffs, deliveries] = await Promise.all([
		api.projects(), api.workspaces(instance.host_project_id), api.tasks(instance.host_project_id), api.channelHandoffs(instanceID), api.channelDeliveries(instanceID),
	]);
	const taskHistory = await Promise.all(tasks.tasks.map(async task => ({
		detail: await api.task(task.id),
		conversation: await completeConversation(task.id),
	})));
	const content = {
		exported_at: new Date().toISOString(),
		instance,
		endpoints: instanceResult.endpoints,
		project: projects.projects.find(project => project.id === instance.host_project_id) || null,
		workspaces: workspaces.workspaces,
		tasks: taskHistory,
		handoffs: handoffs.handoffs,
		deliveries: deliveries.deliveries,
	};
	const blobURL = URL.createObjectURL(new Blob([JSON.stringify(content, null, 2)], {type: "application/json"}));
	const link = document.createElement("a");
	link.href = blobURL;
	link.download = `${instance.name.replace(/[\\/:*?"<>|]+/g, "-") || "channel"}-archive.json`;
	link.click();
	window.setTimeout(() => URL.revokeObjectURL(blobURL), 0);
}

export function channelRuntimeSelection(config: Record<string, unknown>, context: ChannelUIContext): ModelSourceSelection {
  const runtime = objectValue(config.runtime_default);
  const modelID = String(runtime.model_id || "");
  const model = context.models.find(item => item.id === modelID);
  const accountID = String(runtime.codex_account_id || model?.codex_account_id || "");
  // Old saves stored only model_id + account. The catalog response hides
  // managed models, so an account is the remaining signal that the saved row
  // was an official selection. Never infer Provider in that case.
  const source = String(runtime.model_source || model?.source || (accountID ? "official" : ""));
  // The picker's account slot is source-specific: agy reads its own account
  // field so a Codex account can never leak into an agy selection (or back).
  const agyAccountID = source === "agy_native" ? String(runtime.agy_account_id || "") : "";
  return {
    source,
    modelID,
    wireModel: String(runtime.wire_model || model?.wire_model || ""),
    accountID: source === "agy_native" ? agyAccountID : accountID,
  };
}

export function channelRuntimeOptionsFor(config: Record<string, unknown>, context: ChannelUIContext, instance?: ChannelInstance,
  selectedID = instance?.runtime_workspace_id || instance?.host_workspace_id || "", selection = channelRuntimeSelection(config, context)) {
  const workspace = (context.workspaces || []).find(item => item.id === selectedID);
  const options = buildModelSourceOptions(context.models, context.accounts, claudeCatalogFromWorkspace(workspace), selection,
    {allowAuto: true, workspace, agyProbe: workspace?.capabilities?.agy, agyAccounts: context.agyAccounts});
  return {selection, options};
}

export type ChannelFallbackEntry = {
  model_source: string;
  model_id: string;
  wire_model: string;
  codex_account_id: string;
  claude_account_id: string;
  agy_account_id: string;
  reasoning_effort: string;
};

// channelFallbackEntries reads the stored chain. Only an array on
// runtime_default.fallback_models is meaningful; anything else means "none".
export function channelFallbackEntries(config: Record<string, unknown>): ChannelFallbackEntry[] {
  const runtime = objectValue(config.runtime_default);
  const raw = runtime.fallback_models;
  if (!Array.isArray(raw)) return [];
  return raw.slice(0, 3).map(value => {
    const item = objectValue(value);
    return {
      model_source: String(item.model_source || "provider"),
      model_id: String(item.model_id || ""),
      wire_model: String(item.wire_model || ""),
      codex_account_id: String(item.codex_account_id || ""),
      claude_account_id: String(item.claude_account_id || ""),
      agy_account_id: String(item.agy_account_id || ""),
      reasoning_effort: String(item.reasoning_effort || ""),
    };
  });
}

export function readChannelFallbackEntries(host: HTMLElement): ChannelFallbackEntry[] {
  const rows = [...host.querySelectorAll<HTMLElement>("[data-channel-fallback-row]")];
  return rows.map(row => {
    const index = row.getAttribute("data-channel-fallback-row") || "0";
    const prefix = `channel-fallback-${index}`;
    const picked = readModelSourceSelection(prefix);
    return {
      model_source: picked.model_source,
      model_id: picked.model_id,
      wire_model: picked.wire_model,
      codex_account_id: picked.codex_account_id,
      claude_account_id: readModelSourceClaudeAccount(prefix),
      agy_account_id: picked.agy_account_id,
      reasoning_effort: "",
    };
  });
}

function channelFallbackSelection(entry: ChannelFallbackEntry): ModelSourceSelection {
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

function newChannelFallbackEntry(selection: ModelSourceSelection): ChannelFallbackEntry {
  const source = selection.source || "provider";
  return {
    model_source: source,
    model_id: source === "provider" ? String(selection.modelID || "") : "",
    wire_model: String(selection.wireModel || ""),
    codex_account_id: source === "official" ? String(selection.accountID || "") : "",
    claude_account_id: "",
    agy_account_id: source === "agy_native" ? String(selection.accountID || "") : "",
    reasoning_effort: "",
  };
}

function channelFallbackEditor(config: Record<string, unknown>, context: ChannelUIContext, instance: ChannelInstance | undefined,
  workspaceID: string | undefined, fallbacks: ChannelFallbackEntry[]): string {
  const workspace = (context.workspaces || []).find(item => item.id === workspaceID);
  const optionsFor = (entry: ChannelFallbackEntry) => buildModelSourceOptions(
    context.models, context.accounts, claudeCatalogFromWorkspace(workspace), channelFallbackSelection(entry),
    {workspace, agyProbe: workspace?.capabilities?.agy, agyAccounts: context.agyAccounts},
  );
  const rows = fallbacks.map((entry, index) => {
    const prefix = `channel-fallback-${index}`;
    return `<div class="model-fallback-row" data-channel-fallback-row="${index}">
      <span class="model-fallback-order" aria-hidden="true">${index + 1}</span>
      <div class="model-fallback-fields">${modelSourceFieldsHTML(prefix, optionsFor(entry), channelFallbackSelection(entry))}</div>
      <div class="model-fallback-actions">
        <button type="button" data-channel-fallback-up="${index}" aria-label="${tr("上移")}" ${index === 0 ? "disabled" : ""}>↑</button>
        <button type="button" data-channel-fallback-down="${index}" aria-label="${tr("下移")}" ${index === fallbacks.length - 1 ? "disabled" : ""}>↓</button>
        <button type="button" data-channel-fallback-remove="${index}" aria-label="${tr("删除")}">${tr("删除")}</button>
      </div>
    </div>`;
  }).join("") || `<small class="field-help">${tr("还没有备用模型。")}</small>`;
  return `<div class="model-fallback-block" data-channel-fallback-block>
    <div class="model-fallback-head"><strong>${tr("备用模型（最多 3 个）")}</strong><button type="button" data-channel-fallback-add ${fallbacks.length >= 3 ? "disabled" : ""}>${tr("添加备用模型")}</button></div>
    <p class="channel-runtime-help">${tr("主模型因认证或限速失败时按顺序自动兜底切换，不会改写主模型设置。")}</p>
    <div data-channel-fallback-host>${rows}</div>
  </div>`;
}

export function bindChannelFallbackPickers(context: ChannelUIContext, workspaceID: string | undefined, entries: ChannelFallbackEntry[]): void {
  const workspace = (context.workspaces || []).find(item => item.id === workspaceID);
  entries.forEach((entry, index) => {
    const options = buildModelSourceOptions(
      context.models, context.accounts, claudeCatalogFromWorkspace(workspace), channelFallbackSelection(entry),
      {workspace, agyProbe: workspace?.capabilities?.agy, agyAccounts: context.agyAccounts},
    );
    bindModelSourceFields(`channel-fallback-${index}`, options);
  });
}

export function bindChannelFallbackControls(host: HTMLElement, current: () => ChannelFallbackEntry[],
  rerender: (fallbacks: ChannelFallbackEntry[]) => void, primary: () => ModelSourceSelection): void {
  host.querySelector<HTMLButtonElement>("[data-channel-fallback-add]")?.addEventListener("click", () => {
    const entries = current();
    if (entries.length >= 3) return;
    rerender([...entries, newChannelFallbackEntry(primary())]);
  });
  for (const button of host.querySelectorAll<HTMLElement>("[data-channel-fallback-up], [data-channel-fallback-down], [data-channel-fallback-remove]")) {
    button.addEventListener("click", () => {
      const entries = current();
      if (button.hasAttribute("data-channel-fallback-up")) {
        const index = Number(button.getAttribute("data-channel-fallback-up"));
        if (index > 0) [entries[index - 1], entries[index]] = [entries[index], entries[index - 1]];
      } else if (button.hasAttribute("data-channel-fallback-down")) {
        const index = Number(button.getAttribute("data-channel-fallback-down"));
        if (index >= 0 && index < entries.length - 1) [entries[index + 1], entries[index]] = [entries[index], entries[index + 1]];
      } else {
        const index = Number(button.getAttribute("data-channel-fallback-remove"));
        if (index >= 0) entries.splice(index, 1);
      }
      rerender(entries);
    });
  }
}

export function channelRuntimeEditor(config: Record<string, unknown>, context: ChannelUIContext, instance?: ChannelInstance,
  workspaceID?: string, currentSelection?: ModelSourceSelection, fallbacks?: ChannelFallbackEntry[]): string {
  const {selection, options} = channelRuntimeOptionsFor(config, context, instance, workspaceID, currentSelection);
  const chain = fallbacks ?? channelFallbackEntries(config);
  return `<fieldset class="channel-runtime-editor"><legend>运行模型</legend>${modelSourceFieldsHTML("channel-runtime", options, selection)}<small>私聊和群聊共用。官方来源会同时确定账号和模型；不可用的账号或模型不可选。</small>${channelFallbackEditor(config, context, instance, workspaceID || instance?.runtime_workspace_id || instance?.host_workspace_id, chain)}</fieldset>`;
}

function formatChannelTime(value?: string): string {
  return formatDateTime(value) || "—";
}

function openChannelSettings(instance: ChannelInstance, context: ChannelUIContext, uiOptions: {refresh: () => Promise<void>; setMessage: (kind: "error" | "success", message: string) => void}): void {
  document.querySelector("#channel-settings-dialog")?.remove();
  const config = objectValue(instance.config);
  const dialog = document.createElement("dialog");
  dialog.id = "channel-settings-dialog";
  dialog.className = "channel-settings-dialog";
  dialog.innerHTML = `<div class="dialog-head"><div><h2>渠道设置</h2><p>${escapeHTML(instance.name)}</p></div><button type="button" class="icon-button" data-close aria-label="${t("common.closeDialog")}">${icon("close")}</button></div>
    <div class="dialog-body">
      <label>${tr("运行工作区")}<select name="runtime_workspace_id">${runtimeWorkspaceOptionsHTML(
        context.workspaces, instance.host_project_id, instance.runtime_workspace_id || instance.host_workspace_id,
      )}</select></label>
      <div data-channel-runtime-editor></div>
      <fieldset><legend>消息通知</legend><label class="channel-check"><input type="checkbox" name="notify_task_status" ${config.notify_task_status === true ? "checked" : ""}>普通 Task 状态变更推送到飞书私聊助手</label><small>仅推送等待处理、完成、失败或中断等状态；不会推送普通消息、过程输出或渠道宿主 Task。</small></fieldset>
      <small>群聊的只读工作区和知识库按群在「会话」里配置。</small>
    </div>
    <div class="dialog-actions"><button type="button" data-close>取消</button><button type="button" class="primary" data-save>保存设置</button></div>`;
  document.body.append(dialog);
  dialog.showModal();
  const workspaceSelect = dialog.querySelector<HTMLSelectElement>('select[name="runtime_workspace_id"]')!;
  const runtimeHost = dialog.querySelector<HTMLElement>("[data-channel-runtime-editor]")!;
  let fallbackDraft = channelFallbackEntries(config);
  const selectionFromPrimary = (): ModelSourceSelection => {
    const selected = readModelSourceSelection("channel-runtime");
    return {
      source: selected.model_source, modelID: selected.model_id, wireModel: selected.wire_model,
      accountID: selected.model_source === "agy_native" ? selected.agy_account_id : selected.codex_account_id,
    };
  };
  const renderRuntime = (selection = selectionFromPrimary()) => {
    const workspaceID = workspaceSelect.value;
    runtimeHost.innerHTML = channelRuntimeEditor(config, context, instance, workspaceID, selection, fallbackDraft);
    bindModelSourceFields("channel-runtime", channelRuntimeOptionsFor(config, context, instance, workspaceID, selection).options);
    bindChannelFallbackPickers(context, workspaceID, fallbackDraft);
    bindChannelFallbackControls(
      runtimeHost,
      () => readChannelFallbackEntries(runtimeHost),
      entries => { fallbackDraft = entries; renderRuntime(selectionFromPrimary()); },
      () => selectionFromPrimary(),
    );
  };
  renderRuntime(channelRuntimeSelection(config, context));
  workspaceSelect.addEventListener("change", () => {
    fallbackDraft = readChannelFallbackEntries(runtimeHost);
    renderRuntime(selectionFromPrimary());
  });
  const close = () => { dialog.close(); dialog.remove(); };
  dialog.querySelectorAll("[data-close]").forEach(button => button.addEventListener("click", close));
  dialog.addEventListener("cancel", event => { event.preventDefault(); close(); });
  const saveButton = dialog.querySelector<HTMLButtonElement>("[data-save]");
  saveButton?.addEventListener("click", () => {
    void (async () => {
      const runtimeSelection = readModelSourceSelection("channel-runtime");
      const configUpdate = {
        runtime_default: {...runtimeSelection, fallback_models: readChannelFallbackEntries(runtimeHost)},
        runtime_assistant_dm: {inherit: true},
        runtime_group_digital_human: {inherit: true},
        notify_task_status: Boolean(dialog.querySelector<HTMLInputElement>('input[name="notify_task_status"]')?.checked),
      };
      if (saveButton) saveButton.disabled = true;
      try {
        const saved = await api.updateChannelInstance(instance.id, {config: configUpdate, runtime_workspace_id: workspaceSelect.value}, instance.revision);
        if (saved.instance.runtime_workspace_id !== instance.runtime_workspace_id) {
          window.dispatchEvent(new Event("aha:runtime-workspace-changed"));
        }
        close();
        uiOptions.setMessage("success", "渠道设置已保存。");
        await uiOptions.refresh();
      } catch (error) {
        uiOptions.setMessage("error", channelErrorMessage(error));
        refreshAfterChannelConflict(error, uiOptions.refresh);
        if (saveButton) saveButton.disabled = false;
      }
    })();
  });
}

export const channelDeliveryConfirmMessages = {
  get replay() { return t("deadLetter.replayPrompt"); },
  get skip() { return t("deadLetter.skipPrompt"); },
};

export function renderChannelDeliveryIssues(instanceID: string, deliveries: (DeadLetter | ChannelDelivery)[], total?: number, unknown?: number): string {
  const deadLetters = deliveries.filter(item => !("state" in item) || item.state === "dead_letter");
  if (!deadLetters.length) return "";
  const conversations = new Set<string>();
  const rows = deadLetters.map(item => {
    const code = item.last_error_code || "—";
    const hint = hookLabels[code];
    const conversation = "conversation_id" in item ? item.conversation_id : "";
    if (conversation) conversations.add(conversation);
    const outcome = "unknown" in item ? t(item.unknown ? "deadLetter.unknown" : "deadLetter.failed") : "";
    return `<li class="channel-delivery-issue">
      <div><code>${escapeHTML(item.id)}</code>
        <small>${escapeHTML(t("deadLetter.info", {time: formatChannelTime(item.created_at), attempts: item.attempts, code}))}</small>
        ${conversation ? `<small>${outcome} · ${escapeHTML(conversation)}</small>` : ""}
        ${hint && currentLocale() === "zh-CN" ? `<small>${escapeHTML(hint)}</small>` : ""}</div>
      <span><button type="button" data-channel-delivery-action="replay" data-channel-delivery-id="${escapeHTML(item.id)}" data-channel-instance-id="${escapeHTML(instanceID)}">${tr("重放")}</button><button type="button" data-channel-delivery-action="skip" data-channel-delivery-id="${escapeHTML(item.id)}" data-channel-instance-id="${escapeHTML(instanceID)}">${tr("跳过")}</button></span>
    </li>`;
  }).join("");
  const buttons = [...conversations].map(id => `<button type="button" data-skip-conversation="${escapeHTML(id)}">${t("deadLetter.bulk")} · ${escapeHTML(id)}</button>`).join("");
  return `<section class="channel-delivery-issues"><header><strong>${t("deadLetter.heading")}</strong><span class="status bad">${t("deadLetter.total", {total: total ?? deadLetters.length, unknown: unknown ?? 0})}</span></header>
    <div class="channel-instance-actions">${buttons}</div><ul>${rows}</ul></section>`;
}

const deliveryIssueCache = new Map<string, {at: number; page: DeadLetterPage}>();
type DeliveryFeedback = {refresh: () => Promise<void>; setMessage: (kind: "error" | "success", message: string) => void};

async function openDeadLetterBatch(instance: string, conversation: string, feedback: DeliveryFeedback): Promise<void> {
  const dialog = document.createElement("dialog");
  dialog.className = "dead-letter-dialog";
  dialog.innerHTML = `<header><strong>${t("deadLetter.title")}</strong><button type="button" data-close>${t("deadLetter.close")}</button></header>
    <p>${escapeHTML(t("deadLetter.scope", {instance, conversation}))}</p>
    <p>${t("deadLetter.caution")}</p><div data-review aria-busy="true"><progress></progress></div>`;
  dialog.querySelector("[data-close]")!.addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => dialog.remove(), {once: true});
  document.body.append(dialog);
  dialog.showModal();
  const review = dialog.querySelector<HTMLElement>("[data-review]")!;
  const items: DeadLetter[] = [];
  try {
    let cursor = "";
    do {
      const page = await api.channelDeadLetters(instance, cursor, conversation);
      if (!dialog.open) return;
      if (page.items.some(item => item.conversation_id !== conversation || !item.version || typeof item.unknown !== "boolean")) throw new Error("invalid dead letter");
      items.push(...page.items);
      cursor = page.next_cursor || "";
    } while (cursor && items.length < 1000);
  } catch {
    review.textContent = t("deadLetter.loadError");
    return;
  } finally {
    review.removeAttribute("aria-busy");
  }
  if (!items.length) {
    review.textContent = t("deadLetter.empty");
    return;
  }
  review.innerHTML = `<small>${t("deadLetter.order")}</small>
    <label>${t("deadLetter.oldest")} <input type="number" min="1" max="${items.length}" value="${items.length}"></label>
    <div class="dead-letter-list">${items.map(d => `<label><input type="checkbox" checked><span><code>${escapeHTML(d.id)}</code>
      <small>${escapeHTML(d.updated_at)} · ${t(d.unknown ? "deadLetter.unknown" : "deadLetter.failed")}</small></span></label>`).join("")}</div>
    <footer><strong aria-live="polite"></strong><button type="button" class="primary" data-confirm-skip>${t("deadLetter.confirm")}</button></footer>`;
  const boxes = [...review.querySelectorAll<HTMLInputElement>('[type="checkbox"]')];
  const count = review.querySelector<HTMLInputElement>('[type="number"]')!;
  const confirm = review.querySelector<HTMLButtonElement>("[data-confirm-skip]")!;
  let selected: DeadLetter[] = [];
  function update() {
    selected = items.filter((_, index) => boxes[index].checked);
    review.querySelector("strong")!.textContent = t("deadLetter.selected", {count: selected.length, unknown: selected.filter(d => d.unknown).length});
    confirm.disabled = !selected.length;
  }
  count.addEventListener("input", () => {
    boxes.forEach((box, index) => { box.checked = count.validity.valid && index < count.valueAsNumber; });
    update();
  });
  boxes.forEach(box => box.addEventListener("change", () => { count.value = ""; update(); }));
  update();
  confirm.addEventListener("click", async () => {
    const refs = selected.map(({id, version, unknown}) => ({id, version, unknown}));
    dialog.close();
    deliveryIssueCache.delete(instance);
    try {
      const result = await api.skipChannelDeadLetters(instance, conversation, refs);
      feedback.setMessage(result.rejected ? "error" : "success", t("deadLetter.result", result));
    } catch {
      feedback.setMessage("error", t("deadLetter.error"));
    }
    await feedback.refresh().catch(() => undefined);
  }, {once: true});
}

async function loadChannelDeliveryIssues(host: HTMLElement, instanceID: string, bindActions: (host: HTMLElement) => void, feedback: DeliveryFeedback): Promise<void> {
  const history = [""];
  async function load(cursor: string, back = false) {
    host.querySelectorAll("button").forEach(button => { button.disabled = true; });
    try {
      const cached = !cursor && deliveryIssueCache.get(instanceID);
      const page = cached && Date.now() - cached.at < 5000 ? cached.page : await api.channelDeadLetters(instanceID, cursor);
      if (!host.isConnected) return;
      if (!cursor && (!cached || page !== cached.page)) deliveryIssueCache.set(instanceID, {at: Date.now(), page});
      if (back) history.pop();
      else if (cursor) history.push(cursor);
      host.innerHTML = renderChannelDeliveryIssues(instanceID, page.items, page.total, page.unknown);
      host.hidden = !host.innerHTML && history.length === 1;
      bindActions(host);
      host.querySelectorAll<HTMLButtonElement>("[data-skip-conversation]").forEach(button => {
        button.onclick = () => void openDeadLetterBatch(instanceID, button.dataset.skipConversation!, feedback);
      });
      if (history.length > 1 || page.next_cursor) {
        const nav = document.createElement("nav");
        nav.innerHTML = `<button type="button" ${history.length === 1 ? "disabled" : ""}>${t("deadLetter.prev")}</button>
          <button type="button" ${page.next_cursor ? "" : "disabled"}>${t("deadLetter.next")}</button>`;
        const [prev, next] = nav.querySelectorAll("button");
        prev.onclick = () => void load(history[history.length - 2], true);
        next.onclick = () => void load(page.next_cursor!);
        host.append(nav);
      }
    } catch {
      host.hidden = false;
      host.textContent = t("deadLetter.loadError");
    }
  }
  await load("");
}

function conversationBoundTask(item: ChannelConversationSummary): string {
  if (!item.bound_task_id) return "未绑定";
  return [item.bound_task_code, item.bound_task_title].filter(Boolean).join(" · ") || item.bound_task_id;
}

interface GroupWebhook {
  wake_bot_id?: string;
  wake_available?: boolean;
  wake_bots?: {id: string; name: string}[];
  cleanup_failed?: boolean;
  mode: "app" | "auto" | "webhook";
  topics: boolean;
  configured: boolean;
  verified: boolean;
  awaiting_code: boolean;
  ready: boolean;
  limited: boolean;
  shared: boolean;
  signed: boolean;
  revision: string;
  last_result: string;
  last_failure: string;
  last_at: string;
}

const hookLabels: Record<string, string> = {
  test_accepted: "飞书已接受测试消息，请去目标群核对",
  verified: "已核对测试消息",
  test_failed: "测试未成功",
  test_unknown: "测试结果未知，请先核对群消息",
  provider_accepted: "飞书已接受备用消息，无法确认是否收到提醒",
  confirmed_failure: "备用消息未发送成功",
  unknown: "结果未知，请先核对群消息，避免重复发送",
  feishu_monthly_quota_exceeded: "月限拒绝，未能切换备用发送。额度恢复后核对消息，按需手动重放。",
  feishu_webhook_unverified: "目标群未确认，消息已进死信。确认落点后按需手动重放。",
  feishu_webhook_mention_unavailable: "指定的 @ 对象不可用，消息未发送。请核对本群成员和任务联系人授权。",
  feishu_webhook_file_unsupported: "备用机器人不支持普通文件。请单独核对正文和图片，勿重复发送。",
  feishu_webhook_media_invalid: "无法核对附件或图片资源，本条未发送",
  feishu_webhook_image_unavailable: "图片上传失败或缺少可用图片资源，本条未发送",
  feishu_webhook_image_too_large: "图片大小不符合要求，需大于 0 且不超过 10 MB",
  feishu_webhook_body_unconfirmed: "正文未确认发送成功，已停止发送该附件",
  feishu_webhook_upload_complete: "上传后通道配置或额度状态变化，已停止发送",
  feishu_webhook_too_large: "请求超过 20 KB，请缩短答复后另发",
  feishu_webhook_rate_limited: "发送太频繁，请稍后再试",
  feishu_webhook_receipt_invalid: "原回执与本群绑定不符",
  feishu_webhook_receipt_missing: "无法确定原问题",
  feishu_webhook_binding_changed: "群绑定、渠道状态或配置已变化",
  feishu_webhook_lease_expired: "发送前投递租约已失效，本条未发送",
  feishu_webhook_reserve_timeout: "发送前检查超时，本条未发送",
  feishu_webhook_reserve_canceled: "发送前检查已取消，本条未发送",
  feishu_webhook_reserve_failed: "发送前检查失败，本条未发送",
  feishu_webhook_topic_disabled: "未允许转发话题",
  feishu_webhook_prior_unknown: "原机器人投递结果未知，已停止切换",
  feishu_webhook_unknown: "飞书是否收到了消息尚不明确，请先核对群消息",
  feishu_webhook_redirect: "飞书地址发生跳转，已拦截",
  feishu_webhook_rejected: "飞书拒绝了请求，请检查签名、关键词和 IP 白名单",
  feishu_webhook_secret_missing: "凭据不可用，请重新填写",
};

export function groupWebhookFields(h: GroupWebhook): string {
  const bots = h.wake_bots ?? [];
  const canWake = h.wake_available && bots.length > 0;
  const bound = canWake && bots.some(bot => bot.id === h.wake_bot_id);
  const verification = !h.configured ? "未设置备用机器人" : h.verified ? "已确认目标群" : "目标群未确认";
  const quota = h.limited ? "本月额度已用尽，自动模式次月起对新消息重试原机器人" : "未检测到月限";
  const disabled = !h.ready ? "disabled" : "";
  return `<section class="hook-state">
    <strong>${verification}</strong>
    ${h.cleanup_failed ? `<small role="alert" class="hook-error">设置已保存，旧凭据已解绑，但本地清理失败。无需重新提交，请联系管理员处理残留。</small>` : ""}
    ${h.limited ? `<small>私聊、未配置备用的群和其他无法切换的消息被月限拒绝后会进死信。额度恢复后，在「投递异常」核对并按需手动重放。</small>` : ""}
    <small>${h.shared ? "同一企业" : "当前渠道"} · ${quota}${h.ready ? "" : " · 渠道未就绪"}</small>
    ${h.last_result ? `<small>最近结果 · ${escapeHTML(hookLabels[h.last_result] || h.last_result)} · ${escapeHTML(formatChannelTime(h.last_at))}</small>` : ""}
    ${h.last_failure ? `<small class="hook-error">上次失败 · ${escapeHTML(hookLabels[h.last_failure] || h.last_failure)}</small>` : ""}
    ${h.limited ? `<button type="button" data-hook-action="resume">提前恢复自动模式下的原机器人</button>` : ""}
  </section>
  <label>群消息发送方式<select data-hook-mode>
    <option value="app" ${h.mode === "app" ? "selected" : ""}>仅原机器人（关闭并删除备用凭据）</option>
    <option value="auto" ${h.mode === "auto" ? "selected" : ""}>自动 · 仅明确达到月限时切换</option>
    <option value="webhook" ${h.mode === "webhook" ? "selected" : ""}>仅 Webhook · 合格群消息直接发送</option>
  </select></label>
  <section data-hook-options ${h.mode === "app" ? "hidden" : ""}>
    <small data-hook-only-warning class="hook-error" ${h.mode === "webhook" ? "" : "hidden"}>仅 Webhook 模式下，未确认目标群时，群消息会直接进死信，不会改用原机器人。确认后需手动重放。</small>
    <label class="channel-check"><input type="checkbox" data-hook-topics ${h.topics ? "checked" : ""}>允许把话题答复发到群里</label>
    <small>备用回复是同群独立消息，不在原话题内。全群可见提问人、问题摘要和答复。关闭此项时，自动模式仍尝试原机器人，仅 Webhook 模式下话题答复会失败。</small>
    <label class="channel-check"><input type="checkbox" data-hook-wake ${bound ? "checked" : ""} ${canWake ? "" : "disabled"}>${tr("@ 备用机器人也唤醒")}</label>
    <small>${tr("需先确认目标群，授予原应用读取群消息的权限，并为本群开启「接收全量消息」。此开关不改变收件和发送方式。")}</small>
    ${!bots.length ? `<small>${tr("没有可确认的机器人 Open ID。旧记录可能缺少此信息，请在本群同一条消息里重新点选 @ 原机器人和备用机器人，附上正文，稍后刷新状态。")}</small>` : ""}
    ${h.wake_bot_id && !bound ? `<small class="hook-error">${tr("原绑定已失效，请核对权限和机器人后重新选择。")}</small>` : ""}
    <label data-hook-target ${bound ? "" : "hidden"}>${tr("选择本群的备用机器人")}
      <select data-hook-bot>
        <option value="">${tr("请选择机器人")}</option>
        ${bots.map(bot => `<option value="${escapeHTML(bot.id)}" ${bound && bot.id === h.wake_bot_id ? "selected" : ""}>${escapeHTML(bot.name || tr("未命名机器人"))} · ${escapeHTML(bot.id)}</option>`).join("")}
      </select>
      <code data-hook-open-id>${bound ? escapeHTML(h.wake_bot_id) : ""}</code>
      <small>${tr("同名时请核对 Open ID。更换地址、密钥或重新测试后需要重新绑定。")}</small>
    </label>
    <label>飞书 Webhook 地址<input data-hook-url type="password" autocomplete="new-password" spellcheck="false" placeholder="${h.configured ? "已保存，留空保留" : "粘贴本群自定义机器人的地址"}"></label>
    <label>签名密钥（可选）<input data-hook-key type="password" autocomplete="new-password" spellcheck="false" placeholder="${h.signed ? "已设置，替换地址时请重填" : "启用签名校验时填写"}"></label>
    <small>更换地址或签名请一起重填，保存后需重新确认。仅保存不会试发。私聊和交互卡片仍走原机器人。备用支持群文字和图片，图片需由原应用上传。普通文件无法走备用，失败详情见「投递异常」。</small>
  </section>
  <div class="hook-actions"><button type="button" class="primary" data-hook-action="save">保存设置</button>
    ${h.configured ? `<button type="button" data-hook-action="test" ${disabled}>发送测试消息…</button>` : ""}
  </div>
  ${h.awaiting_code ? `<section class="hook-state"><label>核对群名和群 ID 后，填入该群测试消息中的确认码<input data-hook-code autocomplete="off" maxlength="10" placeholder="10 分钟内有效"></label>
    <button type="button" data-hook-action="confirm" ${disabled}>确认消息发到了本群</button></section>` : ""}`;
}

function openGroupWebhook(instanceID: string, chatID: string, name: string): void {
  const path = `/api/v1/channel-instances/${encodeURIComponent(instanceID)}/conversations/groups/${encodeURIComponent(chatID)}/webhook`;
  const dialog = document.createElement("dialog");
  dialog.className = "channel-hook-dialog";
  dialog.setAttribute("aria-label", "群备用发送");
  dialog.innerHTML = `<div class="dialog-head"><div><h2>群备用发送</h2><p>${escapeHTML(name)} · ${escapeHTML(chatID)}</p></div>
    <button type="button" class="icon-button" data-hook-close aria-label="关闭">${icon("close")}</button></div>
    <div class="dialog-body"><fieldset></fieldset><p role="status"></p></div>
    <div class="dialog-actions"><button type="button" data-hook-reload>刷新状态</button><button type="button" data-hook-close>关闭</button></div>`;
  document.body.append(dialog);
  dialog.showModal();
  const fields = dialog.querySelector("fieldset")!;
  const status = dialog.querySelector<HTMLElement>('[role="status"]')!;
  const reload = dialog.querySelector<HTMLButtonElement>("[data-hook-reload]")!;
  dialog.addEventListener("close", () => dialog.remove(), {once: true});
  dialog.querySelectorAll("[data-hook-close]").forEach(button => button.addEventListener("click", () => dialog.close()));
  let state: GroupWebhook | undefined;
  const input = (key: string) => fields.querySelector<HTMLInputElement>(`[data-hook-${key}]`)!;
  const request = async (payload?: Record<string, unknown>) => {
    if (fields.disabled) return;
    fields.disabled = reload.disabled = true;
    status.textContent = payload ? "正在处理…" : "正在读取群设置…";
    try {
      const {webhook} = await api.request<{webhook: GroupWebhook}>(path, payload
        ? {method: "POST", body: JSON.stringify({...payload, revision: state?.revision})} : {});
      if (!dialog.open) return;
      state = webhook;
      fields.innerHTML = groupWebhookFields(webhook);
      status.textContent = payload?.action === "save" ? "已保存，未发测试消息。" :
        payload?.action === "test" ? (webhook.awaiting_code ? "请在目标群查看确认码。" : "请查看最近结果和上次失败。") :
        payload?.action === "confirm" ? "已确认该群。" : "";
    } catch (error) {
      const code = (error as {code?: string})?.code;
      status.textContent = code === "channel_revision_conflict" ? "配置已变化，请刷新状态后再操作。" :
        code === "feishu_webhook_code_invalid" ? "确认码错误或已过期，请核对群和最新测试消息。" :
        code === "feishu_webhook_settings_failed" && payload?.action === "save" ? "保存失败，请检查飞书地址、密钥和群绑定。一个地址只能绑定本渠道的一个群。" :
        "操作结果未知，请刷新状态并核对群消息。";
    } finally {
      fields.disabled = reload.disabled = false;
    }
  };
  fields.addEventListener("change", () => {
    fields.querySelector<HTMLElement>("[data-hook-open-id]")!.textContent = input("bot").value;
    fields.querySelector<HTMLElement>("[data-hook-target]")!.hidden = !input("wake").checked;
    fields.querySelector<HTMLElement>("[data-hook-options]")!.hidden = input("mode").value === "app";
    fields.querySelector<HTMLElement>("[data-hook-only-warning]")!.hidden = input("mode").value !== "webhook";
  });
  fields.addEventListener("click", event => {
    const action = (event.target as HTMLElement).closest<HTMLButtonElement>("[data-hook-action]")?.dataset.hookAction;
    if (!state || !action || fields.disabled) return;
    const mode = input("mode").value;
    const topics = input("topics").checked;
    const address = input("url").value.trim();
    const signing_key = input("key").value.trim();
    const wake = mode !== "app" && !address && input("wake").checked;
    const wake_bot_id = wake ? input("bot").value : "";
    if (action === "save") {
      if (wake && !wake_bot_id) {
        status.textContent = tr("请先选择本群的备用机器人。");
        input("bot").focus();
        return;
      }
      if (mode !== "app" && !address && (!state.configured || signing_key)) {
        status.textContent = "请填写本群 Webhook 地址。更换密钥时也要重填地址。";
        return;
      }
      if (mode === "app" && state.configured && !window.confirm("关闭备用发送并删除本群保存的地址和密钥？")) return;
      input("url").value = input("key").value = "";
      void request(mode === "app" ? {action, mode} : {action, mode, topics, address, signing_key, wake_bot_id});
      return;
    }
    if (mode !== state.mode || topics !== state.topics || (wake && !wake_bot_id) || wake_bot_id !== (state.wake_bot_id || "") || address || signing_key) {
      status.textContent = "设置有改动，请先保存或刷新状态。";
      return;
    }
    if (action === "test" && window.confirm(`将向已保存的地址实际发送一条确认码，预期群为“${name}”（${chatID}）。重新确认前，需要走备用的群消息会进死信，需手动重放。现在发送？`)) {
      void request({action, confirm_send: true});
    } else if (action === "confirm") {
      void request({action, code: input("code").value.trim()});
    } else if (action === "resume" && window.confirm(`让${state.shared ? "同一企业" : "此渠道"}的自动模式群从下一条消息起重试原机器人？不会重放旧消息。`)) {
      void request({action});
    }
  });
  reload.addEventListener("click", () => void request());
  void request();
}


function ownerWakeHint(receive: boolean, ownerBound: boolean, needsPermission: boolean): string {
  if (!receive) return tr("请先开启「接收全量消息」。");
  if (!ownerBound) return tr("请先绑定 owner。");
  if (needsPermission) return tr("请先授权读取群消息。");
  return tr("开启后，群内 @owner 也会唤醒。发送者权限不变，不适合代答时可静默跳过。");
}

export function saveGroupReception(instance: Pick<ChannelInstance, "id">, chatID: string, field: "wake_on_owner_mention" | "receive_all_messages", checked: boolean) {
  return api.request<{group: NonNullable<ChannelConversationSummary["group"]>}>(
    `/api/v1/channel-instances/${encodeURIComponent(instance.id)}/conversations/groups/${encodeURIComponent(chatID)}/reception`,
    {method: "PUT", body: JSON.stringify({[field]: checked})},
  );
}

function topicWakeHint(enabled: boolean, mode: string, ownerWake = false): string {
  if (!enabled) return "请先开启「接收全量消息」。";
  if (mode === "mention" && ownerWake) return tr("话题内需 @机器人或 @owner。");
  return mode === "mention" ? "话题内也要 @ 机器人。" : "机器人发过消息的话题可免 @ 唤醒。";
}

// The workspace picker label: "项目名 / 工作区名".
export function groupWorkspaceLabel(option: Pick<ChannelGroupWorkspaceOption, "project_name" | "name">): string {
  return `${option.project_name} / ${option.name}`;
}

function groupKnowledgeHint(access: ChannelGroupAccess, workspaceSelected: boolean): string {
  if (!workspaceSelected) return "先选择项目工作区";
  if (access.workspace_id && !access.workspace_available) return "所选工作区已失效，当前不读代码也不读知识库，请重新选择";
  return access.project_name ? `只读「${access.project_name}」的项目知识库，不含全局知识` : "只读所选工作区所属项目的知识库，不含全局知识";
}

// groupAccessControls renders the group digital human's per-group access: one
// read-only business Workspace and a project-knowledge switch that only works
// with a Workspace. A group bound to an ordinary Task shows that the Task owns
// both instead of offering conflicting controls.
export function groupAccessControls(access: ChannelGroupAccess | undefined, options: ChannelGroupWorkspaceOption[] = []): string {
  if (!access) return "";
  if (access.managed_by_task) {
    return `<div class="channel-group-access managed" data-group-access-managed><strong>只读工作区 · 知识库</strong><small>已绑定普通任务，工作区和知识库由绑定任务接管。</small></div>`;
  }
  const stale = Boolean(access.workspace_id) && !access.workspace_available;
  const selected = access.workspace_available ? access.workspace_id : "";
  const choices = options.map(option => `<option value="${escapeHTML(option.id)}" ${option.id === selected ? "selected" : ""}>${escapeHTML(groupWorkspaceLabel(option))}</option>`).join("");
  const staleChoice = stale ? `<option value="${escapeHTML(access.workspace_id)}" selected disabled data-group-access-stale>已失效的工作区</option>` : "";
  const workspaceSelected = Boolean(selected);
  return `<div class="channel-group-access" data-group-access="${escapeHTML(access.chat_id)}">
    <label class="channel-check">
      <span><strong>只读工作区</strong><br><small>群聊电子人只读、不改代码；改完下一句生效</small></span>
      <select aria-label="只读工作区" data-group-access-workspace="${escapeHTML(selected)}"><option value="" ${workspaceSelected || stale ? "" : "selected"}>无（渠道默认空工作区）</option>${staleChoice}${choices}</select>
    </label>
    <label class="channel-check">
      <span><strong>开启知识库</strong><br><small data-group-knowledge-hint>${escapeHTML(groupKnowledgeHint(access, workspaceSelected))}</small></span>
      <span class="kv-skill-auto"><input type="checkbox" role="switch" aria-label="开启知识库" data-group-access-knowledge ${access.knowledge_enabled && workspaceSelected ? "checked" : ""} ${workspaceSelected ? "" : "disabled"}><span class="kv-skill-auto-track" aria-hidden="true"></span></span>
    </label>
  </div>`;
}

export function conversationCard(item: ChannelConversationSummary, workspaceOptions: ChannelGroupWorkspaceOption[] = [], ownerBound = false, needsPermission = false): string {
  const kind = item.endpoint_kind === "group_digital_human" ? "群聊" : "私聊";
  const inbound = item.last_inbound_state
    ? `${item.last_inbound_state}${item.last_inbound_outcome ? ` · ${item.last_inbound_outcome}` : ""} · ${formatChannelTime(item.last_inbound_at)}`
    : "暂无";
  const outbound = item.last_outbound_state
    ? `${item.last_outbound_state}${item.last_outbound_error ? ` · ${item.last_outbound_error}` : ""} · ${formatChannelTime(item.last_outbound_at)}`
    : "暂无";
  const group = item.group;
  const topicWakeMode = group?.topic_wake_mode === "mention" ? "mention" : "full";
  const formatInbound = (entry: ChannelConversationSummary["last_mention_inbound"]) => entry
    ? `${entry.state}${entry.outcome ? ` · ${entry.outcome}` : ""} · ${formatChannelTime(entry.at)}`
    : "暂无";
  const groupReception = group ? `<label class="channel-check">
    <span><strong>接收全量消息</strong><br><small>接收非 @ 消息。${item.bound_task_id ? "@ 仍唤醒绑定任务" : "@ 由群聊电子人接"}</small>${item.not_in_bot_group_list ? "<br><small>不在机器人群列表</small>" : ""}</span>
    <span class="kv-skill-auto"><input type="checkbox" role="switch" aria-label="接收全量消息" data-group-reception="${escapeHTML(group.chat_id)}" ${group.receive_all_messages ? "checked" : ""}><span class="kv-skill-auto-track" aria-hidden="true"></span></span>
    <small data-group-reception-state>${group.receive_all_messages ? "已开启" : "仅 @"}</small>
  </label>
  <label class="channel-check">
    <span><strong>话题唤醒方式</strong><br><small data-topic-wake-hint>${topicWakeHint(group.receive_all_messages, topicWakeMode, group.wake_on_owner_mention && ownerBound && !needsPermission)}</small></span>
    <select aria-label="话题唤醒方式" data-group-topic-wake="${topicWakeMode}" ${group.receive_all_messages ? "" : "disabled"}>
      <option value="full" ${topicWakeMode === "full" ? "selected" : ""}>全量唤醒</option>
      <option value="mention" ${topicWakeMode === "mention" ? "selected" : ""}>需 @</option>
    </select>
  </label>
  <label class="channel-check">
    <span><strong>${tr("@owner 也唤醒")}</strong><br><small data-owner-wake-hint>${ownerWakeHint(group.receive_all_messages, ownerBound, needsPermission)}</small></span>
    <span class="kv-skill-auto"><input type="checkbox" role="switch" aria-label="${tr("@owner 也唤醒")}" data-group-owner-wake ${group.wake_on_owner_mention ? "checked" : ""} ${group.receive_all_messages && ownerBound && !needsPermission ? "" : "disabled"}><span class="kv-skill-auto-track" aria-hidden="true"></span></span>
  </label>` : "";
  return `<article class="channel-conversation-card">
    <header><strong>${escapeHTML(item.display_name || `${kind}会话`)}</strong><span class="status ${item.status === "active" ? "good" : "warn"}">${kind}</span></header>
    <div class="channel-conversation-bound"><span>绑定任务</span><strong>${escapeHTML(conversationBoundTask(item))}</strong></div>
    ${groupReception}
    ${item.endpoint_kind === "group_digital_human" ? groupAccessControls(item.group_access, workspaceOptions) : ""}
    ${group && item.endpoint_kind === "group_digital_human" ? `<button type="button" data-group-webhook="${escapeHTML(group.chat_id)}" data-group-name="${escapeHTML(item.display_name)}">备用发送 · Webhook</button>` : ""}
    <div class="channel-conversation-counts"><span>入站 <b>${item.inbound_count}</b></span><span>出站 <b>${item.outbound_count}</b></span></div>
    ${group ? `<small>最近入站（@）：${escapeHTML(formatInbound(item.last_mention_inbound))}</small><small>最近入站（非 @）：${escapeHTML(formatInbound(item.last_non_mention_inbound))}</small>` : `<small>最近入站：${escapeHTML(inbound)}</small>`}
    <small>最近出站：${escapeHTML(outbound)}</small>
  </article>`;
}

function openChannelConversations(instance: ChannelInstance, uiOptions: {setMessage: (kind: "error" | "success", message: string) => void}): void {
  document.querySelector("#channel-conversations-dialog")?.remove();
  const dialog = document.createElement("dialog");
  dialog.id = "channel-conversations-dialog";
  dialog.className = "channel-conversations-dialog";
  const feishu = instance.provider_key === "feishu" && instance.status !== "retired";
  const canRefresh = feishu && ["ready", "degraded"].includes(instance.status);
  const needsPermission = feishu && !stringList(objectValue(instance.config), "channel_permission_ids", []).includes("group_message_read");
  dialog.innerHTML = `<div class="dialog-head"><div><h2>会话</h2><p>${escapeHTML(instance.name)} · 私聊与群聊</p></div><button type="button" class="icon-button" data-close aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><div class="dialog-body">${needsPermission ? "<small>接收全量消息和话题唤醒需要扫码授权。备用发送可单独设置。</small>" : ""}<div data-conversations-body><small>加载中…</small></div><small data-conversations-status role="status"></small></div><div class="dialog-actions">${canRefresh ? `<button type="button" data-refresh-groups disabled>${icon("refresh")}刷新群聊</button>` : ""}<button type="button" data-close>关闭</button></div>`;
  document.body.append(dialog);
  dialog.showModal();
  const close = () => { dialog.close(); dialog.remove(); };
  dialog.querySelectorAll("[data-close]").forEach(button => button.addEventListener("click", close));
  dialog.addEventListener("cancel", event => { event.preventDefault(); close(); });
  const body = dialog.querySelector<HTMLElement>("[data-conversations-body]");
  const status = dialog.querySelector<HTMLElement>("[data-conversations-status]");
  const refreshButton = dialog.querySelector<HTMLButtonElement>("[data-refresh-groups]");
  if (!body || !status) return;
  let workspaceOptions: ChannelGroupWorkspaceOption[] = [];
  const render = (result: {conversations: ChannelConversationSummary[]; workspace_options?: ChannelGroupWorkspaceOption[]}) => {
    if (!dialog.isConnected) return;
    workspaceOptions = result.workspace_options || workspaceOptions;
    const card = (item: ChannelConversationSummary) => conversationCard(item, workspaceOptions, instance.owner_bound, needsPermission);
    const direct = result.conversations.filter(item => item.endpoint_kind === "assistant_dm");
    const groups = result.conversations.filter(item => item.endpoint_kind === "group_digital_human");
    const section = (title: string, items: ChannelConversationSummary[]) => `<section class="channel-conversation-section"><header><strong>${title}</strong><span>${items.length}</span></header><div class="channel-conversation-grid">${items.map(card).join("") || `<small>暂无${title}</small>`}</div></section>`;
    body.innerHTML = section("私聊", direct) + section("群聊", groups);
  };
  const refreshGroups = async () => {
    if (!refreshButton) return;
    refreshButton.disabled = true;
    const controls = body.querySelectorAll<HTMLInputElement | HTMLSelectElement>("[data-group-reception], [data-group-owner-wake], [data-group-topic-wake], [data-group-access-workspace], [data-group-access-knowledge]");
    const disabled = Array.from(controls, control => control.disabled);
    controls.forEach(control => { control.disabled = true; });
    status.textContent = "正在刷新群聊…";
    try {
      render(await api.request(`/api/v1/channel-instances/${encodeURIComponent(instance.id)}/conversations/refresh`, {method: "POST", body: "{}"}));
      status.textContent = "";
    } catch (error) {
      status.textContent = channelErrorMessage(error);
    } finally {
      controls.forEach((control, index) => { control.disabled = disabled[index]; });
      refreshButton.disabled = false;
    }
  };
  refreshButton?.addEventListener("click", () => { void refreshGroups(); });
  body.addEventListener("click", event => {
    const button = (event.target as HTMLElement).closest<HTMLButtonElement>("[data-group-webhook]");
    if (feishu && button?.dataset.groupWebhook) openGroupWebhook(instance.id, button.dataset.groupWebhook, button.dataset.groupName || "群聊");
  });
  let pendingSaves = 0;
  body.addEventListener("change", event => {
    const target = event.target;
    const accessHost = target instanceof HTMLElement ? target.closest<HTMLElement>("[data-group-access]") : null;
    if (!accessHost?.dataset.groupAccess) return;
    const workspace = accessHost.querySelector<HTMLSelectElement>("[data-group-access-workspace]");
    const knowledge = accessHost.querySelector<HTMLInputElement>("[data-group-access-knowledge]");
    const hint = accessHost.querySelector<HTMLElement>("[data-group-knowledge-hint]");
    if (!workspace || !knowledge) return;
    const previousWorkspace = workspace.dataset.groupAccessWorkspace || "";
    const previousKnowledge = target === knowledge ? !knowledge.checked : knowledge.checked;
    // No Workspace means no knowledge: the server refuses the pair as well.
    if (!workspace.value) knowledge.checked = false;
    const chatID = accessHost.dataset.groupAccess;
    workspace.disabled = knowledge.disabled = true;
    pendingSaves++;
    if (refreshButton) refreshButton.disabled = true;
    void api.request<{group_access: ChannelGroupAccess}>(
      `/api/v1/channel-instances/${encodeURIComponent(instance.id)}/conversations/groups/${encodeURIComponent(chatID)}/access`,
      {method: "PUT", body: JSON.stringify({workspace_id: workspace.value, knowledge_enabled: knowledge.checked})},
    ).then(({group_access: saved}) => {
      const selected = saved.workspace_available ? saved.workspace_id : "";
      // The saved choice is valid (or "none"): the old invalid entry can no
      // longer be what this group reads, so it leaves the picker.
      if (!saved.workspace_id || saved.workspace_available) {
        workspace.querySelectorAll("option[data-group-access-stale]").forEach(option => option.remove());
      }
      workspace.value = workspace.dataset.groupAccessWorkspace = selected;
      knowledge.checked = saved.knowledge_enabled && Boolean(selected);
      if (hint) hint.textContent = groupKnowledgeHint(saved, Boolean(selected));
      status.textContent = "已保存，群里下一句起生效。";
    }).catch(error => {
      workspace.value = previousWorkspace;
      knowledge.checked = previousKnowledge;
      status.textContent = `保存只读工作区失败：${channelErrorMessage(error)}`;
    }).finally(() => {
      workspace.disabled = false;
      knowledge.disabled = !workspace.value;
      pendingSaves--;
      if (refreshButton && pendingSaves === 0) refreshButton.disabled = false;
    });
  });
  body.addEventListener("change", event => {
    const control = event.target;
    const isReception = control instanceof HTMLInputElement && control.hasAttribute("data-group-reception");
    const isMode = control instanceof HTMLSelectElement && control.hasAttribute("data-group-topic-wake");
    const isOwnerWake = control instanceof HTMLInputElement && control.hasAttribute("data-group-owner-wake");
    if (!isReception && !isMode && !isOwnerWake) return;
    const card = control.closest(".channel-conversation-card");
    const reception = card?.querySelector<HTMLInputElement>("[data-group-reception]");
    const mode = card?.querySelector<HTMLSelectElement>("[data-group-topic-wake]");
    const ownerWake = card?.querySelector<HTMLInputElement>("[data-group-owner-wake]");
    if (!reception?.dataset.groupReception || !mode || !ownerWake || control.disabled) return;
    const previousOwnerWake = isOwnerWake ? !ownerWake.checked : ownerWake.checked;
    ownerWake.disabled = true;
    const previousReception = isReception ? !reception.checked : reception.checked;
    const previousMode = mode.dataset.groupTopicWake || "full";
    const chatID = reception.dataset.groupReception;
    reception.disabled = true;
    mode.disabled = true;
    pendingSaves++;
    if (refreshButton) refreshButton.disabled = true;
    const save = !isMode ? saveGroupReception(instance, chatID,
      isOwnerWake ? "wake_on_owner_mention" : "receive_all_messages", isOwnerWake ? ownerWake.checked : reception.checked,
    ) : api.request<{group: NonNullable<ChannelConversationSummary["group"]>}>(
      `/api/v1/channel-instances/${encodeURIComponent(instance.id)}/conversations/groups/${encodeURIComponent(chatID)}/topic-wake`,
      {method: "PUT", body: JSON.stringify({topic_wake_mode: mode.value})},
    );
    void save.then(({group}) => {
      reception.checked = group.receive_all_messages;
      ownerWake.checked = group.wake_on_owner_mention;
      mode.value = mode.dataset.groupTopicWake = group.topic_wake_mode === "mention" ? "mention" : "full";
      const receptionState = card?.querySelector("[data-group-reception-state]");
      if (receptionState) receptionState.textContent = reception.checked ? "已开启" : "仅 @";
      const hint = card?.querySelector("[data-topic-wake-hint]");
      if (hint) hint.textContent = topicWakeHint(reception.checked, mode.value, ownerWake.checked && instance.owner_bound && !needsPermission);
      const ownerHint = card?.querySelector("[data-owner-wake-hint]");
      if (ownerHint) ownerHint.textContent = ownerWakeHint(reception.checked, instance.owner_bound, needsPermission);
      status.textContent = "";
    }).catch(error => {
      reception.checked = previousReception;
      ownerWake.checked = previousOwnerWake;
      mode.value = previousMode;
      status.textContent = `保存${!isMode ? "群开关" : "话题唤醒方式"}失败：${channelErrorMessage(error)}`;
    }).finally(() => {
      reception.disabled = false;
      mode.disabled = !reception.checked;
      ownerWake.disabled = !reception.checked || !instance.owner_bound || needsPermission;
      pendingSaves--;
      if (refreshButton && pendingSaves === 0) refreshButton.disabled = false;
    });
  });
  void api.channelConversations(instance.id).then(result => {
    render(result);
    if (dialog.isConnected) void refreshGroups();
  }).catch(error => {
    if (refreshButton) refreshButton.disabled = false;
    body.textContent = error instanceof Error ? error.message : String(error);
    uiOptions.setMessage("error", "会话列表加载失败。");
  });
}

export function renderChannels(providers: ChannelPlugin[], instances: ChannelInstance[], context: ChannelUIContext): string {
  const available = providers.filter(item => item.available);
  const providerRows = providers.length ? providers.map(plugin => `<article class="channel-provider-card ${plugin.available ? "available" : "unavailable"}">
    <div class="channel-provider-main"><span class="square-icon">${icon("channel")}</span><div><strong>${escapeHTML(plugin.display_name)}</strong><small>${escapeHTML(plugin.provider_key)} · ${escapeHTML(plugin.package_version)} · ${pluginState(plugin)}</small></div></div>
    <div class="channel-provider-actions">${plugin.install_state === "installed" ? `<button type="button" data-channel-plugin-toggle="${escapeHTML(plugin.id)}" data-enabled="${plugin.enabled}" data-revision="${plugin.revision}">${plugin.enabled ? "停用" : "启用"}</button>` : ""}</div>
    ${plugin.last_error ? `<p>${escapeHTML(plugin.last_error)}</p>` : ""}
  </article>`).join("") : `<div class="empty channel-empty"><strong>无可用渠道提供方</strong><p>未安装渠道插件时，项目、任务和知识库仍可正常使用。</p></div>`;
  const instanceRows = instances.length ? instances.map(instance => {
	const retired = instance.status === "retired";
	if (retired) return `<article class="channel-instance-card retired">
    <header><div><strong>${escapeHTML(instance.name)}</strong><small>${escapeHTML(instance.provider_key || instance.plugin_id)}</small></div><span class="status warn">${instanceState(instance)}</span></header>
    <p class="channel-retired-note">实例已归档，运行能力与本地凭据已移除；历史记录保持只读，飞书后台应用不会自动删除。</p>
    <div class="channel-retired-actions"><button type="button" data-channel-view="${escapeHTML(instance.id)}" data-project-id="${escapeHTML(instance.host_project_id)}">查看</button><button type="button" data-channel-export="${escapeHTML(instance.id)}">导出</button><button type="button" class="danger" data-channel-purge="${escapeHTML(instance.id)}" data-revision="${instance.revision}">永久删除</button></div>
  </article>`;
    const config = objectValue(instance.config);
    const fullFeishuGroups = instance.provider_key === "feishu" && stringList(config, "channel_permission_ids", []).includes("group_message_read");
    const lastBotTopic = typeof config.runtime_feishu_non_mention_bot_topic_at === "string" ? config.runtime_feishu_non_mention_bot_topic_at : "";
	return `<article class="channel-instance-card">
    <header><div><strong>${escapeHTML(instance.name)}</strong><small>${escapeHTML(instance.provider_key || instance.plugin_id)}</small></div><span><span class="status ${instance.status === "ready" ? "good" : instance.status === "error" || instance.status === "degraded" ? "bad" : "warn"}">${instanceState(instance)}</span><button type="button" data-channel-instance-toggle="${escapeHTML(instance.id)}" data-enabled="${instance.status !== "disabled"}" data-revision="${instance.revision}">${instance.status === "disabled" ? "启用" : "停用"}</button></span></header>
    <dl><div><dt>凭据</dt><dd>${instance.credential_configured ? "已安全保存" : "未配置"}</dd></div><div><dt>App ID</dt><dd>${instance.app_id ? escapeHTML(instance.app_id) : "尚未创建"}</dd></div></dl>
    <div class="channel-instance-actions">
      <button type="button"${instance.owner_bound ? ' class="primary"' : ""} data-channel-conversations-open="${escapeHTML(instance.id)}">会话</button>
      <button type="button" data-channel-settings-open="${escapeHTML(instance.id)}">设置</button>
      <button type="button"${instance.owner_bound ? "" : ' class="primary"'} data-channel-onboard="${escapeHTML(instance.id)}">${!instance.owner_bound ? (instance.credential_configured ? "扫码确认唯一 Owner" : "扫码创建并绑定") : "更新权限"}</button>
      <div class="channel-instance-maintenance">
        <button type="button" data-channel-reset-binding="${escapeHTML(instance.id)}" data-revision="${instance.revision}">重置绑定</button>
        <button type="button" class="danger" data-channel-archive="${escapeHTML(instance.id)}" data-revision="${instance.revision}">归档实例</button>
      </div>
    </div>
    ${instance.owner_bound ? `<small class="channel-instance-hint">权限更新仅做增量授权；AHA 运行时菜单可独立勾选，不修改飞书后台已有菜单。</small>` : ""}
    ${fullFeishuGroups ? `<small class="channel-instance-hint">${lastBotTopic ? `最近接收机器人非 @ 话题消息 ${escapeHTML(formatChannelTime(lastBotTopic))}` : "机器人非 @ 话题推送待测试群验证。"} </small>` : ""}
    <div data-channel-deliveries="${escapeHTML(instance.id)}" hidden></div>
  </article>`;
  }).join("") : `<div class="empty"><strong>尚未创建渠道实例</strong><p>每个实例独立绑定一个 Owner，并包含私聊助手与群聊电子人。</p></div>`;
  return `<section class="page channels-page">
    <header class="page-head"><div><h1>渠道</h1><p>可选的外部消息渠道；插件缺失或停用不会影响 AHA2 核心功能。</p></div><button id="refresh-channels" type="button">${icon("refresh")}刷新</button></header>
    <section class="panel"><div class="section-head"><div><h2>渠道提供方</h2><p>仅加载受管目录中 manifest 与可执行文件校验通过的插件。</p></div></div><div class="channel-provider-grid">${providerRows}</div></section>
    <section class="panel"><div class="section-head"><div><h2>渠道实例</h2><p>系统宿主 Project/Workspace 在普通项目列表中保持可见。</p></div></div>
      ${available.length ? `<form id="channel-instance-form" class="channel-create-form"><label>提供方<select name="plugin_id">${available.map(item => `<option value="${escapeHTML(item.id)}">${escapeHTML(item.display_name)}</option>`).join("")}</select></label><label>实例名称<input name="name" placeholder="例如：团队飞书" required></label><button class="primary" type="submit">创建实例</button></form>` : ""}
      <div class="channel-instance-grid">${instanceRows}</div>
    </section>
  </section>`;
}

export function bindChannels(options: {refresh: () => Promise<void>; setMessage: (kind: "error" | "success", message: string) => void; context: ChannelUIContext; instances: ChannelInstance[]; openProject?: (projectID: string) => void}): void {
  const refresh = async () => {
    deliveryIssueCache.clear();
    await options.refresh();
  };
  document.querySelector("#refresh-channels")?.addEventListener("click", () => void refresh().catch(error => options.setMessage("error", String(error))));
  document.querySelector<HTMLFormElement>("#channel-instance-form")?.addEventListener("submit", event => {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    void api.createChannelInstance(String(form.get("plugin_id") || ""), String(form.get("name") || "")).then(async () => {
      options.setMessage("success", "渠道实例已创建，请继续扫码绑定。");
      await refresh();
    }).catch(error => options.setMessage("error", error instanceof Error ? error.message : String(error)));
  });
  document.querySelectorAll<HTMLButtonElement>("[data-channel-plugin-toggle]").forEach(button => button.addEventListener("click", () => {
    const plugin = button.dataset.channelPluginToggle || "";
    const current = button.dataset.enabled === "true";
    const revision = Number(button.dataset.revision || 0);
    void api.updateChannelPlugin(plugin, !current, revision).then(refresh).catch(error => options.setMessage("error", error instanceof Error ? error.message : String(error)));
  }));
  document.querySelectorAll<HTMLButtonElement>("[data-channel-onboard]").forEach(button => button.addEventListener("click", () => {
    const instance = options.instances.find(item => item.id === button.dataset.channelOnboard);
    if (!instance) return;
    button.disabled = true;
    void api.channelOnboardingOptions(instance.id).then(result => {
      button.disabled = false;
      showOnboardingSetup(instance, result.options, options);
    }).catch(error => {
      button.disabled = false;
      options.setMessage("error", error instanceof Error ? error.message : String(error));
    });
  }));
  document.querySelectorAll<HTMLButtonElement>("[data-channel-instance-toggle]").forEach(button => button.addEventListener("click", () => {
    void api.setChannelInstanceEnabled(button.dataset.channelInstanceToggle || "", button.dataset.enabled !== "true", Number(button.dataset.revision || 0)).then(refresh).catch(error => options.setMessage("error", String(error)));
  }));
	document.querySelectorAll<HTMLButtonElement>("[data-channel-reset-binding]").forEach(button => button.addEventListener("click", () => {
		if (!window.confirm("重置绑定会保留实例设置与宿主历史，清理当前凭据并回到待绑定状态。确定继续？")) return;
		button.disabled = true;
		void api.resetChannelBinding(button.dataset.channelResetBinding || "", Number(button.dataset.revision || 0)).then(async () => {
			options.setMessage("success", "渠道绑定已重置，可以重新扫码绑定。");
			await refresh();
		}).catch(error => {
			button.disabled = false;
			options.setMessage("error", channelErrorMessage(error));
			refreshAfterChannelConflict(error, refresh);
		});
	}));
	document.querySelectorAll<HTMLButtonElement>("[data-channel-archive]").forEach(button => button.addEventListener("click", () => {
		if (!window.confirm("归档后实例及宿主内容保持只读，运行能力与本地凭据会被移除。飞书后台应用不会自动删除。确定归档？")) return;
		button.disabled = true;
		void api.archiveChannelInstance(button.dataset.channelArchive || "", Number(button.dataset.revision || 0)).then(async () => {
			options.setMessage("success", "渠道实例已归档，历史记录保持只读。");
			await refresh();
		}).catch(error => {
			button.disabled = false;
			options.setMessage("error", channelErrorMessage(error));
			refreshAfterChannelConflict(error, refresh);
		});
	}));
	document.querySelectorAll<HTMLButtonElement>("[data-channel-view]").forEach(button => button.addEventListener("click", () => {
		const projectID = button.dataset.projectId || "";
		if (options.openProject && projectID) options.openProject(projectID);
	}));
	document.querySelectorAll<HTMLButtonElement>("[data-channel-export]").forEach(button => button.addEventListener("click", () => {
		button.disabled = true;
		void exportRetiredChannelInstance(button.dataset.channelExport || "").then(() => {
			options.setMessage("success", "归档 JSON 已生成并开始下载。");
		}).catch(error => options.setMessage("error", error instanceof Error ? error.message : String(error))).finally(() => {
			button.disabled = false;
		});
	}));
	document.querySelectorAll<HTMLButtonElement>("[data-channel-purge]").forEach(button => button.addEventListener("click", () => {
		button.disabled = true;
		void purgeRetiredChannelInstance(button.dataset.channelPurge || "", Number(button.dataset.revision || 0)).then(async result => {
			if (result === "name_mismatch") {
				options.setMessage("error", "输入的实例名不匹配，未执行永久删除。");
				return;
			}
			if (result === "purged") {
				options.setMessage("success", "渠道归档及其本地宿主资源已永久删除。");
				await refresh();
			}
		}).catch(error => {
			options.setMessage("error", channelErrorMessage(error));
			refreshAfterChannelConflict(error, refresh);
		}).finally(() => {
			button.disabled = false;
		});
	}));
	document.querySelectorAll<HTMLButtonElement>("[data-channel-settings-open]").forEach(button => button.addEventListener("click", () => {
		const instance = options.instances.find(item => item.id === button.dataset.channelSettingsOpen);
		if (instance) openChannelSettings(instance, options.context, {refresh, setMessage: options.setMessage});
	}));
	document.querySelectorAll<HTMLButtonElement>("[data-channel-conversations-open]").forEach(button => button.addEventListener("click", () => {
		const instance = options.instances.find(item => item.id === button.dataset.channelConversationsOpen);
		if (instance) openChannelConversations(instance, {setMessage: options.setMessage});
	}));
	const bindDeliveryActions = (host: HTMLElement) => host.querySelectorAll<HTMLButtonElement>("[data-channel-delivery-action]").forEach(button => button.addEventListener("click", () => {
		const action = button.dataset.channelDeliveryAction === "replay" ? "replay" : "skip";
		const deliveryID = button.dataset.channelDeliveryId || "";
		const instanceID = button.dataset.channelInstanceId || "";
		if (!deliveryID || !window.confirm(channelDeliveryConfirmMessages[action])) return;
		const buttons = button.parentElement?.querySelectorAll<HTMLButtonElement>("button") || [];
		buttons.forEach(item => { item.disabled = true; });
		const request = action === "replay" ? api.replayChannelDelivery(deliveryID) : api.skipChannelDelivery(deliveryID);
		void request.then(async () => {
			deliveryIssueCache.delete(instanceID);
			options.setMessage("success", t(action === "replay" ? "deadLetter.replayed" : "deadLetter.skipped", {id: deliveryID}));
			await refresh();
		}).catch(error => {
			buttons.forEach(item => { item.disabled = false; });
			options.setMessage("error", t("deadLetter.error"));
			// The page message only shows on the next render, and a failed action
			// often means the row changed elsewhere, so reload the list either way.
			void refresh().catch(() => undefined);
		});
	}));
	document.querySelectorAll<HTMLElement>("[data-channel-deliveries]").forEach(host => {
		const instanceID = host.dataset.channelDeliveries || "";
		if (instanceID) void loadChannelDeliveryIssues(host, instanceID, bindDeliveryActions, {refresh, setMessage: options.setMessage});
	});
}

let onboardingPoll = 0;
let channelReadinessGeneration = 0;

function permissionOptionsHTML(options: ChannelOnboardingOptions): string {
  return options.permissions.map(item => {
    const locked = item.required || (options.mode === "existing_app" && item.enabled);
    const status = item.required ? "核心权限" : item.enabled ? "已开启" : "可新增";
    return `<label class="channel-onboarding-option ${locked ? "locked" : ""}">
      <input type="checkbox" name="channel_permission_id" value="${escapeHTML(item.id)}" ${item.enabled ? "checked" : ""} ${locked ? "disabled" : ""}>
      <span><strong>${escapeHTML(item.name)}${item.sensitive ? "（敏感权限）" : ""}</strong><small>${escapeHTML(item.description)}</small></span>
      <b>${status}</b>
    </label>`;
  }).join("");
}

function selectedPermissionIDs(dialog: HTMLDialogElement): string[] {
  return [...dialog.querySelectorAll<HTMLInputElement>('input[name="channel_permission_id"]:checked')].map(input => input.value);
}

function showOnboardingSetup(instance: ChannelInstance, options: ChannelOnboardingOptions, uiOptions: {refresh: () => Promise<void>; setMessage: (kind: "error" | "success", message: string) => void}): void {
  document.querySelector("#channel-onboarding-setup")?.remove();
  const dialog = document.createElement("dialog");
  dialog.id = "channel-onboarding-setup";
  dialog.className = "channel-onboarding-setup";
  const existingApp = options.mode === "existing_app";
  dialog.innerHTML = `<form method="dialog"><div class="dialog-head"><div><h2>${existingApp ? "更新飞书权限与发布" : "配置飞书扫码权限"}</h2><small>${existingApp ? "每次确认都提交应用发布；已开启权限不能在扫码中撤销。" : "核心权限固定启用，其他权限按需勾选。"}</small></div><button type="button" class="icon-button" data-setup-close aria-label="${t("common.closeDialog")}">${icon("close")}</button></div>
    <div class="dialog-body channel-onboarding-setup-body">
      <fieldset><legend>飞书权限</legend><div class="channel-onboarding-option-list">${permissionOptionsHTML(options) || "<small>当前提供方没有可选权限。</small>"}</div><p class="field-help">扫码只增补权限。已开启权限需要到飞书开发者后台撤销。</p></fieldset>
      <fieldset><legend>飞书机器人菜单</legend><div class="channel-onboarding-menu-reset"><span><strong>重置为 AHA 默认菜单</strong><small>重新初始化项目、Workspace、任务查询和创建任务菜单，可能提交应用发布。</small></span><button type="button" data-reset-runtime-menus>重置菜单</button></div></fieldset>
      <div class="channel-onboarding-summary" data-onboarding-summary></div>
    </div>
    <div class="dialog-actions"><button type="button" data-setup-close>取消</button><button type="submit" class="primary" data-onboarding-confirm>${existingApp ? "扫码并发布" : "扫码创建并绑定"}</button></div></form>`;
  document.body.append(dialog);
  const close = () => { dialog.close(); dialog.remove(); };
  dialog.querySelectorAll("[data-setup-close]").forEach(button => button.addEventListener("click", close));
  dialog.addEventListener("cancel", event => { event.preventDefault(); close(); });
  const summary = dialog.querySelector<HTMLElement>("[data-onboarding-summary]");
  const confirm = dialog.querySelector<HTMLButtonElement>("[data-onboarding-confirm]");
  const sync = () => {
    const selectedPermissions = selectedPermissionIDs(dialog);
    const additions = options.permissions.filter(item => !item.enabled && selectedPermissions.includes(item.id));
    const requested = existingApp ? additions : options.permissions.filter(item => selectedPermissions.includes(item.id));
    if (summary) {
      const names = requested.map(item => item.name).join("、");
      summary.innerHTML = requested.length
        ? `<strong>将启动飞书扫码</strong><span>本次请求：${escapeHTML(names)}；菜单初始化由独立按钮执行。</span>`
        : `<strong>没有权限变更</strong><span>扫码成功后仍会提交应用版本发布。</span>`;
    }
    if (confirm) confirm.disabled = false;
  };
  dialog.addEventListener("change", sync);
  sync();
  dialog.querySelector<HTMLButtonElement>("[data-reset-runtime-menus]")?.addEventListener("click", event => {
    if (!window.confirm("重置菜单会在飞书后台重新初始化 AHA 默认菜单，并可能提交应用发布。确定重新初始化机器人菜单？")) return;
    const button = event.currentTarget as HTMLButtonElement;
    button.disabled = true;
    void api.resetChannelRuntimeMenus(instance.id, instance.revision).then(async () => {
      close();
      uiOptions.setMessage("success", "已提交飞书菜单初始化，完成状态请查看渠道运行记录。");
      await uiOptions.refresh();
    }).catch(error => {
      button.disabled = false;
      uiOptions.setMessage("error", error instanceof Error ? error.message : String(error));
    });
  });
  dialog.addEventListener("submit", event => {
    event.preventDefault();
    if (!confirm || confirm.disabled) return;
    confirm.disabled = true;
    void api.startChannelOnboarding(instance.id, {
      permission_ids: selectedPermissionIDs(dialog),
    }).then(result => {
      close();
      showOnboarding(result.onboarding, uiOptions);
    }).catch(error => {
      confirm.disabled = false;
      uiOptions.setMessage("error", error instanceof Error ? error.message : String(error));
    });
  });
  dialog.showModal();
}

export async function waitForChannelReadiness(instanceID: string, options: {refresh: () => Promise<void>; setMessage: (kind: "error" | "success", message: string) => void}): Promise<void> {
  const generation = ++channelReadinessGeneration;
  const deadline = Date.now() + 60_000;
  let previousStatus = "";
  while (generation === channelReadinessGeneration && Date.now() < deadline) {
    try {
      const result = await api.channelInstance(instanceID);
      const status = result.instance.status;
      if (status !== previousStatus) {
        previousStatus = status;
        await options.refresh();
      }
      if (status === "ready") {
        options.setMessage("success", "渠道已就绪，可以开始收发消息。");
        return;
      }
      if (["disabled", "retired"].includes(status)) return;
    } catch {
      // The service can be briefly unavailable while the plugin process starts.
      // Keep polling until the bounded deadline; the final state remains visible.
    }
    await new Promise(resolve => window.setTimeout(resolve, 1000));
  }
  if (generation === channelReadinessGeneration) {
    await options.refresh().catch(() => undefined);
    options.setMessage("error", "授权已完成，但渠道尚未就绪；请检查渠道运行状态。");
  }
}

function showOnboarding(initial: ChannelOnboardingSession, options: {refresh: () => Promise<void>; setMessage: (kind: "error" | "success", message: string) => void}): void {
  if (onboardingPoll) window.clearTimeout(onboardingPoll);
  document.querySelector("#channel-onboarding-dialog")?.remove();
  const dialog = document.createElement("dialog");
  dialog.id = "channel-onboarding-dialog";
  dialog.className = "channel-onboarding-dialog";
  const existingApp = initial.mode === "existing_app";
  const title = existingApp ? "扫码更新飞书权限" : "扫码创建飞书应用";
  const notice = existingApp ? "仅增补权限，不修改已有菜单或其他应用配置。即使没有新增权限，扫码确认后也会自动提交应用版本发布；审批结果以飞书后台为准。" : "请在飞书官方页面核对应用名称与最小权限后确认。新应用会执行一次 AHA 菜单初始化并提交发布。";
  dialog.innerHTML = `<div class="dialog-body"><header class="dialog-head"><div><h2>${title}</h2><p>${notice}</p></div><button type="button" class="icon-button" data-onboarding-close aria-label="${t("common.closeDialog")}">${icon("close")}</button></header><div data-onboarding-state class="channel-onboarding-state"></div><div class="dialog-actions"><button type="button" data-onboarding-cancel>取消绑定</button></div></div>`;
  document.body.append(dialog);
  const close = () => { if (onboardingPoll) window.clearTimeout(onboardingPoll); onboardingPoll = 0; dialog.close(); dialog.remove(); };
  dialog.querySelector("[data-onboarding-close]")?.addEventListener("click", () => { close(); void options.refresh(); });
  dialog.querySelector("[data-onboarding-cancel]")?.addEventListener("click", () => void api.cancelChannelOnboarding(initial.id).then(async () => { close(); await options.refresh(); }).catch(error => options.setMessage("error", String(error))));
  dialog.addEventListener("cancel", event => { event.preventDefault(); });
  dialog.showModal();
  const update = (item: ChannelOnboardingSession) => {
    const state = dialog.querySelector<HTMLElement>("[data-onboarding-state]");
    if (!state) return;
    if (item.status === "qr_ready" && item.verification_url) {
      state.innerHTML = `<img src="/api/v1/channel-onboarding-sessions/${encodeURIComponent(item.id)}/qr" alt="飞书授权二维码"><p>二维码将在 ${escapeHTML(formatDateTime(item.expires_at, "clock"))} 前有效。</p><a class="primary" target="_blank" rel="noopener noreferrer" href="${escapeHTML(item.verification_url)}">在当前设备打开飞书官方确认页</a>`;
    } else {
      state.innerHTML = `<span class="spinner"></span><strong>${item.status === "succeeded" ? "应用已创建，正在启动渠道" : "正在向飞书申请一次性二维码…"}</strong><small>${escapeHTML(item.step || item.status)}</small>`;
    }
  };
  const poll = async () => {
    try {
      const result = await api.channelOnboarding(initial.id);
      update(result.onboarding);
      if (result.onboarding.status === "succeeded") {
        options.setMessage("success", existingApp ? "飞书增量授权已完成并已提交应用发布，正在等待渠道重新就绪。" : "飞书应用已创建并完成 Owner 绑定，正在等待渠道就绪。");
        window.setTimeout(() => {
          close();
          void options.refresh().finally(() => {
            void waitForChannelReadiness(initial.instance_id, options);
          });
        }, 300);
        return;
      }
      if (["failed", "cancelled", "expired"].includes(result.onboarding.status)) {
        options.setMessage("error", `飞书绑定未完成：${result.onboarding.status}`);
        return;
      }
    } catch (error) {
      options.setMessage("error", error instanceof Error ? error.message : String(error));
    }
    onboardingPoll = window.setTimeout(() => void poll(), 1000);
  };
  update(initial);
  void poll();
}
