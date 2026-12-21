import {api} from "./api.js";
import {currentLocale} from "./i18n.js";
import {icon} from "./icons.js";

const local = (zh: string, en: string) => currentLocale() === "en-US" ? en : zh;

// Physical event.code to Xvfb's evdev keycodes. Text composed by an IME is
// delivered separately and never uses the host clipboard.
const keys: Record<string, number> = {};
for (const [first, row] of [
  [9, "Escape Digit1 Digit2 Digit3 Digit4 Digit5 Digit6 Digit7 Digit8 Digit9 Digit0 Minus Equal Backspace Tab"],
  [24, "KeyQ KeyW KeyE KeyR KeyT KeyY KeyU KeyI KeyO KeyP BracketLeft BracketRight Enter ControlLeft"],
  [38, "KeyA KeyS KeyD KeyF KeyG KeyH KeyJ KeyK KeyL Semicolon Quote Backquote ShiftLeft Backslash"],
  [52, "KeyZ KeyX KeyC KeyV KeyB KeyN KeyM Comma Period Slash ShiftRight NumpadMultiply AltLeft Space CapsLock"],
  [67, "F1 F2 F3 F4 F5 F6 F7 F8 F9 F10"], [95, "F11 F12"], [104, "NumpadEnter ControlRight"],
  [108, "AltRight"], [110, "Home ArrowUp PageUp ArrowLeft ArrowRight End ArrowDown PageDown Insert Delete"],
] as const) row.split(" ").forEach((code, i) => keys[code] = first + i);

type App = {id: string; name: string; template: string};
type Panel = {taskCode?: string; stage: HTMLElement; accepts: (id: string) => boolean; render: () => void; closed: () => void};
type Follow = {openedAt: number; signal: AbortSignal; visible: () => boolean};
type Viewer = {
  inline: (stage: HTMLElement) => boolean; origin?: string; release: () => void; close: () => void;
  update: () => void; reveal: () => boolean;
};
const panels = new Map<string, Panel>();
const viewers = new Map<string, Viewer>();
const starts = new Map<string, Promise<unknown>>();
let topWindow = 65;

// A bare click can blur the canvas to body and leave a page selection
// anchor. Remember just that mouse click, never a generic body focus.
const taskChat = "#message-form textarea";
let appGap: {viewer: Element; taskID: string; confirmed: boolean; cancel: () => void} | undefined;

function noteAppGap(event: MouseEvent, from: Element | null) {
  const hit = event.target;
  if (!(hit instanceof Element) || !hit.matches(".hosted-screen, #conversation-list.messages")) return;
  if (!from?.matches(".hosted-screen canvas, .hosted-input input")) return;
  const viewer = from.closest(".task-app-stage .hosted-viewer");
  const taskID = viewer?.closest<HTMLElement>("#desktop-tool")?.dataset.taskId;
  if (!viewer || !taskID || !viewer.closest(".task-grid")?.contains(hit) || event.detail !== 1) return;

  const controller = new AbortController();
  const options = {capture:true, signal:controller.signal};
  const cancel = () => {
    controller.abort();
    appGap = undefined;
  };
  const gap = {viewer, taskID, confirmed:false, cancel};
  appGap = gap;
  document.addEventListener("click", click => {
    if (!click.isTrusted || click.target !== hit || !(click instanceof PointerEvent) || click.pointerType !== "mouse" ||
        Math.hypot(click.clientX-event.clientX, click.clientY-event.clientY) > 4 ||
        document.activeElement !== document.body || !document.getSelection()?.isCollapsed) {
      cancel();
      return;
    }
    gap.confirmed = true;
  }, {...options, once:true});
  document.addEventListener("focusin", cancel, options);
  document.addEventListener("keydown", e => { if (e.key !== "Shift") cancel(); }, options);
  document.addEventListener("dragstart", cancel, options);
  document.addEventListener("pointercancel", cancel, options);
  document.addEventListener("pointerdown", e => {
    if (e.pointerType !== "mouse" || !e.shiftKey || !(e.target instanceof Element && e.target.matches(taskChat))) cancel();
  }, options);
  // Do not capture the canvas blur caused by the blank click itself.
  window.addEventListener("blur", cancel, {signal:controller.signal});
}

