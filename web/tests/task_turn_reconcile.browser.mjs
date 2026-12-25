// Production bundle, local synthetic API only. Control the order of responses
// separately from the stream and move the browser clock without wall-time sleeps.
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {after, test} from "node:test";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "../..");
const dist = resolve(root, "web/dist");
const {chromium} = await import(pathToFileURL(process.env.AHA_PLAYWRIGHT_MODULE ||
  resolve(root, ".tools/web-validation/node_modules/playwright/index.mjs")));
const browser = await chromium.launch({executablePath: process.env.AHA_BROWSER_EXECUTABLE});
after(() => browser.close());

function fixture({id, parallel, crossed, finished, agentLag, openDelay}) {
  const json = (value, {status = 200} = {}) => {
    const body = structuredClone(value);
    return {ok: status < 400, status, json: async () => body};
  };
  const now = Date.now();
  const iso = new Date(now - 12000).toISOString();
  const task = key => ({
    id: key, title: key, code: key, status: "active", collaboration_mode: parallel ? "auto" : "single",
    max_agents: parallel ? 2 : 1, project_id: "p", workspace_id: "w", created_at: iso, updated_at: iso,
  });
  const tasks = [task(id), task("other")];
  const f = window.fixture = {
    checks: new Set(), frames: new Map(), details: 0, pages: [], posts: [], streams: [], cursor: 10, turns: [], rows: [],
    turn(sequence, agent_id = "main", status = "running", generation = 1, attempt = 1) {
      return {id: "turn-" + sequence, sequence, task_id: id, agent_id, round_id: "round", generation,
        attempt, status, queued_at: iso, started_at: iso, started_at_ms: now - 12000, elapsed_ms: 12000};
    },
    add(kind, turn, summary = kind) {
      const sequence = this.rows.length + 1;
      this.rows.push({id: "row-" + sequence, sequence, kind, summary, task_id: id, round_id: turn.round_id,
        stream_agent_id: turn.agent_id, agent_id: kind === "turn_duration" ? "aha" : turn.agent_id,
        turn_id: turn.id, created_at: iso, category: kind === "turn_duration" ? "update" : "chat",
        payload: {status: turn.status, attempt: turn.attempt, agent_id: turn.agent_id, turn_sequence: turn.sequence, elapsed_ms: 12000}});
    },
    finish(status = "succeeded") {
      const turn = this.turns[0];
      turn.status = status;
      this.add("agent_message", turn, "synthetic reply");
      this.add("turn_duration", turn);
      this.cursor++;
    },
    signal(type = "update", sequence = this.cursor, event = "turn_succeeded") {
      this.streams.at(-1).dispatchEvent(new MessageEvent(type, {data: JSON.stringify({sequence, type: event})}));
    },
    hold(part) {
      this.gate = part;
      this.wait = new Promise(resolve => { this.release = resolve; });
    },
    async respond(part, data) {
      if (this.timeoutPart === part && this.timeouts > 0) {
        this.timeouts--;
        return {ok: true, status: 200, json: async () => { throw new DOMException("body deadline", "TimeoutError"); }};
      }
      const response = json(data);
      if (part === "detail" && this.crossDetail) {
        this.crossDetail = false;
        this.finish();
      }
      if (this.gate === part) {
        this.gate = "";
        await this.wait;
      }
      return response;
    },
  };
  // Track the active-Turn deadline and the animation frame loop independently.
  const timeout = window.setTimeout, clear = window.clearTimeout;
  window.setTimeout = (callback, ms, ...args) => {
    if (ms !== 10000) return timeout(callback, ms, ...args);
    const key = timeout(() => { f.checks.delete(key); callback(...args); }, ms);
    f.checks.add(key);
    return key;
  };
  window.clearTimeout = key => { f.checks.delete(key); clear(key); };
  const frame = window.requestAnimationFrame, cancel = window.cancelAnimationFrame;
  // Only count self-rescheduling loops. A one-shot ResizeObserver layout
  // callback can legitimately be pending even after the clocks have stopped.
  let runningFrame;
  window.requestAnimationFrame = callback => {
    const key = frame(time => {
      f.frames.delete(key);
      runningFrame = callback;
      try { callback(time); } finally { runningFrame = undefined; }
    });
    if (runningFrame === callback) f.frames.set(key, callback);
    return key;
  };
  window.cancelAnimationFrame = key => { f.frames.delete(key); cancel(key); };
  f.turns = [f.turn(1)];
  if (parallel) f.turns.push(f.turn(2, "worker"));
  for (let i = 1; i <= 20; i++) f.add("agent_message", f.turns[0], "history " + i);
  if (finished) f.finish();
  f.agentLag = agentLag;
  window.EventSource = class extends EventTarget {
    constructor(path) {
      super();
      this.path = path;
      if (path.includes("/tasks/")) {
        f.streams.push(this);
        const connected = () => this.dispatchEvent(new Event("open"));
        if (openDelay) setTimeout(connected, openDelay);
        else queueMicrotask(connected);
      }
    }
    close() { this.closed = true; }
  };
  window.fetch = async (input, init = {}) => {
    const url = new URL(input.url || input, location.href);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const params = url.searchParams;
    if (path === "/auth/status") return json({authenticated: true, owner: {id: "o", username: "owner"}});
    if (path === "/settings/general") return json({general: {language: "zh-CN"}});
    if (path === "/assistant") return json({assistant: {enabled: false}, messages: [], models: [], tools: []});
    if (path === "/projects") return json({projects: [{id: "p", name: "P", project_type: "folder"}]});
    if (path === "/workspaces") return json({workspaces: [{id: "w", project_id: "p", name: "W", transport: "native", health: "ready"}]});
    if (path === "/tasks") return json({tasks});
    if (path.endsWith("/channel-routes")) return json({destinations: [], members: [], contacts: []});
    const current = tasks.find(t => path === "/tasks/" + t.id);
    if (current) {
      f.lastDetail = init.signal;
      f.details++;
      if (f.failReads > 0) {
        f.failReads--;
        return json({error: "temporarily unavailable"}, {status: 503});
      }
      const turns = current.id === id ? f.turns : [f.turn(9)];
      const agents = [...new Set(turns.map(t => t.agent_id))].map(agent_id => {
        const turn = turns.find(t => t.agent_id === agent_id);
        return {agent_id, status: turn.status === "succeeded" ? "idle" : turn.status, runtime_config_valid: true};
      });
      const running = agents.some(a => a.status === "running");
      const status = running ? "running" : turns[0].status === "succeeded" ? "completed" : turns[0].status;
      if (f.agentLag) agents[0].status = "running";
      return f.respond("detail", {task: {...current, status: running ? "active" : status === "completed" ? "waiting_user" : status},
        latest_round: {id: "round", sequence: 1, status, started_at: iso, elapsed_ms: 12000},
        turns, agents, memory: {}, hardware: [], event_cursor: f.cursor, server_time_ms: Date.now()});
    }
    if (path.endsWith("/conversation")) {
      f.lastPage = init.signal;
      if (f.accessStatus) return json({}, {status: f.accessStatus});
      const agent = path.split("/").at(-2);
      const after = Number(params.get("after"));
      const categories = params.get("categories").split(",");
      const limit = Number(params.get("limit"));
      f.pages.push({agent, after, categories});
      const rows = f.rows.filter(row => path.startsWith("/tasks/" + row.task_id + "/") &&
        row.stream_agent_id === agent && row.sequence > after && categories.includes(row.category));
      const items = after ? rows.slice(0, limit) : rows.slice(-limit);
      const page = {event_cursor: f.cursor, conversation: {items, latest_sequence: items.at(-1)?.sequence || after,
        next_before: items[0]?.sequence, has_more: rows.length > limit}};
      if (crossed && f.pages.length === 1) f.finish();
      return f.respond("page", page);
    }
    if (path.endsWith("/messages") && init.method === "POST") {
      f.posts.push({path, ...JSON.parse(init.body)});
      if (f.rejectSend) {
        f.rejectSend = false;
        return json({error: "submit_message_failed"}, {status: 400});
      }
      f.turns = [f.turn(2 + f.posts.length)];
      f.add("user_message", f.turns[0], f.posts.at(-1).content);
      f.cursor++;
      return f.respond("post", {started: true, queued: true});
    }
    return json({ok: true});
  };
  sessionStorage.setItem("aha2.navigation", JSON.stringify({view: "tasks", taskID: id, task: tasks[0], agentID: "main"}));
}

