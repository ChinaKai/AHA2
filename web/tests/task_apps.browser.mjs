// Both production entry points, real routing, panels, input and CSP. Only
// the owner API and editor transport are fixtures, with no external services.
import assert from "node:assert/strict";
import {randomUUID} from "node:crypto";
import {readFile, mkdir} from "node:fs/promises";
import {createServer} from "node:http";
import {extname, resolve, sep} from "node:path";
import {pathToFileURL} from "node:url";
import {setTimeout as delay} from "node:timers/promises";

const root = resolve(import.meta.dirname,"../..");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE ||
  resolve(root,".tools/web-validation/node_modules/playwright/index.mjs")));
const csp = (await readFile(resolve(root,"internal/httpapi/server.go"),"utf8")).match(/Set\("Content-Security-Policy", "([^"]+)"\)/)[1];
const browser = await chromium.launch({executablePath:process.env.AHA_BROWSER_EXECUTABLE,headless:true});
const shots = process.env.AHA_BROWSER_SCREENSHOT_DIR;
if (shots) await mkdir(shots,{recursive:true});
const time = "2026-12-20T12:00:00Z";
const tasks = ["A","B"].map(id => ({id,code:"task-"+id,title:"Editor "+id,status:"waiting_user",
  project_id:"project-"+id,workspace_id:"workspace-"+id,collaboration_mode:"single",max_agents:1,created_at:time,updated_at:time}));
const apps = ["notes","extra"].map(id => ({id,name:id === "notes" ? "Notes" : "Draft",template:"editor",location:"Linux",state:"running"}));

// A touch can begin on the pet, open its panel on pointerup, then dispatch
// a synthetic click on the field without focusing it. Use physical coordinates
// throughout, including the left edge where an ordinary center click misses it.
async function checkInput(page, inputs, pointer, width) {
  const canvas = page.locator(".hosted-screen canvas");
  const press = async (selector, point) => {
    const control = page.locator(".hosted-input " + selector);
    const box = await control.boundingBox();
    const [x,y] = point || [box.x + box.width / 2, box.y + box.height / 2];
    await control.evaluate((el, pointer) => {
      const events = [];
      const controller = new AbortController();
      const types = ["pointerdown","pointerup","click","focusin"];
      if (pointer === "touch") types.push("touchstart");
      for (const type of types) {
        document.addEventListener(type, e => {
          events.push([type, el.contains(e.target), e.pointerType]);
        }, {capture:true,signal:controller.signal});
      }
      window.finishInputTrace = () => {
        controller.abort();
        return {events, focused:document.activeElement === el, panel:!document.querySelector("#assistant-panel").hidden};
      };
    },pointer);
    if (pointer === "touch") await page.touchscreen.tap(x,y);
    else await page.mouse.click(x,y);
    const trace = await page.evaluate(()=>{const result=window.finishInputTrace(); delete window.finishInputTrace; return result;});
    const label = `${selector} ${pointer} (${x},${y}) ${JSON.stringify(trace)}`;
    for (const type of ["pointerdown","pointerup","click","focusin",...(pointer==="touch"?["touchstart"]:[])]) {
      const hits=trace.events.filter(e=>e[0]===type && e[1]);
      assert.equal(hits.length,1,label);
      if (type.startsWith("pointer")) assert.equal(hits[0][2],pointer,label);
    }
    assert.equal(trace.panel,false,label);
    if (selector==='[type="submit"]') assert.ok(await canvas.evaluate(el=>document.activeElement===el),label);
    else assert.ok(trace.focused,label);
  };
  const field = await page.locator(".hosted-input input").boundingBox();
  await canvas.click();
  await press("input",width===320 ? [40,756] : [field.x+10,field.y+field.height/2]);
  await canvas.click();
  await press("input");
  const start = inputs.length;
  await page.keyboard.insertText("笔记");
  await press('[type="submit"]');
  await press("[data-enter]");
  await press("[data-back]");
  for (let n=0; n<100 && !inputs.slice(start).some(e=>e.type==="key" && e.code===22 && !e.down); n++) await delay(10);
  const sent=inputs.slice(start);
  assert.deepEqual(sent.filter(e=>e.type==="text").map(e=>e.text),["笔记"]);
  assert.deepEqual(sent.filter(e=>e.type==="key").map(e=>e.down?e.code:-e.code),[36,-36,22,-22]);
}

// Controls outside an app handoff should retain the browser's own selection
// behavior. Do not require a particular native browser bug to reproduce.
async function nativeShiftClick(page,chat) {
  const observed=await page.evaluateHandle(()=>{
    const result=[];
    // A resize may have replaced the composer before the mouse went down.
    window.addEventListener("mousedown",e=>result.push(e.target===document.querySelector("#message-form textarea"),!e.defaultPrevented),{once:true});
    return result;
  });
  const r=await chat.boundingBox();
  await page.keyboard.down("ShiftLeft");
  await page.mouse.click(r.x+r.width/2,r.y+r.height/2,{delay:70});
  await page.keyboard.up("ShiftLeft");
  assert.deepEqual(await observed.jsonValue(),[true,true]);
  await observed.dispose();
}

