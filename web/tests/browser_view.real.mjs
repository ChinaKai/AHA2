// Driven by TestBrowserViewReal. No external origins, profiles or services.
import assert from "node:assert/strict";
import {withEmulatedSurface} from "../../browser-host/view.mjs";
import {randomUUID} from "node:crypto";
import {createServer} from "node:http";
import {pathToFileURL} from "node:url";
const legacy = process.env.AHA2_VIEW_LEGACY_HOST;
const {createHostServer} = await import(legacy ? pathToFileURL(legacy) : "../../browser-host/server.mjs");

const {chromium} = await import(pathToFileURL(process.env.AHA2_PLAYWRIGHT_MODULE));
const executablePath = process.env.AHA2_CHROMIUM_EXECUTABLE;
const nativeResize = ["resize-native","resize-native-overlap"].includes(process.env.AHA2_VIEW_CHECKS);
const overlap = ["resize-overlap","resize-native-overlap"].includes(process.env.AHA2_VIEW_CHECKS);
const highDPI = process.env.AHA2_VIEW_DPR === "2";
const headed = process.env.AHA2_CHROMIUM_HEADED === "1";
const args = ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
  "--proxy-server=http://127.0.0.1:1", "--proxy-bypass-list=127.0.0.1"];
const secret = randomUUID();
const host = createHostServer({
  root: process.argv[2], token: secret, hostID: "local",
  chromium: {launchPersistentContext: (dir, opts) => chromium.launchPersistentContext(dir, {
    ...opts, args: [...opts.args, ...args, ...(headed && process.platform === "linux" &&
      process.env.AHA2_CHROMIUM_OZONE === "1" ? ["--ozone-platform=headless", "--window-size=1280,900", ...(nativeResize && highDPI ? ["--force-device-scale-factor=2"] : [])] : [])],
    ...(highDPI && !nativeResize ? {viewport:{width:1280,height:800}, deviceScaleFactor:2} : {}),
  })},
  browserExecutable: kind => kind === "edge" ? executablePath : "",
  displayAvailable: () => headed,
});
const target = createServer((req, res) => {
  res.writeHead(200, {"Content-Type":"text/html;charset=utf-8"});
  if (req.url === "/?paste-destination") {
    res.end(`<!doctype html><title>B</title><body style="background:lime"><input id="b" autofocus>
      <script>b.focus();window.lastEdit=Date.now();b.oninput=()=>window.lastEdit=Date.now()</script></body>`);
    return;
  }
  res.end(`<!doctype html><title>View test</title>
    <style>body{font:15px/24px sans-serif}#flag{position:fixed;inset:0 0 auto;height:96px;background:red}</style>
    <div id="flag"></div><main></main>
    <script>
    document.querySelector("main").innerHTML=Array.from({length:1500},(_,i)=>i+" Sample 012345 | Small text and numbers | 浏览器 共享窗口<br>").join("");
    let clicks=0;
    document.onclick=()=>flag.style.background=++clicks%2?"lime":"red";
    onscroll=()=>flag.style.background="rgb("+(Math.round(scrollY/48)*31%255)+",0,255)";
    </script>`);
});
async function listen(server) {
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  return "http://127.0.0.1:" + server.address().port;
}
const sleep = ms => new Promise(resolve => setTimeout(resolve,ms));
let owner, lastWire, lastPNG;
try {
  console.log(JSON.stringify({host:await listen(host.server), target:await listen(target), secret}));
  let input = "";
  for await (const chunk of process.stdin) input += chunk;
  if (input) await run(JSON.parse(input));
} finally {
  await owner?.close();
  await host.shutdown();
  host.server.close();
  target.close();
}

async function run({url,cookies,csrf,task,profile,grant}) {
  const session = host.state.get(profile);
  assert.equal(session.displayMode, headed ? "headed":"headless");
  const scope = process.env.AHA2_VIEW_WINDOW === "1" ? session.windows.get(session.id+"#"+grant) : session;
  const tab = [...scope.tabs.values()].find(t=>t.page.url().includes("127.0.0.1"));
  const remote = tab.page;
  // The native path takes unclipped CDP captures. Keep fault injection
  // scoped to this page and include both paths in the same checks.
  if (["late-frame","late-frame-http","still-timeout","resize-native-overlap"].includes(process.env.AHA2_VIEW_CHECKS) && !remote.viewportSize()) {
    const context = remote.context();
    const session = context.newCDPSession.bind(context);
    context.newCDPSession = async target => {
      const client = await session(target);
      if (target !== remote) return client;
      const send = client.send.bind(client);
      client.send = async (method, args) => {
        if (method !== "Page.captureScreenshot" || !remote.captureHook) return send(method,args);
        return remote.captureHook(args.format, () => send(method,args));
      };
      return client;
    };
  }
  if (highDPI) assert.equal(await remote.evaluate(() => devicePixelRatio), 2);
  console.log(session.displayMode, await remote.evaluate(()=>[innerWidth,innerHeight,devicePixelRatio]));
  owner = await chromium.launch({executablePath, args:[...args,"--headless=new"], ignoreDefaultArgs:["--headless"]});
  const context = await owner.newContext({viewport:{width:1280,height:900},deviceScaleFactor:highDPI?2:1});
  await context.addCookies(cookies.map(c=>({url,name:c.Name,value:c.Value})));
  const page = await context.newPage();
  let bytes = 0, sockets = 0, stills = 0;
  page.on("websocket", socket => {
    sockets++;
    socket.on("framereceived", ({payload}) => {
      if (typeof payload === "string") return;
      bytes += payload.length;
      lastWire = {editor:payload.readUInt32BE(12), pasteTarget:payload.readUInt32BE(16), png:payload[20] === 137, socket:sockets, seq:payload.readUInt32BE(0), width:payload.readUInt16BE(4),
        height:payload.readUInt16BE(6), epoch:payload.readUInt32BE(8), at:Date.now()};
      if (lastWire.png) {
        stills++;
        lastPNG = {width:payload.readUInt32BE(36),height:payload.readUInt32BE(40),at:Date.now()};
      }
    });
  });
  page.on("response", async r=>{
    if(r.url().endsWith("/frame") && r.ok()) bytes+=(await r.body().catch(()=>[])).length;
  });
  await page.goto(url+"/styles.css");
  await page.setContent(`<link rel="stylesheet" href="/styles.css">
    <aside id="desktop-tool" style="display:flex;flex-direction:column;height:860px;width:100%">
    <div id="selector"></div><div id="panel" class="desktop-browser-main"></div></aside>`);
  await page.evaluate(async ({csrf})=>{
    await import("/browser_task_panel.js");
    const apiURL = performance.getEntriesByType("resource").find(entry=>entry.name.includes("/api.js?")).name;
    window.client = (await import(apiURL)).api;
    client.setCSRF(csrf);
  },{csrf});
  const checks = process.env.AHA2_VIEW_CHECKS || "";
  await page.evaluate(installWheelMeter);
  if (/^(layer-|cells|multiline|paste|number|same-pixels|queued-|delayed-paste|occlusion|shadow-)/.test(checks) && !checks.startsWith("queued-key")) await page.evaluate(installTargetMeter);
  if (checks.endsWith("-http") || checks === "http-overflow") {
    await page.evaluate(() => { window.savedSocket = WebSocket; window.WebSocket = undefined; });
  }
  const cold = ["resume-first", "resume-paused", "resume-paused-http"].includes(process.env.AHA2_VIEW_CHECKS);
  if (cold) await page.evaluate(() => {
    // Stop A before the panel can publish its very first image.
    const decode = Image.prototype.decode;
    const gate = new Promise(resolve => window.releaseFirst = resolve);
    Image.prototype.decode = async function() {
      await decode.call(this);
      window.firstPending = true;
      await gate;
    };
    window.restoreDecode = () => { Image.prototype.decode = decode; releaseFirst(); };
  });
  await page.evaluate(async task => {
    const {mountBrowserTaskPanel} = await import("/browser_task_panel.js");
    window.notices = [];
    window.panelHandle=mountBrowserTaskPanel({container:panel,selector,taskID:task,notify:(_,msg)=>notices.push(msg),onChange:()=>{}});
    const canvas = document.createElement("canvas");
    const ctx = canvas.getContext("2d",{willReadFrequently:true});
    window.stats={frames:0,latencies:[],last:""};
    document.addEventListener("pointerdown",e=>{
      if(e.target.closest("#desktop-browser-stage")) stats.start=performance.now();
    },true);
    function sample(){
      requestAnimationFrame(sample);
      const image=document.querySelector("#desktop-browser-frame");
      if(!image?.complete||!image.naturalWidth||image.hidden||stats.src===image.src)return;
      stats.src=image.src;
      ctx.drawImage(image,0,0,128,80);
      const [r,g,b]=ctx.getImageData(4,4,1,1).data;
      const color=b>150?"scroll"+Math.round(r/10):r>g?"red":"green";
      if(color===stats.last)return;
      stats.last=color;
      stats.frames++;
      if(stats.start){
        stats.latencies.push(Math.round(performance.now()-stats.start));
        stats.start=0;
      }
    }
    sample();
  },task);
  if (cold) {
    await page.waitForFunction(()=>window.firstPending,null,{timeout:5000});
    return checkResume(page,remote,scope,grant,tab,true);
  }
  await page.waitForFunction(()=>stats.last==="red");
  await page.locator("#desktop-browser-control-toggle").click();
  const box=await page.locator("#desktop-browser-frame").boundingBox();
  const x=box.x+box.width/2, y=box.y+box.height/2;
  if (checks.startsWith("layer-")) return checkLayers(page,remote,scope,checks.replace(/-http$/,""));
  if (["same-pixels","same-pixels-queued"].includes(checks.replace(/-http$/,""))) return checkSamePixels(page,remote,scope,checks.includes("queued"));
  if (["number","number-http"].includes(process.env.AHA2_VIEW_CHECKS)) return checkNumber(page,remote);
  if (["number-queued","number-queued-http"].includes(checks)) return checkQueuedPaste(page,remote,scope,checks);
  if (["late-frame","late-frame-http"].includes(checks)) return checkLateFrame(page,remote,tab);
  if (process.env.AHA2_VIEW_CHECKS === "still-timeout") return checkStillTimeout(page,remote,tab);
  if (["queued-key","queued-key-http"].includes(process.env.AHA2_VIEW_CHECKS)) return checkQueuedKey(page,remote,scope);
  if (["stale-key","stale-key-http","iframe","iframe-http"].includes(process.env.AHA2_VIEW_CHECKS)) return checkUnseen(page,remote,tab,x,y,process.env.AHA2_VIEW_CHECKS);
  if (["paste-targets","paste-targets-http"].includes(checks)) return checkPasteTargets(page,remote,scope,grant);
  if (["occlusion-parts","occlusion-sandbox"].includes(checks.replace(/-http$/,"")))
    return checkChildPaste(page,remote,checks);
  if (["occlusion","occlusion-nested","occlusion-transparent","occlusion-queued","occlusion-middle"].includes(checks.replace(/-http$/,"")))
    return checkOcclusion(page,remote,scope,checks);
  if (["queued-paste","delayed-paste","queued-short","queued-roundtrip","queued-clone","queued-bound","queued-child","queued-next"].includes(checks.replace(/-http$/,"")))
    return checkQueuedPaste(page,remote,scope,checks);
  if (["shadow-paste","shadow-nested"].includes(checks.replace(/-http$/,"")))
    return checkShadowPaste(page,remote,checks.includes("nested"));
  if (["paste-unknown","paste-unknown-http"].includes(checks)) return checkUnknownPaste(page,remote);
  if (["shadow-focus","shadow-focus-http"].includes(checks)) return checkShadowFocus(page,remote);
  if (["paste-focus","paste-focus-http"].includes(checks)) return checkPasteFocus(page,remote);
  if (["cells-covered","cells-covered-http"].includes(checks)) return checkCoveredCell(page,remote);
  if (["cells","cells-http","cells-early","cells-early-http"].includes(checks)) return checkCells(page,remote,checks.includes("early"));
  if (["parent-click","parent-click-http"].includes(checks)) return checkParentClicks(page,remote,x,y);
  if (["parent","parent-http","refocus","refocus-http","replace","replace-http"].includes(checks))
    return checkParent(page,remote,checks.split("-")[0]);
  if (["churn","churn-http"].includes(process.env.AHA2_VIEW_CHECKS)) return checkChurn(page,remote);
  if (["multiline","multiline-http"].includes(process.env.AHA2_VIEW_CHECKS)) return checkMultiline(page,remote,tab);
  if (["paste","paste-http","paste-long","paste-long-http"].includes(process.env.AHA2_VIEW_CHECKS)) return checkPaste(page,remote);
  if (process.env.AHA2_VIEW_CHECKS === "restore-http") return checkRestore(page,remote,grant,x,y);
  if (process.env.AHA2_VIEW_CHECKS === "resume-switch") return checkResume(page,remote,scope,grant,tab);
  if (["document","document-http"].includes(process.env.AHA2_VIEW_CHECKS)) return checkDocument(page,remote,x,y);
  if (process.env.AHA2_VIEW_CHECKS === "resize-http") return checkResizeGesture(page,remote,x,y);
  if (process.env.AHA2_VIEW_CHECKS === "host-switch") return checkHostSwitch(page,remote,scope,grant,tab,x,y);
  const readWheel = await trackWheelDelivery(page, remote);
  if (process.env.AHA2_VIEW_CHECKS === "wheel") return checkWheelBackpressure(page,remote,scope,tab,grant,readWheel,x,y);
  if (process.env.AHA2_VIEW_CHECKS === "regions") return checkRegions(page,remote,x,y);
  if (process.env.AHA2_VIEW_CHECKS === "drag") return checkDragCancel(page,remote,tab,x,y,false);
  if (process.env.AHA2_VIEW_CHECKS === "drag-disconnect") return checkDragCancel(page,remote,tab,x,y,true);
  if (process.env.AHA2_VIEW_CHECKS === "drag-targets") return checkDragTargets(page,remote,scope,grant,tab,x,y);
  if (process.env.AHA2_VIEW_CHECKS === "http-overflow") return checkHTTPOverflow(page,remote,scope,grant,tab,x,y);
  if (legacy) return checkLegacy(page, remote, x, y);
  if (process.env.AHA2_VIEW_CHECKS === "cancel") return checkCancel(page, remote, tab, x, y);
  if (["handoff", "handoff-late"].includes(process.env.AHA2_VIEW_CHECKS)) {
    const delayC = process.env.AHA2_VIEW_CHECKS === "handoff-late";
    try {
      await checkHandoff(page, remote, tab, delayC);
    } finally {
      // Keep evidence even if a barrier or an assertion failed.
      const trace = await page.evaluate(() => window.delivery);
      const actual = await remote.evaluate(() => ({value:window.field?.value, executed:window.executed}));
      console.log("synthetic handoff", JSON.stringify({delayC, ...trace, ...actual}));
    }
    return;
  }
  if (nativeResize || overlap || process.env.AHA2_VIEW_CHECKS === "only") {
    await sleep(500);
    return checkInputs(page, remote, tab, grant, x, y);
  }
  for(let i=1;i<=20;i++){
    await page.mouse.click(x,y);
    await page.waitForFunction(n=>stats.latencies.length===n,i,{timeout:4000});
    await sleep(400);
  }
  const latencies=await page.evaluate(()=>stats.latencies.sort((a,b)=>a-b));
  console.log("click ms",JSON.stringify(latencies),"p50",latencies[9],"p95",latencies[18],"sockets",sockets);
  await sleep(1500);
  const cpuMillis = start => {
    const {user, system} = process.cpuUsage(start);
    return Math.round((user + system) / 1000);
  };
  const idleCPU = process.cpuUsage();
  const idle=bytes;
  await sleep(4000);
  console.log("idle bytes/4s", bytes-idle, "node cpu ms", cpuMillis(idleCPU));
  const settledPNGs = stills;
  const frames=await page.evaluate(()=>stats.frames);
  const activeCPU = process.cpuUsage();
  const active=bytes, start=performance.now();
  for(let i=0;i<100;i++){
    await page.mouse.wheel(0,48);
    await sleep(Math.max(0,start+(i+1)*50-performance.now()));
  }
  const stopped=Date.now();
  const elapsed=(performance.now()-start)/1000;
  console.log("active bytes",bytes-active,"node cpu ms",cpuMillis(activeCPU),"seconds",elapsed.toFixed(2),"fps",((await page.evaluate(()=>stats.frames)-frames)/elapsed).toFixed(1));
  const failures = [];
  const verify = async (name, check) => {
    try {
      await check();
      console.log(name, "PASS");
    } catch (err) {
      console.log(name, "FAIL");
      failures.push(err);
    }
  };
  await verify("scroll", () => observeScroll(readWheel, stopped, 4800));
  if (process.env.AHA2_VIEW_CHECKS === "1") {
    await verify("socket", () => assert.equal(sockets,1));
    await verify("PNG", () => {
      console.log("lossless stills before scrolling", settledPNGs);
      assert.ok(settledPNGs > 0);
    });
    await verify("input", () => checkInputs(page, remote, tab, grant, x, y));
  }
  if (failures.length) throw new AggregateError(failures, "browser view checks failed");
  await page.close();
  if (process.env.AHA2_CAPTURE_PROBE==="1") await compareCapture(remote);
}

// Compare first changed frame at the host, independently of the owner socket.
async function compareCapture(page) {
  const cdp = await page.context().newCDPSession(page);
  for (const method of ["screencast","screenshot"]) {
    const samples=[];
    let flush;
    const onFrame=({sessionId})=>{
      void cdp.send("Page.screencastFrameAck",{sessionId}).catch(()=>{});
      flush?.();
    };
    if(method==="screencast"){
      cdp.on("Page.screencastFrame",onFrame);
      await cdp.send("Page.startScreencast",{format:"jpeg",quality:85});
      await sleep(300);
    }
    for(let i=0;i<20;i++){
      const frame=new Promise(resolve=>{flush=resolve});
      const start=performance.now();
      await page.evaluate(i=>flag.style.background=i%2?"lime":"red",i);
      if(method==="screencast") await Promise.race([frame,sleep(1000)]);
      else await page.screenshot({type:"jpeg",quality:85,scale:"device"});
      samples.push(Math.round(performance.now()-start));
      await sleep(100);
    }
    if(method==="screencast"){
      cdp.off("Page.screencastFrame",onFrame);
      await cdp.send("Page.stopScreencast");
    }
    samples.sort((a,b)=>a-b);
    console.log(method,"ms n=20",samples[9],samples[18]);
  }
  await cdp.detach();
}

