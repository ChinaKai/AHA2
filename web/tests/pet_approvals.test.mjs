import test from "node:test";
import assert from "node:assert/strict";
import {readFile} from "node:fs/promises";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const root = resolve(import.meta.dirname, "..");
const {parsePetApprovalPayload, petApprovalOptions, petApprovalOptionLabel, petApprovalModelBatch, renderPetApprovalModelBatch, petApprovalRecommendation, renderPetApprovalDetail, renderPetApprovalOptionPicker, selectedPetApprovalOption} = await import(
  pathToFileURL(resolve(root, "build", "pet_approvals.js")).href
);

const pending = (payload, extra = {}) => ({kind: "owner_decision", status: "pending", payload, ...extra});

test("owner_decision payload options become selectable choices", () => {
  assert.deepEqual(petApprovalOptions(pending('{"options":["replay","skip"],"delivery_id":"d-1"}')), ["replay", "skip"]);
  assert.deepEqual(petApprovalOptions(pending({options: ["replay", "skip"]})), ["replay", "skip"]);
  assert.deepEqual(petApprovalOptions(pending('{"options":["replay","", 3, null, "replay","custom"]}')), ["replay", "custom"]);
  assert.equal(petApprovalOptionLabel("replay"), "重放");
  assert.equal(petApprovalOptionLabel("skip"), "跳过");
  assert.equal(petApprovalOptionLabel("keep_waiting"), "keep_waiting");
});

test("invalid, empty, or missing payloads keep the plain approval actions", () => {
  for (const payload of [undefined, "", "   ", "{not json", "null", "[]", '"text"', "42"]) {
    assert.deepEqual(parsePetApprovalPayload(payload), {}, `payload ${String(payload)}`);
    assert.deepEqual(petApprovalOptions(pending(payload)), [], `payload ${String(payload)}`);
  }
  assert.deepEqual(petApprovalOptions(pending("{}")), []);
  assert.deepEqual(petApprovalOptions(pending('{"options":[]}')), []);
  assert.deepEqual(petApprovalOptions(pending('{"options":"replay"}')), []);
  assert.deepEqual(petApprovalOptions(pending('{"options":[1,2]}')), []);
  assert.equal(renderPetApprovalOptionPicker("approval-1", []), "");
});

test("options only apply to pending owner_decision approvals", () => {
  const payload = '{"options":["replay","skip"]}';
  assert.deepEqual(petApprovalOptions(pending(payload, {kind: "delete_task"})), []);
  assert.deepEqual(petApprovalOptions(pending(payload, {status: "approved"})), []);
  assert.deepEqual(petApprovalOptions(pending(payload, {status: "cancelled"})), []);
});

test("picker escapes values and approve note must be an offered option", () => {
  const html = renderPetApprovalOptionPicker('a"1', ["skip", '<b>"x"</b>']);
  assert.match(html, /选择方案/);
  assert.match(html, /data-pet-approval-option="a&quot;1"/);
  assert.match(html, /<option value="">请选择方案<\/option>/);
  assert.match(html, /<option value="skip" data-i18n-ignore>跳过<\/option>/);
  assert.match(html, /value="&lt;b&gt;&quot;x&quot;&lt;\/b&gt;"/);
  assert.doesNotMatch(html, /<b>/);
  assert.equal(selectedPetApprovalOption(["replay", "skip"], "skip"), "skip");
  assert.equal(selectedPetApprovalOption(["replay", "skip"], ""), "");
  assert.equal(selectedPetApprovalOption(["replay", "skip"], "other"), "");
  assert.equal(selectedPetApprovalOption(["replay", "skip"], undefined), "");
});

test("batch model delete approvals show the snapshotted count and names", () => {
  const approval = {
    kind: "delete_models",
    status: "pending",
    payload: JSON.stringify({model_ids: ["m-1", "m-2"], model_names: ["Kimi A", "Kimi B"], count: 2}),
  };
  assert.deepEqual(petApprovalModelBatch(approval), {count: 2, names: ["Kimi A", "Kimi B"]});
  const html = renderPetApprovalModelBatch(approval);
  assert.match(html, /2 个/);
  assert.match(html, /Kimi A、Kimi B/);
  assert.equal(petApprovalModelBatch({kind: "delete_model", payload: approval.payload}), null);
  assert.equal(renderPetApprovalModelBatch({kind: "delete_model", payload: approval.payload}), "");
  // A malformed payload falls back to whatever is still readable instead of
  // throwing inside the approval list.
  assert.deepEqual(petApprovalModelBatch({kind: "delete_models", payload: "{not json"}), null);
  assert.deepEqual(petApprovalModelBatch({kind: "delete_models", payload: {model_names: ["Only"]}}), {count: 1, names: ["Only"]});
});

