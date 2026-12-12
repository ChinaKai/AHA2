import {api} from "./api.js";
import {MODEL_WIRE_OPTIONS, SUPPORTED_BACKENDS, modelBackendBadge, modelWireOptions, type ModelWire} from "./backends.js";
import {currentLocale, t, tr} from "./i18n.js";
import {icon} from "./icons.js";
import {addedModelBackends, healthFromModelProbe, planModelAdd, preferredModelWire} from "./model_add.js";
import {protoBadges, renderProtocolProbeStatus, replaceInteractiveRegion, type ModelHealthView} from "./ui_helpers.js";
import type {DetectedModel, Model, Provider} from "./types.js";

interface ModelAddContext {
  providers(): Provider[];
  models(): Model[];
  escapeHTML(value: unknown): string;
  onCreated(models: Model[], health: Record<string, ModelHealthView>, providerID: string, anthropicBaseURL?: string): void;
  onReload(models: Model[]): void;
}

export interface ModelAddDialog {
  open(providerID?: string): void;
}

const zh = {
  "noKey": "此供应商未配置 API Key。若网关要求鉴权，请先在供应商设置中补填。",
  "loadingCatalog": "正在获取模型列表…",
  "catalogTimeout": "请求在 {seconds} 秒内没有完成",
  "emptyCatalog": "供应商没有返回任何模型",
  "catalogFailed": "获取模型列表失败：{error}",
  "catalogMatches": "匹配 {visible}/{total}",
  "catalogProgress": "已检测 {inspected}/{total} 个模型",
  "anthropicEndpoint": "检测到 Anthropic 端点：{url}",
  "selected": "已选 {count} 个",
  "targetWire": "{backend} 的模型协议",
  "autoWire": "自动 · {wire}",
  "addSelected": "添加 ({count})",
  "adding": "处理中…",
  "probeProgress": "正在探测所选模型 {done}/{total}…",
  "reviewPartial": "{ready} 项通过探测，{count} 项未通过。再次点击「添加」会跳过未通过的项，也可以勾选后一起添加。",
  "reviewNone": "{count} 项未通过当前协议的探测。可调整后端或协议，或勾选后继续添加。",
  "noneVerified": "当前没有通过探测的组合。",
  "allAdded": "所选模型已添加到目标后端。",
  "savingCount": "正在添加 {count} 项…",
  "addedCount": "已添加 {count} 项",
  "duplicateCount": "{count} 项已存在",
  "skippedCount": "跳过 {count} 项未通过探测的组合",
  "addFailed": "添加模型失败：{error}",
};
const en: typeof zh = {
  "noKey": "This provider has no API key. If the gateway requires authentication, add a key in its provider settings.",
  "loadingCatalog": "Fetching model list…",
  "catalogTimeout": "Request timed out after {seconds} seconds",
  "emptyCatalog": "The provider returned no models",
  "catalogFailed": "Could not fetch model list: {error}",
  "catalogMatches": "Matches {visible}/{total}",
  "catalogProgress": "Checked {inspected}/{total} models",
  "anthropicEndpoint": "Detected Anthropic endpoint: {url}",
  "selected": "Selected {count}",
  "targetWire": "Model protocol for {backend}",
  "autoWire": "Auto · {wire}",
  "addSelected": "Add ({count})",
  "adding": "Working…",
  "probeProgress": "Probing selected models {done}/{total}…",
  "reviewPartial": "{ready} combinations passed the probe and {count} did not. Click Add again to skip unverified combinations, or select the checkbox to include them.",
  "reviewNone": "{count} combinations did not pass the probe for their selected protocol. Change the backend or protocol, or select the checkbox to add them anyway.",
  "noneVerified": "No combinations passed the probe.",
  "allAdded": "The selected models are already added to the target backends.",
  "savingCount": "Adding {count} entries…",
  "addedCount": "Added {count} entries",
  "duplicateCount": "{count} already exist",
  "skippedCount": "Skipped {count} unverified combinations",
  "addFailed": "Could not add models: {error}",
};

function label(key: keyof typeof zh, values: Record<string, string | number> = {}): string {
  const messages = currentLocale() === "en-US" ? en : zh;
  return messages[key].replace(/\{(\w+)\}/g, (_, name: string) => String(values[name]));
}