async function checkInputs(page, remote, tab, grant, x, y) {
  const until = async condition => {
    for (let i=0; i<160; i++) {
      if (await condition()) return;
      await sleep(50);
    }
    throw new Error("timeout: "+condition);
  };
  await remote.evaluate(()=>{
    window.events=[];
    for(const kind of ["mousedown","mousemove","mouseup","click","dblclick"]) {
      addEventListener(kind,e=>events.push([kind,e.detail,e.clientX,e.clientY,e.buttons]));
    }
  });
  await page.mouse.dblclick(x,y);
  await remote.waitForFunction(()=>events.some(e=>e[0]==="dblclick"),null,{timeout:3000});
  assert.deepEqual(await remote.evaluate(()=>events.filter(e=>e[0]==="click").map(e=>e[1])),[1,2]);
  // A native text drag emits dragend instead of mouseup. Start the
  // pointer trace without a selection from the preceding double click.
  await remote.evaluate(()=>window.getSelection().removeAllRanges());
  await page.mouse.down();
  await page.mouse.move(x+40,y+20,{steps:6});
  await page.mouse.up();
  await remote.waitForFunction(()=>events.filter(e=>e[0]==="mouseup").length===3,null,{timeout:3000}).catch(async err=>{
    console.log("gesture events",JSON.stringify(await remote.evaluate(()=>events)));
    throw err;
  });
  assert.ok(await remote.evaluate(()=>events.some(e=>e[0]==="mousemove" && e[4]===1)));
  await remote.evaluate(()=>{
    const input=document.createElement("input");
    input.id="ime";
    input.style="position:fixed;left:0;bottom:0";
    document.body.append(input);
    input.focus();
  });
  await page.keyboard.press("a");
  await page.evaluate(()=>{
    const sink=document.querySelector("#desktop-browser-input");
    sink.dispatchEvent(new CompositionEvent("compositionstart"));
    sink.dispatchEvent(new CompositionEvent("compositionend",{data:"中文"}));
    sink.dispatchEvent(new InputEvent("input",{data:"中文"}));
  });
  await page.keyboard.press("End");
  await page.keyboard.press("b");
  await remote.waitForFunction(()=>ime.value==="a中文b",null,{timeout:3000});
  console.log("double click, drag, keyboard, composition passed");
  await remote.evaluate(()=>ime.blur());
  await sleep(600);
  assert.ok(tab.view, "stream lost before resize");
  const dimensions = async stage => {
    const viewport = await remote.evaluate(()=>[innerWidth,innerHeight,devicePixelRatio]);
    const image = await page.evaluate(()=>{
      const img = document.querySelector("#desktop-browser-frame");
      return [img?.naturalWidth,img?.naturalHeight,img?.hidden,stats.last];
    });
    console.log(stage,JSON.stringify({viewport,image,view:!!tab.view,lastWire,now:Date.now()}));
  };
  if (overlap) {
    const original = remote.screenshot.bind(remote);
    let signal;
    const started = new Promise(resolve=>signal=resolve);
    remote.captureHook = (format,read)=>{
      const out=read();
      if (format === "png") signal();
      return out;
    };
    remote.screenshot = options=>{
      const out = original(options);
      if (options.type === "png") signal();
      return out;
    };
    await remote.evaluate(()=>document.body.style.background="cyan");
    await Promise.race([started, sleep(3000).then(()=>{throw new Error("missing overlapping PNG")})]);
    await sleep(15);
  }
  const requestedAt = Date.now();
  if (nativeResize) {
    assert.ok(headed && !remote.viewportSize(),"requires a native headed window");
    const client = await remote.context().newCDPSession(remote);
    try {
      const {windowId,bounds}=await client.send("Browser.getWindowForTarget");
      const [w,h]=await remote.evaluate(()=>[innerWidth,innerHeight]);
      await client.send("Browser.setWindowBounds",{windowId,bounds:{
        width:970+bounds.width-w, height:610+bounds.height-h,
      }});
    } finally { await client.detach(); }
  } else {
    await withEmulatedSurface(remote,()=>remote.setViewportSize({width:970,height:610}));
  }
  console.log("resize", await remote.evaluate(()=>[innerWidth,innerHeight,devicePixelRatio]));
  await page.waitForFunction(expected => document.querySelector("#desktop-browser-frame")?.naturalWidth === expected,
    highDPI ? 1940 : 970, {timeout:Math.max(1,5000-(Date.now()-requestedAt))}).catch(async err => {
      await dimensions("resize mismatch");
      throw err;
    });
  await sleep(450);
  const attached = Boolean(tab.view);
  await dimensions("resize +450ms");
  assert.ok(attached, "stream lost on resize");
  assert.deepEqual(await remote.evaluate(()=>[innerWidth,innerHeight]),[970,610]);
  assert.deepEqual(await page.evaluate(()=>{
    const img=document.querySelector("#desktop-browser-frame");
    return [img.naturalWidth,img.naturalHeight];
  }),highDPI ? [1940,1220] : [970,610]);
  await page.evaluate(()=>document.querySelector("#desktop-tool").style.zoom="0.85");
  const rect=await page.locator("#desktop-browser-frame").boundingBox();
  x=rect.x+rect.width/2;
  y=rect.y+rect.height/2;
  await remote.evaluate(()=>events.length=0);
  const touch=await page.context().newCDPSession(page);
  await touch.send("Emulation.setTouchEmulationEnabled",{enabled:true});
  await touch.send("Input.dispatchTouchEvent",{type:"touchStart",touchPoints:[{x,y}]});
  await touch.send("Input.dispatchTouchEvent",{type:"touchEnd",touchPoints:[]});
  await remote.waitForFunction(()=>events.some(e=>e[0]==="click"),null,{timeout:3000});
  const [, ,px,py]=await remote.evaluate(()=>events.find(e=>e[0]==="click"));
  console.log("touch",JSON.stringify({rect,x,y,px,py,lastWire}));
  assert.ok(Math.abs(px-485)<=2 && Math.abs(py-305)<=2, "wrong touch: "+[px,py]);
  await touch.send("Emulation.setTouchEmulationEnabled",{enabled:false});
  await touch.detach();
  await sleep(500);
  console.log("owner zoom .85, touch mapped", px, py);
  if (overlap || nativeResize) {
    console.log("resized PNG",JSON.stringify(lastPNG));
    assert.ok(lastPNG && lastPNG.at >= requestedAt);
    assert.equal(lastPNG.width,highDPI?1940:970);
    assert.equal(lastPNG.height,highDPI?1220:610);
  }
  await page.mouse.move(x,y);
  await remote.evaluate(()=>events.length=0);
  await page.mouse.down();
  assert.ok(await page.evaluate(() => document.querySelector("#desktop-browser-stage").hasPointerCapture(1)));
  await drained(page);
  assert.equal(await remote.evaluate(() => events.filter(e => e[0] === "mousedown").length), 0);
  const oldView=tab.view;
  assert.ok(oldView);
  const fallback = page.waitForResponse(r => r.url().endsWith("/frame") && r.ok(), {timeout:5000});
  await page.evaluate(()=>window.dispatchEvent(new Event("blur")));
  await fallback;
  await page.mouse.up();
  await until(()=>tab.view!==oldView);
  await until(()=>tab.view);
  assert.equal(await remote.evaluate(()=>events.filter(e=>e[0]==="click").length),0);
  console.log("blur during down, disconnect, HTTP fallback and reconnect passed");
  await page.evaluate(()=>panelHandle.pause());
  await until(()=>!tab.view);
  await page.evaluate(()=>panelHandle.resume());
  await until(()=>tab.view);
  await page.waitForFunction(()=>document.querySelector("#desktop-browser-frame")?.naturalWidth>0);
  // Hold an old decode across a real grant-bound tab switch.
  await page.evaluate(()=>{
    const original=Image.prototype.decode;
    Image.prototype.decode=async function(){
      Image.prototype.decode=original;
      await original.call(this);
      await new Promise(resolve=>window.finishOld=resolve);
    };
  });
  await remote.evaluate(()=>flag.style.background="blue");
  await page.waitForFunction(()=>window.finishOld);
  const next=await page.evaluate(async ({grant,url})=>(await client.openTaskBrowserTab(grant,url)).tab.id,
    {grant,url:remote.url()+"?second"});
  await page.waitForSelector('[data-browser-tab="'+next+'"]');
  await page.locator('[data-browser-tab="'+next+'"]').click();
  await page.waitForFunction(()=>stats.last==="red");
  await page.evaluate(()=>finishOld());
  await sleep(500);
  assert.equal(await page.evaluate(()=>stats.last),"red");
  await until(()=>!tab.view);
  await page.evaluate(grant=>client.releaseTaskBrowserGrant(grant),grant);
  await page.waitForFunction(()=>!document.querySelector("#desktop-browser-frame")?.naturalWidth);
  console.log("pause/resume, late decode, tab selection, revoke passed");
}

async function waitUntil(check, label) {
  const deadline = Date.now() + 10000;
  do {
    if (await check()) return;
    await sleep(50);
  } while (Date.now() < deadline);
  throw new Error("timeout: " + label);
}

async function checkCancel(page, remote, tab, x, y) {
  const results = [];
  for (const embedded of [true, false]) {
    await remote.evaluate(embedded => {
      const color = embedded ? "blue" : "lime";
      const html = '<button style="position:fixed;inset:0;background:'+color+'">Click</button>';
      document.body.innerHTML = embedded ? '<iframe style="position:fixed;inset:0;width:100%;height:100%;border:0"></iframe>' : html;
      if (embedded) document.querySelector("iframe").srcdoc = html;
    }, embedded);
    const frame = embedded ? remote.frames().find(f => f.parentFrame()) : remote.mainFrame();
    await frame.waitForSelector("button");
    await frame.evaluate(() => {
      const button = document.querySelector("button");
      window.trace = {down:0, up:0, click:0, delegated:0, held:false};
      window.addEventListener("click", event => {
        if (event.target === button) trace.delegated++;
      }, true);
      button.onpointerdown = e => {
        button.setPointerCapture(e.pointerId);
        trace.down++;
        trace.held = true;
      };
      button.onpointerup = () => {trace.up++; trace.held = false;};
      button.onclick = () => trace.click++;
    });
    // A remote selector can be ready before the panel has displayed
    // the button. Never start this gesture against the preceding document.
    await page.waitForFunction(marker => stats.last === marker, embedded ? "scroll0" : "green", {timeout:5000});
    await page.mouse.move(x, y);
    await page.mouse.down();
    assert.ok(await page.evaluate(() => document.querySelector("#desktop-browser-stage").hasPointerCapture(1)));
    const connection = await page.evaluate(() => wheels.view);
    await page.mouse.move(x+1, y+1);
    const before = tab.view;
    assert.ok(before);
    await page.evaluate(() => window.dispatchEvent(new Event("blur")));
    await waitUntil(() => tab.view !== before, "release host input slot");
    const cancelled = await frame.evaluate(() => {
      const button = document.querySelector("button");
      return {...trace, capture:button.hasPointerCapture(1), active:button.matches(":active")};
    });
    await page.mouse.up();
    await waitUntil(() => tab.view, "reconnect after cancellation");
    await page.waitForFunction(n => wheels.view > n, connection, {timeout:10000});
    await page.mouse.click(x, y);
    await drained(page);
    await frame.waitForFunction(() => trace.up === 1, null, {timeout:3000});
    const normal = await frame.evaluate(() => trace);
    console.log(embedded ? "iframe" : "top", "before local up / after next click", JSON.stringify([cancelled, normal]));
    results.push({cancelled, normal});
  }
  for (const {cancelled, normal} of results) {
    assert.deepEqual(cancelled, {down:0, up:0, click:0, delegated:0, held:false, capture:false, active:false});
    assert.deepEqual(normal, {down:1, up:1, click:1, delegated:1, held:false});
  }
}

async function checkLegacy(page, remote, x, y) {
  await remote.evaluate(() => {
    window.counts = {click:0, dblclick:0};
    addEventListener("click", () => counts.click++);
    addEventListener("dblclick", () => counts.dblclick++);
  });
  const actions = [];
  page.on("response", r => {
    if (r.url().endsWith("/actions")) actions.push([r.request().postDataJSON().kind, r.status()]);
  });
  await page.mouse.dblclick(x, y);
  await sleep(900);
  console.log("old host", JSON.stringify(actions));
  assert.deepEqual(await remote.evaluate(() => counts), {click:2, dblclick:1});
  assert.deepEqual(actions.filter(a => a[0] !== "hover"), [["double_click", 200]]);
  await pasteText(page,"one\ntwo");
  await drained(page);
  assert.match(await page.locator("#desktop-browser-control-hint").innerText(),/粘贴未发送/);
  assert.deepEqual(actions.filter(a => a[0] !== "hover"), [["double_click", 200]]);
}

async function checkHandoff(page, remote, tab, delayC) {
  await remote.evaluate(() => {
    document.body.innerHTML = '<input id="field">';
    window.executed = [];
    field.addEventListener("input", event => executed.push(event.data));
    field.focus();
  });
  await page.evaluate(delayC => {
    const trace = window.delivery = {sent:[], confirmed:[], held:[], painted:0};
    const http = client.ownerBrowserAction.bind(client);
    client.ownerBrowserAction = async (...args) => {
      const key = args[2].text;
      if (key) trace.sent.push(["HTTP",key]);
      const result = await http(...args);
      if (key === "b") await new Promise(resolve => window.finishHTTP = resolve);
      if (key) trace.confirmed.push(["HTTP",key]);
      return result;
    };
    let connection = 0;
    const Native = WebSocket;
    window.WebSocket = class extends Native {
      constructor(...args) {
        super(...args);
        this.number = ++connection;
        this.keys = new Map();
        this.addEventListener("message", event => {
          if (typeof event.data !== "string") return;
          const ack = JSON.parse(event.data);
          if (ack.type !== "input") return;
          const key = this.keys.get(ack.seq);
          if (!key) return;
          const receipt = [this.number, ack.seq, key];
          if (key === "c" && delayC && !window.releaseC) {
            event.stopImmediatePropagation();
            trace.held.push(receipt);
            window.releaseC = () => this.dispatchEvent(new MessageEvent("message", {data:event.data}));
            return;
          }
          // No wildcard "next ack": the sequence belongs to this socket.
          if (key === "z" && this === window.zSocket && ack.seq === trace.zSeq) {
            event.stopImmediatePropagation();
            trace.held.push(receipt);
            trace.zReceived = true;
            return;
          }
          trace.confirmed.push(receipt);
        });
      }
      send(raw) {
        const message = JSON.parse(raw);
        if (message.type === "start" && !window.upgraded) {
          window.resumeHandshake = () => {
            window.upgraded = true;
            delete window.resumeHandshake;
            super.send(raw);
          };
          return;
        }
        if (message.type === "ack") trace.painted = this.number;
        if (message.type === "input" && message.action.text) {
          const key = message.action.text;
          this.keys.set(message.seq, key);
          trace.sent.push([this.number, message.seq, key]);
          if (key === "z" && !window.zSocket) {
            window.zSocket = this;
            trace.zSeq = message.seq;
          }
        }
        super.send(raw);
      }
    };
    document.querySelector("#desktop-browser-input").focus();
  }, delayC);
  const fallback = page.waitForResponse(r => r.url().endsWith("/frame") && r.ok());
  tab.view.close();
  await fallback;
  await page.keyboard.press("a");
  await page.waitForFunction(() => !!window.resumeHandshake, null, {timeout:6000});
  await page.keyboard.press("b");
  await page.waitForFunction(() => !!window.finishHTTP, null, {timeout:2000});
  await page.evaluate(() => {
    const sink = document.querySelector("#desktop-browser-input");
    sink.dispatchEvent(new CompositionEvent("compositionstart"));
    sink.dispatchEvent(new CompositionEvent("compositionend", {data:"中文"}));
    sink.dispatchEvent(new InputEvent("input", {data:"中文"}));
    resumeHandshake();
  });
  await page.waitForFunction(() => delivery.painted, null, {timeout:3000});
  await page.keyboard.press("c");
  assert.equal(await remote.inputValue("#field"), "ab");
  await page.evaluate(() => finishHTTP());
  await remote.waitForFunction(() => field.value === "ab中文c", null, {timeout:3000});
  if (delayC) await page.waitForFunction(() => !!window.releaseC, null, {timeout:3000});
  const old = tab.view;
  await page.keyboard.press("z");
  await page.waitForFunction(() => delivery.zReceived, null, {timeout:3000});
  // The page has executed z. Deliver the earlier c only now and require
  // the panel to account for every input except the withheld z.
  assert.equal(await remote.inputValue("#field"), "ab中文cz");
  const cut = await page.evaluate(() => {
    delivery.beforeRelease = panelHandle.inputBacklog();
    if (window.releaseC) releaseC();
    delivery.cut = panelHandle.inputBacklog();
    zSocket.close();
    return delivery.cut;
  });
  assert.deepEqual(cut, {queued:0, http:0, unconfirmed:1});
  await waitUntil(() => tab.view && tab.view !== old, "reconnect after uncertain delivery");
  // Preserve the original handoff timing for d: it may still take HTTP.
  await page.keyboard.press("d");
  await page.waitForFunction(() => delivery.painted > zSocket.number, null, {timeout:6000});
  await page.waitForFunction(() => delivery.confirmed.some(row => row.at(-1) === "d"), null, {timeout:3000});
  const trace = await page.evaluate(() => delivery);
  const actual = await remote.evaluate(() => ({value:field.value, executed}));
  if (delayC) assert.equal(trace.beforeRelease.unconfirmed, 2);
  assert.deepEqual(trace.sent.map(row => row.at(-1)), ["a","b","中文","c","z","d"]);
  assert.deepEqual(trace.confirmed, trace.sent.filter(row => row.at(-1) !== "z"));
  assert.deepEqual(trace.held, trace.sent.filter(row => row.at(-1) === "z" || (delayC && row.at(-1) === "c")));
  assert.equal(actual.value, "ab中文czd");
  assert.equal(actual.executed.join(""), "ab中文czd");
}

