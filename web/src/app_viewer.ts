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

export function openAppViewer(item: {id: string; name: string; template: string}, reload: () => void, visit?: AbortSignal): void {
  if (visit?.aborted) return;
  const dialog = document.createElement("dialog");
  dialog.className = "hosted-viewer";
  const close = local("关闭视图","Close view");
  dialog.innerHTML = `<section class="hosted-window">
    <header>
      <strong></strong>
      <button data-mode></button>
      <button data-size>${local("原尺寸","Actual size")}</button>
      <button data-full></button>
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
  </section>`;
  const get = <T extends HTMLElement = HTMLButtonElement>(selector: string) => dialog.querySelector<T>(selector)!;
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
  get("strong").textContent = item.name;
  dialog.setAttribute("aria-label", item.name);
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
  const release = () => { cancelTap(); send({type: "release"}); };
  screen.onscroll = cancelTap;
  canvas.onlostpointercapture = cancelTap;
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
    dialog.querySelectorAll<HTMLButtonElement>(".hosted-input button").forEach(button => button.disabled = Boolean(message));
  };
  const labelMode = () => {
    mode.textContent = desktop ? local("返回应用","Back to app") : local("完整桌面","Desktop");
  };
  labelMode();
  mode.onclick = () => {
    cancelTap();
    desktop = !desktop;
    send({type: "view", desktop});
    labelMode();
    canvas.focus();
  };
  const setFull = () => {
    full.textContent = document.fullscreenElement || dialog.classList.contains("expanded")
      ? local("退出全屏","Exit full screen") : local("全屏","Full screen");
  };
  full.onclick = async () => {
    if (document.fullscreenElement) await document.exitFullscreen();
    else if (dialog.classList.contains("expanded")) dialog.classList.remove("expanded");
    else {
      try { await surface.requestFullscreen(); }
      catch { dialog.classList.add("expanded"); }
    }
    setFull();
    canvas.focus();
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
          for (const down of [true,false]) send({type:"button",code:1,x,y,down});
        }
      }
      return;
    }
    if (event.type === "pointermove") {
      if (socket && socket.bufferedAmount < 8192) send({type:"move", x, y});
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
    if (!event.deltaY || !status.hidden || screen.classList.contains("actual-size")) return;
    const position = point(event);
    if (!position) return;
    event.preventDefault();
    const {x, y} = position;
    for (const down of [true,false]) send({type:"button",code:event.deltaY<0?4:5,down,x,y});
  };
  canvas.onkeydown = canvas.onkeyup = event => {
    if (!keys[event.code] || event.isComposing || event.metaKey) return;
    event.preventDefault();
    event.stopPropagation();
    send({type:"key",code:keys[event.code],down:event.type==="keydown"});
  };
  const press = (code:number) => {
    for (const down of [true,false]) send({type:"key",code,down});
  };
  get("[data-enter]").onclick = () => press(keys.Enter);
  get("[data-back]").onclick = () => press(keys.Backspace);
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
    const active = () => dialog.open && !signal.aborted && probe === controller;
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
    if (!dialog.open || visit?.aborted) return;
    probe?.abort();
    clearTimeout(reconnect);
    state(local("正在连接…","Connecting…"));
    const url = new URL(`/api/v1/apps/${item.id}/stream`,location.origin);
    url.protocol = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = socket = new WebSocket(url);
    ws.binaryType = "arraybuffer";
    ws.onopen = () => {
      if (socket !== ws || !dialog.open) { ws.close(); return; }
      ws.send(JSON.stringify({id:item.id,csrf:api.csrfToken()}));
      if (desktop) send({type:"view",desktop});
      heartbeat = window.setInterval(() => send({type:"heartbeat"}), 5000);
    };
    ws.onmessage = async event => {
      if (!(event.data instanceof ArrayBuffer)) return;
      const serial = ++frame;
      try {
        const bitmap = await createImageBitmap(new Blob([event.data], {type:"image/jpeg"}));
        if (ws === socket && serial === frame && dialog.open) {
          context.drawImage(bitmap, 0, 0);
          if (!status.hidden) { state(""); canvas.focus(); }
          attempts = 0;
        }
        bitmap.close();
      } catch { ws.close(); }
    };
    ws.onclose = event => {
      if (ws !== socket || !dialog.open) return;
      socket = undefined;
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
  const leave = () => { probe?.abort(); dialog.close(); };
  get("[data-close]").onclick = back.onclick = leave;
  visit?.addEventListener("abort", leave, {once:true});
  const navigation = ["pagehide", "popstate", "hashchange"];
  navigation.forEach(name => window.addEventListener(name, leave));
  dialog.onclose = () => {
    probe?.abort();
    visit?.removeEventListener("abort", leave);
    navigation.forEach(name => window.removeEventListener(name, leave));
    window.removeEventListener("blur", release);
    document.removeEventListener("fullscreenchange", setFull);
    clearTimeout(reconnect);
    clearInterval(heartbeat);
    socket?.close();
    socket = undefined;
    dialog.remove();
    if (!visit?.aborted) reload();
  };
  document.body.append(dialog);
  dialog.showModal();
  connect();
}
