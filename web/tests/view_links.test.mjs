// Task tool panels link to 资源 → 浏览器/硬件/邮箱 with data-view-link entries.
// The app routes those clicks itself (see viewLinkClickHash in ui_helpers.ts
// and navigateToLocationHash in main.ts), so each empty state has to render a
// marked entry with the right hash. view_links.browser.mjs covers the click
// leaving the task detail in the real app.
import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const build = resolve(import.meta.dirname, "..", "build");
const src = resolve(import.meta.dirname, "..", "src");
const {viewLinkClickHash} = await import(pathToFileURL(resolve(build, "ui_helpers.js")).href);
const mailTask = await import(pathToFileURL(resolve(build, "mail_task.js")).href);
const hardware = await import(pathToFileURL(resolve(build, "hardware_panel.js")).href);

const VIEWS = new Set(["resources", "tasks", "knowledge", "pet-workbench", "hardware"]);
const isViewName = name => VIEWS.has(name);

// A minimal stand-in for Element.closest over a parent chain.
function element(attributes, parent = null) {
  return {
    parent,
    getAttribute: name => attributes[name] ?? null,
    matches: selector => selector === "[data-view-link]" && "data-view-link" in attributes,
    closest(selector) {
      for (let node = this; node; node = node.parent) if (node.matches(selector)) return node;
      return null;
    },
  };
}
const click = (target, overrides = {}) => ({
  target, defaultPrevented: false, metaKey: false, ctrlKey: false, shiftKey: false, ...overrides,
});

test("data-view-link anchors and buttons resolve to their top-level hash", () => {
  const anchor = element({"data-view-link": "", href: "#resources?tab=browser"});
  assert.equal(viewLinkClickHash(click(anchor), isViewName), "#resources?tab=browser");
  // A click on the link's icon or label still finds the marked ancestor.
  const label = element({}, anchor);
  assert.equal(viewLinkClickHash(click(label), isViewName), "#resources?tab=browser");
  const button = element({"data-view-link": "#resources?tab=hardware"});
  assert.equal(viewLinkClickHash(click(button), isViewName), "#resources?tab=hardware");
});

test("new-tab, handled and unmarked clicks are left to the browser", () => {
  const anchor = element({"data-view-link": "", href: "#resources?tab=mail"});
  for (const overrides of [{metaKey: true}, {ctrlKey: true}, {shiftKey: true}, {defaultPrevented: true}]) {
    assert.equal(viewLinkClickHash(click(anchor, overrides), isViewName), null, JSON.stringify(overrides));
  }
  assert.equal(viewLinkClickHash(click(element({href: "#resources?tab=mail"})), isViewName), null, "unmarked links keep hashchange routing");
  assert.equal(viewLinkClickHash(click(element({"data-view-link": "", href: "#heading-slug"})), isViewName), null);
  assert.equal(viewLinkClickHash(click(element({"data-view-link": "", href: "https://example.com/#resources"})), isViewName), null);
  assert.equal(viewLinkClickHash(click(null), isViewName), null);
  assert.equal(viewLinkClickHash(click({}), isViewName), null, "text nodes have no closest()");
});

test("the browser panel's create-profile entry is a data-view-link to the browser tab", async () => {
  const source = await readFile(resolve(src, "browser_task_panel.ts"), "utf8");
  assert.match(source, /<a class="desktop-browser-cta" data-view-link href="#resources\?tab=browser">\$\{windowText\("前往资源页创建 Profile", "Create profile in Resources"\)\}<\/a>/);
});

const hardwareDetail = (id, overrides = {}) => ({
  task: {id, status: "active", read_only: false},
  hardware: [], hardware_resources: [], ...overrides,
});

