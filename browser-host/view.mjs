// One CDP session per live page. Closing the loopback response stops capture.
const interval = 75;
const settle = 220;
const invalid = () => Object.assign(new Error("view changed"), {code:"browser_action_invalid"});

// An unresponsive renderer must not retain the input slot or a dead stream.
async function bounded(promise, timeout = 2500) {
  let timer;
  try {
    return await Promise.race([promise, new Promise((_, reject) => {
      timer = setTimeout(() => reject(invalid()), timeout);
    })]);
  } finally {
    clearTimeout(timer);
  }
}

// Playwright clips a screenshot by temporarily changing emulation. An
// overlapping metrics override can be silently undone by Chromium. Keep
// explicit emulation changes and clipped reads ordered on the same page.
// Native windows never go through an emulation change.
const surfaces = new WeakMap();
export async function withEmulatedSurface(page, operation) {
  const previous = surfaces.get(page);
  const current = (previous || Promise.resolve()).then(operation);
  const done = current.then(() => {}, () => {});
  surfaces.set(page, done);
  try {
    return await current;
  } finally {
    if (surfaces.get(page) === done) surfaces.delete(page);
  }
}

async function capture(page, client, format) {
  const options = format === "jpeg" ? {quality:85} : {};
  if (page.viewportSize()) {
    return withEmulatedSurface(page, () => page.screenshot({type:format, ...options, scale:"device", timeout:3000}));
  }
  // No clip: read the actual compositor surface, leaving native resizes
  // and the display's device scale alone.
  return (await bounded(client.send("Page.captureScreenshot", {
    format, ...options, fromSurface:true, captureBeyondViewport:false,
  }),3000)).data;
}

export async function viewport(page) {
  const size = await bounded(page.evaluate(() => ({
    width: window.innerWidth, height: window.innerHeight, dpr: window.devicePixelRatio,
    visible: document.visibilityState === "visible",
  })));
  if (!size.visible || !Number.isInteger(size.width) || !Number.isInteger(size.height) ||
      size.width <= 0 || size.height <= 0 || size.width > 65535 || size.height > 65535) throw invalid();
  return size;
}

// Bind to the visible focused control in its original document.
// A retained handle belongs to its original execution context. Blur is
// irreversible for this binding, even if the same element is focused again.
export function forgetEditor(tab) {
  const old = tab.editor;
  tab.editor = null;
  if (old) void old.handle.evaluate(probe => probe.stop()).catch(() => {}).finally(() => old.handle.dispose().catch(() => {}));
}

// Hold the actual leaf, not document.activeElement (which can be a
// shadow host or iframe). Only an uninterrupted focus can be reused.
async function focusedControl(page) {
  let frame = page.mainFrame();
  for (let depth = 0; frame && depth < 12; depth++) {
    const handle = await frame.evaluateHandle(() => {
      const focused = () => {
        let el = document.activeElement;
        while (el?.shadowRoot?.activeElement) el = el.shadowRoot.activeElement;
        return el;
      };
      const field = focused();
      if (field instanceof HTMLIFrameElement || field instanceof HTMLFrameElement) return field;
      const plain = field instanceof HTMLTextAreaElement || (field instanceof HTMLInputElement &&
        ["text","search","email","tel","url"].includes(field.type));
      const editable = field?.isContentEditable && !field.shadowRoot && field.contains(getSelection()?.anchorNode);
      if (!plain && !(field instanceof HTMLInputElement && field.type === "password") && !editable) return null;
      const rect = field.getBoundingClientRect();
      const root = field.getRootNode(), form = field.form;
      const type = field.type;
      let blurred = false;
      const invalidate = () => { blurred = true; };
      const valid = () => {
        if (blurred || !field.isConnected || field.ownerDocument !== document || focused() !== field ||
            field.type !== type || field.form !== form || field.getRootNode() !== root ||
            field.readOnly || field.disabled || document.visibilityState !== "visible" ||
            (window !== window.top && !document.hasFocus()) ||
            (editable && (!field.isContentEditable || !field.contains(getSelection()?.anchorNode))) ||
            !field.checkVisibility({checkOpacity:true,checkVisibilityCSS:true})) return false;
        const box = field.getBoundingClientRect();
        if (box.x !== rect.x || box.y !== rect.y || box.width !== rect.width || box.height !== rect.height) return false;
        const x = box.x + box.width/2, y = box.y + box.height/2;
        let hit = document.elementFromPoint(x,y);
        while (hit?.shadowRoot) {
          const inner = hit.shadowRoot.elementFromPoint(x,y);
          if (!inner || inner === hit) break;
          hit = inner;
        }
        return hit === field || (editable && field.contains(hit));
      };
      if (!valid()) return null;
      field.addEventListener("blur",invalidate,{once:true,passive:true});
      return {field, valid, plain:plain && field.getRootNode() === document,
        stop:()=>field.removeEventListener("blur",invalidate)};
    });
    const child = handle.asElement();
    if (!child) return {handle, top:depth === 0};
    try { frame = await child.contentFrame(); } finally { await child.dispose(); }
  }
  return null;
}