// Observe the real panel's input boundary without changing the queue. Track
// positive and negative pixel totals separately: zero net can hide lost input.
function installWheelMeter() {
  function counter() { return {events:0, positive:0, negative:0}; }
  const stats = window.wheels = {
    view:0, hovers:0, raw:counter(), sent:counter(), ack:counter(), queuedMax:0, outstandingMax:0, merged:0,
  };
  function add(key, dy) {
    const c = stats[key];
    c.events++;
    if (dy > 0) c.positive += dy;
    else c.negative -= dy;
    const distance = c => c.positive + c.negative;
    stats.queuedMax = Math.max(stats.queuedMax, distance(stats.raw) - distance(stats.sent));
    stats.outstandingMax = Math.max(stats.outstandingMax, distance(stats.sent) - distance(stats.ack));
    if (key === "sent" && Math.abs(dy) > 48) stats.merged++;
  }
  document.addEventListener("wheel", e => {
    stats.lastInput = Date.now();
    add("raw", e.deltaY);
  }, {capture:true, passive:true});
  const connections = new WeakMap();
  window.WebSocket = class extends WebSocket {
    constructor(...args) {
      super(...args);
      const pending = new Map();
      connections.set(this, pending);
      this.addEventListener("message", e => {
        if (typeof e.data !== "string" || e.syntheticAck) return;
        const msg = JSON.parse(e.data);
        if (msg.type === "input" && msg.seq === this.heldPaste) {
          e.stopImmediatePropagation();
          this.heldPaste = null;
          window.releaseChunk = () => this.dispatchEvent(new MessageEvent("message",{data:e.data}));
          return;
        }
        if (msg.type !== "input" || !pending.has(msg.seq)) return;
        const dy = pending.get(msg.seq);
        pending.delete(msg.seq);
        const deliver = () => add("ack", dy);
        if (!window.holdWheelAck) return deliver();
        e.stopImmediatePropagation();
        window.heldWheelAcks.push(() => {
          deliver();
          const replay = new MessageEvent("message", {data:e.data});
          replay.syntheticAck = true;
          this.dispatchEvent(replay);
        });
      }, true);
    }
    send(raw) {
      const msg = JSON.parse(raw);
      if (msg.type === "ack" && msg.seq === 1) stats.view++;
      if (window.holdPaste && msg.type === "input" && msg.action.kind === "paste_chunk") {
        window.sentChunks++;
        this.heldPaste = msg.seq;
      }
      if (msg.type === "input" && msg.action.kind === "hover") stats.hovers++;
      if (msg.type === "input" && msg.action.kind === "scroll") {
        add("sent", msg.action.delta_y);
        connections.get(this).set(msg.seq, msg.action.delta_y);
      }
      super.send(raw);
    }
  };
  const action = client.ownerBrowserAction.bind(client);
  client.ownerBrowserAction = async (...args) => {
    const dy = args[2].kind === "scroll" && args[2].delta_y;
    if (dy) add("sent", dy);
    const result = await action(...args);
    if (dy) add("ack", dy);
    return result;
  };
}

async function trackWheelDelivery(page, remote) {
  const host = {events:0, positive:0, negative:0};
  const delay = Number(process.env.AHA2_VIEW_WHEEL_DELAY_MS || 0);
  if (delay) console.log("simulated extra host time per wheel ms", delay);
  const wheel = remote.mouse.wheel.bind(remote.mouse);
  remote.mouse.wheel = async (dx, dy) => {
    if (delay) await sleep(delay);
    await wheel(dx, dy);
    host.events++;
    if (dy > 0) host.positive += dy;
    else host.negative -= dy;
  };
  await remote.evaluate(() => {
    const meter = window.wheelMeter = {events:0,positive:0,negative:0};
    addEventListener("wheel", e => {
      meter.events++;
      if (e.deltaY > 0) meter.positive += e.deltaY;
      else meter.negative -= e.deltaY;
    }, {passive:true});
    addEventListener("scroll", () => window.lastScroll = Date.now(), {passive:true});
  });
  return async () => {
    const [input, output] = await Promise.all([
      page.evaluate(() => wheels),
      remote.evaluate(() => ({received:wheelMeter, y:scrollY, last:window.lastScroll})),
    ]);
    const total = c => c.positive + c.negative;
    return {...input, queued:total(input.raw)-total(input.sent), outstanding:total(input.sent)-total(input.ack),
      host:{...host}, ...output};
  };
}

async function observeScroll(read, stopped, positive, negative = 0) {
  const end = positive - negative;
  const deadline = stopped + 15000;
  // Keep the original 1 s checkpoint; read its scrollY exactly once.
  await sleep(Math.max(0, stopped + 1000 - Date.now()));
  const checkpoint = await read();
  let sample = checkpoint;
  console.log("wheel +1s", JSON.stringify(checkpoint));
  let stable = false;
  while (Date.now() < deadline) {
    if (sample.y === end && !sample.queued && !sample.outstanding &&
        sample.received.positive === positive && sample.received.negative === negative &&
        Date.now() - sample.last >= 500) {
      stable = true;
      break;
    }
    await sleep(100);
    sample = await read();
  }
  console.log("wheel final", JSON.stringify(sample), "last scroll after stop ms",
    sample.last - stopped, "after last owner event ms", sample.last - sample.lastInput, "observed ms", Date.now() - stopped);
  for (const key of ["raw","sent","ack","host","received"]) {
    assert.equal(sample[key].positive, positive, key+" positive pixels");
    assert.equal(sample[key].negative, negative, key+" negative pixels");
  }
  assert.equal(sample.y, end, "final scroll distance");
  assert.ok(stable, "endpoint did not settle within 15 s");
  assert.equal(checkpoint.y, end, "scroll settled, but missed the original +1 s target");
  return sample;
}

// Withhold real input receipts without delaying frame ACKs or heartbeats.
// Release at a direction change, then repeat with an actual tab switch.
async function checkWheelBackpressure(page, remote, scope, tab, grant, read, x, y) {
  const hold = () => page.evaluate(() => {
    window.heldWheelAcks = [];
    window.holdWheelAck = true;
  });
  const release = () => page.evaluate(() => {
    window.holdWheelAck = false;
    for (const ack of window.heldWheelAcks.splice(0)) ack();
  });
  const wheel = async (count, dy) => {
    for (let i=0; i<count; i++) {
      await page.mouse.wheel(0, dy);
      await sleep(30);
    }
  };
  const waitFull = () => page.waitForFunction(() => heldWheelAcks.length === 4, null, {timeout:4000}).catch(async error => {
    console.log("receipt stall", JSON.stringify(await page.evaluate(() => [wheels,heldWheelAcks.length])));
    throw error;
  });
  await page.mouse.move(x,y);
  await hold();
  await wheel(30,48);
  await waitFull();
  await wheel(12,-48);
  await wheel(8,48);
  const before = await read();
  assert.equal(before.sent.events,4);
  assert.ok(before.queued > 0 && before.outstanding > 0);
  const stopped = Date.now();
  await release();
  const after = await observeScroll(read,stopped,38*48,12*48);
  assert.ok(after.sent.events < after.raw.events && after.merged > 0);
  console.log("slow receipts and reverse direction PASS");

  const original = await page.locator("[data-browser-tab][aria-pressed=true]").getAttribute("data-browser-tab");
  const url = remote.url()+"?wheel-target";
  const id = await page.evaluate(async ({grant,url}) => (await client.openTaskBrowserTab(grant,url)).tab.id, {grant,url});
  const switchTo = async id => {
    const button = page.locator('[data-browser-tab="'+id+'"]');
    await button.click();
    await page.waitForFunction(id => document.querySelector('[data-browser-tab="'+id+'"]')?.getAttribute("aria-pressed")==="true"
      && document.querySelector("#desktop-browser-frame")?.naturalWidth>0, id);
  };
  await switchTo(id);
  const other = [...scope.tabs.values()].find(t => t.page.url() === url);
  await waitUntil(() => other?.view, "stream on second tab");
  await page.waitForFunction(() => stats.last === "red");
  await page.mouse.move(x,y);
  await hold();
  const sentBefore = await page.evaluate(() => wheels.sent.positive);
  await wheel(14,48);
  await waitFull();
  const sentToOther = await page.evaluate(() => wheels.sent.positive) - sentBefore;
  assert.ok(sentToOther > 0 && sentToOther < 14*48);
  await page.keyboard.press("k");
  await remote.evaluate(() => {
    const sink = document.createElement("input");
    sink.id = "canary";
    document.body.append(sink);
    sink.focus({preventScroll:true});
  });
  await switchTo(original);
  await waitUntil(() => tab.view && !other.view, "original view restored");
  await release();
  await sleep(600);
  assert.equal(await remote.inputValue("#canary"), "");
  assert.equal(await remote.evaluate(() => scrollY), after.y);
  assert.equal(await other.page.evaluate(() => scrollY), sentToOther);
  console.log("queued wheel, key and stale receipts isolated after switch PASS");
}

// Feed a synchronous burst through the real panel and transport. The two
// targets can have the right net sum while each has the wrong displacement.
async function checkRegions(page, remote, x, y) {
  await remote.evaluate(() => {
    document.body.innerHTML = "";
    window.regions = [];
    window.route = [];
    for (const name of ["left", "right"]) {
      const box = document.createElement("div");
      box.style.cssText = "position:fixed;top:0;bottom:0;width:50%;overflow:auto;" + name + ":0";
      box.innerHTML = '<div style="height:24000px"></div>';
      document.body.append(box);
      box.scrollTop = 4000;
      const item = {box, positive:0, negative:0};
      box.addEventListener("wheel", event => {
        const dy = event.deltaY;
        route.push([name,dy]);
        if (dy > 0) item.positive += dy;
        else item.negative -= dy;
      }, {passive:true});
      regions.push(item);
    }
  });
  await page.evaluate(({x,y}) => {
    const stage = document.querySelector("#desktop-browser-stage");
    const emit = (side,dy) => stage.dispatchEvent(new WheelEvent("wheel", {
      clientX:x+side*100,clientY:y,deltaY:dy,cancelable:true,bubbles:true,
    }));
    for (let i=0; i<6; i++) emit(-1,1000);
    for (let i=0; i<3; i++) emit(1,-800);
  }, {x,y});
  await page.waitForFunction(() => {
    const {queued, unconfirmed} = panelHandle.inputBacklog();
    return queued === 0 && unconfirmed === 0;
  }, null, {timeout:4000});
  await remote.waitForFunction(() => regions.every(item =>
    item.box.scrollTop === 4000 + item.positive - item.negative), null, {timeout:3000});
  const result = await remote.evaluate(() => ({
    route, rows:regions.map(({box,positive,negative}) => [box.scrollTop,positive,negative]),
  }));
  console.log("wheel regions", JSON.stringify(result));
  assert.deepEqual(result.rows, [[10000,6000,0],[1600,0,2400]]);
  const firstRight = result.route.findIndex(([side]) => side === "right");
  assert.ok(firstRight > 0 && result.route.slice(firstRight).every(([side]) => side === "right"));

  // Fill the four receipt slots and all 64 queue slots with alternating
  // directions. One further event must abort instead of growing the queue.
  const pressure = await page.evaluate(({x,y}) => {
    const stage = document.querySelector("#desktop-browser-stage");
    const emit = deltaY => stage.dispatchEvent(new WheelEvent("wheel", {
      clientX:x-100, clientY:y, deltaY, bubbles:true, cancelable:true,
    }));
    for (let i=0; i<68; i++) emit(i%2 ? -2 : 2);
    const full = panelHandle.inputBacklog();
    emit(2);
    return {full, after:panelHandle.inputBacklog()};
  }, {x,y});
  assert.deepEqual(pressure.full, {queued:64, unconfirmed:4, http:0});
  assert.deepEqual(pressure.after, {queued:0, unconfirmed:4, http:0});
  await page.waitForFunction(() => panelHandle.inputBacklog().queued === 0, null, {timeout:3000});
  console.log("wheel queue bounded and cleared", JSON.stringify(pressure));
}

async function drained(page) {
  await page.waitForFunction(() => {
    const {queued, http, unconfirmed} = panelHandle.inputBacklog();
    return !(queued || http || unconfirmed);
  }, null, {timeout:10000});
}

async function checkDragCancel(page, remote, tab, x, y, disconnect) {
  const results = [];
  for (const kind of ["document", "trusted", "native"]) {
    await remote.evaluate(kind => {
      window.dragListeners?.abort();
      const signal = (window.dragListeners = new AbortController()).signal;
      document.body.innerHTML = '<div id="source" style="position:fixed;inset:0 50% 0 0;user-select:none">Drag</div>' +
        '<button id="destination" style="position:fixed;inset:0 0 0 50%">Drop</button>';
      const src = document.querySelector("#source");
      const dest = document.querySelector("#destination");
      const state = window.dragState = {down:0,up:0,held:false,moves:0,hover:0,starts:0,ends:0,drops:0,clicks:0};
      src.draggable = kind === "native";
      src.onpointerdown = e => {
        state.down++;
        if (kind === "trusted") src.setPointerCapture(e.pointerId);
        if (kind !== "native") state.held = true;
      };
      document.addEventListener("pointermove", e => {
        if (state.held) state.moves++;
        if (e.buttons === 0 && e.target === dest) state.hover++;
      }, {signal});
      document.addEventListener("pointerup", e => {
        if (kind === "trusted" && !e.isTrusted) return;
        if (state.held) state.up++;
        state.held = false;
      }, {signal});
      document.addEventListener("click", () => state.clicks++, {capture:true, signal});
      src.ondragstart = e => { e.dataTransfer.setData("text/plain", "local"); state.starts++; };
      src.ondragend = () => state.ends++;
      dest.ondragover = e => e.preventDefault();
      dest.ondrop = e => { e.preventDefault(); state.drops++; };
    }, kind);
    const drag = async () => {
      await page.mouse.move(x-120,y);
      await page.mouse.down();
      await page.mouse.move(x+120,y,{steps:10});
      await page.mouse.move(x+130,y);
    };
    await drag();
    await drained(page);
    const old = tab.view;
    assert.ok(old);
    const active = await remote.evaluate(() => dragState);
    const connection = await page.evaluate(() => wheels.view);
    if (disconnect) old.close();
    else await page.evaluate(() => window.dispatchEvent(new Event("blur")));
    await waitUntil(() => tab.view !== old, "closed old view");
    await page.waitForFunction(n => wheels.view > n, connection, {timeout:10000});
    await page.mouse.up();
    const cancelled = await remote.evaluate(() => dragState);
    const hover = await page.evaluate(() => wheels.hovers);
    await page.mouse.move(x+90,y+10);
    await page.waitForFunction(n => wheels.hovers > n, hover, {timeout:4000});
    await drained(page);
    const moved = await remote.evaluate(() => dragState);
    await page.mouse.click(x+90,y+10);
    await drained(page);
    const clicked = await remote.evaluate(() => dragState);
    console.log("drag cancel", kind, JSON.stringify({active,cancelled,moved,clicked}));
    results.push({kind, active, cancelled, moved, clicked});
    if (kind !== "native") {
      await drag();
      await page.mouse.up();
      await drained(page);
      const normal = await remote.evaluate(() => dragState);
      assert.ok(normal.moves > 0 && !normal.held);
      assert.deepEqual([normal.down, normal.up], [1,1]);
    }
  }
  for (const {kind,active,cancelled,moved,clicked} of results) {
    assert.deepEqual([active.down, active.starts, cancelled.down, cancelled.starts], [0,0,0,0], kind);
    assert.equal(cancelled.held, false, kind);
    assert.equal(cancelled.down, cancelled.up + cancelled.ends, kind);
    assert.equal(cancelled.starts, cancelled.ends, kind);
    assert.equal(cancelled.drops, 0, kind);
    assert.equal(cancelled.clicks, 0, kind);
    assert.equal(moved.moves, cancelled.moves, kind);
    assert.ok(moved.hover > cancelled.hover, kind);
    assert.equal(clicked.clicks, 1, kind);
    assert.equal(clicked.drops, 0, kind);
  }
  await page.mouse.move(x-120,y);
  await page.mouse.down();
  await page.mouse.move(x+120,y,{steps:10});
  await page.mouse.up();
  await drained(page);
  const normal = await remote.evaluate(() => dragState);
  console.log("native drop", JSON.stringify(normal));
  assert.deepEqual([normal.starts, normal.ends, normal.drops, normal.clicks], [1,1,1,1]);
}

