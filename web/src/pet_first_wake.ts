import {api} from "./api.js";
import {currentLocale} from "./i18n.js";
import {loadStylesheet} from "./terminal_assets.js";
import type {OnboardingPet} from "./types.js";

// The pet settings page's first wake (task-1106). Until the pet has woken
// once, the page gets what only the first wake needs: an optional name and
// personality, and "Save and wake" next to the owner's own Enable switch. It
// saves the page's draft, then wakes the pet through the same activation the
// setup guide used (POST /api/v1/onboarding/pet), and shows the
// self-introduction that wake really produced: pending while it is written,
// its own text when done, the error when it failed. Never an older reply and
// never made-up text. Everything else on the page stays as it was.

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
    introFailed: "这次自我介绍没有生成成功：{message}。宠物已经启用，可以先继续，稍后再和它聊天。",
    introOld: "它之前已经做过自我介绍，这次没有生成新的介绍。",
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
    introFailed: "The introduction didn't come through: {message}. Your pet is enabled; go on and chat with it later.",
    introOld: "Your pet introduced itself before, so this wake wrote no new introduction.",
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
const POLL_MS = 2000;
const SLOW_MS = 180000;

type IntroView = {state: "pending" | "slow" | "done" | "failed" | "old"; text: string};

// One wake per page load: it outlives the settings page being left and
// opened again, so its introduction keeps showing until the page reloads.
let wake: {before: string; startedAt: number; intro: IntroView; timer: number} | null = null;
let busy = false;
let mounts = 0;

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
  void readStatus().then(pet => {
    if (mount !== mounts || wake) return;
    if (pet.activated) {
      identityHost.hidden = host.hidden = true;
      setState(host, "awake");
      return;
    }
    identityHost.hidden = host.hidden = false;
    // Keep a working choice; otherwise start from the guide's first step.
    const source = storedSource();
    if (source && (!pet.model_configured || !pet.model_available)) {
      const accountID = source.model_source === "claude_native" ? source.claude_account_id
        : source.model_source === "agy_native" ? source.agy_account_id : source.codex_account_id;
      hooks.select({source: source.model_source, modelID: source.model_id || "", wireModel: source.wire_model || "", accountID: accountID || ""});
    }
    syncButton(panel, host);
  }, () => {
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
  try {
    const draft = hooks.read();
    const before = (await readStatus()).intro_turn_id || "";
    // Save the rest of the page first, still disabled: enabling is the
    // activation's job, after the name and personality are in place.
    await api.updatePetSettings({...draft, enabled: false} as Parameters<typeof api.updatePetSettings>[0]);
    const name = panel.querySelector<HTMLInputElement>("#pet-first-name")?.value.trim() || "";
    const personality = panel.querySelector<HTMLInputElement>("#pet-first-personality")?.value.trim() || "";
    // Exactly the fields the server's OnboardingPetInput declares.
    await api.request("/api/v1/onboarding/pet", {method: "POST", body: JSON.stringify({
      backend: "", account_mode: "", model_source: draft.pet_model_source || "", model_id: draft.pet_model_id || "",
      wire_model: draft.pet_wire_model || "", codex_account_id: draft.pet_codex_account_id || "",
      claude_account_id: draft.pet_claude_account_id || "", agy_account_id: draft.pet_agy_account_id || "",
      name, personality,
    })});
    wake = {before, startedAt: Date.now(), intro: {state: "pending", text: t("pending")}, timer: 0};
    busy = false;
    await hooks.done().catch(() => {});
    panel.querySelector<HTMLElement>("#pet-first-identity")?.setAttribute("hidden", "");
    showWoke(panel, section);
  } catch (error) {
    busy = false;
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
  status.textContent = t("woke");
  renderIntro(panel, section);
  if (wake.intro.state === "pending" || wake.intro.state === "slow") poll(panel, section);
}

function renderIntro(panel: HTMLElement, section: HTMLElement): void {
  const intro = section.querySelector<HTMLElement>("#pet-first-intro")!;
  if (!wake) return;
  const art = panel.querySelector(".pet-character-option.active .assistant-character-preview")?.innerHTML || "";
  const waiting = wake.intro.state === "pending" || wake.intro.state === "slow";
  const html = `<span class="pet-first-intro-art" aria-hidden="true">${art}</span>
    <div class="pet-first-intro-bubble${waiting ? " waiting" : ""}${wake.intro.state === "failed" ? " error" : ""}" role="status" aria-live="polite" aria-label="${escapeHTML(t("introLabel"))}" data-intro-state="${wake.intro.state}"><p></p></div>
    <p class="assistant-settings-note pet-first-where">${t("where")}</p>`;
  if (intro.dataset.rendered !== html) {
    intro.dataset.rendered = html;
    intro.innerHTML = html;
  }
  intro.querySelector("p")!.textContent = wake.intro.text;
  intro.hidden = false;
}

function poll(panel: HTMLElement, section: HTMLElement): void {
  if (!wake || wake.timer) return;
  wake.timer = window.setTimeout(async () => {
    if (!wake) return;
    wake.timer = 0;
    let pet: OnboardingPet | null = null;
    try { pet = await readStatus(); } catch { /* try again on the next round */ }
    if (!wake) return;
    if (pet) wake.intro = introView(pet, wake.before, Date.now() - wake.startedAt);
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