// Chromium can extend a Shift-click selection from the previous editor,
// refocus its draft, or leave the new editor focused without a usable caret.
// Only start a fresh caret when crossing between an app and Task chat.
function switchAppEditor(event: MouseEvent) {
  const gap = appGap;
  gap?.cancel();
  if (!event.isTrusted || event.defaultPrevented || event.button !== 0 ||
      event.altKey || event.ctrlKey || event.metaKey) return;
  const from = document.activeElement;
  if (!event.shiftKey) return noteAppGap(event, from);
  const to = event.target;
  if (!(to instanceof HTMLInputElement || to instanceof HTMLTextAreaElement) || to === from || to.disabled) return;
  // The shell can replace the textarea while preserving the live panel.
  const viaGap = gap?.confirmed && from === document.body && document.getSelection()?.isCollapsed &&
    panels.get(gap.taskID)?.stage.contains(gap.viewer) && gap.viewer.getClientRects().length &&
    gap.viewer.closest(".task-grid")?.contains(to);
  if (!((viaGap || from?.closest(".hosted-viewer")) && to.matches(taskChat)) &&
      !(from?.matches(taskChat) && to.matches(".hosted-input input"))) return;

  const caret = document.caretPositionFromPoint?.(event.clientX, event.clientY);
  const offset = caret?.offsetNode === to ? caret.offset : to.value.length;
  event.preventDefault();
  to.focus({preventScroll:true});
  if (document.activeElement === to) to.setSelectionRange(offset, offset);
}

// Coalesce only explicit owner opens. Neither navigation nor a socket retry
// enters this path, and each caller checks its own page before showing a view.
export function startForViewer(id: string) {
  let pending = starts.get(id);
  if (!pending) {
    const operation = "start";
    pending = api.request(`/api/v1/apps/${id}/${operation}`, {method:"POST", body:"{}"})
      .finally(() => starts.delete(id));
    starts.set(id, pending);
  }
  return pending;
}

export function revealAppViewer(id: string) {
  return viewers.get(id)?.reveal() ?? false;
}

export function appPanel(taskID: string, taskCode: string | undefined, stage: HTMLElement, accepts: Panel["accepts"], render: Panel["render"], closed: Panel["closed"]) {
  panels.set(taskID, {taskCode, stage, accepts, render, closed});
  const inline = () => Array.from(viewers.values()).find(view => view.inline(stage));
  const update = () => viewers.forEach(view => { if (view.origin === taskID) view.update(); });
  const closeInline = () => inline()?.close();
  return {
    closeInline, update,
    follow(item: App, openedAt: number, signal: AbortSignal, visible: () => boolean) {
      // A floating, minimized or connecting viewer already owns this id.
      if (viewers.has(item.id) || starts.has(item.id) || !accepts(item.id)) return false;
      createViewer(item, taskID, undefined, {openedAt, signal, visible});
      return viewers.has(item.id);
    },
    pause() {
      if (appGap && stage.contains(appGap.viewer)) appGap.cancel();
      inline()?.release();
      update();
    },
    dispose() {
      if (panels.get(taskID)?.stage === stage) panels.delete(taskID);
      closeInline();
      update();
    },
  };
}