async function checkHTTPOverflow(page, remote, scope, grant, tab, x, y) {
  assert.ok(!tab.view);
  const requests = [];
  page.on("request", req => {
    if (req.url().endsWith("/actions")) {
      requests.push({tab:req.url().split("/").at(-2),dy:req.postDataJSON().delta_y});
    }
  });
  await page.evaluate(() => {
    const post = client.ownerBrowserAction.bind(client);
    const seen = window.posts = {requests:0,busy:0,peak:0};
    client.ownerBrowserAction = async (...args) => {
      seen.requests++;
      seen.peak = Math.max(seen.peak, ++seen.busy);
      try {
        const reply = await post(...args);
        if (seen.requests === 1) await new Promise(resolve => { window.releaseReply = resolve; });
        if (window.delayNext) {
          window.delayNext = false;
          await new Promise((_, reject) => {
            window.rejectOld = () => reject(Object.assign(new Error("late old tab failure"), {status:403}));
          });
        }
        return reply;
      } finally {
        seen.busy--;
      }
    };
  });
  await page.evaluate(({x,y}) => {
    window.step = offset => document.querySelector("#desktop-browser-stage").dispatchEvent(new WheelEvent("wheel", {
      clientX:x+offset,clientY:y,deltaY:48,bubbles:true,cancelable:true,
    }));
    step(0);
  }, {x,y});
  await page.waitForFunction(() => !!window.releaseReply);
  await remote.waitForFunction(() => scrollY === 48, null, {timeout:3000});
  const pressure = await page.evaluate(() => {
    for (let i=0; i<64; i++) step(i%2 ? -40 : 40);
    const full = panelHandle.inputBacklog();
    step(60);
    return {full,after:panelHandle.inputBacklog(), notice:window.notices.at(-1)};
  });
  await page.evaluate(() => releaseReply());
  await drained(page);
  const result = await page.evaluate(() => posts);
  const distance = await remote.evaluate(() => scrollY);
  console.log("HTTP overflow", JSON.stringify({pressure,result,distance}));
  assert.deepEqual(pressure.full, {queued:64,http:1,unconfirmed:0});
  assert.deepEqual(pressure.after, {queued:0,http:1,unconfirmed:0});
  assert.match(pressure.notice, /频繁|过载/);
  assert.deepEqual(result,{requests:1,busy:0,peak:1});
  assert.equal(distance,48);
  assert.equal(requests.length,1);
  await page.evaluate(() => step(0));
  await drained(page);
  await remote.waitForFunction(() => scrollY === 96,null,{timeout:3000});
  assert.deepEqual(await page.evaluate(() => posts),{requests:2,busy:0,peak:1});
  console.log("HTTP recovered once at 96 px");
  // Leave a real, already executed HTTP write unacknowledged across a
  // switch. A late failure cannot reset the new target or replay the queue.
  await page.evaluate(() => {
    window.delayNext = true;
    step(0);
  });
  await page.waitForFunction(() => !!window.rejectOld);
  await remote.waitForFunction(() => scrollY === 144);
  await page.evaluate(() => {
    for (let i=0; i<65; i++) step(i%2 ? -40 : 40);
  });
  const url = remote.url()+"?new-target";
  const id = await page.evaluate(async ({grant,url}) => (await client.openTaskBrowserTab(grant,url)).tab.id, {grant,url});
  const button = page.locator('[data-browser-tab="'+id+'"]');
  await button.click();
  await page.waitForFunction(id => document.querySelector('[data-browser-tab="'+id+'"]')?.getAttribute("aria-pressed") === "true"
    && document.querySelector("#desktop-browser-frame")?.naturalWidth > 0 && stats.last === "red", id);
  const other = [...scope.tabs.values()].find(t => t.page.url() === url);
  assert.ok(other);
  const waiting = await page.evaluate(() => {
    step(0);
    return {slot:panelHandle.inputBacklog(), counts:posts};
  });
  assert.deepEqual(waiting.slot, {queued:1,http:1,unconfirmed:0});
  assert.deepEqual(waiting.counts, {requests:3,busy:1,peak:1});
  await page.evaluate(() => rejectOld());
  await drained(page);
  await other.page.waitForFunction(() => scrollY === 48, null, {timeout:3000});
  assert.equal(await remote.evaluate(() => scrollY), 144);
  assert.deepEqual(await page.evaluate(() => posts), {requests:4,busy:0,peak:1});
  assert.equal(await page.locator("#desktop-browser-control-toggle").getAttribute("aria-pressed"),"true");
  assert.deepEqual(requests.map(req => req.dy), [48,48,48,48]);
  assert.equal(new Set(requests.slice(0,3).map(req => req.tab)).size, 1);
  assert.equal(requests[3].tab, id);
  assert.notEqual(requests[0].tab, id);
  assert.equal(await page.evaluate(() => typeof WebSocket), "undefined");
  console.log("stale HTTP reply isolated, requests 3+1, old 144 px, new 48 px, peak 1");
  await page.evaluate(() => { window.WebSocket = savedSocket; });
  await page.waitForFunction(() => wheels.view > 0, null, {timeout:6000});
  await page.evaluate(() => step(0));
  await drained(page);
  await other.page.waitForFunction(() => scrollY === 96, null, {timeout:3000});
  assert.equal(requests.length,4);
  assert.equal(await remote.evaluate(() => scrollY),144);
  console.log("WS resumed after HTTP overload, one new 48 px action, no HTTP replay");
}

// Use exclusive control so both real pages remain available for inspection
// after the lease is revoked.
async function checkDragTargets(page, remote, session, grant, tab, x, y) {
  assert.ok(!session.window, "run drag-targets with AHA2_VIEW_WINDOW=0");
  const watch = target => target.evaluate(() => {
    window.pointerLog = [];
    for (const name of ["pointerdown","pointerup","click","drop"]) {
      addEventListener(name, e => pointerLog.push(e.type), true);
    }
  });
  const start = async () => {
    await page.mouse.move(x-50,y);
    await page.mouse.down();
    await page.mouse.move(x+50,y,{steps:5});
    assert.ok(await page.evaluate(() => document.querySelector("#desktop-browser-stage").hasPointerCapture(1)));
  };
  await watch(remote);
  await start();
  const url = remote.url()+"?switch-while-held";
  const id = await page.evaluate(async ({grant,url}) => (await client.openTaskBrowserTab(grant,url)).tab.id, {grant,url});
  await page.locator('[data-browser-tab="'+id+'"]').evaluate(button => button.click());
  const other = [...session.tabs.values()].find(t => t.page.url() === url);
  await waitUntil(() => !tab.view && other?.view, "new target");
  await page.waitForFunction(() => wheels.view >= 2);
  await watch(other.page);
  await page.mouse.up();
  await drained(page);
  assert.deepEqual(await remote.evaluate(() => pointerLog), []);
  assert.deepEqual(await other.page.evaluate(() => pointerLog), []);
  await page.mouse.click(x,y);
  await drained(page);
  assert.deepEqual(await other.page.evaluate(() => pointerLog), ["pointerdown","pointerup","click"]);
  await start();
  await page.evaluate(grant => client.releaseTaskBrowserGrant(grant),grant);
  await waitUntil(() => !other.view,"revoked view");
  await page.mouse.up();
  await drained(page);
  assert.deepEqual(await remote.evaluate(() => pointerLog), []);
  assert.deepEqual(await other.page.evaluate(() => pointerLog), ["pointerdown","pointerup","click"]);
  console.log("held gestures discarded on tab switch and lease revocation");
}

// Reload the identical URL: neither the tab ID, geometry nor address changes.
// Keep the physical press across the commit, then probe the new document.
async function checkDocument(page, remote, x, y) {
  const results = [];
  const http = process.env.AHA2_VIEW_CHECKS === "document-http";
  for (const [index,mode] of ["click","drag","unpainted"].entries()) {
    if (!http) await page.waitForFunction(n => wheels.view > n && document.querySelector("#desktop-browser-frame")?.naturalWidth > 0, index, {timeout:10000});
    const drag = mode === "drag";
    const sx = drag ? x-90 : x;
    await page.mouse.move(sx, y);
    await page.mouse.down();
    assert.ok(await page.evaluate(() => document.querySelector("#desktop-browser-stage").hasPointerCapture(1)));
    // In the last case withhold even the first replacement bitmap. Only
    // the host can reject an old press when the client has not seen a change.
    if (mode === "unpainted") await page.evaluate(() => {
      const decode = Image.prototype.decode;
      const get = client.browserTabFrame.bind(client);
      const gate = new Promise(resolve => window.showReplacement = resolve);
      client.browserTabFrame = async (...args) => { await gate; return get(...args); };
      Image.prototype.decode = async function() { await gate; return decode.call(this); };
    });
    await remote.reload();
    await remote.evaluate(() => {
      document.onclick = null;
      window.log = [];
      document.body.innerHTML = '<div id="source" draggable="true" style="position:fixed;inset:0 50% 0 0">Drag</div>' +
        '<button id="dest" style="position:fixed;inset:0 0 0 50%">Drop</button>' +
        '<div style="position:fixed;inset:0 0 auto;height:15vh;background:blue;pointer-events:none"></div>';
      source.ondragstart = e => e.dataTransfer.setData("text/plain","local");
      dest.ondragover = e => e.preventDefault();
      for (const name of ["pointerdown","click","dragstart","drop"]) addEventListener(name, e => {
        log.push(name);
        if (name === "drop") e.preventDefault();
      }, true);
    });
    console.log("navigation before release",JSON.stringify({mode,lastWire,now:Date.now()}));
    if (mode !== "unpainted") await page.waitForFunction(() => stats.last === "scroll0",null,{timeout:5000});
    else assert.equal(await page.evaluate(() => stats.last), "red");
    if (drag) await page.mouse.move(x+90,y,{steps:6});
    await page.mouse.up();
    await drained(page);
    if (mode === "unpainted") {
      await page.evaluate(() => showReplacement());
      await page.waitForFunction(() => stats.last === "scroll0",null,{timeout:5000});
    }
    const cancelled = await remote.evaluate(() => log.slice());
    await page.mouse.click(x+90,y);
    await remote.waitForFunction(n => log.filter(k => k==="click").length > n,
      cancelled.filter(k => k==="click").length,{timeout:3000});
    const after = await remote.evaluate(() => log.slice());
    console.log("navigation", JSON.stringify({mode,cancelled,after}));
    results.push({cancelled,after});
    await remote.evaluate(() => document.body.innerHTML='<div style="position:fixed;inset:0;background:red"></div>');
    await page.waitForFunction(() => stats.last === "red");
  }
  for (const {cancelled,after} of results) {
    assert.deepEqual(cancelled,[]);
    assert.deepEqual(after,["pointerdown","click"]);
  }
}

async function checkResizeGesture(page, remote, x, y) {
  const width = await remote.evaluate(() => innerWidth);
  const height = await remote.evaluate(() => innerHeight);
  await page.mouse.move(x, y);
  await page.mouse.down();
  await remote.setViewportSize({width:970, height:610});
  await page.waitForFunction(() => document.querySelector("#desktop-browser-frame").naturalWidth === 970, null, {timeout:5000});
  await remote.evaluate(() => {
    document.onclick = null;
    window.log = [];
    document.body.innerHTML = '<button style="position:fixed;inset:0">New action</button>';
    document.querySelector("button").onclick = () => log.push("click");
  });
  await remote.setViewportSize({width,height});
  await page.waitForFunction(w => document.querySelector("#desktop-browser-frame").naturalWidth === w, width, {timeout:5000});
  await page.mouse.up();
  await drained(page);
  const cancelled = await remote.evaluate(() => log.slice());
  await page.mouse.click(x,y);
  await drained(page);
  const after = await remote.evaluate(() => log.slice());
  console.log("resize gesture", {cancelled, after});
  assert.deepEqual(cancelled, []);
  assert.deepEqual(after, ["click"]);
}

// An external host operation has no optimistic panel selection. A stale
// fallback response must not bring the previous page back to the front.
async function checkHostSwitch(page, remote, scope, grant, tab, x, y) {
  const original = await page.locator("[data-browser-tab][aria-pressed=true]").getAttribute("data-browser-tab");
  const url = remote.url()+"?host-switch";
  await remote.evaluate(() => { window.oldClicks = 0; document.onclick = () => oldClicks++; });
  const activated = [];
  page.on("request", request => {
    if (request.url().endsWith("/activate")) activated.push(request.url().split("/").at(-2));
  });
  await page.mouse.move(x,y);
  await page.mouse.down();
  const nextID = await page.evaluate(async ({grant,url}) => (await client.openTaskBrowserTab(grant,url)).tab.id, {grant,url});
  const next = [...scope.tabs.values()].find(t => t.page.url() === url);
  assert.ok(next);
  await next.page.evaluate(() => { window.nextClicks = 0; document.onclick = () => nextClicks++; flag.style.background = "lime"; });
  await waitUntil(() => !tab.view && next.view, "host switch followed without a panel click");
  await page.waitForFunction(id => document.querySelector('[data-browser-tab="'+id+'"]')?.getAttribute("aria-pressed") === "true"
    && document.querySelector("#desktop-browser-frame")?.naturalWidth > 0 && stats.last === "green", nextID, {timeout:5000});
  await page.mouse.up();
  await drained(page);
  assert.equal(await remote.evaluate(() => oldClicks),0);
  assert.equal(await next.page.evaluate(() => nextClicks),0);
  assert.ok(!activated.includes(original));
  assert.equal(scope.activeTabId, next.id);
  await page.mouse.click(x,y);
  await next.page.waitForFunction(() => nextClicks === 1,null,{timeout:3000});
  console.log("host switch, old gesture and automatic reactivation blocked");

  await page.locator('[data-browser-tab="'+original+'"]').click();
  await waitUntil(() => !next.view && tab.view, "explicit owner selection restored");
  // Image dimensions can appear before the first animation frame. Require
  // the original page's marker to have actually replaced the green one.
  await page.waitForFunction(() => document.querySelector("#desktop-browser-frame")?.naturalWidth > 0 && stats.last === "red");
  await page.mouse.click(x,y);
  await remote.waitForFunction(() => oldClicks === 1,null,{timeout:3000});
  assert.equal(await next.page.evaluate(() => nextClicks),1);
  assert.equal(scope.activeTabId, tab.id);
  console.log("panel switch, new selection clickable exactly once");
}

// Hold replacement decoding while a synthetic key or an iframe press is
// pending. Observe owner pixels, wire dispatch and actual target events.
async function checkUnseen(page, remote, tab, x, y, mode) {
  const child = mode.startsWith("iframe");
  const http = mode.endsWith("-http");
  await page.evaluate(() => {
    window.attempts = [];
    const post = client.ownerBrowserAction.bind(client);
    client.ownerBrowserAction = async (...args) => {
      const entry = ["http",args[2].kind,args[5]];
      attempts.push(entry);
      try {
        const result = await post(...args);
        entry.push(200);
        return result;
      } catch (error) {
        entry.push(error.status);
        throw error;
      }
    };
    if (!window.WebSocket) return;
    const send = WebSocket.prototype.send;
    WebSocket.prototype.send = function(raw) {
      const msg = JSON.parse(raw);
      if (msg.type === "input") attempts.push(["ws",msg.action.kind,msg.documentEpoch]);
      return send.call(this,raw);
    };
  });
  let target = remote;
  if (child) {
    await remote.evaluate(() => {
      document.onclick = null;
      document.body.innerHTML = '<iframe style="position:fixed;inset:0;width:100vw;height:100vh;border:0"></iframe>';
      document.querySelector("iframe").src = "/?child";
    });
    await remote.waitForFunction(() => document.querySelector("iframe").contentDocument?.querySelector("#flag"));
    target = remote.frames().find(f => f.parentFrame());
  }
  const setup = color => target.evaluate(color => {
    document.onclick = null;
    document.body.innerHTML = '<button style="position:fixed;inset:0">Target</button><input id="entry" style="position:fixed;bottom:0">';
    document.querySelector("button").style.background = color;
    window.hits = [];
    document.querySelector("button").onclick = () => hits.push("click");
    entry.oninput = e => hits.push(e.data);
    entry.focus({preventScroll:true});
  },color);
  await setup("blue");
  await page.waitForFunction(() => stats.last === "scroll0", null, {timeout:5000});
  if (child) {
    await page.mouse.move(x,y);
    await page.mouse.down();
    assert.ok(await page.evaluate(() => document.querySelector("#desktop-browser-stage").hasPointerCapture(1)));
  }
  await page.evaluate(() => {
    const original = Image.prototype.decode;
    const gate = new Promise(resolve => window.unblock = resolve);
    Image.prototype.decode = async function() {
      await original.call(this);
      window.decodePending = true;
      await gate;
    };
  });
  if (child) await target.evaluate(() => location.reload()).then(() => target.waitForSelector("#flag"));
  else await remote.reload();
  await setup("lime");
  await page.waitForFunction(() => window.decodePending, null, {timeout:5000});
  const before = await page.evaluate(() => {
    const img = document.querySelector("#desktop-browser-frame");
    return [stats.last,img && !img.hidden && img.naturalWidth > 0,panelHandle.inputBacklog()];
  });
  if (child) {
    await page.mouse.up();
    await pasteText(page,"unseen");
    assert.match(await page.locator("#desktop-browser-control-hint").innerText(),/输入已暂停|输入未发送/);
  } else await page.keyboard.press("q");
  await drained(page);
  const unseen = await target.evaluate(() => hits.slice());
  const trace = await page.evaluate(() => [attempts,panelHandle.inputBacklog()]);
  console.log("blocked decode",JSON.stringify({mode,before,trace,unseen}));
  await page.evaluate(() => unblock());
  await page.waitForFunction(() => stats.last === "green",null,{timeout:5000});
  if (child) await page.mouse.click(x,y);
  else await page.keyboard.press("w");
  await drained(page);
  const after = await target.evaluate(() => hits.slice());
  console.log("after paint",JSON.stringify({mode,after,attempts:await page.evaluate(() => attempts)}));
  assert.equal(before[0],"scroll0");
  assert.equal(before[1],true);
  assert.deepEqual(trace[0],[]);
  assert.deepEqual(unseen,[]);
  assert.deepEqual(after,[child?"click":"w"]);
  if (http) assert.ok(!tab.view);
}

// Fixture setup can change focus without any user input. Require the
// actual image of the newly focused field before starting a legal paste.
async function showPasteField(page,remote,marker="scroll0") {
  await remote.evaluate(marker=>{
    document.body.style.paddingTop="115px";
    document.body.style.background=marker==="scroll0"?"blue":"red";
  },marker);
  await waitForPasteFrame(page,marker);
}

