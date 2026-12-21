// Isolated pages using the same production assets, owner API fixture and CSP
// as hosted_apps.browser.mjs. No host Docker daemon or real sessions.
import assert from "node:assert/strict";
import {setTimeout as delay} from "node:timers/promises";

export async function verifyFeedback(browser, base, csrf, locale) {
  const zh = locale === "zh-CN";
  const context = await browser.newContext({viewport:{width:390,height:844},locale});
  context.setDefaultTimeout(6000);
  const owner = await context.newPage();
  const actions = await context.newPage();
  const frame = await owner.screenshot({type:"jpeg"});
  const item = {id:"notes",name:"Test editor",template:"editor",state:"running",shared_count:1,location:""};
  const writes = [], confirmations = [], checks = [], handshakes = [];
  let live, stopAt, failStop = false, pending, release, revoked = false, purge = 0, readError = 0;
  const app = "/api/v1/apps";
  const status = owner.locator(".hosted-status span");
  const open = async () => {
    await owner.click('[data-act="open"]');
    await owner.waitForSelector(".hosted-status[hidden]",{state:"attached"});
  };
  const close = () => owner.click(".hosted-viewer [data-close]");
  const expectStatus = async pattern => {
    try { await owner.waitForFunction(source => new RegExp(source).test(document.querySelector(".hosted-status span")?.textContent),pattern.source); }
    catch { assert.match(await status.textContent(),pattern); }
  };
  const confirm = dialog => {
    confirmations.push(dialog.message());
    return dialog.accept(dialog.type()==="prompt" ? item.name : undefined);
  };
  actions.on("dialog",confirm);
  await context.route("**/api/v1/settings/general", route => route.fulfill({json:{general:{language:locale}}}));
  await context.route("**/api/v1/apps**",async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.pathname === app && request.method()==="GET") {
      if (url.searchParams.has("retry") && request.frame().page()===owner) {
        checks.push(url.searchParams.getAll("retry"));
        if (pending) await pending;
        if (readError) return route.fulfill({status:readError,json:{error:"read_failed"}});
      }
      return route.fulfill({json:{instances:item.state==="gone"?[]:[item],location:""}});
    }
    if (request.method()!=="POST" || request.headers()["x-csrf-token"]!==csrf) return route.fulfill({status:403,json:{}});
    const action = url.pathname.split("/").at(-1);
    writes.push(action);
    if (action==="stop") {
      stopAt=Date.now();
      item.state="busy";
      await delay(58);
      await live.close({code:4000});
      await delay(Math.max(0,1948-(Date.now()-stopAt)));
      item.state=failStop?"running":"stopped";
      if (failStop) return route.fulfill({status:503,json:{error:"app_docker"}});
    }
    if (action==="purge"){
      assert.deepEqual(request.postDataJSON(),{value:item.id});
      purge++;
      item.state="purging";
      if (purge===1) return route.fulfill({status:409,json:{error:"app_volume_in_use"}});
      if (purge===2) return route.fulfill({status:503,json:{error:"app_purge_failed"}});
      item.state="gone";
    }
    return route.fulfill({json:{ok:true}});
  });
  await context.routeWebSocket("**/api/v1/apps/*/stream", socket => {
    socket.onMessage(raw => {
      const event=JSON.parse(raw);
      if (!event.csrf) return;
      if (event.csrf!==csrf || event.id!==item.id) throw Error("invalid handshake");
      handshakes.push({time:Date.now(),state:item.state});
      if (revoked || item.state==="busy") {
        void socket.close({code:1008,reason:revoked?"authentication_required":"app_busy"});
      } else {
        live=socket;
        socket.send(frame);
      }
    });
  });
  try {
    for(const p of [owner,actions]){
      await p.goto(base+"/#resources?tab=apps");
      await p.waitForSelector("[data-app-id] .ready");
    }
    for(const failure of [false,true]){
      failStop=failure;
      item.state="running";
      for(const p of [owner,actions]){
        await p.click("[data-app-refresh]");
        await p.waitForSelector("[data-app-id] .ready");
      }
      await open();
      const count=handshakes.length;
      const before=checks.length;
      await actions.click('[data-act="stop"]');
      await actions.waitForSelector(failure?"[data-app-alert]:not(:empty)":"[data-app-id] .stopped");
      await expectStatus(failure ? (zh?/仍在运行/:/still running/) : (zh?/应用已停止/:/app has stopped/i));
      assert.equal(handshakes.length,count+1,"unexpected additional reconnect");
      const retry=handshakes.at(-1);
      assert.equal(retry.state,"busy");
      assert.ok(retry.time-stopAt>=1100 && retry.time-stopAt<1948);
      assert.ok(checks.length-before>=2 && checks.length-before<=8);
      assert.ok(checks.every(ids=>ids.length===1&&ids[0]===item.id));
      assert.equal(await owner.locator(".hosted-status [data-retry]").isVisible(),failure);
      assert.equal(await owner.locator(".hosted-input button:enabled").count(),0);
      if (failure) await close();
      else await owner.click(".hosted-status [data-return]");
      await owner.waitForSelector(failure?"[data-app-id] .ready":"[data-app-id] .stopped");
      console.log(locale, failure?"stop failed":"stopped", "reconnect ms",retry.time-stopAt,"checks",checks.length-before);
    }
    assert.deepEqual(writes,["start","stop","start","stop"]);
    assert.ok(confirmations.every(msg=>msg.startsWith("Test editor · notes\n")));
    // An authentication refusal is never treated as a busy lifecycle.
    await open();
    const before=checks.length;
    revoked=true;
    await live.close({code:1008,reason:"authentication_required"});
    await expectStatus(zh?/登录/:/login/);
    const count=handshakes.length;
    await delay(1350);
    assert.equal(handshakes.length,count);
    assert.equal(checks.length,before);
    assert.equal(await owner.locator(".hosted-status [data-retry]").isVisible(),false);
    await close();
    revoked=false;
    // Never infer a successful stop or reconnect after a denied/failed status read.
    for (const code of [403,503]) {
      await open();
      readError=code;
      const connections=handshakes.length;
      await live.close({code:1008,reason:"app_busy"});
      await expectStatus(code===403 ? (zh?/登录/:/login/) : (zh?/无法确认/:/unknown/));
      assert.equal(await owner.locator(".hosted-status [data-retry]").isVisible(),false);
      assert.equal(handshakes.length,connections);
      await close();
      readError=0;
    }
    // A permanently busy app has a wall-clock bound, even when the tab's
    // timers have been throttled. Advance only the browser clock for this case.
    await owner.clock.install();
    await open();
    item.state="busy";
    const prior=checks.length;
    const sessions=handshakes.length;
    const firstRead=owner.waitForResponse(r=>r.url().includes("retry=notes"));
    await live.close({code:1008,reason:"app_busy"});
    await expectStatus(zh?/正在确认状态/:/Checking status/);
    await firstRead;
    await owner.clock.fastForward(33000);
    await expectStatus(zh?/无法确认/:/unknown/);
    const finalCount=checks.length;
    await owner.clock.fastForward(60000);
    assert.ok(finalCount>prior && finalCount-prior<=8);
    assert.equal(checks.length,finalCount);
    assert.equal(handshakes.length,sessions);
    item.state="running";
    await close();
    // Navigation keeps the owner window. Closing it cancels its probe even on another page.
    await open();
    item.state="busy";
    const beforeLeave=checks.length;
    pending=new Promise(done=>release=done);
    const aborted=owner.waitForEvent("requestfailed",r=>r.url().includes("retry=notes"));
    const probe=owner.waitForRequest(r=>r.url().includes("retry=notes"));
    await live.close({code:1008,reason:"app_busy"});
    await probe;
    await owner.evaluate(()=>{location.hash="resources?tab=hardware";});
    await owner.waitForSelector('[data-resources-tab="hardware"]');
    assert.equal(await owner.locator(".hosted-viewer.floating").count(),1);
    await close();
    await aborted;
    await owner.waitForSelector(".hosted-viewer",{state:"detached"});
    item.state="running";
    release();
    const last=handshakes.length;
    await delay(1350);
    assert.equal(handshakes.length,last);
    assert.equal(checks.length,beforeLeave+1);
    assert.equal(writes.filter(a=>a==="start").length,7);
    item.state="archived";
    await actions.click("[data-app-refresh]");
    await actions.waitForSelector("[data-app-id] .archived");
    for(const pattern of [zh?/仍被.*容器引用/:/referenced by a container/,zh?/未能确认.*清除/:/could not confirm/i]){
      await actions.click('[data-act="purge"]');
      await actions.waitForSelector("[data-app-alert]:not(:empty)");
      assert.match(await actions.locator("[data-app-alert]").innerText(),pattern);
      await actions.waitForSelector(".purging");
      await actions.waitForSelector('[data-act="purge"]:enabled');
    }
    await actions.click('[data-act="purge"]');
    await actions.waitForSelector("[data-app-list] .empty-state");
    assert.equal(purge,3);
    assert.equal(confirmations.length,8,"each purge needs both confirmations");
  } finally {
    release?.();
    await context.close();
  }
}
