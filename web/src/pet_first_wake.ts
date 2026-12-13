import {api} from "./api.js";
import {currentLocale} from "./i18n.js";
import {loadStylesheet} from "./terminal_assets.js";
import type {OnboardingPet} from "./types.js";

// The pet settings page's first wake (task-1106). Until the pet has woken
// once, the page gets what only the first wake needs: an optional name and
// personality, and "Save and wake" next to the owner's own Enable switch. One
// request (POST /api/v1/onboarding/pet) carries the page's draft and the
// model: the server saves and enables in one step, and when the pet is
// already awake (another tab woke it) it saves nothing and returns that wake.
// The page never saves a disabled draft first, so it cannot switch off a pet
// another tab woke or cancel its pending wake. It shows the self-introduction
// that wake really produced: pending while it is written, its own text when
// done, the error and a retry when it failed or came back empty. Never an
// older reply and never made-up text. Everything else on the page stays.

const copy: Record<string, Record<string, string>> = {
  "zh-CN": {
    identity: "名字和性格（可选）",
    identityNote: "第一次唤醒时用。都可以留空，让宠物自己起名、定性格；以后它会在工作台里维护自己的身份。",
    name: "名字", nameHint: "留空让宠物自己起名",
    personality: "性格偏好", personalityHint: "例如：话少、靠谱",
    wake: "保存并唤醒",
    wakeNote: "打开上面的「启用宠物」后，点这里保存设置并第一次唤醒它，它会用选好的模型做一次自我介绍。",
    needEnable: "先打开上面的「启用宠物」开关，再保存并唤醒。",
    busy: "正在保存并唤醒宠物…",
    failed: "唤醒失败：{message}。改好后可以再点一次。",
    woke: "宠物已唤醒。",
    pending: "正在写自我介绍…第一次回复可能要几十秒。可以先继续，不用等。",
    slow: "自我介绍还在生成。可以先继续，稍后在右下角或宠物工作台看它的回复。",
    introFailed: "这次自我介绍没有生成成功：{message}。宠物已经启用，可以请它再介绍一次，或先继续。",
    introOld: "它之前已经做过自我介绍，这次没有生成新的介绍。",
    retry: "请它再介绍一次",
    retryFailed: "没能再请它介绍：{message}。可以再试一次。",
    already: "宠物已经在别的页面唤醒，这里的改动没有保存；下面是那次唤醒的结果。",
    unknown: "原因未知",
    where: "以后找它：点页面右下角的宠物和它聊天，或从侧栏「宠物」打开宠物工作台。",
    introLabel: "宠物的自我介绍",
  },
  "en-US": {
    identity: "Name and personality (optional)",
    identityNote: "Used for the first wake. Leave both empty to let your pet pick; later it keeps its own identity in the workbench.",
    name: "Name", nameHint: "Leave empty to let your pet pick one",
    personality: "Personality", personalityHint: "For example: quiet, dependable",
    wake: "Save and wake",
    wakeNote: "After you turn on Enable pet above, choose this to save the settings and wake your pet for the first time. It introduces itself with the model you chose.",
    needEnable: "Turn on Enable pet above first, then save and wake.",
    busy: "Saving and waking your pet…",
    failed: "Couldn't wake your pet: {message}. Fix it and try again.",
    woke: "Your pet is awake.",
    pending: "Writing its introduction… The first reply can take up to a minute. You can go on without waiting.",
    slow: "The introduction is still being written. Go on; its reply shows up at the bottom right and in the pet workbench.",
    introFailed: "The introduction didn't come through: {message}. Your pet is enabled; ask it again, or go on.",
    introOld: "Your pet introduced itself before, so this wake wrote no new introduction.",
    retry: "Ask it again",
    retryFailed: "Couldn't ask again: {message}. Try once more.",
    already: "Your pet was already woken in another tab, so nothing here was saved. Below is that wake.",
    unknown: "unknown reason",
    where: "To find it later, choose the pet at the bottom right to chat, or open the pet workbench from Pet in the sidebar.",
    introLabel: "Your pet's introduction",
  },
};

function t(key: string, values: Record<string, string> = {}): string {
  const text = copy[currentLocale()]?.[key] ?? copy["en-US"][key] ?? key;
  return text.replace(/\{(\w+)\}/g, (match, name) => values[name] ?? match);
}

