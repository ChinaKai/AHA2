// Run the two real Web entry points behind the same CSP and owner API fixture.
// The fixture compares session proofs in memory and never records them.
import {verifyFeedback} from "./hosted_app_feedback.mjs";
import assert from "node:assert/strict";
import {randomUUID} from "node:crypto";
import {readFile} from "node:fs/promises";
import {createServer} from "node:http";
import {resolve, sep} from "node:path";
import {setTimeout as delay} from "node:timers/promises";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const pw = process.env.AHA_PLAYWRIGHT_MODULE || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs");
const {chromium} = await import(pathToFileURL(pw));
const csp = (await readFile(resolve(root,"internal/httpapi/server.go"),"utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];
const browser = await chromium.launch({executablePath:process.env.AHA_BROWSER_EXECUTABLE, headless:true});

async function until(predicate, message) {
  for (let n = 0; n < 200; n++) {
    if (predicate()) return;
    await delay(25);
  }
  assert.fail(message);
}

async function verify(target) {
  const csrf = randomUUID();
  const item = {id:"notes", name:"Test editor", template:"editor", state:"stopped"};
  const writes = [], input = [], failures = [];
  let created = false, holdList, releaseList, abandoned = 0;
  let simulateWSL = false, scans = 0;
  const retries = [];
  let pending, release, listReads = 0, authenticated = 0, viewer;
  const directory = resolve(root, "web", target);
  const server = createServer(async (request, response) => {
    const path = new URL(request.url, "http://localhost").pathname;
    response.setHeader("Content-Security-Policy", csp);
    const json = body => response.writeHead(200, {"Content-Type":"application/json"}).end(JSON.stringify(body));
    if (path === "/api/v1/auth/status") return json({authenticated:true, owner_id:"test", username:"tester", csrf_token:csrf});
    if (path === "/api/v1/settings/general") return json({general:{language:"en-US"}});
    if (path === "/api/v1/projects") return json({projects:[]});
    if (path === "/api/v1/workspaces") return json({workspaces:[]});
    if (path === "/api/v1/tasks") return json({tasks:[], counts:{}});
    if (path === "/api/v1/assistant") return json({assistant:{enabled:false}, messages:[], models:[], tools:[]});
    if (path === "/api/v1/apps/environments" && ++scans===1) return json({environments:[{name:"WSL",problem:"app_wsl"}]});
    if (path === "/api/v1/apps/environments") return json({environments:[
      {id:"one",name:"WSL · One",platform:"linux/arm64"},
      {id:"two",name:"Docker Desktop",platform:"linux/amd64"},
      {name:"Offline",problem:"app_wsl"}]});
    if (path === "/api/v1/apps") {
      if (request.method === "POST") {
        if (request.headers["x-csrf-token"] !== csrf) return response.writeHead(403).end();
        created = true;
        return json(item);
      }
      listReads++;
      const query = new URL(request.url,"http://localhost").searchParams;
      const instances = created ? [{...item}] : [];
      if (simulateWSL && query.get("summary")==="1") {
        return json({instances:[{...item,state:"checking",problem:undefined}],location:"wsl"});
      }
      if (query.has("retry")) retries.push(query.getAll("retry"));
      else if (simulateWSL) instances.push({...item, id:"other", name:"Other editor",state:"running",problem:undefined});
      if (holdList) {
        response.on("close", () => { if (!response.writableEnded) abandoned++; });
        await holdList;
      }
      return json({instances,location:"wsl"});
    }
    if (path.startsWith("/api/v1/apps/")) {
      if (request.method !== "POST" || request.headers["x-csrf-token"] !== csrf) return response.writeHead(403).end();
      writes.push(path);
      if (pending) await pending;
      item.state = path.endsWith("/delete") ? "archived" : path.endsWith("/start") || path.endsWith("/rebuild") ? "running" : "stopped";
      return json({ok:true});
    }
    if (path.startsWith("/api/")) return json({});
    const file = resolve(directory, path === "/" ? "index.html" : path.slice(1));
    if (!file.startsWith(directory + sep)) return response.writeHead(404).end();
    try {
      const type = {html:"text/html", js:"text/javascript", css:"text/css", svg:"image/svg+xml", png:"image/png"}[file.split(".").at(-1)];
      const data = await readFile(file);
      response.writeHead(200, {"Content-Type":type || "application/octet-stream"}).end(data);
    } catch { response.writeHead(404).end(); }
  });
  await new Promise(ok => server.listen(0,"127.0.0.1",ok));
  const base = "http://127.0.0.1:" + server.address().port;
  const context = await browser.newContext({viewport:{width:390,height:844}, hasTouch:true, locale:"en-US"});
  const page = await context.newPage();
  context.setDefaultTimeout(8000);
  const frame = await page.screenshot({type:"jpeg"});
  const check = (condition, label) => { if (!condition) failures.push(label); };
  const ready = p => p.waitForSelector(".hosted-status[hidden]", {state:"attached"});
  const open = p => p.click('[data-act="open"]');
  const close = p => p.click(".hosted-viewer [data-close]");
  const visit = async p => {
    p.on("pageerror", () => failures.push("uncaught page error"));
    p.on("dialog", dialog => dialog.accept());
    await p.goto(base+"/#resources?tab=apps");
    if (!created) {
      await p.waitForSelector("[data-app-list] .empty-state");
      assert.equal(scans,0,"listing enumerated environments");
      await p.click("[data-app-create]");
      await p.getByText(/No compatible Docker/).waitFor();
      assert.equal(await p.locator('dialog [type="submit"]').isDisabled(),true);
      await p.click("[data-retry]");
      await p.fill('dialog input[name="name"]',item.name);
      const environments = p.locator('dialog select[name="environment"]');
      await p.waitForSelector('dialog select[name="environment"]:enabled');
      assert.equal(await environments.locator("option").count(),2);
      await p.selectOption('dialog select[name="template"]',"wechat");
      assert.equal(await environments.locator("option").count(),1);
      assert.equal(await environments.inputValue(),"two");
      await p.selectOption('dialog select[name="template"]',"editor");
      assert.equal(await environments.inputValue(),"two");
      holdList=new Promise(done=>releaseList=done);
      await p.click('dialog button[type="submit"]');
      await p.waitForSelector("[data-app-loading]:visible");
      assert.equal(await p.locator("[data-app-list] .empty-state").count(),0,"empty state after create");
      holdList=undefined;
      releaseList();
      await p.waitForSelector("[data-app-id] .stopped");
      assert.equal(writes.length,0,"creating an editor started it");
      await p.click("[data-app-create]");
      await p.waitForSelector('dialog select[name="environment"]:enabled');
      assert.equal(await environments.inputValue(),"two","last valid environment");
      await p.keyboard.press("Escape");
      await p.waitForSelector("dialog[open]",{state:"detached"});
      assert.equal(await p.locator("[data-app-id] .app-warning").count(),0);
    }
    await p.waitForSelector('[data-app-id="notes"]');
    assert.equal(await p.locator('[data-resources-tab="apps"]').innerText(),"Apps");
    assert.equal(await p.locator('[data-act="start"]').innerText(),"Start");
  };
  await context.routeWebSocket("**/api/v1/apps/*/stream", socket => {
    check(socket.url() === base.replace("http:","ws:")+"/api/v1/apps/notes/stream", "unexpected WebSocket URL");
    socket.onMessage(raw => {
      const event = JSON.parse(raw);
      if ("csrf" in event) {
        if (event.csrf !== csrf || event.id !== item.id) { failures.push("handshake rejected"); return; }
        authenticated++;
        viewer ??= socket;
        socket.send(frame);
      } else input.push(event);
    });
    socket.onClose(() => { if (viewer === socket) viewer = undefined; });
  });
  const canvas = page.locator(".hosted-screen canvas");
  const buttons = () => input.filter(event => event.type === "button");
  const touch = async (events, expected, name) => {
    input.length = 0;
    await canvas.evaluate((el, steps) => {
      const rect = el.getBoundingClientRect();
      for (const [action, x, id = 9] of steps) {
        if (action === "scroll") { el.parentElement.scrollLeft = x; continue; }
        el.dispatchEvent(new PointerEvent("pointer"+action, {pointerId:id,pointerType:"touch",isPrimary:true,
          clientX:rect.left+x,clientY:rect.top+50,button:0,bubbles:true}));
      }
    }, events);
    await delay(75);
    const clicks = buttons();
    check(clicks.length === expected && clicks.every((e,i) => e.code === 1 && e.down === (i===0)), name+" emitted "+clicks.length+" button events");
  };
  try {
    await verifyFeedback(browser,base,csrf,target==="dist"?"zh-CN":"en-US");
    await visit(page);
    await open(page);
    await ready(page);
    assert.equal(authenticated,1);
    assert.equal(await page.locator("dialog[open]").count(),0);
    assert.equal(await page.locator("body > .hosted-viewer.floating").count(),1);
    assert.equal(await page.locator(".hosted-viewer [data-pop]").isVisible(),false);
    await page.locator(".hosted-input input").fill("Draft");
    await page.click(".hosted-viewer [data-minimize]");
    await page.click('[data-resources-tab="hardware"]');
    await page.click('[data-resources-tab="apps"]');
    await page.waitForSelector("[data-app-id] .ready");
    await open(page);
    assert.equal(await page.locator(".hosted-viewer").count(),1);
    assert.equal(await page.locator(".hosted-input input").inputValue(),"Draft");
    assert.equal(authenticated,1);
    if (target === "build") {
      for (const name of ["api.js","i18n.js"]) {
        const imports = await page.evaluate(name => performance.getEntriesByType("resource")
          .map(e=>new URL(e.name)).filter(u=>u.pathname==="/"+name).map(u=>u.search), name);
        assert.equal(new Set(imports).size,1,"duplicate "+name);
        assert.ok(imports[0].startsWith("?v="),"missing version on "+name);
      }
    }
    assert.deepEqual(writes,["/api/v1/apps/notes/start"]);
    assert.equal(await page.locator("[data-mode]").innerText(),"Desktop");
    await page.waitForSelector(".hosted-screen.actual-size");
    await touch([["down",50],["move",120],["up",120]],0,"boundary drag");
    await touch([["down",50],["move",120],["move",50],["up",50]],0,"drag back");
    await touch([["down",50],["up",105]],0,"missing move");
    await touch([["down",50],["cancel",50],["up",50]],0,"canceled touch");
    await touch([["down",50],["up",50,10]],0,"mismatched pointer");
    await touch([["up",50]],0,"orphan up");
    await touch([["down",50],["scroll",80],["up",51]],0,"scroll moved");
    await canvas.evaluate(el => el.parentElement.scrollLeft = 0);
    await delay(60);
    await touch([["down",50],["move",52],["up",51]],2,"tap");
    // Exercise a browser-generated tap and native scrolling as well as the
    // synthetic sequences above that deliberately omit pointercancel.
    input.length=0;
    await canvas.tap({position:{x:120,y:80}});
    await until(()=>buttons().length===2,"native tap");
    const cdp=await context.newCDPSession(page);
    const rect=await canvas.boundingBox();
    input.length=0;
    const dispatch=(type,x)=>cdp.send("Input.dispatchTouchEvent",{
      type, touchPoints:type==="touchEnd"?[]:[{x:rect.x+x,y:rect.y+110}],
    });
    await dispatch("touchStart",260);
    for (const x of [240,210,170,120,75]) {
      await dispatch("touchMove",x);
      await delay(24);
    }
    await dispatch("touchEnd");
    await page.waitForFunction(()=>document.querySelector(".hosted-screen").scrollLeft>40);
    assert.equal(buttons().length,0,"native pan clicked");
    await cdp.detach();
    await page.click("[data-size]");
    await page.waitForSelector(".hosted-screen:not(.actual-size)");
    input.length = 0;
    await canvas.evaluate(el => {
      el.dispatchEvent(new WheelEvent("wheel",{deltaX:10,deltaY:0}));
      const original = el.getBoundingClientRect;
      el.getBoundingClientRect = () => new DOMRect(0,0,0,0);
      el.dispatchEvent(new WheelEvent("wheel",{deltaY:1}));
      el.dispatchEvent(new PointerEvent("pointermove",{pointerType:"mouse",isPrimary:true}));
      el.getBoundingClientRect = original;
    });
    await delay(80);
    check(!buttons().length && !input.some(e=>e.type==="move"), "horizontal wheel or empty geometry");
    input.length=0;
    await canvas.click();
    await until(()=>buttons().length===2,"mouse click");
    check(buttons().every(e => Math.abs(e.x-640)<5 && Math.abs(e.y-400)<5), "fitted mouse coordinates");
    input.length=0;
    await canvas.evaluate(el=>el.dispatchEvent(new WheelEvent("wheel",{deltaY:10})));
    await until(()=>buttons().length===2,"vertical wheel");
    assert.deepEqual(buttons().map(e=>e.code),[5,5]);
    await page.locator(".hosted-input input").fill("a\tb\u007f中");
    await page.click(".hosted-input button[type=submit]");
    await delay(80);
    check(!input.some(e=>e.type==="text" && /\p{Cc}/u.test(e.text)), "control characters in IME");
    check(input.some(e=>e.type==="text" && e.text==="a b中"),"printable IME text lost");
    input.length=0;
    const field=page.locator(".hosted-input input");
    const commit=async text=>{
      await field.fill(text);
      await page.click(".hosted-input button[type=submit]");
    };
    const sample="Case ABC xyZ 甲";
    await commit(sample);
    const mixed="AaZz ABCDEFGHIJKLMNOPQRSTUVWXYZ 0123456789 !@#$%^&*()_+{}:<>? 乙";
    await commit(mixed);
    const long="aZ1!甲bB?".repeat(8);
    await commit(long);
    await commit(long);
    await field.focus();
    const ime=await context.newCDPSession(page);
    await ime.send("Input.imeSetComposition",{text:"jia",selectionStart:3,selectionEnd:3});
    await ime.send("Input.insertText",{text:"甲AbZ"});
    await ime.detach();
    await page.click(".hosted-input button[type=submit]");
    await page.keyboard.down("Shift");
    for (const key of ["KeyA","KeyB","KeyC"]) await page.keyboard.press(key);
    await page.keyboard.up("Shift");
    const typed=()=>input.filter(e=>e.type==="text"||e.type==="key");
    await until(()=>typed().length>=13,"text and physical keys");
    assert.deepEqual(typed().filter(e=>e.type==="text").map(e=>e.text),[sample,mixed,long,long,"甲AbZ"]);
    assert.deepEqual(typed().filter(e=>e.type==="key").map(e=>e.down?e.code:-e.code),[50,38,-38,56,-56,54,-54,-50]);
    await page.click("[data-mode]");
    await page.click("[data-mode]");
    await until(()=>input.filter(e=>e.type==="view").length===2,"desktop toggle");
    assert.deepEqual(input.filter(e=>e.type==="view").map(e=>e.desktop),[true,false]);
    const other=await context.newPage();
    await visit(other);
    await open(other);
    await ready(other);
    await ready(page);
    await close(other);
    await other.close();
    const dropped=viewer;
    viewer=undefined;
    await dropped.close({code:4000});
    await until(()=>authenticated===3,"reconnect with fresh proof");
    await ready(page);
    await close(page);
    await page.waitForSelector("[data-app-id] .ready");
    assert.equal(writes.filter(p=>p.endsWith("/stop")).length,0);
    // A refresh started before Stop must not restore the old running
    // state or re-enable controls while the write is pending.
    holdList=new Promise(done=>releaseList=done);
    const beforeStop=listReads;
    await page.click("[data-app-refresh]");
    await until(()=>listReads>beforeStop,"refresh before stop");
    pending=new Promise(done=>release=done);
    await page.click('[data-act="stop"]');
    await until(()=>writes.at(-1).endsWith("/stop"),"stop request");
    const stale=page.waitForResponse(r=>r.url()===base+"/api/v1/apps");
    releaseList();
    await (await stale).finished();
    await page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
    assert.equal(await page.locator('[data-act="stop"]').isDisabled(),true,"stale list re-enabled Stop");
    assert.equal(await page.locator("[data-app-id] .browser-state").innerText(),"Stopping…");
    holdList=undefined;
    release();
    await page.waitForSelector("[data-app-id] .stopped");
    assert.equal(writes.filter(p=>p.endsWith("/stop")).length,1);
    pending = new Promise(done => release=done);
    const count = writes.length;
    await open(page);
    await until(()=>writes.length>count,"cold start");
    await page.click('[data-resources-tab="hardware"]');
    await page.click('[data-resources-tab="apps"]');
    await page.waitForSelector("[data-app-id] .stopped");
    const previous = listReads;
    release();
    await delay(450);
    check(!await page.locator(".hosted-viewer").count(), "stale start opened a viewer");
    check(listReads>previous && await page.locator("[data-app-id] .ready").count()===1, "current panel missed refresh");
    if (await page.locator(".hosted-viewer").count()) await close(page);
    // A slow refresh belongs to the current visit only. Returning while
    // the old HTTP response is held must start a fresh read immediately.
    holdList=new Promise(done=>releaseList=done);
    const prior=listReads;
    await page.click("[data-app-refresh]");
    await until(()=>listReads>prior,"list refresh");
    await page.click('[data-resources-tab="hardware"]');
    await until(()=>abandoned===1,"the abandoned list request was not aborted");
    holdList=delay(10350);
    item.state="stopped";
    await page.click('[data-resources-tab="apps"]');
    await page.waitForSelector("[data-app-loading]:visible");
    assert.match(await page.locator("[data-app-loading]").innerText(),/WSL/);
    await page.waitForSelector("[data-app-id] .stopped",{timeout:14000});
    assert.equal(await page.locator("[data-app-loading]:visible").count(),0);
    assert.equal(await page.locator("[data-app-alert]").innerText(),"");
    holdList=undefined;
    releaseList();
    assert.equal(listReads-prior,2,"extra requests during cold start");
    // Return to a prepared editor. Serve its metadata immediately, then
    // model a timeout of both WSL reads followed by one successful read.
    await page.click('[data-resources-tab="hardware"]');
    simulateWSL=true;
    item.state="error";
    item.problem="app_timeout";
    holdList=new Promise(done=>releaseList=done);
    const skipped=listReads;
    await page.click('[data-resources-tab="apps"]');
    await page.waitForSelector("[data-app-id] .checking");
    await page.click('[data-resources-tab="hardware"]');
    await delay(500);
    assert.equal(listReads,skipped+1,"quick tab switch should only read metadata");
    const first=listReads;
    await page.click('[data-resources-tab="apps"]');
    await page.waitForSelector("[data-app-id] .checking",{timeout:3000});
    await until(()=>listReads===first+2,"expected summary and one engine read");
    holdList=undefined;
    releaseList();
    await page.getByText("Unknown",{exact:true}).waitFor();
    assert.match(await page.locator("[data-app-id] .app-warning").innerText(),/automatically/);
    item.state="stopped";
    delete item.problem;
    await page.waitForSelector("[data-app-id] .stopped");
    assert.deepEqual(retries,[["notes"]],"automatic recovery must only check timed-out apps");
    assert.equal(await page.locator('[data-app-id="other"] .ready').count(),1,"recovery lost the other editor");
    assert.equal(await page.locator("[data-app-id] .app-warning").count(),0);
    item.state="error";
    item.problem="app_timeout";
    await page.click("[data-app-refresh]");
    await page.getByText("Unknown",{exact:true}).waitFor();
    await page.click('[data-resources-tab="hardware"]');
    await delay(2400);
    assert.equal(retries.length,1,"delayed recovery escaped the apps visit");
    await page.click('[data-resources-tab="apps"]');
    await until(()=>retries.length===2,"new visit did not get its own recovery");
    await page.locator("[data-app-id] .app-warning").filter({hasText:/Refresh later/}).waitFor();
    const exhausted=listReads;
    await delay(2400);
    assert.equal(listReads,exhausted,"persistent timeout caused polling");
    assert.equal(await page.locator('[data-app-id="notes"] .browser-state').innerText(),"Unknown");
    item.problem="app_wsl";
    await page.click("[data-app-refresh]");
    await page.getByText("Unavailable",{exact:true}).waitFor();
    assert.match(await page.locator("[data-app-id] .app-warning").innerText(),/selected WSL distribution/);
    await delay(2400);
    assert.equal(retries.length,2,"dependency errors must not trigger recovery");
    delete item.problem;
    item.state="busy";
    for (let n=0; n<3; n++) {
      const before=listReads;
      await page.click("[data-app-refresh]");
      await until(()=>listReads>before,"busy reload");
      await delay(90);
    }
    const reads=listReads;
    await delay(3300);
    check(listReads-reads===1,"busy refresh requests="+(listReads-reads));
    if (failures.length) throw new Error(failures.join(", "));
    simulateWSL=false;
    item.state="stopped";
    pending=undefined;
    await page.click("[data-app-refresh]");
    await page.waitForSelector("[data-app-id] .stopped");
    await page.click(".app-menu summary");
    await page.click('[data-act="rebuild"]');
    await page.waitForSelector("[data-app-id] .ready");
    await page.click(".app-menu summary");
    await page.click('[data-act="delete"]');
    await page.waitForSelector("[data-app-id] .archived");
    await page.click('[data-act="purge"]');
    assert.ok(!writes.some(path=>path.endsWith("/purge")), "purge without matching name");
    await page.click('[data-act="restore"]');
    await page.waitForSelector("[data-app-id] .stopped");
    item.state="sleeping";
    await page.click("[data-app-refresh]");
    await page.waitForSelector("[data-app-id] .sleeping");
    assert.equal(scans,3,"status refresh enumerated environments");
    if (failures.length) throw new Error(failures.join(", "));
    console.log(target+" passed: English, authenticated start, parallel viewers, reconnect, touch, mouse, IME, stale callbacks, WSL summary, timeout recovery, cancellation, bounded retries, polling");
  } finally {
    releaseList?.();
    release?.();
    await context.close();
    server.close();
  }
}

try {
  for (const target of ["build","dist"]) {
    try { await verify(target); }
    catch (e) { console.error(target+": "+e.message); process.exitCode=1; }
  }
} finally { await browser.close(); }
