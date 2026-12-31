import test from "node:test";
import assert from "node:assert/strict";
import {readFile, readdir} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";
import {gzipSync} from "node:zlib";

test("interactive region state restores scroll, focus, controls, and expansion", async () => {
  const previous = {
    HTMLElement: globalThis.HTMLElement,
    document: globalThis.document,
  };
  class FakeClassList {
    constructor(names = []) { this.names = new Set(names); }
    contains(name) { return this.names.has(name); }
    add(name) { this.names.add(name); }
  }
  class FakeElement {
    constructor(tagName, options = {}) {
      this.tagName = tagName.toUpperCase();
      this.id = options.id || "";
      this.dataset = {...(options.dataset || {})};
      this.classList = new FakeClassList(options.classes || []);
      this.parentElement = null;
      this.children = [];
      this.scrollTop = options.scrollTop || 0;
      this.scrollLeft = options.scrollLeft || 0;
      this.scrollHeight = options.scrollHeight || 0;
      this.scrollWidth = options.scrollWidth || 0;
      this.clientHeight = options.clientHeight || 0;
      this.clientWidth = options.clientWidth || 0;
      this.disabled = Boolean(options.disabled);
      this.open = Boolean(options.open);
      this.name = options.name || "";
      this.value = options.value || "";
      // defaultValue/defaultChecked are what the markup rendered: they stay put
      // while the user edits the control, and a render replaces both.
      this.defaultValue = options.defaultValue ?? this.value;
      this.type = options.type || "";
      this.checked = Boolean(options.checked);
      this.defaultChecked = options.defaultChecked ?? this.checked;
      this.selectionStart = options.selectionStart ?? null;
      this.selectionEnd = options.selectionEnd ?? null;
    }
    append(...children) {
      for (const child of children) { child.parentElement = this; this.children.push(child); }
    }
    querySelectorAll(selector) {
      if (selector !== "*") return [];
      const result = [];
      const visit = element => { for (const child of element.children) { result.push(child); visit(child); } };
      visit(this);
      return result;
    }
    hasAttribute(name) { return name === "disabled" && this.disabled; }
    focus() { globalThis.document.activeElement = this; }
    setSelectionRange(start, end) { this.selectionStart = start; this.selectionEnd = end; }
  }
  const tree = fresh => {
    const root = new FakeElement("div");
    const list = new FakeElement("div", {dataset: {uiKey: "model-list"}, classes: ["detected-list"], scrollTop: fresh ? 0 : 140, scrollHeight: 500, clientHeight: 200});
    const search = new FakeElement("input", {id: "detect-search", type: "search", value: fresh ? "" : "model-b", defaultValue: "", selectionStart: fresh ? 0 : 3, selectionEnd: fresh ? 0 : 5});
    const selected = new FakeElement("input", {dataset: {uiKey: "selected-model"}, type: "checkbox", checked: fresh, defaultChecked: true});
    const pending = new FakeElement("input", {dataset: {uiKey: "pending-model"}, type: "checkbox", checked: fresh, defaultChecked: true, disabled: !fresh});
    const details = new FakeElement("details", {dataset: {uiKey: "details"}, open: !fresh});
    const message = new FakeElement("article", {dataset: {messageId: "message-1"}, classes: fresh ? [] : ["expanded"]});
    list.append(selected, pending);
    root.append(search, list, details, message);
    return {root, list, search, selected, pending, details, message};
  };
  try {
    globalThis.HTMLElement = FakeElement;
    const oldTree = tree(false);
    globalThis.document = {activeElement: oldTree.search};
    const helpers = await import(pathToFileURL(resolve(import.meta.dirname, "..", "build", "ui_helpers.js")));
    const state = helpers.captureInteractiveRegion(oldTree.root);
    const newTree = tree(true);
    globalThis.document.activeElement = null;
    helpers.restoreInteractiveRegion(newTree.root, state);
    assert.equal(newTree.list.scrollTop, 140);
    assert.equal(newTree.search.value, "model-b");
    assert.equal(globalThis.document.activeElement, newTree.search);
    assert.deepEqual([newTree.search.selectionStart, newTree.search.selectionEnd], [3, 5]);
    assert.equal(newTree.selected.checked, false, "enabled user choice should survive");
    assert.equal(newTree.pending.checked, true, "newly enabled live result should keep its rendered default");
    assert.equal(newTree.details.open, true);
    assert.equal(newTree.message.classList.contains("expanded"), true);

    // A select whose saved value no longer exists among its options (captured
    // before the options loaded, or pointing at a removed entry) must fall back
    // to the freshly rendered default. Forcing the stale value leaves the select
    // at selectedIndex -1, which silently empties everything derived from it.
    const withSelect = (options, renderedDefault, liveValue = renderedDefault) => {
      const root = new FakeElement("div");
      const select = new FakeElement("select", {id: "task-project", name: "project_id"});
      // Mirror the browser: options is a live list, defaultSelected records the
      // rendered selection, value picks a matching option, and a value with no
      // match leaves selectedIndex at -1.
      select.options = options.map(option => ({value: option, selected: false, defaultSelected: option === renderedDefault}));
      Object.defineProperty(select, "value", {
        get() { return select.options[select.selectedIndex]?.value ?? ""; },
        set(next) {
          select.selectedIndex = select.options.findIndex(option => option.value === next);
          select.options.forEach((option, index) => { option.selected = index === select.selectedIndex; });
        },
      });
      Object.defineProperty(select, "defaultValue", {
        get() { return select.options.find(option => option.defaultSelected)?.value ?? ""; },
      });
      select.selectedIndex = -1;
      select.value = liveValue;
      root.append(select);
      return {root, select};
    };
    const capturedEmpty = withSelect([], "");
    const capturedState = helpers.captureInteractiveRegion(capturedEmpty.root);
    const repopulated = withSelect(["project-1", "project-2"], "project-1");
    helpers.restoreInteractiveRegion(repopulated.root, capturedState);
    assert.equal(repopulated.select.value, "project-1", "a stale empty select value must adopt the new default");

    // A value that is still offered keeps winning over the default.
    const keptSource = withSelect(["project-1", "project-2"], "project-1", "project-2");
    const keptState = helpers.captureInteractiveRegion(keptSource.root);
    const keptTarget = withSelect(["project-1", "project-2"], "project-1");
    helpers.restoreInteractiveRegion(keptTarget.root, keptState);
    assert.equal(keptTarget.select.value, "project-2", "a still-valid selection must be preserved");

    // A field captured before its async settings arrived is pristine and empty;
    // the render that lands with the saved value must keep it. Replaying the
    // capture here is the #other Agent API override bug: the input showed empty
    // even though the stored address was present in the markup.
    const withURLInput = (renderedDefault, value = renderedDefault) => {
      const root = new FakeElement("div");
      const input = new FakeElement("input", {id: "agent-api-url", type: "url", value, defaultValue: renderedDefault});
      root.append(input);
      return {root, input};
    };
    const pendingSettings = withURLInput("");
    const pendingState = helpers.captureInteractiveRegion(pendingSettings.root);
    const loadedSettings = withURLInput("https://troubleshoot.example.test");
    helpers.restoreInteractiveRegion(loadedSettings.root, pendingState);
    assert.equal(loadedSettings.input.value, "https://troubleshoot.example.test",
      "a pristine capture must not overwrite a value that finished loading");

    // The same render must still keep what the user typed: an edited field is
    // not pristine, so its live value goes back instead of the rendered default.
    const edited = withURLInput("https://troubleshoot.example.test", "https://draft.example.test");
    const editedState = helpers.captureInteractiveRegion(edited.root);
    const rerendered = withURLInput("https://troubleshoot.example.test");
    helpers.restoreInteractiveRegion(rerendered.root, editedState);
    assert.equal(rerendered.input.value, "https://draft.example.test",
      "a user edit must survive a same-view re-render");
  } finally {
    if (previous.HTMLElement === undefined) delete globalThis.HTMLElement; else globalThis.HTMLElement = previous.HTMLElement;
    if (previous.document === undefined) delete globalThis.document; else globalThis.document = previous.document;
  }
});

test("testing the current proxy never persists or switches settings", async () => {
  const previousDocument = globalThis.document;
  class FakeClassList {
    toggle() {}
  }
  class FakeElement {
    constructor(value = "") {
      this.value = value;
      this.disabled = false;
      this.textContent = "";
      this.classList = new FakeClassList();
      this.listeners = new Map();
    }
    addEventListener(name, listener) { this.listeners.set(name, listener); }
    fire(name) { this.listeners.get(name)?.({currentTarget: this, preventDefault() {}, stopPropagation() {}}); }
  }
  const elements = new Map([
    ["#proxy-test-status", new FakeElement()],
    ["#proxy-mode", new FakeElement("external")],
    ["#proxy-http", new FakeElement("http://127.0.0.1:18080")],
    ["#proxy-https", new FakeElement("http://127.0.0.1:18443")],
    ["#proxy-bypass", new FakeElement("localhost")],
    ["#test-proxy", new FakeElement()],
  ]);
  globalThis.document = {
    querySelector(selector) { return elements.get(selector) || null; },
    querySelectorAll() { return []; },
  };
  const root = resolve(import.meta.dirname, "..");
  const proxySource = await readFile(resolve(root, "build", "proxy_settings.js"), "utf8");
  const apiVersion = proxySource.match(/\.\/api\.js(\?v=[^"]+)?/i)?.[1] || "";
  const apiURL = pathToFileURL(resolve(root, "build", "api.js"));
  apiURL.search = apiVersion;
  const apiModule = await import(apiURL);
  const proxyModule = await import(pathToFileURL(resolve(root, "build", "proxy_settings.js")));
  const originalUpdate = apiModule.api.updateProxySettings;
  const originalTest = apiModule.api.testProxySettings;
  let writes = 0;
  let tested;
  try {
    apiModule.api.updateProxySettings = async () => { writes++; throw new Error("unexpected write"); };
    apiModule.api.testProxySettings = async settings => { tested = settings; return {status_code: 200, elapsed_ms: 12}; };
    proxyModule.bindProxySettings({
      settings: {mode: "external", http_proxy: "", https_proxy: "", no_proxy: "", managed_refresh_interval_minutes: 1440},
      managed: {configured: false, profiles: [], url_configured: false, nodes: [], unsupported_count: 0, unsupported_types: [], status: "idle"},
      onChanged() { throw new Error("proxy test unexpectedly changed state"); },
      setMessage() {},
    });
    assert.equal(elements.get("#test-proxy").listeners.has("click"), true);
    elements.get("#test-proxy").fire("click");
    await new Promise(resolve => setTimeout(resolve, 0));
    assert.equal(writes, 0);
    assert.equal(typeof tested, "object", elements.get("#proxy-test-status").textContent);
    assert.deepEqual(
      {mode: tested.mode, http_proxy: tested.http_proxy, https_proxy: tested.https_proxy, no_proxy: tested.no_proxy},
      {mode: "external", http_proxy: "http://127.0.0.1:18080", https_proxy: "http://127.0.0.1:18443", no_proxy: "localhost"},
    );
    assert.match(elements.get("#proxy-test-status").textContent, /代理可用/);
  } finally {
    apiModule.api.updateProxySettings = originalUpdate;
    apiModule.api.testProxySettings = originalTest;
    if (previousDocument === undefined) delete globalThis.document; else globalThis.document = previousDocument;
  }
});

test("forms and action groups stay aligned without narrow-window button distortion", async () => {
  const styles = await readFile(resolve(import.meta.dirname, "..", "src", "styles.css"), "utf8");
  assert.match(styles, /\.channel-create-form \{[^}]*grid-template-columns:\s*minmax\(160px,220px\) minmax\(220px,1fr\) max-content;[^}]*align-items:\s*end/);
  assert.match(styles, /\.channel-create-form label \{[^}]*margin:\s*0/);
  assert.match(styles, /\.channel-create-form > button \{[^}]*min-height:\s*38px;[^}]*white-space:\s*nowrap/);
  assert.match(styles, /\.managed-profile-meta \{[^}]*grid-template-columns:\s*minmax\(160px,240px\) max-content;[^}]*justify-content:\s*start/);
  assert.match(styles, /\.managed-profile-meta label \{[^}]*margin:\s*0/);
  assert.match(styles, /\.dialog-actions \{[^}]*flex-wrap:\s*wrap/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*760px\)[\s\S]*?\.dialog-actions \{[^}]*grid-template-columns:\s*repeat\(auto-fit,minmax\(120px,1fr\)\)/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*520px\)[\s\S]*?\.managed-profile-card-actions[^\{]*\{[^}]*grid-template-columns:\s*repeat\(2,minmax\(0,1fr\)\)/);
  assert.match(styles, /\.actions > button, \.row-actions > button, \.task-card-actions > button \{[^}]*white-space:\s*nowrap/);
  assert.match(styles, /\.task-channel-switcher label \{[^}]*margin:\s*0/);
  assert.match(styles, /dialog > \.dialog-head \{[^}]*padding:\s*18px 18px 0/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*760px\)[\s\S]*?\.provider-layout \.provider-row \{[^}]*grid-template-columns:\s*minmax\(0,1fr\) auto/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*400px\)[\s\S]*?\.dialog-actions \{[^}]*grid-template-columns:\s*minmax\(0,1fr\)/);
  assert.match(styles, /\.models-table-wrap \.models-table th:nth-child\(3\)/);
  assert.doesNotMatch(styles, /\n\s*th:nth-child\(2\),\s*td:nth-child\(2\)/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*760px\)[\s\S]*?\.task-draft-banner button \{[^}]*grid-column:\s*1 \/ -1/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*760px\)[\s\S]*?\.remote-readonly-actions \{[^}]*grid-column:\s*1 \/ -1/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*760px\)[\s\S]*?\.sync-domain-grid \{[^}]*grid-template-columns:\s*repeat\(2,minmax\(0,1fr\)\);[^}]*overflow:\s*visible/);
  assert.match(styles, /@container hardware-area \(max-width: 400px\)[\s\S]*?\.hardware-send textarea \{[^}]*grid-column: 1 \/ 3/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*360px\)[\s\S]*?\.agent-turn-row code \{[^}]*display:\s*none/);
  assert.match(styles, /@container ui-viewport \(max-width:\s*360px\)[\s\S]*?\.hardware-terminal-keys \{[^}]*grid-template-columns:\s*repeat\(4,minmax\(0,1fr\)\);[^}]*overflow:\s*visible/);
});

test("task channel panel explains takeover, private-chat exclusivity and shared context before binding", async () => {
  const main = await readFile(resolve(import.meta.dirname, "..", "src", "main.ts"), "utf8");
  const panel = await readFile(resolve(import.meta.dirname, "..", "src", "task_channel_panel.ts"), "utf8");
  // Already bound conversations are not offered again; occupied ones say who holds them.
  assert.match(panel, /result\.destinations\.filter\(item => !bound\.has\(item\.conversation_id\)\)/);
  assert.match(panel, /const occupied = Boolean\(item\.target_task_id && item\.target_task_id !== view\.taskID\)/);
  assert.match(panel, /item\.target_task_code \|\| item\.target_task_name \|\| "其他 Task"/);
  assert.match(panel, /只转移这一个会话，不影响两个 Task 的其他绑定/);
  assert.match(panel, /一个 Task 只能绑定一个 Owner 私聊，继续会解除/);
  assert.match(panel, /同一任务的私聊和各群共享工作上下文/);
  assert.match(panel, /channel_route_occupant_changed/);
  // The old single-route switch that replaced the previous channel is gone.
  assert.doesNotMatch(main, /切换后旧渠道将停止接收该 Task 的回复/);
  assert.doesNotMatch(panel, /切换后旧渠道将停止接收该 Task 的回复/);
});

test("channel lifecycle renders active and retired actions with guarded purge", async () => {
  const root = resolve(import.meta.dirname, "..");
  const module = await import(pathToFileURL(resolve(root, "build", "channels.js")));
  const context = {models: [], accounts: [], projects: [], workspaces: [], knowledge: [], libraries: []};
  const instance = {
    id: "channel-1",
    plugin_id: "feishu",
    provider_key: "feishu",
    owner_id: "owner-1",
    runtime_device_id: "device-1",
    name: "团队飞书",
    status: "ready",
    effective_availability: "available",
    revision: 7,
    credential_configured: true,
    owner_bound: true,
    host_project_id: "project-channel-1",
    host_workspace_id: "workspace-channel-1",
    created_at: "2026-09-10T00:00:00Z",
    updated_at: "2026-09-10T00:00:00Z",
  };
  const styles = await readFile(resolve(root, "src", "styles.css"), "utf8");
  const active = module.renderChannels([], [instance], context);
  assert.match(active, /data-channel-reset-binding="channel-1"/);
  assert.match(active, /data-channel-archive="channel-1"/);
  assert.match(active, /data-channel-settings-open="channel-1"/);
  assert.match(active, /data-channel-conversations-open="channel-1"/);
  assert.match(active, />设置</);
  assert.match(active, />会话</);
  assert.match(active, /更新权限/);
  assert.match(active, /权限更新仅做增量授权/);
  assert.match(active, /AHA 运行时菜单可独立勾选/);
  assert.doesNotMatch(active, /data-channel-activity|data-channel-knowledge="|Owner 收件箱与投递|机器人显示名称|runtime_bot_display_name_override/);
  assert.doesNotMatch(active, /data-channel-credentials/);
  assert.match(active, /<dt>App ID<\/dt>/);
  assert.match(active, /channel-instance-actions/);
  assert.match(styles, /\.channel-instance-actions, \.channel-instance-maintenance \{[^}]*display: flex; flex-wrap: wrap/);
  assert.doesNotMatch(active, /人工整理并共享|channel-record-promote/);

  const combinedContext = {
    ...context,
    models: [
      {id: "model-codex", display_name: "GPT-5", provider_name: "Codex", source: "official", backend: "codex", wire_model: "gpt-5", provider_id: "official"},
      {id: "model-provider", display_name: "Claude", provider_name: "Provider", source: "provider", backend: "claude", wire_model: "claude", provider_id: "provider"},
    ],
    accounts: [
      {id: "account-a", label: "账号 A", status: "ready", credential_configured: true, available_models: [{wire_model: "gpt-5", display_name: "GPT-5"}]},
      {id: "account-b", label: "账号 B", status: "ready", credential_configured: true, available_models: [{wire_model: "gpt-5", display_name: "GPT-5"}]},
    ],
  };
  const combinedSelect = module.channelRuntimeEditor({runtime_default: {model_id: "model-codex", codex_account_id: "account-b"}}, combinedContext, instance);
  assert.match(combinedSelect, /id="channel-runtime-source"/);
  assert.match(combinedSelect, /id="channel-runtime-model"/);
  assert.match(combinedSelect, /Codex 官方账号/);
  assert.match(combinedSelect, /账号 A · GPT-5/);
  assert.match(combinedSelect, /账号 B · GPT-5/);
  assert.match(combinedSelect, /Provider 模型/);
  assert.match(combinedSelect, /data-account-id="account-b" selected/);
  // One selected option per select: the saved source and the saved account/model.
  assert.equal((combinedSelect.match(/ selected/g) || []).length, 2);

  const legacySelect = module.channelRuntimeEditor({
    runtime_default: {model_id: "", codex_account_id: ""},
    runtime_assistant_dm: {inherit: true, model_id: "model_stale", codex_account_id: "acct_stale"},
    runtime_group_digital_human: {model_id: "model_stale"},
  }, context, instance);
  assert.doesNotMatch(legacySelect, /model_stale|assistant_model_id|group_model_id/);
  assert.match(legacySelect, /Provider 模型/);

  const retired = module.renderChannels([], [{...instance, status: "retired"}], context);
  for (const marker of ["已归档", "data-channel-view", "data-channel-export", "data-channel-purge", "永久删除"]) assert.match(retired, new RegExp(marker));
  for (const forbidden of ["data-channel-instance-toggle", "data-channel-onboard", "data-channel-settings", "data-channel-credentials", "data-channel-reset-binding", "data-channel-archive"]) assert.doesNotMatch(retired, new RegExp(forbidden));
  assert.equal(module.channelPurgePreviewMessage({name: "团队飞书", tasks: 2, conversations: 3, messages: 5, attachments: 7}), "将永久删除“团队飞书”及其本地归档：2 个任务、3 个会话、5 条消息、7 个附件。此操作不可恢复，飞书后台应用不会自动删除。");

  const source = await readFile(resolve(root, "src", "channels.ts"), "utf8");
  assert.ok(source.indexOf("channelInstancePurgePreview(instanceID)") < source.indexOf("window.confirm(channelPurgePreviewMessage(preview))"));
  assert.ok(source.indexOf("window.confirm(channelPurgePreviewMessage(preview))") < source.indexOf("window.prompt(`请输入实例名"));
  assert.ok(source.indexOf("window.prompt(`请输入实例名") < source.indexOf("api.purgeChannelInstance(instanceID"));
  assert.match(source, /waitForChannelReadiness/);
  assert.match(source, /api\.channelInstance\(instanceID\)/);
  assert.match(source, /status === "ready"/);
  assert.match(source, /渠道已就绪，可以开始收发消息/);
  assert.match(source, /channelOnboardingOptions/);
  assert.match(source, /showOnboardingSetup/);
  assert.match(source, /channel_permission_id/);
  assert.doesNotMatch(source, /name="channel_runtime_menu"/);
  assert.match(source, /已开启权限不能在扫码中撤销/);
  assert.match(source, /resetChannelRuntimeMenus/);
  assert.match(source, /重置菜单/);
  assert.match(source, /openChannelSettings/);
  assert.match(source, /openChannelConversations/);
  assert.match(source, /api\.channelConversations/);
  assert.match(source, /刷新群聊/);
  assert.doesNotMatch(source, /feishu_group_message_allowlist|飞书群消息白名单/);
  const group = {
    id: "conversation-1", endpoint_kind: "group_digital_human", display_name: "测试群",
    status: "active", inbound_count: 2, outbound_count: 1,
    group: {chat_id: "oc_test", receive_all_messages: true, topic_wake_mode: "full"},
    last_mention_inbound: {at: "2026-11-25T12:00:00Z", state: "processed", outcome: "delivered_to_task"},
    last_non_mention_inbound: {at: "2026-11-25T11:00:00Z", state: "listening", outcome: "listening_only"},
  };
  const listening = module.conversationCard(group);
  assert.match(listening, /绑定任务[\s\S]*接收全量消息[\s\S]*话题唤醒方式[\s\S]*入站 <b>/);
  assert.match(listening, /@ 由群聊电子人接/);
  assert.match(listening, /data-group-reception="oc_test" checked/);
  assert.match(listening, /最近入站（@）：processed.*delivered_to_task/);
  assert.match(listening, /最近入站（非 @）：listening.*listening_only/);
  assert.match(listening, /value="full" selected>全量唤醒/);
  assert.doesNotMatch(listening, /data-group-topic-wake="full" disabled/);
  assert.doesNotMatch(listening, /不在机器人群列表/);
  const unlisted = module.conversationCard({...group, bound_task_id: "task-1", not_in_bot_group_list: true});
  assert.match(unlisted, /不在机器人群列表/);
  assert.match(unlisted, /data-group-reception="oc_test" checked/);
  const mentionsOnly = module.conversationCard({...group, bound_task_id: "task-1", group: {...group.group, receive_all_messages: false, topic_wake_mode: "mention"}});
  assert.match(mentionsOnly, /@ 仍唤醒绑定任务/);
  assert.match(mentionsOnly, /仅 @/);
  assert.doesNotMatch(mentionsOnly, /data-group-reception="oc_test" checked/);
  assert.match(mentionsOnly, /data-group-topic-wake="mention" disabled/);
  assert.match(mentionsOnly, /请先开启「接收全量消息」/);
  assert.match(mentionsOnly, /value="mention" selected>需 @/);
  assert.match(source, /channel-conversation-card/);
  assert.match(source, /绑定任务/);
  assert.match(source, /最近入站/);
  assert.match(source, /最近出站/);
  assert.doesNotMatch(source, /data-channel-activity|data-channel-knowledge="|Owner 收件箱与投递/);
  assert.doesNotMatch(source, /runtime_bot_display_name_override|机器人显示名称|data-channel-settings="/);
  const originalFetch = globalThis.fetch;
  const originalWindow = globalThis.window;
  let refreshed = 0;
  const messages = [];
  globalThis.window = {setTimeout};
  globalThis.fetch = async () => new Response(JSON.stringify({instance: {...instance, status: "ready"}}), {status: 200, headers: {"content-type": "application/json"}});
  try {
    await module.waitForChannelReadiness("channel-1", {
      refresh: async () => { refreshed++; },
      setMessage: (kind, message) => messages.push([kind, message]),
    });
  } finally {
    globalThis.fetch = originalFetch;
    globalThis.window = originalWindow;
  }
  assert.equal(refreshed, 1);
  assert.deepEqual(messages, [["success", "渠道已就绪，可以开始收发消息。"]]);
});

test("channel lifecycle API and archived projects share the purge path", async () => {
  const root = resolve(import.meta.dirname, "..");
  const api = await readFile(resolve(root, "src", "api.ts"), "utf8");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const types = await readFile(resolve(root, "src", "types.ts"), "utf8");
  for (const route of ["reset-binding", "/archive", "purge-preview", "/purge"]) assert.match(api, new RegExp(route));
  assert.match(api, /resetChannelBinding[\s\S]*?method: "POST"[\s\S]*?"If-Match"/);
  assert.match(api, /archiveChannelInstance[\s\S]*?method: "POST"[\s\S]*?"If-Match"/);
  assert.match(api, /purgeChannelInstance[\s\S]*?"If-Match"[\s\S]*?confirmation_name/);
  assert.match(types, /channel_instance_id\?: string/);
  assert.match(types, /channel_retired\?: boolean/);
  assert.match(types, /"retired"/);
  assert.match(main, /project\.channel_retired[\s\S]*?purgeArchivedChannelProject/);
  assert.match(main, /purgeArchivedChannelProject[\s\S]*?purgeRetiredChannelInstance/);
  assert.match(main, /function canCreateInProject\(project: Project\): boolean \{\s*return !project\.channel_retired && !isSystemProject\(project\);/);
  assert.match(main, /function taskCreationProjects\(projects: Project\[\]\): Project\[\] \{\s*return projects\.filter\(canCreateInProject\);/);
});

test("channel reauthorization explains menu preservation and separate creation", async () => {
  const channels = await readFile(resolve(import.meta.dirname, "..", "build", "channels.js"), "utf8");
  assert.match(channels, /initial.mode === "existing_app"/);
  assert.match(channels, /不修改已有菜单/);
  assert.match(channels, /AHA 运行时菜单可独立勾选，不修改飞书后台已有菜单/);
  assert.match(channels, /新应用会执行一次 AHA 菜单初始化并提交发布/);
  assert.doesNotMatch(channels, /用于新增机器人菜单或显示名权限/);
});

test("workspace detection renders inaccessible, Git, and backend probe states", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderWorkspaceDetection} = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")));
  const base = {id: "workspace-1", project_id: "project-1", name: "Workspace", locality: "local", transport: "native", root_path: "C:/repo", ssh_password_configured: false, health: "degraded"};
  const unavailable = renderWorkspaceDetection({
    ...base,
    health: "error",
    capabilities: {workspace: {status: "unavailable", error: "Workspace 不可访问: <denied>"}},
    repository: {},
  });
  assert.match(unavailable, /Workspace 不可访问/);
  assert.match(unavailable, /&lt;denied&gt;/);
  assert.doesNotMatch(unavailable, /<denied>/);

  const probes = renderWorkspaceDetection({
    ...base,
    capabilities: {
      workspace: {status: "ready"},
      platform: {status: "execution_failed", error: "平台检测执行失败: timeout"},
      codex: {status: "not_installed"},
      claude: {status: "execution_failed", error: "Claude 检测执行失败: bad config"},
      dsh: {status: "not_installed"},
    },
    repository: {status: "not_repository", is_git: false, message: "该目录不是 Git 仓库"},
  });
  assert.match(probes, /该目录不是 Git 仓库/);
  assert.match(probes, /Codex 未安装/);
  assert.match(probes, /Claude 检测执行失败: bad config/);
  assert.match(probes, /平台检测执行失败: timeout/);

  const gitFailure = renderWorkspaceDetection({
    ...base,
    capabilities: {workspace: {status: "ready"}, codex: {status: "ready", version: "1.0"}},
    repository: {status: "execution_failed", is_git: false, error: "Git 检测执行失败: permission denied"},
  });
  assert.match(gitFailure, /Git 检测执行失败: permission denied/);
  assert.match(gitFailure, /proto codex/);
  assert.match(gitFailure, /Codex · 1\.0/);

  const versions = renderWorkspaceDetection({
    ...base,
    capabilities: {
      workspace: {status: "ready"},
      codex: {status: "ready", version: "codex-cli 0.153.4"},
      claude: {status: "ready", version: "2.1.0"},
      dsh: {status: "ready", version: "0.2.1-rc.2"},
    },
    repository: {status: "ready", is_git: true},
  });
  assert.match(versions, /Codex · codex-cli 0\.153\.4/);
  assert.match(versions, /Claude · 2\.1\.0/);
  assert.match(versions, /DSH · 0\.2\.1-rc\.2/);

  const agentAPI = renderWorkspaceDetection({
    ...base,
    agent_api_status: "ready",
    agent_api_resolved_url: "http://172.28.0.1:8766",
    capabilities: {workspace: {status: "ready"}, agent_api: {status: "ready", url: "http://172.28.0.1:8766"}},
    repository: {status: "ready", is_git: true},
  });
  assert.match(agentAPI, /Agent API · 直连 http:\/\/172\.28\.0\.1:8766/);

  const agentAPITunnel = renderWorkspaceDetection({
    ...base,
    agent_api_status: "ready",
    agent_api_resolved_url: "http://127.0.0.1:8766",
    capabilities: {workspace: {status: "ready"}, agent_api: {status: "ready", url: "http://127.0.0.1:8766", via: "tunnel"}},
    repository: {status: "ready", is_git: true},
  });
  assert.match(agentAPITunnel, /Agent API · SSH 反向隧道已连通/);

  const agentAPIFailed = renderWorkspaceDetection({
    ...base,
    agent_api_status: "error",
    agent_api_error: "反向连接超时",
    capabilities: {workspace: {status: "ready"}, agent_api: {status: "unavailable", error: "反向连接超时"}},
    repository: {status: "ready", is_git: true},
  });
  assert.match(agentAPIFailed, /反向连接超时/);
});

test("Agent API is automatic and read-only in the normal Workspace UI", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");

  // The normal Workspace dialog shows only the selected result. Mode and URL
  // controls are gone because choosing either by hand is what broke remote
  // workspaces once they left the LAN.
  assert.doesNotMatch(script, /ws-agent-api-mode/);
  assert.doesNotMatch(script, /ws-agent-api-url/);
  assert.doesNotMatch(script, /测试连接/);
  assert.doesNotMatch(script, /Agent API 反向连接/);
  assert.match(script, /workspace-agent-api-status/);
  assert.match(styles, /\.workspace-agent-api-status-block/);

  // Help text follows the SSH-stdio-first order; the retired direct -> tunnel
  // -> WSL sequence must not survive in the Workspace or override copy.
  const copy = await readFile(resolve(root, "src", "i18n.ts"), "utf8");
  assert.match(script, /settings\.apiHelp/);
  assert.match(copy, /SSH 工作区默认通过会话自带的 stdio.*SSH 反向隧道和局域网/);
  assert.doesNotMatch(script, /本机直连 → SSH 反向隧道 → WSL localhost/);
  assert.doesNotMatch(script, /本机直连 → SSH stdio/);

  // The hidden manual override lives in advanced settings and is explicitly a
  // troubleshooting path. It accepts only https/loopback (enforced server-side).
  assert.match(script, /agent-api-override-form/);
  assert.match(script, /settings\.apiOverride/);
  assert.match(script, /api\.updateAgentAPISettings/);
  assert.doesNotMatch(script, /allow_insecure/);
  assert.doesNotMatch(script, /agent-api-security-form/);

  // The manual Workspace refresh can prompt for host trust.
  assert.match(script, /detectWorkspaceWithHostKeyTrust/);
  assert.match(script, /首次连接 SSH Workspace/);
  assert.match(api, /workspaces\/.*\/host-key\/trust/);
  assert.match(script, /agent_api_status === "ready"/);
});

test("advanced settings expose independent Backend idle and turn timeouts", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  for (const marker of ["backend-settings-form", "idle_timeout_minutes", "turn_timeout_hours", "settings.backends"]) {
    assert.match(script, new RegExp(marker));
  }
  assert.match(script, /api\.backendSettings\(\)/);
  assert.match(script, /api\.updateBackendSettings/);
  assert.match(api, /settings\/backend/);
});

test("task list refreshes after round terminal events", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {eventRefreshesTaskList} = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")));
  assert.equal(eventRefreshesTaskList("turn_succeeded"), true);
  assert.equal(eventRefreshesTaskList("round_completed"), true);
  assert.equal(eventRefreshesTaskList("round_failed"), true);
  assert.equal(eventRefreshesTaskList("agent_progress"), false);
});