interface ModelDetectionSession {
  providerID: string;
  authStyle: string;
  catalog: DetectedModel[];
  results: Map<string, DetectedModel>;
  detecting: Set<string>;
  probeErrors: Map<string, string>;
  protocolErrors: Map<string, Record<string, string>>;
  selected: Set<string>;
  added: Map<string, Set<string>>;
  anthropicBaseURL: string;
  loading: boolean;
  saving: boolean;
  reviewed: boolean;
  abort: AbortController;
}

const MODEL_CATALOG_TIMEOUT_MS = 20_000;
const MODEL_PROBE_CONCURRENCY = 4;
const PROVIDER_MODEL_BACKENDS = SUPPORTED_BACKENDS.filter(backend => backend.protocols.length > 0);

export function mountModelAddDialog(slot: HTMLElement, context: ModelAddContext): ModelAddDialog {
  const {escapeHTML} = context;
  let activeModelDetection: ModelDetectionSession | null = null;

  function modelWireLabel(wire: string): string {
    return MODEL_WIRE_OPTIONS.find(option => option.value === wire)?.label || wire;
  }

  // Probes report protocol capabilities. Keep token limits from the catalog.
  function mergeProbedModel(catalogModel: DetectedModel | undefined, probed: DetectedModel): DetectedModel {
    if (!catalogModel) return probed;
    return {
      ...catalogModel,
      ...probed,
      max_input_tokens: probed.max_input_tokens || catalogModel.max_input_tokens || 0,
      max_output_tokens: probed.max_output_tokens || catalogModel.max_output_tokens || 0,
    };
  }

  function detectedModelRow(session: ModelDetectionSession, item: DetectedModel, ready: boolean): string {
    const detecting = session.detecting.has(item.id);
    const probeError = session.probeErrors.get(item.id) || "";
    const protocolErrors = session.protocolErrors.get(item.id) || {};
    const selected = session.selected.has(item.id);
    const existing = session.added.get(item.id);
    const badges = PROVIDER_MODEL_BACKENDS.filter(backend => existing?.has(backend.id)).map(backend => modelBackendBadge(backend.id)).join("");
    return `<div class="detected-item${ready ? "" : " pending"}${selected ? " selected" : ""}" data-model="${escapeHTML(item.id)}">
      <input type="checkbox" class="detected-model" value="${escapeHTML(item.id)}" aria-label="${escapeHTML(item.id)}" ${selected ? "checked" : ""}>
      <div class="detected-model-body"><strong>${escapeHTML(item.id)}</strong>
        ${item.max_input_tokens ? `<small>context ${Math.round(item.max_input_tokens / 1000)}K</small>` : ""}
        ${badges ? `<div class="model-added-backends"><small>已添加</small>${badges}</div>` : ""}
        ${ready ? `<span class="proto-badges">${protoBadges(item)}</span>${renderProtocolProbeStatus(item.capabilities, protocolErrors)}` : `<span class="proto pending">未检测</span>`}
        ${probeError ? `<small class="bad">${escapeHTML(probeError)}</small>` : ""}
      </div>
      <button type="button" data-probe-model="${escapeHTML(item.id)}" ${detecting ? "disabled" : ""}>${detecting ? "检测中…" : ready ? "重新检测" : "检测"}</button>
    </div>`;
  }

  function applyModelDetectionFilter(root: HTMLElement, query: string): void {
    const tokens = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
    let visible = 0;
    let total = 0;
    root.querySelectorAll<HTMLElement>(".detected-item").forEach(row => {
      total++;
      const match = tokens.every(token => (row.dataset.model || "").toLowerCase().includes(token));
      row.hidden = !match;
      if (match) visible++;
    });
    const count = root.querySelector<HTMLElement>("#detect-match-count");
    if (count) count.textContent = label("catalogMatches", {visible, total});
  }

  function isCurrentModelDetection(session: ModelDetectionSession): boolean {
    return activeModelDetection === session && dialog.open && dialog.isConnected;
  }

  function modelDialogMessage(id: string, message: string): void {
    const element = dialog.querySelector<HTMLElement>("#" + id);
    if (!element) return;
    element.textContent = message;
    element.hidden = !message;
  }

  function updateModelDetectionProgress(session: ModelDetectionSession): void {
    const inspected = session.results.size + session.probeErrors.size;
    modelDialogMessage("model-detect-progress", label("catalogProgress", {inspected, total: session.catalog.length}));
    modelDialogMessage("model-detect-anthropic", session.anthropicBaseURL
      ? label("anthropicEndpoint", {url: session.anthropicBaseURL}) : "");
    modelDialogMessage("detect-selected-count", label("selected", {count: session.selected.size}));
  }

  function modelAddInput(session: ModelDetectionSession) {
    const manual = Boolean(dialog.querySelector("#model-add-manual[open]"));
    const manualID = dialog.querySelector<HTMLInputElement>("#model-add-manual-id")?.value.trim() || "";
    const ids = manual ? (manualID ? [manualID] : []) : [...session.selected];
    return {manual, ids};
  }

  function syncModelAddControls(session: ModelDetectionSession): void {
    const {manual, ids} = modelAddInput(session);
    const controls = dialog.querySelector<HTMLFieldSetElement>("#model-add-controls");
    const confirm = dialog.querySelector<HTMLButtonElement>("#confirm-model-add");
    const catalog = dialog.querySelector<HTMLFieldSetElement>("#model-add-catalog");
    if (!controls || !confirm || !catalog) return;
    controls.disabled = session.saving;
    catalog.disabled = session.saving || manual;
    const allow = dialog.querySelector<HTMLInputElement>("#model-add-unverified");
    if (allow) allow.disabled = session.saving;
    const fetch = dialog.querySelector<HTMLButtonElement>("#detect-models");
    if (fetch) fetch.disabled = !session.providerID || session.loading;
    const select = dialog.querySelector<HTMLSelectElement>("#model-provider");
    const manualID = dialog.querySelector<HTMLInputElement>("#model-add-manual-id");
    if (select) select.disabled = session.saving;
    if (manualID) manualID.disabled = session.saving;
    dialog.querySelectorAll<HTMLButtonElement>("[data-close]").forEach(button => { button.disabled = session.saving; });
    let hasTarget = false;
    for (const backend of PROVIDER_MODEL_BACKENDS) {
      const target = controls.querySelector<HTMLInputElement>(`[data-add-backend="${backend.id}"]`)!;
      const wire = controls.querySelector<HTMLSelectElement>(`[data-add-wire="${backend.id}"]`)!;
      hasTarget ||= target.checked;
      wire.disabled = !target.checked || backend.protocols.length === 1;
      const automatic = wire.querySelector<HTMLOptionElement>('option[value="auto"]');
      if (automatic) {
        const candidates = ids.filter(id => !session.added.get(id)?.has(backend.id)).map(id => session.results.get(id));
        const preferred = preferredModelWire(backend.id, candidates);
        automatic.dataset.wire = preferred;
        automatic.textContent = label("autoWire", {wire: modelWireLabel(preferred)});
      }
    }
    confirm.disabled = !session.providerID || !hasTarget || !ids.length || session.saving || (!manual && session.detecting.size > 0);
    confirm.textContent = session.saving ? label("adding") : label("addSelected", {count: ids.length});
  }

  function resetModelAddReview(session: ModelDetectionSession): void {
    session.reviewed = false;
    const review = dialog.querySelector<HTMLElement>("#model-add-review");
    const allow = dialog.querySelector<HTMLInputElement>("#model-add-unverified");
    if (review) review.hidden = true;
    if (allow) allow.checked = false;
    modelDialogMessage("model-add-error", "");
    modelDialogMessage("model-add-status", "");
  }

  function updateDetectedModelRow(session: ModelDetectionSession, modelID: string): void {
    const root = dialog.querySelector<HTMLElement>("#model-detect-results");
    const model = session.results.get(modelID) || session.catalog.find(item => item.id === modelID);
    if (!root || !model) return;
    const row = [...root.querySelectorAll<HTMLElement>(".detected-item")].find(item => item.dataset.model === modelID);
    if (row) {
      const hidden = row.hidden;
      row.outerHTML = detectedModelRow(session, model, session.results.has(modelID));
      if (hidden) applyModelDetectionFilter(root, root.querySelector<HTMLInputElement>("#detect-search")?.value || "");
    }
    updateModelDetectionProgress(session);
    syncModelAddControls(session);
  }

  function renderModelDetection(session: ModelDetectionSession): void {
    const root = dialog.querySelector<HTMLElement>("#model-detect-results");
    if (!root) return;
    if (!session.catalog.length) {
      root.innerHTML = "";
      syncModelAddControls(session);
      return;
    }
    const rows = session.catalog.map(item => detectedModelRow(session, session.results.get(item.id) || item, session.results.has(item.id))).join("");
    replaceInteractiveRegion(root, `<div class="detect-status" id="model-detect-progress" role="status"></div><div class="detect-status" id="model-detect-anthropic" hidden></div>
      <div class="detect-toolbar"><input type="search" id="detect-search" placeholder="搜索模型名称（支持空格分词）..." aria-label="搜索模型">
        <button type="button" id="detect-select-all">全选</button><button type="button" id="detect-select-none">全不选</button>
        <span class="detect-count" id="detect-match-count"></span><span class="detect-count" id="detect-selected-count"></span></div>
      <div class="detected-list" data-ui-key="model-detection-list">${rows}</div>`);
    root.querySelectorAll<HTMLInputElement>(".detected-model").forEach(box => {
      box.checked = session.selected.has(box.value);
    });
    applyModelDetectionFilter(root, root.querySelector<HTMLInputElement>("#detect-search")?.value || "");
    updateModelDetectionProgress(session);
    syncModelAddControls(session);
  }

  async function probeDetectedModel(session: ModelDetectionSession, modelID: string): Promise<void> {
    session.results.delete(modelID);
    session.detecting.add(modelID);
    session.probeErrors.delete(modelID);
    session.protocolErrors.delete(modelID);
    updateDetectedModelRow(session, modelID);
    try {
      const response = await api.probeModel(session.providerID, modelID, session.authStyle, session.abort.signal);
      if (!isCurrentModelDetection(session)) return;
      session.results.set(modelID, mergeProbedModel(session.catalog.find(item => item.id === modelID), response.model));
      if (response.anthropic_base_url) session.anthropicBaseURL = response.anthropic_base_url;
      if (response.protocol_errors) session.protocolErrors.set(modelID, response.protocol_errors);
    } catch (error) {
      session.probeErrors.set(modelID, error instanceof Error ? error.message : String(error));
    } finally {
      session.detecting.delete(modelID);
      if (isCurrentModelDetection(session)) updateDetectedModelRow(session, modelID);
    }
  }

  async function probeSelectedModels(session: ModelDetectionSession, ids: string[]): Promise<void> {
    const pending = ids.filter(id => !session.results.has(id) && !session.probeErrors.has(id));
    let next = 0;
    let finished = 0;
    const worker = async () => {
      while (isCurrentModelDetection(session) && next < pending.length) {
        await probeDetectedModel(session, pending[next++]);
        if (isCurrentModelDetection(session)) {
          modelDialogMessage("model-add-status", label("probeProgress", {done: ++finished, total: pending.length}));
        }
      }
    };
    if (pending.length) modelDialogMessage("model-add-status", label("probeProgress", {done: 0, total: pending.length}));
    await Promise.all(Array.from({length: Math.min(MODEL_PROBE_CONCURRENCY, pending.length)}, worker));
  }

  function selectedModelAddTargets(): Array<{backend: string; wire: ModelWire}> {
    return [...dialog.querySelectorAll<HTMLInputElement>("#model-add-controls [data-add-backend]:checked")].map(target => {
      const backend = target.dataset.addBackend!;
      const select = dialog.querySelector<HTMLSelectElement>(`[data-add-wire="${backend}"]`)!;
      const wire = (select.selectedOptions[0]?.dataset.wire || select.value) as ModelWire;
      return {backend, wire};
    });
  }

  async function confirmModelAdd(): Promise<void> {
    const session = activeModelDetection;
    if (!session || !isCurrentModelDetection(session) || session.saving) return;
    const {manual, ids} = modelAddInput(session);
    if (!ids.length || !selectedModelAddTargets().length) return;
    if (manual && (/\s/.test(ids[0]) || new TextEncoder().encode(ids[0]).length > 160)) {
      modelDialogMessage("model-add-error", tr("模型 ID 不能超过 160 个字符，也不能包含空白字符"));
      dialog.querySelector<HTMLInputElement>("#model-add-manual-id")?.focus();
      return;
    }
    session.saving = true;
    modelDialogMessage("model-add-error", "");
    syncModelAddControls(session);
    try {
      // Manual entry can reuse an existing successful probe for the exact ID,
      // and it can also create models without a catalog or any probe.
      if (!manual && !session.reviewed) {
        const backends = selectedModelAddTargets().map(target => target.backend);
        await probeSelectedModels(session, ids.filter(id => backends.some(backend => !session.added.get(id)?.has(backend))));
      }
      if (!isCurrentModelDetection(session)) return;
      const allowUnverified = manual || Boolean(dialog.querySelector<HTMLInputElement>("#model-add-unverified")?.checked);
      const plan = planModelAdd(ids, selectedModelAddTargets(), session.added, session.catalog, session.results, allowUnverified);
      if (!manual && plan.unverified && !session.reviewed) {
        session.reviewed = true;
        const review = dialog.querySelector<HTMLElement>("#model-add-review");
        if (review) review.hidden = false;
        modelDialogMessage("model-add-status", plan.models.length
          ? label("reviewPartial", {ready: plan.models.length, count: plan.unverified})
          : label("reviewNone", {count: plan.unverified}));
        return;
      }
      if (!plan.models.length) {
        modelDialogMessage("model-add-status", "");
        modelDialogMessage("model-add-error", label(plan.unverified ? "noneVerified" : "allAdded"));
        return;
      }
      modelDialogMessage("model-add-status", label("savingCount", {count: plan.models.length}));
      const useAnthropicEndpoint = plan.models.some(item => item.wire_api === "anthropic_messages"
        && healthFromModelProbe(session.results.get(item.id), item.wire_api, item.backend));
      const payload = {provider_id: session.providerID, models: plan.models,
        ...(useAnthropicEndpoint && session.anthropicBaseURL ? {anthropic_base_url: session.anthropicBaseURL} : {})};
      const response = await api.addModels(payload);
      const created = response.models || [];
      const health: Record<string, ModelHealthView> = {};
      for (const model of created) {
        const inherited = healthFromModelProbe(session.results.get(model.wire_model), model.wire_api || "", model.backend);
        if (inherited) health[model.id] = inherited;
      }
      context.onCreated(created, health, session.providerID, payload.anthropic_base_url);
      if (!isCurrentModelDetection(session)) return;
      if (response.skipped) await refreshAddedModelBackends(session);
      else session.added = addedModelBackends(context.models(), session.providerID);
      const manualID = dialog.querySelector<HTMLInputElement>("#model-add-manual-id");
      if (manual && manualID) manualID.value = "";
      session.selected.clear();
      dialog.querySelectorAll<HTMLInputElement>("[data-add-backend]").forEach(target => { target.checked = false; });
      resetModelAddReview(session);
      const count = created.length;
      const duplicates = plan.duplicates + (response.skipped || 0);
      const skipped = allowUnverified ? 0 : plan.unverified;
      const feedback = [label("addedCount", {count})];
      if (duplicates) feedback.push(label("duplicateCount", {count: duplicates}));
      if (skipped) feedback.push(label("skippedCount", {count: skipped}));
      modelDialogMessage("model-add-status", feedback.join(" · "));
      renderModelDetection(session);
    } catch (error) {
      if (!isCurrentModelDetection(session)) return;
      modelDialogMessage("model-add-status", "");
      modelDialogMessage("model-add-error", label("addFailed", {error: error instanceof Error ? error.message : String(error)}));
      // A batch may have written some rows before the response failed.
      await refreshAddedModelBackends(session);
      if (isCurrentModelDetection(session)) renderModelDetection(session);
    } finally {
      session.saving = false;
      if (isCurrentModelDetection(session)) syncModelAddControls(session);
    }
  }

  async function refreshAddedModelBackends(session: ModelDetectionSession): Promise<void> {
    const response = await api.models().catch(() => null);
    if (response && isCurrentModelDetection(session)) {
      const models = response.models || [];
      context.onReload(models);
      session.added = addedModelBackends(models, session.providerID);
    }
  }

  async function startModelDetection(providerID: string): Promise<void> {
    if (activeModelDetection?.saving) return;
    activeModelDetection?.abort.abort();
    const provider = context.providers().find(item => item.id === providerID);
    const session: ModelDetectionSession = {
      providerID, authStyle: "", catalog: [], results: new Map(), detecting: new Set(),
      probeErrors: new Map(), protocolErrors: new Map(), selected: new Set(),
      added: addedModelBackends(context.models(), providerID), anthropicBaseURL: "",
      loading: Boolean(provider), saving: false, reviewed: false, abort: new AbortController(),
    };
    activeModelDetection = session;
    resetModelAddReview(session);
    renderModelDetection(session);
    modelDialogMessage("model-provider-key-note", provider && !provider.credential_configured ? label("noKey") : "");
    modelDialogMessage("model-catalog-error", "");
    modelDialogMessage("model-catalog-loading", provider ? label("loadingCatalog") : "");
    if (!provider) return;
    let catalogError = "";
    const timeout = window.setTimeout(() => session.abort.abort(), MODEL_CATALOG_TIMEOUT_MS);
    try {
      const response = await api.detectModels({provider_id: providerID}, {signal: session.abort.signal});
      session.catalog = response.models || [];
      session.authStyle = response.auth_style || "";
      session.anthropicBaseURL = response.anthropic_base_url || "";
      if (!session.catalog.length) throw new Error(label("emptyCatalog"));
    } catch (error) {
      const message = session.abort.signal.aborted ? label("catalogTimeout", {seconds: MODEL_CATALOG_TIMEOUT_MS / 1000})
        : error instanceof Error ? error.message : String(error);
      catalogError = label("catalogFailed", {error: message});
    } finally {
      window.clearTimeout(timeout);
      session.loading = false;
    }
    if (isCurrentModelDetection(session)) {
      modelDialogMessage("model-catalog-loading", "");
      modelDialogMessage("model-catalog-error", catalogError);
      renderModelDetection(session);
    }
  }

  function openModelDialog(providerID?: string): void {
    const provider = dialog.querySelector<HTMLSelectElement>("#model-provider");
    if (!provider || dialog.open) return;
    provider.innerHTML = modelProviderOptionsHTML();
    provider.value = providerID || provider.options[0]?.value || "";
    dialog.querySelector<HTMLDetailsElement>("#model-add-manual")!.open = false;
    dialog.querySelector<HTMLInputElement>("#model-add-manual-id")!.value = "";
    dialog.querySelectorAll<HTMLInputElement>("[data-add-backend]").forEach(target => { target.checked = false; });
    dialog.querySelectorAll<HTMLSelectElement>("[data-add-wire]").forEach(wire => { wire.selectedIndex = 0; });
    dialog.showModal();
    void startModelDetection(provider.value);
  }

  function bindModelAddDialog(): void {
    const results = dialog.querySelector<HTMLElement>("#model-detect-results")!;
    const provider = dialog.querySelector<HTMLSelectElement>("#model-provider")!;
    const manual = dialog.querySelector<HTMLDetailsElement>("#model-add-manual")!;
    const manualID = dialog.querySelector<HTMLInputElement>("#model-add-manual-id")!;
    const changed = () => {
      if (!activeModelDetection || activeModelDetection.saving || !dialog.open) return;
      resetModelAddReview(activeModelDetection);
      syncModelAddControls(activeModelDetection);
    };
    provider.addEventListener("change", () => {
      manualID.value = "";
      void startModelDetection(provider.value);
    });
    dialog.querySelector("#detect-models")?.addEventListener("click", () => void startModelDetection(provider.value));
    dialog.querySelector("#confirm-model-add")?.addEventListener("click", () => void confirmModelAdd());
    manual.querySelector("summary")?.addEventListener("click", event => {
      if (activeModelDetection?.saving) event.preventDefault();
    });
    manual.addEventListener("toggle", changed);
    manualID.addEventListener("input", changed);
    dialog.querySelector("#model-add-controls")?.addEventListener("change", changed);
    results.addEventListener("input", event => {
      if (event.target instanceof HTMLInputElement && event.target.id === "detect-search") {
        applyModelDetectionFilter(results, event.target.value);
      }
    });
    results.addEventListener("change", event => {
      const session = activeModelDetection;
      const box = event.target;
      if (!session || !(box instanceof HTMLInputElement) || !box.classList.contains("detected-model")) return;
      if (box.checked) session.selected.add(box.value);
      else session.selected.delete(box.value);
      box.closest(".detected-item")?.classList.toggle("selected", box.checked);
      updateModelDetectionProgress(session);
      changed();
    });
    results.addEventListener("click", event => {
      const session = activeModelDetection;
      const target = event.target;
      if (!session || session.saving || manual.open || !(target instanceof Element)) return;
      const probe = target.closest<HTMLElement>("[data-probe-model]");
      if (probe?.dataset.probeModel) {
        changed();
        void probeDetectedModel(session, probe.dataset.probeModel);
        return;
      }
      const selectAll = Boolean(target.closest("#detect-select-all"));
      if (selectAll || target.closest("#detect-select-none")) {
        if (!selectAll) session.selected.clear();
        for (const row of results.querySelectorAll<HTMLElement>(".detected-item")) {
          if (selectAll && row.hidden) continue;
          const box = row.querySelector<HTMLInputElement>(".detected-model")!;
          box.checked = selectAll;
          row.classList.toggle("selected", selectAll);
          if (selectAll) session.selected.add(box.value);
        }
        updateModelDetectionProgress(session);
        changed();
        return;
      }
      if (target.closest("input, summary, details, button")) return;
      target.closest(".detected-item")?.querySelector<HTMLInputElement>(".detected-model")?.click();
    });
  }

  function modelProviderOptionsHTML(): string {
    return context.providers().map(provider => `<option value="${escapeHTML(provider.id)}">${escapeHTML(provider.name)}</option>`).join("")
      || `<option value="">先添加 Provider</option>`;
  }

  function modelDialog(): string {
    const targets = PROVIDER_MODEL_BACKENDS.map(backend => {
      const options = modelWireOptions(backend.id);
      const automatic = options.length > 1 ? '<option value="auto"></option>' : "";
      return `<div class="model-add-target">
        <label><input type="checkbox" data-add-backend="${backend.id}">${escapeHTML(backend.name)}</label>
        <select data-add-wire="${backend.id}" aria-label="${escapeHTML(label("targetWire", {backend: backend.name}))}" disabled>${automatic}${options.map(option => `<option value="${option.value}">${option.label}</option>`).join("")}</select>
      </div>`;
    }).join("");
    return `<dialog id="model-dialog" class="wide"><div class="dialog-head"><h2>添加模型</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div>
      <div class="dialog-body">
        <label>Provider<select id="model-provider">${modelProviderOptionsHTML()}</select></label>
        <p id="model-provider-key-note" class="detect-status" role="status" hidden></p>
        <fieldset id="model-add-catalog" class="model-add-catalog">
          <button type="button" id="detect-models">${icon("refresh")}获取模型列表</button>
          <p id="model-catalog-loading" class="detect-status" role="status" hidden></p>
          <div id="model-catalog-error" class="form-error" role="alert" hidden></div>
          <div id="model-detect-results"></div>
        </fieldset>
        <details id="model-add-manual" class="model-add-manual"><summary>手动添加模型</summary>
          <label>模型 ID<input id="model-add-manual-id" spellcheck="false" autocomplete="off" placeholder="qwen4-max-preview"></label>
        </details>
        <fieldset id="model-add-controls" class="model-add-controls">
          <legend>目标 Backend</legend>${targets}
        </fieldset>
        <div id="model-add-review" hidden><label class="model-add-override"><input type="checkbox" id="model-add-unverified">也添加未通过探测的组合</label></div>
        <div id="model-add-status" class="detect-status" role="status" hidden></div>
        <div id="model-add-error" class="form-error" role="alert" hidden></div>
        <div class="dialog-actions"><button type="button" data-close>关闭</button><button type="button" id="confirm-model-add" class="primary" disabled>添加</button></div>
      </div></dialog>`;
  }

    slot.innerHTML = modelDialog();
    const dialog = slot.querySelector<HTMLDialogElement>("#model-dialog")!;
    dialog.querySelectorAll("[data-close]").forEach(button => button.addEventListener("click", () => dialog.close()));
    dialog.addEventListener("cancel", event => {
      if (activeModelDetection?.saving) event.preventDefault();
    });
    dialog.addEventListener("close", () => {
      if (dialog.open) return;
      activeModelDetection?.abort.abort();
      activeModelDetection = null;
    });
    bindModelAddDialog();
    return {open: openModelDialog};
}