// The image can change before the panel acknowledges the binding. Measure
// both milestones against the same deadline, including after navigation.
async function waitForPasteFrame(page,marker) {
  const start=Date.now();
  await page.waitForFunction(marker=>stats.last===marker,marker,{timeout:5000});
  const atColor=await page.evaluate(()=>editorMeter.target);
  const colorMs=Date.now()-start;
  try {
    await page.waitForFunction(marker=>stats.last===marker && boundImage() && editorMeter.target>0,
      marker,{timeout:Math.max(1,5000-colorMs)});
  } finally {
    console.log("paste frame",JSON.stringify({marker,atColor,colorMs,ms:Date.now()-start,
      meter:await page.evaluate(()=>editorMeter)}));
  }
}

async function pasteText(page, text) {
  await page.evaluate(text => {
    const data = new DataTransfer();
    data.setData("text/plain",text);
    const sink = document.querySelector("#desktop-browser-input");
    sink.focus();
    sink.dispatchEvent(new ClipboardEvent("paste",{clipboardData:data,bubbles:true,cancelable:true}));
  },text);
}


// Withhold the receipt only after the first real chunk has executed.
// Both the rest of the paste and a following key must stay cancellable.
async function checkPasteTargets(page, remote, scope, grant) {
  assert.ok(!scope.window,"run paste-targets in an exclusive session");
  const http = process.env.AHA2_VIEW_CHECKS.endsWith("-http");
  await page.evaluate(http => {
    window.sentChunks = 0;
    if (http) {
      const post = client.ownerBrowserAction.bind(client);
      client.ownerBrowserAction = async (...args) => {
        const result = await post(...args);
        if (args[2].kind === "paste_chunk") {
          sentChunks++;
          await new Promise(resolve=>window.releaseChunk=resolve);
        }
        return result;
      };
    } else {
      window.holdPaste = true;
    }
  },http);
  const start = async target => {
    await target.evaluate(()=>{
      document.body.innerHTML = '<textarea id="editor"></textarea>';
      editor.focus();
    });
    await showPasteField(page,target);
    await page.evaluate(()=>window.releaseChunk=null);
    await pasteText(page,"x".repeat(4095)+"\n"+"y".repeat(1024));
    await page.waitForFunction(()=>!!window.releaseChunk,null,{timeout:3000});
    await page.keyboard.press("q");
    const backlog = await page.evaluate(()=>panelHandle.inputBacklog());
    console.log("held paste receipt",JSON.stringify(backlog));
    assert.deepEqual(backlog,{queued:2,http:http?1:0,unconfirmed:http?0:1});
    assert.equal(await target.inputValue("#editor"),"x".repeat(4095)+"\n");
  };
  await start(remote);
  // Leave one slot. A two-part paste must be rejected in full before
  // sending its prefix, without replacing any of the earlier inputs.
  await page.evaluate(()=>{
    const sink = document.querySelector("#desktop-browser-input");
    for (let i=0;i<61;i++) sink.dispatchEvent(new KeyboardEvent("keydown",{key:"a"}));
  });
  assert.equal((await page.evaluate(()=>panelHandle.inputBacklog())).queued,63);
  await pasteText(page,"p".repeat(4097));
  assert.equal((await page.evaluate(()=>panelHandle.inputBacklog())).queued,63);
  assert.match(await page.locator("#desktop-browser-control-hint").innerText(),/粘贴未发送/);
  console.log("63 pending, two-chunk paste rejected before dispatch");
  const url = remote.url()+"?paste-second";
  const id = await page.evaluate(async ({grant,url}) => (await client.openTaskBrowserTab(grant,url)).tab.id,{grant,url});
  const other = [...scope.tabs.values()].find(t=>t.page.url()===url);
  await other.page.evaluate(()=>{flag.style.background="lime";window.writes=0;document.oninput=()=>writes++;});
  await page.locator('[data-browser-tab="'+id+'"]').evaluate(button=>button.click());
  await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
  await page.evaluate(()=>releaseChunk());
  await drained(page);
  assert.equal(await other.page.evaluate(()=>writes),0);
  assert.equal(await remote.inputValue("#editor"),"x".repeat(4095)+"\n");
  assert.equal(await page.evaluate(()=>sentChunks),1);
  // A switch can display an HTTP preview while the socket backs off.
  // Gate the next WS receipt only after the new tab has a confirmed frame.
  if (!http) await page.waitForFunction(()=>wheels.view >= 2,null,{timeout:5000});
  await start(other.page);
  await page.evaluate(grant=>client.releaseTaskBrowserGrant(grant),grant);
  await page.waitForFunction(()=>!document.querySelector("#desktop-browser-frame")?.naturalWidth);
  await page.evaluate(()=>releaseChunk());
  await drained(page);
  assert.equal(await page.evaluate(()=>sentChunks),2);
  assert.equal(await other.page.inputValue("#editor"),"x".repeat(4095)+"\n");
  console.log("paste switch and revoke, one chunk each, no suffix or queued key");
}

// The first digit is visible. A page handler focuses the second cell and
// covers it during the same paste, before the next host edit can begin.
async function checkCoveredCell(page,remote) {
  await remote.evaluate(()=>{
    document.body.innerHTML='<input maxlength="1" style="width:42px">'.repeat(6);
    window.boxes=[...document.querySelectorAll("input")];
    window.edits=0;
    boxes.forEach((field,i)=>field.oninput=()=>{
      edits++;
      boxes[i+1]?.focus();
      if (edits!==1) return;
      const r=boxes[1].getBoundingClientRect();
      window.veil=document.createElement("div");
      veil.style.cssText="position:fixed;pointer-events:none;background:magenta;inset:0;left="+r.left+"px";
      document.body.append(veil);
    });
    boxes[0].focus();
  });
  await showPasteField(page,remote);
  await pasteText(page,"ABCDEF");
  await drained(page);
  const state=()=>remote.evaluate(()=>[boxes.map(el=>el.value).join(""),edits,boxes.indexOf(document.activeElement)]);
  const blocked=await state();
  const meter=await page.evaluate(()=>editorMeter);
  console.log("covered cell",JSON.stringify({blocked,meter}));
  assert.deepEqual(blocked,["A",1,1]);
  assert.equal(meter.sent,1);
  await remote.evaluate(()=>{
    veil.remove();
    boxes[0].value="";
    boxes[0].focus();
    document.body.style.background="lime";
  });
  await waitForPasteFrame(page,"green");
  assert.deepEqual(await state(),["",1,0]);
  await pasteText(page,"UVWXYZ");
  await drained(page);
  assert.deepEqual(await state(),["UVWXYZ",7,5]);
}

async function checkCells(page, remote, early) {
  const setup = navigate => remote.evaluate(({navigate,early}) => {
    document.body.innerHTML = '<input maxlength="1">'.repeat(6);
    const cells = [...document.querySelectorAll("input")];
    window.edits = 0;
    cells.forEach((cell,index) => cell.oninput = () => {
      edits++;
      if (navigate) location.href = "/?paste-destination";
      else cells[index+1]?.focus();
    });
    if (navigate || !early) cells[0].focus();
  },{navigate,early});
  await setup(false);
  if (early) {
    // Display the blue page with no focused field. Hold the newly focused
    // picture at decode, and actually try a paste during that interval.
    await remote.evaluate(()=>{document.body.style.paddingTop="115px";document.body.style.background="blue";});
    await page.waitForFunction(()=>stats.last==="scroll0" && boundImage() && editorMeter.target===0,null,{timeout:5000});
    await page.evaluate(()=>{
      const decode=Image.prototype.decode;
      const gate=new Promise(resolve=>window.releaseFocus=resolve);
      Image.prototype.decode=async function(){await decode.call(this);window.pendingFocus=true;await gate;};
    });
    await remote.evaluate(()=>document.querySelector("input").focus());
    await page.waitForFunction(()=>window.pendingFocus,null,{timeout:5000});
    await pasteText(page,"UVWXYZ");
    await drained(page);
    const state=await page.evaluate(()=>editorMeter);
    console.log("cells early",JSON.stringify(state));
    assert.deepEqual([state.target,state.sent,await remote.evaluate(()=>edits)],[0,0,0]);
    assert.match(await page.locator("#desktop-browser-control-hint").innerText(),/粘贴未发送|画面|输入未发送/);
    await page.evaluate(()=>releaseFocus());
  }
  await showPasteField(page,remote);
  const shown=await page.evaluate(()=>editorMeter.target);
  assert.equal(await remote.evaluate(()=>edits),0);
  await pasteText(page,"ABCDEF");
  await drained(page);
  const actual = await remote.evaluate(()=>[...Array.from(document.querySelectorAll("input"), el=>el.value),edits]);
  const first=await page.evaluate(()=>editorMeter);
  console.log("cells",JSON.stringify({shown,first,actual}));
  assert.deepEqual([first.sent,first.firstTarget],[1,shown]);
  assert.deepEqual(actual,["A","B","C","D","E","F",6]);
  await setup(true);
  await showPasteField(page,remote,"red");
  const nav = remote.waitForURL("**/?paste-destination");
  await pasteText(page,"ABCDEF");
  await nav.catch(async error=>{
    console.log("cell notices",await page.evaluate(()=>notices.length));
    throw error;
  });
  console.log("cells destination before paint", (await remote.inputValue("#b")).length);
  assert.equal(await remote.inputValue("#b"),"");
  await waitForPasteFrame(page,"green");
  await drained(page);
  assert.equal(await remote.inputValue("#b"),"");
  await page.keyboard.press("w");
  await drained(page);
  const key=await page.evaluate(()=>editorMeter);
  console.log("cells destination input",JSON.stringify({key,value:await remote.inputValue("#b")}));
  assert.equal(key.newKeys,1);
  assert.equal(await remote.inputValue("#b"),"w");
  console.log("cells navigation, no suffix, next key once");
}

async function checkChurn(page, remote) {
  await remote.evaluate(()=>{
    document.body.innerHTML = '<input id="parentField"><iframe src="/?child"></iframe>';
    parentField.focus();
    const frame = document.querySelector("iframe");
    window.changes = 0;
    frame.onload = () => changes++;
    window.refreshTimer = setInterval(()=>frame.src="/?child",100);
  });
  await remote.waitForFunction(()=>changes>=2);
  const keys = "abcdefghijklmnopqrstuvwxyz0123456789abcd";
  const start = performance.now();
  for (const [i,key] of [...keys].entries()) {
    await page.keyboard.press(key);
    await sleep(Math.max(0,start+(i+1)*50-performance.now()));
  }
  const sample = await remote.evaluate(()=>{
    clearInterval(refreshTimer);
    document.body.style.background="lime";
    return {changes,received:parentField.value.length,focused:document.activeElement===parentField};
  });
  await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
  await drained(page);
  const before = await remote.inputValue("#parentField");
  const notices = await page.evaluate(()=>window.notices.filter(s=>/画面|输入|操作/.test(s)));
  console.log("parent keys",JSON.stringify({...sample,sent:keys.length,final:before.length,notices}));
  assert.ok(sample.focused && sample.changes>=3);
  await page.keyboard.press("z");
  await drained(page);
  assert.equal(await remote.inputValue("#parentField"),before+"z");
  if (before !== keys) assert.ok(notices.length,"partial input must be reported");
  let at = 0;
  for (const char of before) {
    at = keys.indexOf(char,at);
    assert.ok(at >= 0,"input repeated or reordered");
    at++;
  }
  console.log("parent input recovered once after last paint");
}

async function checkMultiline(page, remote, tab) {
  const http = process.env.AHA2_VIEW_CHECKS === "multiline-http";
  assert.equal(Boolean(tab.view), !http);
  await remote.evaluate(() => {
    document.body.innerHTML = '<textarea id="editor"></textarea>';
    window.enters = 0;
    editor.onkeydown = event => { if (event.key === "Enter") enters++; };
    editor.focus();
  });
  await showPasteField(page,remote);
  const lines = Array.from({length:40}, (_,i)=>String(i).padStart(5,"0")).join("\n");
  assert.equal(Buffer.byteLength(lines),239);
  for (const text of [lines, "汉字🌊".repeat(821)+"abcdefg", "标题\r\n\r\n" + "汉字🌊".repeat(821) + "a\n", "\n"]) {
    await remote.evaluate(() => { editor.value = ""; editor.focus(); });
    await pasteText(page,text);
    await page.keyboard.press("z");
    await drained(page);
    const expected = text.replace(/\r\n?/g,"\n")+"z";
    const result = await remote.evaluate(()=>({value:editor.value,enters}));
    console.log("multiline",JSON.stringify({http,bytes:Buffer.byteLength(text),lines:expected.split("\n").length,
      pasteBytes:Buffer.byteLength(result.value.slice(0,-1)),same:result.value===expected,enters:result.enters,
      overload:await page.evaluate(()=>notices.some(msg=>msg.includes("操作太频繁")))}));
    assert.equal(result.value,expected);
    assert.equal(result.enters,0);
  }
  await page.keyboard.press("Enter");
  await drained(page);
  assert.deepEqual(await remote.evaluate(()=>[editor.value,enters]),["\nz\n",1]);
  assert.equal(await page.evaluate(()=>notices.some(msg=>msg.includes("操作太频繁"))),false);
  console.log("explicit Enter once");
}

async function checkPaste(page, remote) {
  const send = text => pasteText(page,text);
  await remote.evaluate(() => {
    document.body.innerHTML = '<input id="a">';
    a.focus();
    sessionStorage.setItem("a-count","0");
    a.oninput = () => {
      sessionStorage.setItem("a-count",String(a.value.length));
      location.href = "/?paste-destination";
    };
  });
  await showPasteField(page,remote);
  const navigated = remote.waitForURL("**/?paste-destination");
  const length = process.env.AHA2_VIEW_CHECKS.startsWith("paste-long") ? 8192 : 160;
  await send("x".repeat(length));
  await navigated;
  await remote.waitForFunction(() => document.activeElement === document.querySelector("#b"));
  await waitForPasteFrame(page,"green");
  await drained(page);
  // Give an old per-character sender time to finish, including after close.
  await remote.waitForFunction(() => Date.now() - window.lastEdit >= 400);
  const counts = await remote.evaluate(() => [Number(sessionStorage.getItem("a-count")), b.value.length]);
  console.log("paste A/B character counts", JSON.stringify(counts));
  assert.equal(counts[0],Math.min(4096,length));
  assert.equal(counts[1],0);
  const sample = "正常粘贴".repeat(40);
  await send(sample);
  await remote.waitForFunction(n => b.value.length >= n,sample.length,{timeout:3000});
  await page.evaluate(() => {
    const sink = document.querySelector("#desktop-browser-input");
    sink.dispatchEvent(new CompositionEvent("compositionstart"));
    sink.dispatchEvent(new CompositionEvent("compositionend",{data:"中文"}));
    sink.dispatchEvent(new InputEvent("input",{data:"中文"}));
  });
  await drained(page);
  assert.equal(await remote.inputValue("#b"), sample+"中文");
  console.log("fresh paste and IME counts",sample.length,2);
}

async function checkResume(page, remote, scope, grant, tab, cold = false) {
  const original = await page.locator("[data-browser-tab][aria-pressed=true]").getAttribute("data-browser-tab");
  const activated = [], frameErrors = [];
  page.on("request", request => {
    if (request.url().endsWith("/activate")) activated.push(request.url().split("/").at(-2));
  });
  page.on("response", response => {
    if (response.url().endsWith("/frame") && !response.ok()) frameErrors.push(response.status());
  });
  await remote.evaluate(() => {window.oldHits=0; document.onclick=()=>oldHits++;});
  const painted = await page.evaluate(() => {
    const count = stats.frames;
    panelHandle.pause();
    return count;
  });
  console.log("before resume", {cold,painted});
  assert.equal(painted === 0,cold);
  if (cold) await page.evaluate(()=>restoreDecode());
  await waitUntil(() => !tab.view, "pause");
  const switchedWhilePaused = process.env.AHA2_VIEW_CHECKS.startsWith("resume-paused");
  const http = process.env.AHA2_VIEW_CHECKS.endsWith("-http");
  if (!switchedWhilePaused) {
    await page.evaluate(() => {
      const original = Image.prototype.decode;
      Image.prototype.decode = async function() {
        Image.prototype.decode = original;
        await original.call(this);
        await new Promise(resolve => window.finishResume = resolve);
      };
      panelHandle.resume();
    });
    await page.waitForFunction(() => !!window.finishResume);
  }
  const url = remote.url()+"?switched-during-resume";
  const next = await page.evaluate(async ({grant,url}) => (await client.openTaskBrowserTab(grant,url)).tab.id, {grant,url});
  const other = [...scope.tabs.values()].find(t => t.page.url() === url);
  await other.page.evaluate(() => {window.newHits=0; document.onclick=()=>newHits++; flag.style.background="lime";});
  assert.equal(scope.activeTabId,other.id);
  if (switchedWhilePaused) await page.evaluate(()=>panelHandle.resume());
  await waitUntil(async () => activated.includes(original) ||
    (http ? await page.evaluate(()=>stats.last==="green") : Boolean(other.view)), "selection after host switch");
  if (!switchedWhilePaused) await page.evaluate(() => finishResume());
  console.log("resume selection", JSON.stringify({cold,frameErrors,autoActivateA:activated.filter(id=>id===original).length,
    active:scope.activeTabId===other.id?"B":"A"}));
  assert.ok(!activated.includes(original));
  assert.equal(scope.activeTabId,other.id);
  await page.waitForFunction(id => document.querySelector('[data-browser-tab="'+id+'"]')?.getAttribute("aria-pressed")==="true"
    && document.querySelector("#desktop-browser-frame")?.naturalWidth > 0 && stats.last==="green",next,{timeout:5000});
  if (await page.locator("#desktop-browser-control-toggle").getAttribute("aria-pressed") !== "true")
    await page.locator("#desktop-browser-control-toggle").click();
  await page.locator("#desktop-browser-frame").click({force:true});
  await drained(page);
  const hits = [await remote.evaluate(()=>oldHits),await other.page.evaluate(()=>newHits)];
  console.log("resume A/B clicks",hits);
  assert.ok(!activated.includes(original));
  assert.equal(scope.activeTabId,other.id);
  assert.deepEqual(hits,[0,1]);
  await page.locator('[data-browser-tab="'+original+'"]').click();
  await waitUntil(()=>scope.activeTabId === tab.id && (http || tab.view),"explicit selection");
  assert.equal(activated.filter(id=>id===original).length,1);
  await page.waitForFunction(()=>stats.last==="red",null,{timeout:5000});
  await page.locator("#desktop-browser-frame").click({force:true});
  await drained(page);
  const explicit = [await remote.evaluate(()=>oldHits),await other.page.evaluate(()=>newHits)];
  console.log("explicit A, cumulative A/B clicks",explicit);
  assert.deepEqual(explicit,[1,1]);
}