test("list refresh scheduler coalesces bursts, stays single-flight, and defers off-screen", async () => {
  // (The test body below is async so resolved refresh promises can settle
  // between simulated timer advances.)
  const root = resolve(import.meta.dirname, "..");
  const {createListRefreshScheduler} = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")));

  let now = 0;
  let nextHandle = 1;
  const timers = new Map();
  let allowed = true;
  let inFlight = false;
  let runs = 0;
  let finishRun = () => {};
  const schedule = (callback, delay) => {
    const handle = nextHandle++;
    timers.set(handle, {callback, at: now + delay});
    return handle;
  };
  const advance = ms => {
    now += ms;
    for (let changed = true; changed;) {
      changed = false;
      for (const [handle, timer] of [...timers]) {
        if (timer.at <= now) {
          timers.delete(handle);
          timer.callback();
          changed = true;
          break;
        }
      }
    }
  };
  // Let the refresh promise chain (catch/finally) settle before the next timer.
  const settle = () => new Promise(resolve => setTimeout(resolve, 0));
  const scheduler = createListRefreshScheduler({
    debounceMs: 350,
    maxWaitMs: 1000,
    now: () => now,
    schedule,
    cancel: handle => timers.delete(handle),
    canRefresh: () => allowed,
    isInFlight: () => inFlight,
    refresh: () => {
      runs++;
      inFlight = true;
      return new Promise(resolve => {
        finishRun = () => { inFlight = false; resolve(); };
      });
    },
  });

  // Four events inside the debounce window produce one trailing request.
  scheduler.request();
  advance(80);
  scheduler.request();
  advance(80);
  scheduler.request();
  advance(80);
  scheduler.request();
  assert.equal(runs, 0);
  advance(349);
  assert.equal(runs, 0, "the trailing window must expire before refreshing");
  advance(1);
  assert.equal(runs, 1);

  // Events during the in-flight request stay pending; the next request waits
  // for the first to settle and never overlaps it.
  advance(50);
  scheduler.request();
  scheduler.request();
  advance(400);
  assert.equal(runs, 1, "only one list request may be in flight");
  finishRun();
  await settle();
  advance(350);
  assert.equal(runs, 2);
  finishRun();
  await settle();

  // A hidden page (canRefresh false) keeps the pending event instead of sending.
  allowed = false;
  advance(50);
  scheduler.request();
  advance(1500);
  assert.equal(runs, 2, "a hidden page must not send list requests");
  assert.equal(scheduler.pending(), true);
  allowed = true;
  scheduler.flush();
  assert.equal(runs, 3);
  finishRun();
  assert.equal(scheduler.pending(), false);

  // A continuous burst cannot postpone the first refresh forever: the maximum
  // wait fires it even though each new event would reset the trailing timer.
  let bursts = 0;
  const maxWaitScheduler = createListRefreshScheduler({
    debounceMs: 350,
    maxWaitMs: 1000,
    now: () => now,
    schedule,
    cancel: handle => timers.delete(handle),
    canRefresh: () => true,
    isInFlight: () => false,
    refresh: () => { bursts++; return Promise.resolve(); },
  });
  maxWaitScheduler.request();
  for (let i = 0; i < 9; i++) {
    advance(100);
    maxWaitScheduler.request();
  }
  assert.equal(bursts, 0);
  advance(100);
  maxWaitScheduler.request();
  advance(0);
  assert.equal(bursts, 1, "max wait caps a continuous burst");
});

test("continuous SSE stream is bounded by maxWait instead of the debounce gap", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {createListRefreshScheduler} = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")));
  let now = 0;
  let nextHandle = 1;
  const timers = new Map();
  let runs = 0;
  const schedule = (callback, delay) => {
    const handle = nextHandle++;
    timers.set(handle, {callback, at: now + delay});
    return handle;
  };
  const advance = ms => {
    now += ms;
    for (let changed = true; changed;) {
      changed = false;
      for (const [handle, timer] of [...timers]) {
        if (timer.at <= now) {
          timers.delete(handle);
          timer.callback();
          changed = true;
          break;
        }
      }
    }
  };
  const scheduler = createListRefreshScheduler({
    debounceMs: 350,
    maxWaitMs: 1000,
    now: () => now,
    schedule,
    cancel: handle => timers.delete(handle),
    canRefresh: () => true,
    isInFlight: () => false,
    refresh: () => { runs++; return Promise.resolve(); },
  });

  // 20 events, one every 100ms: the first refresh fires at the 1000ms cap, the
  // next window likewise, so two seconds of steady events produce two requests
  // rather than one every ~350ms.
  for (let i = 0; i < 20; i++) {
    if (i > 0) advance(100);
    scheduler.request();
  }
  assert.equal(runs, 1, "the first max-wait refresh fires at 1000ms");
  advance(100);
  assert.equal(runs, 2, "the steady stream is capped by maxWait, not the debounce gap");
  advance(1000);
  assert.equal(runs, 2, "no extra refresh after the stream stops");
});

test("resource loader dedupes cached and in-flight requests before counting them", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {createResourceLoader} = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")));
  const states = {mcp: {loading: false, loaded: false, error: "", updatedAt: 0}};
  let started = 0;
  const load = createResourceLoader({
    states,
    requests: new Map(),
    onStart: () => { started++; },
  });
  let release = () => {};
  const pendingAction = () => new Promise(resolve => { release = resolve; });
  const first = load("mcp", false, pendingAction);
  const second = load("mcp", false, pendingAction);
  assert.equal(first, second, "concurrent loads share the in-flight request");
  assert.equal(started, 1, "the in-flight dedupe must happen before counting");
  release();
  await first;
  assert.equal(states.mcp.loaded, true);
  await load("mcp", false, pendingAction);
  assert.equal(started, 1, "a loaded resource is not requested again");
  await load("mcp", true, async () => {});
  assert.equal(started, 2, "a forced reload issues one real request");

  // A failed request is not cached as loaded, so a later prefetch may retry it
  // and the counter still reflects each real attempt.
  const failingStates = {data: {loading: false, loaded: false, error: "", updatedAt: 0}};
  let dataStarted = 0;
  const loadData = createResourceLoader({
    states: failingStates,
    requests: new Map(),
    onStart: () => { dataStarted++; },
  });
  await loadData("data", false, async () => { throw new Error("boom"); });
  assert.equal(failingStates.data.loaded, false);
  assert.equal(failingStates.data.error, "boom");
  await loadData("data", false, async () => {});
  assert.equal(dataStarted, 2, "the retry is a real request and is counted");
});

test("startup prefetch is idle-only and never chains secondary views", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  assert.match(script, /function prefetchSecondaryData\(\)/);
  assert.match(script, /function cancelSecondaryPrefetch\(\)/);
  assert.match(script, /requestIdleCallback/);
  assert.match(script, /requestIdle\(run, \{\s*timeout: 2500\s*\}\)/);
  assert.match(script, /secondaryPrefetchTimer = window\.setTimeout\(run, 1200\)/);
  assert.doesNotMatch(script, /ensureViewData\("models"\)\.then\(\(\)=>ensureViewData\("channels"\)\)/);
  assert.doesNotMatch(script, /ensureViewData\("channels"\)\)\.then\(\(\)=>ensureViewData\("knowledge"\)\)/);
  assert.match(script, /ensureViewData\(state\.view\)/);
  assert.match(script, /!state\.auth\?\.authenticated \|\| userInteracted \|\| state\.selectedTask \|\| openingTaskID/);
  assert.match(script, /window\.addEventListener\("pointerdown", noteUserInteraction/);
  assert.match(script, /__ahaPerf/);
  // Every view resource must pass through the deduping loader, otherwise the
  // idle prefetch repeats it even though it is already on screen.
  assert.match(script, /loadResource\("mcp", force/);
  assert.match(script, /loadResource\("data", force/);
  assert.match(script, /"prompts",\s*"mcp",\s*"data"/);
  assert.match(script, /prefetchRequestTracking > 0\) perfMetrics\.prefetchRequests\+\+/);
});

test("opt-in perf panel reports timing metrics with copy and close controls", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  // Only the persistent preference (or `?perf=1`) reaches the panel; a normal
  // visit leaves the sample buffer null and never creates DOM.
  assert.match(script, /if \(perfEnabled\) startPerfPanel\(\)/);
  assert.match(script, /if \(!perfMetrics\.apiSamples \|\| document\.getElementById\("perf-panel"\)\) return/);
  assert.match(script, /panel\.id = "perf-panel"/);
  assert.match(script, /panel\.setAttribute\("role", "status"\)/);
  assert.match(script, /panel\.setAttribute\("aria-live", "off"\)/);
  assert.match(script, /hideButton\.type = "button"/);
  assert.match(script, /hideButton\.textContent = "关闭性能面板"/);
  assert.match(script, /hideButton\.setAttribute\("aria-label", "关闭性能面板"\)/);
  assert.match(script, /copyButton\.type = "button"/);
  assert.match(script, /copyButton\.textContent = "复制"/);
  // Averages come from TotalMs / count, falling back to 0 without samples.
  assert.match(script, /Math\.round\(perfMetrics\.listRefreshTotalMs \/ perfMetrics\.listRefreshRequests\) : 0/);
  assert.match(script, /Math\.round\(perfMetrics\.taskOpenTotalMs \/ perfMetrics\.taskOpenCount\) : 0/);
  // Copy uses the async clipboard and degrades to selecting the values.
  assert.match(script, /navigator\.clipboard/);
  assert.match(script, /console\.warn\(`\[aha-perf\] clipboard unavailable/);
  assert.match(script, /range\.selectNodeContents\(rows\)/);
  assert.match(script, /window\.setInterval\(\(\)=>\{/);
  // 0ms means "not measured yet"; the panel shows a placeholder until a real
  // sample arrives, in both the visible row and the copied text.
  assert.match(script, /perfMetrics\.firstScreenMs > 0 \? `\$\{perfMetrics\.firstScreenMs\}ms` : "—"/);
  assert.match(script, /`首屏: \$\{firstScreen\}`/);
  // Copy reports success/failure briefly, replaces stale timers on repeat clicks,
  // and clears the feedback timer when the panel is hidden.
  assert.match(script, /showCopyFeedback\("已复制"\)/);
  assert.match(script, /showCopyFeedback\("已选中"\)/);
  // A clipboard promise can settle after the user hid the panel; bail out before
  // touching the detached button or arming another timer.
  assert.match(script, /const showCopyFeedback = \(label\)=>\{\s*if \(!panel\.isConnected\) return;/);
  // The degraded path must also bail out before touching the page selection:
  // selecting the detached panel rows would otherwise wipe the user's selection.
  assert.match(script, /const fallbackCopy = \(text\)=>\{\s*if \(!panel\.isConnected\) return;/);
  // When the selection API is unavailable the fallback cannot highlight text,
  // but the button still reports failure instead of doing nothing.
  assert.match(script, /if \(!selection\) \{\s*showCopyFeedback\("复制失败"\);\s*return;\s*\}/);
  assert.match(script, /if \(perfPanelFeedbackTimer !== undefined\) window\.clearTimeout\(perfPanelFeedbackTimer\);\s*copyButton\.textContent = label;/);
  assert.match(script, /perfPanelFeedbackTimer = window\.setTimeout\(\(\)=>\{\s*perfPanelFeedbackTimer = undefined;\s*copyButton\.textContent = "复制";\s*\}, 1200\);/);
  // Closing the panel stops both timers, removes the DOM, and disables the
  // observer/buffer through the shared opt-out function.
  assert.match(script, /hideButton\.addEventListener\("click", \(\)=>disablePerfPanel\(\)\)/);
  assert.match(script, /function disablePerfPanel\(\) \{[\s\S]{0,400}writePerfPanelPreference\(false\);[\s\S]{0,200}setAPIRequestObserver\(null\);[\s\S]{0,200}perfMetrics\.apiSamples = null;[\s\S]{0,400}document\.getElementById\("perf-panel"\)\?\.remove\(\);/);
  // The panel must clear the assistant/banner layer (60) without covering the
  // native top-layer dialogs.
  assert.match(styles, /\.perf-panel \{[^}]*z-index: 70;/);
  assert.doesNotMatch(styles, /\.perf-panel \{[^}]*z-index: 50;/);
  // Desktop keeps the original corner; from the navigation's own breakpoint up
  // the fixed panel must clear the bottom navigation instead of covering it.
  assert.match(styles, /\.perf-panel \{[^}]*bottom: 16px;/);
  // Resolve the media rule that actually wraps a selector, so the panel offset
  // and `.bottom-nav` can be compared without assuming rule order.
  const mediaRuleFor = (selector) => {
    for (const match of styles.matchAll(/@container ui-viewport \(max-width: (\d+)px\) \{/g)) {
      let depth = 1;
      let index = match.index + match[0].length;
      const bodyStart = index;
      while (index < styles.length && depth > 0) {
        if (styles[index] === "{") depth++;
        else if (styles[index] === "}") depth--;
        index++;
      }
      const body = styles.slice(bodyStart, index);
      if (body.includes(selector)) return { width: match[1], body };
    }
    return undefined;
  };
  const perfPanelMedia = mediaRuleFor(".perf-panel {");
  // 641-760px still shows `.bottom-nav`; the panel must follow the same breakpoint.
  assert.equal(perfPanelMedia?.width, "760");
  assert.equal(perfPanelMedia?.width, mediaRuleFor(".bottom-nav {")?.width);
  // Without a bottom navigation (login/loading) the narrow panel keeps the
  // regular 16px corner instead of leaving an empty nav-height gap.
  assert.match(perfPanelMedia.body, /\.perf-panel \{[^}]*bottom: 16px;/);
  const withoutNavScope = perfPanelMedia.body.replace(/body:has\(\.bottom-nav\) \.perf-panel \{[^}]*\}/g, "");
  assert.doesNotMatch(withoutNavScope, /\.perf-panel \{[^}]*bottom: calc/);
  // The shell renders `.bottom-nav`; only then is the panel lifted by its height.
  assert.match(perfPanelMedia.body, /body:has\(\.bottom-nav\) \.perf-panel \{[^}]*bottom: calc\(var\(--mobile-bottom-nav-height\) \+ 8px\);/);
  assert.doesNotMatch(styles, /@container ui-viewport \(max-width: 640px\) \{ \.perf-panel \{[^}]*bottom: 8px;/);
  assert.doesNotMatch(styles, /@container ui-viewport \(max-width: 640px\) \{ \.perf-panel \{[^}]*bottom: calc/);
});

test("API request timings are opt-in, query-free, and bounded in the perf panel", async () => {
  const root = resolve(import.meta.dirname, "..");
  const apiModule = await import(pathToFileURL(resolve(root, "build", "api.js")));
  const originalFetch = globalThis.fetch;
  const samples = [];
  const requested = [];
  globalThis.fetch = async (path, options = {}) => {
    requested.push({path, options});
    return new Response(JSON.stringify({ok: true}), {status: 200, headers: {"content-type": "application/json"}});
  };
  try {
    // Without an observer nothing is collected; this is the normal-page path.
    apiModule.setAPIRequestObserver(null);
    await apiModule.api.request("/api/v1/tasks?setup_token=secret-token");
    assert.equal(samples.length, 0, "timing stays off until main installs the observer");

    apiModule.setAPIRequestObserver(sample => samples.push(sample));
    await apiModule.api.request("/api/v1/tasks?setup_token=secret-token&filename=private.pdf", {method: "POST", body: JSON.stringify({password: "secret"})});
    await apiModule.api.login({username: "owner", password: "secret"});

    assert.equal(samples.length, 2);
    assert.deepEqual(
      {method: samples[0].method, path: samples[0].path, status: samples[0].status, ok: samples[0].ok},
      {method: "POST", path: "/api/v1/tasks", status: 200, ok: true},
    );
    // Auth endpoints keep only the path; the login body never enters a sample.
    assert.equal(samples[1].method, "POST");
    assert.equal(samples[1].path, "/api/v1/auth/login");
    assert.ok(samples.every(sample => sample.durationMs >= 0));
    const serialized = JSON.stringify(samples);
    for (const secret of ["secret-token", "private.pdf", "password", "owner"]) {
      assert.doesNotMatch(serialized, new RegExp(secret));
    }
  } finally {
    apiModule.setAPIRequestObserver(null);
    globalThis.fetch = originalFetch;
  }

  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  // The startup decision (URL shortcut or stored preference) is the only path
  // that constructs the panel and the section without going through the switch.
  assert.match(script, /if \(perfEnabled\) startPerfPanel\(\)/);
  assert.match(script, /slowTitle\.textContent = "慢请求 Top 5"/);
  assert.match(script, /panel\.append\(head, rows, slowSection, copyButton\)/);
  // Only the opt-in path allocates the sample buffer and installs the observer.
  assert.match(script, /apiSamples: perfEnabled \? \[\] : null/);
  assert.match(script, /if \(perfEnabled\) setAPIRequestObserver\(recordAPIRequest\)/);
  // The ring buffer is capped at 200 while total and slowest stay lifetime-wide.
  assert.match(script, /samples\.length > apiSampleLimit/);
  assert.match(script, /samples\.splice\(0, samples\.length - apiSampleLimit\)/);
  assert.match(script, /apiRequestCount\+\+/);
  assert.match(script, /`API 请求: \$\{perfMetrics\.apiRequestCount\} 次`/);
  assert.match(script, /`最慢请求: \$\{slowestText\}`/);
  assert.match(script, /`慢请求 Top 5:/);
  assert.match(styles, /\.perf-slow-requests/);
  assert.match(styles, /\.perf-slow-top/);
});

test("perf panel preference persists across loads and degrades safely", async () => {
  const root = resolve(import.meta.dirname, "..");
  const perf = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")));
  const store = new Map();
  const storage = {
    getItem: key => store.has(key) ? store.get(key) : null,
    setItem: (key, value) => store.set(key, String(value)),
    removeItem: key => store.delete(key),
  };
  // A fresh browser starts off; the ?perf=1 shortcut writes the preference and
  // the next load without the query parameter reads it back as on.
  assert.equal(perf.readPerfPanelPreference(storage), false);
  perf.writePerfPanelPreference(true, storage);
  assert.equal(store.get(perf.PERF_PANEL_STORAGE_KEY), "1");
  assert.equal(perf.readPerfPanelPreference(storage), true);
  // Closing is a real opt-out: the key is removed, not just the DOM.
  perf.writePerfPanelPreference(false, storage);
  assert.equal(store.has(perf.PERF_PANEL_STORAGE_KEY), false);
  assert.equal(perf.readPerfPanelPreference(storage), false);
  // Privacy modes can throw on every storage operation; reads mean "off" and
  // writes must not break boot or the in-page toggle.
  const broken = {
    getItem() { throw new Error("storage denied"); },
    setItem() { throw new Error("storage denied"); },
    removeItem() { throw new Error("storage denied"); },
  };
  assert.equal(perf.readPerfPanelPreference(broken), false);
  assert.doesNotThrow(() => perf.writePerfPanelPreference(true, broken));
  assert.equal(perf.readPerfPanelPreference(null), false);
  assert.doesNotThrow(() => perf.writePerfPanelPreference(true, null));
});