function escapeHTML(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;");
}

/** The pet settings draft, as the settings page reads it for saving. */
export interface PetSettingsDraft {
  enabled: boolean;
  pet_model_source?: string; pet_model_id?: string; pet_wire_model?: string;
  pet_codex_account_id?: string; pet_claude_account_id?: string; pet_agy_account_id?: string;
  [key: string]: unknown;
}

export interface PetFirstWakeHooks {
  read(): PetSettingsDraft;
  /** Puts a model choice into the page's model picker. */
  select(selection: {source: string; modelID: string; wireModel: string; accountID: string}): void;
  /** Re-reads the saved settings after the wake. */
  done(): Promise<void>;
}

/** The source the guide's first step chose, kept for the pet (sessionStorage). */
export const PET_SOURCE_KEY = "aha2.onboarding.pet-source";
/** This tab's wake: only the introduction Turn before it and when it began. */
const WAKE_KEY = "aha2.pet.first-wake";
const POLL_MS = 2000;
const SLOW_MS = 180000;
const MODEL_KEYS = ["pet_model_source", "pet_model_id", "pet_wire_model", "pet_codex_account_id", "pet_claude_account_id", "pet_agy_account_id"] as const;

type IntroView = {state: "pending" | "slow" | "done" | "failed" | "old"; text: string};

// One wake per tab: it outlives the settings page being left and opened
// again, and a reload picks it up from WAKE_KEY and the server's answer, so
// its introduction keeps showing. turn is the introduction Turn last seen
// (what a retry names); already marks a wake another tab made.
let wake: {before: string; startedAt: number; intro: IntroView; timer: number; turn: string; already: boolean} | null = null;
let busy = false;
let retrying = false;
let mounts = 0;

// rejected: nothing of this tab's wake was saved. The server refused it
// (4xx) or answered that another tab had woken the pet already; a pet found
// awake later is shown as another tab's wake.
type WakeMarker = {before: string; at: number; rejected?: boolean};

function readMarker(): WakeMarker | null {
  try {
    const value = JSON.parse(sessionStorage.getItem(WAKE_KEY) || "null");
    return value && typeof value.before === "string" && Number.isFinite(value.at) ? {before: value.before, at: value.at, rejected: value.rejected === true} : null;
  } catch {
    return null;
  }
}

function writeMarker(value: WakeMarker | null): void {
  try {
    if (value) sessionStorage.setItem(WAKE_KEY, JSON.stringify(value));
    else sessionStorage.removeItem(WAKE_KEY);
  } catch { /* the wake still shows until the page reloads */ }
}

function modelKey(draft: PetSettingsDraft): string {
  return MODEL_KEYS.map(key => String(draft[key] ?? "")).join("\u0000");
}

function startWake(pet: OnboardingPet, before: string, startedAt: number, already: boolean): void {
  wake = {before, startedAt, intro: introView(pet, before, Date.now() - startedAt), timer: 0, turn: pet.intro_turn_id || "", already};
}

// Rejects when the answer has no pet, like a failed read.
function readStatus(): Promise<OnboardingPet> {
  return api.request<{pet?: OnboardingPet}>("/api/v1/onboarding/pet").then(result => {
    if (!result?.pet) throw new Error("no pet status");
    return result.pet;
  });
}

function storedSource(): Record<string, string> | null {
  try {
    const value = JSON.parse(sessionStorage.getItem(PET_SOURCE_KEY) || "null");
    return value && typeof value.model_source === "string" ? value : null;
  } catch {
    return null;
  }
}

function setState(section: HTMLElement, state: string): void {
  section.dataset.state = state;
}

