// Browser check for task-1039: pet settings with Claude native while the pet
// Workspace's Claude Code is installed but not logged in.
// - Without managed accounts, Claude native is greyed out and says why.
// - With managed Claude official accounts, switching to Claude native never
//   shows a blank model field; an account + model can be picked and saved, and
//   the saved account reads back selected after a reload.
// Optional: AHA_PET_SCREENSHOT_DIR=<dir> writes screenshots of each state.
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
import {resolve, extname} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const playwrightModule = process.env.AHA_PLAYWRIGHT_MODULE;
const {chromium} = await import(pathToFileURL(playwrightModule || resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")).href);
const executable = process.env.AHA_BROWSER_EXECUTABLE
  ? {executablePath: async () => process.env.AHA_BROWSER_EXECUTABLE, args: []}
  : (await import(pathToFileURL(resolve(root, ".tools/web-validation/node_modules/@sparticuz/chromium/build/index.js")))).default;
const screenshots = process.env.AHA_PET_SCREENSHOT_DIR || "";

const now = new Date().toISOString();
const providerModel = {
  id: "model-provider", display_name: "Provider Chat", provider_name: "Local Provider",
  source: "provider", backend: "claude", wire_model: "provider-chat", wire_api: "chat", codex_account_id: "",
};
const assistant = {
  id: "assistant-1", name: "小A", model_id: providerModel.id, character: "gugugaga", pet_enabled: true,
  brain_model_id: providerModel.id, pet_actions: ["walk", "jump", "happy", "angry"], pet_identity: "", pet_principles: "",
  pet_idle_minutes: 10, pet_quiet_enabled: false, pet_quiet_start: 23, pet_quiet_end: 8, pet_hourly_limit: 6,
  pet_free_daily_turns: 3, pet_free_used: 0, pet_task_id: "task_pet",
  pet_allow_view_tasks: true, pet_allow_create_tasks: false, pet_allow_create_workspaces: false,
  pet_allow_message_tasks: false, pet_allow_manage_models: false, pet_allow_manage_knowledge: false,
  pet_allow_manage_channels: false, pet_allow_manage_system: false, created_at: now, updated_at: now,
};
const providerReadback = {
  assistant, messages: [], models: [providerModel], model_name: providerModel.display_name, brain_model_name: providerModel.display_name,
  pet_model_id: providerModel.id, pet_model_source: "provider", pet_wire_model: providerModel.wire_model,
  pet_codex_account_id: "", pet_claude_account_id: "", pet_model_name: providerModel.display_name, pet_account_name: "",
  pet_model_label: "Provider 模型 · Local Provider / Provider Chat", pet_model_available: true, pet_model_unavailable_reason: "",
  pet_workspace_id: "workspace-pet", tools: [],
};
const claudeAccounts = [
  {id: "claude-a", label: "Max A", email: "a@example.test", subscription_type: "max", status: "ready", credential_configured: true},
  {id: "claude-b", label: "Max B", email: "b@example.test", subscription_type: "max", status: "ready", credential_configured: true},
  {id: "claude-c", label: "Max C", email: "c@example.test", subscription_type: "max", status: "ready", credential_configured: true},
];

const bootstrap = `
const json=(v,s=200)=>new Response(JSON.stringify(v),{status:s,headers:{"Content-Type":"application/json"}});
const providerModel=${JSON.stringify(providerModel)};
const providerReadback=${JSON.stringify(providerReadback)};
const query=new URLSearchParams(location.search);
const accounts=query.get("accounts")==="none"?[]:${JSON.stringify(claudeAccounts)};
const failAccounts=query.get("accounts")==="fail";
if(query.get("reset"))sessionStorage.removeItem("fixture-current");
const stored=sessionStorage.getItem("fixture-current");
let current=stored?JSON.parse(stored):providerReadback;
window.__savedBody=null;
window.fetch=async(input,init={})=>{
 const u=new URL(typeof input==="string"?input:input.url,location.origin); const path=u.pathname; const method=(init.method||"GET").toUpperCase();
 if(path==="/api/v1/auth/status")return json({authenticated:true,csrf_token:"csrf",owner:{id:"owner-1",username:"owner"}});
 if(path==="/api/v1/settings/general")return json({ok:true,general:{language:"zh-CN"}});
 if(path==="/api/v1/assistant"&&method==="GET")return json(current);
 if(path==="/api/v1/assistant/hints")return json({hints:[]});
 if(path==="/api/v1/pet"&&method==="GET")return json({state:{id:"pet",mood:"neutral",action:"idle",zone:"desk",character:"gugugaga"}});
 if(path==="/api/v1/pet/activity")return json({events:[]});
 if(path==="/api/v1/pet/approvals/pending-count")return json({ok:true,pending:0});
 if(path==="/api/v1/pet/workbench")return json({core:[],worklog:[],approvals:[],inspection:{health:"ok",checked_at:new Date().toISOString(),pending_approvals:0},channels:[],channel_total:0});
 if(path==="/api/v1/models")return json({models:[providerModel]});
 if(path==="/api/v1/codex-accounts")return json({accounts:[]});
 if(path==="/api/v1/claude-accounts")return failAccounts?json({ok:false,error:"database_busy"},500):json({accounts});
 const claudeProbe=query.get("login")==="1"?{status:"ready",auth_status:"logged_in",models:[{wire_model:"default",display_name:"Default"},{wire_model:"opus",display_name:"Opus"}]}:{status:"ready",auth_status:"not_logged_in"};
 if(path==="/api/v1/workspaces")return json({workspaces:[{id:"workspace-pet",project_id:"project_pet",name:"pet-workspace",locality:"local",transport:"native",health:"ready",capabilities:{claude:claudeProbe}}]});
 if(path==="/api/v1/pet/settings"&&method==="PUT"){
  const body=JSON.parse(init.body||"{}");
  window.__savedBody=body;
  const account=accounts.find(item=>item.id===body.pet_claude_account_id);
  current={...providerReadback,
   assistant:{...providerReadback.assistant,brain_model_id:"model_claude_native_"+body.pet_wire_model,model_id:"model_claude_native_"+body.pet_wire_model,pet_claude_account_id:body.pet_claude_account_id},
   pet_model_id:"model_claude_native_"+body.pet_wire_model,pet_model_source:"claude_native",pet_wire_model:body.pet_wire_model,
   pet_claude_account_id:body.pet_claude_account_id||"",pet_account_name:account?account.label:"",
   pet_model_label:"Claude native · "+(account?account.label+" / ":"")+body.pet_wire_model,pet_model_name:body.pet_wire_model};
  sessionStorage.setItem("fixture-current",JSON.stringify(current));
  return json({ok:true,...current});
 }
 if(path==="/api/v1/tasks")return json({tasks:[],has_more:false});
 if(path==="/api/v1/projects")return json({projects:[],has_more:false});
 if(path==="/api/v1/skills")return json({skills:[]});
 if(path==="/api/v1/events")return json({events:[],cursor:0});
 return json({});
};
window.EventSource=class extends EventTarget{constructor(){super();}close(){}};
window.confirm=()=>true;
`;
const html = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>AHA2</title><link rel="stylesheet" href="/styles.css"></head><body><main id="app"></main><script src="/fixture.js"></script><script type="module" src="/app.js"></script></body></html>`;
const mime = {".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png", ".html": "text/html"};
const server = createServer(async (req, res) => {
  const name = new URL(req.url, "http://localhost").pathname;
  try {
    if (name === "/" || name === "/index.html") {
      res.setHeader("Content-Type", "text/html");
      res.end(html);
      return;
    }
    if (name === "/fixture.js") {
      res.setHeader("Content-Type", "text/javascript");
      res.end(bootstrap);
      return;
    }
    const data = await readFile(resolve(root, "web/build", name.slice(1)));
    res.setHeader("Content-Type", mime[extname(name)] || "application/octet-stream");
    res.end(data);
  } catch {
    res.writeHead(404).end();
  }
});
await new Promise(r => server.listen(0, "127.0.0.1", r));
const url = `http://127.0.0.1:${server.address().port}`;

const pickerState = page => page.evaluate(() => {
  const model = document.querySelector("#pet-model-model");
  const selected = model?.selectedOptions?.[0];
  return {
    source: document.querySelector("#pet-model-source")?.value,
    sourceOptions: [...document.querySelectorAll("#pet-model-source option")].map(o => ({value: o.value, disabled: o.disabled, text: o.textContent})),
    modelDisabled: model?.disabled,
    shown: selected?.textContent || "",
    value: model?.value,
    accountID: selected?.dataset.accountId || "",
    groups: [...document.querySelectorAll("#pet-model-model optgroup")].map(group => group.label),
    help: document.querySelector("#pet-model-help")?.textContent || "",
    chat: document.querySelector("#pet-chat-model")?.value,
  };
});

async function openSettings(page, query = "") {
  await page.goto(url + query, {waitUntil: "networkidle"});
  await page.evaluate(() => window.dispatchEvent(new CustomEvent("aha:open-pet-settings")));
  await page.waitForSelector("#pet-model-source", {timeout: 15000});
}

async function shot(page, name) {
  if (!screenshots) return;
  const panel = page.locator(".model-source-picker").first();
  await panel.scrollIntoViewIfNeeded();
  await page.screenshot({path: resolve(screenshots, name), fullPage: false});
}

let browser;
try {
  browser = await chromium.launch({executablePath: await executable.executablePath(), args: await executable.args || [], headless: true});
  const context = await browser.newContext({viewport: {width: 1400, height: 1000}, locale: "zh-CN"});
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.on("console", message => { if (message.type() === "error") errors.push("console: " + message.text()); });

  // 1. No managed account: Claude native is greyed out and explains why.
  await openSettings(page, "/?accounts=none");
  let state = await pickerState(page);
  const native = state.sourceOptions.find(option => option.value === "claude_native");
  assert.equal(native.disabled, true, JSON.stringify(state));
  assert.match(native.text, /尚未登录 Claude Code，请先执行 claude auth login/);
  await shot(page, "1-no-account-claude-native-disabled.png");

  // 2. Managed accounts: switching to Claude native preselects a ready account.
  await openSettings(page, "/");
  await page.selectOption("#pet-model-source", "claude_native");
  state = await pickerState(page);
  assert.notEqual(state.shown, "", "model field must not be blank: " + JSON.stringify(state));
  assert.equal(state.modelDisabled, false);
  assert.equal(state.accountID, "claude-a");
  assert.equal(state.value, "default");
  assert.deepEqual(state.groups, ["Workspace 登录", "Max A · a@example.test", "Max B · b@example.test", "Max C · c@example.test"]);
  const workspaceOption = await page.evaluate(() => {
    const option = document.querySelector('#pet-model-model option[data-account-id=""], #pet-model-model optgroup:first-child option');
    return {text: option?.textContent, disabled: option?.disabled};
  });
  assert.equal(workspaceOption.disabled, true);
  assert.match(workspaceOption.text, /尚未登录 Claude Code/);
  assert.match(state.help, /Claude 官方账号/);
  await shot(page, "2-switch-to-claude-native-managed.png");

  // 3. Pick account B + opus, save, then reload: the selection reads back.
  await page.selectOption("#pet-model-model", {label: "Max B · b@example.test · opus"});
  await page.locator("#pet-settings-save").click();
  await page.waitForFunction(() => window.__savedBody !== null, null, {timeout: 5000});
  const body = await page.evaluate(() => window.__savedBody);
  assert.equal(body.pet_model_source, "claude_native");
  assert.equal(body.pet_wire_model, "opus");
  assert.equal(body.pet_claude_account_id, "claude-b");
  assert.equal(body.pet_codex_account_id, "");
  await openSettings(page, "/");
  state = await pickerState(page);
  assert.equal(state.source, "claude_native", JSON.stringify(state));
  assert.equal(state.accountID, "claude-b");
  assert.equal(state.value, "opus");
  assert.match(state.chat, /Claude native · Max B \/ opus/);
  await shot(page, "3-saved-managed-account-reopened.png");

  // 4. task-1040 review: the account list fails to load while the saved runtime
  //    is a managed account. Saving an unrelated setting must send the same
  //    account and model back, never "" (which means "use the Workspace login").
  for (const login of ["0", "1"]) {
    await openSettings(page, `/?accounts=fail&login=${login}`);
    state = await pickerState(page);
    assert.equal(state.source, "claude_native", `login=${login} ` + JSON.stringify(state));
    assert.equal(state.accountID, "claude-b", `login=${login} ` + JSON.stringify(state));
    assert.equal(state.value, "opus");
    assert.match(state.help, /保存会保留当前账号/);
    await page.evaluate(() => { window.__savedBody = null; });
    await page.fill("#pet-idle-minutes", login === "1" ? "12" : "11");
    await page.locator("#pet-settings-save").click();
    await page.waitForFunction(() => window.__savedBody !== null, null, {timeout: 5000});
    const kept = await page.evaluate(() => window.__savedBody);
    assert.equal(kept.pet_model_source, "claude_native", `login=${login}`);
    assert.equal(kept.pet_wire_model, "opus", `login=${login}`);
    assert.equal(kept.pet_claude_account_id, "claude-b", `login=${login}`);
  }
  if (screenshots) await shot(page, "4-account-list-failed-keeps-account.png");

  assert.deepEqual(errors, [], "page errors");
  console.log("pet Claude account browser check passed");
} finally {
  if (browser) await browser.close();
  server.close();
}