async function open(t, options = {}) {
  const page = await browser.newPage({viewport: {width: 1360, height: 800}});
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  t.after(async () => { await page.close(); assert.deepEqual(errors, []); });
  await page.route("**/*", async route => {
    const url = new URL(route.request().url());
    if (url.origin !== "http://fixture.test" || url.pathname.startsWith("/api/")) return route.abort();
    const file = url.pathname === "/" ? "index.html" : url.pathname.slice(1);
    const body = await readFile(resolve(dist, file)).catch(() => null);
    if (!body) return route.abort();
    await route.fulfill({body, contentType: file.endsWith(".js") ? "text/javascript" :
      file.endsWith(".css") ? "text/css" : file.endsWith(".html") ? "text/html" : "application/octet-stream"});
  });
  const start = new Date("2026-01-01T00:00:00Z");
  if (!options.realTime) {
    await page.clock.install({time: start});
    await page.clock.pauseAt(new Date(+start + 1000));
  }
  await page.addInitScript(fixture, {id: "example", ...options});
  await page.goto("http://fixture.test/");
  await page.waitForFunction(() => document.querySelector("#message-form textarea:enabled"), null, {timeout: 5000});
  if (!options.realTime) await page.clock.runFor(300);
  return page;
}

const snapshot = page => page.evaluate(() => {
  const slot = document.querySelector("#agent-turn-slot");
  const input = document.querySelector("#message-form textarea");
  return {
    summary: slot.querySelector("summary")?.textContent || "",
    live: slot.querySelectorAll("[data-live-running]").length,
    interrupt: !!slot.querySelector("[data-interrupt-round]"),
    hint: input.placeholder, agent: document.querySelector("#composer-agent").selectedOptions[0].textContent,
    draft: input.value, focused: input === document.activeElement,
    durations: document.querySelectorAll(".aha-duration-card").length,
    details: fixture.details, pages: fixture.pages.length,
  };
});

