import assert from "node:assert/strict";
import {EventEmitter} from "node:events";
import test from "node:test";
import {openView} from "./view.mjs";

for (const stage of ["throttled", "publishing"]) test("resize discards the " + stage + " frame without closing the live view", async t => {
  t.mock.timers.enable({apis:["setTimeout","Date"], now:10000});
  const advance = async ms => {
    t.mock.timers.tick(ms);
    await new Promise(resolve => setImmediate(resolve));
  };
  const client = Object.assign(new EventEmitter(), {send:async()=>({}),detach:async()=>{}});
  let width = 1280;
  const page = Object.assign(new EventEmitter(), {
    context:()=>({newCDPSession:async()=>client}),
    evaluate:async()=>({width,height:610,dpr:1,visible:true}),
    viewportSize:()=>({width,height:610}),
    screenshot:async()=>Buffer.from([137,80,78,71]),
  });
  const frames = [];
  const response = Object.assign(new EventEmitter(), {
    writeHead(){this.headersSent = true;}, flushHeaders(){}, end(){this.destroyed=true;},
    write(data){frames.push(data.readUInt16BE(4));return true;},
  });
  const tab={page, documentEpoch:1};
  const session={inputSlot:{run:fn=>fn()}};
  let hold = false, resume;
  const valid = async () => {
    if (!hold) return true;
    hold = false;
    return new Promise(resolve => { resume = () => resolve(true); });
  };
  await openView({tab,session,response,id:"test",valid,maxBytes:1024,bindDocument:true});
  try {
    // The frame sent at 950 ms throttles the next delivery until 1025.
    // At 1000 ms verification discovers a resize and invalidates its data.
    await advance(stage === "throttled" ? 950 : 850);
    if (stage === "throttled") client.emit("Page.screencastFrame",{data:"AgM=",sessionId:1});
    await advance(0);
    assert.equal(frames.at(-1),1280);
    const count = frames.length;
    await advance(stage === "throttled" ? 20 : 120);
    hold = stage === "publishing";
    client.emit("Page.screencastFrame",{data:"BAU=",sessionId:2});
    if (stage === "publishing") {
      // The old image is already in the asynchronous ownership check.
      await advance(0);
      assert.ok(resume);
    }
    width = 970;
    await advance(30);
    resume?.();
    await advance(25);
    assert.equal(frames.length,count,"old image escaped after resize");
    assert.ok(tab.view?.active(),"the invalidated timer closed the stream");
    await advance(220);
    await advance(0);
    assert.equal(frames.at(-1),970);
  } finally {
    tab.view?.close();
  }
});