test("the hardware panel links its empty state to the hardware tab and omits removed manage button", () => {
  const html = hardware.renderHardwarePanel(hardwareDetail("task-hw-empty"));
  assert.doesNotMatch(html, /data-view="hardware"/, "the retired hardware view name must not come back");
  assert.match(html, /<a class="desktop-browser-cta" data-view-link href="#resources\?tab=hardware">前往硬件资源页添加<\/a>/);
  assert.doesNotMatch(html, /hardware-group-row|hardware-group-select|hardware-config-collapse|hardware-manage-resources/);
  const remote = hardware.renderHardwarePanel(hardwareDetail("task-hw-remote", {task: {id: "task-hw-remote", status: "active", read_only: true}}));
  assert.doesNotMatch(remote, /data-view-link/, "a remote read-only Task cannot manage hardware");
});

const detail = {task: {id: "task_mail", status: "active"}};
const options = accounts => ({accounts, templates: [], messages: [], attachments: [], build_artifacts: []});
const account = (overrides = {}) => ({id: "mail_1", name: "工作", address: "a@example.com", status: "active", ...overrides});
const binding = (overrides = {}) => ({
  binding_id: "b1", account_id: "mail_1", binding_scope: "task", display_name: "工作", from_address: "a@example.com",
  status: "active", credential_configured: true, allowed_recipients: [], ...overrides,
});
const mailCTA = html => html.match(/<a class="desktop-browser-cta task-mail-resources-cta" data-view-link href="#resources\?tab=mail">([^<]+)<\/a>/)?.[1] || "";

test("the mail panel links to the mail tab when no account exists", () => {
  assert.equal(mailCTA(mailTask.renderTaskMailPanel(detail, options([]), [], false)), "前往资源页添加邮箱账号");
  // Deleted accounts do not count: the owner still has nothing to bind.
  const onlyDeleted = mailTask.renderTaskMailPanel(detail, options([]), [account({status: "deleted"})], false);
  assert.equal(mailCTA(onlyDeleted), "前往资源页添加邮箱账号");
  assert.doesNotMatch(onlyDeleted, /task-mail-binding-form/, "an empty account picker is not offered");
});

test("the mail panel links to the mail tab when the Task has no usable account", () => {
  for (const accounts of [[], [binding({status: "disabled"})], [binding({credential_configured: false})]]) {
    const html = mailTask.renderTaskMailPanel(detail, options(accounts), [account()], false);
    assert.equal(mailCTA(html), "前往资源页配置邮箱账号", JSON.stringify(accounts));
    assert.match(html, /task-mail-binding-form/);
  }
  const usable = mailTask.renderTaskMailPanel(detail, options([binding()]), [account()], false);
  assert.equal(mailCTA(usable), "", "a usable binding needs no resources entry");
  assert.equal(mailCTA(mailTask.renderTaskMailPanel(detail, null, [], true)), "", "no entry while loading");
});

test("new link labels have English text", async () => {
  const source = await readFile(resolve(src, "i18n.ts"), "utf8");
  // Panel copy is Chinese in the markup; the DOM translator maps it to English.
  for (const phrase of ["前往硬件资源页添加", "前往资源页添加邮箱账号", "前往资源页配置邮箱账号"]) {
    assert.match(source, new RegExp(`"${phrase}": "[A-Z]`), phrase);
  }
});

test("mail separates configured accounts from task bindings without a default", () => {
  const empty = mailTask.renderTaskMailPanel(detail, options([]), [], false);
  assert.match(empty, /系统尚未配置邮箱账号/);
  const candidate = mailTask.renderTaskMailPanel(detail, options([]), [account()], false);
  assert.match(candidate, /当前任务尚未绑定/);
  assert.match(candidate, /<select name="account_id" required><option value="">选择邮箱账号/);
  for (const task of [{status:"completed"}, {status:"active",read_only:true}]) {
    const locked = mailTask.renderTaskMailPanel({task}, options([binding()]), [account()], false);
    assert.match(locked, /id="task-mail-compose"[^>]*disabled/);
    assert.doesNotMatch(locked, /data-task-mail-unbind|id="task-mail-binding-form"/);
  }
});