export async function captureEditor(tab) {
  const page = tab.page;
  if (typeof page.mainFrame !== "function") return null;
  const current = tab.editor;
  if (current && await current.handle.evaluate(probe => probe.valid()).catch(() => false)) {
    if (tab.editor !== current) return null;
    current.continuous = current.topPlain && page.frames().length > 1;
    return current;
  }
  if (current !== tab.editor) return null;
  forgetEditor(tab);
  const epoch = tab.documentEpoch;
  const leaf = await focusedControl(page).catch(()=>null);
  if (!leaf) return null;
  const {handle, top} = leaf;
  const kind = await handle.evaluate(probe => !probe ? 0 : probe.plain ? 2 : 1).catch(()=>0);
  if (!kind || tab.editor || epoch !== tab.documentEpoch) {
    if (kind) await handle.evaluate(probe=>probe.stop()).catch(()=>{});
    await handle.dispose().catch(()=>{});
    return null;
  }
  const id = (tab.editorSerial || 0) + 1;
  tab.editorSerial = id;
  // Ordinary text keeps the existing, narrower parent-field exception.
  // Paste always needs an exact document match, even with a valid handle.
  const topPlain = kind === 2 && top;
  return tab.editor = {id, handle, first:0, topPlain, continuous:topPlain && page.frames().length > 1};
}

export async function confirmEditor(tab, editor, epoch) {
  if (!editor || tab.editor !== editor || epoch !== tab.documentEpoch) return 0;
  const valid = await editor.handle.evaluate(probe => probe.valid()).catch(() => false);
  if (!valid || tab.editor !== editor || epoch !== tab.documentEpoch) return 0;
  if (!editor.first) editor.first = epoch;
  return editor.id;
}

export async function insertBoundText(editor, text) {
  // Validate and edit synchronously. Never redirect to the page's new
  // keyboard focus on a failed check, destroyed context or failed edit.
  const ok = await editor.handle.evaluate((probe, value) =>
    probe.valid() && document.execCommand("insertText", false, value), text).catch(() => false);
  if (!ok) throw Object.assign(new Error("editor changed"), {code:"browser_document_changed"});
  return {kind:"text"};
}