// Pointer and keyboard resizing share viewport bounds. Keep the title and
// close control reachable after zoom, rotation or a window resize.
function positionWindow(root: HTMLElement, handle: HTMLElement, grip: HTMLElement) {
  let box: {x: number; y: number; w: number; h: number} | undefined;
  const layout = () => {
    if (!root.classList.contains("floating")) return;
    const w = Math.min(innerWidth - 12, 820);
    const h = Math.min(innerHeight - 12, innerWidth < 640 ? innerHeight * .58 : 620);
    box ??= {x: innerWidth < 640 ? (innerWidth - w) / 2 : innerWidth - w - 12, y: Math.min(88, (innerHeight - h) / 2), w, h};
    box.w = Math.min(innerWidth, Math.max(300, box.w));
    box.h = Math.min(innerHeight, Math.max(250, box.h));
    box.x = Math.max(0, Math.min(innerWidth - box.w, box.x));
    box.y = Math.max(0, Math.min(innerHeight - box.h, box.y));
    for (const [name, value] of Object.entries(box)) root.style.setProperty("--app-"+name, value+"px");
  };
  for (const control of [handle, grip]) {
    const offset = (dx: number, dy: number) => {
      if (!box) return;
      if (control === handle) { box.x += dx; box.y += dy; }
      else { box.w += dx; box.h += dy; }
      layout();
    };
    control.onkeydown = event => {
      if (!root.classList.contains("floating") || !event.key.startsWith("Arrow")) return;
      event.preventDefault();
      offset(event.key === "ArrowLeft" ? -16 : event.key === "ArrowRight" ? 16 : 0,
        event.key === "ArrowUp" ? -16 : event.key === "ArrowDown" ? 16 : 0);
    };
    control.onpointerdown = event => {
      if (event.button !== 0 || !event.isPrimary || !root.classList.contains("floating") || !box) return;
      control.setPointerCapture(event.pointerId);
      const start = {...box};
      control.onpointermove = move => {
        if (!control.hasPointerCapture(move.pointerId)) return;
        box = {...start};
        offset(move.clientX - event.clientX, move.clientY - event.clientY);
      };
    };
    control.onlostpointercapture = () => { control.onpointermove = null; };
  }
  return layout;
}

// Keep the inline input strip in place. A temporary CSS translation moves
// the pet's hit area with its artwork, without changing its drag transform
// or saved coordinates. Floating windows already sit above the pet.
function keepInputClear(surface: HTMLElement) {
  const panel = surface.closest<HTMLElement>(".task-apps");
  const pet = document.getElementById("assistant-pet");
  if (!panel || !pet) return;
  const bar = surface.querySelector<HTMLElement>(".hosted-input")!;
  const original = pet.style.translate;
  let lift = 0;
  const adjust = () => {
    const strip = bar.getBoundingClientRect();
    const box = pet.getBoundingClientRect();
    // Recover the unshifted bounds even under UI zoom. Measuring only the
    // current overlap would repeatedly undo and reapply our own change.
    const scale = box.height / pet.offsetHeight || 1;
    const bottom = box.bottom + lift * scale;
    const overlaps = strip.height && box.height && box.right > strip.left && box.left < strip.right
      && bottom > strip.top && bottom - box.height < strip.bottom;
    const next = overlaps ? Math.round((bottom - strip.top) / scale) + 8 : 0;
    if (next === lift) return;
    lift = next;
    pet.style.translate = lift ? `0 -${lift}px` : original;
  };
  const movement = new MutationObserver(adjust);
  movement.observe(pet, {attributes:true, attributeFilter:["style"]});
  const sizes = new ResizeObserver(adjust);
  for (const element of [surface, bar, pet]) sizes.observe(element);
  panel.addEventListener("scroll", adjust);
  window.addEventListener("resize", adjust);
  adjust();
  return () => {
    movement.disconnect();
    sizes.disconnect();
    panel.removeEventListener("scroll", adjust);
    window.removeEventListener("resize", adjust);
    if (lift) pet.style.translate = original;
  };
}

export function openAppViewer(item: App, origin?: string, reload?: () => void) {
  if (revealAppViewer(item.id)) return;
  if (origin && !panels.get(origin)?.accepts(item.id)) return;
  createViewer(item, origin, reload);
}

