// Step 6. Use the production entry and deterministic Web API responses.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile, mkdir} from "node:fs/promises";
import {extname, resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const tools = resolve(root, ".tools/web-validation/node_modules");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE || resolve(tools,"playwright/index.mjs")));
const binary = process.env.AHA_BROWSER_EXECUTABLE ? null : (await import(pathToFileURL(resolve(tools,"@sparticuz/chromium/build/index.js")))).default;
const mime = {".html":"text/html",".js":"text/javascript",".css":"text/css",".svg":"image/svg+xml",".png":"image/png"};
const now = "2026-11-27T12:00:00Z";
const project = {id:"p",name:"工作台改造",description:"统一界面并核对关键交互",project_type:"folder",created_at:now};
const task = {id:"shell-fixture",code:"task-813",title:"宠物工作台界面统一",status:"waiting_user",
  project_id:"p",workspace_id:"w",current_goal:"核对三种分辨率下的界面",created_at:now,updated_at:now};
const history = Array.from({length:120},(_,i)=>({
  id:"message-"+(i+1),sequence:i+1,task_id:task.id,agent_id:"main",kind:"agent_message",category:"chat",
  summary:"第 "+(i+1)+" 条记录。验证页面尺寸和滚动位置。".repeat(5),payload:{},created_at:now,
}));
const approval = {id:"a",title:"是否继续验证工作台",kind:"owner_decision",status:"pending",risk:"medium",summary:"界面已具备可测试的布局。",created_at:now};
const desk = {
  needs_owner:[
    {kind:"approval",approval_id:approval.id,approval_kind:approval.kind,title:approval.title,since:now},
    {kind:"question",task_id:task.id,task_code:task.code,title:task.title,questions:["需要确认对话滚动行为"],since:now},
  ],
  needs_owner_total:2,later:[],later_total:0,waiting_others:[],waiting_others_total:0,
  running:Array.from({length:25},(_,i)=>({task_id:task.id,task_code:task.code,title:"检查界面 "+(i+1),status:"active",since:now})),
  running_total:25,corrections:[],open_loops:[],open_loops_total:0,agenda:[],agenda_total:0,
};
const detail = {task,turns:[],agents:[{task_id:task.id,agent_id:"main",role:"main",status:"idle",
  title:"主 Agent",runtime_config_valid:true,unread_count:0}],latest_round:null,hardware:[],memory:{}};