async function beats(page, count) {
  for (let i = 0; i < count; i++) {
    await page.evaluate(() => fixture.signal("heartbeat"));
    await page.clock.fastForward(1000);
  }
}

function stopped(state) {
  assert.equal(state.live, 0, JSON.stringify(state));
  assert.equal(state.interrupt, false);
  assert.doesNotMatch(state.hint, /执行|排队|发送中/);
  assert.doesNotMatch(state.agent, /执行中/);
  if (state.summary) assert.match(state.summary, /0 active/);
}

test("pet: a duration arrives alongside a pre-terminal detail while the owner is editing", async t => {
  const page = await open(t, {id: "task_pet"});
  const input = page.locator("#message-form textarea");
  await input.fill("keep this");
  await page.evaluate(() => {
    fixture.hold("detail");
    fixture.signal("update", ++fixture.cursor, "agent_reply");
    fixture.crossDetail = true;
  });
  await page.clock.runFor(150);
  await page.evaluate(() => fixture.release());
  await page.clock.runFor(500);
  const state = await snapshot(page);
  assert.equal(state.durations, 1);
  stopped(state);
  assert.equal(state.details, 3, "one open, event and conflict check");
  assert.equal(state.draft, "keep this");
  assert.equal(state.focused, true);
  assert.equal(await page.locator("#conversation-list").getByText("synthetic reply", {exact: true}).count(), 1);
});

test("a filtered terminal row and missed event recover under continuous heartbeats", async t => {
  const page = await open(t);
  await page.evaluate(() => document.querySelector('[data-conversation-category="update"]').click());
  await page.evaluate(() => fixture.finish("failed"));
  await beats(page, 11);
  const done = await snapshot(page);
  stopped(done);
  assert.equal(done.durations, 0);
  assert.match(done.agent, /失败/);
  assert.equal(done.details, 2);
  assert.match(done.hint, /重试/);
  assert.ok(await page.evaluate(() => fixture.pages.at(-1).categories.indexOf("update") < 0));
  await beats(page, 25);
  assert.deepEqual(await snapshot(page), done);
});

test("only the write locks the composer, even when two refreshes finish out of order", async t => {
  const page = await open(t);
  const input = page.locator("#message-form textarea");
  const submit = () => page.evaluate(() => document.querySelector("#message-form").requestSubmit());
  await page.evaluate(() => fixture.hold("detail"));
  await input.fill("first");
  await submit();
  await page.clock.runFor(50);
  assert.equal((await snapshot(page)).details, 2);
  assert.equal(await input.isEnabled(), true);
  assert.match((await snapshot(page)).hint, /已发送/);
  await page.evaluate(() => {
    fixture.finishDetail = fixture.release;
    fixture.hold("post");
  });
  await input.fill("second");
  await submit();
  await page.clock.runFor(50);
  await page.evaluate(() => fixture.finishDetail());
  await page.clock.runFor(50);
  assert.equal(await input.isDisabled(), true);
  assert.doesNotMatch((await snapshot(page)).hint, /已发送/);
  await submit();
  assert.equal(await page.evaluate(() => fixture.posts.length), 2);
  await page.evaluate(() => fixture.release());
  await page.clock.runFor(300);
  assert.equal(await input.isEnabled(), true);
  assert.match((await snapshot(page)).summary, /Turn 4/);
  assert.deepEqual(await page.evaluate(() => fixture.posts.map(item => item.content)), ["first", "second"]);
  const text = await page.locator("#conversation-list").innerText();
  assert.equal(text.match(/first/g)?.length, 1);
  assert.equal(text.match(/second/g)?.length, 1);
});