test("perf panel starts, closes, and toggles through advanced settings", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  // `?perf=1` writes the preference before the URL cleanup; startup then treats
  // either the shortcut or the stored preference as enabled.
  assert.match(script, /if \(perfRequestedByURL\) writePerfPanelPreference\(true\)/);
  assert.match(script, /const perfEnabled = perfRequestedByURL \|\| readPerfPanelPreference\(\)/);
  // Closing writes the preference off, drops the observer and sample buffer,
  // stops the timers, and removes the panel DOM.
  assert.match(script, /function disablePerfPanel\(\) \{[\s\S]{0,500}writePerfPanelPreference\(false\);[\s\S]{0,200}setAPIRequestObserver\(null\);[\s\S]{0,200}perfMetrics\.apiSamples = null;[\s\S]{0,300}window\.clearInterval\(perfPanelTimer\);[\s\S]{0,300}document\.getElementById\("perf-panel"\)\?\.remove\(\);/);
  assert.match(script, /hideButton\.addEventListener\("click", \(\)=>disablePerfPanel\(\)\)/);
  // The local debugging switch applies immediately by reusing the
  // same enable path instead of reloading and losing the page under diagnosis.
  assert.match(script, /if \(state\.view === "advanced"\) \{\s*bindLanguageSetting\(\);\s*bindPerfPanelSetting\(\)/);
  assert.match(script, /id="perf-panel-setting" name="perf_panel" type="checkbox"/);
  assert.match(script, /<strong>显示性能面板<\/strong><small>开启后显示 API\/首屏耗时面板；关闭后立即隐藏。<\/small>/);
  assert.match(script, /function enablePerfPanel\(\) \{[\s\S]{0,400}writePerfPanelPreference\(true\);[\s\S]{0,200}setAPIRequestObserver\(recordAPIRequest\);[\s\S]{0,200}startPerfPanel\(\);/);
  assert.match(script, /if \(toggle\.checked\) enablePerfPanel\(\);\s*else disablePerfPanel\(\);/);
  assert.match(script, /<span id="perf-panel-status">/);
  // When storage is unavailable but `?perf=1` still rendered the panel, the
  // switch reflects the visible panel instead of the missing preference.
  assert.match(script, /function isPerfPanelOn\(\) \{\s*return Boolean\(document\.getElementById\("perf-panel"\)\) \|\| readPerfPanelPreference\(\);/);
  assert.match(script, /const perfPanelOn = isPerfPanelOn\(\)/);
  // A normal visit still allocates no samples, installs no observer, and builds
  // no panel; only an enabled startup or the switch reaches these paths.
  assert.match(script, /apiSamples: perfEnabled \? \[\] : null/);
  assert.match(script, /if \(perfEnabled\) setAPIRequestObserver\(recordAPIRequest\)/);
  assert.match(script, /if \(perfEnabled\) startPerfPanel\(\)/);
});

test("perf panel English copy matches split text nodes after trimming", async () => {
  const root = resolve(import.meta.dirname, "..");
  const i18n = await import(pathToFileURL(resolve(root, "build", "i18n.js")));
  const previous = {
    document: globalThis.document,
    NodeFilter: globalThis.NodeFilter,
    Element: globalThis.Element,
    DocumentFragment: globalThis.DocumentFragment,
  };
  // The settings help is rendered as two text nodes split by <code>?perf=1</code>.
  // translateTextNode trims each node before lookup, so the legacy keys must not
  // carry the surrounding whitespace. Walk the real translateUI path with a
  // minimal text-only tree and confirm both nodes become English.
  const first = {nodeValue: "偏好只保存在当前浏览器；带 ", parentElement: {closest: () => null}};
  const second = {nodeValue: " 打开页面也会自动开启，不会同步到服务端。", parentElement: {closest: () => null}};
  const nodes = [first, second];
  let cursor = -1;
  globalThis.NodeFilter = {SHOW_TEXT: 4};
  globalThis.Element = class Element {};
  globalThis.DocumentFragment = class DocumentFragment {};
  globalThis.document = {
    documentElement: {lang: "", dataset: {}},
    body: null,
    createTreeWalker: () => ({
      get currentNode() { return nodes[cursor]; },
      nextNode() { cursor++; return cursor < nodes.length; },
    }),
  };
  try {
    i18n.applyLocale("en-US");
    i18n.translateUI({});
    // Whitespace around each trimmed node is preserved, so the sentence still
    // reads correctly around the inline code element.
    assert.equal(first.nodeValue, "The preference stays in this browser only; opening the page with ");
    assert.equal(second.nodeValue, " also turns it on. It is never synced to the server.");
    assert.doesNotMatch(`${first.nodeValue}?perf=1${second.nodeValue}`, /\p{Script=Han}/u);
    // tr() uses the same trimmed lookup, which pins the key format directly.
    assert.equal(i18n.tr("偏好只保存在当前浏览器；带 "), "The preference stays in this browser only; opening the page with");
    assert.equal(i18n.tr(" 打开页面也会自动开启，不会同步到服务端。"), "also turns it on. It is never synced to the server.");
  } finally {
    i18n.applyLocale("zh-CN");
    globalThis.document = previous.document;
    globalThis.NodeFilter = previous.NodeFilter;
    globalThis.Element = previous.Element;
    globalThis.DocumentFragment = previous.DocumentFragment;
  }
});

test("mail phase two keeps navigation stable, one mail entry, and table tools", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const taskTools = await readFile(resolve(root, "build", "task_tools.js"), "utf8");
  const mailCards = await readFile(resolve(root, "build", "mail_cards.js"), "utf8");
  const mailResources = await readFile(resolve(root, "build", "mail_resources.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");

  // perf=1 turns the persistent preference on at boot, then only the perf
  // parameter is removed while the hash and other parameters stay; the stored
  // preference keeps the panel open on later loads.
  assert.match(script, /const initialSearchParams = new URLSearchParams\(window\.location\.search\)/);
  assert.match(script, /if \(perfRequestedByURL\) writePerfPanelPreference\(true\)/);
  assert.match(script, /const perfEnabled = perfRequestedByURL \|\| readPerfPanelPreference\(\)/);
  assert.match(script, /if \(initialSearchParams\.has\("perf"\)\) \{[\s\S]{0,160}url\.searchParams\.delete\("perf"\)[\s\S]{0,160}window\.history\.replaceState/);
  assert.match(script, /`\$\{url\.pathname\}\$\{url\.search\}\$\{url\.hash\}`/);
  assert.match(script, /if \(perfEnabled\) startPerfPanel\(\)/);
  // Resource tabs are display-only and are not part of navigation restore.
  assert.doesNotMatch(script, /history\.replaceState\(null, "", `#resources\?tab=\$\{tab\}`\)/);
  assert.doesNotMatch(script, /resourcesTab: state\.resourcesTab/);
  assert.doesNotMatch(script, /mailSubTab: state\.mailSubTab/);
  assert.doesNotMatch(script, /saved\.resourcesTab/);
  assert.doesNotMatch(script, /saved\.mailSubTab/);
  // Legacy #hardware redirect and the #resources?tab=mail deep-link read remain.
  assert.match(script, /if \(name === "hardware"\) \{[\s\S]{0,120}replaceState\(null, "", "#resources\?tab=hardware"\)/);
  assert.match(script, /params\.get\("tab"\) === "browser" \? "browser" : "hardware"/);
  // The header mail icon and the timeline action binding are gone.
  assert.doesNotMatch(script, /taskSendMailButton/);
  assert.doesNotMatch(script, /id="task-send-mail"/);
  assert.doesNotMatch(script, /bindMailCardActions\(list/);
  // The mail tool is the single entry and owns the pending badge.
  assert.match(taskTools, /tool\.id === "channel" \|\| tool\.id === "mail"[\s\S]*?Number\(tool\.id === "channel" \? options\.pendingPermissions : options\.pendingMail\)/);
  assert.match(script, /pendingMail: taskMailPendingCount\(\)/);
  assert.match(script, /function syncTaskMailIndicator\(\)/);
  assert.match(script, /syncTaskMailIndicator\(\);/);
  // The timeline no longer renders mail cards at all; mail lives only in the
  // task mail tool panel.
  assert.doesNotMatch(mailCards, /mailConversationCardHtml|mail-message-card/);
  assert.doesNotMatch(script, /mailConversationCardHtml|mail-message-card/);
  // Template editor can insert a fixed table skeleton.
  assert.match(mailResources, /data-mail-insert-table/);
  assert.match(mailResources, /export function mailTemplateTableSkeleton/);
  // Compose shell and compact attachment picker follow the requested layout.
  assert.match(styles, /\.task-mail-compose-dialog > form \{ display: grid; grid-template-rows: auto minmax\(0,1fr\) auto;/);
  assert.match(styles, /\.mail-attachment-option \{ display: grid; grid-template-columns: 18px minmax\(0,1fr\) auto;[^}]*min-height: 30px;/);
  assert.match(styles, /\.mail-attachment-list-scroll \{[^}]*max-height: 180px;[^}]*overflow-y: auto;/);
  assert.match(styles, /\.mail-compose-picker\[hidden\], \.mail-compose-picker \[data-mail-picker-pane\]\[hidden\] \{ display: none; \}/, "author display rules must not override hidden panes");
  assert.match(styles, /\.task-mail-compose-dialog \.dialog-actions \{[^}]*position: sticky;[^}]*bottom: 0;/);
});

test("SSE list refresh runs behind a task detail but only patches the band", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  assert.match(script, /debounceMs: 350/);
  assert.match(script, /maxWaitMs: 1000/);
  // A detail no longer pauses the data refresh: the band reads state.tasks.
  assert.match(script, /canRefresh: \(\)=>Boolean\(state\.auth\?\.authenticated\) && !document\.hidden && !openingTaskID/);
  assert.match(script, /isInFlight: \(\)=>listRefreshInFlight/);
  assert.match(script, /function refreshListData\(\)/);
  assert.match(script, /listRefreshScheduler\.request\(\)/);
  assert.match(script, /addEventListener\("visibilitychange"/);
  // With a detail open the list stays parked and only the band is replaced.
  assert.match(script, /if \(state\.selectedTask \|\| openingTaskID\) \{[\s\S]{0,500}patchTaskBand\(\)/);
  assert.match(script, /else if \(listPageVisible\)/);
  // The per-Task runtime refresh feeds the same band copy.
  assert.match(script, /syncTaskListTask\(detail\.task\)/);
  assert.match(script, /listRefreshRequests\+\+/);
  assert.match(script, /taskOpenLastMs/);
});

test("task list and conversation patches rebind fresh nodes exactly once", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const helpers = await readFile(resolve(root, "build", "ui_helpers.js"), "utf8");
  // In-place list updates replace changed rows, filter chrome and the load-more
  // tail. Each fresh node must be bound again or its action is dead, while the
  // guard keeps untouched rows from accumulating duplicate handlers.
  assert.match(script, /const boundTaskListControls = new WeakSet\(\)/);
  assert.match(script, /function bindTaskListControls[\s\S]{0,400}boundTaskListControls\.has\(element\)[\s\S]{0,120}boundTaskListControls\.add\(element\)/);
  assert.match(script, /patchTaskRows\(list, nextList\);[\s\S]{0,200}patchTaskListTail\(list, nextList\);[\s\S]{0,300}bindTaskListControls\(section\);[\s\S]{0,80}return true/);
  assert.match(script, /\[data-load-more\]:not\(\[data-load-more="tasks"\]\)/);
  // bindCommon runs on every render; a page chunk's binder must not fire until
  // that page is actually entered, or first paint would fetch every route.
  assert.match(script, /if \(state\.view === "models"\) bindCodexAccounts\(\{/);
  assert.match(script, /if \(state\.view === "proxy"\) bindProxySettings\(\{/);
  assert.match(script, /if \(state\.view === "sync"\) bindSyncSettings\(\{/);
  assert.match(script, /if \(state\.view === "channels"\) bindChannels\(\{/);
  // Live conversation patches repeat on every token update; message controls
  // and the older-page button must stay single-bound too.
  assert.match(helpers, /const boundMessageBubbleControls = new WeakSet\(\)/);
  assert.match(helpers, /function bindMessageBubbleControls[\s\S]{0,500}boundMessageBubbleControls\.has\(element\)/);
  assert.match(script, /const boundConversationLoadOlder = new WeakSet\(\)/);
  assert.match(script, /function bindConversationLiveControls[\s\S]{0,400}boundConversationLoadOlder\.has\(loadOlder\)[\s\S]{0,160}addEventListener\("click"/);
});

test("read-only task history opens on the latest page and lazily loads older rows", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  // Read-only history uses the same selected categories as the filter control;
  // it must not silently add update or drop tool behind the user's back.
  assert.match(script, /const categories = selectedConversationCategories\(\);/);
  assert.doesNotMatch(script, /summary\?\.read_only\s*\?\s*\[/);
  assert.doesNotMatch(script, /if \(summary\?\.read_only\) state\.taskCategories/);
  assert.match(script, /agentConversation\(taskID,\s*"main",\s*\{\s*limit:\s*initialConversationPageSize,\s*categories\s*\}/);
  assert.match(script, /requestConversationBottom\(\)/);
  assert.match(script, /detail\.task\.read_only\s*\|\|\s*detail\.task\.status\s*===\s*"draft"\)\s*closeEvents\(\)/);
  assert.match(script, /currentTop\s*<\s*previousTop\s*&&\s*currentTop\s*<=\s*80/);
  assert.match(script, /loadingOlderConversation/);
});

test("sidebar shows service version and live uptime", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  assert.match(script, /class="system-meta"/);
  assert.match(script, /id="system-uptime"/);
  assert.match(script, /state\.system\.web_version \|\| state\.system\.version \|\| "dev"/);
  assert.match(script, /setInterval\(updateSystemUptime,\s*30_000\)/);
  assert.match(styles, /\.system-meta/);
  assert.match(script, /sidebar-resizer/);
  assert.match(script, /sidebar-memo-item/);
  assert.match(script, /data-sidebar-memo-done/);
  assert.match(script, /data-sidebar-memo-text/);
  assert.match(script, /data-sidebar-memo-edit/);
  assert.match(script, /input\.scrollHeight/);
  assert.match(script, /input\.style\.height = "22px";\s*if \(!input\.value\) return;/);
  assert.match(script, /classList\.toggle\("sidebar-memo-empty",\s*!item\.text\)/);
  assert.match(script, /new ResizeObserver/);
  assert.match(script, /fitSidebarMemoTextareas/);
  assert.match(script, /enterSidebarMemoEdit/);
  assert.match(script, /add-sidebar-memo-item/);
  assert.match(script, /localStorage\.setItem\(sidebarMemoKey/);
  assert.match(script, /localStorage\.setItem\(sidebarLayoutKey/);
  assert.match(script, /sidebarMemoColor/);
  assert.match(script, /data-sidebar-memo-color/);
  assert.match(script, /resizeSidebar/);
  assert.match(styles, /\.sidebar-resizer/);
  assert.match(styles, /\.sidebar-memo/);
  assert.match(styles, /\.sidebar-memo-swatch/);
  assert.match(styles, /\.sidebar-memo-item > textarea/);
  assert.match(styles, /\.sidebar-memo-item\.sidebar-memo-empty \.sidebar-memo-preview-text/);
  assert.match(styles, /-webkit-line-clamp: 2/);
  assert.match(styles, /max-height: 240px/);
  assert.match(styles, /\.sidebar-memo-item\.editing \{ border-color: var\(--blue\); \}/);
  assert.doesNotMatch(script, /class="sidebar-memo-item[^"]*\bempty\b/);
  assert.match(styles, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.sidebar-resizer \{ display: none; \}/);
});

test("task detail can bind one primary private or group channel", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const panel = await readFile(resolve(root, "build", "task_channel_panel.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  const conversation = await readFile(resolve(root, "build", "conversation_ui.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  for (const marker of ["task-channel-route-form", "data-task-channel-unbind", "data-task-channel-select", "task-channel-contacts-form", "群聊成员", "勾选加入联调 · Agent 只会看到这里的人", "同步群成员", "保存联调人", "task-channel-member-role", "refresh-task-channel-members"]) {
    assert.match(panel, new RegExp(marker));
  }
  assert.match(panel, /同时 @ 当前渠道机器人和目标机器人/);
  assert.match(script, /import\("\.\/task_channel_panel\.js\?v=[0-9a-f]+"\)/);
  assert.doesNotMatch(script, /task-channel-route-dialog/);
  assert.doesNotMatch(script, /可 @ 联调人/);
  assert.doesNotMatch(panel, /可 @ 联调人/);
  assert.match(script, /renderTaskToolPanel\([\s\S]*?taskChannelPanelHTML\(\)/);
  assert.match(api, /\/tasks\/\$\{encodeURIComponent\(id\)\}\/channel-routes/);
  assert.match(api, /channel-members:refresh/);
  assert.match(api, /channel-contacts/);
  assert.match(conversation, /actor\.display_name/);
  assert.match(conversation, /chat_display_name/);
  assert.match(styles, /\.task-channel-people/);
  assert.match(styles, /\.task-channel-member-role/);
  assert.doesNotMatch(styles, /\.task-channel-switcher \{[^}]*position: sticky/);
});

test("task channel entry keeps a stable tool slot and exposes connected state", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const styles = await readFile(resolve(root, "src", "styles.css"), "utf8");
  assert.match(script, /taskChannelDestination: ChannelDestination \| null \| undefined/);
  assert.match(script, /loadTaskChannelDestination\(taskID, version\)/);
  assert.match(script, /主渠道已连接/);
  assert.match(script, /renderTaskToolButtons\(state\.taskTool, \{includeChannel: channelVisible, channelConnected: Boolean\(state\.taskChannelDestination\)/);
  assert.match(styles, /\.task-tool-actions \.task-tool-button\.connected/);
});

test("task channel saves preserve drafts and stale loads cannot overwrite current state", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  assert.match(main, /let taskChannelLoadVersion = 0/);
  assert.match(main, /const loadVersion = \+\+taskChannelLoadVersion/);
  const panel = await readFile(resolve(root, "src", "task_channel_panel.ts"), "utf8");
  assert.match(main, /loadVersion !== taskChannelLoadVersion/);
  assert.match(panel, /form\.querySelector<HTMLElement>\("\[data-form-error\]"\)\?\.remove\(\)/);
  assert.match(panel, /feedback\.dataset\.formError = "true"/);
  assert.match(panel, /form\.querySelector\("footer"\)\?\.before\(feedback\)/);
  // A save names the group and binding the form was drawn for, never the current selection.
  assert.match(panel, /data-conversation-id="\$\{escapeHTML\(route\.conversation_id\)\}"/);
  assert.match(panel, /api\.updateTaskChannelContacts\(taskID, contacts, conversationID, routeID\)/);
  // Switching Tasks forgets the selected group.
  assert.match(main, /state\.taskChannelSelected = "";/);
});

test("built web contains responsive application", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  const runtimePicker = await readFile(resolve(root, "build", "runtime_picker.js"), "utf8");
  const agents = await readFile(resolve(root, "build", "task_agents.js"), "utf8");
  const taskComposer = await readFile(resolve(root, "build", "task_composer.js"), "utf8");
  const taskTools = await readFile(resolve(root, "build", "task_tools.js"), "utf8");
  const hardwarePanel = await readFile(resolve(root, "build", "hardware_panel.js"), "utf8");
  const terminalAssets = await readFile(resolve(root, "build", "terminal_assets.js"), "utf8");
  const hardwareResources = await readFile(resolve(root, "build", "hardware_resources.js"), "utf8");
  const resources = await readFile(resolve(root, "build", "resources.js"), "utf8");
  const mailResources = await readFile(resolve(root, "build", "mail_resources.js"), "utf8");
  const mailTask = await readFile(resolve(root, "build", "mail_task.js"), "utf8");
  const mailCards = await readFile(resolve(root, "build", "mail_cards.js"), "utf8");
  const hardwareTerminal = await readFile(resolve(root, "build", "hardware_terminal.js"), "utf8");
  const conversation = await readFile(resolve(root, "build", "conversation_ui.js"), "utf8");
  const helpers = await readFile(resolve(root, "build", "ui_helpers.js"), "utf8");
  const promptAdmin = await readFile(resolve(root, "build", "prompt_admin.js"), "utf8");
  const proxySettings = await readFile(resolve(root, "build", "proxy_settings.js"), "utf8");
  const syncSettings = await readFile(resolve(root, "build", "sync_settings.js"), "utf8");
  const channels = await readFile(resolve(root, "build", "channels.js"), "utf8");
  // The scope picker must read the index endpoint, not the entries page: a page
  // is recency-ordered, so filtering it silently drops every project whose
  // knowledge has not changed recently, and those projects then cannot be granted.
  assert.match(api, /knowledgeIndexes\(\)/);
  assert.match(api, /\/api\/v1\/knowledge\/indexes/);
  assert.ok(!/options\.context\.knowledge\b/.test(channels), "scope UI must not read the entries page");
  const codexAccounts = await readFile(resolve(root, "build", "codex_accounts.js"), "utf8");
  const knowledgeWorkspace = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  const css = await readFile(resolve(root, "build", "styles.css"), "utf8");
  const index = await readFile(resolve(root, "dist", "index.html"), "utf8");
  const i18n = await readFile(resolve(root, "build", "i18n.js"), "utf8");
  assert.match(script, /api\.authStatus/);
  assert.match(promptAdmin, /内置只读模板/);
  assert.doesNotMatch(promptAdmin, /协议由代码管理/);
  assert.match(promptAdmin, /data-ui-key="prompt-template-content:\$\{escapeHTML\(selected\.id\)\}"/);
  assert.match(promptAdmin, /data-prompt-edit/);
  assert.match(promptAdmin, /editContent/);
  assert.match(css, /\.settings-content \.prompt-page \{ height: 100%;/);
  assert.match(css, /\.prompt-page \{[^}]*min-height: 0;[^}]*overflow: hidden;/);
  assert.match(css, /\.prompt-template-list \{[^}]*overflow-y: auto;/);
  assert.match(css, /\.prompt-editor textarea \{[^}]*height: 100%;[^}]*overflow: auto;/);
  assert.match(api, /auth\/recover/);
  assert.match(api, /auth\/password/);
  assert.match(script, /id="forgot-password"/);
  assert.match(script, /id="password-recovery-form"/);
  assert.match(i18n, /不是程序安装目录/);
  assert.match(i18n, /修改或恢复该文件后需重启 AHA2/);
  assert.match(script, /escapeHTML\(recoveryFile\(directory\)\)/);
  assert.match(i18n, /请使用实际数据目录中的 setup-token/);
  assert.match(script, /id="owner-avatar"/);
  assert.match(script, /id="advanced-settings"[^>]*data-view="advanced"[^>]*aria-label="\$\{escapeHTML\(settingsButtonTitle\(\)\)\}"/);
  assert.doesNotMatch(script, /ownerAvatarClicks\s*>=\s*5/);
  assert.match(script, /id="change-password-form"/);
  assert.match(script, /id="origin-validation-form"/);
  assert.match(script, /api\.updateSecuritySettings/);
  assert.match(script, /--allow-cross-origin/);
  assert.match(script, /state\.view = "advanced"/);
  assert.match(css, /\.account-security-panel/);
  assert.match(css, /\.security-warning\.active/);
  assert.match(script, /EventSource/);
  assert.match(script, /api\.agentConversation/);
  assert.match(script, /api\.agentMessage/);
  assert.match(script, /name="ssh_auth"/);
  assert.match(script, /name="ssh_password"/);
  assert.match(script, /name="clear_ssh_password"/);
  assert.match(script, /workspace-clear-secret/);
  assert.match(css, /\.hardware-clear-secret, \.workspace-clear-secret/);
  assert.match(script, /ssh_password_configured/);
  assert.match(script, /clear_ssh_password:\s*payload\.clear_ssh_password === "on"/);
  assert.match(script, /delete body\.clear_ssh_password/);
  assert.match(script, /data-conversation-category/);
  assert.match(agents, /agent-turn-card/);
  assert.match(agents, /AHA 系统路由/);
  assert.doesNotMatch(agents, /virtual-agent-batch/);
  assert.match(css, /\.aha-orchestration-card/);
  assert.match(script, /renderPromptAdmin/);
  assert.match(script, /renderKnowledgeWorkspace/);
  assert.match(script, /name="knowledge_policy"/);
  assert.match(agents, /name="knowledge_policy"/);
  assert.match(knowledgeWorkspace, /import \{ icon \} from "\.\/icons\.js\?v=[a-f0-9]{12}"/);
  assert.match(knowledgeWorkspace, /Workspace Bindings/);
  assert.match(knowledgeWorkspace, /Product Lines/);
  assert.match(knowledgeWorkspace, /SKILL\.md/);
  assert.match(knowledgeWorkspace, /skill-package-files/);
  assert.match(api, /knowledge\/proposals\/\$\{encodeURIComponent\(id\)\}\/approve/);
  assert.match(api, /knowledge\/proposals\/\$\{encodeURIComponent\(id\)\}\/reject/);
  assert.match(script, /knowledgeProposals/);
  assert.match(knowledgeWorkspace, /data-knowledge-proposal-approve/);
  assert.match(knowledgeWorkspace, /data-knowledge-proposal-reject/);
  assert.match(knowledgeWorkspace, /knowledge\.links/);
  assert.match(knowledgeWorkspace, /knowledgeHomeBody/);
  assert.match(knowledgeWorkspace, /knowledgeIndexSummary/);
  assert.match(knowledgeWorkspace, /knowledge-feedback-active/);
  assert.match(knowledgeWorkspace, /feedback_state === "stale"/);
  assert.match(knowledgeWorkspace, /data-knowledge-mode="review"/);
  assert.match(knowledgeWorkspace, /data-knowledge-mode="skills"/);
  assert.match(knowledgeWorkspace, /data-knowledge-section/);
  assert.match(knowledgeWorkspace, /data-knowledge-project-settings/);
  assert.doesNotMatch(knowledgeWorkspace, /knowledge\.librariesEntry/);
  assert.match(knowledgeWorkspace, /data-knowledge-unsaved/);
  assert.doesNotMatch(knowledgeWorkspace, /data-knowledge-toggle/);
  assert.match(knowledgeWorkspace, /data-knowledge-open/);
  assert.match(knowledgeWorkspace, /project-navigation/);
  assert.match(css, /\.knowledge-section-head/);
  assert.match(css, /\.knowledge-read-layout[^\n]*grid-template-columns: minmax\(210px,280px\)/);
  assert.match(css, /\.knowledge-read-layout\.directory-open \.knowledge-reader \{ display: none; \}/);
  assert.match(css, /\.knowledge-read-layout\.reader-open \.knowledge-directory \{ display: none; \}/);
  assert.match(css, /\.skill-package-files > span \{ display: grid;/);
  assert.match(css, /\.skill-package-files code \{[^}]*overflow-wrap: anywhere;/);
  assert.match(css, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.skill-grid \{ grid-template-columns: 1fr; \}/);
  assert.doesNotMatch(knowledgeWorkspace, /Source Path/);
  assert.doesNotMatch(knowledgeWorkspace, /knowledge graph/i);
  assert.match(script, /agent-config-form/);
  assert.match(script, /stream_idle_timeout_ms/);
  assert.match(script, /stream_max_retries/);
  assert.match(runtimePicker, /SSE 无数据超时（秒）/);
  assert.match(runtimePicker, /流中断重试次数/);
  assert.match(runtimePicker, /codex-stream-settings/);
  assert.match(agents, /SSE 超时/);
  assert.match(agents, /流重试/);
  assert.match(taskComposer, /id="composer-agent"/);
  assert.match(taskComposer, /加载中/);
  assert.match(taskTools, /data-task-tool/);
  assert.doesNotMatch(taskTools, /id="close-task-tool"/);
  assert.doesNotMatch(taskTools, /id="toggle-task-tool-mode"/);
  assert.doesNotMatch(taskTools, /task-tool-panel-head/);
  assert.match(taskTools, /task-tool-panel/);
  assert.match(taskTools, /id="pin-task-tool"/);
  assert.match(taskTools, /task-tool-inline-pin/);
  assert.match(taskTools, /aria-pressed="\$\{pinned\}"/);
  assert.match(taskTools, /id="task-tool-resizer"/);
  assert.match(script, /localStorage\.setItem\(taskToolLayoutKey/);
  assert.match(script, /pinnedTool:\s*state\.taskToolPinned/);
  assert.match(script, /state\.taskTool = state\.taskToolPinned/);
  assert.match(script, /state\.taskToolPinned === state\.taskTool/);
  assert.doesNotMatch(script, /toggle-task-tool-mode|task-tool-fullscreen/);
  assert.match(script, /resizer\.addEventListener\("dblclick"/);
  assert.match(css, /\.task-grid\.task-tool-open\.task-tool-split \{[^}]*grid-template-columns:/);
  assert.match(css, /\.task-grid \{[^}]*grid-template-rows:\s*minmax\(0,1fr\)/);
  assert.match(css, /\.conversation \{[^}]*height:\s*100%;[^}]*overflow:\s*hidden/);
  assert.match(css, /\.task-tool-panel \{[^}]*min-height:\s*0;[^}]*overflow:\s*hidden/);
  assert.match(css, /#task-tool-panel-body \{[^}]*height:\s*100%;[^}]*min-height:\s*0;[^}]*overflow:\s*auto/);
  assert.match(css, /@container ui-viewport \(max-width: 900px\)[\s\S]*?\.task-grid\.task-tool-open \.task-tool-panel,\s*\.task-grid\.task-tool-open\.task-tool-split \.task-tool-panel \{[^}]*position: absolute;[^}]*inset: 0;[^}]*width: 100%;[^}]*border-left: 0;[^}]*box-shadow: none;/);
  assert.match(css, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.task-grid\.task-tool-open \.task-tool-panel,\s*\.task-grid\.task-tool-open\.task-tool-split \.task-tool-panel \{[^}]*position: absolute;[^}]*inset: 0;[^}]*width: 100%;[^}]*border-left: 0;[^}]*box-shadow: none;/);
  assert.doesNotMatch(css, /\.task-tool-panel\s*\{[^}]*calc\(100% - 24px\)/);
  assert.match(script, /addEventListener\("paste",/);
  assert.match(script, /clipboardImageFiles\(event\)/);
  assert.match(script, /item\.type\.startsWith\("image\/"\)/);
  assert.match(script, /pasted-image-\$\{Date\.now\(\)\}/);
  assert.match(taskTools, /renderHardwarePanel/);
  assert.doesNotMatch(hardwarePanel, /hardware-config-form/);
  assert.match(hardwarePanel, /connectHardware/);
  assert.match(hardwarePanel, /sendHardware/);
  assert.doesNotMatch(hardwarePanel, /hardware-save-top/);
  assert.doesNotMatch(hardwarePanel, /hardware-group-row|hardware-group-select|hardware-config-collapse|hardware-manage-resources/);
  assert.doesNotMatch(css, /\.hardware-group-row|#hardware-config-collapse/);
  assert.match(hardwarePanel, /hardware-config-toggle/);
  assert.match(hardwarePanel, /configCollapsed/);
  assert.match(hardwarePanel, /renderHardwareGroupSwitcher/);
  assert.match(hardwarePanel, /hardware-title-group-trigger/);
  assert.match(hardwarePanel, /hardware-title-group-menu/);
  assert.match(hardwarePanel, /syncTitleGroupSwitcher/);
  assert.match(script, /hardware:\s*detail\.hardware/);
  assert.match(script, /hardwareResources:\s*\[\]/);
  assert.match(script, /refreshHardwarePanel\(detail, setMessage/);
  assert.match(css, /\.hardware-title-group-switcher/);
  assert.match(css, /\.hardware-title-group-menu/);
  assert.match(css, /\.hardware-resource-dialog \[hidden\] \{ display: none !important; \}/);
  assert.match(css, /\.task-tool-pin\.active/);
  assert.match(css, /\.hardware-tool\.config-collapsed \{[^}]*grid-template-columns:\s*minmax\(0,1fr\)/);
  assert.doesNotMatch(css, /\.hardware-tool\.config-collapsed \{[^}]*42px/);
  assert.match(hardwarePanel, /data-hardware-resource-toggle/);
  assert.match(hardwarePanel, /data-hardware-resource-select/);
  assert.match(hardwarePanel, /hardware-toggle/);
  assert.match(hardwarePanel, /updateTaskHardwareBindings/);
  assert.match(hardwarePanel, /data-view-link href="#resources\?tab=hardware"/);
  assert.doesNotMatch(hardwarePanel, /data-view="hardware"/);
  assert.doesNotMatch(hardwarePanel, /hardware-config-form/);
  assert.doesNotMatch(hardwarePanel, /aha2:hardware-draft:/);
  assert.doesNotMatch(hardwarePanel, /data-hardware-resource-access/);
  assert.doesNotMatch(hardwarePanel, /hardware-save-bindings/);
  assert.doesNotMatch(hardwarePanel, /data-hardware-transport=/);
  assert.match(hardwareResources, /renderHardwareResources/);
  assert.match(hardwareResources, /createHardwareResource/);
  assert.match(hardwareResources, /updateHardwareResource/);
  assert.match(hardwareResources, /deleteHardwareResource/);
  assert.match(hardwareResources, /data-hardware-adb-pair/);
  assert.match(hardwareResources, /name="pairing_port"/);
  assert.match(hardwareResources, /adb_paired_at/);
  assert.match(hardwareResources, /pairHardwareADB/);
  assert.match(hardwareResources, /串口设备属于当前运行设备/);
  assert.doesNotMatch(hardwareResources, /\["both", "串口 \+ 网络"\]/);
  assert.match(hardwarePanel, /lastError/);
  assert.match(hardwarePanel, /stream\.lastError \|\| stream\.status\?\.error/);
  assert.match(hardwarePanel, /item\.direction === "rx"/);
  assert.doesNotMatch(hardwarePanel, /hardware-output|hardware-output-fallback|formatEvent/);
  assert.match(hardwarePanel, /sendEncoding:\s*"text"/);
  assert.match(hardwareTerminal, /addEventListener\("touchstart", focusTerminal/);
  assert.match(hardwareTerminal, /textarea\.inputMode = "text"/);
  assert.match(hardwareTerminal, /hardware-mobile-terminal-input/);
  assert.match(hardwareTerminal, /hardware-mobile-terminal-view/);
  assert.match(hardwareTerminal, /terminal\.buffer\.active/);
  assert.match(hardwareTerminal, /onFallbackSend/);
  assert.match(hardwareTerminal, /writeFallback/);
  assert.match(hardwarePanel, /bytesToBase64/);
  assert.match(hardwarePanel, /"base64"/);
  assert.match(hardwareTerminal, /replace\(\/\\r\\n\|\\r\|\\n\/g, "\\r"\)/);
  assert.match(css, /\.hardware-xterm \.xterm-rows > div/);
  assert.match(css, /\.hardware-xterm\.mobile-terminal-compat \.xterm/);
  assert.match(api, /hardware\/serial-ports/);
  assert.match(api, /hardware-resources/);
  assert.match(api, /hardware-bindings/);
  assert.match(api, /pairHardwareADB/);
  assert.match(hardwareTerminal, /new WebSocket/);
  assert.match(hardwareTerminal, /window\.Terminal/);
  assert.match(hardwareTerminal, /data instanceof Blob/);
  assert.match(hardwareTerminal, /after:\s*String/);
  assert.match(hardwareTerminal, /TextEncoder/);
  assert.match(hardwareTerminal, /send\s*\(data/);
  assert.match(hardwareTerminal, /type:\s*"resize"/);
  assert.doesNotMatch(index, /vendor\/xterm\.(?:js|css)/);
  assert.match(hardwarePanel, /loadTerminalAssets/);
  assert.match(terminalAssets, /\/vendor\/xterm\.js/);
  assert.match(terminalAssets, /\/vendor\/xterm\.css/);
  assert.match(hardwarePanel, /data-hardware-terminal-key="ctrl-c"/);
  // Copying the console: a selected region copies alone, otherwise the whole
  // scrollback, and the result is only claimed once the write resolved.
  assert.match(hardwarePanel, /id="hardware-copy-output"/);
  assert.match(hardwarePanel, /if \(!activeTerminal\) return;/);
  assert.match(hardwarePanel, /activeTerminal\.selectedText\(\)/);
  assert.match(hardwarePanel, /selected \|\| activeTerminal\.bufferText\(\)/);
  assert.match(hardwareTerminal, /getSelection\(\)/);
  assert.match(hardwareTerminal, /translateToString\(true\)/);
  assert.match(css, /#hardware-clear-output, #hardware-copy-output/);
  assert.match(hardwarePanel, /const sendForm = root\.querySelector/);
  assert.doesNotMatch(script, /data-task-tab=|mobile-agent-strip|conversation-filters/);
  assert.match(taskTools, /renderTaskMemory\(detail\.memory, detail\.turns \|\| \[\], detail\.task\)/);
  assert.doesNotMatch(script, /data-realtime-state class=/);
  assert.match(script, /task-head-subline/);
  assert.match(taskTools, /id: "hardware",[^}]*iconName: "hardware"/);
  assert.match(taskTools, /iconName: "browser"/);
  assert.match(script, /state\.taskTool === tool/);
  assert.doesNotMatch(script, /Context Evidence|knowledge-mini|project_knowledge|global_knowledge/);
  assert.match(script, /<details class="prompt-snapshot">/);
  assert.match(script, /prompt-snapshot-body markdown-body/);
  assert.match(script, /renderMarkdown\(context\.prompt/);
  assert.match(script, /markdown\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /refreshTaskRuntime/);
  assert.match(script, /api\.agentMessage[\s\S]{0,600}requestConversationBottom\(\)[\s\S]{0,120}updateTaskLiveRegions/);
  assert.match(script, /shouldAutoScrollConversation\(wasAtBottom\)/);
  assert.match(script, /conversationAutoScrollBlockedUntil\s*=\s*Date\.now\(\)\s*\+\s*800/);
  assert.match(script, /function stabilizeConversationBottom[\s\S]*requestAnimationFrame[\s\S]*image\.addEventListener\("load"/);
  assert.match(script, /function stabilizeConversationBottom[\s\S]{0,120}const pinVersion = \+\+conversationBottomPinVersion/);
  assert.match(script, /for \(const delay of \[\s*80,\s*240,\s*600\s*\]\)[\s\S]{0,80}setTimeout\(apply,\s*delay\)/);
  // Wheel is tracked by a time window rather than as a gesture: it has no end
  // event, so treating it as one left the flag set forever and new messages
  // stopped following after any wheel scroll.
  assert.match(script, /addEventListener\("wheel",\s*noteConversationWheel/);
  assert.doesNotMatch(script, /\[\s*"wheel",\s*"touchstart"/);
  assert.match(script, /\[\s*"touchstart",\s*"pointerdown"\s*\][\s\S]*beginConversationGesture/);
  assert.match(script, /conversationUserScrollUntil\s*=\s*Date\.now\(\)\s*\+\s*conversationUserScrollWindowMs/);
  assert.match(script, /composingConversationTouch\s*\|\|\s*Date\.now\(\)\s*<\s*conversationUserScrollUntil/);
  // A touch gesture has to be closed explicitly, or the suppression outlives it
  // and new messages stop following for a reader sitting at the bottom.
  assert.match(script, /\[\s*"touchend",\s*"touchcancel",\s*"pointerup",\s*"pointercancel"\s*\][\s\S]*endConversationGesture/);
  // Following new content is a matter of recorded intent, not of position: the
  // bottom test carries an 80px tolerance, so while a reader is inside that band
  // every render snaps them back to the exact bottom and they never get out.
  assert.match(script, /function shouldAutoScrollConversation[\s\S]{0,400}composingConversationTouch\) return false[\s\S]{0,120}conversationFollowBottom\) return false/);
  assert.match(script, /composingConversationTouch = true;[\s\S]{0,160}cancelConversationBottomPin\(\)/);
  assert.match(script, /currentTop < previousTop - 2 && userDriven\) conversationFollowBottom = false/);
  // Virtual rows are keyed on the first visible message, not a pixel offset.
  // Restoring that anchor keeps the same content under a reader who is still
  // dragging; the old pixel restore could rewind a gesture and had to be
  // skipped mid-drag, which is no longer necessary.
  assert.match(script, /const anchor = captureConversationAnchor\(list\)[\s\S]{0,900}restoreConversationAnchor\(list, anchor\)/);
  assert.match(script, /const previousConversationAnchor = captureConversationAnchor\(previousConversation\)/);
  assert.match(script, /restoreConversationAnchor\(nextConversation, previousConversationAnchor\)/);
  assert.doesNotMatch(script, /else if \(!composingConversationTouch\) list\.scrollTop = previousTop/);
  assert.match(script, /const conversationRenderedHTML = new WeakMap\(\)/);
  // Live SSE updates reconcile message nodes instead of rebuilding the list, so
  // composer focus, expanded messages and scroll position survive a token update.
  assert.match(script, /if \(conversationRenderedHTML\.get\(list\) !== nextHTML\)[\s\S]{0,200}patchConversationList\(list, nextHTML, window\d*\)[\s\S]{0,120}conversationRenderedHTML\.set\(list,\s*nextHTML\)/);
  assert.match(script, /const preservedConversation = previousConversation && preservePageUI[\s\S]{0,180}conversationRenderedHTML\.get\(previousConversation\) === nextConversationHTML/);
  assert.match(script, /function captureConversationImages[\s\S]{0,600}function restoreConversationImages/);
  assert.match(script, /images\.set\(key,\s*\[[\s\S]{0,100}\.\.\.images\.get\(key\) \|\| \[\],[\s\S]{0,40}image[\s\S]{0,20}\]\)/);
  assert.match(script, /images\.get\(button\.dataset\.imagePreview \|\| ""\)\?\.shift\(\)/);
  assert.match(script, /function patchConversationList[\s\S]{0,1800}const images = captureConversationImages\(list\)[\s\S]{0,3000}restoreConversationImages\(list, images\)/);
  assert.match(script, /if \(!preservedConversation && renderedConversation\) restoreConversationImages\(renderedConversation, previousConversationImages\)/);
  assert.match(script, /bindCommon\(\);[\s\S]{0,700}if \(preservedConversation\) document\.querySelector\("#conversation-list"\)\?\.replaceWith\(preservedConversation\)/);
  assert.match(script, /await restoreNavigationState\(savedNavigation\);[\s\S]{0,260}await ensureViewData\(state\.view\);[\s\S]{0,180}if \(state\.selectedTask\) requestConversationBottom\(\);[\s\S]{0,100}prefetchSecondaryData\(\)/);
  assert.match(css, /\.messages \{[^}]*overflow-anchor:\s*none/);
  assert.match(script, /startTaskFallback/);
  assert.match(agents, /data-live-elapsed-ms/);
  assert.match(agents, /ms > 0 && ms < 1000/);
  assert.match(agents, /metrics\.session_id/);
  assert.match(agents, /class="session-id"/);
  assert.match(agents, /function renderTaskMemory/);
  assert.match(conversation, /data-copy-message/);
  assert.match(conversation, /data-toggle-message/);
  assert.match(conversation, /data-message-id/);
  assert.match(helpers, /classList\.contains\("expanded"\)/);
  assert.match(script, /function patchConversationList[\s\S]{0,4000}restoreRegionUI\(list, focus, false\)[\s\S]{0,600}if \(autoScroll\) stabilizeConversationBottom\(list\)[\s\S]{0,120}restoreConversationAnchor\(list, anchor\)/);
  assert.match(script, /function loadOlderConversation[\s\S]{0,2500}const viewport = liveConversationViewport\(list\)[\s\S]{0,300}patchConversationList\(list, nextHTML, window\d*\)/);
  assert.match(conversation, /data-image-preview/);
  assert.match(helpers, /showModal\(\)/);
  assert.match(helpers, /data-image-preview-download/);
  assert.match(css, /\.message-image img \{[^}]*width: auto;[^}]*height: auto;/);
  assert.match(css, /\.image-preview-dialog/);
  assert.match(conversation, /messageCollapseChars = 900/);
  assert.match(helpers, /sessionStorage/);
  assert.match(helpers, /navigator\.clipboard/);
  assert.match(taskComposer, /composer-target-wrap/);
  assert.match(taskComposer, /conversation-filter-popover/);
  assert.match(taskComposer, /data-conversation-category/);
  // The message filter has exactly five categories (task-724 split Thinking out
  // of Agent Update); mail is still not one of them. The count denominator is
  // derived from the label table so it cannot drift from the buttons.
  assert.match(taskComposer, /chat: "对话",\s*update: "Agent Update",\s*thinking: "Thinking",\s*tool: "工具调用",\s*error: "错误",?\s*\}/);
  assert.doesNotMatch(taskComposer, /mail: "邮件"/);
  assert.match(taskComposer, /const total = Object\.keys\(labels\)\.length;/);
  assert.match(taskComposer, /enabled}\/\$\{total}/);
  assert.doesNotMatch(taskComposer, /enabled}\/[0-9]/);
  assert.doesNotMatch(conversation, /mailConversationCardHtml|mail-message-card|data-message-category="mail"/);
  assert.doesNotMatch(script, /taskCategories:\s*\{[\s\S]{0,200}mail/);
  assert.doesNotMatch(script, /\["chat", "update", "error", "mail"\]/);
  // Default filter (task-724): chat + error + Agent Update; Thinking and tool off.
  assert.match(script, /taskCategories:\s*\{\s*chat:\s*true,\s*update:\s*true,\s*thinking:\s*false,\s*tool:\s*false,\s*error:\s*true\s*\}/);
  assert.match(script, /消息已排队/);
  assert.match(promptAdmin, /prompt-template-layout/);
  assert.match(script, /renderCodexAccounts/);
  assert.match(script, /api\.codexAccounts/);
  assert.match(codexAccounts, /startCodexLogin/);
  assert.match(codexAccounts, /codex-login-proxy/);
  assert.match(codexAccounts, /OAuth Token/);
  assert.match(codexAccounts, /refreshCodexAccount/);
  assert.doesNotMatch(codexAccounts, /data-codex-model|official-model-dialog|添加官方 Codex 模型/);
  assert.doesNotMatch(api, /codex-accounts\/.*\/models/);
  assert.match(runtimePicker, /模型使用方式/);
  assert.match(runtimePicker, /option\("env", "Provider"/);
  assert.match(runtimePicker, /option\("official", "Official"/);
  assert.match(runtimePicker, /Official/);
  assert.match(runtimePicker, /claude_native/);
  assert.match(runtimePicker, /官方模型/);
  assert.match(script, /setClaudeOfficialCatalog\(prefix, claudeOfficialCatalog\(workspace\)\)/);
  assert.match(script, /setCodexWorkspaceCatalog\(prefix, workspace\?\.capabilities\?\.codex\)/);
  for (const prefix of ["task", "takeover-task", "agent-config"]) {
    assert.ok(script.includes(`bindRuntimeWorkspaceDetection("${prefix}",`));
    assert.ok(script.includes(`assertCodexWorkspaceReady("${prefix}")`));
  }
  assert.match(script, /selectedOptionExists/);
  assert.doesNotMatch(script, /Claude Code 原生账号/);
  assert.doesNotMatch(script, /重新检测 Claude Code 登录状态/);
  assert.match(css, /select \{[^}]*appearance: none;[^}]*padding: 0 32px 0 4px;[^}]*background-position: right 10px center;/s);
  assert.match(runtimePicker, /name="account_choice"/);
  assert.match(runtimePicker, /codex-workspace-status/);
  assert.match(runtimePicker, /available_models/);
  assert.match(script, /model_source/);
  assert.match(runtimePicker, /codex_account_id: value/);
  assert.match(script, /wire_model/);
  assert.match(api, /codex-accounts\/.*\/refresh/);
  assert.match(api, /codex-accounts\/import-local/);
  assert.match(codexAccounts, /importLocalCodexAccount/);
  assert.match(codexAccounts, /import-local-codex-account/);
  assert.match(codexAccounts, /submitCodexCallback/);
  assert.match(codexAccounts, /Callback URL/);
  assert.match(codexAccounts, /正在校验 Callback 并添加账号/);
  assert.match(codexAccounts, /onError\?\.\(message\)/);
  assert.match(codexAccounts, /limit\.id === "codex"/);
  assert.match(codexAccounts, /return t\("accounts\.monthly"\)/);
  assert.match(codexAccounts, /accounts\.weekly/);
  assert.match(codexAccounts, /accounts\.credits/);
  assert.doesNotMatch(codexAccounts, /codex-quota-grid|flatMap\(limit/);
  assert.match(css, /\.codex-limit-row/);
  assert.match(css, /\.provider-sidebar/);
  assert.match(css, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.codex-account-head \{[^}]*display:\s*grid;[^}]*grid-template-columns:\s*minmax\(0,1fr\)/);
  assert.match(css, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.ws-row \.workspace-detection \{[^}]*grid-column:\s*1 \/ -1/);
  assert.match(css, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.ws-row \.proto-badges \{[^}]*flex-wrap:\s*wrap/);
  assert.doesNotMatch(codexAccounts, /device-auth|setInterval/);
  assert.doesNotMatch(promptAdmin, /prompt-route-list|Effective Prompt|Context Manifest/);
  assert.doesNotMatch(api, /prompts\/routes|prompts\/preview|context\/resources/);
  assert.match(script, /advancedSubview\(renderPromptAdmin\(\)\)/);
  assert.match(script, /settingsLayout\(state\.view, content,/);
  assert.doesNotMatch(script, /advanced-subview-back/);
  assert.match(script, /const mobileNav = \[[\s\S]{0,160}\.\.\.nav,[\s\S]{0,160}"advanced",[\s\S]{0,80}"nav\.advanced"/);
  assert.match(script, /<nav class="bottom-nav">\$\{mobileNav\.map/);
  assert.doesNotMatch(script, /\["prompts",\s*"bot",\s*"提示词"\]/);
  assert.doesNotMatch(script, /\["sync",\s*"sync",/);
  assert.match(css, /\.bottom-nav \{[^}]*grid-template-columns:\s*repeat\(8,1fr\)/);
  assert.match(script, /"channels",\s*"channel",\s*"nav\.channels"/);
  assert.match(script, /"pet-workbench",\s*"bot",\s*"nav\.pet"/);
	assert.match(script, /renderChannels\(state\.channelProviders, state\.channelInstances,/);
  assert.match(api, /api\/v1\/channel-providers/);
  assert.match(script, /channels\.js\?v=[a-f0-9]{12}/);
  assert.match(channels, /扫码创建并绑定/);
  assert.match(channels, /channel-onboarding-sessions\/.*\/qr/);
  assert.match(api, /onboarding-options/);
  assert.match(channels, /channel_permission_id/);
  assert.doesNotMatch(channels, /name="channel_runtime_menu"/);
  assert.match(channels, /data-reset-runtime-menus/);
  assert.match(api, /runtime-menus\/reset/);
  assert.match(api, /channel-instances\/.*\/conversations/);
  assert.match(channels, /权限更新仅做增量授权/);
  assert.doesNotMatch(channels, /name="app_secret" type="password"/);
	for (const marker of ["渠道设置", "notify_task_status", "普通 Task 状态变更推送到飞书私聊助手"]) assert.match(channels, new RegExp(marker));
	for (const marker of ["data-channel-settings-open", "data-channel-conversations-open", "channelConversations", "channel-conversation-card", "绑定任务", "最近入站", "最近出站"] ) assert.match(channels, new RegExp(marker));
	// Group knowledge is configured per group in the conversations dialog: one
	// read-only Workspace and a project-knowledge switch, saved on its own.
	for (const marker of ["data-group-access-workspace", "data-group-access-knowledge", "data-group-access-managed", "只读工作区", "开启知识库", "先选择项目工作区", "无（渠道默认空工作区）", "已绑定普通任务，工作区和知识库由绑定任务接管"]) assert.match(channels, new RegExp(marker));
	assert.match(channels, /conversations\/groups\/\$\{encodeURIComponent\(chatID\)\}\/access/);
	// The instance-wide knowledge selection and its loaders are gone.
	for (const retired of ["Knowledge 访问范围", "knowledge_entry_id", "data-channel-vault-knowledge", "name=\"include_global\"", "replaceChannelGroupKnowledgeBindings", "channelGroupKnowledgeSelectionPayload", "knowledge_scope_mode", "data-channel-policy-select-all"]) assert.doesNotMatch(channels, new RegExp(retired));
	assert.doesNotMatch(api, /knowledge-bindings|knowledge-policy/);
	assert.doesNotMatch(script, /loadChannelKnowledgeSources|vaultLibraries/);
	assert.doesNotMatch(channels, /group_operation_scope_mode|group_allowed_project_ids|group_allowed_workspace_ids/);
	assert.doesNotMatch(channels, /name="operation_scope_mode"|name="allowed_project_ids"|name="allowed_workspace_ids"/);
	assert.doesNotMatch(channels, /data-channel-activity|Owner 收件箱与投递/);
	assert.doesNotMatch(channels, /runtime_bot_display_name_override|机器人显示名称/);
	assert.match(channels, /runtime_assistant_dm:\s*\{[\s\S]{0,40}inherit: true/);
	assert.match(channels, /runtime_group_digital_human:\s*\{[\s\S]{0,40}inherit: true/);
	assert.match(channels, /channel_revision_conflict/);
	assert.match(channels, /渠道设置已被其他更新修改/);
	assert.match(channels, /扫码更新飞书权限/);
  assert.doesNotMatch(channels, /Knowledge allowlist/);
  assert.doesNotMatch(channels, /人工整理并共享/);
  assert.doesNotMatch(channels, /channelKnowledgeRecords/);
  assert.doesNotMatch(api, /channel-knowledge-records/);
  assert.match(script, /renderProxySettings\(/);
  assert.match(script, /!resourceStates\.proxy\.loaded \|\| resourceStates\.proxy\.loading/);
  assert.match(script, /if \(nextView === "proxy"\) resourceStates\.proxy\.loaded = false/);
  assert.match(proxySettings, /AHA 内置代理/);
  assert.match(proxySettings, /正在读取当前代理设置/);
  assert.match(proxySettings, /VLESS Reality/);
  assert.match(proxySettings, /importProxySubscription/);
  assert.match(proxySettings, /refreshProxyProfile/);
  assert.match(proxySettings, /deleteProxyProfile/);
  assert.match(proxySettings, /data-activate-proxy-profile/);
  assert.match(proxySettings, /data-select-proxy-node/);
  assert.match(proxySettings, /updateProxyProfile/);
  assert.match(proxySettings, /activateProxyProfile/);
  assert.match(proxySettings, /data-delete-proxy-profile/);
  assert.match(proxySettings, /data-test-proxy-node/);
  assert.match(proxySettings, /testProxyNode/);
  assert.match(proxySettings, /节点列表/);
  assert.match(proxySettings, /应用节点/);
  assert.match(proxySettings, /需要重新选择节点/);
  assert.match(proxySettings, /subscription_at/);
  assert.match(proxySettings, /添加后不会切换当前线路/);
  assert.match(proxySettings, /id="proxy-add-dialog"/);
  assert.match(proxySettings, /type="file"/);
  assert.match(proxySettings, /saveProxySettings/);
  assert.match(proxySettings, /pendingSubscription\(\)\.then/);
  assert.match(proxySettings, /return api\.importProxySubscription/);
  assert.match(agents, /name="proxy_enabled"/);
  assert.match(proxySettings, /HTTP_PROXY/);
  assert.match(proxySettings, /testProxySettings/);
  assert.match(script, /renderSyncSettings/);
  assert.match(syncSettings, /token_configured/);
  assert.match(syncSettings, /runSync/);
  assert.match(api, /tasks\/\$\{encodeURIComponent\(id\)\}\/remote-mirror/);
  assert.match(script, /data-retire-remote-task/);
  assert.match(script, /来源设备已停用或数据已清空/);
  assert.match(script, /retireRemoteTaskMirror\(id\)[\s\S]{0,180}runSync\(\)/);
  assert.match(api, /workspaces\/\$\{encodeURIComponent\(id\)\}\/remote-mirror/);
  assert.match(script, /data-retire-remote-workspace/);
  assert.match(script, /retireRemoteWorkspaceMirror/);
  const projectList = await readFile(resolve(root, "build", "project_list.js"), "utf8");
  assert.match(projectList, /移除孤立 Workspace/);
  assert.doesNotMatch(syncSettings, /value="\$\{[^}]*token/);
  assert.match(script, /heartbeat/);
  assert.doesNotMatch(css, /\.conversation-event/);
  assert.match(css, /\.message\.agent-tool-message/);
  assert.match(css, /\.task-tool-actions/);
  assert.doesNotMatch(css, /\.task-tool-more|has-tool-open|data-tool-priority/);
  assert.doesNotMatch(script, /task-tool-more|has-tool-open|data-tool-priority/);
  assert.match(css, /@container ui-viewport \(max-width: 900px\)[\s\S]*?\.task-head \.task-tool-actions \.task-tool-icon \{ display: inline-flex; \}/);
  assert.match(css, /\.agent-turn-row/);
  assert.match(css, /\.ctx-view/);
  assert.match(css, /\.task-tool-panel\.open/);
  assert.match(css, /\.task-tool-panel\s*\{[^}]*inset:\s*0;[^}]*width:\s*100%;[^}]*height:\s*100%;/s);
  assert.doesNotMatch(css, /\.task-tool-panel\s*\{[^}]*position:\s*fixed;/s);
  assert.doesNotMatch(css, /\.task-tool-panel \.ctx-token-grid/);
  assert.match(css, /\.task-memory-tool\s*\{[^}]*width:\s*min\(960px,100%\);[^}]*margin:\s*0 auto;/s);
  assert.match(css, /@container ui-viewport \(max-width: 760px\)/);
  assert.match(css, /\.mobile-header \{ display: none; \}/);
  assert.match(script, /taskDraft/);
  assert.match(script, /taskRuntimeSignature/);
  assert.match(script, /flushDeferredRender/);
  assert.match(script, /document\.activeElement instanceof HTMLTextAreaElement/);
  assert.match(script, /updateTaskLiveRegions/);
  assert.match(script, /captureRegionUI/);
  assert.match(script, /replaceRegionHTML/);
  assert.match(script, /previousWindowScroll/);
  assert.match(script, /agent-turn-slot/);
  assert.doesNotMatch(script, /task-action-menu|task-title-dialog/);
  assert.doesNotMatch(css, /\.task-action-menu/);
  assert.match(script, /slash-command-menu/);
  assert.match(script, /executeTaskSlashCommand/);
  assert.match(script, /\/interrupt/);
  assert.match(script, /\/complete/);
  assert.match(script, /\/reopen/);
  assert.match(script, /taskFailureBannerHtml/);
  assert.match(script, /formatTokenCount\(task\.total_tokens\)/);
  assert.match(script, /Intl\.NumberFormat\("en-US"\)/);
  assert.match(agents, /context_inconsistent/);
  assert.match(script, /id="task-isolation"/);
  assert.match(script, /id="task-worktree-settings"/);
  assert.match(script, /syncTaskGitIsolation/);
  assert.match(script, /<option value="inplace" selected>原地执行（默认）<\/option>/);
  assert.match(script, /isolation\.value = "inplace"/);
  assert.doesNotMatch(script, /id="ws-isolation"|id="ws-worktree-dir"/);
  assert.match(conversation, /agent-update-message/);
  assert.match(conversation, /agent-tool-message/);
  assert.match(conversation, /agent-routed-message/);
  assert.doesNotMatch(conversation, /conversation-event/);
  assert.match(conversation, /visibleAgentText/);
  assert.doesNotMatch(agents, /aha2_checkpoint/);
  assert.match(agents, /conversation\.turn\.session/);
  assert.match(agents, /conversation\.turn\.backend/);
  assert.doesNotMatch(agents, /Turn Cache/);
  assert.match(agents, /context\.cached/);
  assert.doesNotMatch(agents, /cap_workspace_read|cap_task_create|cap_clone_hardware/);
  assert.doesNotMatch(agents, /Agent 项目级授权/);
  assert.doesNotMatch(css, /\.task-agent-capabilities/);
  assert.match(css, /overflow-wrap: anywhere/);
  assert.doesNotMatch(script, /data-task-action="delete"/);
  assert.match(script, /requestAnimationFrame\(runTaskClock\)/);
  assert.match(script, /composer-focused/);
  // Phones cannot keep the global fixed search FAB on the Task composer.
  // Only Task view swaps it for its own in-stream entry; other mobile pages
  // keep the global entry. Attached drafts hide the task entry as well.
  assert.match(script, /class="command-palette-fab task-search-fab" data-command-palette-open/);
  assert.match(css, /body\.task-view-active \.app-shell > \.command-palette-fab \{ display: none; \}/);
  assert.match(css, /body:has\(\.composer-attachment-tray\) \.task-search-fab \{ display: none; \}/);
  assert.match(css, /\.task-search-fab \{[^}]*position: absolute;[^}]*bottom: 10px/);
  assert.match(css, /--mobile-bottom-nav-height:\s*calc\(62px \+ env\(safe-area-inset-bottom\)\)/);
  assert.match(css, /\.task-screen \{[^}]*height:\s*calc\(var\(--visual-viewport-height\) - var\(--mobile-bottom-nav-height\)\)/);
  assert.match(css, /\.bottom-nav \{[^}]*height:\s*var\(--mobile-bottom-nav-height\)/);
  assert.match(script, /class="banner-stack"/);
  assert.match(css, /body\.task-view-active \.banner-stack \{[^}]*position:\s*fixed/);
  assert.match(script, /isSyncSettingsFormEditing/);
  assert.match(script, /state\.view === "sync"[\s\S]{0,250}state\.renderPending = true/);
  assert.match(script, /visualViewport/);
  assert.match(script, /--visual-viewport-offset-top/);
  assert.match(script, /--visual-viewport-bottom-inset/);
  assert.match(script, /setTimeout\(\(\)\s*=>\s*\{[\s\S]{0,120}syncVisualViewportHeight\(\);[\s\S]{0,120}restoreComposerConversationBottom\(\);[\s\S]{0,80}\},\s*180\)/);
  assert.match(script, /composerFocusWasAtBottom/);
  assert.match(script, /restoreComposerConversationBottom/);
  assert.match(script, /conversationIsAtBottom/);
  assert.match(script, /navigationRestoring/);
  assert.match(script, /if \(navigationRestoring\) return/);
  assert.match(script, /navigationRestoring = false;\s*state\.loading = false;\s*if \(state\.selectedTask\) requestConversationBottom\(\);\s*render\(\)/);
  assert.match(script, /project:\s*state\.selectedProject \|\| undefined/);
  assert.match(script, /task:\s*state\.selectedTask\?\.task/);
  assert.match(script, /const savedTask = state\.tasks\.find[\s\S]{0,80}\|\| saved\.task/);
  assert.match(script, /const initialConversationPageSize = 20/);
  assert.match(script, /function showTaskLoading/);
  assert.match(script, /function cancelTaskOpen/);
  assert.match(script, /taskDetailLoading/);
  assert.match(script, /加载最近 \$\{initialConversationPageSize\} 条消息/);
  assert.match(css, /\.task-detail-loading/);
  assert.match(script, /task-view-active/);
  assert.match(api, /cache: "no-store"/);
  assert.match(script, /addEventListener\("heartbeat"/);
  assert.match(css, /body\.composer-focused \.composer-target-wrap/);
  assert.match(css, /body\.composer-focused \.task-screen \{[^}]*position:\s*fixed[^}]*top:\s*var\(--visual-viewport-offset-top\)[^}]*bottom:\s*var\(--visual-viewport-bottom-inset\)/);
  assert.match(css, /body\.task-view-active/);
  assert.match(css, /overscroll-behavior: contain/);
  assert.match(index, /app\.[a-f0-9]{12}\.js\?v=[a-f0-9]{12}/);
  assert.match(index, /styles\.[a-f0-9]{12}\.css/);
  assert.match(index, /rel="modulepreload" href="\/app\.[a-f0-9]{12}\.js\?v=[a-f0-9]{12}"/);
  assert.match(index, /class="boot-spinner"/);
  assert.doesNotMatch(index, /正在连接服务/);
  assert.match(css, /\.boot-loading \.boot-spinner/);
  assert.match(script, /\.\/api\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/task_agents\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/task_composer\.js\?v=[a-f0-9]{12}/);
  assert.match(taskComposer, /\.\/icons\.js\?v=[a-f0-9]{12}/);
  assert.match(taskComposer, /\.\/i18n\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/task_tools\.js\?v=[a-f0-9]{12}/);
  assert.match(taskTools, /\.\/icons\.js\?v=[a-f0-9]{12}/);
  assert.match(taskTools, /\.\/task_agents\.js\?v=[a-f0-9]{12}/);
  assert.match(taskTools, /\.\/hardware_panel\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/hardware_panel\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/resources\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/mail_task\.js\?v=[a-f0-9]{12}/);
  assert.match(resources, /\.\/hardware_resources\.js\?v=[a-f0-9]{12}/);
  assert.match(resources, /\.\/mail_resources\.js\?v=[a-f0-9]{12}/);
  assert.match(mailResources, /\.\/api\.js\?v=[a-f0-9]{12}/);
  assert.match(mailTask, /\.\/api\.js\?v=[a-f0-9]{12}/);
  assert.match(mailCards, /\.\/icons\.js\?v=[a-f0-9]{12}/);
  assert.match(mailResources, /credential_configured/);
  assert.match(mailTask, /mailCanCancel/);
  assert.match(hardwarePanel, /\.\/api\.js\?v=[a-f0-9]{12}/);
  assert.match(hardwareResources, /\.\/api\.js\?v=[a-f0-9]{12}/);
  // ADB is split into three connection forms chosen in the same protocol select.
  assert.match(hardwareResources, /["']adb["'],\s*["']ADB（无线调试 \/ 配对码）["']/);
  assert.match(hardwareResources, /["']adb_tcp["'],\s*["']ADB（网络直连 \/ IP:端口，免配对）["']/);
  assert.match(hardwareResources, /["']adb_usb["'],\s*["']ADB（USB 直连）["']/);
  assert.match(hardwareResources, /\/api\/v1\/hardware\/adb\/usb-devices|adbUSBDevices/);
  assert.match(hardwareResources, /protocol === "adb"\) return 5555/);
  assert.match(hardwarePanel, /\.\/hardware_terminal\.js\?v=[a-f0-9]{12}/);
  assert.match(agents, /\.\/icons\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/conversation_ui\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/ui_helpers\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/prompt_admin\.js\?v=[a-f0-9]{12}/);
  assert.match(promptAdmin, /\.\/api\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/codex_accounts\.js\?v=[a-f0-9]{12}/);
  assert.match(script, /\.\/runtime_picker\.js\?v=[a-f0-9]{12}/);
  assert.match(codexAccounts, /\.\/api\.js\?v=[a-f0-9]{12}/);
  assert.match(codexAccounts, /\.\/icons\.js\?v=[a-f0-9]{12}/);
  assert.match(agents, /\.\/runtime_picker\.js\?v=[a-f0-9]{12}/);
  assert.match(codexAccounts, /button\.innerHTML = icon\("spinner", true\)/);
  assert.match(codexAccounts, /refreshAccount\(id, true\)[\s\S]*undefined, true/);
});

test("composer agent selector stays populated while task detail loads", async () => {
  const composer = await import(pathToFileURL(resolve(import.meta.dirname, "..", "build", "task_composer.js")));
  const loading = composer.renderComposerAgentOptions({agents: []}, "main");
  assert.match(loading, /value="main"/);
  assert.match(loading, /加载中/);
  assert.doesNotMatch(loading, />\s*<\/option>/);
  const loaded = composer.renderComposerAgentOptions({
    agents: [{agent_id: "main", status: "idle", unread_count: 0}],
  }, "main");
  assert.match(loaded, /value="main" selected/);
  assert.match(loaded, /main · 空闲/);
});

test("hardware tool renders the active hardware group switcher in its console toolbar and inline pin in active tab", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {normalizePinnedTaskTool, renderTaskToolButtons, renderTaskToolPanel} = await import(pathToFileURL(resolve(root, "build", "task_tools.js")));
  const group = (id, description, position) => ({
    task_id: "task-hardware-title",
    id,
    position,
    description,
    mode: "serial",
    serial: {device: `COM${position + 1}`, baudrate: 115200},
    network: {host: "", port: 23, protocol: "telnet", ssh_auth: "auto"},
    username: "",
    password_configured: false,
    access: "read_write",
    created_at: "2026-09-10T00:00:00Z",
    updated_at: "2026-09-10T00:00:00Z",
  });
  const detail = {
    task: {id: "task-hardware-title", status: "active"},
    hardware: [group("board-a", "主控板", 0), group("board-b", "继电器板", 1)],
    memory: {},
  };
  const html = renderTaskToolPanel("hardware", detail, "main", "", "split", "", true);
  assert.doesNotMatch(html, /task-tool-panel-head|id="close-task-tool"|id="toggle-task-tool-mode"/);
  assert.match(html, /class="hardware-console-toolbar">\s*<button type="button" id="hardware-config-toggle" class="icon-button hardware-config-toggle" title="连接配置" aria-label="连接配置" aria-expanded="false" aria-controls="hardware-config">[\s\S]*?<\/button>\s*<div class="hardware-title-group-switcher">/);
  assert.match(html, /id="hardware-title-group-trigger"[^>]*><span>主控板<\/span>/);
  assert.match(html, /data-hardware-title-group="board-a" class="active" title="[^"]+">主控板 · 串口 · 尚未读取连接状态<\/button>/);
  assert.match(html, /data-hardware-title-group="board-b" class="" title="[^"]+">继电器板 · 串口 · 尚未读取连接状态<\/button>/);
  const buttons = renderTaskToolButtons("hardware", {pinned: true});
  assert.match(buttons, /id="pin-task-tool"[^>]*data-task-tool-pin="hardware"[^>]*class="icon-button task-tool-pin task-tool-inline-pin active"[^>]*aria-pressed="true"/);
  assert.match(html, /class="hardware-tool config-collapsed"/);
  assert.doesNotMatch(html, /<details[^>]*class="hardware-config"[^>]*open>/);
  assert.equal(normalizePinnedTaskTool("hardware"), "hardware");
  assert.equal(normalizePinnedTaskTool("invalid"), "");

  const emptyHTML = renderTaskToolPanel("hardware", {
    task: {id: "task-hardware-empty", status: "active"},
    hardware: [],
    memory: {},
  }, "main", "", "split");
  assert.doesNotMatch(emptyHTML, /class="hardware-tool config-collapsed"/);
  assert.match(emptyHTML, /<details id="hardware-config" class="hardware-config" open>/);
  assert.match(emptyHTML, /id="hardware-config-toggle" class="icon-button hardware-config-toggle active"[^>]*aria-expanded="true"/);
});

test("knowledge workspace opens in reading mode with four equal top-level sections", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderKnowledgeWorkspace} = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const html = renderKnowledgeWorkspace({
    projects: [{id: "project-1", name: "AHA2", description: "", project_type: "git", knowledge_policy: "enabled", knowledge_revision: 3, updated_at: ""}],
    workspaces: [{id: "workspace-1", project_id: "project-1", name: "Native", locality: "local", transport: "native", root_path: "C:/repo", ssh_password_configured: false, health: "ready"}],
    knowledge: [
      {id: "root", scope: "project", project_id: "project-1", parent_id: "", is_index: true, type: "navigation", title: "Knowledge home", slug: "index", body: "Project index.", status: "verified", confidence: .9, revision: 1, sort_order: 0, helped_count: 0, stale_count: 0, created_at: "", updated_at: ""},
      {id: "knowledge-1", scope: "project", project_id: "project-1", parent_id: "root", type: "practice", title: "Current title", body: "Keep this line.\nOld detail.", status: "stale", confidence: .9, revision: 2, helped_count: 1, stale_count: 0, created_at: "", updated_at: ""},
      {id: "knowledge-legacy", scope: "global", type: "diagnostic", title: "Legacy candidate", body: "Created before proposal migration.", status: "candidate", confidence: .9, revision: 1, helped_count: 0, stale_count: 0, created_at: "", updated_at: ""},
    ],
    proposals: [
      {id: "proposal-new", entry_id: "knowledge-new", base_revision: 0, status: "pending", review_mode: "manual", source_task_id: "task-new", source_turn_id: "turn-new", created_at: "2026-09-06T01:00:00Z", proposed: {id: "knowledge-new", scope: "project", project_id: "project-1", sort_order: 0, is_index: false, type: "practice", title: "Brand new knowledge", body: "**Complete preview**\n\nAll proposed details.", status: "candidate", confidence: .9, revision: 1, helped_count: 0, stale_count: 0, created_at: "", updated_at: ""}},
      {id: "proposal-revision", entry_id: "knowledge-1", base_revision: 2, scope: "project", project_id: "project-1", type: "practice", title: "Updated title", body: "Keep this line.\nNew detail.", base_title: "Current title", base_body: "Keep this line.\nOld detail.", status: "pending", review_mode: "manual", source_task_id: "task-revision", source_turn_id: "turn-revision", created_at: "2026-09-06T02:00:00Z"},
    ],
    reviewSettings: {auto_approve: false},
    refreshData: async () => {}, render: () => {}, setMessage: () => {},
  });
  // Reading is the default and contains only reading affordances.
  assert.match(html, /knowledge-mode-read/);
  assert.match(html, /knowledge-read-layout directory-open/);
  assert.match(html, /knowledge-directory/);
  // The collapse control uses a directional chevron, not the device/panel
  // glyph, and still reports its expanded state.
  assert.match(html, /data-knowledge-directory-collapse[^>]*aria-expanded="true"[^>]*><svg[^>]*><path d="m15 18-6-6 6-6"\/>/);
  assert.match(html, /knowledge-tree-group/);
  assert.match(html, />系统索引</);
  assert.match(html, />实践</);
  assert.match(html, /data-knowledge-open="root"/);
  assert.match(html, /data-knowledge-open="knowledge-1"/);
  assert.match(html, /data-knowledge-edit="root"/);
  assert.match(html, /knowledge-status status-muted/);
  assert.match(html, /已发布/);
  assert.doesNotMatch(html, /data-skill-new|data-skill-view/);
  assert.doesNotMatch(html, /data-knowledge-proposal-approve|data-knowledge-proposal-reject/);
  assert.doesNotMatch(html, /data-knowledge-update-filter|data-knowledge-batch/);
  assert.doesNotMatch(html, /data-knowledge-area/);
  // Four equal top-level sections; only the review entry carries a count badge.
  assert.match(html, /class="knowledge-section-nav"/);
  assert.match(html, /data-knowledge-section="project"[^>]*data-knowledge-scope="project"/);
  assert.match(html, /data-knowledge-section="global"[^>]*data-knowledge-scope="global"/);
  assert.match(html, /data-knowledge-section="skills"[^>]*data-knowledge-mode="skills"/);
  assert.match(html, /data-knowledge-section="review"[^>]*data-knowledge-mode="review"/);
  assert.match(html, /待审提案/);
  // Two pending proposals plus the unshadowed legacy candidate entry.
  assert.match(html, /knowledge-pending-count has-pending">3</);
  assert.equal((html.match(/knowledge-pending-count/g) || []).length, 1, "only review may carry a count badge");
  // Libraries and bindings are no longer a top-level entry.
  assert.doesNotMatch(html, /库与绑定/);
  assert.match(html, /搜索当前知识库/);
  // Project knowledge exposes the project settings gear next to the project picker.
  assert.match(html, /id="knowledge-project-select"/);
  assert.match(html, /data-knowledge-project-settings/);
  assert.match(html, /aria-label="项目设置"/);
});

test("task agent config selects skills explicitly", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderAgentConfigDialog} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")));
  const html = renderAgentConfigDialog({
    task: {id: "task-1", project_id: "project-1", workspace_id: "workspace-1", title: "Task", original_request: "", current_goal: "", status: "active", isolation: "inplace", collaboration_mode: "auto", max_agents: 3, knowledge_policy: "inherit", skill_ids: ["skill-1"], total_tokens: 0, created_at: "", updated_at: ""},
    agents: [{agent_id: "main", role: "main", title: "Main", backend: "codex", model_source: "env", model_id: "model-1", reasoning_effort: "high", filesystem: "workspace-write", approval: "never", proxy_enabled: false}],
    turns: [], memory: {task_id: "task-1", current_goal: ""},
  }, "main", [], [], [{id: "skill-1", scope: "global", project_id: "", name: "Review", description: "Review changes", instructions: "Review", version: 1, status: "active", enabled: true, source_path: "", created_at: "", updated_at: ""}]);
  assert.match(html, /技能/);
  assert.match(html, /name="skill_ids" value="skill-1" checked/);
});

test("task memory renders the state card and a bounded newest-first goal timeline", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderTaskMemory} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")));
  const goal_history = Array.from({length: 21}, (_, index) => ({
    sequence: index + 1,
    id: `goal-${index + 1}`,
    task_id: "task-1",
    goal_before: index ? `goal-${index}` : "",
    goal_after: `goal-${index + 1}`,
    change_type: index ? "revise" : "set",
    reason: `reason-${index + 1}`,
    created_at: `2026-10-23T12:${String(index).padStart(2, "0")}:00Z`,
  }));
  const turns = [
    {id: "turn-1", agent_id: "main", sequence: 1, finished_at: "2026-10-23T12:00:00Z"},
    {id: "turn-2", agent_id: "main", sequence: 2, finished_at: "2026-10-23T13:00:00Z"},
    {id: "turn-sub", agent_id: "sub-001", sequence: 3, finished_at: "2026-10-23T13:30:00Z"},
    {id: "turn-3", agent_id: "main", sequence: 4},
  ];
  const memory = {
    task_id: "task-1", current_goal: "goal-21", goal_history,
    status: "fix written <b>", status_turn_id: "turn-2", status_updated_at: "2026-10-23T13:00:00Z",
    next_steps: ["run integration tests"], open_questions: ["fix the log leak too?"],
    constraints: [{text: "keep the public API", created_at: "2026-10-22T09:00:00Z"}],
  };
  const html = renderTaskMemory(memory, turns);
  // The five sections, with the Agent's text escaped.
  for (const heading of ["目标", "现在到哪了", "下一步", "已定的约束", "等你决定"]) {
    assert.match(html, new RegExp(`<strong>${heading}</strong>`));
  }
  assert.match(html, /fix written &lt;b&gt;/);
  assert.match(html, /run integration tests/);
  assert.match(html, /keep the public API/);
  assert.match(html, /fix the log leak too\?/);
  // Written by the latest finished Main Turn: fresh, and it says which Turn.
  assert.match(html, /Turn #2/);
  assert.doesNotMatch(html, /memory-stale/);
  // A later Main Turn that finished without writing the card makes it stale.
  const stale = renderTaskMemory({...memory, status_turn_id: "turn-1"}, turns);
  assert.match(stale, /memory-stale/);
  // Never written at all, with history behind it, is also flagged; a Task with
  // no finished Turn is not.
  assert.match(renderTaskMemory({task_id: "task-1", current_goal: "g"}, turns), /Agent 还没有写过这张卡/);
  assert.doesNotMatch(renderTaskMemory({task_id: "task-1", current_goal: "g"}, []), /memory-stale/);
  // The timeline keeps the last 20 changes, newest first, with the earlier goal folded away.
  assert.match(html, /最近 20\/20 次 · 新的在上/);
  assert.doesNotMatch(html, /reason-1</);
  assert.match(html, /reason-2</);
  assert.ok(html.indexOf("reason-21<") < html.indexOf("reason-2<"), "newest change is not first");
  assert.match(html, /<strong>goal-21<\/strong><\/div><details class="memory-goal-before"><summary>调整前的目标<\/summary><p>goal-20<\/p>/);
  // The zero time the server sends for "never updated" is not shown as a date.
  assert.doesNotMatch(renderTaskMemory({task_id: "task-1", current_goal: "g", status_updated_at: "0001-01-01T00:00:00Z"}, []), /0001|01\/01/);
});

// The Agent config dialog is the only place an existing Task's runtime can be
// edited, so the accelerated tier has to be offered there, seeded from the
// stored snapshot, and gated on the Backend that is selected right now.
test("agent config offers the Codex fast tier and follows the backend", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderAgentConfigDialog} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")));
  const dialog = (backend, fastMode) => renderAgentConfigDialog({
    task: {id: "task-1", project_id: "project-1", workspace_id: "workspace-1", title: "Task", original_request: "", current_goal: "", status: "active", isolation: "inplace", collaboration_mode: "auto", max_agents: 3, knowledge_policy: "inherit", skill_ids: [], total_tokens: 0, created_at: "", updated_at: ""},
    agents: [{agent_id: "main", role: "main", title: "Main", backend, model_source: "env", model_id: "model-1", reasoning_effort: "high", filesystem: "workspace-write", approval: "never", proxy_enabled: false, fast_mode: fastMode}],
    turns: [], memory: {task_id: "task-1", current_goal: ""},
  }, "main", [], [], []);
  const on = dialog("codex", true);
  assert.match(on, /id="agent-config-fast-mode-row"[^>]*>\s*<input name="fast_mode" type="checkbox" checked>/, "a stored tier is not shown as on");
  const off = dialog("codex", false);
  assert.doesNotMatch(off, /name="fast_mode" type="checkbox" checked/, "an unset tier is rendered as on");
  // Hidden, never disabled: a disabled checkbox drops out of the form, which is
  // what used to clear a stored tier whenever another Backend was saved.
  const claude = dialog("claude", true);
  assert.match(claude, /id="agent-config-fast-mode-row"[^>]* hidden>/, "the switch is not gated on the Backend");
  assert.doesNotMatch(claude, /name="fast_mode"[^>]*disabled/, "the switch is disabled instead of hidden");
});

// Live inbox delivery is always on, so the Agent dialog and the configuration
// update card must not expose a per-Agent switch or any "experimental" copy.
// The server may still send the historical stream_input field; the Web client
// must ignore it instead of rendering a hidden or disabled switch.
test("agent config does not expose the live inbox switch", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderAgentConfigDialog, renderConversationWithOrchestration} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")));
  const dialog = backendName => renderAgentConfigDialog({
    task: {id: "task-1", project_id: "project-1", workspace_id: "workspace-1", title: "Task", original_request: "", current_goal: "", status: "active", isolation: "inplace", collaboration_mode: "auto", max_agents: 3, knowledge_policy: "inherit", skill_ids: [], total_tokens: 0, created_at: "", updated_at: ""},
    agents: [{agent_id: "main", role: "main", title: "Main", backend: backendName, model_source: "env", model_id: "model-1", reasoning_effort: "high", filesystem: "workspace-write", approval: "never", proxy_enabled: false, fast_mode: false, stream_input: true}],
    turns: [], memory: {task_id: "task-1", current_goal: ""},
  }, "main", [], [], []);
  for (const backendName of ["claude", "codex", "dsh"]) {
    const html = dialog(backendName);
    assert.doesNotMatch(html, /stream_input/, `${backendName} still renders the live inbox switch`);
    assert.doesNotMatch(html, /agent-config-stream-input-row/, `${backendName} still renders the switch row`);
    assert.doesNotMatch(html, /实验性/, `${backendName} still renders experimental copy`);
    assert.doesNotMatch(html, /Live inbox/, `${backendName} still reports live inbox configuration`);
  }
  const card = renderConversationWithOrchestration([{
    kind: "agent_config_updated",
    created_at: "2026-01-01T00:00:00Z",
    payload: {
      agent_id: "main", backend: "claude", stream_input: true, model_source: "env",
      model_name: "Model", reasoning_effort: "high", filesystem: "workspace-write",
      approval: "never", proxy_enabled: false, fast_mode: false,
    },
  }], null, () => "");
  assert.doesNotMatch(card, /stream_input|Live inbox|实验性/, "the config card still reports the removed switch");
});

// The removed copy must not linger as dead i18n entries that revive the
// "experimental" wording in English.
test("removed live inbox switch copy has no translation", async () => {
  const root = resolve(import.meta.dirname, "..");
  const i18n = await import(pathToFileURL(resolve(root, "build", "i18n.js")));
  i18n.applyLocale("en-US");
  try {
    for (const legacy of ["实验性：Turn 内 live inbox 投递", "开启（实验性）"]) {
      assert.equal(i18n.tr(legacy), legacy, `removed copy still has an English translation: ${legacy}`);
    }
  } finally {
    i18n.applyLocale("zh-CN");
  }
});

test("round card reports uncached turn input and isolates it from session context metrics", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderAgentTurnCard} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")));
  const html = renderAgentTurnCard({
    task: {id: "task-1", project_id: "project-1", workspace_id: "workspace-1", title: "Task", original_request: "", current_goal: "", status: "active", isolation: "inplace", collaboration_mode: "single", max_agents: 1, knowledge_policy: "inherit", skill_ids: [], total_tokens: 0, created_at: "", updated_at: ""},
    latest_round: {id: "round-1", task_id: "task-1", sequence: 2, status: "running", created_at: ""},
    agents: [],
    turns: [{
      id: "turn-1", task_id: "task-1", round_id: "round-1", agent_id: "main", sequence: 2,
      generation: 1, attempt: 1, status: "running", instruction: "", prompt_chars: 0,
      context_window: 258400, usage: {input_tokens: 1200, cached_input_tokens: 800, output_tokens: 6200, context_tokens: 128592},
      created_at: "",
    }],
    event_cursor: 0,
    server_time_ms: 0,
  }, "live", {input_tokens: 39_700_000, output_tokens: 2_800_000});
  assert.match(html, /<small>本轮输入<\/small><strong>400<\/strong>/);
  assert.match(html, /<small>本轮输出<\/small><strong>6\.2K<\/strong>/);
  assert.match(html, /<small>当前上下文<\/small><strong>128\.6K \/ 258\.4K<\/strong>/);
  assert.doesNotMatch(html, /<small>Turn Cache<\/small>/);
  assert.doesNotMatch(html, /39\.7M|2\.8M/);
});

test("round summary shows the backend activity and collapses terminal rounds", async () => {
  const root = resolve(import.meta.dirname, "..");
  const taskAgentsURL = pathToFileURL(resolve(root, "build", "task_agents.js"));
  const {renderAgentTurnCard} = await import(taskAgentsURL);
  // build-web.mjs rewrites task_agents' i18n import to the versioned URL, so
  // the card translates through that instance. Importing the bare i18n.js
  // here would create a second instance and applyLocale would never reach it.
  const agentSource = await readFile(resolve(root, "build", "task_agents.js"), "utf8");
  const i18nImport = agentSource.match(/from "\.\/(i18n\.js\?v=[^"]+)"/)?.[1];
  assert.ok(i18nImport, "task_agents.js must import the versioned i18n singleton");
  const base = {
    task: {id: "task-1", project_id: "project-1", workspace_id: "workspace-1", title: "Task", original_request: "", current_goal: "", status: "active", isolation: "inplace", collaboration_mode: "single", max_agents: 1, knowledge_policy: "inherit", skill_ids: [], total_tokens: 0, created_at: "", updated_at: ""},
    latest_round: {id: "round-1", task_id: "task-1", sequence: 2, status: "running", created_at: "", started_at_ms: Date.now() - 30000},
    agents: [],
    turns: [{
      id: "turn-1", task_id: "task-1", round_id: "round-1", agent_id: "main", sequence: 2,
      generation: 1, attempt: 1, status: "running", instruction: "", prompt_chars: 0,
      context_window: 258400, usage: {}, created_at: "",
    }],
    event_cursor: 0,
    server_time_ms: 0,
  };
  const activity = phase => ({
    phase, tool_name: "Read", since_ms: 0, elapsed_ms: 12000,
    attempt: 1, round_id: "round-1", turn_id: "turn-1", agent_id: "main",
  });
  const running = phase => renderAgentTurnCard({...base, activity: activity(phase)}, "live");

  const tool = running("tool");
  assert.match(tool, /role="status" aria-live="polite"/);
  assert.match(tool, /data-round-event="tool"/);
  assert.match(tool, /<span class="round-activity-text">Read<\/span>/);
  assert.doesNotMatch(tool, /正在调用工具/);
  // A blank tool name falls back to the short generic noun.
  const toolFallback = renderAgentTurnCard({...base, activity: {...activity("tool"), tool_name: "   "}}, "live");
  assert.match(toolFallback, /<span class="round-activity-text">工具<\/span>/);
  assert.doesNotMatch(toolFallback, /正在调用工具/);
  assert.match(tool, /data-round-time="step" data-live-elapsed-ms="12000"/);
  assert.match(tool, /data-round-time="total" data-live-elapsed-ms="\d+" data-live-synced-at="[\d.]+" data-live-running="true"/);
  // The live region contains the event word only; both clocks live outside it.
  const liveRegion = tool.match(/<span class="round-activity"[^>]*>(.*?)<\/span><span class="round-summary-sep">/s)?.[1] || "";
  assert.match(liveRegion, /Read/);
  assert.doesNotMatch(liveRegion, /data-round-time|\d+s|<time/);
  assert.match(tool, /<details>/);

  const labels = new Map([
    ["queued", "排队等待"],
    ["preparing", "正在准备"],
    ["session_wake", "正在唤醒 Session"],
    ["thinking", "正在思考"],
    ["tool", "Read"],
    ["waiting_backend", "等待 Read 退出"],
    ["retrying", "重试中"],
    ["finalizing", "正在整理结果"],
  ]);
  for (const [phase, label] of labels) {
    const html = running(phase);
    assert.match(html, new RegExp(`data-round-event="${phase}"`), `${phase} event kind`);
    assert.ok(html.includes(`<span class="round-activity-text">${label}</span>`), `${phase} label: ${html}`);
    assert.match(html, /data-round-time="step"/, `${phase} step clock`);
    assert.match(html, /data-round-time="total"/, `${phase} total clock`);
    if (phase !== "tool" && phase !== "waiting_backend") assert.doesNotMatch(html, /Read/, `${phase} rendered the tool name`);
  }
  // task-1098: a stall without an open tool keeps the generic backend label;
  // with one, it names the command that has not exited.
  const stalledNoTool = renderAgentTurnCard({...base, activity: {...activity("waiting_backend"), tool_name: ""}}, "live");
  assert.ok(stalledNoTool.includes(`<span class="round-activity-text">等待 Backend 响应</span>`), stalledNoTool);

  const done = renderAgentTurnCard({...base,
    latest_round: {...base.latest_round, status: "completed", started_at_ms: 1000, finished_at_ms: 61000},
    turns: [{...base.turns[0], status: "succeeded", finished_at_ms: 20000}],
    activity: {phase: "done", elapsed_ms: 0, attempt: 1, round_id: "round-1", turn_id: "turn-1", agent_id: "main"},
  }, "live");
  assert.match(done, /Turn 2 · <span class="round-summary-phase">完成<span class="round-summary-sep">·<\/span><time class="round-total-time" data-round-time="total">01:00<\/time>/);
  assert.doesNotMatch(done, /role="status"/);
  assert.doesNotMatch(done, /data-round-time="step"/);
  assert.match(done, /<details>/);

  const failed = renderAgentTurnCard({...base,
    latest_round: {...base.latest_round, status: "failed", started_at_ms: 1000, finished_at_ms: 61000},
    turns: [{...base.turns[0], status: "failed", error: "backend exploded"}],
    activity: {phase: "failed", elapsed_ms: 0, attempt: 1, round_id: "round-1", turn_id: "turn-1", agent_id: "main"},
  }, "live");
  assert.match(failed, /Turn 2 · <span class="round-summary-phase">失败<span class="round-summary-sep">·<\/span><time class="round-total-time" data-round-time="total">01:00<\/time>/);
  assert.doesNotMatch(failed, /role="status"/);
  assert.match(failed, /backend exploded/);

  const i18n = await import(new URL(`./${i18nImport}`, taskAgentsURL).href);
  i18n.applyLocale("en-US");
  try {
    const english = renderAgentTurnCard({...base, activity: activity("tool")}, "live");
    assert.match(english, /<span class="round-activity-text">Read<\/span>/);
    assert.doesNotMatch(english, /Calling tool/);
    const englishFallback = renderAgentTurnCard({...base, activity: {...activity("tool"), tool_name: ""}}, "live");
    assert.match(englishFallback, /<span class="round-activity-text">Tool<\/span>/);
    assert.match(renderAgentTurnCard({...base, activity: activity("waiting_backend")}, "live"), /Waiting for Read to exit/);
    assert.match(renderAgentTurnCard({...base, activity: {...activity("waiting_backend"), tool_name: ""}}, "live"), /Waiting for backend/);
  } finally {
    i18n.applyLocale("zh-CN");
  }
});


test("codex accounts render both windows for the Codex quota", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderCodexAccounts} = await import(pathToFileURL(resolve(root, "build", "codex_accounts.js")));
  const html = renderCodexAccounts([{
    id: "account-1",
    label: "工作账号",
    email: "user@example.com",
    plan_type: "pro",
    status: "ready",
    proxy_enabled: true,
    credential_configured: true,
    usage_updated_at: "2026-09-04T09:00:00Z",
    usage: {
      rate_limits: [{
        id: "codex",
        name: "Codex",
        allowed: true,
        limit_reached: false,
        primary_window: {used_percent: 13, limit_window_seconds: 604800, reset_at: 1789099897},
        secondary_window: {used_percent: 68, limit_window_seconds: 18000, reset_at: 1789099997},
      }, {
        id: "spark",
        name: "GPT-5.3-Codex-Spark",
        allowed: true,
        limit_reached: false,
        primary_window: {used_percent: 0, limit_window_seconds: 18000, reset_at: 1789099897},
      }],
      credits: {has_credits: false, unlimited: false, overage_limit_reached: false},
      reset_credits_available: 1,
    },
    created_at: "2026-09-04T09:00:00Z",
    updated_at: "2026-09-04T09:00:00Z",
  }]);
  assert.match(html, /user@example\.com/);
  assert.match(html, /重置券 1/);
  assert.match(html, /周额度/);
  assert.match(html, /87% 剩余/);
  assert.match(html, /5 小时额度[\s\S]*32% 剩余/);
  assert.match(html, /重置/);
  assert.doesNotMatch(html, /GPT-5\.3-Codex-Spark/);
  assert.doesNotMatch(html, /codex-quota-item/);

  const monthly = renderCodexAccounts([{
    id: "account-2", label: "", email: "free@example.com", plan_type: "free", status: "ready",
    proxy_enabled: true, credential_configured: true,
    usage: {
      rate_limits: [{id: "codex", name: "Codex", allowed: true, limit_reached: false,
        primary_window: {used_percent: 0, limit_window_seconds: 2592000, reset_at: 1791106835}}],
      credits: {has_credits: false, unlimited: false, overage_limit_reached: false},
    },
    created_at: "2026-09-04T09:00:00Z", updated_at: "2026-09-04T09:00:00Z",
  }]);
  assert.match(monthly, /月额度/);
  assert.match(monthly, /100% 剩余/);
  assert.doesNotMatch(monthly, /暂不可用/);
});

test("agy runtime picker preserves account choice and defaults to the host login", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {runtimeFieldsHTML} = await import(pathToFileURL(resolve(root, "build", "runtime_picker.js")));
  const {renderAgyAccounts} = await import(pathToFileURL(resolve(root, "build", "agy_accounts.js")));
  const agyAccounts = [{
    id: "agy-ready", label: "<Work>", email: "owner@example.test", credential_configured: true,
  }, {
    id: "agy-missing", label: "Unavailable", email: "missing@example.test", credential_configured: false,
  }];
  const render = (selection) => runtimeFieldsHTML("task", [], [], selection, "", {agyAccounts});
  const managed = render({backend: "agy", agy_account_id: "agy-ready", wire_model: "default"});
  assert.match(managed, /name="account_choice" id="task-account" data-source="agy_native" required/);
  assert.match(managed, /value="managed:agy-ready" selected>&lt;Work&gt; · owner@example\.test/);
  assert.match(managed, /value="managed:agy-missing"\s+disabled/);
  assert.match(render({backend: "agy"}), /id="task-account"[^>]*><option value="workspace" selected>/);
  assert.match(managed, /选择工作区默认登录时会自动检测/);
  assert.match(render({backend: "codex"}), /id="task-agy-native-fields"[^>]*hidden/);
  assert.match(render({backend: "codex"}), /id="task-account" data-source="" disabled/);
  const panel = renderAgyAccounts(agyAccounts);
  const identified = renderAgyAccounts([{...agyAccounts[0], id: "agy-account_0123456789ab12345678"}]);
  assert.match(identified, /ID …12345678<\/small>/);
  assert.match(panel, /data-delete-agy-account="agy-ready"/);
  assert.match(panel, /id="add-agy-account"/);
  assert.match(panel, /id="agy-account-dialog"/);
  assert.match(panel, /id="import-local-agy-account"/);
});

test("runtime picker separates Env and Official Codex models", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {resolveReasoningEffort, runtimeFieldsHTML} = await import(pathToFileURL(resolve(root, "build", "runtime_picker.js")));
  assert.equal(resolveReasoningEffort(["low", "medium", "high"], "high", "low", false), "high");
  assert.equal(resolveReasoningEffort(["low", "medium", "high"], "high", "low", true), "low");
  assert.equal(resolveReasoningEffort(["low", "medium", "high"], "", "low", false), "low");
  const html = runtimeFieldsHTML("task", [{
    id: "model-env", display_name: "Env Model", provider_id: "gateway", provider_name: "Gateway A", source: "provider",
    backend: "codex", wire_model: "env-model", created_at: "", updated_at: "",
  }], [{
    id: "account-1", label: "Work", status: "ready", proxy_enabled: true,
    credential_configured: true, available_models: [{wire_model: "gpt-5.6-sol", display_name: "GPT-5.6-Sol"}],
    usage: {rate_limits: [{id: "codex", name: "Codex", allowed: true, limit_reached: false,
      primary_window: {used_percent: 13, limit_window_seconds: 604800}}],
      credits: {has_credits: false, unlimited: false, overage_limit_reached: false}},
    created_at: "", updated_at: "",
  }], {
    backend: "codex", model_source: "official", codex_account_id: "account-1", wire_model: "gpt-5.6-sol",
  });
  assert.match(html, /id="task-backend" required aria-describedby="task-backend-error"/);
  assert.match(html, /id="task-backend-error" role="alert" hidden><\/div>/);
  assert.match(html, /name="model_source"/);
  assert.match(html, /value="env"/);
  assert.match(html, /value="official" selected/);
  assert.match(html, /name="account_choice" id="task-account" data-source="official" required/);
  assert.match(html, /value="managed:account-1" selected/);
  assert.match(html, /id="task-codex-workspace-help" hidden/);
  assert.match(html, /name="wire_model"/);
  assert.match(html, /value="gpt-5\.6-sol" selected/);
  assert.match(html, /Env Model/);
  assert.match(html, /<optgroup label="Gateway A">/);
  assert.match(html, /Work · 周额度已用 13%/);
  assert.match(html, /name="model_id"[^>]*disabled/);
  assert.match(html, /name="wire_model"[^>]*required/);
  assert.match(html, /name="stream_idle_timeout_seconds"[^>]*value="300"/);
  assert.match(html, /name="stream_max_retries"[^>]*value="5"/);
  assert.match(html, /Codex 官方账号使用 CLI 默认的流超时与重试参数/);
  const newTaskHTML = runtimeFieldsHTML("new-task", [{
    id: "model-env", display_name: "Env Model", provider_id: "gateway", source: "provider",
    backend: "codex", wire_model: "env-model", created_at: "", updated_at: "",
  }], []);
  assert.match(newTaskHTML, /name="stream_idle_timeout_seconds"[^>]*value="120"/);
  assert.match(newTaskHTML, /name="stream_max_retries"[^>]*value="2"/);
  const nativeHTML = runtimeFieldsHTML("native", [], [], {
    backend: "claude", model_source: "claude_native", wire_model: "sonnet",
  });
  assert.match(nativeHTML, /value="claude_native" selected/);
  assert.match(nativeHTML, /id="native-claude-native-model"/);
  assert.match(nativeHTML, /value="sonnet" selected/);
  assert.match(nativeHTML, /选择工作区默认登录时会自动检测/);
  assert.match(nativeHTML, /claude_native/);
  const dshHTML = runtimeFieldsHTML("dsh", [{
    id: "model-dsh", display_name: "DSH Model", provider_id: "gateway", provider_name: "Gateway A",
    source: "provider", backend: "dsh", wire_model: "dsh-model", created_at: "", updated_at: "",
  }], [], {backend: "dsh", model_source: "env", model_id: "model-dsh"});
  assert.match(dshHTML, />DeepSeek Harness<\/option>/);
  assert.match(dshHTML, /value="model-dsh" selected/);
  assert.doesNotMatch(dshHTML, /value="official"/);
  assert.match(dshHTML, /id="dsh-codex-stream-settings"[^>]*hidden/);
});

test("knowledge review shows one proposal at a time with source, confidence, and body", async () => {
  const root = resolve(import.meta.dirname, "..");
  const module = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const context = {
    projects: [{id: "project-1", name: "AHA2"}],
    workspaces: [],
    knowledge: [],
    libraries: [],
    proposals: [
      {id: "newer", entry_id: "", base_revision: 0, status: "pending", review_mode: "manual", title: "Newer proposal", body: "NEWER_BODY", scope: "project", project_id: "project-1", source_task_id: "task-newer", created_at: "2026-09-07T10:00:00Z", proposed: {confidence: .82}},
      {id: "older", entry_id: "", base_revision: 0, status: "pending", review_mode: "auto", title: "Older proposal", body: "OLDER_BODY", scope: "global", created_at: "2026-09-07T09:00:00Z", proposed: {confidence: .64}},
    ],
    reviewSettings: {auto_approve: true},
    refreshData: async () => {}, render: () => {}, setMessage: () => {},
  };
  const html = module.renderKnowledgeReviewPage(context);
  assert.match(html, /第 1 \/ 2 条/);
  assert.match(html, /Newer proposal/);
  assert.match(html, /NEWER_BODY/);
  assert.match(html, /82%/);
  assert.match(html, /task-newer/);
  assert.match(html, /AHA2/);
  assert.match(html, /data-knowledge-proposal-approve="newer"/);
  assert.match(html, /data-knowledge-proposal-reject="newer"/);
  assert.doesNotMatch(html, /Older proposal|OLDER_BODY/);
  assert.doesNotMatch(html, /data-knowledge-proposal-approve="older"/);
  assert.match(html, /data-knowledge-review-next/);
  assert.match(html, /data-knowledge-review-prev[^>]*disabled/);
  assert.match(html, /data-knowledge-auto-review[^>]*checked/);
  assert.match(html, /新提案将自动批准/);
  assert.doesNotMatch(html, /data-skill-new|data-knowledge-edit=/);
  // Diff revisions show old/new lines instead of the full document.
  const queue = module.knowledgeReviewQueue(context.proposals, [], context.projects);
  assert.equal(queue.length, 2);
  assert.equal(queue[0].key, "proposal:newer");
  assert.equal(queue[0].confidenceLabel, "82%");
});

test("knowledge review queue folds legacy candidates into the same one-at-a-time flow", async () => {
  const root = resolve(import.meta.dirname, "..");
  const module = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const queue = module.knowledgeReviewQueue([], [
    {id: "legacy", scope: "global", status: "candidate", is_index: false, title: "Legacy", body: "Legacy body", confidence: .5, updated_at: "2026-09-01T00:00:00Z"},
    {id: "index", scope: "global", status: "candidate", is_index: true, title: "Index", body: "", updated_at: "2026-09-02T00:00:00Z"},
  ]);
  assert.equal(queue.length, 1);
  assert.equal(queue[0].kind, "legacy");
  assert.equal(queue[0].entry.id, "legacy");
  assert.equal(queue[0].confidenceLabel, "50%");
});

test("message send clears draft state before awaiting the request", async () => {
  const root = resolve(import.meta.dirname, "..");
  const script = await readFile(resolve(root, "build", "app.js"), "utf8");
  const clearAt = script.indexOf("clearTaskDraft(state.taskDraftStore, taskID, agentID)");
  const sendAt = script.indexOf("await api.agentMessage(taskID, agentID");
  const acceptedAt = script.indexOf("accepted = true", sendAt);
  const refreshAt = script.indexOf("await refreshTaskRuntime(taskID)", sendAt);
  assert.ok(clearAt >= 0 && sendAt > clearAt);
  assert.ok(acceptedAt > sendAt && refreshAt > acceptedAt);
  assert.match(script, /messageSubmitPending = true/);
  // The clear is scoped to the Task that sent the message, not to whatever
  // Task happens to be open when a request settles.
  assert.match(script, /state\.taskDraftStore = clearTaskDraft\(state\.taskDraftStore, taskID, agentID\)/);
  // A failed send restores the Task that owned the request even after the
  // owner has already switched away; only the visible composer is conditional.
  assert.match(script, /if \(!accepted\) \{/);
  assert.match(script, /state\.taskDraftStore = writeTaskDraft\(state\.taskDraftStore, taskID, agentID, \{\s*text: content,\s*attachments\s*\}\)/);
  assert.match(script, /if \(state\.selectedTask\?\.task\.id === taskID && state\.selectedTaskAgent === agentID\) \{/);
  assert.match(script, /消息已发送，但刷新失败/);
  assert.match(script, /finally\s*\{\s*messageSubmitPending = false/);
});

test("pending knowledge libraries fit mobile width", async () => {
  const root = resolve(import.meta.dirname, "..");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  assert.match(styles, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.knowledge-library-grid \{[^}]*grid-template-columns:\s*minmax\(0,1fr\);[^}]*overflow:\s*hidden/);
  assert.match(styles, /\.knowledge-library-card > footer label \{[^}]*grid-template-columns:\s*1fr;[^}]*white-space:\s*normal/);
  assert.match(styles, /\.knowledge-library-card > footer button \{[^}]*width:\s*100%/);
});

test("conversation renders agent config, channel outreach, and turn duration cards", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderConversationList} = await import(pathToFileURL(resolve(root, "build", "conversation_ui.js")));
  const items = [{
    sequence: 1, id: "config-1", task_id: "task-1", agent_id: "aha", stream_agent_id: "main",
    category: "update", kind: "agent_config_updated", summary: "main 配置已更新",
    payload: {backend: "codex", model_source: "env", model_name: "GPT-5.6", reasoning_effort: "high",
      filesystem: "workspace-write", approval: "never", proxy_enabled: true},
    created_at: "2026-09-04T09:00:00Z",
  }, {
    sequence: 2, id: "duration-1", task_id: "task-1", agent_id: "aha", stream_agent_id: "main",
    category: "update", kind: "turn_duration", summary: "Turn 1 已结束",
    payload: {turn_sequence: 1, status: "succeeded", elapsed_ms: 5200, queue_duration_ms: 100,
      prepare_duration_ms: 600, run_duration_ms: 4500},
    created_at: "2026-09-04T09:00:05Z",
  }, {
    sequence: 3, id: "outreach-1", task_id: "task-1", agent_id: "aha", stream_agent_id: "main",
    category: "update", kind: "agent_channel_outreach", summary: "AHA 已主动路由阻塞协调消息",
    payload: {
      purpose: "blocker", message: "接口字段需要确认 <script>",
      delivery_state: "pending", channel: {display_name: "AHA-TEST"},
      recipients: [{display_name: "张三", collaboration_role: "APP"}, {display_name: "WORK-AHA", is_bot: true}],
    },
    created_at: "2026-09-04T09:00:03Z",
  }, {
    sequence: 4, id: "collaboration-result-1", task_id: "task-1", agent_id: "sub-001",
    stream_agent_id: "main", from_agent_id: "sub-001", to_agent_id: "main",
    route_kind: "collaboration_result", category: "update", kind: "collaboration_result_routed",
    summary: "sub-001 [succeeded, attempt 1]\\nstore verification passed",
    payload: {batch_id: "collaboration_batch_1", child_turn_id: "turn-sub-1", status: "succeeded"},
    created_at: "2026-09-04T09:00:04Z",
  }, {
    sequence: 5, id: "channel-reply-1", task_id: "task-1", agent_id: "aha",
    stream_agent_id: "main", from_agent_id: "aha", to_agent_id: "main",
    route_kind: "channel_reply", category: "update", kind: "agent_channel_reply",
    summary: "AHA 已回复渠道消息：早上好",
    payload: {
      inbound_receipt_id: "channel_inbox_1", delivery_state: "delivered",
      message: "早上好\n这是渠道回复内容",
      channel: {display_name: "团队飞书", instance_name: "飞书", endpoint_kind: "assistant_dm"},
      recipient: {display_name: "Owner", is_bot: false},
    },
    created_at: "2026-09-04T09:00:05Z",
  }, {
    sequence: 6, id: "channel-status-replied-1", task_id: "task-1", agent_id: "aha",
    stream_agent_id: "main", from_agent_id: "aha", to_agent_id: "main",
    route_kind: "channel_route", category: "update", kind: "agent_channel_route",
    summary: "AHA 渠道回复已生成",
    payload: {
      status_card: true, message_status: "replied", status_reason: "",
      inbound_receipt_id: "channel_inbox_1", delivery_state: "delivered",
      inbound_message: "测试消息", reply_message: "早上好\n这是渠道回复内容",
      channel: {display_name: "团队飞书", endpoint_kind: "assistant_dm"},
      actor: {display_name: "Owner", is_bot: false},
    },
    created_at: "2026-09-04T09:00:06Z",
  }, {
    sequence: 7, id: "channel-status-1", task_id: "task-1", agent_id: "aha",
    stream_agent_id: "main", from_agent_id: "aha", to_agent_id: "main",
    route_kind: "channel_route", category: "update", kind: "agent_channel_route",
    summary: "AHA 已处理并选择不回复",
    payload: {
      status_card: true, message_status: "not_replied", status_reason: "reply_decision_end",
      status_reason_text: "这是群聊里的玩笑，没有需要处理的请求 <script>alert(1)</script>",
      inbound_receipt_id: "channel_inbox_2", message: "收到，本轮无需继续",
      channel: {display_name: "团队飞书", endpoint_kind: "group_digital_human"},
      actor: {display_name: "联调机器人", is_bot: true},
    },
    created_at: "2026-09-04T09:00:07Z",
  }, {
    sequence: 8, id: "channel-status-missing-decision", task_id: "task-1", agent_id: "aha",
    stream_agent_id: "main", from_agent_id: "aha", to_agent_id: "main",
    route_kind: "channel_route", category: "update", kind: "agent_channel_route",
    summary: "AHA 未提交渠道回复或无需回复决策",
    payload: {
      status_card: true, message_status: "not_replied", status_reason: "no_channel_reply",
      inbound_receipt_id: "channel_inbox_3", inbound_message: "你好",
      channel: {display_name: "团队飞书", endpoint_kind: "assistant_dm"},
      actor: {display_name: "Owner", is_bot: false},
    },
    created_at: "2026-09-04T09:00:08Z",
  }];
  const html = renderConversationList(items, null, false);
  assert.match(html, /Agent 配置更新/);
  assert.match(html, /GPT-5\.6/);
  assert.match(html, /Turn 1 耗时/);
  assert.match(html, /5s/);
  assert.match(html, /AHA 主动路由/);
  assert.match(html, /阻塞协调/);
  assert.match(html, /WORK-AHA/);
  assert.match(html, /已排队/);
  assert.match(html, /接口字段需要确认 &lt;script&gt;/);
  assert.match(html, /sub-001/);
  assert.match(html, /store verification passed/);
  assert.doesNotMatch(html, /aha-channel-reply-card/);
  assert.equal((html.match(/AHA 渠道消息/g) || []).length, 3);
  assert.match(html, /团队飞书/);
  assert.match(html, /这是渠道回复内容/);
  assert.match(html, /已回复/);
  assert.match(html, /aha-channel-status-card/);
  assert.doesNotMatch(html, /AHA 渠道状态/);
  assert.match(html, /这是群聊里的玩笑，没有需要处理的请求 &lt;script&gt;alert\(1\)&lt;\/script&gt;/);
  assert.doesNotMatch(html, /没有需要处理的请求 <script>/);
  assert.match(html, /无需回复/);
  assert.match(html, /模型结束本轮时未提交渠道回复或无需回复决策/);
  assert.match(html, /未回复/);
  assert.match(html, /agent-routed-message/);
  assert.doesNotMatch(html, /接口字段需要确认 <script>/);
});

test("channel route cards map provider acceptance without claiming read receipts", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderConversationWithOrchestration} = await import(pathToFileURL(resolve(root, "build", "task_agents.js")));
  const render = (kind, payload) => renderConversationWithOrchestration([{
    sequence: 1, id: "card-1", task_id: "task-1", agent_id: "aha", stream_agent_id: "main",
    category: "update", kind, summary: "渠道消息",
    payload: {inbound_receipt_id: "receipt-1", channel: {display_name: "团队飞书"}, ...payload},
    created_at: "2026-11-04T09:00:00Z",
  }], null, () => "");
  const status = payload => render("agent_channel_route", {status_card: true, message_status: "replied", reply_message: "测试回复", ...payload});

  assert.match(status({delivery_state: "pending"}), /回复已排队/);
  assert.match(status({delivery_state: "leased"}), /回复发送中/);
  assert.match(status({delivery_state: "mention_unavailable"}), /@ 对象不可用，未发送/);
  assert.match(status({delivery_state: "attachment_failed"}), /正文，部分或全部附件未发出/);
  assert.match(status({delivery_state: "attachment_pending"}), /附件发送中/);
  assert.match(status({delivery_state: "attachment_unknown"}), /附件结果未知/);
  assert.doesNotMatch(status({delivery_state: "delivery_unknown"}), /已回复|重放/);
  const accepted = status({delivery_state: "provider_accepted"});
  assert.match(accepted, /已回复（飞书已接受）/);
  assert.doesNotMatch(accepted, /已读|已接收/);
  assert.match(status({delivery_state: "delivered"}), /已回复（飞书已接受）/);
  const failed = status({delivery_state: "failed"});
  assert.match(failed, /回复发送失败/);
  assert.doesNotMatch(failed, /已回复：/);
  assert.match(failed, /回复内容：/);
  assert.match(status({delivery_state: "dead_letter"}), /回复投递失败（待重放）/);
  // Replay only enqueues a new generation; it must not claim it was delivered.
  assert.match(status({delivery_state: "replayed"}), /回复已重新排队/);
  assert.doesNotMatch(status({delivery_state: "replayed"}), /已重新投递/);
  assert.doesNotMatch(status({delivery_state: "failed"}), /已回复/);

  // Non-status route and outreach cards use the same delivery labels.
  assert.match(render("agent_channel_outreach", {delivery_state: "leased", message: "协调"}), /发送中/);
  assert.match(render("agent_channel_outreach", {purpose: "owner_request", message: "发报告"}), /按 Owner 要求发送/);
  assert.match(render("agent_channel_outreach", {purpose: "blocker", message: "协调"}), /阻塞协调/);
  assert.match(render("agent_channel_route", {delivery_state: "provider_accepted"}), /飞书已接受/);
  assert.match(render("agent_channel_route", {delivery_state: "replayed"}), /已重新排队/);
  assert.doesNotMatch(render("agent_channel_route", {delivery_state: "provider_accepted"}), /已读|已接收/);
});

test("stalled turns explain that backend streaming is silent", async () => {
  const root = resolve(import.meta.dirname, "..");
  const agents = await readFile(resolve(root, "build", "task_agents.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  assert.match(agents, /等待 Backend 流事件/);
  assert.match(agents, /模型推理、网络重连或上游排队/);
  assert.match(styles, /\.turn-stalled-note/);
});

test("conversation replaces irrecoverable legacy progress mojibake", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderConversationList} = await import(pathToFileURL(resolve(root, "build", "conversation_ui.js")));
  const html = renderConversationList([{
    id: "broken-update", task_id: "task-1", agent_id: "main", category: "update", kind: "agent_progress",
    summary: "???????????? v0.4.3 ??????", created_at: "2026-09-06T09:00:00Z",
  }], null, false);
  assert.match(html, /该历史进度消息在旧版中发生编码损坏，原文无法恢复/);
  assert.doesNotMatch(html, /\?{6,}/);
});

test("hardware terminal accepts WebView Blob binary frames", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {terminalFrameBytes} = await import(pathToFileURL(resolve(root, "build", "hardware_terminal.js")));
  const expected = new Uint8Array([0x1b, 0x5b, 0x33, 0x32, 0x6d]);
  assert.deepEqual(await terminalFrameBytes(expected.buffer), expected);
  assert.deepEqual(await terminalFrameBytes(new Blob([expected])), expected);
});