export async function openView({tab, session, response, id, valid, maxBytes, bindDocument = false, bindEditor = false, bindPaste = false}) {
  const {page} = tab;
  let refreshing = false, reading = false;
  async function readImage(format) {
    reading = true;
    try { return await capture(page, client, format); }
    finally { reading = false; }
  }
  let client, timer, still, guard, closed = false, busy = false, blocked = false;
  let pending, last, lastNative, serial = 0, resizeSerial = 0, lastSent = 0, lastInput = -Infinity;
  const view = {id, input, close, refresh, bindDocument, bindEditor, bindPaste, active: () => !closed && tab.view === view, owns: () => !closed && session.window.owns(page, client)};
  tab.view = view;
  response.once("close", close);
  page.once("close", close);
  if (response.destroyed) return close();
  function close() {
    if (closed) return;
    closed = true;
    clearTimeout(timer);
    clearTimeout(still);
    clearTimeout(guard);
    page.off("close", close);
    if (!response.destroyed) response.end();
    if (client) void client.send("Page.stopScreencast").catch(() => {});
    // An already committed drag owns the input slot through mouse.up().
    // Let it finish before another view can take over this tab.
    void session.inputSlot.run(async () => {
      if (client) await bounded(client.detach()).catch(() => {});
      if (tab.view === view) tab.view = null;
    });
  }

  async function check() {
    if (closed) throw invalid();
    if (!await bounded(valid(client)) || closed || tab.view !== view) throw invalid();
  }

  async function input(action, width, height, perform) {
    const size = await viewport(page);
    await check();
    if (size.width !== width || size.height !== height ||
        action.x >= width || action.y >= height) throw invalid();
    lastInput = Date.now();
    return perform();
  }

  // Child navigation changes the meaning of the whole composite image.
  // Do not label a pending screencast callback as the new document. Take
  // one fresh compositor snapshot before accepting live callbacks again.
  function refresh() {
    if (closed) return;
    if (!bindDocument) return close();
    if (!response.headersSent) return;
    clearTimeout(still);
    lastNative = last = null;
    refreshing = true;
    pending = {serial:++serial, epoch:tab.documentEpoch, refresh:true};
    schedule();
  }

  // Replace, never append. CDP throttles itself when acknowledgements stop.
  function schedule() {
    if (closed || blocked || busy || timer || !pending) return;
    timer = setTimeout(() => {
      timer = null;
      // verify() can invalidate a pending image while this timer is armed.
      if (pending) void publish().catch(close);
    }, Math.max(0, lastSent + interval - Date.now()));
  }
  async function publish() {
    busy = true;
    const frame = pending;
    pending = null;
    try {
      const size = await viewport(page);
      const editor = bindEditor ? await captureEditor(tab) : null;
      let data = frame.data;
      // The screencast belongs to a separate CDP session. On an emulated
      // high-DPI page it can return the unscaled native window, even after
      // a full-resolution PNG. Preserve the native fast path during live
      // input. After it stops, a late callback must not downgrade the still.
      const emulatedHiDPI = frame.data && Date.now() - lastInput >= settle &&
        size.dpr > 1 && page.viewportSize() &&
        size.width * size.height * size.dpr ** 2 <= 9000000;
      if (frame.refresh || emulatedHiDPI || (frame.data && editor && !editor.first)) {
        data = await readImage("jpeg");
        if (frame.epoch !== tab.documentEpoch) return;
        if (frame.refresh) refreshing = false;
        const after = await viewport(page);
        if (after.width !== size.width || after.height !== size.height || after.dpr !== size.dpr) return;
        settleSoon();
      } else if (!data) {
        // Device pixels preserve small glyphs at high DPI. A change during
        // capture supersedes this still, even if it finishes much later.
        if (size.width * size.height * size.dpr ** 2 <= 9000000) {
          // A separate CDP session can retain the old emulated viewport or
          // omit its device scale. Use the page session for the final PNG.
          try {
            data = await readImage("png");
          } catch (error) {
            // A failed optional still must not tear down a healthy live
            // view. The periodic ownership/visibility checks remain active.
            if (error?.name !== "TimeoutError" || !last) throw error;
            return;
          }
        } else {
          data = (await bounded(client.send("Page.captureScreenshot", {format:"png", fromSurface:true}))).data;
        }
        const after = await viewport(page);
        if (serial !== frame.serial || after.width !== size.width || after.height !== size.height || after.dpr !== size.dpr) return;
      }
      const pasteTarget = await confirmEditor(tab, editor, frame.epoch);
      const editorId = editor?.continuous ? pasteTarget : 0;
      await check();
      if (editor && !pasteTarget) {
        settleSoon();
        return;
      }
      if (frame.serial < resizeSerial || frame.epoch !== tab.documentEpoch || (frame.serial !== serial && !frame.data)) return;
      if (data.length > Math.ceil(maxBytes/3)*4) {
        if (frame.data) close();
        return;
      }
      const image = Buffer.isBuffer(data) ? data : Buffer.from(data,"base64");
      if (!image.length || image.length > maxBytes) return;
      if (last?.width === size.width && last.height === size.height && last.editorId === editorId && last.pasteTarget === pasteTarget && last.image.equals(image)) return;
      last = {...size,image,editorId,pasteTarget};
      const header = Buffer.alloc(bindPaste ? 20 : bindEditor ? 16 : bindDocument ? 12 : 8);
      header.writeUInt32BE(image.length);
      header.writeUInt16BE(size.width,4);
      header.writeUInt16BE(size.height,6);
      if (bindDocument) header.writeUInt32BE(frame.epoch,8);
      if (bindEditor) header.writeUInt32BE(editorId,12);
      if (bindPaste) header.writeUInt32BE(pasteTarget,16);
      lastSent = Date.now();
      blocked = !response.write(Buffer.concat([header,image]));
    } finally {
      busy = false;
      schedule();
    }
  }
  function settleSoon() {
    clearTimeout(still);
    still = setTimeout(() => {
      if (refreshing) return;
      pending = {serial, epoch:tab.documentEpoch};
      schedule();
    }, settle);
  }
  let dimensions;
  async function verify() {
    await check();
    const size = await viewport(page);
    // Some renderers stop signaling on a resize until the next interaction.
    if (!closed && !refreshing && dimensions && (dimensions.width !== size.width || dimensions.height !== size.height ||
        dimensions.dpr !== size.dpr)) {
      lastNative = null;
      resizeSerial = ++serial;
      pending = null;
      settleSoon();
    }
    dimensions = size;
    if (!closed) guard = setTimeout(() => void verify().catch(close),1000);
  }
  try {
    client = await page.context().newCDPSession(page);
    if (closed) return await client.detach();
    await verify();
    if (closed || response.destroyed) return close();
    response.writeHead(200, {"Content-Type":"application/octet-stream","Cache-Control":"no-store",
      "X-AHA2-View-Format":bindPaste ? "paste32" : bindEditor ? "editor32" : bindDocument ? "epoch32" : "image"});
    response.flushHeaders();
    response.on("drain", () => { blocked = false; schedule(); });
    client.on("Page.screencastFrame", ({data,sessionId}) => {
      if (closed) return;
      // captureScreenshot itself can trigger another compositor frame.
      // Do not invalidate the PNG or arm another capture on that echo.
      if (!refreshing && !(reading && page.viewportSize?.()) && data !== lastNative) {
        lastNative = data;
        pending = {data,serial:++serial,epoch:tab.documentEpoch};
        schedule();
        settleSoon();
      }
      setTimeout(() => {
        if (!closed) void client.send("Page.screencastFrameAck",{sessionId}).catch(close);
      },interval);
    });
    await client.send("Page.startScreencast",{format:"jpeg",quality:85,maxWidth:2560,maxHeight:1600});
    if (!closed) settleSoon();
  } catch {
    close();
  }
}