// Shift-click can report a click and focusin on the right editor, then
// select the previous draft or silently discard every subsequent key.
async function checkEditorSwitch(page, chat, inputs) {
  const field = page.locator(".hosted-input input");
  const canvas = page.locator(".hosted-screen canvas");
  const reach = async (control, shift, inset) => {
    const r = await control.boundingBox();
    if (shift) await page.keyboard.down("ShiftLeft");
    await page.mouse.click(r.x + (inset ?? r.width / 2), r.y + r.height / 2, {delay:70});
    if (shift) await page.keyboard.up("ShiftLeft");
  };
  const type = async text => {
    for (const key of text) await page.keyboard.press(key);
  };
  const selection = el => [el === document.activeElement, el.selectionStart, el.selectionEnd];
  const selectWithin = async control => {
    await page.keyboard.press("Home");
    await reach(control,true);
    const [active,start,end] = await control.evaluate(selection);
    assert.ok(active && start === 0 && end > start,"same-editor Shift selection");
  };
  const cross = async (target, text, wait, fromCanvas = false) => {
    const other = target === chat ? field : chat;
    const previous = await target.inputValue();
    const draft = await other.inputValue();
    await delay(50);
    const start = inputs.length;
    const trace = await target.evaluateHandle(el => {
      const controller = new AbortController();
      const events = [];
      for (const type of ["pointerdown","focusout","focusin","pointerup","click","keyup","beforeinput","input","submit"]) {
        document.addEventListener(type, e => {
          if (type === "keyup" && e.key !== "Shift") return;
          events.push([type,e.target === el]);
        }, {capture:true, signal:controller.signal});
      }
      return () => { controller.abort(); return events; };
    });
    await reach(target,true);
    await delay(wait);
    assert.deepEqual(await target.evaluate(selection),[true,previous.length,previous.length]);
    await type(text);
    await delay(50);
    const events = await trace.evaluate(finish=>finish());
    await trace.dispose();
    for (const type of ["pointerdown","focusin","pointerup","click","keyup"]) {
      assert.deepEqual(events.filter(([kind])=>kind===type),[[type,true]]);
    }
    for (const type of ["beforeinput","input"]) {
      const writes = events.filter(([kind])=>kind===type);
      assert.equal(writes.length,text.length);
      assert.ok(writes.every(([,hit])=>hit));
    }
    assert.ok(!events.some(([kind])=>kind==="submit"));
    assert.equal(await target.inputValue(),previous+text);
    assert.equal(await other.inputValue(),draft);
    const end = previous.length + text.length;
    assert.deepEqual(await target.evaluate(selection),[true,end,end]);
    const remote = inputs.slice(start).filter(e=>e.type!=="heartbeat");
    assert.deepEqual(remote,fromCanvas ? [{type:"key",code:50,down:true},{type:"release"}] : []);
  };

  // The divider keeps its full 9px drag surface, outside the field.
  const divider = page.locator("#task-tool-resizer");
  const handle = await divider.boundingBox();
  const initial = await field.boundingBox();
  const y = initial.y + initial.height / 2;
  await page.mouse.move(handle.x+handle.width/2,y);
  await page.mouse.down();
  await page.mouse.move(handle.x-36,y,{steps:4});
  await page.mouse.up();
  assert.ok((await field.boundingBox()).width > initial.width + 20);
  await divider.dblclick();
  assert.ok(Math.abs((await field.boundingBox()).x-initial.x)<1);
  for (const dx of [1,3,5]) {
    await reach(chat,false);
    await reach(field,false,dx);
    assert.ok(await field.evaluate(el=>el===document.activeElement),"input left +"+dx);
  }

  await type("draft902");
  await cross(chat,"tochat314",300);
  await selectWithin(chat);
  await cross(field,"toapp314",50);
  await selectWithin(field);
  for (const wait of [50,680]) {
    await reach(chat,false);
    await page.keyboard.press("Control+a");
    await type("plain740");
    await reach(field,false);
    await page.keyboard.press("Control+a");
    await type("EditA1");
    const start = inputs.length;
    await reach(page.locator('.hosted-input [type="submit"]'),false);
    assert.ok(await canvas.evaluate(el=>document.activeElement===el));
    await delay(60);
    assert.deepEqual(inputs.slice(start).filter(e=>e.type==="text"),[{type:"text",text:"EditA1"}]);
    await cross(chat,"aftershift740",wait,true);
  }

  // Only the letterbox and the actual history background count as blank
  // clicks. Check the hit and the intervening body focus before typing.
  const history = page.locator("#conversation-list.messages");
  const screen = page.locator(".hosted-screen");
  const width = page.viewportSize().width;
  const blank = async (area, x, y) => {
    await reach(canvas,false);
    assert.ok(await canvas.evaluate(el=>document.activeElement===el));
    await delay(60);
    const start = inputs.length;
    const hits = await area.evaluateHandle(el=>{
      const events=[];
      for (const type of ["pointerdown","pointerup","click"]) {
        document.addEventListener(type,e=>events.push(e.target===el),{capture:true,once:true});
      }
      return events;
    });
    await page.mouse.click(x,y,{delay:60});
    await delay(60);
    assert.deepEqual(await hits.jsonValue(),[true,true,true]);
    await hits.dispose();
    assert.ok(await page.evaluate(()=>document.activeElement===document.body && getSelection().isCollapsed));
    assert.deepEqual(inputs.slice(start).filter(e=>e.type!=="heartbeat"),[{type:"release"}]);
  };
  await reach(field,false);
  await type("draft902");
  for (const area of [screen,history]) {
    await reach(chat,false);
    await page.keyboard.press("Control+a");
    await type("ch0");
    if (area===screen) await blank(screen,...(width===1440?[1130,287]:[width-126,305]));
    else await blank(history,520,335);
    await cross(chat,area===screen?"appgap":"barecode",200);
    assert.ok(await page.evaluate(()=>getSelection().isCollapsed));
    assert.equal(await field.inputValue(),"draft902");
  }

  // An intentional drag into message text must remain native, even when
  // it starts in the same empty area as the single click above.
  await reach(canvas,false);
  const message=await history.locator('[data-message-id="chat"] p').first().boundingBox();
  await page.mouse.move(520,335);
  await page.mouse.down();
  await page.mouse.move(message.x+3,message.y+message.height/2,{steps:8});
  await page.mouse.up();
  assert.ok(await page.evaluate(()=>!getSelection().isCollapsed && getSelection().toString().length>0));
  await nativeShiftClick(page,chat);
  await reach(field,false);
  await page.keyboard.press("Control+a");
  await page.keyboard.press("Backspace");
}