test("a rejected send restores the draft and a slow refresh preserves the next draft", async t => {
  const page = await open(t);
  const input = page.locator("#message-form textarea");
  await page.evaluate(() => { fixture.rejectSend = true; });
  await input.fill("retry draft");
  await input.press("Enter");
  await page.clock.runFor(100);
  assert.equal(await input.inputValue(), "retry draft");
  assert.doesNotMatch((await snapshot(page)).hint, /已发送/);
  await page.evaluate(() => fixture.hold("page"));
  await input.press("Enter");
  await page.clock.runFor(100);
  assert.equal(await input.isEnabled(), true);
  await input.fill("keep my next draft");
  await page.evaluate(() => fixture.release());
  await page.clock.runFor(300);
  assert.equal(await input.inputValue(), "keep my next draft");
  assert.equal((await page.locator("#conversation-list").innerText()).match(/retry draft/g)?.length, 1);
});

test("a late pre-send detail cannot restore an old turn after the next one starts", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    fixture.hold("detail");
    fixture.turns[0].attempt++;
    fixture.signal("update", ++fixture.cursor, "progress");
  });
  await page.clock.runFor(150);
  assert.equal((await snapshot(page)).details, 2);
  await page.locator("#message-form textarea").fill("next");
  await page.evaluate(() => {
    fixture.finish();
    document.querySelector("#message-form").requestSubmit();
  });
  await page.clock.runFor(200);
  assert.match((await snapshot(page)).summary, /Turn 3/);
  await page.evaluate(() => fixture.release());
  await page.clock.runFor(300);
  const state = await snapshot(page);
  assert.match(state.summary, /Turn 3/);
  assert.equal(state.interrupt, true);
  assert.match(state.hint, /排队/);
  assert.equal(state.durations, 1);
  assert.equal(await page.evaluate(() => fixture.posts.length), 1);
});

test("a detail cursor cannot acknowledge a stream event missing from the conversation page", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    fixture.cursor = 12;
    fixture.signal("update", 11, "progress");
  });
  await page.clock.runFor(150);
  await page.evaluate(() => {
    fixture.finish("interrupted");
    fixture.cursor = 12;
    fixture.signal("update", 12, "turn_interrupted");
  });
  await page.clock.runFor(300);
  const state = await snapshot(page);
  assert.equal(state.durations, 1);
  stopped(state);
  assert.match(state.agent, /已中断/);
});

test("the initial conversation can be older than the first detail snapshot", async t => {
  const page = await open(t, {crossed: true});
  const path = await page.evaluate(() => fixture.streams[0].path);
  assert.match(path, /after=10$/);
  await page.evaluate(() => fixture.signal());
  await page.clock.runFor(200);
  const state = await snapshot(page);
  assert.equal(state.durations, 1);
  stopped(state);
});

test("events arriving during an in-flight read are coalesced into one fresh read", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    fixture.hold("page");
    fixture.signal("update", ++fixture.cursor, "progress");
  });
  await page.clock.runFor(120);
  await page.evaluate(() => {
    fixture.finish("failed");
    for (let i = 0; i < 10; i++) fixture.signal("update", ++fixture.cursor, "turn_failed");
  });
  await page.clock.runFor(300);
  assert.equal((await snapshot(page)).details, 2);
  await page.evaluate(() => fixture.release());
  await page.clock.runFor(300);
  const done = await snapshot(page);
  stopped(done);
  assert.equal(done.durations, 1);
  assert.equal(done.details, 3);
  assert.equal(done.pages, 3);
  await page.evaluate(() => fixture.signal());
  await beats(page, 12);
  assert.deepEqual(await snapshot(page), done);
});

