import {api} from "./api.js";
import {BROWSER_CONTROL_MAX_PASTE_BYTES, browserTextByteLength, browserKeyCommand, browserTextActions, browserViewportPoint} from "./browser_task_panel.js";
import type {BrowserFrame, BrowserPageAction} from "./types.js";

type LoginTab = {id: string; title: string; url: string};

// A short-lived, Owner-only view. The task panel and this dialog use the same
// CSS viewport mapping, page action vocabulary, frame headers and input slot.
export function openBrowserLogin(profile: string, login: string, finished: () => void, reportError: (error: unknown) => void): void {
  const base = `/api/v1/browser/profiles/${encodeURIComponent(profile)}/login/${encodeURIComponent(login)}`;
  const dialog = document.createElement("dialog");
  dialog.className = "browser-login-dialog";
  dialog.innerHTML = `<style>
.browser-login-dialog { width: min(860px, 94vw); max-height: 94vh; overflow: auto; }
.browser-login-dialog label { display: flex; gap: 8px; align-items: center; }
.browser-login-dialog form { display: flex; gap: 8px; margin-block: 12px; }
.browser-login-dialog form label, .browser-login-dialog input, .browser-login-dialog textarea { flex: 1; min-width: 0; }
.browser-login-dialog img { width: 100%; max-height: 58vh; object-fit: contain; margin-block: 8px; }
.browser-login-dialog select { max-width: 75%; }
</style><div class="dialog-head"><h2>在网页中登录</h2><button type="button" data-finish>结束登录</button></div>
    <form><label>登录网址<input type="url" required placeholder="https://"></label><button>打开</button></form>
    <label>标签页<select></select></label><img alt="登录页面" hidden draggable="false">
    <label>页面键盘输入<textarea rows="1" autocomplete="off" spellcheck="false" placeholder="先点页面输入框，再输入"></textarea></label>
    <p role="status">登录期间由你独占，五分钟后自动释放。</p>`;
  document.body.append(dialog);
  const form = dialog.querySelector("form")!;
  const address = dialog.querySelector("input")!;
  const select = dialog.querySelector("select")!;
  const image = dialog.querySelector("img")!;
  const keyboard = dialog.querySelector("textarea")!;
  const status = dialog.querySelector<HTMLElement>("[role=status]")!;
  const abort = new AbortController();
  let timer = 0;
  let current = "";
  let imageURL = "";
  let frame: BrowserFrame | undefined;
  let generation = 0;
  let input = Promise.resolve();
  const errorText = (error: unknown) => { if (!abort.signal.aborted) status.textContent = error instanceof Error ? error.message : String(error); };
  function selectTab(id: string) {
    if (id === current) return;
    current = id;
    generation++;
    frame = undefined;
    image.hidden = true;
    keyboard.value = "";
  }
  function send(action: BrowserPageAction) {
    const id = current;
    const at = generation;
    if (!id || !frame) return;
    input = input.then(async () => {
      if (abort.signal.aborted || at !== generation) return;
      await api.request(base + "/tabs/" + encodeURIComponent(id) + "/actions", {
        method: "POST", body: JSON.stringify(action), signal: abort.signal,
      });
    }).catch(errorText);
  }
  async function refresh() {
    const at = generation;
    try {
      const {tabs} = await api.request<{tabs: LoginTab[]}>(base + "/tabs", {signal: abort.signal});
      if (abort.signal.aborted || at !== generation) return;
      if (!tabs.some(tab => tab.id === current)) selectTab(tabs[0]?.id || "");
      select.replaceChildren(...tabs.map(tab => new Option(tab.title || tab.url, tab.id, false, tab.id === current)));
      if (!current) return;
      const selected = generation;
      const next = await api.browserFrameAt(base + "/tabs/" + encodeURIComponent(current) + "/frame", abort.signal);
      if (abort.signal.aborted || generation !== selected) return;
      const url = URL.createObjectURL(next.blob);
      const decoded = new Image();
      decoded.src = url;
      try {
        await decoded.decode();
        if (abort.signal.aborted || generation !== selected) return;
        image.src = url;
        image.hidden = false;
        frame = next;
        URL.revokeObjectURL(imageURL);
        imageURL = url;
      } finally { if (imageURL !== url) URL.revokeObjectURL(url); }
    } catch (error) {
      errorText(error);
      frame = undefined;
      image.hidden = true;
      if ((error as {code?: string}).code === "browser_login_expired") {
        abort.abort();
      }
    } finally { if (!abort.signal.aborted) timer = window.setTimeout(() => void refresh(), 650); }
  }
  form.addEventListener("submit", event => {
    event.preventDefault();
    void api.request<{tab: LoginTab}>(base + "/tabs", {method: "POST",
      body: JSON.stringify({url: address.value}), signal: abort.signal}).then(({tab}) => {
      selectTab(tab.id);
    }).catch(errorText);
  });
  select.addEventListener("change", () => selectTab(select.value));
  image.addEventListener("click", event => {
    if (!frame) return;
    const point = browserViewportPoint(event.clientX, event.clientY, image.getBoundingClientRect(),
      image.naturalWidth, image.naturalHeight, frame.viewportWidth, frame.viewportHeight);
    if (point) { send({kind: "click", ...point}); keyboard.focus({preventScroll: true}); }
  });
  image.addEventListener("wheel", event => {
    if (!frame || event.ctrlKey || event.metaKey) return;
    event.preventDefault();
    const point = browserViewportPoint(event.clientX, event.clientY, image.getBoundingClientRect(),
      image.naturalWidth, image.naturalHeight, frame.viewportWidth, frame.viewportHeight);
    if (point) send({kind: "scroll", ...point, delta_x: Math.round(event.deltaX), delta_y: Math.round(event.deltaY)});
  }, {passive: false});
  keyboard.addEventListener("keydown", event => {
    // Let the local clipboard produce one committed text input, including Cmd+V.
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "v") return;
    if (composing || event.isComposing) return;
    const command = browserKeyCommand(event);
    if (command?.kind === "key") {
      event.preventDefault();
      send({kind: "key", keys: command.keys});
    }
  });
  function commitText() {
    const text = keyboard.value;
    keyboard.value = "";
    if (browserTextByteLength(text) > BROWSER_CONTROL_MAX_PASTE_BYTES) {
      status.textContent = "一次最多输入 16 KB";
      return;
    }
    for (const action of browserTextActions(text)) send(action);
  }
  let composing = false;
  keyboard.addEventListener("compositionstart", () => { composing = true; });
  keyboard.addEventListener("compositionend", () => { composing = false; commitText(); });
  keyboard.addEventListener("input", () => { if (!composing) commitText(); });
  dialog.querySelector("[data-finish]")!.addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => {
    abort.abort();
    window.clearTimeout(timer);
    URL.revokeObjectURL(imageURL);
    dialog.remove();
    void api.request(base, {method: "DELETE"}).catch(error => {
      if ((error as {code?: string}).code !== "browser_login_expired") reportError(error);
    }).finally(finished);
  }, {once: true});
  window.addEventListener("hashchange", () => dialog.close(), {once: true, signal: abort.signal});
  dialog.showModal();
  void refresh();
}