test("message collapse uses Unicode character count", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderConversationList} = await import(pathToFileURL(resolve(root, "build", "conversation_ui.js")));
  const item = summary => ({
    id: "message-1",
    task_id: "task-1",
    agent_id: "main",
    stream_agent_id: "main",
    category: "chat",
    kind: "agent_message",
    summary,
    created_at: "2026-09-03T00:00:00Z",
  });
  const manyLines = Array.from({length: 400}, () => "x").join("\n");
  assert.doesNotMatch(renderConversationList([item(manyLines)], null, false), /data-toggle-message/);
  assert.doesNotMatch(renderConversationList([item("😀".repeat(500))], null, false), /data-toggle-message/);
  assert.match(renderConversationList([item("字".repeat(901))], null, false), /data-toggle-message/);
});

test("tool events render as message bubbles", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderConversationList} = await import(pathToFileURL(resolve(root, "build", "conversation_ui.js")));
  const html = renderConversationList([{
    sequence: 1,
    id: "tool-1",
    task_id: "task-1",
    agent_id: "main",
    stream_agent_id: "main",
    category: "tool",
    kind: "agent_command_finished",
    summary: "go test ./...",
    payload: {output_tail: "ok"},
    created_at: "2026-09-03T00:00:00Z",
  }], null, false);
  assert.match(html, /class="message agent\s+agent-tool-message/);
  assert.match(html, />工具</);
  assert.match(html, /message-output/);
  assert.match(html, /\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}/);
  assert.doesNotMatch(html, /conversation-event/);
});