test("heavy approval cards show the executing state and refresh until it finishes", async () => {
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const approvals = await readFile(resolve(root, "src", "pet_approvals.ts"), "utf8");
  assert.match(approvals, /const executing = status === "executing"/);
  assert.match(approvals, /petWorkbench\.approvalExecutingHint/);
  assert.match(main, /const buttons = \[\.\.\.dialog\.querySelectorAll<HTMLButtonElement>\("\[data-pet-approval-decision\]"\)\]/);
  assert.match(main, /buttons\.forEach\(item => \{ item\.disabled = true; \}\)/);
  assert.match(main, /if \(result\.status === "executing"\) scheduleApprovalExecutionPoll\(\)/);
  assert.match(main, /function scheduleApprovalExecutionPoll\(\): void/);
  assert.match(main, /some\(item => item\.status === "executing"\)/);
});

test("approval cards wire the picker into approve and keep reject/cancel paths", async () => {
  const main = await readFile(resolve(root, "src", "main.ts"), "utf8");
  const approvals = await readFile(resolve(root, "src", "pet_approvals.ts"), "utf8");
  // The detail dialog is rendered by the shared approval module; main only
  // binds the decisions.
  assert.match(main, /renderPetApprovalDetail\(approval, \{[\s\S]{0,120}translate: petApprovalText/);
  assert.match(approvals, /renderPetApprovalOptionPicker\(item\.id, petApprovalOptions\(item\), translate, recommendation, options\.recommendationLabel\)/);
  assert.match(main, /if \(decision === "approve"\) \{[\s\S]{0,700}selectedPetApprovalOption\(options, select\?\.value\)[\s\S]{0,300}if \(!decisionReason\) \{[\s\S]{0,300}return;/);
  assert.match(main, /if \(decision === "reject"\) \{\s*decisionReason = \(window\.prompt\(t\("petApproval\.rejectReasonPrompt"\)\)/);
  assert.match(main, /api\.resolvePetApproval\(approvalID, decision, decisionReason\)/);
  // A failed resolve must show the server message inside the open dialog
  // instead of silently re-enabling the buttons.
  assert.match(main, /const showDialogError = \(dialog: HTMLDialogElement, message: string\): void => \{/);
  assert.match(approvals, /data-pet-approval-error/);
  assert.match(main, /showDialogError\(dialog, error instanceof Error \? error\.message : String\(error\)\)/);
  const app = await readFile(resolve(root, "build", "app.js"), "utf8");
  assert.match(app, /\.\/pet_approvals\.js\?v=[a-f0-9]{12}/);
});


test("only a valid recommendation is selected, labeled and explained", () => {
  const option = '<img src=x onerror="alert(1)">';
  const render = approval => renderPetApprovalDetail({id: "owner-decision", ...approval}, {
    translate: text => text, recommendationLabel: "Pet recommendation",
  });
  const approval = pending({options: ["other", option], recommended: option, reason: "<script>reason</script>"});
  assert.equal(petApprovalRecommendation(approval), option);
  const html = render(approval);
  assert.match(html, /value="&lt;img [^"]+" selected data-i18n-ignore>[^<]+Pet recommendation<\/option>/);
  assert.match(html, /data-i18n-ignore>&lt;script&gt;reason&lt;\/script&gt;<\/span>/);
  assert.doesNotMatch(html, /<(?:img|script)/);
  for (const recommended of [undefined, "missing", "", 7]) {
    const invalid = pending({options: ["other"], recommended, reason: "Should stay hidden"});
    assert.equal(petApprovalRecommendation(invalid), "");
    assert.doesNotMatch(render(invalid), /Pet recommendation|Should stay hidden|\bselected\b/);
  }
});

test("pending approvals with no usable resolution time keep waiting", async () => {
  const {petApprovalWaitingMinutes} = await import("../build/pet_approvals.js");
  const created_at = "2026-11-27T09:00:00Z";
  const now = Date.parse("2026-11-27T12:40:00Z");
  for (const resolved_at of ["0001-01-01T00:00:00Z", "", "invalid", undefined]) {
    assert.equal(petApprovalWaitingMinutes({id: "pending", status: "pending", created_at, resolved_at}, now), 220, String(resolved_at));
  }
  assert.equal(petApprovalWaitingMinutes({id: "approved", status: "approved", created_at, resolved_at: "2026-11-27T10:15:00Z"}, now), 75);
});

test("dead-letter approval lists every fixed ID and unknown outcome in both languages", async () => {
  const {applyLocale, t} = await import("../build/i18n.js");
  const items = Array.from({length: 135}, (_, index) => ({id: "delivery-" + index, unknown: index < 5}));
  const approval = {kind: "channel_dead_letter_skip", id: "batch", status: "pending", payload: JSON.stringify({
    instance_id: "<instance>", conversation_id: "conversation", items, expires_at: "2026-01-01T00:00:00Z",
  })};
  for (const locale of ["en-US", "zh-CN"]) {
    applyLocale(locale);
    const html = renderPetApprovalDetail(approval, {translate: t});
    assert.match(html, /&lt;instance&gt;.*conversation/);
    assert.match(html, /135.*5/);
    assert.match(html, /delivery-134/);
    assert.equal((html.match(/<li>/g) || []).length, 135);
    assert.match(html, locale === "en-US" ? /Nothing will be resent/ : /不会重发/);
  }
});