test("a retry, another Agent and a late old page cannot stop the current Agent", async t => {
  const page = await open(t, {parallel: true});
  await page.evaluate(() => {
    fixture.finish("failed");
    fixture.turns.unshift(fixture.turn(3, "main", "running", 2, 2));
    fixture.add("agent_message", fixture.turns[0], "looks final");
    fixture.add("agent_message", fixture.turns.at(-1), "worker only");
    fixture.signal();
  });
  await page.clock.runFor(400);
  const retry = await snapshot(page);
  assert.match(retry.summary, /Turn 3.*2 active/);
  assert.equal(retry.details, 2);
  assert.equal(retry.interrupt, true);
  await page.evaluate(() => {
    const select = document.querySelector("#composer-agent");
    fixture.hold("page");
    select.value = "worker";
    select.dispatchEvent(new Event("change"));
    select.value = "main";
    select.dispatchEvent(new Event("change"));
  });
  await page.clock.runFor(200);
  await page.evaluate(() => fixture.release());
  await page.clock.runFor(200);
  assert.match(await page.locator("#conversation-list").innerText(), /looks final/);
  assert.doesNotMatch(await page.locator("#conversation-list").innerText(), /worker only/);
  await page.evaluate(() => {
    fixture.finish();
    fixture.signal();
  });
  await page.clock.runFor(200);
  const other = await snapshot(page);
  assert.match(other.summary, /Turn 3.*1 active/);
  assert.equal(other.interrupt, true);
  assert.match(other.agent, /main.*空闲/);
  assert.doesNotMatch(other.hint, /排队/);
  await page.selectOption("#composer-agent", "worker");
  await page.clock.runFor(200);
  const worker = await snapshot(page);
  assert.match(worker.summary, /Turn 2.*worker.*1 active/);
  assert.match(worker.hint, /排队/);
  assert.match(await page.locator("#conversation-list").innerText(), /worker only/);
  await page.evaluate(() => {
    fixture.turns.at(-1).status = "interrupted";
    fixture.signal("update", ++fixture.cursor, "turn_interrupted");
  });
  await page.clock.runFor(200);
  stopped(await snapshot(page));
});

test("switch and close release timers and ignore late reads and closed stream callbacks", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    fixture.hold("detail");
    fixture.finish();
    fixture.signal();
  });
  await page.clock.runFor(150);
  await page.evaluate(() => document.querySelector('[data-task-band-open="other"]').click());
  await page.waitForFunction(() => fixture.streams.length === 2, null, {timeout: 3000});
  await page.clock.runFor(300);
  await page.evaluate(() => {
    fixture.release();
    fixture.streams[0].dispatchEvent(new Event("error"));
  });
  await page.clock.runFor(200);
  const other = await snapshot(page);
  assert.match(other.summary, /Turn 9.*1 active/);
  assert.equal(other.durations, 0);
  assert.equal(other.details, 3);
  await page.evaluate(() => document.querySelector("#back-tasks").click());
  await page.clock.fastForward(25000);
  assert.deepEqual(await page.evaluate(() => [fixture.streams.every(s => s.closed), fixture.checks.size, fixture.details]), [true, 0, 3]);
});

test("the active deadline is independent of heartbeat and releases on completion", async t => {
  const page = await open(t);
  // The pet can start unrelated animations later. Follow the same recurring
  // callbacks throughout the running interval, even in the minified bundle.
  await page.evaluate(() => { fixture.initialFrames = new Set(fixture.frames.values()); });
  const activeTimers = () => page.evaluate(() => [
    fixture.checks.size, [...fixture.frames.values()].filter(fn => fixture.initialFrames.has(fn)).length,
  ]);
  await beats(page, 9);
  assert.equal((await snapshot(page)).details, 1);
  await beats(page, 2);
  assert.equal((await snapshot(page)).details, 2);
  assert.deepEqual(await activeTimers(), [1, 1]);
  await page.evaluate(() => {
    fixture.finish();
    fixture.signal();
  });
  await page.clock.runFor(350);
  const done = await snapshot(page);
  stopped(done);
  assert.equal(done.details, 3);
  await beats(page, 20);
  assert.deepEqual(await snapshot(page), done);
  assert.deepEqual(await activeTimers(), [0, 0]);
});