test("tool lifecycle events render as one completed message", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {coalesceToolConversationItems, renderConversationList} = await import(pathToFileURL(resolve(root, "build", "conversation_ui.js")));
  const base = {
    task_id: "task-1", turn_id: "turn-42", agent_id: "main", stream_agent_id: "main", category: "tool",
    summary: "go test ./...", created_at: "2026-09-03T00:00:00Z",
  };
  const current = coalesceToolConversationItems([
    {...base, sequence: 1, id: "tool-start", kind: "agent_command_started", payload: {tool_call_id: "call-1", status: "in_progress"}},
    {...base, sequence: 2, id: "tool-finish", kind: "agent_command_finished", payload: {tool_call_id: "call-1", status: "completed", output_tail: "ok"}},
  ]);
  assert.equal(current.length, 1);
  assert.equal(current[0].kind, "agent_command_finished");
  assert.equal(current[0].payload.output_tail, "ok");

  const claude = coalesceToolConversationItems([
    {...base, sequence: 1, id: "claude-start", kind: "agent_command_started", summary: "Read", payload: {tool_use_id: "use-1", tool_name: "Read"}},
    {...base, sequence: 2, id: "claude-finish", kind: "agent_command_finished", summary: "agent_command_finished", payload: {tool_use_id: "use-1", output_tail: "file"}},
  ]);
  assert.equal(claude.length, 1);
  assert.equal(claude[0].summary, "Read");

  const historical = renderConversationList([
    {...base, sequence: 3, id: "legacy-start", kind: "agent_command_started", payload: {command: "go test ./..."}},
    {...base, sequence: 4, id: "legacy-finish", kind: "agent_command_finished", payload: {command: "go test ./...", output_tail: "passed"}},
  ], null, false);
  assert.equal((historical.match(/agent-tool-message/g) || []).length, 1);
  assert.match(historical, /passed/);
});