async function check(base, target, width, language, petOn, sharing = false, following = false) {
  const zh = language === "zh-CN";
  const context = await browser.newContext({viewport:{width,height:width<500?844:920},locale:language,hasTouch:true});
  const page = await context.newPage();
  const csrf = randomUUID();
  const errors = [], starts = [], inputs = [], changes = [], sockets = [];
  let pending, release, empty = true;
  const grants = new Map();
  const summaries = [], writes = [];
  let holdSummary, holdWrite, lists = 0, desktop = false, browserShared = false;
  const serverTime = () => (Date.now()+60000)*1000; // client and server clocks differ
  let holdFrame = false;
  const follows = [];
  if (sharing || following) {
    grants.set("A/notes",randomUUID());
    empty = false;
  }
  page.setDefaultTimeout(5500);
  page.on("pageerror",e=>errors.push(e.message));
  const capture = async name => {
    if (shots) await page.screenshot({path:resolve(shots,`${target}-apps-${width}-${language}-${petOn?"visible":"off"}-${name}.png`)});
  };
  await page.route("**/api/v1/**",async route=>{
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.slice("/api/v1/".length);
    const send = json => route.fulfill({json});
    if (req.method() !== "GET" && path !== "system/update/check") writes.push(path);
    if (path==="auth/status") return send({authenticated:true,owner_id:"test",username:"tester",csrf_token:csrf});
    if (path==="settings/general") return send({general:{language}});
    if (path==="assistant") return send({assistant:{enabled:false,...(petOn?{}:{pet_enabled:false})},messages:[],models:[],tools:[]});
    if (path==="tasks") return send({tasks,counts:{}});
    if (path==="workspaces") return send({workspaces:tasks.map(t=>({id:t.workspace_id,project_id:t.project_id,name:"Lab "+t.id,transport:"native",health:"ready"}))});
    if (path==="projects") return send({projects:tasks.map(t=>({id:t.project_id,name:"Project "+t.id}))});
    if (path==="apps") return send({instances:apps,location:"linux"});
    if (/^apps\/.+\/start$/.test(path)) {
      assert.equal(req.method(),"POST");
      assert.ok(req.headers()["x-csrf-token"]===csrf);
      starts.push(path);
      if (pending) await pending;
      return send({ok:true});
    }
    const task = tasks.find(t=>path.split("/")[1]===t.id);
    if (!task) return send({});
    if (path==="tasks/"+task.id) return send({task,agents:[{agent_id:"main",role:"main",status:"idle",backend:"agy",
      runtime_config_valid:true,model_source:"agy_native",wire_model:"default",filesystem:"workspace-write",approval:"never"}],turns:[],memory:{}});
    if (path.includes("/conversation")) return send({conversation:{items:url.searchParams.has("after")?[]:[
      {task_id:task.id,id:"chat",sequence:1,category:"chat",kind:"user_message",summary:zh?"请在编辑器里记录今天的安排。":"Please record today's plan in the editor.",created_at:time}
    ],latest_sequence:1}});
    if (path.endsWith("/channel-routes")) return send({destinations:[],contacts:[],members:[]});
    if (path.endsWith("/mail")) return send({accounts:[],messages:[],templates:[]});
    if (path.endsWith("/desktop")) return send({status:{supported:true,foreground_supported:true,shared_control_supported:true,targets_supported:sharing,session:desktop?{id:"session",controller:"shared",window:{title:"Notes"}}:null}});
    if (path.endsWith("/desktop/windows")) return send({windows:[]});
    if (path.endsWith("/desktop/targets")) return send({targets:{
      desktops:[{id:"work",name:"Work",current:true}],desktop_switch_supported:true,
      monitors:[{id:"primary",name:"DISPLAY1",width:1920,height:1080,primary:true}],
      windows:[{id:"window",title:"Project notes",process:"Editor"}],
    }});
    if (path.endsWith("/browser")) return send({browser:{profiles:[{id:"lab",name:"Lab",state:"idle",browser_kind:"edge"}],
      supports_windows:true,host:{available:true,edge_available:true},grants:browserShared?[{status:"active",profile_id:"lab"}]:[],tabs:[]}});
    if (path.endsWith("/apps")) {
      if (req.method()==="POST") {
        const body = req.postDataJSON();
        if (holdWrite) await holdWrite;
        assert.ok(req.headers()["x-csrf-token"]===csrf && task.id==="A" && apps.some(a=>a.id===body.id));
        const key = task.id+"/"+body.id;
        changes.push(body.action);
        if (body.action==="share") grants.set(key,randomUUID());
        else {assert.ok(body.grant===grants.get(key)); grants.delete(key);}
      } else if (url.searchParams.get("summary")==="1") {
        const shared = apps.some(app=>grants.has(task.id+"/"+app.id));
        summaries.push(task.id);
        if (holdSummary) await holdSummary;
        return send({shared});
      } else lists++;
      return send({server_time_us:serverTime(),instances:empty?[]:apps.map(app=>({...app,state:sharing?"stopped":"running",grant:grants.get(task.id+"/"+app.id)}))});
    }
    return send({});
  });
  await page.addInitScript(task=>{
    window.EventSource = class extends EventTarget {
      constructor(url) {
        super();
        if (url.includes("/tasks/")) window.taskEvents = this;
      }
      close(){}
    };
    sessionStorage.setItem("aha2.navigation",JSON.stringify({view:"tasks",taskID:task.id,task,agentID:"main"}));
  },tasks[0]);
  const frame = Buffer.from(await page.evaluate(()=>{
    const c=document.createElement("canvas");
    c.width=1280; c.height=800;
    const ctx=c.getContext("2d");
    ctx.fillStyle="#ffffff";ctx.fillRect(0,0,1280,800);
    ctx.fillStyle="#e7edf6";ctx.fillRect(0,0,1280,74);
    ctx.fillStyle="#284466";ctx.font="bold 28px sans-serif";ctx.fillText("Notes.txt   ·   Editor",30,47);
    ctx.font="32px monospace";
    ["Today","", "09:00   Check shared notes","10:30   Review changes","14:00   Team meeting"].forEach((line,i)=>ctx.fillText(line,48,145+i*56));
    ctx.fillRect(48,398,3,35);
    return c.toDataURL("image/jpeg").split(",")[1];
  }),"base64");
  await page.routeWebSocket("**/api/v1/apps/*/stream",socket=>{
    socket.onMessage(raw=>{
      const e=JSON.parse(raw);
      if ("csrf" in e) {
        assert.ok(e.csrf===csrf && socket.url().endsWith("/"+e.id+"/stream"));
        sockets.push(socket);
        follows.push(e.follow);
        if (!holdFrame) socket.send(frame);
      } else inputs.push(e);
    });
  });
  const click = selector => page.locator(selector).click();
  const viewer = page.locator(".hosted-viewer");
  const chat = page.locator("#message-form textarea:enabled");
  const action = kind => click(`[data-task-app-action="${kind}"]`);
  const ready = () => page.waitForSelector(".hosted-status[hidden]",{state:"attached"});
  const tab = '[data-task-tool="browser"]';
  const surface = name => click(`[data-desktop-surface="${name}"]`);
  const fits = async selector => {
    const metrics=await page.locator(selector).evaluate(el=>{
      const r=el.getBoundingClientRect();
      return [r.x,r.right,r.width,el.clientWidth,el.scrollWidth];
    });
    const [left,right,w,client,scroll]=metrics;
    assert.ok(left>=-1 && right<=width+1 && w>0 && scroll<=client+1,selector+" "+metrics);
  };
  try {
    await page.goto(base);
    await chat.waitFor();
    await page.waitForSelector('[data-message-id="chat"]');
    const indicator = async active => {
      const dot = page.locator(tab+" .task-tool-status-dot");
      await dot.waitFor({state:active?"visible":"detached"});
      assert.equal(await dot.count(),active?1:0);
      assert.equal(await page.locator(tab).getAttribute("aria-description"),active?(zh?"已共享":"Shared"):null);
      assert.equal(await page.locator(tab).evaluate(b=>b.classList.contains("connected")),active);
    };
    if (following) {
      const selected = () => page.waitForSelector('[data-task-app-action="revoke"]:enabled');
      const emit = async (stamp = serverTime(), id = "notes", task_id = "A", type = "app_opened") => {
        await page.evaluate(([type, data]) => window.taskEvents.dispatchEvent(new MessageEvent(type, {data:JSON.stringify(data)})),
          [type, {task_id,id,opened_at_us:stamp}]);
        return stamp;
      };
      const count = async n => {
        for (let i=0; i<100 && sockets.length<n; i++) await delay(10);
        assert.equal(sockets.length,n);
      };
      const idle = async n => {
        await delay(100);
        assert.equal(await viewer.count(),0);
        assert.equal(sockets.length,n);
        assert.equal(starts.length,0);
      };
      const hidden = value => page.evaluate(value=>{
        Object.defineProperty(document,"hidden",{value,configurable:true});
        document.dispatchEvent(new Event("visibilitychange"));
      },value);
      const select = id => page.selectOption(".task-app-controls select",id);
      const openPanel = async () => { await click(tab); await surface("apps"); await selected(); };
      const collapsed = await emit();
      await openPanel();
      await emit(collapsed);
      await emit(serverTime()-11000000);
      await emit(serverTime(),"notes","B");
      await emit(serverTime(),"extra");
      await emit(serverTime(),"notes","A","update");
      await surface("display");
      await emit();
      await delay(60);
      const away = serverTime();
      await surface("apps");
      await selected();
      await emit(away); // first delivery after returning to the same selection
      await idle(0);
      await select("extra");
      await emit(serverTime(),"extra"); // selected, but no grant
      const previous = serverTime();
      await select("notes");
      await emit(previous);
      await hidden(true);
      await emit();
      await hidden(false);
      await idle(0);
      holdFrame=true;
      await emit();
      await count(1);
      await surface("browser");
      await surface("apps");
      await selected();
      sockets[0].send(frame);
      await idle(1);
      await emit();
      await count(2);
      await select("extra");
      await select("notes");
      sockets[1].send(frame);
      await idle(2);
      await emit();
      await count(3);
      await hidden(true);
      await hidden(false);
      sockets[2].send(frame);
      await idle(3);
      await emit();
      await count(4);
      await action("revoke");
      await page.waitForSelector('[data-task-app-action="share"]:enabled');
      sockets[3].send(frame);
      await emit();
      await idle(4);
      await action("share");
      await selected();
      await delay(80);
      await emit();
      await count(5);
      await sockets[4].close({code:1008,reason:"app_stopped"});
      await idle(5);
      assert.ok(await page.locator('[data-task-app-action="open"]').isVisible());
      if (width>900) {
        await chat.click();
        await page.keyboard.type("draft-keep");
        await chat.evaluate(el=>el.setSelectionRange(2,5,"backward"));
      }
      const first = await emit();
      await count(6);
      assert.deepEqual(follows[5],{task_id:"A",opened_at_us:first});
      await emit(first);
      await emit();
      if (width<=900) await action("open"); // join the pending connection
      sockets[5].send(frame);
      await ready();
      await fits(".hosted-window header");
      if (width>900) {
        assert.deepEqual(await chat.evaluate(el=>[document.activeElement===el,el.value,el.selectionStart,el.selectionEnd,el.selectionDirection]),
          [true,"draft-keep",2,5,"backward"]);
        await Promise.all([page.keyboard.type("keyboard",{delay:25}), delay(55).then(()=>emit())]);
        assert.equal(await chat.inputValue(),"drkeyboard-keep");
        assert.ok(await chat.evaluate(el=>document.activeElement===el));
      }
      assert.equal(inputs.filter(i=>i.type!=="heartbeat").length,0);
      await click("[data-pop]");
      const placement = await viewer.boundingBox();
      await emit();
      assert.deepEqual(await viewer.boundingBox(),placement);
      await click("[data-minimize]");
      const minimized = await emit();
      assert.ok(!await viewer.isVisible());
      assert.equal(sockets.length,6);
      await click("[data-restore-app]");
      const late = serverTime();
      await click(".hosted-viewer [data-close]");
      await emit(minimized);
      await emit(late);
      const beforeReconnect = serverTime();
      await delay(50);
      await page.evaluate(()=>{for(const name of ["error","open"]) window.taskEvents.dispatchEvent(new Event(name));});
      await emit(first);
      await selected();
      await emit(beforeReconnect);
      await idle(6);
      await emit();
      await count(7);
      await click(tab);
      await page.waitForSelector("#desktop-tool",{state:"detached"});
      sockets[6].send(frame);
      await openPanel();
      await idle(7);
      if (width>900) {
        await click("#pin-task-tool");
        await page.evaluate(()=>{window.oldSource=window.taskEvents;});
        await click('[data-task-band-open="B"]');
        await page.waitForSelector('#desktop-tool[data-task-id="B"]');
        await click('[data-task-band-open="A"]');
        await selected();
        await page.evaluate(stamp=>window.oldSource.dispatchEvent(new MessageEvent("app_opened",{
          data:JSON.stringify({task_id:"A",id:"notes",opened_at_us:stamp}),
        })),serverTime());
        await idle(7);
      }
      holdFrame=false;
      await action("open");
      await ready();
      await count(8);
      assert.deepEqual(starts,["apps/notes/start"]);
      assert.equal(follows[7],undefined);
      assert.deepEqual(errors,[]);
      console.log(target,width,language,"live follow, cancellation, chat, layout and manual fallback passed");
      return;
    }
    if (sharing) {
      const changed = (type="app_grant_changed") => page.evaluate(type=>window.taskEvents.dispatchEvent(new MessageEvent("update",{
        data:JSON.stringify({type,sequence:window.seq=(window.seq||0)+1}),
      })),type);
      await indicator(true);
      assert.equal(await page.locator("#desktop-tool").count(),0);
      assert.deepEqual(summaries,["A"]);
      assert.equal(lists,0);
      await capture("collapsed");
      await page.reload();
      await indicator(true);
      assert.equal(lists,0);
      await click(tab);
      await page.waitForSelector('[data-task-apps].active-target .desktop-surface-dot:visible');
      assert.equal(await page.locator("#desktop-control-mode,#desktop-targets-popover,[data-desktop-popover=targets]").count(),0);
      await page.waitForSelector("#desktop-monitor:enabled");
      await page.selectOption("#desktop-window",JSON.stringify({kind:"desktop",id:"work"}));
      assert.ok(await page.locator("#desktop-share").isEnabled());
      await fits("#desktop-display-target");
      await capture("display");
      await surface("browser");
      await page.waitForSelector("#desktop-browser-attach:enabled");
      await fits("#desktop-browser-target");
      assert.match(await page.locator("#desktop-browser-control").innerText(),zh?/允许 Agent 按需打开/:/Allow Agent to open on demand/);
      await capture("browser");
      await surface("apps");
      await page.waitForSelector('[data-task-app-action="revoke"]:enabled');
      await indicator(true);
      await capture("only");
      assert.deepEqual(writes,[]);
      await page.selectOption(".task-app-controls select","extra");
      await indicator(true);
      await action("share");
      await page.waitForSelector('[data-task-app-action="revoke"]:enabled');
      await action("revoke");
      await page.waitForSelector('[data-task-app-action="share"]:enabled');
      await indicator(true);
      // Other entries can grant or revoke while the Apps tab remains visible.
      desktop = browserShared = true;
      await changed("browser_grant_changed");
      const active = page.locator("[data-desktop-surface].active-target");
      await active.nth(2).waitFor();
      await indicator(true);
      grants.clear();
      await changed();
      await page.waitForSelector('[data-task-apps]:not(.active-target)');
      await indicator(true);
      desktop = false;
      await changed("desktop_session_changed");
      await page.waitForSelector('[data-desktop-surface="display"]:not(.active-target)');
      assert.equal(await active.count(),1);
      await indicator(true);
      browserShared = false;
      await changed("browser_grant_changed");
      await indicator(false);
      assert.equal(await active.count(),0);
      grants.set("A/extra",randomUUID());
      await changed();
      await page.waitForSelector('[data-task-app-action="revoke"]:enabled');
      await indicator(true);
      if (width>900) await click("#pin-task-tool");
      await indicator(true);
      await click(tab);
      await indicator(true);
      // Return a pre-revoke snapshot after the panel has already applied the write.
      const hold = async () => {
        holdSummary = new Promise(done=>release=done);
        const read = page.waitForRequest(r=>r.url().includes("/apps?summary=1"));
        await changed();
        await read;
        await delay(50);
        holdSummary = null;
      };
      await hold();
      await click(tab);
      await surface("apps");
      await page.selectOption(".task-app-controls select","extra");
      await action("revoke");
      await indicator(false);
      release();
      await delay(150);
      await indicator(false);
      // A late write still changes the server even when the pane is gone.
      holdWrite = new Promise(done=>release=done);
      const writing = page.waitForRequest(r=>r.url().endsWith("/apps") && r.method()==="POST");
      await action("share");
      await writing;
      await click(tab);
      await page.waitForSelector("#desktop-tool",{state:"detached"});
      await indicator(false);
      release();
      await indicator(true);
      grants.clear();
      await changed();
      await indicator(false);
      await click(tab);
      await page.waitForSelector("#desktop-tool");
      if (width>900) {
        await click("#pin-task-tool");
        await surface("display");
        grants.set("A/notes",randomUUID());
        await hold();
        await click('[data-task-band-open="B"]');
        await page.waitForSelector('#desktop-tool[data-task-id="B"]');
        release();
        await delay(150);
        await indicator(false);
        assert.equal(await page.locator("[data-task-apps].active-target").count(),0);
        await click('[data-task-band-open="A"]');
        await indicator(true);
        await page.waitForSelector('#desktop-tool[data-task-id="A"] [data-task-apps].active-target');
      }
      assert.deepEqual(starts,[]);
      assert.deepEqual(sockets,[]);
      assert.deepEqual(errors,[]);
      console.log(target,width,language,"sharing indicators and direct surfaces passed");
      return;
    }
    await click(tab);
    await surface("apps");
    await page.getByText(zh?/请先在资源/:/Create an app in Resources/).waitFor();
    if (width===390) await capture("empty");
    empty=false;
    await click(".task-apps [data-refresh]");
    await action("share");
    await page.waitForSelector('[data-task-app-action="revoke"]:enabled');
    await indicator(true);
    assert.deepEqual(starts,[]);
    assert.deepEqual(await page.locator("[data-desktop-surface]").evaluateAll(els=>els.map(el=>el.ariaPressed)),["false","false","true"]);
    assert.equal(await page.locator("[data-task-apps]").innerText(),zh?"应用":"Apps");
    const heights=await page.locator("[data-desktop-surface]").evaluateAll(els=>els.map(el=>el.offsetHeight));
    assert.equal(new Set(heights).size,1);
    if (width===1440) await capture("picker");
    if (width>=1100) {
      await page.mouse.click(520,335);
      await nativeShiftClick(page,chat);
    }
    const pet = page.locator("#assistant-pet");
    await pet.waitFor({state:petOn?"visible":"hidden"});
    const petState = () => pet.evaluate(el=>({
      transform:el.style.transform, offset:el.style.translate, saved:localStorage.getItem("aha2.pet.position.v1"),
    }));
    const original = await petState();
    const restored = async (expected=original) => assert.deepEqual(await petState(),expected,"pet position not restored");
    const unobstructed = async () => {
      const blocked = await page.evaluate(() => {
        const targets = document.querySelectorAll(".hosted-input :is(input,button), #assistant-pet:not([hidden])");
        return [...targets].filter(el => {
          const r=el.getBoundingClientRect();
          return !el.contains(document.elementFromPoint(r.x+r.width/2,r.y+r.height/2));
        }).map(el=>el.id || el.tagName);
      });
      assert.deepEqual(blocked,[],"inline controls and visible pet must both be clickable");
    };
    await action("open");
    await ready();
    assert.equal(await page.locator(".task-app-stage .hosted-viewer").count(),1);
    assert.equal(await page.locator("dialog[open]").count(),0);
    assert.equal(sockets.length,1);
    for (const sel of [".task-apps",".task-app-controls",".hosted-window header",".hosted-input",".desktop-surface-switch"]) await fits(sel);
    if(width<500) await click(".hosted-window [data-size]");
    await unobstructed();
    await capture("inline");
    await click(".hosted-screen canvas");
    await page.keyboard.press("Control+k");
    await page.keyboard.down("Shift");
    if(width>=1100) {
      await chat.click();
      await page.keyboard.up("Shift");
      await page.keyboard.type("chat only");
      assert.equal(await chat.inputValue(),"chat only");
      await delay(80);
      assert.deepEqual(inputs.filter(e=>e.type==="key").map(e=>e.down?e.code:-e.code),[37,45,-45,-37,50]);
      assert.ok(inputs.some(e=>e.type==="release"));
    } else await page.keyboard.up("Shift");
    for (const pointer of ["mouse","touch"]) await checkInput(page,inputs,pointer,width);
    assert.equal(await pet.isVisible(),petOn);
    assert.equal(starts.length,1);
    assert.equal(sockets.length,1);
    if (width>=1100) {
      assert.equal(await chat.inputValue(),"chat only");
      await chat.click();
      await page.keyboard.type("!");
      assert.equal(await chat.inputValue(),"chat only!");
      await checkEditorSwitch(page,chat,inputs);
    }
    // Keep the original four full navigation scenarios. Run the other
    // locale and the pet-off control through the same input checks.
    const fullFlow = petOn && language === ([1440,390].includes(width) ? "zh-CN" : "en-US");
    if (!fullFlow) {
      let expected = original;
      if (petOn && width===1440) {
        // Rotation can change the natural dock point. The input guard
        // must respect the new position without writing any preference.
        for (const [w,h] of [[320,844],[1440,920]]) {
          await page.setViewportSize({width:w,height:h});
          await page.waitForFunction(w=>innerWidth===w,w);
          await checkInput(page,inputs,w===320?"touch":"mouse",w);
          await unobstructed();
          assert.equal(sockets.length,1);
        }
        expected = {...original,transform:(await petState()).transform};
      }
      await click(".hosted-window [data-close]");
      await restored(expected);
      if (width>=1100) {
        await page.mouse.click(520,335);
        await nativeShiftClick(page,chat);
      }
      assert.deepEqual(errors,[]);
      console.log(target,width,language,petOn?"visible":"off","mouse and touch passed");
      return;
    }
    await click(".hosted-window [data-mode]");
    if (width===320) await page.evaluate(()=>{HTMLElement.prototype.requestFullscreen = undefined;});
    await click(".hosted-window [data-full]");
    await page.waitForSelector(".hosted-viewer.full");
    await restored();
    const fullscreen=await page.locator(".hosted-window").boundingBox();
    assert.ok(Math.abs(fullscreen.width-width)<2,"fullscreen clipped");
    if (width===1440) await capture("full");
    await click(".hosted-window [data-full]");
    await page.waitForSelector(".hosted-viewer:not(.full)");
    await unobstructed();
    const field=page.locator(".hosted-input input");
    await field.click();
    await page.keyboard.insertText("我的草稿");
    await field.evaluate(el=>{
      el.dispatchEvent(new CompositionEvent("compositionend",{data:"稿",bubbles:true}));
      const e=new KeyboardEvent("keydown",{key:"Enter",bubbles:true,cancelable:true});
      if (el.dispatchEvent(e)) throw new Error("composition Enter not intercepted");
    });
    await click("[data-pop]");
    await page.waitForSelector("body > .hosted-viewer.floating");
    await restored();
    await fits(".hosted-window header");
    await capture("floating");
    if(width>=1000) {
      for (const [control,axis] of [["[data-drag]","x"],["[data-resize]","width"]]) {
        const before=await viewer.boundingBox();
        const r=await page.locator(control).boundingBox();
        await page.mouse.move(r.x+r.width/2,r.y+r.height/2);
        await page.mouse.down();
        await page.mouse.move(r.x+r.width/2-55,r.y+r.height/2+10,{steps:5});
        await page.mouse.up();
        assert.ok((await viewer.boundingBox())[axis]<before[axis]-40,control);
      }
    }
    await click("[data-minimize]");
    await page.waitForSelector("[data-restore-app]");
    if (width===390) await capture("minimized");
    assert.ok(!await viewer.isVisible());
    await action("open");
    assert.equal(await viewer.count(),1);
    await click("[data-pop]");
    await page.waitForSelector(".task-app-stage .hosted-viewer");
    await unobstructed();
    assert.equal(await field.inputValue(),"我的草稿");
    assert.equal(await page.locator(".hosted-viewer [data-mode]").innerText(),zh?"返回应用":"Back to app");
    await surface("display");
    assert.ok(!await viewer.isVisible());
    await page.waitForFunction(()=>!document.querySelector("#assistant-pet").style.translate);
    await restored();
    await surface("browser");
    await surface("apps");
    await page.waitForSelector('[data-task-app-action="revoke"]:enabled');
    await unobstructed();
    assert.equal(await field.inputValue(),"我的草稿");
    assert.equal(sockets.length,1);
    assert.equal(starts.length,1);
    await action("revoke");
    await page.waitForSelector('[data-task-app-action="share"]:enabled');
    await indicator(false);
    assert.deepEqual(changes,["share","revoke"]);
    assert.equal(sockets.length,1);
    if (width>=1200) {
      await click("#pin-task-tool");
      await click("[data-pop]");
      await click("[data-minimize]");
      await click('[data-task-band-open="B"]');
      await page.waitForSelector('#desktop-tool[data-task-id="B"]');
      await surface("apps");
      await page.waitForSelector('[data-task-app-action="share"]:enabled');
      assert.equal(await page.locator(".task-app-stage canvas").count(),0);
      await page.mouse.click(520,335);
      await nativeShiftClick(page,chat);
      await click("[data-restore-app]");
      assert.ok(await page.locator("[data-pop]").isDisabled());
      assert.match(await page.locator("[data-drag]").innerText(),/task-A/);
      await click("[data-minimize]");
      await click('[data-task-band-open="A"]');
      await page.waitForSelector('#desktop-tool[data-task-id="A"]');
      await page.waitForSelector('[data-task-app-action="share"]:enabled');
      await click("[data-restore-app]");
      await click("[data-pop]");
      await page.waitForSelector(".task-app-stage .hosted-viewer");
      await unobstructed();
      assert.equal(await field.inputValue(),"我的草稿");
      await chat.fill("keep focus");
      await sockets[0].close({code:4000});
      await page.waitForSelector(".hosted-status:visible");
      await ready();
      assert.equal(sockets.length,2);
      assert.ok(await chat.evaluate(el=>el===document.activeElement));
      assert.equal(starts.length,1);
    }
    await page.selectOption(".task-app-controls select","extra");
    await restored();
    assert.equal(await viewer.count(),0);
    pending=new Promise(done=>release=done);
    await action("open");
    await page.waitForFunction(()=>document.querySelector(".task-app-controls select").disabled);
    await surface("display");
    release();
    await delay(180);
    assert.equal(await viewer.count(),0);
    assert.deepEqual(starts,["apps/notes/start","apps/extra/start"]);
    if (width===1440) {
      // Open a fresh owner-only window from Resources, then request the same
      // instance in a Task. Do not rebind or duplicate it across chunks.
      await click('[data-view="resources"]:visible');
      await click('[data-resources-tab="apps"]');
      await click('[data-app-id="notes"] [data-act="open"]');
      await ready();
      await page.waitForSelector(".hosted-viewer.floating");
      assert.equal(await page.locator("[data-pop]").isVisible(),false);
      await capture("resources");
      await click("[data-minimize]");
      await click('[data-view="tasks"]:visible');
      await click('[data-task="A"] .task-card-main');
      await page.waitForSelector('#desktop-tool[data-task-id="A"]');
      await surface("apps");
      await action("open");
      await viewer.waitFor({state:"visible"});
      assert.equal(await viewer.count(),1);
      assert.equal(await page.locator("[data-pop]").isVisible(),false);
      assert.equal(await page.locator(".task-app-stage canvas").count(),0);
      assert.equal(starts.length,3);
      assert.equal(sockets.length,3);
      assert.deepEqual(changes,["share","revoke"]);
      await click(".hosted-window [data-close]");
      assert.equal(await viewer.count(),0);
      if (target==="build") {
        const urls=await page.evaluate(()=>performance.getEntriesByType("resource")
          .map(e=>new URL(e.name)).filter(u=>u.pathname==="/app_viewer.js").map(u=>u.search));
        assert.equal(new Set(urls).size,1);
        assert.ok(urls[0].startsWith("?v="));
      }
    }
    assert.deepEqual(errors,[]);
    console.log(target,width,language,"passed",starts.length,"explicit starts",sockets.length,"owner connections");
  } catch(error) {
    await capture("failed");
    console.error(target,width,errors);
    throw error;
  } finally { release?.(); await context.close(); }
}

