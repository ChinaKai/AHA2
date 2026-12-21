// One CDP session per live page. The lifetime of the loopback response owns
// both the screencast and any pressed mouse button. No profile-wide target.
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

export async function viewport(page) {
  const size = await bounded(page.evaluate(() => ({
    width: window.innerWidth, height: window.innerHeight, dpr: window.devicePixelRatio,
    visible: document.visibilityState === "visible",
  })));
  if (!size.visible || !Number.isInteger(size.width) || !Number.isInteger(size.height) ||
      size.width <= 0 || size.height <= 0 || size.width > 65535 || size.height > 65535) throw invalid();
  return size;
}

// Chromium infers click from mousePressed even if a later mouseReleased
// carries clickCount: 0. Report an unpressed pointer instead. A no-button
// move clears native capture and :active without creating click/auxclick.
// Visit the last position first so an iframe sees the reset even if it
// never received a move between down and disconnect.
async function cancelPress(page, client, point) {
  // Keep only handles to the element actually capturing Chromium's mouse
  // pointer (id 1). No click listeners, page patches or future event filters.
  const captures = await Promise.all(page.frames().map(async frame => {
    const lookup = frame.evaluateHandle(() => {
      const find = root => {
        for (const element of root.querySelectorAll("*")) {
          if (element.hasPointerCapture(1)) return element;
          if (element.shadowRoot) {
            const nested = find(element.shadowRoot);
            if (nested) return nested;
          }
        }
        return null;
      };
      return find(document);
    });
    try {
      return await bounded(lookup, 300);
    } catch {
      void lookup.then(handle => handle.dispose()).catch(() => {});
      return null;
    }
  }));
  try {
    for (const {x, y} of [point, {x:-1, y:-1}]) {
      await bounded(client.send("Input.dispatchMouseEvent", {
        type: "mouseMoved", button: "none", buttons: 0, x, y,
      }), 500);
    }
    // Native loss of capture does not notify controls which clear their
    // own drag state on pointerup/mouseup. Notify just the former captor.
    await Promise.allSettled(captures.filter(handle => handle?.asElement()).map(handle =>
      bounded(handle.evaluate(element => {
        if (!element.isConnected) return;
        const init = {button:0, buttons:0, clientX:-1, clientY:-1, bubbles:true, composed:true};
        element.dispatchEvent(new PointerEvent("pointerup", {
          ...init, pointerId:1, pointerType:"mouse", isPrimary:true,
        }));
        element.dispatchEvent(new MouseEvent("mouseup", init));
      }), 300)));
  } finally {
    await Promise.allSettled(captures.filter(Boolean).map(handle => handle.dispose()));
  }
}

export async function openView({tab, session, response, id, valid, maxBytes}) {
  const {page} = tab;
  let client, timer, still, guard, closed = false, busy = false, blocked = false;
  let lastPoint;
  let pending, last, lastNative, serial = 0, lastSent = 0, pressed = 0;
  const view = {id, input, close, owns: () => !closed && session.window.owns(page, client)};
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
    // Order cancellation before the next viewer's first press. Release
    // outside the page so losing the socket cannot complete a pending click.
    if (client) void client.send("Page.stopScreencast").catch(() => {});
    void session.inputSlot.run(async () => {
      if (pressed && !page.isClosed() && (!session.window || await session.window.owns(page))) {
        await cancelPress(page, client, lastPoint);
      }
    }).catch(()=>{}).finally(async () => {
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
    const kind = action.kind;
    if (!["down","down2","move","up"].includes(kind)) return perform();
    const down = kind === "down" || kind === "down2";
    if ((down && pressed) || (!down && !pressed)) throw invalid();
    if (down) pressed = kind === "down2" ? 2 : 1;
    const {x,y} = action;
    lastPoint = {x,y};
    await bounded(client.send("Input.dispatchMouseEvent", {
      type:down ? "mousePressed" : kind === "up" ? "mouseReleased" : "mouseMoved",
      button:"left", x, y, buttons:kind === "up" ? 0 : 1, clickCount:kind === "move" ? 0 : pressed,
    }));
    if (kind === "up") pressed = 0;
    return {kind,x,y};
  }

  // Replace, never append. CDP throttles itself when acknowledgements stop.
  function schedule() {
    if (closed || blocked || busy || timer || !pending) return;
    timer = setTimeout(() => {
      timer = null;
      void publish().catch(close);
    }, Math.max(0, lastSent + interval - Date.now()));
  }
  async function publish() {
    busy = true;
    const frame = pending;
    pending = null;
    try {
      const size = await viewport(page);
      let data = frame.data;
      if (!data) {
        // Device pixels preserve small glyphs at high DPI. A change during
        // capture supersedes this still, even if it finishes much later.
        if (size.width * size.height * size.dpr ** 2 <= 9000000) {
          // A separate CDP session can retain the old emulated viewport or
          // omit its device scale. Use the page session for the final PNG.
          data = await page.screenshot({type:"png", scale:"device", timeout:3000});
        } else {
          data = (await bounded(client.send("Page.captureScreenshot", {format:"png", fromSurface:true}))).data;
        }
        const after = await viewport(page);
        if (serial !== frame.serial || after.width !== size.width || after.height !== size.height) return;
      }
      await check();
      if (frame.serial !== serial && !frame.data) return;
      if (data.length > Math.ceil(maxBytes/3)*4) {
        if (frame.data) close();
        return;
      }
      const image = Buffer.isBuffer(data) ? data : Buffer.from(data,"base64");
      if (!image.length || image.length > maxBytes) return;
      if (last?.width === size.width && last.height === size.height && last.image.equals(image)) return;
      last = {...size,image};
      const header = Buffer.alloc(8);
      header.writeUInt32BE(image.length);
      header.writeUInt16BE(size.width,4);
      header.writeUInt16BE(size.height,6);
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
      pending = {serial};
      schedule();
    }, settle);
  }
  let dimensions;
  async function verify() {
    await check();
    const size = await viewport(page);
    // Some renderers stop signaling on a resize until the next interaction.
    if (!closed && dimensions && (dimensions.width !== size.width || dimensions.height !== size.height ||
        dimensions.dpr !== size.dpr)) {
      lastNative = null;
      serial++;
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
    response.writeHead(200, {"Content-Type":"application/octet-stream","Cache-Control":"no-store"});
    response.flushHeaders();
    response.on("drain", () => { blocked = false; schedule(); });
    client.on("Page.screencastFrame", ({data,sessionId}) => {
      if (closed) return;
      // captureScreenshot itself can trigger another compositor frame.
      // Do not invalidate the PNG or arm another capture on that echo.
      if (data !== lastNative) {
        lastNative = data;
        pending = {data,serial:++serial};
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