async function checkRestore(page, remote, grant, x, y) {
  await remote.evaluate(() => { window.clicked = 0; document.onclick = () => clicked++; });
  const a = await page.locator("[data-browser-tab][aria-pressed=true]").getAttribute("data-browser-tab");
  await page.evaluate(() => {
    const api = client.ownerBrowserAction.bind(client);
    client.ownerBrowserAction = async (...args) => {
      if (args[2].kind === "click" && !window.pendingClick) {
        window.pendingClick = args[5];
        await new Promise(resolve => window.sendOld = resolve);
      }
      return api(...args);
    };
  });
  await page.mouse.click(x,y);
  await page.waitForFunction(() => !!window.sendOld);
  await page.evaluate(async ({grant,url}) => {
    const b = (await client.openTaskBrowserTab(grant,url)).tab.id;
    await client.closeTaskBrowserTab(grant,b);
  },{grant,url:remote.url()+"?temp"});
  await page.evaluate(() => sendOld());
  await drained(page);
  const afterClose = await remote.evaluate(() => clicked);
  const epochs = await page.evaluate(async ({grant,a}) => {
    const frame = await client.browserTabFrame(grant,a);
    return [pendingClick,frame.documentEpoch];
  },{grant,a});
  console.log("restored A",JSON.stringify({epochs,afterClose}));
  assert.equal(afterClose,0);
  assert.ok(epochs[1] > epochs[0]);
  // The old red bitmap is still present until the next HTTP frame is painted.
  await remote.evaluate(() => flag.style.background = "blue");
  await page.waitForFunction(() => stats.last === "scroll0",null,{timeout:5000});
  await page.mouse.click(x,y);
  await remote.waitForFunction(() => clicked === 1,null,{timeout:3000});
  await drained(page);
  assert.equal(await remote.evaluate(() => clicked),1);
  console.log("restored A fresh clicks",1);
}

// Let the fallback JPEG finish only after a new document has been painted
// over a fresh socket. Waiting for the HTTP loop to retry would deadlock.
async function checkLateFrame(page, remote, tab) {
  const http = process.env.AHA2_VIEW_CHECKS === "late-frame-http";
  const old = tab.view;
  assert.equal(!!old,!http);
  const capture = remote.screenshot.bind(remote);
  let release, held = false, returned = false;
  const gate = new Promise(resolve => release = resolve);
  remote.captureHook = async (format,read) => {
    const data = await read();
    if (format === "jpeg" && !held) {
      held = true;
      await gate;
      returned = true;
    }
    return data;
  };
  remote.screenshot = options => remote.captureHook(options.type,()=>capture(options));
  try {
    old?.close();
    await waitUntil(() => held, "HTTP screenshot in flight");
    await remote.reload();
    await remote.evaluate(() => {
      flag.style.background = "lime";
      window.keys = [];
      document.onkeydown = e => keys.push(e.key);
    });
    await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
    if (http) assert.ok(!tab.view);
    else assert.ok(tab.view && tab.view !== old);
    assert.equal(returned,false);
  } finally {
    release();
  }
  await waitUntil(() => returned,"late JPEG returned");
  await page.keyboard.press("w");
  await drained(page);
  assert.equal(await page.evaluate(()=>stats.last),"green");
  assert.deepEqual(await remote.evaluate(()=>keys),["w"]);
  console.log(http ? "HTTP recovery" : "new socket","painted before late HTTP frame, next key once");
}

// Hold the actual host writer. A key accepted on the old image must fail
// the document check even if the socket stays open over child navigation.
async function checkQueuedKey(page, remote, scope) {
  await remote.evaluate(()=>{
    document.body.innerHTML='<iframe style="position:fixed;inset:0;width:100vw;height:100vh;border:0" src="/?child"></iframe>';
  });
  await remote.waitForFunction(()=>document.querySelector("iframe").contentDocument?.querySelector("#flag"));
  const child = remote.frames().find(f=>f.parentFrame());
  const setup = color => child.evaluate(color=>{
    document.body.innerHTML='<input id="entry" style="position:fixed;bottom:0">';
    document.body.style.background=color;
    window.keys=[];
    entry.oninput=e=>keys.push(e.data);
    entry.focus();
  },color);
  await setup("blue");
  await page.waitForFunction(()=>stats.last==="scroll0",null,{timeout:5000});
  let release;
  const gate = new Promise(resolve=>release=resolve);
  const slot = scope.inputSlot;
  const blocked = slot.run(()=>gate);
  const run = slot.run;
  let waiting = false;
  slot.run = function(fn) {
    waiting = true;
    return run.call(this,fn);
  };
  try {
    await page.keyboard.press("q");
    await page.waitForFunction(http=>{
      const backlog=panelHandle.inputBacklog();
      return http ? backlog.http===1 : backlog.unconfirmed===1;
    },process.env.AHA2_VIEW_CHECKS==="queued-key-http",{timeout:3000});
    await waitUntil(()=>waiting,"host input arrived behind gate");
    await child.evaluate(()=>location.reload());
    await child.waitForSelector("#flag");
    await setup("lime");
    await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
  } finally {
    slot.run = run;
    release();
    await blocked;
  }
  await drained(page);
  assert.deepEqual(await child.evaluate(()=>keys),[]);
  await page.keyboard.press("w");
  await drained(page);
  const keys=await child.evaluate(()=>keys);
  console.log("queued q then new w, target received",keys);
  assert.deepEqual(keys,["w"]);
}

// Inject one optional PNG timeout. The live session must keep publishing
// native updates, then deliver the next lossless still on the same stream.
async function checkStillTimeout(page, remote, tab) {
  const view = tab.view;
  assert.ok(view);
  const capture = remote.screenshot.bind(remote);
  let failed = false;
  remote.captureHook = async (format,read) => {
    if (format === "png" && !failed) {
      failed = true;
      throw Object.assign(new Error("synthetic still timeout"),{name:"TimeoutError"});
    }
    return read();
  };
  remote.screenshot = options => remote.captureHook(options.type,()=>capture(options));
  await remote.evaluate(()=>flag.style.background="blue");
  await waitUntil(()=>failed,"one failed still");
  await remote.evaluate(()=>flag.style.background="lime");
  await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
  await waitUntil(()=>lastWire.png,"next PNG");
  assert.ok(tab.view === view && view.active());
  console.log("optional PNG failed, live frame and next PNG on original stream");
}

// Hold the first replacement image. The old image still identifies the
// parent field, but never a replacement node or a newly focused child.
async function checkParent(page, remote, mode) {
  await remote.evaluate(()=>{
    document.body.innerHTML = '<input id="field" style="position:fixed;top:120px;left:8px"><iframe style="position:fixed;left:40%;top:140px" src="/?child"></iframe><div id="flag" style="background:blue"></div>';
    window.clicks = 0;
    document.onclick = ()=>clicks++;
    window.changes = 0;
    const child = document.querySelector("iframe");
    child.onload=()=>changes++;
    field.focus();
  });
  await remote.waitForFunction(()=>changes>0 && document.activeElement===field);
  await page.waitForFunction(()=>stats.last==="scroll0",null,{timeout:5000});
  if (mode==="parent") {
    await remote.evaluate(()=>{
      const frame=document.querySelector("iframe");
      window.timer=setInterval(()=>frame.src="/?child",100);
    });
    await remote.waitForFunction(()=>changes>=3);
    const text = "abcdefghijklmnopqrstuvwxyz0123456789abcd";
    const start = performance.now();
    for (const [i,key] of [...text].entries()) {
      await page.keyboard.press(key);
      await sleep(Math.max(0,start+(i+1)*50-performance.now()));
    }
    const sample = await remote.evaluate(()=>{
      clearInterval(timer);
      flag.style.background="lime";
      return {changes,focused:document.activeElement===field,received:field.value.length};
    });
    await drained(page);
    const value=await remote.inputValue("#field");
    console.log("target proof",mode,JSON.stringify({...sample,final:value.length,exact:value===text}));
    assert.ok(sample.focused && sample.changes>=18);
    assert.equal(value,text);
    await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
    await page.keyboard.press("z");
    await drained(page);
    assert.equal(await remote.inputValue("#field"),text+"z");
    return;
  }
  await page.evaluate(()=>{
    const decode=Image.prototype.decode;
    const gate=new Promise(resolve=>window.releaseImage=resolve);
    Image.prototype.decode=async function(){await decode.call(this);await gate;};
  });
  await remote.evaluate(mode=>{
    if(mode==="replace") {
      const next=field.cloneNode();
      field.replaceWith(next);
      next.focus();
    } else {
      const doc=document.querySelector("iframe").contentDocument;
      doc.body.innerHTML='<input id="replacement">';
      doc.querySelector("input").focus();
    }
    flag.style.background="lime";
  },mode);
  await page.keyboard.press("q");
  await drained(page);
  const values=()=>remote.evaluate(()=>[field.value,document.querySelector("iframe").contentDocument.querySelector("input")?.value || ""]);
  const old=await values();
  console.log("target proof",mode,"unseen",JSON.stringify(old));
  assert.deepEqual(old,["",""]);
  await page.evaluate(()=>releaseImage());
  await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
  await page.keyboard.press("w");
  await drained(page);
  assert.deepEqual(await values(),mode==="replace"?["w",""]:["","w"]);
  console.log("target proof",mode,"fresh key once");
}

// The editor binding is valid only for characters. Reload the child while
// the held pointer is over it, with the parent input remaining focused.
async function checkParentClicks(page, remote, x, y) {
  await remote.evaluate(()=>{
    document.body.innerHTML='<div id="flag" style="background:blue"></div><input id="field" style="position:fixed;left:20px;top:110px"><iframe style="position:fixed;inset:25%;width:50%;height:50%" src="/?child"></iframe>';
    window.parentClicks=0;
    document.onclick=()=>parentClicks++;
    field.focus();
  });
  await remote.waitForFunction(()=>document.querySelector("iframe").contentDocument?.querySelector("#flag"));
  const child=remote.frames().find(f=>f.parentFrame());
  await page.waitForFunction(()=>stats.last==="scroll0",null,{timeout:5000});
  await page.mouse.move(x,y);
  await page.mouse.down();
  assert.ok(await page.evaluate(()=>document.querySelector("#desktop-browser-stage").hasPointerCapture(1)));
  await page.evaluate(()=>{
    const decode=Image.prototype.decode;
    const gate=new Promise(resolve=>window.releaseChild=resolve);
    Image.prototype.decode=async function(){await decode.call(this);await gate;};
  });
  await child.evaluate(()=>location.reload());
  await child.waitForSelector("#flag");
  await child.evaluate(()=>{
    document.body.innerHTML='<button style="position:fixed;inset:0">New</button>';
    window.childClicks=0;
    document.onclick=()=>childClicks++;
  });
  await remote.evaluate(()=>flag.style.background="lime");
  assert.ok(await remote.evaluate(()=>document.activeElement===field));
  await page.mouse.up();
  await drained(page);
  const hits=async()=>[await remote.evaluate(()=>parentClicks),await child.evaluate(()=>childClicks)];
  assert.deepEqual(await hits(),[0,0]);
  await page.evaluate(()=>releaseChild());
  await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
  await page.mouse.click(x,y);
  await drained(page);
  assert.deepEqual(await hits(),[0,1]);
  console.log("target proof clicks parent/child 0/0 before, 0/1 after");
}

// A second chunk is not a new clipboard gesture. A focus change after
// the first edit must not redirect it into a different field or a code.
async function checkPasteFocus(page, remote) {
  await remote.evaluate(()=>{
    document.body.innerHTML='<textarea id="a"></textarea>'+'<input maxlength="1">'.repeat(6);
    document.body.style.background="blue";
    const cells=[...document.querySelectorAll("input")];
    cells.forEach((el,i)=>el.oninput=()=>cells[i+1]?.focus());
    a.oninput=()=>cells[0].focus();
    a.focus();
  });
  await showPasteField(page,remote);
  await pasteText(page,"x".repeat(4096)+"ABCDEF");
  await drained(page);
  const counts=()=>remote.evaluate(()=>[a.value.length,...Array.from(document.querySelectorAll("input"),e=>e.value.length)]);
  const after=await counts();
  console.log("paste target lengths",JSON.stringify(after));
  assert.deepEqual(after,[4096,0,0,0,0,0,0]);
  await remote.evaluate(()=>{document.body.style.background="lime";});
  await waitForPasteFrame(page,"green");
  await pasteText(page,"ABCDEF");
  await drained(page);
  assert.deepEqual(await counts(),[4096,1,1,1,1,1,1]);
  console.log("fresh code paste once");
}

// Hold the image of form A. Change focus either in transit or while
// the first request is waiting for the host input slot.
async function checkQueuedPaste(page, remote, scope, mode) {
  const http = mode.endsWith("-http");
  const delayed = mode.startsWith("delayed");
  const numeric = mode.startsWith("number-queued");
  const short = mode.startsWith("queued-short") || numeric;
  const next = mode.startsWith("queued-next");
  const bound=mode.startsWith("queued-bound") || mode.startsWith("queued-child");
  const child=mode.startsWith("queued-child");
  let advertised=0;
  page.on("response",response=>{
    if (response.url().endsWith("/frame") && response.ok()) advertised=Number(response.headers()["x-aha2-editor"]) || 0;
  });
  await remote.evaluate(({bound,numeric})=>{
    document.body.innerHTML='<div id="flag" style="background:blue"></div><form style="margin-top:115px"><textarea id="a"></textarea></form><form><textarea id="b"></textarea></form>';
    if(numeric) {
      for (const field of document.querySelectorAll("textarea")) {
        const number=document.createElement("input");
        number.type="number";
        number.id=field.id;
        field.replaceWith(number);
      }
    }
    window.edits=[0,0];
    if (bound) {
      const frame=document.createElement("iframe");
      document.body.append(frame);
      frame.contentDocument.body.innerHTML='<textarea id="inner"></textarea>';
      frame.contentDocument.querySelector("#inner").oninput=()=>edits[1]++;
    }
    a.oninput=()=>edits[0]++;
    b.oninput=()=>edits[1]++;
    a.focus();
  },{bound,numeric});
  // A color change alone can precede the acknowledgement of the paste
  // binding. Keep the original deadline and require both before enqueue.
  await waitForPasteFrame(page,"scroll0");
  const shown=await page.evaluate(()=>editorMeter.target);
  if (bound) {
    await waitUntil(()=>http ? advertised>0 : lastWire?.editor>0,"frame with editor binding");
    console.log("focus check advertised editor",http ? advertised : lastWire.editor);
  }
  assert.equal(await remote.evaluate(()=>document.activeElement.id),"a");
  await page.evaluate(()=>{
    const decode = Image.prototype.decode;
    const hold = new Promise(resolve=>window.releasePicture=resolve);
    Image.prototype.decode = async function() { await decode.call(this); await hold; };
  });
  await page.evaluate(({http,delayed})=>{
    window.pasteWire=[];
    const track=(action,epoch)=>{
      if (!["paste","paste_chunk"].includes(action?.kind)) return false;
      pasteWire.push({kind:action.kind,part:action.part||1,epoch,target:action.pasteTarget||0});
      return delayed && action.part===1;
    };
    if (http) {
      const send=client.ownerBrowserAction.bind(client);
      client.ownerBrowserAction=async (...args)=>{
        if(track(args[2],args[5])) await new Promise(resolve=>window.dispatchPaste=resolve);
        return send(...args);
      };
    } else {
      const send=WebSocket.prototype.send;
      WebSocket.prototype.send=function(raw){
        const msg=JSON.parse(raw);
        if (msg.type==="input" && track(msg.action,msg.documentEpoch)) {
          window.dispatchPaste=()=>send.call(this,raw);
          return;
        }
        return send.call(this,raw);
      };
    }
  },{http,delayed});
  const states=()=>remote.evaluate(child=>{
    const inner=document.querySelector("iframe")?.contentDocument.querySelector("#inner");
    const focus=document.activeElement.tagName==="IFRAME" ? "inner" : document.activeElement.id;
    return {focus,lengths:[a.value.length,(child ? inner : b).value.length],edits:edits.slice()};
  },child);
  const slot=scope.inputSlot;
  const run=slot.run;
  let release,waiting=false,executing;
  const gate=new Promise(resolve=>release=resolve);
  const blocked=slot.run(()=>gate);
  slot.run=function(fn) {
    waiting=true;
    return run.call(this,async()=>{
      executing ||= await states();
      return fn();
    });
  };
  try {
    await pasteText(page,numeric ? "123" : short ? "short" : "x".repeat(4096)+"ABCDEF");
    if (delayed) await page.waitForFunction(()=>!!window.dispatchPaste,null,{timeout:3000});
    else await waitUntil(()=>waiting,"first paste part at host");
    const backlog=await page.evaluate(()=>panelHandle.inputBacklog());
    const before=await states();
    console.log("focus check queued",JSON.stringify({mode,before,backlog,wire:await page.evaluate(()=>pasteWire)}));
    assert.equal(await page.evaluate(()=>pasteWire[0]?.target),shown);
    assert.deepEqual(before,{focus:"a",lengths:[0,0],edits:[0,0]});
    assert.deepEqual(backlog,{queued:short?0:1,http:http?1:0,unconfirmed:http?0:1});
    await remote.evaluate(mode=>{
      if (mode.startsWith("queued-child")) {
        document.querySelector("iframe").contentDocument.querySelector("#inner").focus();
      } else if (mode.startsWith("queued-clone")) {
        const old=document.querySelector("#a");
        const next=old.cloneNode();
        old.replaceWith(next);
        next.oninput=()=>edits[0]++;
        next.focus();
      } else {
        b.focus();
        if (mode.startsWith("queued-roundtrip")) a.focus();
      }
      flag.style.background="lime";
    },mode);
    const visible=await page.evaluate(()=>{
      const img=document.querySelector("#desktop-browser-frame");
      return [stats.last,!!img?.naturalWidth && !img.hidden && img.src===stats.src];
    });
    assert.deepEqual(visible,["scroll0",true]);
    if (next) {
      await page.evaluate(()=>releasePicture());
      await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
      await pasteText(page,numeric ? "456" : "中文恢复");
      assert.deepEqual((await states()).lengths,[0,0]);
    }
    if (delayed) {
      assert.equal(waiting,false);
      await page.evaluate(()=>dispatchPaste());
      await waitUntil(()=>waiting,"delayed first paste part at host");
    }
  } finally {
    slot.run=run;
    release();
    await blocked;
  }
  await drained(page);
  const after=await states();
  const sameID = mode.startsWith("queued-clone") || mode.startsWith("queued-roundtrip");
  const focus = child ? "inner" : sameID ? "a" : "b";
  console.log("focus check dispatched",JSON.stringify({executing,after,wire:await page.evaluate(()=>pasteWire)}));
  if (!next) {
    await page.evaluate(()=>releasePicture());
    await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
    await pasteText(page,numeric ? "456" : "中文恢复");
  }
  await drained(page);
  const fresh=await states();
  console.log("focus check fresh",JSON.stringify(fresh));
  assert.deepEqual(executing,{focus,lengths:[0,0],edits:[0,0]});
  if (!next) assert.deepEqual(after,{focus,lengths:[0,0],edits:[0,0]});
  const wire=await page.evaluate(()=>pasteWire);
  assert.equal(wire.length,2,"only the rejected first request and the fresh paste may be sent");
  assert.ok(wire[0].target && wire[1].target && wire[0].target!==wire[1].target);
  const destination=child ? remote.frames().find(f=>f.parentFrame()) : remote;
  assert.equal(await destination.inputValue("#"+focus),numeric ? "456" : "中文恢复");
  assert.deepEqual(fresh.edits,focus==="a"?[1,0]:[0,1]);
}