try {
  for (const target of ["build","dist"]) {
    const folder=resolve(root,"web",target);
    const server=createServer(async(req,res)=>{
      const path=new URL(req.url,"http://localhost").pathname;
      const file=resolve(folder,path==="/"? "index.html" : path.slice(1));
      if (!file.startsWith(folder+sep)) return res.writeHead(404).end();
      try {
        const type={".html":"text/html",".js":"text/javascript",".css":"text/css",".png":"image/png",".svg":"image/svg+xml"}[extname(file)];
        res.writeHead(200,{"Content-Security-Policy":csp,"Content-Type":type||"application/octet-stream"}).end(await readFile(file));
      } catch {res.end();}
    });
    await new Promise(ok=>server.listen(0,"127.0.0.1",ok));
    try {
      for (const width of [1440,320]) {
        await check("http://127.0.0.1:"+server.address().port,target,width,"zh-CN",false,false,true);
      }
      for (const width of [1440,320]) for (const lang of ["zh-CN","en-US"]) {
        await check("http://127.0.0.1:"+server.address().port,target,width,lang,false,true);
      }
      for (const width of [1440,1120,390,320]) for (const lang of ["zh-CN","en-US"]) for (const petOn of [true,false]) {
        await check("http://127.0.0.1:"+server.address().port,target,width,lang,petOn);
      }
    } finally { server.close(); }
  }
} finally {await browser.close();}