const fixtures = {
  "auth/status":{authenticated:true,csrf_token:"fixture",owner:{id:"owner",username:"Owner"}},
  "settings/general":{ok:true,general:{language:"zh-CN"}},system:{system:{version:"fixture",web_version:"fixture"}},
  assistant:{assistant:{character:"gugugaga",name:"AHA",nickname:"AHA",pet_enabled:true},messages:[],models:[],tools:[]},
  pet:{state:{id:"pet",mood:"neutral",action:"idle",zone:"desk"}},"pet/activity":{events:[]},
  "pet/approvals/pending-count":{ok:true,pending:1},
  "pet/workbench":{ok:true,core:[{name:"identity.md",content:"界面描述文字需要保持适合阅读的行长。".repeat(20)}],worklog:[],approvals:[approval],watches:[],desk},
  "pet/workbench/insights":{ok:true,insights:{actions:4,ideas:1,approvals:{total:1},wakes:{turns:2},corrections:0}},
  "pet/approvals/a":{ok:true,approval},
  projects:{projects:[project],has_more:false},
  tasks:{tasks:[task],has_more:false,counts:{status:{waiting_user:1},project:{p:1},device:{local:1}}},
  workspaces:{workspaces:[{id:"w",project_id:"p",name:"主要工作区",root_path:"/tmp/fixture",transport:"native",health:"ready"}]},
  providers:{providers:[{id:"provider",name:"测试 Provider",type:"openai",base_url:"https://example.invalid"}]},
  models:{models:[{id:"m",provider_id:"provider",display_name:"通用模型",wire_model:"fixture",backend:"codex",wire_api:"responses",enabled:true}]},
  skills:{skills:[]},"env-groups":{env_groups:[]},"codex-accounts":{accounts:[]},"mcp-servers":{servers:[]},
  "agy-accounts":{accounts:[],local_login:null},
  "channel-providers":{providers:[]},"channel-instances":{instances:[]},
  "knowledge-vault/libraries":{ok:true,enabled:true,vault_ready:true,index_ready:true,vault_name:"AHA 知识库",libraries:[{id:"global",kind:"global",name:"全局知识",count:1}],projects:[],archives:[]},
  "knowledge-vault/tree":{ok:true,enabled:true,index_ready:true,nodes:[{id:"shell-notes",kind:"doc",path:"global/ui.md",title:"界面验证记录",scope:"global",type:"practice",status:"verified"}]},
  "knowledge-vault/recent":{ok:true,enabled:true,index_ready:true,items:[],total:0},
  "knowledge-vault/inbox":{ok:true,enabled:true,index_ready:true,items:[],total:0},
  "knowledge-vault/health":{ok:true,enabled:true,vault_ready:true,pending_items:[]},
  "hardware-resources":{resources:[{id:"serial",name:"串口调试台",kind:"serial",serial_device:"COM3",serial_baudrate:115200}]},
  "browser/host":{host:{status:"ready"}},"browser/profiles":{profiles:[]},
  ["tasks/"+task.id]:detail,
  ["tasks/"+task.id+"/lifecycle"]:{ok:true,lifecycle:{task:{...task,project:project.name},now:{status:"等待确认"},
    lines:[],timeline:[],turns:[],parallel:{subs:[],reviews:[]},stats:{turns:0,duration_seconds:0,tokens:0}}},
  ["tasks/"+task.id+"/channel-routes"]:{destinations:[],contacts:[],members:[]},
};
const eventStreams=new Set();
const settingWrites=[];
const server = createServer(async (req,res)=>{
  const {pathname} = new URL(req.url,"http://localhost");
  if (pathname === "/api/v1/events") {
    res.writeHead(200,{"Content-Type":"text/event-stream"}).write(": fixture\n\n");
    eventStreams.add(res);
    res.on("close",()=>eventStreams.delete(res));
    return;
  }
  if (pathname === "/fixture/say") {
    const message=JSON.stringify({type:"pet_action",data:{say:"检查气泡的位置"}});
    for(const stream of eventStreams) stream.write("event: update\ndata: "+message+"\n\n");
    return res.writeHead(204).end();
  }
  if (pathname === "/fixture/message") {
    history.push({...history.at(-1),id:"message-"+(history.length+1),sequence:history.length+1,summary:"新消息，用来验证跳到最新。"});
    return res.writeHead(204).end();
  }
  // Like the Go server: a partial PUT is merged and index.html carries the
  // saved scales (internal/httpapi/web.go localizeIndex).
  if (pathname === "/api/v1/settings/general" && req.method === "PUT") {
    let body = "";
    for await (const chunk of req) body += chunk;
    Object.assign(fixtures["settings/general"].general, JSON.parse(body));
    settingWrites.push(JSON.parse(body));
  }
  if (pathname.startsWith("/api/v1/")) {
    const key = pathname.slice(8);
    const value = key.endsWith("/conversation")
      ? {conversation:{items:history,has_more:false,next_before:0,latest_sequence:history.length}}
      : fixtures[key] || {ok:true,items:[],roles:[],destinations:[],contacts:[],members:[]};
    return res.writeHead(200,{"Content-Type":"application/json"}).end(JSON.stringify(value));
  }
  try {
    const name = pathname === "/" ? "/index.html" : pathname;
    if (!/^\/[a-zA-Z0-9/_.-]+$/.test(name) || name.includes("..")) return res.writeHead(404).end();
    const file = name.startsWith("/modules/") ? "web/build/"+name.slice(9) : "web/dist"+name;
    let data = await readFile(resolve(root,file));
    if (name === "/index.html") {
      const {ui_scale="auto",font_scale="100"}=fixtures["settings/general"].general;
      data = String(data).replace('<html lang="zh-CN">',`<html lang="zh-CN" data-ui-scale-preference="${ui_scale}" data-font-scale-preference="${font_scale}">`);
    }
    res.writeHead(200,{"Content-Type":mime[extname(name)] || "application/octet-stream",
      "Content-Security-Policy":"default-src 'self'; connect-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; script-src 'self'"});
    res.end(data);
  } catch {res.writeHead(404).end();}
});
await new Promise(done=>server.listen(0,"127.0.0.1",done));
const address = "http://127.0.0.1:"+server.address().port;
const shots = process.env.AHA_SHELL_SCREENSHOT_DIR;
if (shots) await mkdir(shots,{recursive:true});
const cases = [
  ["projects",".page",".project-card, .project-row, .project-item, .project-grid > article"],
  ["tasks",".page",".task-card"],
  ["channels",".channels-page",".channel-provider, .channel-empty, .empty-state, .channel-group"],
  ["knowledge",".knowledge-vault",".kv-activity-block"],
  ["models",".models-page",".backend-card"],
  ["resources",".resources-page",".hardware-resource-row"],
  ["pet-workbench",".pet-workbench-page",".pet-desk-status"],
  ["task-detail",".task-screen",".task-head"],
];
let browser;
try {
  browser=await chromium.launch({executablePath:process.env.AHA_BROWSER_EXECUTABLE || await binary.executablePath(),args:["--no-sandbox"]});
  const context=await browser.newContext({locale:"zh-CN",viewport:{width:3840,height:2160},reducedMotion:"reduce"});
  const page=await context.newPage();
  page.setDefaultTimeout(8000);
  const errors=[];
  page.on("pageerror",error=>errors.push(error.stack));
  const resize=async (width,height,expected)=>{
    await page.setViewportSize({width,height});
    await page.waitForFunction(value=>Math.abs(Number(document.documentElement.style.getPropertyValue("--ui-scale"))-value)<.001,expected);
  };
  const goto=async name=>{
    if(name==="task-detail") {
      await page.locator('.sidebar [data-view="tasks"]').click();
      await page.locator("[data-task-open]").first().click();
      await page.locator(".task-screen").waitFor();
    } else await page.locator('.sidebar [data-view="'+name+'"]').click();
  };
  const bounds = item => item.evaluate(el => {
    const {x,y,width,height}=el.getBoundingClientRect();
    return {x,y,width,height};
  });
  const box=async item=>Object.values(await bounds(item));
  // task-1098: the global search palette is centered on every desktop open.
  // It used to be anchored next to the sidebar button, and because closing
  // returns focus to that button, the next Ctrl+K opened it there as well.
  const paletteCentered=async label=>{
    const dialog=page.locator("#command-palette");
    await dialog.waitFor();
    await frame();
    const geometry=await page.evaluate(()=>{
      const dialog=document.querySelector("#command-palette"),sidebar=document.querySelector(".sidebar");
      const rect=dialog.getBoundingClientRect(),side=sidebar.getBoundingClientRect();
      return {left:rect.left,right:rect.right,width:rect.width,viewport:innerWidth,sidebarRight:side.right,
        inline:dialog.style.inset+dialog.style.margin,scale:Number(document.documentElement.style.getPropertyValue("--ui-scale"))};
    });
    assert.equal(geometry.inline,"",label+": palette has inline anchoring "+JSON.stringify(geometry));
    assert.ok(Math.abs((geometry.left+geometry.right)/2-geometry.viewport/2)<=1,label+": palette is not centered "+JSON.stringify(geometry));
    assert.ok(geometry.left>geometry.sidebarRight+8,label+": palette touches the sidebar "+JSON.stringify(geometry));
    return geometry;
  };
  const paletteOpensCentered=async label=>{
    const trigger=page.locator(".sidebar [data-command-palette-open]").first();
    await trigger.click();
    await paletteCentered(label+" sidebar click");
    await page.keyboard.press("Escape");
    await page.locator("#command-palette").waitFor({state:"hidden"});
    assert.ok(await trigger.evaluate(el=>document.activeElement===el),label+": closing must return focus to the search button");
    await page.keyboard.press("Control+k");
    const geometry=await paletteCentered(label+" Ctrl+K after closing");
    await page.keyboard.press("Escape");
    await page.locator("#command-palette").waitFor({state:"hidden"});
    return geometry;
  };
  const currentScale=()=>page.evaluate(()=>+document.documentElement.style.getPropertyValue("--ui-scale"));
  const near=(left,right,label)=>left.forEach((x,i)=>assert.ok(Math.abs(x-right[i])<=1,label+" ["+i+"] "+x+" vs "+right[i]));
  const frame=()=>page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
  const headingOf=name=>name==="task-detail"
    ? page.locator(".task-screen h1, .task-screen .task-title, .task-screen .task-header h2").first()
    : page.locator(".workspace .page-head h1").first();

  // The boot card has already scaled while the app module is still blocked.
  let release;
  const hold=new Promise(done=>{release=done;});
  const appEntry=/\/app\.[0-9a-f]{12}\.js/;
  await page.route(appEntry,async route=>{await hold;await route.continue();});
  await page.goto(address+"/#projects",{waitUntil:"commit"});
  await page.locator(".boot-loading").waitFor();
  assert.equal(await currentScale(),2);
  assert.equal(await page.locator(".app-shell").count(),0);
  release();
  await page.locator(".sidebar").waitFor();
  await page.unroute(appEntry);

  const anchors=[];
  for(const [name,content,card] of cases) {
    await resize(1920,1080,1);
    await goto(name);
    await page.locator(content).waitFor().catch(error=>{throw new Error(name+" page: "+errors.join("\n"),{cause:error});});
    const first=page.locator(content).locator(card).first();
    await first.waitFor().catch(error=>{throw new Error(name+" card: "+errors.join("\n"),{cause:error});});
    const measure=async scale=>(await Promise.all([
      box(page.locator(".sidebar")),box(headingOf(name)).then(rect=>rect.slice(0,2)),box(page.locator(content)).then(([x,,width])=>[x,x+width]),box(first),
    ])).flat().map(x=>Math.round(x/scale));
    if (name==="resources") assert.equal(await first.evaluate(el=>getComputedStyle(el).borderRadius),"10px");
    await page.locator(".sidebar").waitFor();
    await frame();
    const expected=await measure(1);
    if(name!=="task-detail") anchors.push([expected[2],expected[4],expected[5],expected[6],expected[7],await headingOf(name).evaluate(el=>getComputedStyle(el).fontSize)]);
    for(const [width,height,scale] of [[1920,1080,1],[2560,1440,4/3],[3840,2160,2]]) {
      await resize(width,height,scale);
        await frame();
      near(expected,await measure(scale),name+": "+width+"×"+height);
      if(shots && scale!==4/3) await page.screenshot({path:resolve(shots,name+"-"+width+"x"+height+".png"),animations:"disabled"});
    }
  }
  for(const value of anchors) {
    near(value.slice(0,5),anchors[0].slice(0,5),"shared shell");
    assert.equal(value[5],"24px");
  }

  // An ultrawide screen keeps the same scale but can use its extra width.
  // Check physical gutters so this also catches zoom and rounding drift.
  const wideShots=process.env.AHA_STEP9_WIDE_SHOTS;
  if(wideShots) await mkdir(wideShots,{recursive:true});
  const fillsWorkspace=async (content,label)=>{
    const geometry=await page.locator(content).evaluate(el=>{
      const workspace=el.closest(".workspace");
      const outer=workspace.getBoundingClientRect();
      const inner=el.getBoundingClientRect();
      return {left:inner.left-outer.left,right:outer.right-inner.right,
        overflow:Math.max(workspace.scrollWidth-workspace.clientWidth,document.documentElement.scrollWidth-document.documentElement.clientWidth)};
    });
    assert.ok(Math.abs(geometry.left-geometry.right)<=2 && geometry.overflow<=1,label+" "+JSON.stringify(geometry));
  };
  for(const [width,height] of [[2552,1227],[3440,1440],[1920,1080],[2560,1440],[3840,2160]]) {
    await resize(width,height,Math.min(width/1920,height/1080));
    for(const [name,content] of cases.filter(item=>item[0]!=="task-detail")) {
      await goto(name);
      if(name==="pet-workbench") await page.locator('[data-pet-workbench-tab="overview"]').press("Enter");
      await frame();
      await fillsWorkspace(content,name+" "+width+"×"+height);
      if(wideShots && width===3440) {
        await page.evaluate(()=>document.fonts.ready);
        await page.screenshot({path:resolve(wideShots,name+"-3440x1440.png"),animations:"disabled"});
      }
      if(name==="pet-workbench") {
        for(const tab of ["records","settings"]) {
          await page.locator('[data-pet-workbench-tab="'+tab+'"]').press("Enter");
          await frame();
          await fillsWorkspace(content,tab+" "+width+"×"+height);
          if(tab==="records" && width===3440) {
            await page.locator('[data-pet-record-group="judgment"]').press("Enter");
            const text=page.locator(".pet-record-document > :is(pre,.markdown-body)");
            await text.waitFor();
            assert.ok(await text.evaluate(el=>el.offsetWidth<el.parentElement.clientWidth/2), "record prose keeps a reading width");
          }
        }
      }
    }
  }

  if (wideShots) {
    console.log("wide shell geometry and screenshots passed");
  } else {
  await goto("pet-workbench");
  await page.locator('[data-pet-workbench-tab="overview"]').press("Enter");
  const tabs=await page.locator(".pet-workbench-tabs > button").evaluateAll(items=>items.map(el=>el.getBoundingClientRect().width));
  assert.equal(tabs.length,3);
  assert.ok(Math.max(...tabs)-Math.min(...tabs)<=1);
  const sidebar=page.locator(".sidebar");
  assert.equal((await bounds(sidebar)).width,456);
  await goto("task-detail");
  await page.waitForFunction(()=>document.querySelector(".task-shell .sidebar")?.getBoundingClientRect().width===128);
  await goto("pet-workbench");
  await page.waitForFunction(()=>document.querySelector(".sidebar")?.getBoundingClientRect().width===456);
  const drag=async (selector,dx,dy)=>{
    const b=await bounds(page.locator(selector));
    const x=b.x+b.width/2,y=b.y+b.height/2;
    await page.mouse.move(x,y);
    await page.mouse.down();
    await page.mouse.move(x+dx,y+dy,{steps:5});
    await page.mouse.up();
  };
  await drag("#sidebar-resizer",64,0);
  assert.equal((await bounds(sidebar)).width,520);
  await page.locator("#sidebar-resizer").dblclick();
  const nearDialog=async (trigger,selector)=>{
    const t=page.locator(trigger).first();
    const a=await bounds(t);
    await t.click();
    const d=page.locator(selector);
    await d.waitFor();
    const b=await bounds(d);
    assert.ok(b.x>=0 && b.y>=0 && b.x+b.width<=3840 && b.y+b.height<=2160);
    assert.ok(Math.abs(b.x-a.x-a.width-16)<=1 || Math.abs(a.x-b.x-b.width-16)<=1 ||
      Math.abs(b.y-a.y-a.height-16)<=1,"adjacent "+selector);
    await page.keyboard.press("Escape");
    await d.waitFor({state:"hidden"});
  };
  assert.equal((await paletteOpensCentered("3840x2160 auto")).scale,2);
  await nearDialog("#pet-desk-needs [data-pet-approval-open]",".pet-approval-detail-dialog");
  await nearDialog("#pet-desk-needs [data-pet-task-lifecycle]",".pet-lifecycle-dialog");
  const pet=page.locator(".assistant-pet");
  await pet.waitFor();
  await page.evaluate(()=>fetch("/fixture/say"));
  const bubble=page.locator(".assistant-bubble.speech");
  await bubble.waitFor();
  const petRect=await bounds(pet), bubbleRect=await bounds(bubble);
  assert.ok(bubbleRect.x>=0 && bubbleRect.y>=0 && bubbleRect.x+bubbleRect.width<=3840 && bubbleRect.y+bubbleRect.height<=2160);
  assert.ok(Math.hypot(bubbleRect.x-petRect.x,bubbleRect.y-petRect.y)<750);
  const running=page.locator("#pet-desk-running .pet-desk-scroll");
  await running.hover();
  await page.mouse.wheel(0,500);
  await page.waitForFunction(()=>document.querySelector("#pet-desk-running .pet-desk-scroll")?.scrollTop>0);
  assert.equal(await page.evaluate(()=>scrollY),0);

  await goto("tasks");
  const filter=page.locator(".task-filter-popover summary").first();
  const filterRect=await bounds(filter);
  await filter.click();
  const popover=page.locator(".task-filter-popover[open] .task-filter-menu").first();
  const popRect=await bounds(popover);
  assert.ok(Math.abs(popRect.y-filterRect.y-filterRect.height-12)<=1 && popRect.x+popRect.width<=3840);
  await filter.click();

  await goto("task-detail");
  const messages=page.locator("#conversation-list");
  await page.waitForFunction(()=>document.querySelector("#conversation-list")?.scrollHeight >
    document.querySelector("#conversation-list")?.clientHeight);
  await page.waitForFunction(()=>{const el=document.querySelector("#conversation-list");return el.scrollHeight-el.clientHeight-el.scrollTop<4});
  await page.locator('[data-task-tool="memory"]').click();
  const panel=page.locator(".task-tool-panel");
  const before=(await bounds(panel)).width;
  await drag("#task-tool-resizer",-60,0);
  const after=(await bounds(panel)).width;
  assert.ok(Math.abs(after-before-60)<=2,"split-pane drag tracks the mouse: "+before+" → "+after);
  await messages.hover();
  await page.mouse.wheel(0,-580);
  await page.waitForFunction(()=>{const el=document.querySelector("#conversation-list");return el.scrollHeight-el.clientHeight-el.scrollTop>100});
  const visibleAnchor=()=>messages.evaluate(el=>{
    const y=el.getBoundingClientRect().top;
    const row=[...el.querySelectorAll("[data-message-id]")].find(node=>node.getBoundingClientRect().bottom>y+1);
    return {key:row?.dataset.messageId, gap:el.scrollHeight-el.clientHeight-el.scrollTop, top:el.scrollTop,
      offset:(row?.getBoundingClientRect().top-y)/Number(document.documentElement.style.getPropertyValue("--ui-scale"))};
  });
  await frame();
  const beforeChange=await visibleAnchor();
  // Resizing at the same effective layout width keeps the windowed list's
  // position even though every physical pixel of the page moves.
  await resize(2560,1440,4/3);
  await frame();
  const afterChange=await visibleAnchor();
  assert.ok(beforeChange.key===afterChange.key && Math.abs(afterChange.offset-beforeChange.offset)<4,
    "conversation scroll survives resize: "+JSON.stringify({beforeChange,afterChange}));
  await resize(3840,2160,2);
  await page.evaluate(()=>fetch("/fixture/message"));
  const newest=page.locator("#conversation-new-messages");
  await newest.click({timeout:15000});
  await page.waitForFunction(()=>{
    const el=document.querySelector("#conversation-list");
    return el.scrollHeight-el.clientHeight-el.scrollTop<4 && document.querySelector("#conversation-new-messages").hidden;
  });


  for(const [width,height,scale] of [[2560,1080,1],[2560,1600,4/3],[1366,768,1],[1100,640,1]]) {
    await resize(width,height,scale);
    for(const [name,content] of cases.slice(0,7)) {
      await goto(name);
      await page.locator(content).waitFor();
      assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=document.documentElement.clientWidth+1),
        name+" horizontal overflow at "+width+"x"+height);
    }
  }

  await page.locator("#advanced-settings").click();
  const setting=page.locator("#ui-scale-setting");
  // Waits for the settings PUT a select change sends.
  const saved=async (select,value)=>{
    await Promise.all([page.waitForResponse(response=>response.url().endsWith("/api/v1/settings/general")&&response.request().method()==="PUT"),select.selectOption(value)]);
  };
  for(const value of ["100","125","150","175","200","auto"]) {
    await saved(setting,value);
    await resize(1920,1080,value==="auto"?1:Number(value)/100);
    assert.deepEqual(settingWrites.at(-1),{ui_scale:value},"the interface scale is saved on the server");
    await page.reload({waitUntil:"domcontentloaded"});
    await setting.waitFor();
    assert.equal(await setting.inputValue(),value);
    assert.equal(await currentScale(),value==="auto"?1:Number(value)/100);
    if(value==="100"||value==="150") {
      await page.locator(".sidebar [data-command-palette-open]").first().waitFor();
      assert.equal((await paletteOpensCentered("1920x1080 interface "+value)).scale,Number(value)/100);
    }
  }
  // task-1086: 200% font size at 1440x900, alone and with a 125% interface
  // scale. The Task header grows instead of cutting its second line, the
  // status pill and the send button stay on one line, and nothing spills out
  // of the page. The font size stays at 200% for the xterm check below.
  await saved(page.locator("#font-scale-setting"),"200");
  assert.deepEqual(settingWrites.at(-1),{font_scale:"200"});
  for(const ui of ["auto","125"]) {
    await saved(setting,ui);
    await resize(1440,900,ui==="auto"?1:1.25);
    await goto("task-detail");
    await page.locator("#message-send").waitFor();
    const head=await page.evaluate(()=>{
      const rect=selector=>document.querySelector(selector).getBoundingClientRect();
      const head=rect(".task-head"),status=document.querySelector("#task-detail-status"),send=document.querySelector("#message-send");
      const label=send.querySelector(".send-label");
      return {font:document.documentElement.style.getPropertyValue("--font-scale"),
        top:Math.min(rect(".task-title-block h1").top,rect(".task-head-subline").top)-head.top,
        bottom:head.bottom-Math.max(rect(".task-head-subline").bottom,rect(".task-title-block h1").bottom,status.getBoundingClientRect().bottom),
        statusWrapped:status.scrollWidth>status.clientWidth+1||status.getClientRects().length>1||status.getBoundingClientRect().height>parseFloat(getComputedStyle(status).fontSize)*2.2,
        sendInside:label.getBoundingClientRect().right<=send.getBoundingClientRect().right+1&&label.getBoundingClientRect().height<parseFloat(getComputedStyle(label).fontSize)*1.8,
        gridTop:rect(".task-grid").top-head.bottom,
        overflow:document.scrollingElement.scrollWidth-innerWidth};
    });
    assert.equal(head.font,"2");
    assert.ok(head.top>=0&&head.bottom>=0,`task header clips its lines at ${ui}: ${JSON.stringify(head)}`);
    assert.ok(!head.statusWrapped,`status pill wrapped at ${ui}`);
    assert.ok(head.sendInside,`send label wrapped or left the button at ${ui}`);
    assert.ok(Math.abs(head.gridTop)<=1,`conversation does not start under the header at ${ui}: ${head.gridTop}`);
    assert.ok(head.overflow<=0,`horizontal overflow at ${ui}`);
    for(const [name,content] of cases.slice(0,7)) {
      await goto(name);
      await page.locator(content).waitFor();
      assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=document.documentElement.clientWidth+1),
        name+" horizontal overflow at 200% font, interface "+ui);
    }
    await page.locator("#advanced-settings").click();
  }
  await saved(setting,"auto");
  await resize(3840,2160,2);

  // Real vendored xterm and the real hardware terminal wrapper.
  await page.addStyleTag({url:address+"/vendor/xterm.css"});
  await page.addScriptTag({url:address+"/vendor/xterm.js"});
  await page.evaluate(async ()=>{
    const {mountHardwareTerminal}=await import("/modules/hardware_terminal.js");
    const host=document.createElement("div");
    host.className="hardware-xterm";
    host.id="scale-test-terminal";
    host.style.cssText="position:fixed;left:20px;top:80px;width:40%;height:30%;z-index:80;padding:0";
    document.body.append(host);
    const Ctor=window.Terminal;
    window.Terminal=class extends Ctor {constructor(options){super(options);window.testTerminal=this;}};
    window.testBinding=mountHardwareTerminal({taskID:"fixture",hardwareID:"fixture",transport:"serial",status:{connected:false},
      container:host,initialData:"ABCDEFGHIJKLMNOPQRSTUVWXYZ\r\n01234567890123456789",afterSequence:0,onFallbackSend:async()=>{},onStatus(){},onError(){}});
  });
  const terminal=page.locator("#scale-test-terminal");
  await page.waitForFunction(()=>window.testTerminal.cols!==80);
  const terminalGrid=()=>terminal.evaluate(el=>{
    const term=window.testTerminal,screen=el.querySelector(".xterm-screen").getBoundingClientRect(),host=el.getBoundingClientRect();
    return {cols:term.cols,rows:term.rows,font:term.options.fontSize,x:screen.x,y:screen.y,w:screen.width,h:screen.height,W:host.width,H:host.height};
  });
  const grid=await terminalGrid();
  // 13px at 200% interface scale; the 200% font size does not reach it.
  assert.equal(await page.evaluate(()=>document.documentElement.style.getPropertyValue("--font-scale")),"2");
  assert.equal(grid.font,26);
  assert.ok(grid.w<=grid.W && grid.h<=grid.H && grid.W-grid.w<grid.w/grid.cols+1 && grid.H-grid.h<grid.h/grid.rows+1);
  const cell=(x,y)=>[grid.x+(x+.25)*grid.w/grid.cols,grid.y+(y+.5)*grid.h/grid.rows];
  await page.mouse.move(...cell(3,1));
  await page.mouse.down();
  await page.mouse.move(...cell(8.5,1),{steps:5});
  await page.mouse.up();
  assert.deepEqual(await page.evaluate(()=>window.testTerminal.getSelectionPosition()),{start:{x:3,y:1},end:{x:9,y:1}},"terminal selection corresponds to row and column");
  await resize(2560,1080,1);
  await page.waitForFunction(value=>window.testTerminal.cols!==value,grid.cols);
  const resizedGrid=await terminalGrid();
  assert.equal(resizedGrid.font,13);
  assert.ok(resizedGrid.w<=resizedGrid.W && resizedGrid.h<=resizedGrid.H &&
    resizedGrid.W-resizedGrid.w<resizedGrid.w/resizedGrid.cols+1 &&
    resizedGrid.H-resizedGrid.h<resizedGrid.h/resizedGrid.rows+1);
  await page.evaluate(()=>{window.testBinding.dispose();document.querySelector("#scale-test-terminal").remove();});
  assert.deepEqual(errors,[]);
  console.log("shell scaling, screen geometry, navigation and xterm passed");
  }
} finally {
  await browser?.close();
  server.closeAllConnections();
  server.close();
}