function createViewer({id, name, template}: App, origin?: string, reload?: () => void, follow?: Follow) {
  // Never retain a Task grant in the owner viewer.
  const item = {id, name, template};
  const root = document.createElement("section");
  root.className = "hosted-viewer";
  root.setAttribute("role", "region");
  let alive = true;
  const close = local("关闭视图","Close view");
  root.innerHTML = `<section class="hosted-window">
    <header>
      <strong data-drag></strong>
      <button data-pop></button>
      <button data-mode></button>
      <button data-size>${local("原尺寸","Actual size")}</button>
      <button data-full class="icon-button"></button>
      <button class="icon-button" data-minimize title="${local("最小化","Minimize")}" aria-label="${local("最小化","Minimize")}">−</button>
      <button class="icon-button" data-close aria-label="${close}" title="${close}">${icon("close")}</button>
    </header>
    <div class="hosted-screen">
      <canvas tabindex="0" width="1280" height="800"></canvas>
      <div class="hosted-status" role="status"><span></span><button data-retry hidden>${local("重新连接","Reconnect")}</button>
        <button data-return hidden>${local("返回","Back")}</button></div>
    </div>
    <form class="hosted-input"><input maxlength="64" autocomplete="off" spellcheck="false" placeholder="${local("输入中文或使用手机键盘","Type with IME or mobile keyboard")}" aria-label="${local("输入文字","Type text")}">
      <button type="submit">${local("输入","Type")}</button><button type="button" data-enter>Enter</button><button type="button" data-back>⌫</button>
    </form>
  </section><button data-resize title="${local("调整大小","Resize")}" aria-label="${local("调整大小","Resize")}"></button>`;
  const get = <T extends HTMLElement = HTMLButtonElement>(selector: string) => root.querySelector<T>(selector)!;
  const surface = get<HTMLElement>(".hosted-window");
  const canvas = get<HTMLCanvasElement>("canvas");
  const screen = get<HTMLElement>(".hosted-screen");
  const context = canvas.getContext("2d")!;
  const status = get<HTMLElement>(".hosted-status");
  const retry = get("[data-retry]");
  const back = get("[data-return]");
  const mode = get("[data-mode]");
  const full = get("[data-full]");
  const field = get<HTMLInputElement>("input");
  canvas.setAttribute("aria-label", item.name);
  let socket: WebSocket | undefined;
  let heartbeat = 0;
  let reconnect = 0;
  let attempts = 0;
  let desktop = false;
  let frame = 0;
  const send = (event: object) => {
    if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify(event));
  };
  // At actual size the browser owns panning. At a scroll boundary it may
  // deliver pointerup instead of pointercancel, even after a long swipe.
  let tap: {id:number; x:number; y:number; left:number; top:number; start:number} | undefined;
  const cancelTap = () => { tap = undefined; };
  const held = new Set<number>();
  const release = () => { held.clear(); cancelTap(); if (!follow) send({type: "release"}); };
  screen.onscroll = cancelTap;
  canvas.onlostpointercapture = event => { if (event.buttons) release(); else cancelTap(); };
  window.addEventListener("blur", release);
  const state = (message: string, action?: "retry" | "back") => {
    cancelTap();
    status.hidden = !message;
    get(".hosted-status span").textContent = message;
    retry.hidden = action !== "retry";
    back.hidden = action !== "back";
    if (message) screen.scrollTo(0,0);
    mode.disabled = Boolean(message);
    field.disabled = Boolean(message);
    root.querySelectorAll<HTMLButtonElement>(".hosted-input button").forEach(button => button.disabled = Boolean(message));
  };
  const labelMode = () => {
    mode.textContent = desktop ? local("返回应用","Back to app") : local("完整桌面","Desktop");
  };
  labelMode();
  mode.onclick = () => {
    release();
    desktop = !desktop;
    send({type: "view", desktop});
    labelMode();
    canvas.focus();
  };
  // Without the native fullscreen API a fixed descendant of the panel
  // would be clipped by its container. Move the same node to the body.
  let fallbackParent: HTMLElement | undefined;
  const exitFallback = () => {
    root.classList.remove("expanded");
    if (fallbackParent) fallbackParent.append(root);
    fallbackParent = undefined;
    setFull();
  };
  let restorePet: (() => void) | undefined;
  const syncInput = () => {
    restorePet?.();
    restorePet = root.classList.contains("full") ? undefined : keepInputClear(surface);
  };
  const setFull = () => {
    const expanded = document.fullscreenElement === surface || root.classList.contains("expanded");
    full.innerHTML = icon(expanded ? "compress" : "expand");
    full.title = expanded
      ? local("退出全屏","Exit full screen") : local("全屏","Full screen");
    full.setAttribute("aria-label", full.title);
    full.setAttribute("aria-pressed",String(expanded));
    root.classList.toggle("full", expanded);
    syncInput();
  };
  full.onclick = async () => {
    if (document.fullscreenElement === surface) await document.exitFullscreen();
    else if (root.classList.contains("expanded")) exitFallback();
    else {
      try { await surface.requestFullscreen(); }
      catch {
        if (!alive || root.hidden || !root.getClientRects().length) return;
        if (root.parentElement !== document.body) {
          fallbackParent = root.parentElement!;
          document.body.append(root);
        }
        root.classList.add("expanded");
      }
    }
    if (!alive) return;
    setFull();
    canvas.focus({preventScroll:true});
  };
  setFull();
  document.addEventListener("fullscreenchange", setFull);
  const size = get("[data-size]");
  const setSize = (actual: boolean) => {
    cancelTap();
    screen.classList.toggle("actual-size", actual);
    size.textContent = actual ? local("适应窗口","Fit") : local("原尺寸","Actual size");
  };
  // A scaled-down 1280px editor makes ordinary body text unreadable on phones.
  setSize(item.template === "editor" && window.innerWidth <= 640);
  size.onclick = () => {
    setSize(!screen.classList.contains("actual-size"));
    canvas.focus({preventScroll:true});
  };
  canvas.onblur = release;
  canvas.oncontextmenu = event => event.preventDefault();
  const point = (event: MouseEvent) => {
    const rect = canvas.getBoundingClientRect();
    if (!(rect.width > 0 && rect.height > 0)) return;
    return {
      x: Math.min(1279, Math.max(0, Math.floor((event.clientX - rect.left) * 1280 / rect.width))),
      y: Math.min(799, Math.max(0, Math.floor((event.clientY - rect.top) * 800 / rect.height))),
    };
  };
  canvas.onpointerdown = canvas.onpointermove = canvas.onpointerup = event => {
    if (!event.isPrimary || !status.hidden) { cancelTap(); return; }
    const position = point(event);
    if (!position) { cancelTap(); return; }
    const {x, y} = position;
    if (event.pointerType === "touch" && screen.classList.contains("actual-size")) {
      if (event.type === "pointerdown") {
        tap = event.button === 0 ? {
          id:event.pointerId, x:event.clientX, y:event.clientY,
          left:screen.scrollLeft, top:screen.scrollTop, start:event.timeStamp,
        } : undefined;
        return;
      }
      const start = tap;
      if (!start || start.id !== event.pointerId ||
          screen.scrollLeft !== start.left || screen.scrollTop !== start.top ||
          event.timeStamp - start.start > 550) {
        cancelTap();
        return;
      }
      // Once it has crossed the slop, returning to the start is still a drag.
      const moved = (p: PointerEvent) => Math.hypot(p.clientX-start.x, p.clientY-start.y) > 8;
      if (moved(event) || event.getCoalescedEvents?.().some(moved)) {
        cancelTap();
        return;
      }
      if (event.type === "pointerup") {
        cancelTap();
        if (event.button === 0) {
          canvas.focus({preventScroll:true});
          for (const down of [true,false]) send({type:"button",code:1,x,y,down});
        }
      }
      return;
    }
    if (event.type === "pointermove") {
      if (document.activeElement === canvas && socket && socket.bufferedAmount < 8192) send({type:"move", x, y});
      return;
    }
    if (event.button < 0 || event.button > 2) return;
    if (event.type === "pointerdown") {
      canvas.focus({preventScroll:true});
      canvas.setPointerCapture(event.pointerId);
    }
    send({type:"button", code:event.button+1, x, y, down:event.type==="pointerdown"});
  };
  canvas.onpointercancel = release;
  canvas.onwheel = event => {
    if (document.activeElement !== canvas || !event.deltaY || !status.hidden || screen.classList.contains("actual-size")) return;
    const position = point(event);
    if (!position) return;
    event.preventDefault();
    const {x, y} = position;
    for (const down of [true,false]) send({type:"button",code:event.deltaY<0?4:5,down,x,y});
  };
  canvas.onkeydown = canvas.onkeyup = event => {
    if (event.key === "Escape" && root.classList.contains("expanded")) return;
    if (document.activeElement !== canvas || !status.hidden || event.isComposing || event.keyCode === 229 || event.metaKey) return;
    const code = keys[event.code];
    if (!code || (event.key === "Tab" && event.shiftKey)) return;
    if (event.type === "keyup" && !held.delete(code)) return;
    if (event.type === "keydown") held.add(code);
    event.preventDefault();
    event.stopPropagation();
    send({type:"key",code:keys[event.code],down:event.type==="keydown"});
  };
  const press = (code:number) => {
    for (const down of [true,false]) send({type:"key",code,down});
  };
  get("[data-enter]").onclick = () => press(keys.Enter);
  get("[data-back]").onclick = () => press(keys.Backspace);
  let composed = -Infinity;
  field.addEventListener("compositionend", () => { composed = performance.now(); });
  field.addEventListener("keydown", event => {
    // WebKit can commit composition just before dispatching Enter.
    if (event.key === "Enter" && !event.isComposing && (event.keyCode === 229 || performance.now() - composed <= 50)) {
      event.preventDefault();
    }
  });
  get<HTMLFormElement>("form").onsubmit = event => {
    event.preventDefault();
    // Keep printable content from a pasted IME commit. Control characters
    // are not valid text messages and must never become remote key presses.
    const text = field.value.replace(/[\r\n\t]/g, " ").replace(/\p{Cc}/gu, "");
    if (text && status.hidden) {
      send({type:"text",text});
      field.value = "";
      canvas.focus({preventScroll:true});
    }
  };
  const stopped = () => state(local("应用已停止。","The app has stopped."), "back");
  const denied = () => state(local("连接已关闭，请检查登录和应用访问权限。","Connection closed. Check your login and app access."), "back");

  // Stop closes streams before Docker finishes. A reconnect can lose the
  // lifecycle lock and get app_busy. Check this instance only, never call
  // start or automatically reopen a stream while resolving that response.
  let probe: AbortController | undefined;
  const verifyBusy = () => {
    const controller = new AbortController();
    probe = controller;
    const {signal} = controller;
    const active = () => alive && !signal.aborted && probe === controller;
    const delays = [400, 800, 1600, 3200, 6000, 8000, 10000];
    let timer = 0;
    const deadline = window.setTimeout(unknown, 32000);
    signal.addEventListener("abort", () => {
      clearTimeout(timer);
      clearTimeout(deadline);
    }, {once:true});
    function unknown() {
      if (!active()) return;
      controller.abort();
      state(local("暂时无法确认应用状态，请返回后刷新。","App status is unknown. Go back and refresh."), "back");
    }
    async function check(index: number) {
      if (!active()) return;
      try {
        const result = await api.hostedApps(signal, [item.id]);
        if (!active()) return;
        const current = result.instances.find(app => app.id === item.id);
        if (current?.state === "busy" || current?.state === "checking") {
          if (index === delays.length) return unknown();
          timer = window.setTimeout(() => check(index + 1), delays[index]);
          return;
        }
        if (current?.state === "stopped") stopped();
        else if (current?.state === "running") {
          state(local("应用仍在运行，当前视图已断开。","The app is still running. This view is disconnected."), "retry");
        } else if (current?.state === "sleeping") {
          state(local("WSL 未运行，请返回查看应用。","WSL is not running. Go back to the app list."), "back");
        } else if (current?.state === "archived" || current?.state === "purging") {
          state(local("应用已删除。","The app has been deleted."), "back");
        } else return unknown();
        controller.abort();
      } catch (error) {
        if (!active()) return;
        const code = (error as {status?: number}).status;
        if (code !== 401 && code !== 403) return unknown();
        controller.abort();
        denied();
      }
    }
    state(local("应用正忙，正在确认状态…","App busy. Checking status…"));
    void check(0);
  };
  const connect = () => {
    if (!alive) return;
    probe?.abort();
    clearTimeout(reconnect);
    state(local("正在连接…","Connecting…"));
    const url = new URL(`/api/v1/apps/${item.id}/stream`,location.origin);
    url.protocol = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = socket = new WebSocket(url);
    ws.binaryType = "arraybuffer";
    ws.onopen = () => {
      if (socket !== ws || !alive) { ws.close(); return; }
      ws.send(JSON.stringify({id:item.id, csrf:api.csrfToken(),
        follow: follow && {task_id:origin, opened_at_us:follow.openedAt},
      }));
      if (desktop) send({type:"view",desktop});
      heartbeat = window.setInterval(() => send({type:"heartbeat"}), 5000);
    };
    ws.onmessage = async event => {
      if (!(event.data instanceof ArrayBuffer)) return;
      const serial = ++frame;
      try {
        const bitmap = await createImageBitmap(new Blob([event.data], {type:"image/jpeg"}));
        if (ws === socket && serial === frame && alive) {
          if (follow) {
            if (follow.signal.aborted || !follow.visible() || !home()?.accepts(item.id)) {
              bitmap.close();
              leave();
              return;
            }
            finishFollow();
            present();
          }
          context.drawImage(bitmap, 0, 0);
          if (!status.hidden) state("");
          attempts = 0;
        }
        bitmap.close();
      } catch { ws.close(); }
    };
    ws.onclose = event => {
      if (ws !== socket || !alive) return;
      if (follow) return leave();
      socket = undefined;
      release();
      clearInterval(heartbeat);
      context.clearRect(0,0,1280,800);
      if (event.code !== 1008 && attempts++ < 2) {
        state(local("连接中断，正在重连…","Disconnected. Reconnecting…"));
        reconnect = window.setTimeout(connect, 1200);
      } else if (event.code === 1008) {
        if (event.reason === "app_busy") verifyBusy();
        else if (event.reason === "app_stopped") stopped();
        else if (event.reason === "authentication_required") denied();
        else state(local("连接已关闭，请返回检查应用状态。","Connection closed. Go back and check the app status."), "back");
      } else {
        state(local("连接中断，请检查网络和应用状态。","Disconnected. Check your network and app status."), "retry");
      }
    };
  };
  retry.onclick = () => { if (!retry.hidden) { attempts = 0; connect(); } };
  const pop = get("[data-pop]");
  const minimize = get("[data-minimize]");
  const handle = get<HTMLElement>("[data-drag]");
  const grip = get("[data-resize]");
  const restore = document.createElement("button");
  const source = origin ? (panels.get(origin)?.taskCode || "Task " + origin) : local("资源", "Resources");
  const title = local("所有者", "Owner") + " · " + source + " · " + item.name;
  handle.textContent = title;
  handle.title = title;
  handle.setAttribute("aria-label", title + " · " + local("方向键移动","Arrow keys to move"));
  root.setAttribute("aria-label", title);
  restore.textContent = title;
  restore.dataset.restoreApp = item.id;
  restore.title = local("还原应用","Restore app") + " · " + title;
  let floating = !origin;
  const home = () => origin ? panels.get(origin) : undefined;
  const layout = positionWindow(root, handle, grip);
  const raise = () => {
    if (!floating) return;
    if (topWindow >= 95) {
      topWindow = 65;
      const windows = Array.from(document.querySelectorAll<HTMLElement>(".hosted-viewer.floating"));
      windows.sort((a,b) => Number(a.style.zIndex) - Number(b.style.zIndex));
      windows.forEach(node => node.style.zIndex = String(++topWindow));
    }
    root.style.zIndex = String(++topWindow);
  };
  const update = () => {
    const canReturn = home()?.accepts(item.id);
    pop.hidden = !origin;
    pop.disabled = floating && !canReturn;
    pop.textContent = floating ? local("嵌回","Dock") : local("浮出","Float");
    pop.title = floating && !canReturn ? local("请先回到原 Task 并选择此应用","Select this app in its original Task first") : pop.textContent;
    minimize.hidden = grip.hidden = !floating;
    handle.tabIndex = floating ? 0 : -1;
    root.classList.toggle("floating", floating);
    if (!floating) root.style.removeProperty("z-index");
    layout();
  };
  const present = () => {
    if (root.isConnected) release();
    const parent = floating ? document.body : home()?.stage;
    if (!parent) return;
    const scroll = [screen.scrollLeft,screen.scrollTop];
    parent.append(root);
    update();
    syncInput();
    raise();
    home()?.render();
    screen.scrollTo(scroll[0],scroll[1]);
  };
  const unminimize = () => {
    const dock = restore.parentElement;
    restore.remove();
    if (dock && !dock.childElementCount) dock.remove();
    root.hidden = false;
    layout();
    raise();
  };
  restore.onclick = () => { unminimize(); minimize.focus(); };
  minimize.onclick = () => {
    release();
    root.hidden = true;
    let dock = document.querySelector<HTMLElement>(".hosted-dock");
    if (!dock) {
      dock = document.createElement("div");
      dock.className = "hosted-dock";
      document.body.append(dock);
    }
    dock.append(restore);
    restore.focus();
  };
  pop.onclick = () => {
    if (floating && (!home()?.accepts(item.id) || home()?.stage.childElementCount)) return;
    floating = !floating;
    present();
    pop.focus({preventScroll:true});
  };
  root.onpointerdown = raise;
  root.addEventListener("focusin", raise);
  root.onkeydown = root.onkeyup = event => {
    event.stopPropagation();
    if (event.key === "Escape" && root.classList.contains("expanded")) {
      exitFallback();
    }
  };
  const visibility = () => { if (document.hidden) release(); };
  // Until the first frame, the pending socket belongs to this exact
  // visible selection. Afterwards it is an independent owner connection.
  let followTimer = 0;
  const finishFollow = () => {
    clearTimeout(followTimer);
    follow?.signal.removeEventListener("abort", leave);
    follow = undefined;
  };
  const leave = () => {
    if (!alive) return;
    alive = false;
    release();
    finishFollow();
    restorePet?.();
    if (appGap?.viewer === root) appGap.cancel();
    viewers.delete(item.id);
    for (const panel of panels.values()) if (panel.accepts(item.id)) panel.closed();
    if (!viewers.size) document.removeEventListener("mousedown", switchAppEditor, true);
    probe?.abort();
    window.removeEventListener("pagehide", leave);
    window.removeEventListener("aha-logout", leave);
    window.removeEventListener("resize", layout);
    window.removeEventListener("blur", release);
    document.removeEventListener("visibilitychange", visibility);
    document.removeEventListener("fullscreenchange", setFull);
    clearTimeout(reconnect);
    clearInterval(heartbeat);
    socket?.close();
    socket = undefined;
    unminimize();
    root.remove();
    home()?.render();
    reload?.();
  };
  get("[data-close]").onclick = back.onclick = leave;
  window.addEventListener("pagehide", leave);
  window.addEventListener("aha-logout", leave);
  window.addEventListener("resize", layout);
  document.addEventListener("visibilitychange", visibility);
  if (!viewers.size) document.addEventListener("mousedown", switchAppEditor, true);
  viewers.set(item.id, {
    inline: stage => stage.contains(root) || fallbackParent === stage, origin, release, close: leave, update,
    reveal() {
      if (follow) return true;
      if (!back.hidden || !retry.hidden) {
        leave();
        return false;
      }
      unminimize();
      if (!floating && !home()?.accepts(item.id)) { floating = true; present(); }
      if (floating) handle.focus({preventScroll:true});
      return true;
    },
  });
  if (follow) {
    follow.signal.addEventListener("abort", leave, {once:true});
    followTimer = window.setTimeout(leave, 10000);
  } else present();
  try { connect(); }
  catch { leave(); }
}
