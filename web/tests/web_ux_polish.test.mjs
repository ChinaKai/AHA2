import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const importBuilt = name => import(pathToFileURL(resolve(root, "build", `${name}.js`)).href);

const backends = await importBuilt("backends");
const taskFilters = await importBuilt("task_filters");
const projectList = await importBuilt("project_list");
const hardwareResources = await importBuilt("hardware_resources");
const hardwareBuiltSource = await readFile(resolve(root, "build", "hardware_resources.js"), "utf8");
const versionedI18n = hardwareBuiltSource.match(/from\s+"(\.\/i18n\.js(?:\?v=[^"]+)?)"/)?.[1] || "./i18n.js";
const i18n = await import(new URL(versionedI18n, pathToFileURL(resolve(root, "build", "hardware_resources.js"))).href);

test("models page collapses static backend cards by default and widens model search", async () => {
  const html = backends.backendsPanelHTML();
  assert.match(html, /<details class="supported-backends-details">/);
  assert.doesNotMatch(html, /<details[^>]*\bopen\b/);
  assert.match(html, /<summary class="panel-head supported-backends-summary">/);
  assert.match(html, /data-backend-id="dsh"/);

  const css = await readFile(resolve(root, "src", "styles.css"), "utf8");
  assert.match(css, /\.supported-backends-summary > \.supported-backends-summary-main\s*\{[^}]*font-size:\s*var\(--font-size-14\)/);
  assert.match(css, /\.supported-backends-summary-main > strong\s*\{[^}]*font-size:\s*var\(--font-size-14\)/);
  assert.match(css, /\.backend-card-head\s*\{[^}]*flex-wrap:\s*nowrap/);
  assert.match(css, /\.backend-doc-link\s*\{[^}]*white-space:\s*nowrap/);
  assert.match(css, /\.model-search\s*\{[^}]*width:\s*min\(320px,\s*100%\)/);

  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  assert.match(main, /id="model-search"[^>]*placeholder="\$\{escapeHTML\(t\("models\.searchPlaceholder"\)\)\}"/);
  assert.match(main, /t\("tasks\.filter\.triggerTitle",\s*\{label\}\)/);
  assert.doesNotMatch(main, /`按\$\{label\}筛选`/);
});

test("task list formats compact token counts with unit promotion", () => {
  const {formatCompactTokenCount} = taskFilters;
  assert.equal(formatCompactTokenCount(0), "0");
  assert.equal(formatCompactTokenCount(-5), "0");
  assert.equal(formatCompactTokenCount(999), "999");
  assert.equal(formatCompactTokenCount(1_000), "1K");
  assert.equal(formatCompactTokenCount(12_500), "12.5K");
  assert.equal(formatCompactTokenCount(999_950), "1M");
  assert.equal(formatCompactTokenCount(1_250_000), "1.25M");
  assert.equal(formatCompactTokenCount(192_300_000), "192.3M");
  assert.equal(formatCompactTokenCount(999_950_000), "1B");
  assert.equal(formatCompactTokenCount(1_030_000_000), "1.03B");
  assert.equal(formatCompactTokenCount(13_461_383_756), "13.46B");
});

test("task list picks updated_at as activity timestamp and falls back to created_at", () => {
  const {taskListActivityTimestamp} = taskFilters;
  assert.deepEqual(
    taskListActivityTimestamp({updated_at: "2026-12-18T10:00:00Z", created_at: "2026-08-01T08:00:00Z"}),
    {at: "2026-12-18T10:00:00Z", isUpdated: true},
  );
  assert.deepEqual(
    taskListActivityTimestamp({updated_at: "0001-01-01T00:00:00Z", created_at: "2026-08-01T08:00:00Z"}),
    {at: "2026-08-01T08:00:00Z", isUpdated: false},
  );
  assert.deepEqual(
    taskListActivityTimestamp({updated_at: "", created_at: "2026-08-01T08:00:00Z"}),
    {at: "2026-08-01T08:00:00Z", isUpdated: false},
  );
  assert.deepEqual(
    taskListActivityTimestamp({updated_at: "invalid", created_at: ""}),
    {at: "", isUpdated: false},
  );
});

