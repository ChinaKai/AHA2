// Driven by TestBrowserViewReal. No external origins, profiles or services.
import assert from "node:assert/strict";
import {randomUUID} from "node:crypto";
import {createServer} from "node:http";
import {pathToFileURL} from "node:url";
import {createHostServer} from "../../browser-host/server.mjs";

const {chromium} = await import(pathToFileURL(process.env.AHA2_PLAYWRIGHT_MODULE));
const executablePath = process.env.AHA2_CHROMIUM_EXECUTABLE;
const headed = process.env.AHA2_CHROMIUM_HEADED === "1";
const args = ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
  "--proxy-server=http://127.0.0.1:1", "--proxy-bypass-list=127.0.0.1"];
const secret = randomUUID();
const host = createHostServer({
  root: process.argv[2], token: secret, hostID: "local",
  chromium: {launchPersistentContext: (dir, opts) => chromium.launchPersistentContext(dir, {
    ...opts, args: [...opts.args, ...args],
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

async function run({url,cookies,csrf,task,profile}) {
  const session = host.state.get(profile);
  assert.equal(session.displayMode, headed ? "headed":"headless");
  const remote = [...session.tabs.values()].find(t=>t.page.url().includes("127.0.0.1")).page;
  console.log(session.displayMode, await remote.evaluate(()=>[innerWidth,innerHeight,devicePixelRatio]));
  owner = await chromium.launch({executablePath, args:[...args,"--headless=new"], ignoreDefaultArgs:["--headless"]});
  const context = await owner.newContext({viewport:{width:1280,height:900}});
  await context.addCookies(cookies.map(c=>({url,name:c.Name,value:c.Value})));
  const page = await context.newPage();
  let bytes = 0, sockets = 0;
  page.on("websocket", socket => {
    sockets++;
    socket.on("framereceived", ({payload})=>{if(typeof payload!=="string") bytes+=payload.length});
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
    (await import(apiURL)).api.setCSRF(csrf);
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
  for(let i=1;i<=20;i++){
    await page.mouse.click(x,y);
    await page.waitForFunction(n=>stats.latencies.length===n,i,{timeout:4000});
    await sleep(400);
  }
  const latencies=await page.evaluate(()=>stats.latencies.sort((a,b)=>a-b));
  console.log("click ms",JSON.stringify(latencies),"p50",latencies[9],"p95",latencies[18],"sockets",sockets);
  await sleep(1500);
  const idle=bytes;
  await sleep(4000);
  console.log("idle bytes/4s",bytes-idle);
  const frames=await page.evaluate(()=>stats.frames);
  const active=bytes, start=performance.now();
  for(let i=0;i<100;i++){
    await page.mouse.wheel(0,48);
    await sleep(Math.max(0,start+(i+1)*50-performance.now()));
  }
  const elapsed=(performance.now()-start)/1000;
  console.log("active bytes",bytes-active,"seconds",elapsed.toFixed(2),"fps",((await page.evaluate(()=>stats.frames)-frames)/elapsed).toFixed(1));
  await sleep(1000);
  console.log("scrollY",await remote.evaluate(()=>scrollY));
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