test("reconnect catches a missed terminal event and stops disconnected polling", async t => {
  const page = await open(t);
  await page.evaluate(() => fixture.signal("error"));
  await page.clock.runFor(250);
  await page.evaluate(() => {
    fixture.finish();
    fixture.signal("open");
  });
  await page.clock.runFor(300);
  const done = await snapshot(page);
  stopped(done);
  assert.equal(done.details, 3);
  await beats(page, 12);
  assert.deepEqual(await snapshot(page), done);
});

test("pointer release updates a focused composer without moving the reader, then sends once", async t => {
  const page = await open(t);
  const input = page.locator("#message-form textarea");
  await input.fill("draft to main");
  await page.clock.runFor(450);
  const top = await page.evaluate(() => {
    const list = document.querySelector("#conversation-list");
    list.dispatchEvent(new WheelEvent("wheel", {deltaY: -300}));
    list.scrollTop -= 300;
    list.dispatchEvent(new Event("scroll"));
    document.activeElement.setSelectionRange(2, 6);
    document.activeElement.dispatchEvent(new PointerEvent("pointerdown", {isPrimary: true, bubbles: true}));
    fixture.finish();
    fixture.signal();
    return list.scrollTop;
  });
  assert.ok(top > 0);
  await page.clock.runFor(200);
  await page.evaluate(() => window.dispatchEvent(new PointerEvent("pointerup", {isPrimary: true})));
  await page.clock.runFor(300);
  const done = await snapshot(page);
  stopped(done);
  assert.ok(done.focused);
  assert.equal(done.draft, "draft to main");
  assert.deepEqual(await input.evaluate(el => [el.selectionStart, el.selectionEnd]), [2, 6]);
  assert.ok(Math.abs(await page.locator("#conversation-list").evaluate(list => list.scrollTop) - top) < 3);
  assert.match(await page.locator("#conversation-list").innerText(), /history 12/);
  assert.match(done.hint, /发送给 main/);
  assert.equal(await page.locator("#message-send").isEnabled(), true);
  await input.press("Enter");
  await page.clock.runFor(300);
  assert.deepEqual(await page.evaluate(() => fixture.posts), [
    {path: "/tasks/example/agents/main/messages", content: "draft to main", attachment_ids: []},
  ]);
  assert.match((await snapshot(page)).summary, /Turn 3/);
  assert.doesNotMatch(await page.locator("body").innerText(), /消息已排队/);
});

test("a failed deadline read and failed fallback cannot disable the next check", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    fixture.failReads = 2;
    fixture.finish("interrupted");
  });
  await beats(page, 13); // includes backoff and the trailing debounce
  assert.equal((await snapshot(page)).details, 3);
  await beats(page, 11);
  stopped(await snapshot(page));
});

test("a terminal Turn with an Agent still settling gets one bounded correction", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    fixture.finish();
    fixture.agentLag = true;
    fixture.signal();
  });
  await page.clock.runFor(200);
  await page.evaluate(() => { fixture.agentLag = false; });
  await beats(page, 3);
  const done = await snapshot(page);
  stopped(done);
  assert.equal(done.details, 3);
  await beats(page, 20);
  assert.deepEqual(await snapshot(page), done);
});

test("incremental pages spanning more than one batch preserve the tail and cursor", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    for (let i = 0; i < 100; i++) fixture.add("agent_message", fixture.turns[0], "progress " + i);
    fixture.finish();
    fixture.signal();
  });
  await page.clock.runFor(800);
  assert.deepEqual(await page.evaluate(() => fixture.pages.map(p => p.after)), [0, 20, 120]);
  assert.equal((await snapshot(page)).durations, 1);
  assert.equal(await page.locator("#conversation-list").getByText("synthetic reply", {exact: true}).count(), 1);
});

test("continuous updates are batched without starving the end of the Turn", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    const interval = setInterval(() => fixture.signal("update", ++fixture.cursor, "progress"), 40);
    setTimeout(() => {
      clearInterval(interval);
      fixture.finish();
      fixture.signal();
    }, 1500);
  });
  await page.clock.runFor(1200);
  assert.equal((await snapshot(page)).details, 2);
  await page.clock.runFor(500);
  const done = await snapshot(page);
  stopped(done);
  assert.equal(done.details, 3);
});

for (const openDelay of [999, 1200, 1999]) {
  test(`settlement survives initial SSE open at ${openDelay}ms with no updates`, async t => {
    const page = await open(t, {finished: true, agentLag: true, openDelay});
    assert.match((await snapshot(page)).agent, /执行中/);
    await page.evaluate(() => { fixture.agentLag = false; });
    await page.clock.runFor(1800);
    const done = await snapshot(page);
    stopped(done);
    assert.match(done.agent, /空闲/);
    assert.match(done.hint, /发送给 main/);
    assert.deepEqual([done.details, done.pages, done.durations], [2, 2, 1]);
    await beats(page, 22);
    assert.deepEqual(await snapshot(page), done);
  });
}