test("hardware SSH requires explicit host fingerprint trust", async () => {
  const root = resolve(import.meta.dirname, "..");
  const panel = await readFile(resolve(root, "build", "hardware_panel.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  assert.match(panel, /ssh_host_key_unknown/);
  assert.match(panel, /SHA256 指纹/);
  assert.match(panel, /window\.confirm/);
  assert.match(panel, /trustHardwareHostKey/);
  assert.match(api, /host-key\/trust/);
});

test("conversation renders uploaded images and downloadable files", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderConversationList} = await import(pathToFileURL(resolve(root, "build", "conversation_ui.js")));
  const html = renderConversationList([{
    id: "message-attachment", task_id: "task-1", agent_id: "owner", category: "chat", kind: "user_message",
    summary: "See attachments", created_at: "2026-09-05T00:00:00Z",
    payload: {attachments: [
      {id: "image-1", name: "screen.png", media_type: "image/png", size: 1024},
      {id: "file-1", name: "notes.txt", media_type: "text/plain", size: 200},
    ]},
  }], null, false);
  assert.match(html, /class="message-image"/);
  assert.doesNotMatch(html, /<a class="message-image"/);
  assert.match(html, /data-image-preview="\/api\/v1\/tasks\/task-1\/attachments\/image-1"/);
  assert.match(html, /tasks\/task-1\/attachments\/image-1/);
  assert.match(html, /id="image-preview-dialog"/);
  assert.match(html, /data-image-preview-download/);
  assert.match(html, /class="message-file"/);
  assert.match(html, /notes\.txt/);
});

test("global knowledge opens as a grouped tree and readable index document", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderKnowledgeDocumentWorkspace} = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const base = {scope: "global", status: "verified", confidence: .9, revision: 1, helped_count: 0, stale_count: 0, created_at: "", updated_at: "", sort_order: 0};
  const html = renderKnowledgeDocumentWorkspace([
      {...base, id: "root", is_index: true, type: "navigation", title: "Global index", slug: "index", body: "# Entry\nChoose a child."},
      {...base, id: "knowledge_global_general", parent_id: "root", is_index: false, type: "navigation", title: "通用知识", slug: "general", body: "Human-first reference."},
      {...base, id: "knowledge_global_agent_lessons", parent_id: "root", is_index: false, type: "navigation", title: "Agent 经验教训", slug: "agent-lessons", body: "Agent-first lessons."},
      {...base, id: "knowledge_global_agent_lessons_technical", parent_id: "knowledge_global_agent_lessons", is_index: false, type: "navigation", title: "技术诊断", slug: "technical-diagnostics", body: "Technical traps."},
      {...base, id: "knowledge_global_agent_lessons_behavior", parent_id: "knowledge_global_agent_lessons", is_index: false, type: "navigation", title: "行为教训", slug: "behavior-lessons", body: "Behavior corrections."},
      {...base, id: "child", parent_id: "knowledge_global_general", is_index: false, type: "practice", title: "Core architecture", slug: "core", body: "Child body"},
    ], "No global knowledge.", "global");
  assert.match(html, /knowledge-read-layout directory-open/);
  assert.match(html, /class="panel knowledge-directory"/);
  assert.match(html, /class="panel knowledge-reader"/);
  assert.match(html, /knowledge-tree-group/);
  assert.match(html, />系统索引</);
  assert.match(html, />导航</);
  assert.match(html, />实践</);
  assert.match(html, /data-knowledge-open="root"/);
  assert.match(html, /data-knowledge-open="knowledge_global_general"/);
  assert.match(html, /data-knowledge-open="knowledge_global_agent_lessons"/);
  assert.match(html, /data-knowledge-open="child"/);
  assert.doesNotMatch(html, /data-knowledge-toggle/);
  assert.match(html, />全局知识<\/button>/);
  assert.match(html, /<h1>Entry<\/h1>/);
  assert.match(html, /文档链接/);
  assert.match(html, /class="knowledge-index-links"/);
  assert.match(html, /class="knowledge-index-link" data-knowledge-open="knowledge_global_general">通用知识<\/button><span>：Human-first reference\.<\/span>/);
  assert.doesNotMatch(html, /knowledge-index-link" data-knowledge-open="child"/);
  assert.match(html, />新建<\/button>/);
  assert.match(html, /来源：/);
  assert.match(html, /已发布/);
  assert.doesNotMatch(html, />index(?:\.md)?</i);
  assert.doesNotMatch(html, />navigation</i);
  assert.doesNotMatch(html, />practice</i);
  assert.doesNotMatch(html, />verified</i);
  assert.doesNotMatch(html, />revision/i);

  const source = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  assert.match(source, /managedGlobalKnowledgeIDs/);
  assert.match(source, /globalTechnicalLessonsKnowledgeID/);
});

test("project navigation and project knowledge share the tree layout with full breadcrumbs", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {renderKnowledgeDocumentWorkspace} = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const base = {scope: "project", project_id: "project-1", status: "verified", confidence: .9, revision: 1, helped_count: 0, stale_count: 0, created_at: "", updated_at: "", sort_order: 0, is_index: false};
  const html = renderKnowledgeDocumentWorkspace([
    {...base, id: "intro", parent_id: "root", type: "navigation", title: "Project introduction", slug: "overview", body: "Introduction"},
    {...base, id: "modules", parent_id: "root", type: "practice", title: "modules", slug: "modules", body: "Index"},
    {...base, id: "camera", parent_id: "modules", type: "navigation", title: "Camera", slug: "camera", body: "Camera module"},
  ], "No navigation.", "project-navigation");
  assert.match(html, /knowledge-read-layout/);
  assert.match(html, /data-knowledge-open="intro"/);
  assert.match(html, /data-knowledge-open="modules"/);
  assert.match(html, /data-knowledge-open="camera"/);
  assert.match(html, /文档链接/);
  assert.match(html, /模块、代码路径、边界与关键流程/);
  assert.doesNotMatch(html, /knowledge-index-link" data-knowledge-open="camera"/);
  assert.match(html, />项目介绍</);
  assert.match(html, />模块索引</);
  assert.ok(html.indexOf('data-knowledge-open="intro"') < html.indexOf('knowledge-index-link" data-knowledge-open="modules"'));

  const projectHtml = renderKnowledgeDocumentWorkspace([
    {...base, id: "project-root", parent_id: "", type: "navigation", title: "Knowledge home", slug: "index", body: "Project index body", is_index: true},
    {...base, id: "practice", parent_id: "project-root", type: "practice", title: "Build guide", slug: "build-guide", body: "Build it"},
  ], "No project knowledge.", "project");
  assert.match(projectHtml, /Project index body/);
  assert.match(projectHtml, /data-knowledge-open="practice"/);
  assert.match(projectHtml, /文档链接/);
  assert.match(projectHtml, /Build it/);
  assert.match(projectHtml, /knowledge-read-layout/);

  const source = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  assert.match(source, /knowledgeBreadcrumbPath/);
  assert.match(source, /groupKnowledgeEntries/);
  assert.match(source, /knowledgeHomeBody/);
  assert.match(source, /knowledgeIndexSummary/);
  assert.doesNotMatch(source, /data-knowledge-search-open|data-knowledge-search-clear/);
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  assert.match(styles, /\.knowledge-read-layout \{[^}]*display:\s*grid/);
  assert.match(styles, /\.markdown-body \.knowledge-index-link \{[^}]*display:\s*inline/);
});

test("project settings owns the current project's libraries and bindings", async () => {
  const root = resolve(import.meta.dirname, "..");
  const module = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const workspace = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  for (const marker of ["data-knowledge-library-open", "data-knowledge-library-bind", "data-knowledge-library-unbind", "data-knowledge-library-delete", "data-knowledge-library-back"]) {
    assert.match(workspace, new RegExp(marker));
  }
  assert.match(workspace, /bound_project_id/);
  assert.match(workspace, /selectedLibraryID/);
  assert.match(workspace, /readOnly/);
  const html = module.renderKnowledgeProjectSettings({
    projects: [{id: "project-1", name: "AHA2"}],
    workspaces: [{id: "workspace-1", project_id: "project-1", name: "Native", locality: "local", transport: "native", root_path: "/repo", health: "ready"}],
    knowledge: [{id: "own", scope: "project", project_id: "project-1", title: "Own doc", body: "BODY_MUST_NOT_APPEAR", status: "verified", is_index: false}],
    libraries: [
      {id: "library-1", name: "Imported", description: "Docs", container_project_id: "container-1", knowledge_count: 3, skill_count: 1},
      {id: "library-2", name: "Bound library", description: "Bound docs", container_project_id: "container-2", bound_project_id: "project-1", binding_mode: "project", knowledge_count: 2, skill_count: 0},
    ],
    proposals: [], reviewSettings: {auto_approve: false},
    refreshData: async () => {}, render: () => {}, setMessage: () => {},
  });
  assert.match(html, /class="knowledge-settings"/);
  assert.match(html, /data-knowledge-settings-close/);
  assert.match(html, /id="knowledge-project-select"/);
  assert.match(html, /Workspace Bindings/);
  assert.match(html, /待绑定项目知识库/);
  assert.match(html, /data-knowledge-library-open="library-1"/);
  assert.match(html, /data-knowledge-library-bind="library-1"/);
  assert.match(html, /data-knowledge-library-unbind="library-2"/);
  assert.match(html, /data-knowledge-library-mode="library-1"/);
  assert.match(html, /项目设置/);
  assert.match(html, /data-project-knowledge-detach/);
  assert.match(html, /data-project-knowledge-delete/);
  assert.doesNotMatch(html, /BODY_MUST_NOT_APPEAR/);
  assert.doesNotMatch(html, /knowledge-document-body/);
  assert.doesNotMatch(html, /data-knowledge-mode=/);
  assert.match(api, /knowledge\/libraries/);
  assert.match(api, /bindKnowledgeLibrary/);
  assert.match(api, /unbindKnowledgeLibrary/);
  assert.match(api, /deleteKnowledgeLibrary/);
  assert.match(api, /detachProjectKnowledge/);
  assert.match(api, /deleteProjectKnowledge/);
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  assert.match(styles, /\.knowledge-library-card > footer \{[^}]*flex-wrap:\s*wrap/);
  assert.match(styles, /\.knowledge-library-card \{[^}]*grid-template-rows:\s*auto auto auto;[^}]*align-content:\s*start;[^}]*height:\s*auto/);
});