async function checkShadowPaste(page, remote, nested) {
  await remote.evaluate(nested=>{
    document.body.innerHTML='<div id="flag" style="background:blue"></div><div id="host" style="margin-top:115px"></div>';
    let root=document.querySelector("#host").attachShadow({mode:"open"});
    if (nested) {
      const group=document.createElement("div");
      root.append(group);
      root=group.attachShadow({mode:"open"});
    }
    root.innerHTML='<textarea></textarea>';
    window.innerField=root.querySelector("textarea");
    innerField.focus();
  },nested);
  await waitForPasteFrame(page,"scroll0");
  for (const value of ["x".repeat(4096),"x".repeat(4097),"x".repeat(4094)+"中文\n"+"a".repeat(4120)]) {
    const focused=await remote.evaluate(()=>{
      innerField.value="";
      return [document.activeElement.id,innerField.getRootNode().activeElement===innerField];
    });
    assert.deepEqual(focused,["host",true]);
    await pasteText(page,value);
    await drained(page);
    const received=await remote.evaluate(()=>innerField.value);
    console.log("shadow edit",JSON.stringify({focused,bytes:Buffer.byteLength(value),actual:Buffer.byteLength(received),same:value===received}));
    if (received!==value) {
      await remote.evaluate(()=>{flag.style.background="lime";innerField.value="";});
      await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
      await pasteText(page,"恢复");
      await drained(page);
      console.log("shadow edit after failure",await remote.evaluate(()=>innerField.value==="恢复"));
    }
    assert.ok(value===received,"shadow textarea paste incomplete");
  }
  await page.keyboard.press("z");
  await drained(page);
  assert.ok(await remote.evaluate(()=>innerField.value.endsWith("az")));
  // document.activeElement remains the shadow host during this transfer.
  await remote.evaluate(()=>{
    innerField.value="";
    window.other=document.createElement("textarea");
    innerField.after(other);
    innerField.oninput=()=>other.focus();
  });
  await pasteText(page,"x".repeat(4096)+"ABCDEF");
  await drained(page);
  const result=await remote.evaluate(()=>[innerField.value.length,other.value.length,document.activeElement.id]);
  console.log("shadow edit after inner focus transfer",JSON.stringify(result));
  assert.deepEqual(result,[4096,0,"host"]);
}

// The outer host can itself be editable. The browser still retargets
// document.activeElement to it when focus moves between two inner forms.
async function checkShadowFocus(page, remote) {
  await remote.evaluate(()=>{
    document.body.innerHTML='<div id="flag" style="background:blue"></div><div id="host" contenteditable="true" style="margin-top:115px"></div>';
    const root=document.querySelector("#host").attachShadow({mode:"open"});
    root.innerHTML='<form><textarea id="a"></textarea></form><form><textarea id="b"></textarea></form>';
    window.first=root.querySelector("#a");
    window.second=root.querySelector("#b");
    window.edits=[0,0];
    first.oninput=()=>{edits[0]++;second.focus();};
    second.oninput=()=>edits[1]++;
    first.focus();
  });
  const read=()=>remote.evaluate(()=>({
    host:document.activeElement.id,inner:first.getRootNode().activeElement?.id,
    lengths:[first.value.length,second.value.length],edits:edits.slice(),
  }));
  await waitForPasteFrame(page,"scroll0");
  assert.deepEqual(await read(),{host:"host",inner:"a",lengths:[0,0],edits:[0,0]});
  await pasteText(page,"x".repeat(4096)+"ABCDEF");
  await drained(page);
  const after=await read();
  console.log("shadow edit inner transfer",JSON.stringify(after));
  await remote.evaluate(()=>flag.style.background="lime");
  await waitForPasteFrame(page,"green");
  await pasteText(page,"新粘贴");
  await drained(page);
  const fresh=await read();
  console.log("shadow edit fresh",JSON.stringify(fresh));
  assert.deepEqual(after,{host:"host",inner:"b",lengths:[4096,0],edits:[1,0]});
  assert.deepEqual(fresh,{host:"host",inner:"b",lengths:[4096,3],edits:[1,1]});
  assert.equal(await remote.evaluate(()=>second.value),"新粘贴");
}

// The host of a closed shadow root cannot attest to its editable leaf.
// An unknown target must not cause a retry into a later selection.
async function checkUnknownPaste(page, remote) {
  await remote.evaluate(()=>{
    document.body.innerHTML='<div id="flag" style="background:blue"></div><div id="host" style="margin-top:115px"></div>';
    const root=document.querySelector("#host").attachShadow({mode:"closed"});
    window.unknown=document.createElement("textarea");
    root.append(unknown);
    unknown.focus();
  });
  await page.waitForFunction(()=>stats.last==="scroll0",null,{timeout:5000});
  await pasteText(page,"x".repeat(4097));
  await drained(page);
  assert.equal(await remote.evaluate(()=>unknown.value.length),0);
  assert.match(await page.locator("#desktop-browser-control-hint").innerText(),/粘贴未发送/);
  await remote.evaluate(()=>{
    const next=document.createElement("textarea");
    next.id="verified";
    document.body.append(next);
    next.focus();
    flag.style.background="lime";
  });
  await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
  await pasteText(page,"收到");
  await drained(page);
  assert.equal(await remote.inputValue("#verified"),"收到");
  console.log("unverified paste rejected, next target exactly once");
}

// Sample the panel at the field, not the iframe's center. The side
// overlay covers the frame center while leaving the edit point alone.
async function checkOcclusion(page,remote,scope,mode) {
  const middle=mode.startsWith("occlusion-middle");
  const nested=mode.startsWith("occlusion-nested") || middle;
  const passThrough=mode.startsWith("occlusion-transparent");
  const queued=mode.startsWith("occlusion-queued");
  const http=mode.endsWith("-http");
  const trace=[];
  page.on("response",r=>{
    if (r.url().endsWith("/actions") && r.request().postDataJSON()?.kind.startsWith("paste"))
      trace.push(["http",r.status()]);
  });
  await page.evaluate(()=>{
    window.clipTrace=[];
    if(!window.WebSocket)return;
    const send=WebSocket.prototype.send;
    WebSocket.prototype.send=function(raw) {
      const msg=JSON.parse(raw);
      if (msg.type==="input" && msg.action?.kind.startsWith("paste")) {
        clipTrace.push(["sent",msg.seq]);
        const watch=e=>{
          if (typeof e.data!=="string") return;
          const ack=JSON.parse(e.data);
          if(ack.type!=="input" || ack.seq!==msg.seq)return;
          clipTrace.push(["ack",msg.seq,!!ack.staleEpoch]);
          this.removeEventListener("message",watch);
        };
        this.addEventListener("message",watch);
      }
      return send.call(this,raw);
    };
  });
  await remote.evaluate(nested=>{
    document.body.innerHTML='<iframe id="panelChild" style="position:fixed;left:80px;top:110px;width:640px;height:370px;border:4px solid black"></iframe><div id="cover" style="position:fixed;z-index:2;background:rgb(255,0,255);inset:0;display:none"></div>';
    let doc=panelChild.contentDocument;
    if (nested) {
      doc.body.innerHTML='<iframe id="sub" style="position:fixed;left:22px;top:12px;width:420px;height:240px;border:2px solid;transform:scale(0.9);transform-origin:0 0"></iframe>';
      doc=doc.querySelector("iframe").contentDocument;
    }
    window.innerDoc=doc;
    doc.body.innerHTML='<textarea id="edit" style="position:fixed;left:40px;top:55px;width:180px;height:80px;box-sizing:border-box;background:blue;color:blue"></textarea>';
    const field=doc.querySelector("textarea");
    window.changes=[];
    field.oninput=()=>changes.push(field.value.length);
    field.focus();
  },nested);
  const inspect=()=>remote.evaluate(()=>{
    const f=document.querySelector("iframe");
    const doc=innerDoc;
    const field=doc.querySelector("textarea");
    const r=field.getBoundingClientRect(), box=f.getBoundingClientRect();
    const x=r.x+r.width/2, y=r.y+r.height/2;
    const sub=f.contentDocument.querySelector("iframe");
    const px=box.left+f.clientLeft+(sub ? 22+0.9*(2+x) : x);
    const py=box.top+f.clientTop+(sub ? 12+0.9*(2+y) : y);
    const between=sub ? f.contentDocument.elementFromPoint(px-box.left-f.clientLeft,py-box.top-f.clientTop)?.id : null;
    return {between,focused:document.activeElement===f && doc.activeElement===field && doc.hasFocus(),
      inner:doc.elementFromPoint(x,y)?.id,outer:document.elementFromPoint(px,py)?.id,
      middle:document.elementFromPoint(box.left+box.width/2,box.top+box.height/2)?.id,
      lengths:changes.slice(),value:field.value,spot:[px/innerWidth,py/innerHeight]};
  });
  const picture=async color=>{
    const state=await inspect();
    const rgb=await page.waitForFunction(({spot,color})=>{
      if (color!=="pink" && !editorMeter.target) return;
      const img=document.querySelector("#desktop-browser-frame");
      if (!img?.naturalWidth||!img.complete||img.hidden)return;
      const canvas=document.createElement("canvas");canvas.width=canvas.height=1;
      const c=canvas.getContext("2d");
      c.drawImage(img,Math.floor(spot[0]*img.naturalWidth),Math.floor(spot[1]*img.naturalHeight),1,1,0,0,1,1);
      const [r,g,b]=c.getImageData(0,0,1,1).data;
      if (color==="blue"? b>180&&r<70 : color==="pink"?r>180&&b>180 : color==="green"?g>180&&b<70 : r>180&&b<70)
        return [r,g,b];
    },{spot:state.spot,color},{timeout:5000});
    const {value,...info}=state;
    console.log("occlusion picture",JSON.stringify({mode,color,rgb:await rgb.jsonValue(),...info}));
    assert.equal(info.focused,true);
    assert.equal(info.inner,"edit");
    assert.equal(info.outer,color==="pink"&&!passThrough&&!middle?"cover":"panelChild");
    if (nested) assert.equal(info.between,middle&&color==="pink"?"partial":"sub");
    if (color==="red") assert.equal(info.middle,"cover");
  };
  const change=async phase=>remote.evaluate(({phase,passThrough,middle})=>{
    const f=innerDoc.querySelector("#edit");
    if (phase==="side") {
      cover.style.display="block";cover.style.left="350px";f.style.background=f.style.color="red";
    } else if (phase==="full") {
      if (middle) {
        const doc=panelChild.contentDocument;
        const mask=doc.createElement("div");
        mask.id="partial";
        mask.style.cssText="position:fixed;inset:0;background:magenta;z-index:3";
        doc.body.append(mask);
      } else cover.style.left="0";
      if (passThrough) cover.style.pointerEvents="none";
    } else {
      panelChild.contentDocument.querySelector("#partial")?.remove();
      cover.style.display="none";f.style.background=f.style.color="lime";
    }
  },{phase,passThrough,middle});
  const paste=async text=>{
    await pasteText(page,text);
    await drained(page);
    return inspect();
  };
  await picture("blue");
  assert.equal((await paste("ok")).value,"ok");
  await change("side");
  await picture("red");
  assert.equal((await paste("go")).value,"okgo");
  const old="hidden-1234567";
  let blocked;
  if (queued) {
    // Keep the red picture in the panel. The host still has to check
    // the parent hit at execution, even without a newer displayed frame.
    await page.evaluate(()=>{
      const read=Image.prototype.decode;
      const gate=new Promise(resolve=>window.showCover=resolve);
      Image.prototype.decode=async function(){await read.call(this);await gate;};
    });
    let release, arrived=false;
    const slot=scope.inputSlot, run=slot.run;
    const gate=new Promise(resolve=>release=resolve);
    const held=run.call(slot,()=>gate);
    slot.run=function(fn){arrived=true;return run.call(this,fn);};
    try {
      await pasteText(page,old);
      await waitUntil(()=>arrived,"occluded paste at host");
      await change("full");
      assert.equal((await inspect()).outer,"cover");
    } finally {
      slot.run=run;
      release();
      await held;
    }
    await drained(page);
    blocked=await inspect();
    await page.evaluate(()=>showCover());
    await picture("pink");
  } else {
    await change("full");
    await picture("pink");
    blocked=await paste(old);
  }
  const hint=await page.locator("#desktop-browser-control-hint").innerText();
  const heldTrace=trace.slice();
  const wire=await page.evaluate(()=>clipTrace);
  console.log("occlusion blocked",JSON.stringify({http,trace,wire,lengths:blocked.lengths,bytes:Buffer.byteLength(blocked.value)-4,hint}));
  await change("clear");
  await picture("green");
  const before=await inspect();
  const fresh=await paste("新");
  console.log("occlusion restored",JSON.stringify({before:before.lengths,after:fresh.lengths}));
  assert.deepEqual(blocked.lengths,[2,4]);
  if (http) assert.deepEqual(heldTrace,queued?[["http",200],["http",200],["http",409]]:[["http",200],["http",200]]);
  else assert.deepEqual(wire.filter(row=>row[0]==="ack").map(row=>row[2]),queued?[false,false,true]:[false,false]);
  assert.match(hint,/粘贴未发送|粘贴目标已变化|粘贴未完成/);
  assert.equal(before.value,"okgo");
  assert.equal(fresh.value,"okgo新");
  if (http) assert.deepEqual(trace,[...heldTrace,["http",200]]);
  else assert.deepEqual((await page.evaluate(()=>clipTrace)).slice(wire.length).map(row=>row[0]),["sent","ack"]);
  assert.deepEqual(fresh.lengths,[2,4,5]);
}

// Match acknowledgements to frame numbers, including identical pictures.
function installTargetMeter() {
  const meter = window.editorMeter={target:0,frames:0,sent:0,ok:0,stale:0,firstTarget:0,newKeys:0};
  let confirmed;
  const source=()=>document.querySelector("#desktop-browser-frame")?.src;
  window.boundImage=()=>confirmed && confirmed===source() && stats.src===confirmed;
  const observe=action=>{
    if (action.kind==="text" && action.text==="w") meter.newKeys++;
    if (!action.kind.startsWith("paste")) return false;
    if (!meter.sent) meter.firstTarget=action.pasteTarget;
    meter.sent++;
    return true;
  };
  const get=client.browserTabFrame.bind(client);
  client.browserTabFrame=async(...args)=>{
    const frame=await get(...args);
    const previous=source();
    const target=frame.pasteTarget||0;
    // A response alone is not proof that the HTTP image is on screen.
    function painted() {
      if (args[2]?.aborted) return;
      if (!window.stats?.src || stats.src===previous || stats.src!==source()) return requestAnimationFrame(painted);
      confirmed=stats.src;
      meter.target=target;
      meter.frames++;
    }
    requestAnimationFrame(painted);
    return frame;
  };
  const post=client.ownerBrowserAction.bind(client);
  client.ownerBrowserAction=async(...args)=>{
    if (!observe(args[2])) return post(...args);
    try { const result=await post(...args); meter.ok++;return result; }
    catch(error) {meter.stale++;throw error;}
  };
  const Socket=WebSocket;
  window.WebSocket=class extends Socket {
    constructor(...args) {
      super(...args);
      this.targets=new Map();
      this.pastes=new Set();
      this.addEventListener("message",event=>{
        if(typeof event.data==="string"){
          const msg=JSON.parse(event.data);
          if(msg.type==="input"&&this.pastes.delete(msg.seq)) meter[msg.staleEpoch?"stale":"ok"]++;
          return;
        }
        const data=new DataView(event.data);
        this.targets.set(data.getUint32(0),data.getUint32(16));
      });
    }
    send(raw) {
      const msg=JSON.parse(raw);
      if(msg.type==="ack"){confirmed=source();meter.frames++;meter.target=this.targets.get(msg.seq)||0;this.targets.delete(msg.seq);}
      if(msg.type==="input"&&observe(msg.action)) this.pastes.add(msg.seq);
      return super.send(raw);
    }
  };
}

