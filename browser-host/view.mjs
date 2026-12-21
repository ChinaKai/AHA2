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

export async function viewport(page) {
  const size = await bounded(page.evaluate(() => ({
    width: window.innerWidth, height: window.innerHeight, dpr: window.devicePixelRatio,
    visible: document.visibilityState === "visible",
  })));
  if (!size.visible || !Number.isInteger(size.width) || !Number.isInteger(size.height) ||
      size.width <= 0 || size.height <= 0 || size.width > 65535 || size.height > 65535) throw invalid();
  return size;
}

export async function openView({tab, session, response, id, valid, maxBytes, bindDocument = false}) {
  const {page} = tab;
  let refreshing = false;
  let client, timer, still, guard, closed = false, busy = false, blocked = false;
  let pending, last, lastNative, serial = 0, lastSent = 0;
  const view = {id, input, close, refresh, bindDocument, active: () => !closed && tab.view === view, owns: () => !closed && session.window.owns(page, client)};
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
      if (frame.refresh) {
        data = (await bounded(client.send("Page.captureScreenshot", {
          format:"jpeg", quality:85, fromSurface:true,
        }))).data;
        if (frame.epoch !== tab.documentEpoch) return;
        refreshing = false;
        settleSoon();
      } else if (!data) {
        // Device pixels preserve small glyphs at high DPI. A change during
        // capture supersedes this still, even if it finishes much later.
        if (size.width * size.height * size.dpr ** 2 <= 9000000) {
          // A separate CDP session can retain the old emulated viewport or
          // omit its device scale. Use the page session for the final PNG.
          try {
            data = await page.screenshot({type:"png", scale:"device", timeout:3000});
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
        if (serial !== frame.serial || after.width !== size.width || after.height !== size.height) return;
      }
      await check();
      if (frame.epoch !== tab.documentEpoch || (frame.serial !== serial && !frame.data)) return;
      if (data.length > Math.ceil(maxBytes/3)*4) {
        if (frame.data) close();
        return;
      }
      const image = Buffer.isBuffer(data) ? data : Buffer.from(data,"base64");
      if (!image.length || image.length > maxBytes) return;
      if (last?.width === size.width && last.height === size.height && last.image.equals(image)) return;
      last = {...size,image};
      const header = Buffer.alloc(bindDocument ? 12 : 8);
      header.writeUInt32BE(image.length);
      header.writeUInt16BE(size.width,4);
      header.writeUInt16BE(size.height,6);
      if (bindDocument) header.writeUInt32BE(frame.epoch,8);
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
    response.writeHead(200, {"Content-Type":"application/octet-stream","Cache-Control":"no-store",
      "X-AHA2-View-Format":bindDocument ? "epoch32" : "image"});
    response.flushHeaders();
    response.on("drain", () => { blocked = false; schedule(); });
    client.on("Page.screencastFrame", ({data,sessionId}) => {
      if (closed) return;
      // captureScreenshot itself can trigger another compositor frame.
      // Do not invalidate the PNG or arm another capture on that echo.
      if (!refreshing && data !== lastNative) {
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