test("a settled initial page needs no polling even with late SSE open", async t => {
  const page = await open(t, {finished: true, openDelay: 1999});
  await page.clock.runFor(1800);
  await beats(page, 25);
  const done = await snapshot(page);
  stopped(done);
  assert.deepEqual([done.details, done.pages], [1, 1]);
});

for (const delayed of [false, true]) {
  test(`stale refresh ${delayed ? "overlapping" : "before"} the settlement deadline cannot consume it`, async t => {
    const page = await open(t, {finished: true, agentLag: true});
    await page.evaluate(hold => {
      if (hold) fixture.hold("detail");
      fixture.signal("update", ++fixture.cursor, "progress");
    }, delayed);
    await page.clock.runFor(250);
    await page.evaluate(() => { fixture.agentLag = false; });
    if (delayed) {
      await page.clock.runFor(650);
      assert.equal((await snapshot(page)).details, 2);
      await page.evaluate(() => fixture.release());
    }
    await page.clock.runFor(700);
    const done = await snapshot(page);
    stopped(done);
    assert.deepEqual([done.details, done.pages], [3, 3]);
    await beats(page, 12);
    assert.deepEqual(await snapshot(page), done);
  });
}

test("a new Turn during a held settlement read keeps its clocks and composer", async t => {
  const page = await open(t, {id: "task_pet", finished: true, agentLag: true, openDelay: 1200});
  await page.evaluate(() => {
    fixture.agentLag = false;
    fixture.hold("detail");
  });
  await page.clock.runFor(1000);
  assert.equal((await snapshot(page)).details, 2);
  await page.evaluate(() => {
    fixture.turns = [fixture.turn(2)];
    fixture.signal("update", ++fixture.cursor, "turn_started");
    fixture.release();
  });
  await page.clock.runFor(300);
  const next = await snapshot(page);
  assert.match(next.summary, /Turn 2.*1 active/);
  assert.ok(next.live > 0 && next.interrupt);
  assert.match(next.agent, /执行中/);
  assert.match(next.hint, /排队/);
  assert.equal(next.details, 3);
});

for (const part of ["detail", "page"]) {
  test(`HTTP 200 with ${part} body timeouts recovers under heartbeats alone`, async t => {
    const page = await open(t);
    await page.evaluate(part => {
      fixture.timeoutPart = part;
      fixture.timeouts = 2;
      fixture.finish();
    }, part);
    await beats(page, 13); // includes backoff and the trailing debounce
    assert.equal(await page.evaluate(() => fixture.timeouts), 0);
    await beats(page, 11);
    const done = await snapshot(page);
    stopped(done);
    assert.equal(done.durations, 1);
    assert.equal(done.details, 4);
    await beats(page, 12);
    assert.deepEqual(await snapshot(page), done);
  });
}

test("a body timeout on the first settlement read still recovers after delayed open", async t => {
  const page = await open(t, {finished: true, agentLag: true, openDelay: 1200});
  await page.evaluate(() => {
    fixture.agentLag = false;
    fixture.timeoutPart = "page";
    fixture.timeouts = 1;
  });
  await page.clock.runFor(1100);
  assert.equal(await page.evaluate(() => fixture.timeouts), 0);
  await beats(page, 11);
  const done = await snapshot(page);
  stopped(done);
  assert.equal(done.details, 3);
  await beats(page, 20);
  assert.deepEqual(await snapshot(page), done);
});

for (const part of ["detail", "page"]) {
  test(`opening ${part} timeout stays on the target, cancels its sibling and retries in place`, async t => {
    const page = await open(t);
    await page.evaluate(part => {
      fixture.hold(part === "page" ? "detail" : "page");
      fixture.timeoutPart = part;
      fixture.timeouts = 1;
      document.querySelector('[data-task-band-open="other"]').click();
    }, part);
    await page.clock.runFor(200);
    assert.match(await page.locator(".task-detail-loading").innerText(), /超时/);
    assert.equal(await page.locator(".task-head .task-title-text").innerText(), "other");
    assert.equal(await page.evaluate(part => (part === "page" ? fixture.lastDetail : fixture.lastPage).aborted, part), true);
    await page.clock.runFor(30000);
    assert.equal(await page.evaluate(() => fixture.details), 2);
    await page.evaluate(() => document.querySelector("#retry-task-open").click());
    await page.clock.runFor(300);
    await page.evaluate(() => fixture.release());
    assert.match((await snapshot(page)).summary, /Turn 9.*1 active/);
    assert.equal((await snapshot(page)).details, 3);
  });
}