async function checkSamePixels(page,remote,scope,queued) {
  await remote.evaluate(()=>{
    document.body.innerHTML='<div id="flag" style="background:blue"></div><input id="a"><input id="b">';
    document.body.style.paddingTop="110px";
    for (const el of [a,b]) el.style.cssText="caret-color:transparent;outline:none;border:0;box-shadow:none;background:#eee";
    window.counts=[0,0];
    a.oninput=()=>counts[0]++;
    b.oninput=()=>counts[1]++;
    a.focus();
  });
  await page.waitForFunction(()=>stats.last==="scroll0" && editorMeter.target>0,null,{timeout:5000});
  // Let the initial still finish before changing focus. No caret, borders,
  // value or scroll change can tell the compositor to send another image.
  await sleep(650);
  const initial=await page.evaluate(()=>({...editorMeter}));
  assert.ok(initial.target);
  const before=await remote.screenshot({type:"png",timeout:3000});
  const start=Date.now();
  if (queued) {
    const slot=scope.inputSlot,run=slot.run;
    let release,arrived=false;
    const gate=new Promise(resolve=>release=resolve);
    const held=slot.run(()=>gate);
    slot.run=function(fn){arrived=true;return run.call(this,fn);};
    try {
      await pasteText(page,"old");
      await waitUntil(()=>arrived,"paste queued before identical focus change");
      await remote.evaluate(()=>b.focus());
    } finally {
      slot.run=run;
      release();
      await held;
    }
    await drained(page);
    assert.deepEqual(await remote.evaluate(()=>counts),[0,0]);
  } else await remote.evaluate(()=>b.focus());
  const after=await remote.screenshot({type:"png",timeout:3000});
  assert.equal(before.equals(after),true,"focus fixtures must have identical pixels");
  assert.equal(await remote.evaluate(()=>document.activeElement.id),"b");
  let failure;
  try {
    await page.waitForFunction(old=>editorMeter.target>0 && editorMeter.target!==old,initial.target,{timeout:Math.max(1,5000-(Date.now()-start))});
  } catch(error) { failure=error; }
  const ms=Date.now()-start;
  const next=await page.evaluate(()=>({...editorMeter}));
  await pasteText(page,"next");
  await drained(page);
  const actual=await remote.evaluate(()=>({a:a.value.length,b:b.value,counts}));
  console.log("same pixels",JSON.stringify({initial,next,ms,actual,final:await page.evaluate(()=>editorMeter)}));
  if (failure) throw failure;
  assert.deepEqual(actual,{a:0,b:"next",counts:[0,1]});
  const final=await page.evaluate(()=>editorMeter);
  assert.deepEqual([final.sent,final.ok,final.stale],queued?[2,1,1]:[1,1,0]);
}

async function checkNumber(page,remote) {
  const setup=async(state,color)=>{
    await remote.evaluate(({state,color})=>{
      document.body.innerHTML='<div id="flag"></div><input id="num" type="number">';
      document.body.style.paddingTop="115px";
      flag.style.background=color;
      window.changes=0;
      num.oninput=()=>changes++;
      num.readOnly=state==="readonly";
      num.disabled=state==="disabled";
      num.focus();
    },{state,color});
    await page.waitForFunction(c=>stats.last===c,color==="blue"?"scroll0":color==="lime"?"green":"red",{timeout:5000});
  };
  const results=[];
  for (const [state,color] of [["editable","blue"],["readonly","lime"],["disabled","red"],["fresh","blue"]]) {
    await setup(state,color);
    await pasteText(page,"123");
    await drained(page);
    const actual=await remote.evaluate(()=>[num.value,changes,document.activeElement===num]);
    const meter=await page.evaluate(()=>({...editorMeter}));
    console.log("number check",JSON.stringify({state,actual,meter}));
    results.push(actual);
  }
  assert.deepEqual(results,[["123",1,true],["",0,true],["",0,false],["123",1,true]]);
  const final=await page.evaluate(()=>editorMeter);
  assert.deepEqual([final.sent,final.ok,final.stale],[2,2,0]);
}

// A sandboxed srcdoc has an opaque origin. Parent DOM access from the
// child cannot be assumed. Keep the parent mask independent of focus.
async function checkChildPaste(page,remote,mode) {
  const sandbox=mode.startsWith("occlusion-sandbox");
  await remote.evaluate(sandbox=>{
    document.body.innerHTML='<iframe id="child" style="position:fixed;inset:0;width:100%;height:100%;border:0"></iframe><div id="mask" style="position:fixed;inset:0;background:red;display:none"></div>';
    if (sandbox) child.setAttribute("sandbox","allow-scripts");
    child.srcdoc='<textarea id="field" style="position:fixed;inset:0;width:100%;height:100%"></textarea>';
  },sandbox);
  const child=remote.frames().find(f=>f.parentFrame());
  await child.waitForSelector("#field");
  await child.evaluate(sandbox=>{
    window.edits=0;
    field.oninput=()=>{
      edits++;
      if (!sandbox) parent.document.querySelector("#mask").style.display="block";
    };
    field.focus();
    field.style.background=field.style.color="blue";
  },sandbox);
  await page.waitForFunction(()=>stats.last==="scroll0" && editorMeter.target>0,null,{timeout:5000});
  if (sandbox) {
    assert.ok(await remote.evaluate(()=>child.contentDocument===null));
    assert.ok(await child.evaluate(()=>document.hasFocus() && document.activeElement===field));
    await pasteText(page,"ok");
    await drained(page);
    assert.equal(await child.inputValue("#field"),"ok");
    await remote.evaluate(()=>mask.style.display="block");
  } else {
    await pasteText(page,"x".repeat(4096)+"ABCDEF");
    await drained(page);
  }
  await page.waitForFunction(()=>stats.last==="red",null,{timeout:5000});
  assert.ok(await remote.evaluate(()=>document.elementFromPoint(60,60)===mask && document.activeElement===child));
  assert.ok(await child.evaluate(()=>document.activeElement===field && document.hasFocus()));
  if (sandbox) {
    await pasteText(page,"hidden-1234567");
    await drained(page);
  }
  const expected=sandbox?"ok":"x".repeat(4096);
  assert.ok(await child.evaluate(value=>field.value===value && edits===1,expected));
  await child.evaluate(()=>field.style.background=field.style.color="lime");
  await remote.evaluate(()=>mask.style.display="none");
  await page.waitForFunction(()=>stats.last==="green",null,{timeout:5000});
  await pasteText(page,"新");
  await drained(page);
  assert.ok(await child.evaluate(value=>field.value===value+"新" && edits===2,expected));
  console.log("occlusion",mode,"kept",expected.length,"extra hidden bytes 0, fresh paste once");
}

// The slot wrapper is on the render path, not in the iframe's parentElement
// chain. A half turn maps the field center from (180,200) to (460,320).
async function checkLayers(page, remote, scope, mode) {
  const queued = mode === "layer-queued";
  const numeric = mode === "layer-number";
  const child = mode === "layer-slot" || mode === "layer-border" || mode.endsWith("-frame");
  const slot = mode === "layer-slot";
  await remote.evaluate(({child,numeric,slot}) => {
    document.body.innerHTML = '<div id="marker" style="position:fixed;inset:0 0 auto;height:90px"></div>' +
      '<div id="wrap" style="position:fixed;left:80px;top:130px;width:480px;height:260px"></div>' +
      '<div id="mask" style="position:fixed;inset:0;z-index:2;background:magenta;pointer-events:none;display:none"></div>' +
      '<div id="border" style="position:fixed;inset:0;border:4px solid orange;z-index:3;pointer-events:none;display:none"></div>';
    if (slot) {
      wrap.attachShadow({mode:"open"}).innerHTML='<div style="width:100%;height:100%"><slot></slot></div>';
    }
    if (child) wrap.innerHTML='<iframe id="sub" style="display:block;width:100%;height:100%;border:0"></iframe>';
    const doc = child ? sub.contentDocument : document;
    const field = doc.createElement(numeric ? "input" : "textarea");
    if (numeric) field.type="number";
    field.id="field";
    field.style.cssText="position:absolute;left:20px;top:30px;width:160px;height:80px;box-sizing:border-box;color:blue;background:blue;caret-color:transparent";
    (child ? doc.body : wrap).append(field);
    window.editField=field;
    window.edits=0;
    field.oninput=()=>edits++;
    field.focus();
  },{child,numeric,slot});
  const phase = async (name, color, covered=false) => {
    const spot = await remote.evaluate(({name,color,slot,child,covered})=>{
      const rotated = slot && covered;
      if (slot) wrap.shadowRoot.firstChild.style.transform=rotated ? "rotate(180deg)" : "none";
      marker.style.background=color;
      mask.style.display=covered || name==="side" ? "block" : "none";
      mask.style.left=rotated ? "350px" : name==="side" ? "300px" : "0";
      mask.style.top="100px";
      mask.style.pointerEvents=rotated ? "auto" : "none";
      border.style.display=name==="border" || name==="stack" ? "block" : "none";
      const x=rotated ? 460 : 180, y=rotated ? 320 : 200;
      const outer=document.elementFromPoint(x,y)?.id;
      const focused=document.activeElement===(child ? sub : editField) &&
        editField.ownerDocument.activeElement===editField && editField.ownerDocument.hasFocus();
      const inner=child ? sub.contentDocument.elementFromPoint(100,70)?.id : outer;
      return {point:[x/innerWidth,y/innerHeight],outer,inner,focused};
    },{name,color,slot,child,covered});
    const sample = await page.waitForFunction(({point,color,covered})=>{
      const image=document.querySelector("#desktop-browser-frame");
      if (!image.complete || !image.naturalWidth || image.hidden) return;
      const ctx=document.createElement("canvas").getContext("2d");
      const rgb=(x,y)=>{
        ctx.drawImage(image,Math.floor(x*image.naturalWidth),Math.floor(y*image.naturalHeight),1,1,0,0,1,1);
        return [...ctx.getImageData(0,0,1,1).data].slice(0,3);
      };
      const [r,g,b]=rgb(0.05,0.05);
      const flag=color==="lime" ? g>185&&r<65&&b<65 : color==="yellow" ? r>185&&g>185 :
        color==="cyan" ? g>185&&b>185 : color==="blue" ? b>185&&g<65&&r<65 :
        color==="black" ? r<65&&g<65&&b<65 : r>185&&g<65&&b<65;
      const pixel=rgb(...point);
      if (flag && boundImage() && pixel[2]>185 && (covered ? pixel[0]>185 : pixel[0]<65) && (color!=="blue" || editorMeter.target))
        return pixel;
    },{point:spot.point,color,covered},{timeout:5000});
    const pixel=await sample.jsonValue();
    console.log("layer image",JSON.stringify({mode,name,pixel,...spot}));
    assert.equal(spot.focused,true);
    assert.equal(spot.outer,slot&&covered ? "mask" : child ? "sub" : "field");
    assert.equal(spot.inner,"field");
  };
  const read=()=>remote.evaluate(()=>[editField.value,edits]);
  const send=async (name,text)=>{
    await pasteText(page,text);
    await drained(page);
    const meter=await page.evaluate(()=>({...editorMeter,hint:document.querySelector("#desktop-browser-control-hint").innerText}));
    const actual=await read();
    console.log("layer paste",JSON.stringify({name,meter,actual}));
    return {meter,actual};
  };
  if (mode.startsWith("layer-order")) {
    await remote.evaluate(()=>{
      wrap.style.zIndex="1";
      mask.style.zIndex="0";
      mask.style.pointerEvents="auto";
      mask.style.display=border.style.display="block";
      mask.style.top="100px";
      marker.style.background="blue";
    });
    await waitForPasteFrame(page,"scroll0");
    assert.deepEqual((await send("auto","1")).actual,["1",1]);
    const snapshot=async()=>{
      const png=await remote.screenshot({type:"png",timeout:3000});
      const hit=await remote.evaluate(()=>[document.elementFromPoint(180,200)?.id,
        editField.ownerDocument.activeElement===editField,editField.ownerDocument.hasFocus()]);
      assert.deepEqual(hit,[child ? "sub":"field",true,true]);
      return png;
    };
    const before=await snapshot();
    await remote.evaluate(()=>mask.style.pointerEvents="none");
    assert.ok(before.equals(await snapshot()),"pointer change altered PNG");
    // Only after the byte comparison, change a separate marker to force a
    // sample even if an unchanged picture triggers no screencast event.
    const sample=async (color,covered)=>{
      const point=await remote.evaluate(color=>{
        marker.style.background=color;
        return [180/innerWidth,200/innerHeight];
      },color);
      const image=await page.waitForFunction(({point,color,covered})=>{
        const img=document.querySelector("#desktop-browser-frame");
        if (!boundImage() || !img.complete || img.hidden) return;
        const ctx=document.createElement("canvas").getContext("2d");
        const rgb=(x,y)=>{
          ctx.drawImage(img,Math.floor(x*img.naturalWidth),Math.floor(y*img.naturalHeight),1,1,0,0,1,1);
          return [...ctx.getImageData(0,0,1,1).data].slice(0,3);
        };
        const [r,g,b]=rgb(.05,.05);
        const flag=color==="lime" ? g>185&&b<65 : color==="red" ? r>185&&g<65 : g>185&&b>185;
        const pixel=rgb(...point);
        if (flag && pixel[2]>185 && (covered ? pixel[0]>185 : pixel[0]<65))
          return {pixel,target:editorMeter.target};
      },{point,color,covered},{timeout:5000});
      const result=await image.jsonValue();
      console.log("paint order",JSON.stringify({mode,color,...result}));
      return result.target;
    };
    const back=await sample("lime",false);
    const writes=[];
    for (const digit of ["2","3","4"]) writes.push(await send("behind",digit));
    await remote.evaluate(()=>mask.style.zIndex="2");
    const front=await sample("red",true);
    await snapshot();
    const refused=await send("front","5");
    await remote.evaluate(()=>mask.style.zIndex="0");
    const restored=await sample("cyan",false);
    const unchanged=await read();
    const fresh=await send("fresh","6");
    assert.ok(back>0 && front===0 && restored>0);
    assert.deepEqual(writes.map(w=>w.actual),[["12",2],["123",3],["1234",4]]);
    assert.deepEqual(refused.actual,["1234",4]);
    assert.match(refused.meter.hint,/粘贴未发送/);
    assert.deepEqual(unchanged,refused.actual);
    assert.deepEqual(fresh.actual,["12346",5]);
    assert.deepEqual([...writes,refused,fresh].map(({meter:m})=>[m.sent,m.ok,m.stale]),
      [2,3,4,4,5].map(n=>[n,n,0]));
    return;
  }
  await phase("clear","blue");
  assert.deepEqual((await send("clear","1")).actual,["1",1]);
  await phase("side","lime");
  assert.deepEqual((await send("side","23")).actual,["123",2]);
  if (queued) {
    // A already has a valid target. Hold the host slot and the replacement
    // picture independently, so the dispatch check cannot rely on a new ID.
    const slot=scope.inputSlot,run=slot.run;
    let release,arrived=false;
    const gate=new Promise(resolve=>release=resolve);
    const held=slot.run(()=>gate);
    slot.run=function(fn){arrived=true;return run.call(this,fn);};
    await page.evaluate(()=>{
      const decode=Image.prototype.decode;
      const hold=new Promise(resolve=>window.showMask=resolve);
      Image.prototype.decode=async function(){await decode.call(this);await hold;};
    });
    try {
      await pasteText(page,"hidden-1234567");
      await waitUntil(()=>arrived,"queued top-level paste");
      assert.equal(await page.evaluate(()=>editorMeter.sent),3);
      assert.ok(await remote.evaluate(()=>{
        mask.style.left="0";
        const rect=mask.getBoundingClientRect();
        return rect.left<=180 && rect.right>180 && rect.top<=200 && rect.bottom>200 &&
          getComputedStyle(mask).backgroundColor==="rgb(255, 0, 255)" && document.activeElement===editField;
      }));
    } finally {
      slot.run=run;
      release();
      await held;
    }
    await drained(page);
    const receipt=await page.evaluate(()=>({...editorMeter,hint:document.querySelector("#desktop-browser-control-hint").innerText}));
    console.log("queued layer receipt",JSON.stringify(receipt));
    assert.deepEqual([receipt.ok,receipt.stale],[2,1]);
    assert.deepEqual(await read(),["123",2]);
    assert.match(receipt.hint,/粘贴目标已变化|粘贴未完成/);
    await page.evaluate(()=>showMask());
  }
  await phase("covered","red",true);
  const blocked=await send("covered",numeric ? "456" : slot ? "hidden" : "hidden-1234567");
  await phase("recovered","cyan");
  const before=await read();
  const fresh=await send("recovered","7");
  await phase("border","yellow");
  const visible=await send("border","8");
  await phase("stack","black",true);
  const stack=await send("stack","9");
  assert.deepEqual(blocked.actual,["123",2]);
  assert.deepEqual(before,["123",2]);
  assert.deepEqual(fresh.actual,["1237",3]);
  assert.deepEqual(visible.actual,["12378",4]);
  assert.deepEqual(stack.actual,visible.actual);
  for (const [result,count] of [[blocked,2],[fresh,3],[visible,4],[stack,4]]) {
    const {target,sent,ok,stale,hint}=result.meter;
    assert.deepEqual([sent,ok,stale],[count+Number(queued),count,Number(queued)]);
    if (result===blocked || result===stack) {
      assert.equal(target,0);
      assert.match(hint,/粘贴未发送|粘贴目标已变化/);
    } else assert.ok(target>0);
  }
}
