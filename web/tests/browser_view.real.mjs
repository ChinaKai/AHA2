// Driven by TestBrowserViewReal. No external origins, profiles or services.
import assert from "node:assert/strict";
import {randomUUID} from "node:crypto";
import {createServer} from "node:http";
import {pathToFileURL} from "node:url";
import {createHostServer} from "../../browser-host/server.mjs";

const {chromium} = await import(pathToFileURL(process.env.AHA2_PLAYWRIGHT_MODULE));
const executablePath = process.env.AHA2_CHROMIUM_EXECUTABLE;
const highDPI = process.env.AHA2_VIEW_DPR === "2";
const headed = process.env.AHA2_CHROMIUM_HEADED === "1";
const args = ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
  "--proxy-server=http://127.0.0.1:1", "--proxy-bypass-list=127.0.0.1"];
const secret = randomUUID();
const host = createHostServer({
  root: process.argv[2], token: secret, hostID: "local",
  chromium: {launchPersistentContext: (dir, opts) => chromium.launchPersistentContext(dir, {
    ...opts, args: [...opts.args, ...args],
    ...(highDPI ? {viewport:{width:1280,height:800}, deviceScaleFactor:2} : {}),
  })},
  browserExecutable: kind => kind === "edge" ? executablePath : "",
  displayAvailable: () => headed,
});
const target = createServer((req, res) => {
  res.writeHead(200, {"Content-Type":"text/html;charset=utf-8"});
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
let owner;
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
      if (payload[8] === 137) stills++;
    });
  });
  page.on("response", async r=>{
    if(r.url().endsWith("/frame") && r.ok()) bytes+=(await r.body().catch(()=>[])).length;
  });
  await page.goto(url+"/styles.css");
  await page.setContent(`<link rel="stylesheet" href="/styles.css">
    <aside id="desktop-tool" style="display:flex;flex-direction:column;height:860px;width:100%">
    <div id="selector"></div><div id="panel" class="desktop-browser-main"></div></aside>`);
  await page.evaluate(async ({task,csrf})=>{
    const {mountBrowserTaskPanel} = await import("/browser_task_panel.js");
    const apiURL = performance.getEntriesByType("resource").find(entry=>entry.name.includes("/api.js?")).name;
    window.client = (await import(apiURL)).api;
    client.setCSRF(csrf);
    window.panelHandle=mountBrowserTaskPanel({container:panel,selector,taskID:task,notify:()=>{},onChange:()=>{}});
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
  },{task,csrf});
  await page.waitForFunction(()=>stats.last==="red");
  await page.locator("#desktop-browser-control-toggle").click();
  const box=await page.locator("#desktop-browser-frame").boundingBox();
  const x=box.x+box.width/2, y=box.y+box.height/2;
  if (process.env.AHA2_VIEW_CHECKS === "only") {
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
  const frames=await page.evaluate(()=>stats.frames);
  const activeCPU = process.cpuUsage();
  const active=bytes, start=performance.now();
  for(let i=0;i<100;i++){
    await page.mouse.wheel(0,48);
    await sleep(Math.max(0,start+(i+1)*50-performance.now()));
  }
  const elapsed=(performance.now()-start)/1000;
  console.log("active bytes",bytes-active,"node cpu ms",cpuMillis(activeCPU),"seconds",elapsed.toFixed(2),"fps",((await page.evaluate(()=>stats.frames)-frames)/elapsed).toFixed(1));
  await sleep(1000);
  console.log("scrollY",await remote.evaluate(()=>scrollY));
  if (process.env.AHA2_VIEW_CHECKS === "1") {
    assert.equal(await remote.evaluate(()=>scrollY),4800);
    assert.equal(sockets,1);
    assert.ok(stills>0);
    console.log("lossless stills", stills);
    await checkInputs(page, remote, tab, grant, x, y);
  }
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
  await remote.setViewportSize({width:970,height:610});
  console.log("resize", await remote.evaluate(()=>[innerWidth,innerHeight,devicePixelRatio]));
  await page.waitForFunction(expected => document.querySelector("#desktop-browser-frame")?.naturalWidth === expected,
    highDPI ? 1940 : 970, {timeout:5000}).catch(async err => {
      console.log("resize mismatch",Boolean(tab.view),await page.evaluate(()=>{const img=document.querySelector("#desktop-browser-frame");return [img?.naturalWidth,img?.naturalHeight,stats.last]}));
      throw err;
    });
  await sleep(450);
  assert.ok(tab.view, "stream lost on resize");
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
  assert.ok(Math.abs(px-485)<=2 && Math.abs(py-305)<=2, "wrong touch: "+[px,py]);
  await touch.send("Emulation.setTouchEmulationEnabled",{enabled:false});
  await touch.detach();
  await sleep(500);
  console.log("owner zoom .85, touch mapped", px, py);
  await page.mouse.move(x,y);
  await remote.evaluate(()=>events.length=0);
  await page.mouse.down();
  await remote.waitForFunction(()=>events.some(e=>e[0]==="mousedown"),null,{timeout:3000}).catch(async err=>{
    console.log("before blur",Boolean(tab.view),await remote.evaluate(()=>[events,innerWidth,innerHeight]));
    throw err;
  });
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