test("status filter summary names 1-2 selected statuses and compacts 3+ or all", () => {
  const {formatTaskFilterSummary} = taskFilters;
  const base = {
    kind: "status",
    totalCount: 3,
    allLabel: "全部状态",
    selectedCountText: count => `已选 ${count} 项`,
    separator: "、",
  };
  assert.equal(formatTaskFilterSummary({...base, selectedLabels: [], selectedCount: 0}), "全部状态");
  assert.equal(formatTaskFilterSummary({...base, selectedLabels: ["未完成"], selectedCount: 1}), "未完成");
  assert.equal(formatTaskFilterSummary({...base, selectedLabels: ["未完成", "异常"], selectedCount: 2}), "未完成、异常");
  assert.equal(formatTaskFilterSummary({...base, selectedLabels: ["未完成", "已完成", "异常"], selectedCount: 3}), "全部状态");
  assert.equal(
    formatTaskFilterSummary({...base, totalCount: 5, selectedLabels: ["A", "B", "C"], selectedCount: 3}),
    "已选 3 项",
  );
  assert.equal(
    formatTaskFilterSummary({...base, separator: ", ", allLabel: "All statuses", selectedLabels: ["Open", "Error"], selectedCount: 2}),
    "Open, Error",
  );
  // Non-status filters keep compact counts when multiple options are picked.
  assert.equal(
    formatTaskFilterSummary({...base, kind: "project", selectedLabels: ["AHA2", "Other"], selectedCount: 2}),
    "已选 2 项",
  );
});

