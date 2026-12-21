// One CDP session per live page. The lifetime of the loopback response owns
// both the screencast and any pressed mouse button. No profile-wide target.
const interval = 75;
const settle = 220;
const invalid = () => Object.assign(new Error("view changed"), {code:"browser_action_invalid"});

async function viewport(page) {
  const size = await page.evaluate(() => ({
    width: window.innerWidth, height: window.innerHeight,
    visible: document.visibilityState === "visible",
  }));
  if (!size.visible || !Number.isInteger(size.width) || !Number.isInteger(size.height) ||
      size.width <= 0 || size.height <= 0 || size.width > 65535 || size.height > 65535) throw invalid();
  return size;
}

export async function openView({tab, session, response, id, valid, maxBytes}) {
  const {page} = tab;
  let client, timer, still, guard, closed = false, busy = false, blocked = false;
  let pending, last, serial = 0, lastSent = 0, pressed = 0;
  const view = {id, input, close};
  tab.view = view;
  response.once("close", close);
  page.once("close", close);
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
    void session.inputSlot.run(async () => {
      if (pressed && !page.isClosed() && (!session.window || await session.window.owns(page))) {
        await client.send("Input.dispatchMouseEvent", {type:"mouseReleased", button:"left",
          x:-1, y:-1, buttons:0, clickCount:0}).catch(()=>{});
      }
    }).catch(()=>{}).finally(async () => {
      if (client) await client.detach().catch(()=>{});
      if (tab.view === view) tab.view = null;
    });
  }

  async function check() {
    if (closed || !await valid() || closed || tab.view !== view) throw invalid();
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
    await client.send("Input.dispatchMouseEvent", {
      type:down ? "mousePressed" : kind === "up" ? "mouseReleased" : "mouseMoved",
      button:"left", x, y, buttons:kind === "up" ? 0 : 1, clickCount:kind === "move" ? 0 : pressed,
    });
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
        const result = await client.send("Page.captureScreenshot", {format:"png", fromSurface:true});
        data = result.data;
        const after = await viewport(page);
        if (serial !== frame.serial || after.width !== size.width || after.height !== size.height) return;
      }
      await check();
      if (frame.serial !== serial && !frame.data) return;
      if (data.length > Math.ceil(maxBytes/3)*4) {
        if (frame.data) close();
        return;
      }
      const image = Buffer.from(data,"base64");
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
  async function verify() {
    await check();
    await viewport(page);
    if (!closed) guard = setTimeout(() => void verify().catch(close),1000);
  }
  try {
    client = await page.context().newCDPSession(page);
    if (closed) return await client.detach();
    await verify();
    response.writeHead(200, {"Content-Type":"application/octet-stream","Cache-Control":"no-store"});
    response.flushHeaders();
    response.on("drain", () => { blocked = false; schedule(); });
    client.on("Page.screencastFrame", ({data,sessionId}) => {
      if (closed) return;
      pending = {data,serial:++serial};
      schedule();
      settleSoon();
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
