import assert from "node:assert/strict";
import {execFileSync} from "node:child_process";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE ||
  resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));
const output = execFileSync("go", ["test", "-p", "8", "-parallel", "8", "-count=1", "-v",
  "-run", "^TestMemoryHandoffExamples$", "./internal/httpapi"], {cwd: root, encoding: "utf8"});
const cards = [...output.matchAll(/memory-example-([A-E]) (.+)$/gm)].map(([, id, json]) => [id, JSON.parse(json)]);
assert.equal(cards.length, 5);
const build = resolve(root, "web/build");
const tools = await readFile(resolve(build, "task_tools.js"), "utf8");
const localeFile = tools.match(/from "\.\/(i18n\.js\?v=[^"]+)"/)[1];
const styles = await readFile(resolve(root, "web/src/styles.css"), "utf8");
const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE});
try {
  const page = await browser.newPage();
  await page.route("**/*", async route => {
    const {pathname} = new URL(route.request().url());
    if (pathname === "/") {
      return route.fulfill({contentType: "text/html", body: '<!doctype html><meta charset="utf-8"><main class="task-tool-body"></main>'});
    }
    if (!/^\/[a-z_0-9.-]+\.js$/i.test(pathname)) return route.abort();
    return route.fulfill({contentType: "text/javascript", path: resolve(build, pathname.slice(1))});
  });
  await page.goto("http://localhost/");
  await page.addStyleTag({content: styles});
  for (const [locale, width] of [["zh-CN", 360], ["en-US", 360], ["en-US", 1280]]) {
    await page.setViewportSize({width, height: 720});
    for (const [id, memory] of cards) {
      await page.evaluate(async ({localeFile, locale, memory}) => {
        const {applyLocale} = await import("/" + localeFile);
        const {renderTaskToolContent} = await import("/task_tools.js");
        applyLocale(locale);
        document.querySelector("main").innerHTML = renderTaskToolContent("memory", {
          task: {status: memory.view.task_status, current_goal: memory.current_goal}, memory, turns: [],
        }, "");
      }, {localeFile, locale, memory});
      const card = page.locator(".memory-card");
      const visible = await card.innerText();
      const current = await card.locator(":scope > section").allInnerTexts();
      const now = current.join(" ");
      if (id === "A") {
        assert.match(visible, /已完成|Completed/);
        assert.match(visible, /通过|Approved/);
        assert.match(visible, /fast_forward/);
        assert.doesNotMatch(visible, /派审|等待复审|再次派单|已上线/);
        for (const summary of await card.locator(".memory-evidence > summary").all()) await summary.click();
        assert.match(await card.innerText(), /review-1247/);
        assert.match(await card.innerText(), /a{40} → a{40}/);
        await card.locator(".memory-archive > summary").click();
        assert.match(await card.innerText(), /重新派审/);
        const history = page.locator(".memory-goal-timeline");
        await history.locator(":scope > summary").click();
        assert.equal(await history.locator(".memory-goal-event").count(), 2);
        const pair = history.locator(".memory-goal-event").first();
        assert.equal(await pair.locator(".memory-goal-reason").count(), 2);
        assert.match(await pair.innerText(), /Agent 验收完成/);
        assert.match(await pair.innerText(), /Task 标记为完成/);
      } else if (id === "B") {
        assert.match(now, /发布哪个组件和版本/);
        assert.doesNotMatch(now, /等待抓包|没有新需求/);
        const prior = await card.locator(".memory-group").innerText();
        assert.match(prior, /待复核|Needs review/);
        assert.match(prior, /等待抓包/);
        assert.match(prior, /没有新需求/);
      } else if (id === "C") {
        assert.match(now, /禁止连接设备/);
        assert.match(now, /仅限模拟器 S1 的只读检查/);
      } else if (id === "D") {
        for (const term of ["QA", "75°C", "25°C", "10 分钟", "失败改用模拟负载"]) assert.ok(now.includes(term));
      } else {
        assert.match(now, /限制保留/);
        assert.doesNotMatch(visible, /旧进度|关闭前待办|旧方案/);
        await card.locator(".memory-archive > summary").click();
        assert.match(await card.innerText(), /关闭前待办/);
      }
      assert.equal(await page.locator(".task-memory-tool").evaluate(el => el.scrollWidth <= el.clientWidth + 1 && el.clientWidth > 0 && el.getBoundingClientRect().right <= innerWidth + 1), true);
      console.log(locale, width, id, visible.replaceAll("\n", " "));
    }
  }
} finally {
  await browser.close();
}