test("skills and project settings are separate sections with no document body", async () => {
  const root = resolve(import.meta.dirname, "..");
  const module = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const context = {
    projects: [{id: "project-1", name: "AHA2"}],
    workspaces: [{id: "workspace-1", project_id: "project-1", name: "Native", locality: "local", transport: "native", root_path: "/repo", health: "ready"}],
    knowledge: [{id: "doc", scope: "project", project_id: "project-1", title: "Document", body: "BODY_MUST_NOT_APPEAR", status: "verified", is_index: false}],
    libraries: [], proposals: [], reviewSettings: {auto_approve: false},
    refreshData: async () => {}, render: () => {}, setMessage: () => {},
  };
  const skillsHTML = module.renderKnowledgeSkillsPage(context);
  assert.equal((skillsHTML.match(/class="skill-card/g) || []).length, 0);
  // The Web skills page is read-only: no create, edit, delete or enabled toggle.
  assert.doesNotMatch(skillsHTML, /data-skill-new|data-skill-edit|data-skill-delete|data-skill-toggle/);
  assert.match(skillsHTML, /技能内容在 Web 只读/);
  assert.match(skillsHTML, /id="knowledge-skill-search"/);
  assert.doesNotMatch(skillsHTML, /knowledge-manage-tabs/);
  assert.doesNotMatch(skillsHTML, /BODY_MUST_NOT_APPEAR/);
  assert.doesNotMatch(skillsHTML, /knowledge-document-body/);
  assert.doesNotMatch(skillsHTML, /data-knowledge-project-settings/);
  const settingsHTML = module.renderKnowledgeProjectSettings(context);
  assert.match(settingsHTML, /Workspace Bindings/);
  assert.match(settingsHTML, /待绑定项目知识库/);
  assert.match(settingsHTML, /data-knowledge-settings-close/);
  assert.doesNotMatch(settingsHTML, /BODY_MUST_NOT_APPEAR/);
  assert.doesNotMatch(settingsHTML, /data-knowledge-proposal-approve/);
  assert.doesNotMatch(settingsHTML, /knowledge-manage-tabs/);
});

test("project knowledge keeps a merged view while exposing source labels and filters", async () => {
  const root = resolve(import.meta.dirname, "..");
  const module = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const sources = module.projectKnowledgeSources(
    {id: "project-1", name: "Project One"},
    [
      {id: "own-1", project_id: "project-1", is_index: false},
      {id: "own-index", project_id: "project-1", is_index: true},
      {id: "external-1", project_id: "library-1", bound_project_id: "project-1", is_index: false},
    ],
    [{id: "binding-1", container_project_id: "library-1", bound_project_id: "project-1", name: "Imported Library"}],
  );
  assert.deepEqual(sources, [
    {id: "project-1", label: "项目自有知识", count: 1, external: false},
    {id: "library-1", label: "Imported Library（外部引用）", count: 1, external: true},
  ]);

  const source = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  for (const marker of ["data-knowledge-source-filter", "knowledge-source-toolbar", "knowledge-source-settings"]) assert.match(source, new RegExp(marker));
  assert.match(source, /knowledge\.sourceProject/);
  assert.match(source, /knowledge\.manage\.bound/);
  assert.match(styles, /\.knowledge-source-toolbar \{[^}]*display:\s*flex/);
  assert.match(styles, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.knowledge-source-toolbar \{[^}]*flex-direction:\s*column/);
});

test("knowledge library bindings distinguish collaboration from external reference", async () => {
  const root = resolve(import.meta.dirname, "..");
  const workspace = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  for (const marker of ["data-knowledge-library-mode", "data-knowledge-library-mode-save", "bindingModeLabel"]) {
    assert.match(workspace, new RegExp(marker));
  }
  assert.match(workspace, /knowledge\.binding\.project/);
  assert.match(workspace, /knowledge\.binding\.external/);
  assert.match(api, /binding_mode/);
  assert.match(workspace, /selected\.binding_mode === "project"/);
});

test("startup renders immediately and CRUD actions refresh local state with progress", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const index = await readFile(resolve(root, "dist", "index.html"), "utf8");
  const knowledge = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  assert.match(index, /boot-loading/);
  assert.doesNotMatch(index, /<script defer src="\/vendor\/xterm\.js/);
  assert.match(main, /state\.hydrating = true;\s*render\(\);\s*await loadCoreData\(\)/);
  assert.match(main, /async function loadCoreData/);
  assert.match(main, /async function ensureViewData/);
  assert.doesNotMatch(main, /async function loadDeferredData/);
  assert.match(main, /state\.projects = state\.projects\.filter/);
  assert.match(main, /state\.workspaces = state\.workspaces\.filter/);
  assert.match(main, /state\.tasks = state\.tasks\.filter/);
  assert.match(main, /"保存中", false/);
  assert.match(knowledge, /aria-busy/);
  assert.match(knowledge, /icon\("spinner", true\)/);
  assert.match(knowledge, /context\.setMessage\("notice", message\);\s*context\.render\(\)/);
});

test("route resources load silently and only surface failures", async () => {
  const source = await readFile(resolve(import.meta.dirname, "..", "src", "main.ts"), "utf8");
  const start = source.indexOf("function resourceStatusHTML");
  const end = source.indexOf("\nfunction systemUptimeText", start);
  const implementation = source.slice(start, end);
  assert.match(implementation, /resourceStates\[key\]\.error/);
  assert.match(implementation, /resource-error/);
  assert.doesNotMatch(implementation, /resourceStates\[key\]\.loading/);
  assert.doesNotMatch(implementation, /正在加载/);
});

test("task creation supports manual draft and explicit start", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  assert.match(main, /name="start_mode" value="manual"/);
  assert.match(main, /name="start_mode" value="immediate"/);
  assert.match(main, /id="start-task"/);
  assert.match(main, /task\.status === "draft"/);
  assert.match(main, /summary\?\.status === "draft"/);
  assert.match(main, /state\.taskConversation = page\?\.conversation\.items \|\| \[\]/);
  assert.match(main, /state\.taskContext = null/);
  assert.match(main, /detail\.task\.read_only \|\| detail\.task\.status === "draft"\) closeEvents/);
  assert.match(main, /state\.selectedTask\?\.task\.status === "draft"/);
  assert.match(main, /context\.noContext/);
  assert.match(main, /if \(state\.selectedTask\.task\.status === "draft"\) \{[\s\S]{0,160}state\.taskContext = null;[\s\S]{0,80}render\(\);[\s\S]{0,80}return;/);
  assert.doesNotMatch(main, /id="task-clone-source"/);
  assert.doesNotMatch(main, /旧任务配置/);
  // Continuing channels is its own lazy module: the pick is checked before
  // the create request, and a warning after the Task exists says it was created.
  assert.match(main, /taskChannelHandoffPayload\(handoff, String\(payload\.start_mode/);
  // It keeps a start failure said just before it: started and handed off
  // are separate facts.
  // The handoff module names the part that was not copied (channels, hardware).
  assert.match(main, /result\.clone_warnings\?\.length\) \{[\s\S]{0,400}module\.cloneWarningsText\(result\.clone_warnings\)[\s\S]{0,160}setMessage\("error", startProblem && state\.error \? `\$\{state\.error\}；\$\{warning\}` : warning\)/);
  // The start report follows the server's start_state/start_message.
  assert.match(main, /const startProblem = \/\^\(start_\|prep\)\/\.test\(result\.start_state \|\| ""\);\s*setMessage\(startProblem \? "error" : "notice", result\.start_message/);
  assert.match(api, /\/tasks\/\$\{encodeURIComponent\(id\)\}\/start/);
});

test("system-managed resources are read-only and normal tasks exclude pet MCP", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const agents = await readFile(resolve(root, "build", "task_agents.js"), "utf8");
  const catalog = await readFile(resolve(root, "..", "internal", "httpapi", "catalog_handlers.go"), "utf8");
  const tasks = await readFile(resolve(root, "..", "internal", "httpapi", "task_handlers.go"), "utf8");
  const service = await readFile(resolve(root, "..", "internal", "app", "service.go"), "utf8");

  assert.match(main, /function isSystemProject/);
  assert.match(main, /return !project\.channel_retired && !isSystemProject\(project\);/);
  assert.match(main, /renderProjectWorkspaceRows\(workspaces, archived, escapeHTML, canCreateInProject\(project\)\)/);
  assert.match(main, /if \(!project \|\| !canCreateInProject\(project\) \|\| !ws \|\| ws\.project_id !== project\.id/);
  assert.match(main, /系统托管/);
  assert.match(agents, /!options\.excludeBuiltin \|\| !item\.builtin/);
  assert.match(catalog, /system_project_read_only/);
  assert.match(catalog, /domain\.IsSystemManagedProject/);
  assert.match(tasks, /system_project_read_only/);
  assert.match(service, /AllowSystemProject bool/);
  assert.match(service, /!input\.AllowSystemProject/);
});

test("model detection fetches the catalog and adds models in one dialog", async () => {
  const root = resolve(import.meta.dirname, "..");
  const dialog = await readFile(resolve(root, "build", "model_add_dialog.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  assert.match(dialog, /api\.detectModels\(\{/);
  assert.match(dialog, /provider_id: providerID/);
  assert.match(dialog, /new AbortController\(\)/);
  assert.match(dialog, /MODEL_CATALOG_TIMEOUT_MS/);
  assert.doesNotMatch(dialog, /modelDetectionEventsURL/);
  assert.doesNotMatch(dialog, /new EventSource\(api\./);
  assert.doesNotMatch(dialog, /stop-model-detection/);
  assert.match(dialog, /data-probe-model/);
  assert.match(dialog, /api\.probeModel/);
  assert.match(dialog, /replaceInteractiveRegion\(root,/);
  assert.match(dialog, /data-ui-key="model-detection-list"/);
  assert.match(dialog, /applyModelDetectionFilter/);
  assert.match(dialog, /label\("catalogMatches"/);
  assert.match(dialog, /label\("selected"/);
  assert.match(dialog, /session\.selected/);
  assert.match(dialog, /renderProtocolProbeStatus/);
  assert.match(dialog, /mergeProbedModel/);
  assert.match(dialog, /max_input_tokens: probed\.max_input_tokens \|\| catalogModel\.max_input_tokens/);
  assert.match(dialog, /protocolErrors/);
  assert.match(dialog, /获取模型列表/);
  assert.doesNotMatch(dialog, /id="model-add-dialog"/);
  assert.match(dialog, /data-add-wire/);
  assert.match(dialog, /id="model-add-manual"/);
  assert.match(dialog, /id="confirm-model-add"/);
  assert.match(dialog, /protocol_errors/);
  assert.doesNotMatch(dialog, /proto-checks/);
  assert.doesNotMatch(dialog, /add-selected-models/);
  assert.doesNotMatch(dialog, /添加到 Backend/);
  assert.match(api, /\/api\/v1\/providers\/detect-models/);
  assert.match(api, /model-probes/);
  assert.doesNotMatch(api, /model-detection-jobs/);
});

test("pet events share the page global event stream", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const assistant = await readFile(resolve(root, "build", "assistant.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  assert.match(main, /handlePetStreamEvent/);
  assert.match(main, /type === "pet_state"/);
  assert.match(assistant, /export function handlePetStreamEvent/);
  assert.doesNotMatch(assistant, /new EventSource\(/);
  assert.doesNotMatch(api, /pet\/events/);
});

test("same-page live renders preserve page interaction state", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const helpers = await readFile(resolve(root, "build", "ui_helpers.js"), "utf8");
  assert.match(main, /const preservePageUI = app\.dataset\.uiScope === nextUIScope/);
  assert.match(main, /const previousAppUI = preservePageUI \? captureRegionUI\(app\) : null/);
  assert.match(main, /restoreRegionUI\(app, previousAppUI, false\)/);
  assert.match(main, /if \(preservePageUI\) window\.scrollTo\(0, previousWindowScroll\)/);
  assert.match(main, /else window\.scrollTo\(0, 0\)/);
  assert.match(main, /if \(appPointerActive\) \{\s*state\.renderPending = true/);
  assert.match(main, /if \(hasActiveTextEditor\(\)\) \{\s*state\.renderPending = true/);
  assert.match(main, /addEventListener\("focusout",\s*\(\)\s*=>\s*window\.setTimeout\(flushDeferredRender, 0\)/);
  assert.match(main, /function updateTaskLiveRegions[\s\S]{0,180}if \(appPointerActive\)/);
  assert.match(main, /document\.activeElement !== agentSelect/);
  assert.match(main, /const listPageVisible = state\.view === "projects" \|\| state\.view === "tasks"/);
  for (const marker of ["captureInteractiveRegion", "restoreInteractiveRegion", "focusKey", "selectionStart", "preserveScroll"]) {
    assert.match(helpers, new RegExp(marker));
  }
});

test("large catalogs use independent route resources and cursor pages", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  assert.match(main, /const initialListPageSize = 50/);
  assert.match(main, /data-load-more=/);
  assert.match(main, /loadNextPage/);
  assert.match(api, /query\.set\("cursor"/);
  assert.match(api, /query\.set\("limit"/);
});

test("task list protects clicks from live refresh and reports open failures", async () => {
  const source = await readFile(resolve(import.meta.dirname, "..", "src", "main.ts"), "utf8");
  assert.match(source, /taskListPointerActive = true/);
  // A pointer press, and an in-row text editor, both keep the patch deferred:
  // replacing the focused row would drop the typed value and focus.
  assert.match(source, /if \(taskListPointerActive \|\| hasActiveTextEditor\(\)\) state\.renderPending = true/);
  // The filter replacement is referenced by patchTaskList; without this import
  // the ReferenceError is swallowed by performListRefresh's catch and the list
  // silently stops refreshing whenever the facet counts change.
  assert.match(source, /import \{[^}]*\breplaceInteractiveRegion\b[^}]*\} from "\.\/ui_helpers\.js"/);
  assert.match(source, /window\.setTimeout\(flushDeferredRender, 0\)/);
  assert.match(source, /openingTaskID = taskID/);
  assert.match(source, /setMessage\("error", error instanceof Error/);
  // Live refresh requests are coalesced by the scheduler and never overlap; a
  // pointer press keeps the resulting render deferred as before.
  assert.match(source, /isInFlight: \(\) => listRefreshInFlight/);
  assert.match(source, /listRefreshScheduler\.request\(\)/);
  // The scheduler owns single-flight; performListRefresh must not keep a second
  // guard that silently drops a pending refresh.
  assert.doesNotMatch(source, /if \(listRefreshInFlight\) return;/);
  assert.match(source, /async function performListRefresh\(\): Promise<void> \{\s*listRefreshInFlight = true;/);
  // The detail branch patches only the band; the list patch stays behind the
  // visible-list guard.
  assert.match(source, /if \(state\.selectedTask \|\| openingTaskID\) \{[\s\S]{0,500}patchTaskBand\(\)/);
  assert.match(source, /else if \(listPageVisible\)/);
});

test("task list filters combine multi-select project, status, and device choices", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  const filters = await import(pathToFileURL(resolve(root, "build", "task_filters.js")));
  const local = {id: "local", project_id: "p1", status: "active", read_only: false};
  const remoteA = {id: "remote-a", project_id: "p1", status: "completed", read_only: true, owner_device_id: "device-a"};
  const remoteB = {id: "remote-b", project_id: "p2", status: "failed", read_only: true, owner_device_id: "device-b"};

  assert.equal(filters.taskDeviceFilterKey(local), "local");
  assert.equal(filters.taskDeviceFilterKey(remoteA), "remote:device-a");
  // Device options are built from server totals, not from the loaded page.
  assert.deepEqual(filters.taskDeviceFilterOptions({local: 1, "remote:device-a": 1, "remote:device-b": 1}), [
    {value: "local", label: "本机", count: 1},
    {value: "remote:device-a", label: "device-a", count: 1},
    {value: "remote:device-b", label: "device-b", count: 1},
  ]);

  // Status filtering is three owner-facing buckets, and "blocked" counts as an
  // error because it needs the owner to step in.
  assert.equal(filters.taskStatusGroup("active"), "open");
  assert.equal(filters.taskStatusGroup("waiting_user"), "open");
  assert.equal(filters.taskStatusGroup("draft"), "open");
  assert.equal(filters.taskStatusGroup("completed"), "done");
  for (const status of ["failed", "blocked", "cancelled"]) {
    assert.equal(filters.taskStatusGroup(status), "error", `${status} must group as an error`);
  }
  assert.deepEqual(filters.DEFAULT_TASK_STATUS_FILTERS, ["open", "error"]);
  assert.deepEqual(filters.taskStatusGroupCounts({active: 2, blocked: 1, completed: 3, cancelled: 1}), {open: 2, done: 3, error: 2});
  // An unknown status must not vanish from every bucket.
  assert.deepEqual(filters.taskStatusGroupCounts({something_new: 4}), {open: 4, done: 0, error: 0});
  // The default filter must say how many tasks it hides, so one visible task does
  // not read as "only one task exists".
  const grouped = filters.taskStatusGroupCounts({active: 1, completed: 73});
  const hidden = filters.hiddenTaskStatusGroups(grouped, new Set(filters.DEFAULT_TASK_STATUS_FILTERS));
  assert.deepEqual(hidden, [{group: "done", label: "已完成", count: 73}]);
  assert.equal(filters.hiddenTaskStatusText(hidden), "已隐藏 73 个已完成任务");
  assert.deepEqual(filters.hiddenTaskStatusGroups(grouped, new Set()), []);
  assert.deepEqual(filters.hiddenTaskStatusGroups(grouped, new Set(["done", "error"])), [{group: "open", label: "未完成", count: 1}]);
  assert.equal(filters.hiddenTaskStatusText([]), "");

  assert.equal(filters.taskMatchesFilters(local, new Set(["p1"]), new Set(["open"]), new Set(["local"])), true);
  assert.equal(filters.taskMatchesFilters(remoteA, new Set(["p1"]), new Set(["open"]), new Set()), false);
  assert.equal(filters.taskMatchesFilters(remoteB, new Set(), new Set(["error"]), new Set(["remote:device-b"])), true);

  for (const marker of ["taskProjectFilters", "taskStatusFilters", "taskDeviceFilters", "data-task-filter-option", "data-task-filter-clear"]) {
    assert.match(main, new RegExp(marker));
  }
  assert.match(main, /taskDeviceFilters:\s*new Set\(\[\s*LOCAL_TASK_DEVICE_FILTER\s*\]\)/);
  assert.match(main, /taskStatusFilters:\s*new Set\(DEFAULT_TASK_STATUS_FILTERS\)/);
  assert.match(main, /taskMatchesFilters/);
  // Counts must come from the server aggregate, never from the loaded page.
  assert.match(main, /state\.taskFacetCounts = result\.counts/);
  assert.doesNotMatch(main, /statusCounts\.set\(task\.status/);
  // The count names both numbers instead of reading like a page indicator, and
  // the hidden-status line offers a one-click way back to every status.
  assert.match(main, /t\("tasks\.matchCount", \{\s*matched: taskScope\?\.matched \?\? filtered\.length,\s*loaded\s*\}\)/);
  assert.match(main, /data-task-show-all/);
  assert.match(main, /state\.taskStatusFilters\.clear\(\)/);
  // "加载更多" merges the next page without touching the filters, and says so when
  // nothing new matches; live refreshes keep the pages already loaded.
  assert.match(main, /data-task-load-more-empty/);
  assert.match(main, /state\.tasks = mergeByID\(state\.tasks, result\.tasks \|\| \[\]\)/);
  assert.match(main, /api\.tasks\("", \{\s*limit: taskRefreshLimit\(\),\s*order: taskListOrder\s*\}\)/);
  // The task page lists unfinished and failed Tasks before completed ones, and a
  // cursor only continues the order that minted it, so every task list request
  // must ask for the same order.
  assert.match(main, /const taskListOrder = "attention"/);
  for (const call of main.match(/api\.tasks\("", \{[^}]*\}\)/g) || []) {
    assert.match(call, /order: taskListOrder/, `task list request without the attention order: ${call}`);
  }
  assert.match(styles, /\.task-filter-hint/);
  assert.match(styles, /\.task-filter-menu/);
  assert.match(styles, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.task-filters \{[^}]*grid-template-columns:\s*repeat\(2,minmax\(0,1fr\)\)/);
});

test("stale knowledge action means keeping the current content", async () => {
  const root = resolve(import.meta.dirname, "..");
  const source = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  assert.match(source, /knowledge\.review\.verify/);
  assert.ok(!source.includes("重新确认"));
  assert.match(styles, /@container ui-viewport \(max-width: 640px\)[\s\S]*?\.knowledge-review-actions \{[^}]*grid-template-columns:\s*repeat\(2,minmax\(0,1fr\)\)/);
});

test("knowledge review keeps only approve and reject as primary actions", async () => {
  const root = resolve(import.meta.dirname, "..");
  const source = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  for (const marker of ["data-knowledge-proposal-approve", "data-knowledge-proposal-reject"]) assert.match(source, new RegExp(marker));
  for (const key of ["knowledge.review.approve", "knowledge.review.reject"]) assert.ok(source.includes(key));
  assert.doesNotMatch(source, /data-knowledge-proposal-view/);
  assert.match(styles, /@container ui-viewport \(max-width: 640px\)[\s\S]*?\.knowledge-review-actions \{[^}]*grid-template-columns:\s*repeat\(2,minmax\(0,1fr\)\)/);
  assert.match(styles, /\.knowledge-proposal-full \.markdown-body \{[^}]*min-width:\s*0;[^}]*max-width:\s*100%;[^}]*overflow-wrap:\s*anywhere/);
});

test("sync distinguishes legacy recovery from a timeout and hides request details", async () => {
  const {renderSyncSettings} = await import(pathToFileURL(resolve(import.meta.dirname, "../build/sync_settings.js")));
  const history = renderSyncSettings({}, {}, 0, [], {running: true, phase: "recovering", detail: "正常同步已完成，补查旧版账号历史 400/1231723", completed: 5, total: 5});
  assert.match(history, /data-sync-phase>补查旧版账号</);
  assert.match(history, /400\/1231723/);
  assert.doesNotMatch(history, /5 \/ 5/);
  const done = renderSyncSettings({}, {}, 0, [], {running: false, phase: "complete", detail: "同步完成。旧版账号补查暂时中断，下次同步从已保存的位置 400/1231723 继续。"});
  assert.match(done, /role="status".*补查暂时中断.*400\/1231723/);
  const failed = renderSyncSettings({}, {last_error:"Get /v1/sync/pull?device_id=private: deadline exceeded"}, 0, [], {running: false, phase: "failed"});
  assert.match(failed,/正常同步超时.*未完成的页面会重新拉取/);
  assert.doesNotMatch(failed,/进度已保存|device_id=private|v1\/sync\/pull/);
});

test("sync settings put status first and omit the static domain explainer", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {bindSyncSettings, isSyncSettingsFormEditing, renderSyncSettings, syncPreviewMessage, syncSettingsPayload} = await import(pathToFileURL(resolve(root, "build", "sync_settings.js")));
  const html = renderSyncSettings({scope: "default", enabled: false, endpoint: "", device_id: "", device_name: "device", interval_seconds: 300, token_configured: false, passphrase_configured: false}, {scope: "default", cursor: "", last_error: ""}, 0, [], {running: true, phase: "pulling", detail: "第 3 页 · 收到 20 项", completed: 5, total: 10}, true, "2026-10-30T01:00:00Z");
  assert.doesNotMatch(html, /sync-domain-grid|sync-dependency-note|界面按项目/);
  assert.ok(html.indexOf("同步状态") < html.indexOf("连接设置"));
  assert.match(html, /上次成功/);
  assert.match(html, /下次自动同步/);
  assert.match(html, /待处理冲突/);
  assert.doesNotMatch(html, /高级详情|sync-advanced|sync-status-grid|游标|最近推送|最近拉取/);
  assert.match(html, /id="sync-schedule"[^>]*disabled/);
  assert.match(html, /name="registration_code"/);
  assert.doesNotMatch(html, /name="enabled"|设备 ID/);
  assert.match(html, /sync-status-pill running/);
  assert.match(html, /data-sync-detail>第 3 页 · 收到 20 项/);
  assert.match(html, /id="sync-conflict-dialog"/);
  assert.match(html, /data-sync-resolution="local"/);
  assert.match(html, /data-sync-resolution="remote"/);
  assert.match(html, /data-sync-resolution="ignore"/);
  assert.doesNotMatch(html, /sync-conflicts-table/);

  const values = new Map([["endpoint", "https://sync.example.com"], ["device_name", "Laptop"], ["interval_seconds", "60"], ["registration_code", "one-time-code"], ["passphrase", "long-passphrase"]]);
  const payload = syncSettingsPayload(
    {scope: "default", enabled: false, endpoint: "", device_id: "dev_existing", device_name: "", interval_seconds: 300, token_configured: true, passphrase_configured: true},
    {get: name => values.get(name) ?? null, getAll: () => []},
  );
  assert.deepEqual(payload, {enabled: false, endpoint: "https://sync.example.com", device_id: "dev_existing", device_name: "Laptop", interval_seconds: 60, registration_code: "one-time-code", passphrase: "long-passphrase", clear_passphrase: false});
  const renewal = renderSyncSettings({}, {}, 0, [], {running: false, phase: "complete", detail: "同步完成。部分 AGY 账号未同步。请重试同步或重新授权。<test>"});
  assert.match(renewal, /role="status".*AGY 账号未同步.*重新授权.*&lt;test&gt;/);
  assert.doesNotMatch(renewal, /<test>/);
  const opaqueConflict = renderSyncSettings({}, {}, 0, [{object_type: "secret_bundle", object_id: "native-account-test", remote_payload: {name: "synthetic-sensitive"}}], {running: false}, true);
  assert.match(opaqueConflict, /加密凭据包/);
  assert.doesNotMatch(opaqueConflict, /synthetic-sensitive/);
  assert.match(html, /知识库和技能内容通过 Git 同步/);
  assert.match(html, /请自己设定至少 12 位的口令.*无需向服务器获取.*同一口令.*仅同步非凭据数据/);
  assert.doesNotMatch(html, /provider_ids|env_group_ids|codex_account_ids|agy_account_ids|claude_account_ids/);
  assert.match(html, /data-sync-progress[\s\S]*?value="5"/);
  assert.match(syncPreviewMessage({upserts: 3, deletes: 2, remote_upserts: 4, remote_deletes: 1, pending: 1, conflicts: 4}), /远端将更新本机 4 项、删除 1 项/);
  assert.equal(syncPreviewMessage({upserts: 3, deletes: 2, remote_upserts: 4, remote_deletes: 1, pending: 0, conflicts: 1}, true), "同步完成：上传 3，本机删除 2，拉取更新 4，远端删除 1，剩余 0，冲突 1");

  const editingForm = {dataset: {syncDirty: "true"}, contains: node => node === "sync-field"};
  assert.equal(isSyncSettingsFormEditing(editingForm, null), true);
  editingForm.dataset.syncDirty = "false";
  assert.equal(isSyncSettingsFormEditing(editingForm, "sync-field"), true);
  assert.equal(isSyncSettingsFormEditing(editingForm, "outside"), false);

  const handlers = {};
  let saved;
  let refreshed = false;
  const button = {disabled: false};
  const formElement = {dataset: {}, contains: () => false, addEventListener: (type, handler) => { handlers[type] = handler; }, querySelector: () => button};
  const originalDocument = globalThis.document;
  const OriginalFormData = globalThis.FormData;
  globalThis.document = {querySelector: selector => selector === "#sync-settings-form" ? formElement : null, querySelectorAll: () => []};
  globalThis.FormData = class { get(name) { return values.get(name) ?? null; } getAll(name) { return selections.get(name) ?? []; } };
  try {
    bindSyncSettings({
      settings: {scope: "default", enabled: false, endpoint: "", device_id: "dev_bound", device_name: "", interval_seconds: 300, token_configured: true, passphrase_configured: true},
      updateSettings: async value => { saved = value; return {sync: value}; },
      refresh: async () => { refreshed = true; },
      setMessage: () => {},
    });
    handlers.input();
    assert.equal(formElement.dataset.syncDirty, "true");
    handlers.submit({preventDefault: () => {}, currentTarget: formElement});
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(saved.device_id, "dev_bound");
    assert.equal(refreshed, true);
    assert.equal(button.disabled, false);
    assert.equal(formElement.dataset.syncDirty, "false");
  } finally {
    if (originalDocument === undefined) delete globalThis.document; else globalThis.document = originalDocument;
    globalThis.FormData = OriginalFormData;
  }
});

test("sync view loads local state without blocking on a remote preview", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const sync = await readFile(resolve(root, "build", "sync_settings.js"), "utf8");
  const coreLoad = main.indexOf("api.syncSettings()", main.indexOf('view === "sync"'));
  const coreRendered = main.indexOf("render();", main.indexOf("state.syncNextRunAt", coreLoad));
  assert.ok(coreLoad >= 0 && coreRendered > coreLoad);
  assert.doesNotMatch(main, /api\.syncPreview\(\)/);
  assert.match(main, /next_run_at/);
  assert.match(main, /syncSettingsReady: false/);
  const settingsReady = main.indexOf("state.syncSettingsReady = true;", coreLoad);
  assert.ok(settingsReady > coreLoad && coreRendered > settingsReady);
  assert.doesNotMatch(sync, /value="\$\{escapeHTML\(settings\.device_id\)/);
  assert.match(sync, /settingsReady \? "" : "disabled"/);
  assert.match(sync, /正在读取本地设置/);
  assert.match(sync, /#preview-sync/);
  assert.match(sync, /#run-sync/);
  assert.match(sync, /initialRun\?\.running/);
  assert.match(sync, /setInterval\(\(\)=>void poll\(\), 800\)/);
  assert.match(sync, /sync_already_running/);
  assert.match(sync, /分析差异…/);
  assert.match(sync, /同步中…/);
});

test("remote workspace and task mirrors expose explicit local takeover", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "build", "app.js"), "utf8");
  const api = await readFile(resolve(root, "build", "api.js"), "utf8");
  for (const marker of ["data-takeover-workspace", "workspace-takeover-form", "task-takeover-form", "reuse_remote_credential"]) {
    assert.match(main, new RegExp(marker));
  }
  assert.match(main, /本机 Root Path/);
  assert.match(main, /本机硬件重绑定/);
  assert.match(api, /workspaces\/.*\/takeover/);
  assert.match(api, /tasks\/.*\/takeover/);
});

// The web build only strips TypeScript types; it never typechecks. A property
// renamed on one side of a plain object literal therefore compiles and ships,
// and fails at runtime as "Cannot read properties of undefined" — which is
// exactly how the channel knowledge-scope picker broke. Until a real typecheck
// runs in CI, this guards the interfaces where it has happened.
test("channel UI context keys match between the interface and every call site", async () => {
  const root = resolve(import.meta.dirname, "..");
  const channels = await readFile(resolve(root, "src", "channels.ts"), "utf8");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");

  const interfaceBody = channels.match(/interface ChannelUIContext \{([\s\S]*?)\n\}/)?.[1];
  assert.ok(interfaceBody, "ChannelUIContext interface must be found");
  const declared = new Set(
    interfaceBody.split("\n")
      .map(line => line.replace(/\/\/.*$/, "").trim())
      .map(line => line.match(/^([A-Za-z_$][\w$]*)\s*:/)?.[1])
      .filter(Boolean),
  );
  assert.ok(declared.size >= 5, `parsed too few interface keys: ${[...declared]}`);

  // Depth-0 keys of an object literal, so nested objects report their own keys.
  const topLevelKeys = body => {
    let depth = 0;
    let flat = "";
    for (const character of body) {
      if ("{([".includes(character)) { depth++; flat += " "; continue; }
      if ("})]".includes(character)) { depth--; flat += " "; continue; }
      flat += depth === 0 ? character : " ";
    }
    return new Set([...flat.matchAll(/([A-Za-z_$][\w$]*)\s*:\s*state\./g)].map(match => match[1]));
  };

  // The channel contexts are exactly the literals whose own keys carry models,
  // accounts and workspaces; larger enclosing literals report different keys.
  const contexts = [];
  for (let index = 0; index < main.length; index++) {
    if (main[index] !== "{") continue;
    let depth = 0;
    let end = index;
    for (; end < main.length; end++) {
      if (main[end] === "{") depth++;
      else if (main[end] === "}" && --depth === 0) break;
    }
    const keys = topLevelKeys(main.slice(index + 1, end));
    if (keys.has("models") && keys.has("accounts") && keys.has("agyAccounts") && keys.has("workspaces")) contexts.push(keys);
    // Do not skip to `end`: the literal we want is often nested inside this one.
  }
  assert.equal(contexts.length, 2, `expected 2 channel contexts, found ${contexts.length}`);

  for (const provided of contexts) {
    const missing = [...declared].filter(key => !provided.has(key));
    const extra = [...provided].filter(key => !declared.has(key));
    assert.deepEqual(missing, [], `channel context is missing keys ${missing.join(", ")}`);
    assert.deepEqual(extra, [], `channel context passes unknown keys ${extra.join(", ")}`);
  }
});

test("advanced settings expose access scope and listen address", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const api = await readFile(resolve(root, "src", "api.ts"), "utf8");
  const types = await readFile(resolve(root, "src", "types.ts"), "utf8");

  for (const marker of ["access-scope-form", "listen-address-form", "访问范围", "监听地址"]) {
    assert.match(main, new RegExp(marker));
  }
  // The scope the UI offers must match what the server accepts.
  assert.match(main, /value="lan"/);
  assert.match(main, /value="local"/);
  // Narrowing access is disruptive, so it must be confirmed before saving.
  assert.match(main, /window\.confirm\([^)]*仅本机/);
  // A stored listen address does not take effect until the process restarts, and
  // the UI must say so instead of implying the change is live.
  assert.match(main, /restart_required/);
  assert.match(main, /settings\.restart/);
  assert.match(api, /\/api\/v1\/settings\/network/);
  assert.match(types, /access_scope: string/);
  assert.match(types, /NetworkSettings/);
});

test("sidebar pages are not duplicated as advanced settings entries", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const {settingsSections} = await import("../build/settings_nav.js");
  assert.deepEqual(settingsSections.map(([id]) => id).sort(), ["advanced", "data", "mcp", "other", "prompts", "proxy", "runtime", "sync"]);
  assert.match(main, /resources: \(\) => shell\(renderResourcesPage\(\{/);
  assert.match(main, /"pet-workbench": \(\) => shell\(petWorkbenchView\(\)\)/);
  assert.doesNotMatch(main, /(?:hardware|"pet-workbench"): \(\) => advancedSubview/);
});

test("sidebar and mobile navigation expose pet workbench and resources", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const i18n = await readFile(resolve(root, "src", "i18n.ts"), "utf8");
  assert.match(main, /\["resources", "hardware", "nav\.resources"\]/);
  assert.match(main, /\["pet-workbench", "bot", "nav\.pet"\]/);
  assert.match(i18n, /"nav\.pet": "宠物"/);
  assert.match(main, /const mobileNav = \[\.\.\.nav, \["advanced", "settings", "nav\.advanced"\] as const\]/);
  assert.match(i18n, /"petWorkbench\.title": "宠物工作台"/);
  assert.match(i18n, /"petWorkbench\.title": "Pet workbench"/);
});

test("pet workbench overview exposes unfollow and ignore actions", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const workbench = await readFile(resolve(root, "src", "pet_desk.ts"), "utf8");
  const api = await readFile(resolve(root, "src", "api.ts"), "utf8");
  const i18n = await readFile(resolve(root, "src", "i18n.ts"), "utf8");
  assert.match(main, /data-pet-workbench-tab="overview"/);
  assert.match(main, /renderPetOverview\(\{/);
  assert.match(workbench, /data-pet-watch-follow/);
  assert.match(workbench, /data-pet-watch-unfollow/);
  assert.match(workbench, /data-pet-watch-ignore="true"/);
  assert.match(workbench, /data-pet-watch-ignore="false"/);
  assert.match(workbench, /petWatchActionKeys\(state\)/);
  assert.match(main, /bindPetWatchActions\(\)/);
  assert.match(api, /followPetTask/);
  assert.match(api, /removePetTaskWatch/);
  assert.match(api, /setPetTaskWatchIgnored/);
  assert.match(i18n, /"petWorkbench\.followTask": "加入跟进"/);
  assert.match(i18n, /"petWorkbench\.followTask": "Follow"/);
  assert.doesNotMatch(i18n, /petWorkbench\.restore(?:Follow|Ignored)/);
  assert.match(workbench, /cancelIgnore: "取消忽略"/);
  assert.match(workbench, /cancelIgnore: "Stop ignoring"/);
});

test("each task watch state offers the two other states", async () => {
  const root = resolve(import.meta.dirname, "..");
  const {petWatchActionKeys} = await import(pathToFileURL(resolve(root, "build", "ui_helpers.js")));
  assert.deepEqual(petWatchActionKeys("unfollowed"), ["follow", "ignore"]);
  assert.deepEqual(petWatchActionKeys("followed"), ["unfollow", "ignore"]);
  assert.deepEqual(petWatchActionKeys("ignored"), ["follow", "cancelIgnore"]);
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const workbench = await readFile(resolve(root, "src", "pet_desk.ts"), "utf8");
  assert.match(workbench, /case "ignore": return `<button[^`]*data-pet-watch-ignore="true"/);
  assert.match(workbench, /case "cancelIgnore": return `<button[^`]*data-pet-watch-ignore="false"/);
  assert.match(main, /const ignored = button\.dataset\.petWatchIgnore === "true"[\s\S]*?api\.setPetTaskWatchIgnored\(taskID, ignored\)[\s\S]*?applyPetWatchState\(view, taskID, state\)/);
});

test("task detail renders owner permission request decisions inside the channel page", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const tools = await readFile(resolve(root, "src", "task_tools.ts"), "utf8");
  const api = await readFile(resolve(root, "src", "api.ts"), "utf8");
  const types = await readFile(resolve(root, "src", "types.ts"), "utf8");
  // The channel page owns approvals now, and the toolbar has no permissions
  // entry; the pending count moved onto the channel button.
  assert.match(main, /taskPermissionSectionHtml\(detail\)/);
  assert.match(main, /<section id="task-channel-permissions"/);
  assert.match(main, /<details class="task-permission-item/);
  assert.match(main, /task-permission-detail/);
  assert.match(main, /data-task-permission-decision="approve"/);
  assert.match(main, /data-task-permission-decision="reject"/);
  assert.match(main, /bindTaskPermissionActions/);
  assert.match(main, /syncTaskPermissionIndicators/);
  // The inline block above the conversation was replaced by the toolbar panel.
  assert.doesNotMatch(main, /<div id="task-permission-slot">/);
  assert.doesNotMatch(main, /class="conversation-top"/);
  assert.doesNotMatch(tools, /\{id: "permissions", label: "权限申请", iconName: "shield"\}/);
  assert.doesNotMatch(tools, /data-task-tool="permissions"/);
  assert.match(tools, /tool\.id === "channel" \|\| tool\.id === "mail"/);
  assert.match(tools, /task-tool-badge/);
  assert.match(tools, /value === "permissions"\) return "channel"/);
  assert.match(api, /resolveTaskPermissionRequest/);
  assert.match(types, /interface TaskPermissionRequest/);
  assert.match(types, /permission_requests\?: TaskPermissionRequest\[\]/);
});

test("task channel page is a compact member picker with pending approvals", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const panel = await readFile(resolve(root, "src", "task_channel_panel.ts"), "utf8");
  const styles = await readFile(resolve(root, "src", "styles.css"), "utf8");
  const i18n = await readFile(resolve(root, "src", "i18n.ts"), "utf8");
  for (const marker of [
    'id="task-channel-member-search"',
    'id="task-channel-select-all"',
    'id="task-channel-clear"',
    'id="task-channel-member-count"',
    "已选 ${draft ? selectedCount : result.contacts.length} / 共 ${result.members.length}",
    'class="task-channel-member-role"',
    'name="role_${escapeHTML(member.identity_link_id)}"',
  ]) {
    assert.ok(panel.includes(marker), `task_channel_panel.ts missing ${marker}`);
  }
  for (const marker of [
    'id="toggle-task-permission-history"',
    'data-task-permission-history="${history}"',
    "只看待审批",
    "查看历史",
  ]) {
    assert.ok(main.includes(marker), `main.ts missing ${marker}`);
  }
  // The separate contact list is gone; identities render inside the member row.
  assert.doesNotMatch(panel, /可 @ 联调人/);
  assert.doesNotMatch(panel, /task-channel-contact-list/);
  assert.doesNotMatch(panel, /data-remove-task-contact/);
  assert.match(panel, /applyMemberFilter\(form, value\)/);
  assert.match(panel, /\.task-channel-member:not\(\[hidden\]\) input\[name="contact_id"\]/);
  assert.match(panel, /role\.disabled = !input\.checked/);
  assert.match(panel, /role\.value = ""/);
  // Two-column cards carry the identity control; narrow screens use one.
  assert.match(styles, /\.task-channel-member-list \{[^}]*grid-template-columns: repeat\(2,minmax\(0,1fr\)\)/);
  assert.match(styles, /\.task-channel-member:has\(input\[name="contact_id"\]:checked\) \.task-channel-member-role \{ display: block; \}/);
  assert.match(styles, /@container ui-viewport \(max-width: 760px\)[\s\S]*?\.task-channel-member-list \{ grid-template-columns: minmax\(0,1fr\)/);
  assert.doesNotMatch(styles, /\.task-channel-permissions\.has-pending \{ order:/);
  // New visible copy has both directions in the dictionary.
  assert.match(i18n, /"查看历史": "View history"/);
  assert.match(i18n, /"只看待审批": "View pending only"/);
  assert.match(i18n, /"按姓名搜索": "Search by name"/);
  assert.match(i18n, /"群聊成员": "Group members"/);
  assert.match(i18n, /"勾选加入联调 · Agent 只会看到这里的人": "Select to join integration/);
  assert.match(i18n, /"同步群成员": "Sync group members"/);
  assert.match(i18n, /"APP \/ 云端 \/ 固件": "APP \/ Cloud \/ Firmware"/);
  assert.ok(i18n.includes("已选 (\\d+) \\/ 共 (\\d+)"), "selected/total count pattern is missing");
});

test("completed tasks freeze the composer behind a confirmed reopen", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const handlers = await readFile(resolve(root, "..", "internal", "httpapi", "task_handlers.go"), "utf8");

  // A completed Task renders the reopen control instead of an input box, and
  // reopening only happens after an explicit confirmation dialog.
  assert.match(main, /function completedComposerHtml/);
  assert.match(main, /id="reopen-task"/);
  assert.match(main, /id="reopen-task-dialog"/);
  assert.match(main, /确认重新打开/);
  const dialogBinding = /function bindReopenTaskControls\(\): void \{[\s\S]*?\n\}/.exec(main)?.[0] || "";
  assert.match(dialogBinding, /showModal\(\)/);
  assert.match(dialogBinding, /await api\.reopenTask\(/);
  // The reopen call must live in the dialog submit handler, not the button click.
  const clickBinding = /#reopen-task"\)\?\.addEventListener\("click", ([^\n]*)/.exec(main)?.[1] || "";
  assert.doesNotMatch(clickBinding, /reopenTask/);

  // The send button is type=submit and Enter calls requestSubmit(), so the
  // composer must stay a <form> for every status except "completed". Rendering a
  // <div> in the normal state silently breaks both ways of sending a message.
  const elementHelper = /function messageComposerElement\(detail: TaskDetail\)[\s\S]*?\n\}/.exec(main)?.[0] || "";
  assert.match(elementHelper, /completed \? "div" : "form"/, "the composer element type must depend on the completed status");
  const openTagHelper = /function messageComposerOpenTag\([\s\S]*?\n\}/.exec(main)?.[0] || "";
  assert.match(openTagHelper, /\$\{messageComposerElement\(detail\)\}/, "the rendered composer tag must come from messageComposerElement");
  const nodeHelper = /function messageComposerNode\([\s\S]*?\n\}/.exec(main)?.[0] || "";
  assert.match(nodeHelper, /messageComposerOpenTag\(detail, options\)/, "live composer rebuild must reuse the first-render markup");
  assert.match(nodeHelper, /messageComposerElement\(detail\)/, "live composer rebuild must close the tag it opened");
  // A stray hard-coded <div id="message-form"> in the task view would reintroduce it.
  assert.doesNotMatch(main, /<div id="message-form"/, "the composer must not be hard-coded as a div");

  // Completed status makes the Task read-only for editing, and the server
  // enforces the same freeze rather than trusting the UI.
  assert.match(main, /readOnly: archivedReadOnly \|\| remoteReadOnly \|\| completed/);
  assert.match(handlers, /task_completed_read_only/);
  assert.match(handlers, /func \(s \*Server\) rejectCompletedTaskWrite/);
  for (const guard of ["updateTaskTitle", "updateTaskCollaboration", "updateAgentConfig"]) {
    const body = new RegExp(`func \\(s \\*Server\\) ${guard}\\([\\s\\S]*?\\n\\}`).exec(handlers)?.[0] || "";
    assert.match(body, /rejectCompletedTaskWrite/, `${guard} must reject completed-task writes`);
  }
});

// Background control was removed: control is foreground-only, so the panel must
// offer no mode toggle and the backend must expose no background entry point.
test("background control is gone and control is foreground-only", async () => {
  const root = resolve(import.meta.dirname, "..");
  const source = await readFile(resolve(root, "src", "desktop_panel.ts"), "utf8");
  const native = await readFile(resolve(root, "..", "internal", "desktop", "native.go"), "utf8");
  const manager = await readFile(resolve(root, "..", "internal", "desktop", "manager.go"), "utf8");

  // No mode switch is offered, and no background-only C# source is embedded.
  assert.doesNotMatch(source, /data-desktop-mode/, "the panel still offers a control-mode toggle");
  assert.doesNotMatch(source, /"background"/, "the panel still references the removed background mode");
  assert.doesNotMatch(native, /native_background|native_browser/, "the removed background helpers are still embedded");

  // The only control mode the backend accepts is foreground, with consent.
  assert.match(manager, /if mode != "foreground" \{\s*return Status\{\}, failure\("invalid_mode"\)/);
  assert.match(manager, /case "click", "double_click", "move", "drag", "scroll", "text", "key", "focus":/);
  // Element-shaped actions belonged to the removed adapter.
  assert.doesNotMatch(manager, /case "invoke", "set_value"/, "element actions are still accepted");
  assert.doesNotMatch(native, /SelectBackgroundWindow|background_observe/, "a background entry point remains");
  // The element list may stay as an inspection aid, but it must not dispatch.
  assert.doesNotMatch(source, /data-desktop-action/, "element action buttons still render");
});

test("pet settings live inside the pet workbench", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const assistant = await readFile(resolve(root, "src", "assistant.ts"), "utf8");
  const styles = await readFile(resolve(root, "src", "styles.css"), "utf8");

  assert.match(main, /data-pet-workbench-tab="settings"/);
  assert.match(main, /id="pet-settings-host"/);
  assert.match(main, /void showPetSettings\(\)/);
  assert.match(main, /petWorkbenchTab = "settings"/);
  // The standalone advanced-settings card is gone; the workbench is the entry.
  assert.doesNotMatch(main, /<strong>宠物<\/strong>/);
  // Saving inline keeps the owner on the settings tab instead of bouncing to
  // the advanced page, and the inline footer does not advertise a return path
  // that no longer applies.
  assert.match(assistant, /const inline = settingsPanel\.classList\.contains\("assistant-settings-inline"\)/);
  assert.match(assistant, /if \(inline\) \{\s*renderPetSettings\(\);/);
  assert.match(styles, /\.pet-workbench-settings #pet-settings-back \{ display: none; \}/);
});

test("pet factory reset requires typed confirmation", async () => {
  const root = resolve(import.meta.dirname, "..");
  const assistant = await readFile(resolve(root, "src", "assistant.ts"), "utf8");
  const api = await readFile(resolve(root, "src", "api.ts"), "utf8");
  const styles = await readFile(resolve(root, "src", "styles.css"), "utf8");
  const handler = await readFile(resolve(root, "..", "internal", "httpapi", "pet_handlers.go"), "utf8");

  assert.match(assistant, /const PET_RESET_CONFIRM = "重置宠物"/);
  assert.match(assistant, /id="pet-reset-confirm"/);
  assert.match(assistant, /resetExecuteButton\.disabled = resetRunning \|\| resetConfirmInput\.value\.trim\(\) !== PET_RESET_CONFIRM/);
  assert.match(assistant, /api\.resetPet\(PET_RESET_CONFIRM\)/);
  assert.match(assistant, /applyPetEnabled\(view\.assistant\.pet_enabled !== false\)/);
  assert.match(styles, /\.assistant-layer > dialog \{ pointer-events: auto; \}/);
  assert.match(api, /\/api\/v1\/pet\/reset/);
  assert.match(handler, /Confirm string `json:"confirm"`/);
  assert.match(handler, /s\.app\.ResetOwnerPet/);
});

test("pet speech uses an opaque collision-aware bubble", async () => {
  const root = resolve(import.meta.dirname, "..");
  const assistant = await readFile(resolve(root, "src", "assistant.ts"), "utf8");
  const bubble = await readFile(resolve(root, "src", "pet_bubble.ts"), "utf8");
  const styles = await readFile(resolve(root, "src", "styles.css"), "utf8");

  assert.match(assistant, /computeSpeechBubblePlacement/);
  assert.match(bubble, /export function computeSpeechBubblePlacement/);
  assert.match(bubble, /export function petBubbleRectsOverlap/);
  assert.match(bubble, /tail: "tail-left"/);
  assert.match(assistant, /Array\.from\(text\.replace\(/);
  assert.match(styles, /\.assistant-bubble\.speech \{[^}]*background: rgba\(255,255,255,\.98\)/);
  assert.match(styles, /\.assistant-bubble\.speech \{[^}]*pointer-events: none/);
  assert.match(styles, /\.assistant-bubble\.speech\.tail-left::after/);
});

test("data management shows scoped sizes and safe cleanup actions", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const api = await readFile(resolve(root, "src", "api.ts"), "utf8");
  const types = await readFile(resolve(root, "src", "types.ts"), "utf8");
  const backend = await readFile(resolve(root, "..", "internal", "httpapi", "data_management.go"), "utf8");
  const styles = await readFile(resolve(root, "src", "styles.css"), "utf8");

  assert.match(main, /function dataManagementView/);
  assert.match(main, /function bindDataManagementPage/);
  assert.match(main, /data-data-cleanup="backups"/);
  assert.match(main, /data-data-cleanup="logs"/);
  // The single offline-compaction guide entry sits on the inventory database
  // row, next to the other cleanup actions.
  assert.match(main, /category\.id === "database"[\s\S]{0,200}data-db-offline-compact/);
  assert.match(main, /api\.previewBackupCleanup\(\)/);
  assert.match(main, /data-backup-retry/);
  assert.match(main, /data-backup-error/);
  assert.match(main, /state\.dataBackupError/);
  assert.doesNotMatch(main, /data-backup-keep/);
  assert.match(main, /data-backup-dialog/);
  assert.match(main, /window\.confirm/);
  assert.match(main, /class="data-category"/);
  // The summary card and table notes must not inherit the form helper's
  // negative margin, and narrow screens stack the table into readable rows.
  assert.ok(styles.includes(".data-management-page .field-help { margin: 0; }"));
  assert.ok(styles.includes(".data-summary { display: flex; align-items: center; justify-content: space-between; gap: 16px; padding: 14px 16px; }"));
  assert.match(styles, /@container ui-viewport \(max-width: 640px\) \{[\s\S]*?\.data-table thead \{ display: none; \}/);
  assert.match(styles, /\.data-table tr \{ display: block; padding: 12px 16px;/);
  // The global input rule makes checkboxes full-width; the B dialog resets
  // them so the label stays attached on phones.
  assert.ok(styles.includes('.data-db-checks input[type="checkbox"] { flex: 0 0 auto; width: 16px; height: 16px; min-width: 16px; margin: 0; padding: 0; accent-color: var(--color-accent); }'));
  assert.ok(styles.includes('.data-db-checks label { display: flex; align-items: center; justify-content: flex-start; gap: 8px; min-width: 0; margin: 0; color: var(--muted); font-weight: 400; }'));
  assert.match(api, /\/api\/v1\/system\/data/);
  assert.match(api, /\/api\/v1\/system\/data\/cleanup/);
  assert.match(types, /interface DataInventory/);
  assert.match(types, /interface DataCategory/);
  // Cleanup is deliberately limited to install backups and root log files; the
  // database, secrets, attachments and runtime data are never candidates.
  assert.match(backend, /strings\.HasPrefix\(entry\.Name\(\), "user-installed-"\)/);
  assert.match(backend, /case "backups":/);
  assert.match(backend, /case "logs":/);
  // A stalled backup scan returns a retryable error instead of an endless
  // dialog.
  assert.match(backend, /backupPreviewTimeout = 10 \* time\.Second/);
  assert.match(backend, /http\.StatusGatewayTimeout/);
  assert.match(backend, /directorySizeContext/);
  assert.doesNotMatch(backend, /case "attachments":/);
  assert.doesNotMatch(backend, /case "database":/);
});

test("the app shell, tab and tray share the AHA2 brand mark", async () => {
  const root = resolve(import.meta.dirname, "..");
  const index = await readFile(resolve(root, "index.html"), "utf8");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const styles = await readFile(resolve(root, "src", "styles.css"), "utf8");
  const build = await readFile(resolve(root, "..", "scripts", "build-web.mjs"), "utf8");
  const logo = await readFile(resolve(root, "..", "assets", "aha-logo.svg"), "utf8");

  // The tab, shell and tray all use the supplied dark/cyan AHA SVG mark.
  assert.match(index, /rel="icon" type="image\/svg\+xml" href="\/assets\/aha-logo\.svg"/);
  assert.match(index, /rel="icon" href="\/favicon\.ico"/);
  assert.match(main, /class="brand-mark"><img src="\/assets\/aha-logo\.svg"/);
  assert.doesNotMatch(main, /class="brand-mark">A</);
  assert.match(styles, /\.brand-mark img \{[^}]*width: 100%;[^}]*height: 100%;/);
  assert.match(logo, /fill="#0f172a"/);
  assert.match(logo, /stroke="#38bdf8"/);
  assert.match(logo, /M12 48 22 17 32 48 42 17 52 48/);
  assert.match(build, /copyFile\(resolve\(root, "assets", "aha-logo\.svg"\)/);
  assert.match(build, /copyFile\(resolve\(root, "assets", "aha2\.ico"\), resolve\(target, "favicon\.ico"\)/);
});

test("i18n catalogs and language preference are wired into the shell", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const api = await readFile(resolve(root, "src", "api.ts"), "utf8");
  const i18n = await import(pathToFileURL(resolve(root, "build", "i18n.js")).href);

  i18n.applyLocale("en-US");
  assert.equal(i18n.t("nav.projects"), "Projects");
  assert.equal(i18n.t("language.en"), "English (preview)");
  assert.equal(i18n.t("data.cleanedBackups", {count: 2, size: "3 GB"}), "Removed 2 old backups and freed 3 GB.");
  i18n.applyLocale("zh-CN");
  assert.equal(i18n.t("nav.projects"), "项目");
  assert.equal(i18n.resolveLocale("en-US"), "en-US");
  assert.equal(i18n.resolveLocale("zh-CN"), "zh-CN");

  assert.match(api, /\/api\/v1\/settings\/general/);
  assert.match(main, /id="language-setting"/);
  // Partial update: the language select sends only the language.
  assert.match(main, /api\.updateGeneralSettings\(\{language\}\)/);
  assert.match(main, /applyLocale\(result\.general\.language\)/);
  assert.match(main, /generalSettings: \{language: "auto"\}/);
});

test("list pagination clamps pages and keeps counts visible", async () => {
  const {paginateItems, paginationHTML, textMatchesQuery} = await import(pathToFileURL(resolve(import.meta.dirname, "..", "build", "ui_helpers.js")).href);
  const empty = paginateItems([], 3, 8);
  assert.deepEqual(empty, {items: [], page: 1, pages: 1, total: 0});
  const items = Array.from({length: 17}, (_, index) => index);
  assert.deepEqual(paginateItems(items, 99, 8), {items: [16], page: 3, pages: 3, total: 17});
  assert.equal(paginateItems(items, 0, 8).page, 1);
  assert.equal(paginateItems(items, 2, 8).items.length, 8);
  assert.equal(paginationHTML("models", empty), "");
  const single = paginationHTML("providers", paginateItems([1, 2], 1, 5));
  assert.match(single, /共 2 个/);
  assert.doesNotMatch(single, /data-page-kind/);
  const paged = paginationHTML("models", paginateItems(items, 2, 8));
  assert.match(paged, /data-page-kind="models"/);
  assert.match(paged, /第 2\/3 页/);
  assert.match(paged, /data-page-delta="-1"/);
  assert.match(paged, /data-page-delta="1"/);
  assert.equal(textMatchesQuery(["Claude Sonnet", "huailai"], "sonnet"), true);
  assert.equal(textMatchesQuery(["Claude Sonnet"], "codex"), false);
  assert.equal(textMatchesQuery(["x"], "  "), true);
});

test("models page paginates accounts, providers and models", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const codex = await readFile(resolve(root, "src", "codex_accounts.ts"), "utf8");
  const selection = await readFile(resolve(root, "src", "model_selection.ts"), "utf8");
  assert.match(selection, /export const MODEL_PAGE_SIZE = 20/);
  assert.match(main, /buildModelPage\(visibleModels, state\.modelPage, MODEL_PAGE_SIZE\)/);
  assert.match(main, /const PROVIDER_PAGE_SIZE = 5/);
  assert.match(main, /const CODEX_ACCOUNT_PAGE_SIZE = 3/);
  assert.match(main, /paginateItems\(state\.providers, state\.providerPage, PROVIDER_PAGE_SIZE\)/);
  assert.match(main, /paginateItems\(state\.codexAccounts, state\.codexAccountPage, CODEX_ACCOUNT_PAGE_SIZE\)/);
  assert.match(main, /id="model-search"/);
  assert.match(main, /data-1p-ignore/);
  assert.match(main, /readonly placeholder="\$\{escapeHTML\(t\("models\.searchPlaceholder"\)\)\}"/);
  assert.match(main, /backendsPanelHTML\(\)/);
  assert.match(main, /modelSearchUserInput/);
  assert.match(main, /nextView === "models"/);
  assert.match(main, /data-page-kind/);
  assert.match(codex, /footer = ""/);
});

test("built-in channel MCP is read-only and auto-injected in the MCP page", async () => {
  const root = resolve(import.meta.dirname, "..");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const mcpPage = await readFile(resolve(root, "src", "mcp_page.ts"), "utf8");
  const i18n = await readFile(resolve(root, "src", "i18n.ts"), "utf8");
  const types = await readFile(resolve(root, "src", "types.ts"), "utf8");
  const agents = await readFile(resolve(root, "src", "task_agents.ts"), "utf8");
  assert.match(types, /auto_inject\?: boolean/);
  assert.match(mcpPage, /server\.auto_inject/);
  assert.match(mcpPage, /t\("mcp\.badge\.autoInject"\)/);
  assert.match(mcpPage, /t\("mcp\.detail\.dynamic"\)/);
  assert.match(i18n, /"mcp\.badge\.autoInject": "自动注入"/);
  assert.match(i18n, /"mcp\.detail\.dynamic": "由当前 Turn 动态注入"/);
  assert.match(main, /bindMCPPage/);
  assert.match(agents, /options\.excludeBuiltin \|\| !item\.builtin/);
  assert.match(agents, /!item\.auto_inject/);
});

test("knowledge page exposes local search and read-only skill filtering", async () => {
  const root = resolve(import.meta.dirname, "..");
  const knowledge = await readFile(resolve(root, "src", "knowledge_workspace.ts"), "utf8");
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const agents = await readFile(resolve(root, "src", "task_agents.ts"), "utf8");
  const types = await readFile(resolve(root, "src", "types.ts"), "utf8");
  assert.match(knowledge, /SKILL_BATCH_SIZE = 6/);
  assert.match(knowledge, /data-knowledge-skill-more/);
  assert.doesNotMatch(knowledge, /PROJECT_BATCH_SIZE|data-knowledge-project-more/);
  assert.match(knowledge, /id="knowledge-search"/);
  assert.match(knowledge, /id="knowledge-skill-search"/);
  assert.match(knowledge, /id="knowledge-skill-scope"/);
  assert.match(knowledge, /id="knowledge-skill-project"/);
  assert.match(knowledge, /data-skill-view/);
  assert.match(knowledge, /skill-detail-dialog/);
  // Web skill content is read-only; auto-attach remains a vault preference on
  // the knowledge vault Skills tab, not a legacy editor field.
  assert.doesNotMatch(knowledge, /id="skill-editor-form"|name="auto_attach"|data-skill-new|data-skill-edit|data-skill-delete/);
  assert.match(knowledge, /knowledge\.skill\.readOnlyHint/);
  assert.match(types, /auto_attach\?: boolean/);
  assert.match(main, /autoTaskSkillIDs/);
  assert.match(main, /includeAutoDefaults/);
  assert.match(main, /apply_auto_skills: false/);
  assert.match(main, /active\.dataset\.allowRerender/);
  assert.match(agents, /auto_attach/);
  assert.doesNotMatch(knowledge, /PROPOSAL_PAGE_SIZE|data-knowledge-proposal-page/);
});

test("knowledge navigation hierarchy, mode switching, unsaved guard, and mobile directory are explicit", async () => {
  const root = resolve(import.meta.dirname, "..");
  const module = await import(pathToFileURL(resolve(root, "build", "knowledge_workspace.js")));
  const source = await readFile(resolve(root, "build", "knowledge_workspace.js"), "utf8");
  const styles = await readFile(resolve(root, "build", "styles.css"), "utf8");
  const base = {scope: "project", project_id: "project-1", status: "verified", confidence: .9, revision: 1, helped_count: 0, stale_count: 0, created_at: "", updated_at: "", sort_order: 0, is_index: false};
  const entries = [
    {...base, id: "root", parent_id: "", is_index: true, type: "navigation", title: "Knowledge home", slug: "index", body: "Index"},
    {...base, id: "navigation", parent_id: "root", type: "navigation", title: "Module map", slug: "modules", body: "Modules"},
    {...base, id: "practice", parent_id: "navigation", type: "practice", title: "Build guide", slug: "build-guide", body: "Build"},
    {...base, id: "diagnostic", parent_id: "root", type: "diagnostic", title: "Known trap", slug: "trap", body: "Trap"},
  ];
  const groups = module.groupKnowledgeEntries(entries, "root");
  assert.deepEqual(groups.map(group => group.key), ["index", "navigation", "practice", "diagnostic"]);
  assert.deepEqual(groups.map(group => group.label), ["系统索引", "导航", "实践", "诊断"]);
  assert.deepEqual(module.knowledgeBreadcrumbPath(entries[2], entries, "root").map(item => item.id), ["root", "navigation", "practice"]);
  assert.deepEqual(module.knowledgeDocumentStatus({...base, status: "candidate"}), {key: "pending", label: "待审"});
  assert.deepEqual(module.knowledgeDocumentStatus({...base, status: "conflict"}), {key: "conflict", label: "冲突"});
  assert.deepEqual(module.knowledgeDocumentStatus({...base, status: "verified"}), {key: "muted", label: "已发布"});
  assert.match(module.KNOWLEDGE_UNSAVED_WARNING, /未保存的修改/);

  const html = module.renderKnowledgeDocumentWorkspace(entries, "No knowledge.", "project");
  assert.match(html, /knowledge-read-layout directory-open/);
  assert.match(html, /knowledge-mobile-back/);
  assert.doesNotMatch(html, /data-knowledge-mode=/);
  assert.doesNotMatch(html, /data-knowledge-proposal-approve|data-skill-new/);
  assert.match(source, /knowledge-mode-\$\{activeMode\}/);
  assert.match(source, /button\.dataset\.knowledgeMode/);
  assert.match(source, /confirmDiscardEdit/);
  assert.match(source, /editState = null;\s*activeMode = "read";/);
  assert.match(source, /#knowledge\?/);
  assert.match(source, /api\.knowledgeEntry\(link\.docID\)/);
  assert.match(source, /data-knowledge-edit/);
  assert.match(source, /data-knowledge-unsaved/);
  assert.match(source, /markEditorDirty/);
  assert.match(styles, /@container ui-viewport \(max-width: 1040px\)[\s\S]*?\.knowledge-section-nav \{ order: 2; display: grid;[^}]*grid-template-columns: repeat\(4,minmax\(0,1fr\)\)/);
  assert.match(styles, /@container ui-viewport \(max-width: 640px\)[\s\S]*?\.knowledge-settings \{ position: fixed; inset: 0;/);
  assert.doesNotMatch(styles, /\.knowledge-secondary/);
});

test("knowledge section nav cannot overflow between 641 and 1040px in either locale", async () => {
  // The app sidebar leaves ~500px for the topbar at 761px. English labels held
  // on one line are wider than that, so the nav must shrink and its buttons
  // must wrap inside a four-column grid throughout the sidebar-present band.
  // This is the deterministic stand-in for viewport samples at 761/800/900/960.
  const styles = await readFile(resolve(import.meta.dirname, "..", "src", "styles.css"), "utf8");
  assert.doesNotMatch(styles, /\.knowledge-section-nav \{[^}]*flex: 0 0 auto/);
  assert.match(styles, /\.knowledge-section-nav \{[^}]*flex: 0 1 auto;[^}]*min-width: 0/);
  const band = styles.match(/@container ui-viewport \(max-width: 1040px\) \{\r?\n  \.knowledge-section-nav \{[\s\S]*?\n\}/);
  assert.ok(band, "the 641-1040px band must own the folded nav rule");
  assert.match(band[0], /\.knowledge-section-nav \{ order: 2; display: grid; flex: 1 1 100%;[^}]*grid-template-columns: repeat\(4,minmax\(0,1fr\)\); width: 100%/);
  assert.match(band[0], /\.knowledge-section-nav button \{[^}]*min-width: 0;[^}]*white-space: normal/);
  // At the narrow end "Pending proposals" plus its badge exceeds the ~112px
  // column unless the label shrinks and the badge can fall to a second line.
  assert.match(band[0], /\.knowledge-section-nav button \{[^}]*flex-wrap: wrap;[^}]*font-size: 12px/);
  assert.match(band[0], /\.knowledge-section-nav \.knowledge-pending-count \{ margin-left: 0; \}/);
  // Search and refresh follow the folded nav instead of squeezing it.
  assert.match(band[0], /\.knowledge-search-box \{ order: 5; \}/);
  assert.match(band[0], /#knowledge-refresh \{ order: 5; flex: 0 0 auto; \}/);
});

test("boot starts auth and general settings in parallel", async () => {
  const source = await readFile(resolve(import.meta.dirname, "..", "src", "main.ts"), "utf8");
  const authStart = source.indexOf("const authRequest = api.authStatus()");
  const generalStart = source.indexOf("const generalRequest = api.generalSettings()");
  const awaitAuth = source.indexOf("await authRequest");
  // Both GETs must be in flight before either response is awaited; the locale
  // is still applied only after the session reports an authenticated owner.
  assert.ok(authStart >= 0, "auth request start is missing");
  assert.ok(generalStart > authStart, "general settings must start right after auth");
  assert.ok(awaitAuth > generalStart, "the boot must not await auth before starting settings");
  assert.match(source, /if \(state\.auth\.authenticated\) \{\s*const general = await generalRequest;/);
});

test("production web splits route chunks and keeps the first-screen budget", async t => {
  const root = resolve(import.meta.dirname, "..");
  const dist = resolve(root, "dist");
  const index = await readFile(resolve(dist, "index.html"), "utf8");
  const scripts = [...index.matchAll(/<(?:script|link)\b[^>]*\b(?:src|href)="([^"]*\.js[^"]*)"/g)].map(match => match[1]).filter(path => path.startsWith("/app."));
  // A modulepreload plus the module script, both on the same URL: one fetch.
  assert.equal(scripts.length, 2, "first screen must request a single JS entry");
  assert.equal(new Set(scripts).size, 1);
  assert.match(scripts[0], /^\/app\.[a-f0-9]{12}\.js\?v=[a-f0-9]{12}$/);
  const version = scripts[0].split("?v=")[1];
  const bundleName = scripts[0].slice(1).split("?")[0];
  const entries = await readdir(dist);
  const jsNames = entries.filter(name => name.endsWith(".js"));
  assert.ok(jsNames.includes(bundleName), "entry chunk must be present");
  assert.ok(jsNames.length > 1, "route pages must be emitted as separate chunks");
  for (const page of ["knowledge_workspace", "mcp_page", "resources", "channels", "mail_task", "codex_accounts", "claude_accounts", "prompt_admin", "proxy_settings", "sync_settings", "data_retention", "system_update", "project_list", "workspace_viewer", "pet_desk", "model_add_dialog"]) {
    assert.ok(jsNames.some(name => name.startsWith(`${page}.`)), `${page} must be a route chunk`);
  }

  // Walk only static imports: these are what the browser needs before the first
  // screen can paint. Dynamic imports are fetched when the user opens that page.
  const seen = new Map();
  const queue = [bundleName];
  const importRe = /(?:from|import)\s*["']\.\/([^"'?]+\.js)(?:\?[^"']*)?["']/g;
  while (queue.length) {
    const name = queue.shift();
    if (seen.has(name)) continue;
    const text = await readFile(resolve(dist, name), "utf8");
    seen.set(name, text);
    for (const match of text.matchAll(importRe)) {
      assert.ok(jsNames.includes(match[1]), `${name} imports missing chunk ${match[1]}`);
      queue.push(match[1]);
    }
  }
  const bundle = seen.get(bundleName);
  assert.ok([...seen.values()].some(text => text.includes("/api/v1/auth/status")), "first-screen chunks are missing the boot API");
  // Every chunk that the entry can fetch at runtime must carry the same build
  // version, otherwise the immutable-cache policy would mix two builds.
  const dynamicRe = /import\("\.\/([^"'?]+\.js)\?v=([a-f0-9]{12})"\)/g;
  const dynamicImports = [...bundle.matchAll(dynamicRe)];
  assert.ok(dynamicImports.length >= 5, "entry must lazy-load the heavy route pages");
  const claudeChunk = jsNames.find(name => name.startsWith("claude_accounts."));
  assert.ok(dynamicImports.some(([, name]) => name === claudeChunk), "the Claude accounts panel must lazy-load from the entry");
  assert.ok(!seen.has(claudeChunk), "the Claude accounts panel must stay out of the first-screen chunks");
  const updateChunk = jsNames.find(name => name.startsWith("system_update."));
  assert.ok(dynamicImports.some(([, name]) => name === updateChunk), "system update must lazy-load from the entry");
  assert.ok(!seen.has(updateChunk), "system update must stay out of the first-screen chunks");
  // The startup badge check is intentionally in the entry (it must run without
  // opening the panel). Everything else about the update page stays lazy.
  assert.ok([...seen.values()].every(text => !/\/api\/v1\/system\/update(?!\/check)/.test(text)), "version data must stay in the lazy update chunk");
  for (const [, name, chunkVersion] of dynamicImports) {
    assert.ok(jsNames.includes(name), `dynamic import target ${name} is missing`);
    assert.equal(chunkVersion, version, `${name} has a different build version`);
  }
  // Baseline before route splitting: 263,232 bytes (sha 260,508 in the task
  // brief). The entry plus its static chunks must stay under 256,640 bytes; the
  // 15 lazy route chunks are not part of the first-screen transfer. The last
  // 256 bytes are the Task detail's Escape/back focus-return path (task-474):
  // main was already within 5 bytes of the 256,000 budget before it. task-495
  // added the persistent #app-status live region and its visually-hidden rule
  // (295 gzip bytes), so the ceiling moved by exactly 256 rather than staying
  // on a number the new code cannot meet. task-497 added +128 for the live
  // approval-list refresh (SSE-driven background reload, keep-the-old-list
  // error state, and a re-read when entering approvals); measured 256,568.
  // task-523 opened the data management cleanup dialogs (per-category B-K
  // dialogs, conversation cleanup, fixed one-backup preview, database
  // offline compaction guide) and added their zh/en copy; measured 261,096, ceiling 262,144.
  // task-546 grouped the task-picker skills into global/project sections with
  // owning-project sub-groups; measured 262,569, ceiling 263,168.
  // task-554 added in-place data-management dialog progress/result refresh;
  // measured 263,933, ceiling 264,192.
  // task-560 added the shared-browser resource sheet, the manual shared-control
  // mode switch and its lazy Task panel entry; measured 265,275, ceiling
  // 266,240.
  // task-564 added the offline compaction guide and its zh/en copy; combined
  // measurement 265,696, still within the main ceiling 266,240.
  // task-573 gave the Resources page its .page container and the browser empty
  // state a stacked layout, and taught the pet to dock clear of headings,
  // toolbars and empty-state actions; measured 266,308, then 266,371 after
  // task-576's saved-position occlusion check; ceiling 266,496.
  // task-580 added stage-specific preflight labels plus the paused pending
  // "unknown"/recheck copy; measured 266,728, ceiling 267,008.
  // task-579 moved the shared-control browser panel to profile-exclusive control
  // (tab activate/close, bookmarks, release/transfer) and its empty-state copy;
  // its branch measured 266,804, ceiling 267,264. The merged first-screen
  // payload measured 266,948 bytes; the ceiling is the next 256-byte boundary,
  // keeping the task-580 and task-579 changes under one shared budget.
  // task-589 split the browser popover from the main control surface
  // (Edge-style tab strip, address bar, horizontal bookmark bar with overflow
  // menu, local start page) and reworked its stylesheet rules; measured
  // 268,110, ceiling is the next 256-byte boundary.
  // task-657 added the prompt page edit-mode and scenario-preview dialog
  // styles; measured 268,606, so the ceiling moves to the next boundary.
  // task-662 added the Pet Task's cross-project skill picker (search input,
  // disabled/version metadata, per-project labels); measured 269,595, so the
  // ceiling moved to the next 256-byte boundary.
  // The product-2-5 integration measured 270,412 on the merged branch (task-666)
  // before the shared model-source picker module was emitted by this build.
  // task-664's source picker keeps its Chinese copy in the lazy module but
  // pairs it through i18n's tr(), so the 22 English strings live in the
  // first-screen catalog; after adding model_source_picker to the module build
  // the same mask-version, level-5 gzip measurement is 218,689 JS + 52,283 CSS
  // = 270,972. The ceiling is the next 256-byte boundary above that.
  // The Task Memory tool became the five-section state card (status, next
  // steps, constraints, open questions, folded goal timeline) with its rules
  // and copy; measured 271,827, so the ceiling moves to the next boundary.
  // The pet settings gained the daily free-time allowance (field, usage label
  // and their English copy); measured 272,123, next boundary.
  // Unifying the pet settings note on "owner" changed how the copy gzips;
  // measured 272,133, next boundary.
  // The no-character pet appearance adds the choice copy, the shared
  // visibility decision and the hidden-avatar guards; measured 272,558, next
  // 256-byte boundary.
  // task-711 moved the terminal IO log to append-only files and added the
  // data-retention copy (Chinese and English) plus its render function to the
  // shared first-screen bundle; the packaging run measured 272,805 (272,808 in
  // this worktree), so the ceiling moves to the next 256-byte boundary.
  // task-726 split ADB into USB direct / wireless debugging / network direct:
  // the Task hardware panel, the takeover form and the short en-US labels in
  // the shared bundle gained the per-form labels, endpoints and fields (+480
  // JS, +41 CSS over main's 272,829); measured 273,350, next 256-byte boundary.
  // ADB 三模式新增 UI，实测 273,350，owner 侧分身上限 +512 字节（272,896 → 273,408）。
  // task-728 unified pet model: the readonly chat field, its shared Chinese/English
  // copy and the unavailable-state style add 136 bytes over 273,408; measured
  // 273,544 on its own branch before task-730 merged in.
  // task-730 的任务详情三栏布局把图标侧栏、任务带（范围文案、卡片、收起
  // rail）和按任务隔离的草稿存储放进首屏包；同一掩码版本、level-5 实测
  // 275,929 JS+CSS，ceil 到下一个 256 字节边界。
  // r2 修复任务带实时更新（patchTaskBand / syncTaskListTask）、上传与失败
  // 发送的草稿回写，以及浮层 Esc；实测 276,244，ceil 到下一个边界。
  // 合入 task-728 后同一掩码、level-5 实测 276,402 JS+CSS，ceil 到下一个
  // 256 字节边界。
  // task-736 把权限申请并入渠道页、加紧凑成员筛选并收敛任务带字号，
  // 同一掩码、level-5 实测 278,188 JS+CSS，ceil 到下一个 256 字节边界。
  // task-737 owner browser control adds the read-only/control bar, its toggle
  // and hint, the control-mode stage highlight and the transparent IME sink to
  // the same global stylesheet. After merging task-736 + task-737, the same
  // mask version and level-5 measurement is 278,511 JS+CSS; ceil to the next
  // 256-byte boundary.
  // task-755 keeps short-screen navigation/account controls reachable and uses
  // a distinct channel glyph. From 6a5099d to 406feb3, the same masked-query,
  // level-5 build adds 69 JS + 145 CSS bytes: 224,510 + 54,070 = 278,580
  // (Windows release run: 278,583). Ceil to the next 256-byte boundary.
  // task-766 loads the checklist and its copy in a route chunk. Its entry
  // points, login focus fix, and shared styles measure 279,997 bytes total.
  // task-769 adds the task header entry, shared locale strings and viewer
  // styles. Viewer logic loads as a route chunk. Measured 283,226 bytes.
  // task-813 turns the pet workbench overview into the desk: its renderer and
  // zh/en copy (+3,769 JS, about 1,070 of it copy) and its styles (+630 CSS).
  // From 0ae8f66 (283,378) the same masked-query, level-5 build measures
  // 287,777. Ceil to the next 256-byte boundary.
  // task-813 step two moves the desk, last-7-days and records renderers into
  // the pet_desk route chunk (loaded when the workbench opens) and adds the
  // step-two styles to the shared stylesheet. From 3e514e1 (230,884 JS +
  // 56,892 CSS = 287,776) the same masked-query, level-5 build measures
  // 228,415 JS + 57,027 CSS = 285,442. Ceil to the next 256-byte boundary.
  // task-813 step three regroups the records tab and adds the knowledge line.
  // Its renderers and copy stay in the pet_desk chunk; the first screen gains
  // the records-tab wiring in main.ts and the records styles. From 5898f80
  // (285,442) the same masked-query, level-5 build measures 228,671 JS +
  // 57,313 CSS = 285,984. Ceil to the next 256-byte boundary.
  // task-813 layout turns the wide overview into a one-screen board. The
  // renderers, the expand copy and the board markup stay in the pet_desk
  // chunk; the first screen gains the board styles in the shared stylesheet
  // and one bind call in main.ts. From 061d1cf (228,671 JS + 57,418 CSS =
  // 286,089) the same masked-query, level-5 build measures 228,679 JS +
  // 58,080 CSS = 286,759. Ceil to the next 256-byte boundary.
  // task-813 round 4 (owner feedback on 0.5.578): open follow lists, the
  // approvals tab folded into records, inline approve/reject, the Alt+P
  // shortcut, live overview refresh and the icon-rail sidebar. Renderers and
  // copy stay in the pet_desk chunk; the first screen gains the routing and
  // refresh wiring in main.ts and the shared styles. Measured per commit with
  // the same masked-query, level-5 build from 4812d34 (228,679 JS + 58,080
  // CSS = 286,759); ceil to the next 256-byte boundary.
  //   approvals tab into records: 228,948 JS + 58,204 CSS = 287,152.
  //   Alt+P shortcut: 229,214 JS + 58,204 CSS = 287,418.
  //   live overview refresh (timing, place keeping and the elapsed tick are
  //   in the chunk; main.ts keeps the event, visibility and focus hooks):
  //   229,615 JS + 58,223 CSS = 287,838.
  //   icon-rail sidebar on the workbench: 229,645 JS + 58,250 CSS = 287,895.
  //   inline approve / reject (controller and copy in the chunk; main.ts
  //   wires it, the styles are shared): 229,795 JS + 58,432 CSS = 288,227.
  //   rail workspace column fix: 229,795 JS + 58,440 CSS = 288,235.
  // task-813 4A adds the workstream renderer and bilingual state-card copy.
  // From 17657f5 (228,679 JS + 58,080 CSS = 286,759), the same masked
  // level-5 build measures 229,326 JS + 58,080 CSS = 287,406 (647 bytes
  // of JS). Ceil to the next 256-byte boundary.
  // Round 4 and 4A land together. The merged tree, same masked-query, level-5
  // build: 230,425 JS + 58,440 CSS = 288,865. Ceil to the next 256-byte
  // boundary.
  // task-813 4B/4C add the overview wiring and shared styles. The
  // lifecycle content is fetched only when a task title is opened. From
  // 71b9cac (230,425 JS + 58,440 CSS = 288,865), the same masked-query,
  // level-5 build measures 230,636 JS + 58,991 CSS = 289,627. Ceil to the
  // next 256-byte boundary.
  // task-813 step five, two branches from 9f99439 (230,637 JS + 59,005 CSS =
  // 289,642). The progress table's shared styles and state-card wiring alone
  // measure 230,906 JS + 60,254 CSS = 291,160; the settings switch and the
  // recommendation wiring alone measure 231,033 JS + 59,039 CSS = 290,072.
  // Merged, with the progress table's row headers restyled: 231,272 JS +
  // 60,308 CSS = 291,580. Ceil to the next 256-byte boundary.
  // task-813 step seven adds shared settings state and records layout styles.
  // 7f631e6 measures 231,272 JS + 60,308 CSS = 291,580 before the change.
  // The same masked level-5 build now measures 232,528 JS + 61,254 CSS =
  // 293,782. Ceil to the next 256-byte boundary.
  // Step six scales the shared shell and adds a parser-blocking script for
  // the boot paint. Base 37f8e9c is 289,642 bytes with the same masked level-5
  // gzip, and this build is 232,013 JS + 59,448 CSS + 491 bootstrap bytes.
  // Steps five to seven merged: 233,923 JS + 62,063 CSS and boot script =
  // 295,986. Ceil to the next 256-byte boundary.
  // Step eight's footer shares rendering helpers but adds styles and
  // keeps the focused weekly scroller through a refresh. Measured with
  // masked-query level-5 gzip, including the scale bootstrap:
  // c31e23e 233,992 JS + 61,566 CSS + 491 bootstrap = 296,049 bytes.
  // The footer is 234,053 JS + 61,951 CSS + 491 bootstrap = 296,495 bytes.
  // Step eight adds the watch strip and recent table. The three-state
  // actions and list labels stay in the lazy desk module. Base c31e23e:
  // 233,992 JS + 61,566 CSS + 491 bootstrap = 296,049. Watch branch:
  // 234,008 JS + 61,682 CSS + 491 bootstrap = 296,181.
  // Both halves of step eight merged, with the merge-time layout rules:
  // 234,086 JS + 62,594 CSS and boot script = 296,680. Ceil to the next
  // 256-byte boundary.
  // Step nine, both halves merged: the records UI and timestamp fixes plus
  // the overview space rules. From 81f431c (234,086 JS + 62,103 CSS + 491
  // bootstrap = 296,680), the merge measures 234,184 + 62,585 + 491 =
  // 297,260 bytes. Ceil to the next 256-byte boundary.
  // Channel-send approvals add recipient previews to cards and dialogs.
  // Base 29acf16 measures 234,324 JS + 62,653 CSS + 491 bootstrap =
  // 297,468 bytes. The same build now measures 234,656 + 62,687 + 491 =
  // 297,834 bytes. Ceil to the next 256-byte boundary.
  // Step eleven merged: focused overview, mobile cards, scoped workbench
  // reads, warm cache and ledger actions. From b1b1464 (297,834 bytes), the
  // merge measures 235,033 JS + 63,148 CSS + 491 bootstrap = 298,672 bytes.
  // Ceil to the next 256-byte boundary.
  // Workspace detection and the shared agy Official picker (task-852) take
  // the measured bundle from 298,683 to 299,404 bytes. Keep the 256-byte rule.
  // Task search and localized UI updates (task-918) extend the shared shell.
  // The pet/channel fallback-model editor (task-1072) adds one settings block
  // to the shared assistant shell; the 256-byte rule gains four boundaries.
  // task-1083 moves the Workspace Viewer's rules into workspace-viewer.css
  // (loaded with the viewer chunk, about 1.7 KB gzip) and spends part of that
  // on the font-size setting and the pet workspace link: 302,817 on 01de614,
  // 302,606 after. The budget stays.
  // task-1086 saves the interface scale and font size on the server and ships
  // ui-scale.js minified (its comments were 40% of its bytes): 302,596 on
  // d0441ce, 302,627 after. The budget stays.
  // task-1093 derives reasoning tiers and the Fast switch from the selected
  // model (runtime_picker, task_agents), forces account reloads after a refresh
  // and keeps the newest pet catalog load (ui_helpers, main, assistant): the
  // same build measures 302,273 on ad19241 and 303,408 after. Ceil to the next
  // 256-byte boundary. The task-1094 review fixes (cache epochs, Fast sent
  // only when submittable, newest pet settings open wins) measure 303,615
  // after trimming. The budget stays.
  // The second task-1094 round guards every account-list write against a
  // stale read (isCurrent), invalidates before the reload and omits fast_mode
  // when the switch is disabled: 303,615 on 7c2f985, 303,658 after trimming.
  // Ceil to the next 256-byte boundary.
  // task-1096 routes data-view-link entries (task panels → Resources) and
  // leaves the task detail on hashchange; the four duplicated panel-stop
  // blocks became one helper: 303,649 on 69bca59, 303,868 after trimming.
  // The budget stays.
  // task-1098 names the open tool in a stalled Round card, hides superseded
  // backend stream placeholders in the live conversation and stops anchoring
  // the search palette: 303,868 on 63849e5 (main with task-1096), 304,125
  // after merging and trimming. One 256-byte step.
  // task-1099 turns the setup guide into a dialog and moves all of its rules
  // (and the return bar's) into onboarding.css, loaded only when the guide
  // opens: 304,125 on 0dd1683 (task-1098 included), 303,920 after. The
  // budget stays.
  // With the Feishu group webhook styles, v0.5.677 measured 304,292 bytes
  // in Windows packaging. Round up to the next 256-byte boundary.
  // task-1172: raise the budget to 400 KiB (409,600 B) per owner request.
  // Baseline sits at ~304,381 B, leaving ~105 KB of headroom so release hash
  // fluctuations and normal feature growth do not repeatedly trip the gate.
  const FIRST_SCREEN_GZIP_BUDGET = 409600;
  // The version query parameter is a content hash and its hex digits change
  // how the same code gzips: main already sits exactly on the budget, so a
  // hash-only change could trip it without growing the payload. Mask the
  // version to a fixed token of the same length before measuring so the budget
  // tracks the code rather than hash luck.
  const firstScreenGzip = text => gzipSync(Buffer.from(text.replace(/\?v=[a-f0-9]{12}/g, "?v=3f9a1c7e5b2d")), {level: 5}).length;
  const gzipped = [...seen.values()].reduce((total, text) => total + firstScreenGzip(text), 0);
  // The pet desk renderers stay in their route chunk (task-813 step two).
  const deskChunk = jsNames.find(name => name.startsWith("pet_desk."));
  const deskSource = await readFile(resolve(dist, deskChunk), "utf8");
  assert.ok(deskSource.includes("pet-desk-insights"));
  assert.ok(deskSource.includes("Pet recommendation"));
  assert.ok([...seen.values()].every(text => !text.includes("Pet recommendation") && !text.includes("按建议办")), "recommendation copy stays in the lazy desk chunk");
  const lifecycleChunk = jsNames.find(name => name.startsWith("pet_lifecycle."));
  assert.ok(deskSource.includes(`import("./${lifecycleChunk}?v=${version}")`), "the lifecycle renderer loads only from the desk");
  const lifecycleCopy = "No turning points recorded.";
  assert.ok((await readFile(resolve(dist, lifecycleChunk), "utf8")).includes(lifecycleCopy));
  assert.ok(!deskSource.includes(lifecycleCopy) && [...seen.values()].every(text => !text.includes(lifecycleCopy)), "lifecycle content stays in its own lazy chunk");
  assert.ok([...seen.values()].every(text => !text.includes("pet-desk-insights") && !text.includes("pet-record-toc-sub")), "desk and records renderers stay in the lazy chunk");
  assert.ok([...seen.values()].every(text => !text.includes("它答应的事") && !text.includes("What it promised")), "records copy stays in the lazy chunk");
  const repositoryNotice = "Reading registered submodules timed out.";
  const viewerChunk = jsNames.find(name => name.startsWith("workspace_viewer."));
  assert.ok((await readFile(resolve(dist, viewerChunk), "utf8")).includes(repositoryNotice));
  assert.ok([...seen.values()].every(text => !text.includes(repositoryNotice)), "viewer copy stays in the lazy chunk");
  const guideChunk = jsNames.find(name => name.startsWith("onboarding."));
  const guideSource = await readFile(resolve(dist, guideChunk), "utf8");
  assert.ok(guideSource.includes("onboarding-dialog") && guideSource.includes("Wake your pet"), "the setup guide renders from its lazy chunk");
  assert.ok([...seen.values()].every(text => !text.includes("Wake your pet") && !text.includes("唤醒宠物")), "setup guide copy stays in the lazy chunk");
  assert.ok([...seen.values()].some(text => text.includes('"/onboarding.css"')), "the guide stylesheet loads with the guide chunk");
  const guideCSS = await readFile(resolve(dist, "onboarding.css"), "utf8");
  assert.match(guideCSS, /dialog\.onboarding-dialog\{[^}]*width:min\(720px/);
  assert.match(guideCSS, /\.onboarding-return-bar\{/);
  assert.ok(gzipped <= FIRST_SCREEN_GZIP_BUDGET, `first-screen JS gzip is ${gzipped} bytes`);
  const stylesheet = index.match(/rel="stylesheet" href="([^"]+)"/)?.[1];
  assert.match(stylesheet, /^\/styles\.[a-f0-9]{12}\.css$/);
  // The first paint transfers the stylesheet too; budget the whole screen.
  const stylesheetGzip = firstScreenGzip(await readFile(resolve(dist, stylesheet.slice(1)), "utf8"));
  const bootstrapGzip = firstScreenGzip(await readFile(resolve(dist, "assets/assistant/ui-scale.js"), "utf8"));
  t.diagnostic(`first-screen gzip: ${gzipped + stylesheetGzip + bootstrapGzip} B (limit ${FIRST_SCREEN_GZIP_BUDGET} B)`);
  assert.ok(gzipped + stylesheetGzip + bootstrapGzip <= FIRST_SCREEN_GZIP_BUDGET,
    `first-screen JS+CSS gzip is ${gzipped + stylesheetGzip + bootstrapGzip} bytes`);
  const scaleScript = "/assets/assistant/ui-scale.js";
  assert.ok(index.indexOf(`<script src="${scaleScript}"></script>`) < index.indexOf("<body>"));
  assert.match(index, /<script src="\/assets\/assistant\/ui-scale\.js"><\/script>/);
  assert.equal((index.match(/<script\b/g) || []).length, 2, "scale bootstrap and one app module");
  assert.ok(!index.includes('src="/app.js"'));
});

test("the lazy knowledge vault settings panel shares the versioned i18n singleton", async () => {
  const root = resolve(import.meta.dirname, "..");
  const [appSource, panelSource] = await Promise.all([
    readFile(resolve(root, "build", "app.js"), "utf8"),
    readFile(resolve(root, "build", "knowledge_vault_settings.js"), "utf8"),
  ]);
  const appImport = appSource.match(/from "\.\/(i18n\.js\?v=[a-f0-9]{12})"/)?.[1];
  const vaultSource = await readFile(resolve(root, "build", "knowledge_vault.js"), "utf8");
  assert.doesNotMatch(appSource, /knowledge_vault_settings\.js/);
  assert.match(vaultSource, /knowledge_vault_settings\.js\?v=[a-f0-9]{12}/);
  const panelImport = panelSource.match(/from "\.\/(i18n\.js\?v=[a-f0-9]{12})"/)?.[1];
  assert.ok(appImport, "app.js must import the versioned i18n singleton");
  assert.ok(panelImport, "knowledge_vault_settings.js must import the versioned i18n singleton");
  // The lazy panel is loaded after the shell applied the saved locale. Sharing
  // the exact URL keeps one i18n instance, so applyLocale("en-US") reaches it.
  assert.equal(panelImport, appImport);
});