test("task_pet uses managed summary on task list and Ctrl+K deduplicates page/action entries", async () => {
  assert.equal(taskFilters.isPetSystemTask({id: "task_pet"}), true);
  assert.equal(taskFilters.isPetSystemTask({id: "task_1205"}), false);

  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  assert.match(main, /isPetSystemTask\(task\)/);
  assert.match(main, /tasks\.petSummaryActive/);
  assert.match(main, /tasks\.petSummaryIdle/);
  assert.doesNotMatch(main, /action\("open-models"/);
  assert.doesNotMatch(main, /action\("open-approvals"/);
});

test("projects sort by active tasks then last task activity and split system projects into a separate section", async () => {
  const projects = [
    {id: "p_idle_new", name: "Idle New", project_type: "folder", task_count: 1, active_task_count: 0, updated_at: "2026-12-18T12:00:00Z", last_task_active_at: "2026-12-01T00:00:00Z"},
    {id: "p_aha2", name: "AHA2", project_type: "git", task_count: 240, active_task_count: 2, updated_at: "2026-09-01T00:00:00Z", last_task_active_at: "2026-12-18T11:55:00Z"},
    {id: "p_recent_busy", name: "Recent No Active", project_type: "git", task_count: 50, active_task_count: 0, updated_at: "2026-10-01T00:00:00Z", last_task_active_at: "2026-12-18T11:50:00Z"},
    {id: "p_active_older", name: "Active Older", project_type: "folder", task_count: 10, active_task_count: 1, updated_at: "2026-11-01T00:00:00Z", last_task_active_at: "2026-12-18T10:00:00Z"},
    {id: "project_pet", name: "宠物", project_type: "system", task_count: 1, active_task_count: 1, updated_at: "2026-12-18T12:00:00Z", last_task_active_at: "2026-12-18T12:00:00Z"},
    {id: "p_feishu", name: "渠道 · 飞书", project_type: "channel", task_count: 8, active_task_count: 0, updated_at: "2026-12-17T00:00:00Z", last_task_active_at: "2026-12-17T00:00:00Z"},
  ];
  const isSystem = p => p.project_type === "system" || p.project_type === "channel";
  const {business, system} = projectList.partitionAndSortProjects(projects, isSystem);
  assert.deepEqual(business.map(p => p.id), ["p_aha2", "p_active_older", "p_recent_busy", "p_idle_new"]);
  assert.deepEqual(system.map(p => p.id), ["project_pet", "p_feishu"]);

  const html = projectList.renderProjectList({
    projects,
    workspaces: [],
    activeTaskCount: 4,
    knowledgeCount: 10,
    isSystemProject: isSystem,
    projectTypeLabel: type => type || "folder",
    header: "<header></header>",
    form: "",
    pagination: "",
    escapeHTML: value => String(value ?? ""),
    workspaceEntryHTML: () => "",
  });
  assert.match(html, /data-business-projects-panel/);
  assert.match(html, /data-system-projects-panel/);
  const businessIndex = html.indexOf('data-project="p_aha2"');
  const systemPanelIndex = html.indexOf("data-system-projects-panel");
  const petIndex = html.indexOf('data-project="project_pet"');
  assert.ok(businessIndex > 0 && systemPanelIndex > businessIndex && petIndex > systemPanelIndex);

  const css = await readFile(resolve(root, "src", "styles.css"), "utf8");
  assert.match(css, /\.project-row \.project-task-count small[\s\S]{0,80}white-space:\s*nowrap/);
});

test("pet progress lines widen step/blocker columns and settings aligns width + warm release links", async () => {
  const css = await readFile(resolve(root, "src", "styles.css"), "utf8");
  const widths = [1, 2, 3, 4, 5].map(n => {
    const match = css.match(new RegExp(`\\.pet-progress-lines col:nth-child\\(${n}\\)\\s*\\{\\s*width:\\s*(\\d+)%`));
    assert.ok(match, `missing width for pet-progress-lines col ${n}`);
    return Number(match[1]);
  });
  assert.equal(widths.reduce((sum, value) => sum + value, 0), 100);
  assert.ok(widths[2] > widths[4], "走到哪 column must be wider than 怎么解");
  assert.ok(widths[3] > widths[4], "卡点 column must be wider than 怎么解");

  assert.match(css, /\.settings-layout\s*\{[^}]*width:\s*100%;\s*margin:\s*0;\s*padding:\s*30px;/);
  assert.match(css, /\.settings-content\s*\{\s*width:\s*100%;\s*margin:\s*0;/);
  assert.doesNotMatch(css, /\.settings-wide/);
  assert.match(css, /:root:has\(\.settings-layout\)\s*\{\s*scrollbar-gutter:\s*stable/);
  assert.match(css, /#system-update a,\s*\.system-update-link\s*\{[^}]*color:\s*var\(--color-accent-ink\)/);
  const systemUpdate = await readFile(resolve(root, "src", "system_update.ts"), "utf8");
  assert.match(systemUpdate, /class="system-update-link"/);
});

test("hardware resources distinguish active open task bindings from total historical bindings", () => {
  i18n.applyLocale("zh-CN");
  const withActive = hardwareResources.hardwareBindingSummaryHTML({binding_count: 14, active_task_count: 2});
  assert.match(withActive, /data-hardware-active-bindings[^>]*>2 个活动任务</);
  assert.match(withActive, /data-hardware-total-bindings[^>]*>历史共 14 个绑定</);
  assert.match(withActive, /is-active is-shared/);

  const zeroActive = hardwareResources.hardwareBindingSummaryHTML({binding_count: 5, active_task_count: 0});
  assert.match(zeroActive, /0 个活动任务/);
  assert.match(zeroActive, /历史共 5 个绑定/);
  assert.doesNotMatch(zeroActive, /is-active/);

  // Backward compatibility when older payloads omit active_task_count.
  const legacy = hardwareResources.hardwareBindingSummaryHTML({binding_count: 2});
  assert.match(legacy, /2 个任务启用/);

  i18n.applyLocale("en-US");
  const enHTML = hardwareResources.hardwareBindingSummaryHTML({binding_count: 9, active_task_count: 1});
  assert.match(enHTML, />1 active</);
  assert.match(enHTML, />9 total</);
  i18n.applyLocale("zh-CN");
});

test("new UX i18n keys exist in both zh-CN and en-US", () => {
  const keys = [
    "models.searchPlaceholder",
    "tasks.filter.project",
    "tasks.filter.project.all",
    "tasks.filter.status",
    "tasks.filter.status.open",
    "tasks.filter.status.done",
    "tasks.filter.status.error",
    "tasks.filter.status.all",
    "tasks.filter.device",
    "tasks.filter.device.all",
    "tasks.filter.selectedCount",
    "tasks.filter.joinSeparator",
    "tasks.filter.triggerTitle",
    "tasks.filter.triggerSelectedTitle",
    "tasks.filter.menuTitle",
    "tasks.filter.allButton",
    "tasks.tokensTooltip",
    "tasks.lastActive",
    "tasks.lastActiveWithCreated",
    "tasks.createdAt",
    "tasks.petSummaryActive",
    "tasks.petSummaryIdle",
    "projects.businessTitle",
    "projects.systemTitle",
    "projects.systemSubtitle",
    "projects.taskLabel",
    "hardware.activeBindings",
    "hardware.totalBindings",
    "hardware.enabledBindings",
    "hardware.bindingsTooltip",
  ];
  for (const locale of ["zh-CN", "en-US"]) {
    i18n.applyLocale(locale);
    for (const key of keys) {
      const value = i18n.t(key, {count: 2, active: 1, total: 3, exact: "1,000", updated: "2026-12-18", created: "2026-12-01", label: "Status", values: "Open, Error"});
      assert.notEqual(value, key, `missing ${locale} translation for ${key}`);
      assert.ok(value.length > 0, `empty ${locale} translation for ${key}`);
    }
  }
  i18n.applyLocale("zh-CN");
});