export function mountPetFirstWake(panel: HTMLElement, hooks: PetFirstWakeHooks): void {
  void loadStylesheet("/onboarding.css").catch(() => {});
  const mount = ++mounts;
  const enabled = panel.querySelector<HTMLInputElement>("#pet-enabled");
  const enableSection = enabled?.closest("section");
  const lookSection = panel.querySelector("#pet-character-options")?.closest("section");
  if (!enabled || !enableSection || !lookSection) return;
  let identity = panel.querySelector<HTMLElement>("#pet-first-identity");
  if (!identity) {
    identity = document.createElement("section");
    identity.id = "pet-first-identity";
    identity.className = "pet-first-identity";
    identity.hidden = true;
    identity.innerHTML = `<h3>${t("identity")}</h3><p class="assistant-settings-note">${t("identityNote")}</p>
      <label class="assistant-settings-field">${t("name")}<input id="pet-first-name" maxlength="40" autocomplete="off" placeholder="${escapeHTML(t("nameHint"))}"></label>
      <label class="assistant-settings-field">${t("personality")}<input id="pet-first-personality" maxlength="200" autocomplete="off" placeholder="${escapeHTML(t("personalityHint"))}"></label>`;
    lookSection.after(identity);
  }
  let section = panel.querySelector<HTMLElement>("#pet-first-wake");
  if (!section) {
    section = document.createElement("div");
    section.id = "pet-first-wake";
    section.className = "pet-first-wake";
    section.hidden = true;
    section.innerHTML = `<p class="assistant-settings-note" id="pet-first-wake-note">${t("wakeNote")}</p>
      <button type="button" class="primary" id="pet-first-wake-button" aria-describedby="pet-first-wake-note">${t("wake")}</button>
      <p class="pet-first-wake-status" id="pet-first-wake-status" role="status" aria-live="polite"></p>
      <div class="pet-first-intro" id="pet-first-intro" hidden></div>`;
    enableSection.append(section);
    const target = section;
    target.querySelector("#pet-first-wake-button")!.addEventListener("click", () => void wakePet(panel, target, hooks));
    enabled.addEventListener("change", () => syncButton(panel, target));
  }
  const host = section;
  const identityHost = identity;
  if (wake) {
    identityHost.hidden = true;
    showWoke(panel, host);
    return;
  }
  setState(host, "idle");
  // The model as the page drew it. A choice the owner makes while the status
  // read is slow is theirs: the late answer must not replace it.
  const drawn = modelKey(hooks.read());
  let picked = false;
  const onPick = (event: Event) => {
    if ((event.target as HTMLElement | null)?.id?.startsWith("pet-model")) picked = true;
  };
  panel.addEventListener("change", onPick, true);
  void readStatus().then(pet => {
    panel.removeEventListener("change", onPick, true);
    if (mount !== mounts || wake) return;
    const marker = readMarker();
    if (pet.activated) {
      identityHost.hidden = true;
      if (marker) {
        // Reloaded while (or after) this tab woke the pet: show that wake's
        // introduction from the server, not the plain settings page. A wake
        // the server refused here was another tab's: say this page's choices
        // were not saved.
        if (marker.rejected) startWake(pet, "", marker.at, true);
        else startWake(pet, marker.before, marker.at, false);
        showWoke(panel, host);
        return;
      }
      host.hidden = true;
      setState(host, "awake");
      return;
    }
    if (marker) writeMarker(null);
    identityHost.hidden = host.hidden = false;
    // Keep a working choice; otherwise start from the guide's first step.
    const source = storedSource();
    if (source && (!pet.model_configured || !pet.model_available) && !picked && modelKey(hooks.read()) === drawn) {
      const accountID = source.model_source === "claude_native" ? source.claude_account_id
        : source.model_source === "agy_native" ? source.agy_account_id : source.codex_account_id;
      hooks.select({source: source.model_source, modelID: source.model_id || "", wireModel: source.wire_model || "", accountID: accountID || ""});
    }
    syncButton(panel, host);
  }, () => {
    panel.removeEventListener("change", onPick, true);
    // Without the status the page keeps working as before; the first-wake
    // fields only show once it is known that the pet never woke.
    if (mount === mounts) setState(host, "unknown");
  });
}

function syncButton(panel: HTMLElement, section: HTMLElement): void {
  const button = section.querySelector<HTMLButtonElement>("#pet-first-wake-button");
  const enabled = panel.querySelector<HTMLInputElement>("#pet-enabled")?.checked;
  if (!button) return;
  button.disabled = busy;
  button.setAttribute("aria-disabled", String(!enabled));
  const status = section.querySelector<HTMLElement>("#pet-first-wake-status")!;
  if (!busy && section.dataset.state !== "failed") status.textContent = enabled ? "" : t("needEnable");
}