test("switch and back abort a pending open, even if the transport ignores cancellation", async t => {
  const page = await open(t);
  for (const target of ['[data-task-band-open="example"]', "#back-tasks"]) {
    const aborted = await page.evaluate(target => {
      fixture.hold("detail");
      document.querySelector('[data-task-band-open="other"]').click();
      const signal = fixture.lastDetail;
      document.querySelector(target).click();
      fixture.release();
      return signal.aborted;
    }, target);
    assert.equal(aborted, true);
    await page.clock.runFor(300);
    if (target === "#back-tasks") assert.equal(await page.locator(".task-screen").count(), 0);
    else assert.match((await snapshot(page)).summary, /Turn 1/);
  }
});

test("a failed refresh preserves draft and messages, coalesces events and allows immediate retry", async t => {
  const page = await open(t);
  await page.evaluate(() => {
    const input = document.querySelector("#message-form textarea");
    input.focus();
    input.value = "draft after failure";
    input.dispatchEvent(new Event("input", {bubbles:true}));
    fixture.failReads = 1;
    fixture.finish();
    fixture.signal();
  });
  await page.clock.runFor(250);
  assert.equal(await page.locator("#task-refresh-warning").isVisible(), true);
  assert.match(await page.locator("#conversation-list").innerText(), /history 20/);
  assert.equal((await snapshot(page)).draft, "draft after failure");
  await page.evaluate(() => { for(let i=0;i<100;i++) fixture.signal("update", ++fixture.cursor); });
  await page.clock.runFor(250);
  assert.equal((await snapshot(page)).details, 2);
  await page.evaluate(() => document.querySelector("#task-refresh-warning button").click());
  await page.clock.runFor(500);
  assert.equal((await snapshot(page)).details, 3);
  assert.equal((await snapshot(page)).draft, "draft after failure");
  assert.equal(await page.locator("#task-refresh-warning").isVisible(), false);
  assert.match(await page.locator("#conversation-list").innerText(), /synthetic reply/);
});

for (const status of [401, 403, 404]) {
  test(`a ${status} refresh hides old messages even with a focused editor`, async t => {
    const page = await open(t);
    await page.evaluate(status => {
      document.querySelector("#message-form textarea").focus();
      fixture.accessStatus = status;
      fixture.signal("update", ++fixture.cursor);
    }, status);
    await page.clock.runFor(300);
    assert.equal(await page.locator(".task-screen").count(), 0);
    assert.equal(await page.locator("#message-form").count(), 0);
    if (status !== 404) assert.equal(await page.locator("#auth-form").count(), 1);
    await page.clock.runFor(30000);
    assert.equal(await page.evaluate(() => fixture.details), 2);
  });
}

test("a real fetch deadline aborts a pending detail without replaying a write", {timeout: 25000}, async t => {
  const page = await open(t, {realTime: true});
  // Use Chromium's native AbortSignal.timeout. No synthetic rejection, timer
  // advancement, navigation or visit reset can trigger the first abort.
  const reason = await page.evaluate(async () => {
    const fetch = window.fetch;
    let resolve;
    const aborted = new Promise(done => { resolve = done; });
    window.fetch = (path, init) => {
      if (path !== "/api/v1/tasks/other") return fetch(path, init);
      return new Promise((_, reject) => init.signal.addEventListener("abort", () => {
        resolve(init.signal.reason.name);
        reject(init.signal.reason);
      }, {once:true}));
    };
    document.querySelector('[data-task-band-open="other"]').click();
    const result = await aborted;
    window.fetch = fetch;
    return result;
  });
  assert.equal(reason, "TimeoutError");
  await page.waitForSelector("#retry-task-open");
  assert.match(await page.locator(".task-detail-loading").innerText(), /超时/);
  await page.evaluate(() => document.querySelector("#retry-task-open").click());
  await page.waitForSelector("#message-form textarea:enabled");
  assert.match((await snapshot(page)).summary, /Turn 9/);
  assert.equal(await page.evaluate(() => fixture.posts.length), 0);
});