async function wakePet(panel: HTMLElement, section: HTMLElement, hooks: PetFirstWakeHooks): Promise<void> {
  if (busy || wake) return;
  const status = section.querySelector<HTMLElement>("#pet-first-wake-status")!;
  if (!panel.querySelector<HTMLInputElement>("#pet-enabled")?.checked) {
    status.textContent = t("needEnable");
    return;
  }
  busy = true;
  setState(section, "busy");
  syncButton(panel, section);
  status.classList.remove("error");
  status.textContent = t("busy");
  let sentAt = 0;
  try {
    const draft = hooks.read();
    const before = (await readStatus()).intro_turn_id || "";
    const name = panel.querySelector<HTMLInputElement>("#pet-first-name")?.value.trim() || "";
    const personality = panel.querySelector<HTMLInputElement>("#pet-first-personality")?.value.trim() || "";
    // Exactly the fields the server's OnboardingPetInput declares; settings
    // is the rest of the page, saved in the same step as enabling. backend
    // and account_mode state what the choice is, so the server checks it.
    const source = draft.pet_model_source || "";
    const account = source === "claude_native" ? draft.pet_claude_account_id : source === "agy_native" ? draft.pet_agy_account_id : "";
    const backend = ({official: "codex", claude_native: "claude", agy_native: "agy"} as Record<string, string>)[source] || "";
    const accountMode = source === "official" ? "managed" : backend ? (account ? "managed" : "workspace") : "";
    // Marked before the request goes out: a reload while it is under way
    // (the server may already have woken the pet, the answer lost) still
    // finds this wake and shows its introduction instead of the form. Only
    // the introduction seen before and the time: nothing of the draft.
    sentAt = Date.now();
    writeMarker({before, at: sentAt});
    const {pet} = await api.request<{pet: OnboardingPet}>("/api/v1/onboarding/pet", {method: "POST", body: JSON.stringify({
      backend, account_mode: accountMode, model_source: source, model_id: draft.pet_model_id || "",
      wire_model: draft.pet_wire_model || "", codex_account_id: draft.pet_codex_account_id || "",
      claude_account_id: draft.pet_claude_account_id || "", agy_account_id: draft.pet_agy_account_id || "",
      name, personality, settings: {...draft, enabled: true},
    })});
    const startedAt = sentAt;
    // Another tab's wake is shown as it is: its introduction is not "old".
    const already = Boolean(pet?.already_awake);
    const from = already ? "" : before;
    if (pet) startWake(pet, from, startedAt, already);
    else wake = {before, startedAt, intro: {state: "pending", text: t("pending")}, timer: 0, turn: "", already};
    // Another tab's wake: after a reload it is still shown as that, with
    // nothing of this page saved.
    writeMarker(already ? {before: "", at: startedAt, rejected: true} : {before: from, at: startedAt});
    busy = false;
    await hooks.done().catch(() => {});
    panel.querySelector<HTMLElement>("#pet-first-identity")?.setAttribute("hidden", "");
    showWoke(panel, section);
  } catch (error) {
    busy = false;
    // Refused by the server (4xx): this request woke nothing. Otherwise
    // (no answer, a server error) the marker stays: an answer lost on the way
    // may hide a wake the server made. A reload's read decides; a pet still
    // asleep clears it.
    const code = (error as {status?: number}).status || 0;
    const marker = readMarker();
    if (code >= 400 && code < 500 && sentAt && marker?.at === sentAt) writeMarker({...marker, rejected: true});
    setState(section, "failed");
    status.classList.add("error");
    status.textContent = t("failed", {message: error instanceof Error ? error.message : String(error)});
    syncButton(panel, section);
  }
}

function showWoke(panel: HTMLElement, section: HTMLElement): void {
  if (!wake) return;
  section.hidden = false;
  setState(section, "done");
  section.querySelector<HTMLElement>("#pet-first-wake-note")!.hidden = true;
  section.querySelector<HTMLElement>("#pet-first-wake-button")!.hidden = true;
  const status = section.querySelector<HTMLElement>("#pet-first-wake-status")!;
  status.classList.remove("error");
  status.textContent = wake.already ? t("already") : t("woke");
  renderIntro(panel, section);
  if (wake.intro.state === "pending" || wake.intro.state === "slow") poll(panel, section);
}

function renderIntro(panel: HTMLElement, section: HTMLElement): void {
  const intro = section.querySelector<HTMLElement>("#pet-first-intro")!;
  if (!wake) return;
  const art = panel.querySelector(".pet-character-option.active .assistant-character-preview")?.innerHTML || "";
  const waiting = wake.intro.state === "pending" || wake.intro.state === "slow";
  const failed = wake.intro.state === "failed";
  const html = `<span class="pet-first-intro-art" aria-hidden="true">${art}</span>
    <div class="pet-first-intro-bubble${waiting ? " waiting" : ""}${failed ? " error" : ""}" role="status" aria-live="polite" aria-label="${escapeHTML(t("introLabel"))}" data-intro-state="${wake.intro.state}"><p></p>${failed ? `<button type="button" class="secondary" id="pet-first-intro-retry">${t("retry")}</button>` : ""}</div>
    <p class="assistant-settings-note pet-first-where">${t("where")}</p>`;
  if (intro.dataset.rendered !== html) {
    intro.dataset.rendered = html;
    intro.innerHTML = html;
    intro.querySelector("#pet-first-intro-retry")?.addEventListener("click", () => void retryIntro(panel, section));
  }
  intro.querySelector("p")!.textContent = wake.intro.text;
  const retry = intro.querySelector<HTMLButtonElement>("#pet-first-intro-retry");
  if (retry) retry.disabled = retrying;
  intro.hidden = false;
}

// Asks for the introduction again, for the Turn that failed. The server
// starts one new request only if that Turn is still the failed one, so a
// second tab or a double click gets the current state back instead.
async function retryIntro(panel: HTMLElement, section: HTMLElement): Promise<void> {
  if (!wake || retrying || wake.intro.state !== "failed") return;
  retrying = true;
  renderIntro(panel, section);
  try {
    const {pet} = await api.request<{pet: OnboardingPet}>("/api/v1/onboarding/pet", {method: "POST",
      body: JSON.stringify({retry_intro: true, intro_turn_id: wake.turn})});
    retrying = false;
    if (!wake) return;
    if (pet) {
      if (pet.intro_turn_id !== wake.turn || pet.intro_status !== "failed") wake.startedAt = Date.now();
      wake.turn = pet.intro_turn_id || "";
      wake.intro = introView(pet, wake.before, Date.now() - wake.startedAt);
    }
    if (section.isConnected) {
      renderIntro(panel, section);
      if (wake.intro.state === "pending" || wake.intro.state === "slow") poll(panel, section);
    }
  } catch (error) {
    retrying = false;
    if (!wake) return;
    if (section.isConnected) {
      renderIntro(panel, section);
      section.querySelector<HTMLElement>("#pet-first-intro p")!.textContent = t("retryFailed", {message: error instanceof Error ? error.message : String(error)});
    }
  }
}

function poll(panel: HTMLElement, section: HTMLElement): void {
  if (!wake || wake.timer) return;
  wake.timer = window.setTimeout(async () => {
    if (!wake) return;
    wake.timer = 0;
    let pet: OnboardingPet | null = null;
    try { pet = await readStatus(); } catch { /* try again on the next round */ }
    if (!wake) return;
    if (pet) {
      wake.turn = pet.intro_turn_id || "";
      wake.intro = introView(pet, wake.before, Date.now() - wake.startedAt);
    }
    // Keep going while the page shows it; a later open picks it up again.
    if (section.isConnected) renderIntro(panel, section);
    if ((wake.intro.state === "pending" || wake.intro.state === "slow") && section.isConnected) poll(panel, section);
  }, POLL_MS);
}

function introView(pet: OnboardingPet, before: string, elapsed: number): IntroView {
  if (before && pet.intro_turn_id === before) return {state: "old", text: t("introOld")};
  if (pet.intro_status === "done" && pet.intro) return {state: "done", text: pet.intro};
  if (pet.intro_status === "failed") return {state: "failed", text: t("introFailed", {message: pet.intro_error || t("unknown")})};
  return elapsed > SLOW_MS ? {state: "slow", text: t("slow")} : {state: "pending", text: t("pending")};
}
