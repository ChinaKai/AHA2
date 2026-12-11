import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {resolve} from "node:path";
import {pathToFileURL} from "node:url";

const modulesDir = resolve(import.meta.dirname, "..", "build");
const composer = await import(pathToFileURL(resolve(modulesDir, "task_composer.js")));
const {bindTaskAttachmentDrop} = await import(pathToFileURL(resolve(modulesDir, "task_attachment_drop.js")));
const mailTask = await import(pathToFileURL(resolve(modulesDir, "mail_task.js")));

const MiB = 1024 * 1024;
const appSource = readFileSync(resolve(modulesDir, "app.js"), "utf8");
const mailSource = readFileSync(resolve(modulesDir, "mail_task.js"), "utf8");

function attachmentDropFixture(blockedReason = "") {
  const form = new EventTarget();
  form.dataset = {};
  const hint = {hidden: true, textContent: ""};
  const uploads = [];
  const errors = [];
  bindTaskAttachmentDrop(form, hint, () => blockedReason, files => uploads.push(files), error => errors.push(error));
  const dispatch = (type, dataTransfer) => {
    const event = Object.assign(new Event(type, {cancelable: true}), {dataTransfer});
    form.dispatchEvent(event);
    return event.defaultPrevented;
  };
  return {form, hint, uploads, errors, dispatch};
}

test("attachment drop highlights across child transitions and clears on exit or drop", () => {
  const {form, hint, uploads, dispatch} = attachmentDropFixture();
  const files = [new File(["a"], "a.txt"), new File(["b"], "b.txt")];
  const data = {types: ["Files"], files, items: []};

  assert.equal(dispatch("dragenter", data), true);
  assert.equal(form.dataset.attachmentDrag, "ready");
  assert.equal(hint.hidden, false);
  dispatch("dragenter", data);
  dispatch("dragleave", data);
  assert.equal(hint.hidden, false, "moving onto a child keeps the hint");
  dispatch("dragleave", data);
  assert.equal(hint.hidden, true);
  assert.equal(form.dataset.attachmentDrag, undefined);

  assert.equal(dispatch("dragover", data), true);
  assert.equal(data.dropEffect, "copy");
  assert.equal(dispatch("drop", data), true);
  assert.equal(hint.hidden, true);
  assert.deepEqual(uploads, [files]);
});

test("attachment drop leaves text alone and rejects blocked or invalid files", () => {
  const blocked = attachmentDropFixture("当前无法上传附件");
  const file = new File(["data"], "entry.txt");
  const data = {types: ["Files"], files: [file], items: []};
  const text = {types: ["text/plain"]};
  for (const type of ["dragenter", "dragover", "drop"]) {
    assert.equal(blocked.dispatch(type, text), false, type);
  }
  assert.equal(blocked.hint.hidden, true);
  assert.deepEqual(blocked.errors, []);

  assert.equal(blocked.dispatch("dragover", data), true);
  assert.equal(data.dropEffect, "none");
  assert.equal(blocked.form.dataset.attachmentDrag, "blocked");
  assert.equal(blocked.hint.textContent, "当前无法上传附件");
  assert.equal(blocked.dispatch("drop", data), true);
  assert.equal(blocked.hint.hidden, true);
  assert.deepEqual(blocked.errors, ["当前无法上传附件"]);
  assert.deepEqual(blocked.uploads, []);

  const invalid = attachmentDropFixture();
  const directory = {kind: "file", webkitGetAsEntry: () => ({isDirectory: true}), getAsFile: () => file};
  const unreadable = {kind: "file", getAsFile: () => null};
  for (const payload of [
    {...data, files: []},
    {...data, files: [new File([], "empty.txt")]},
    {...data, items: [directory]},
    {...data, items: [unreadable]},
  ]) {
    assert.equal(invalid.dispatch("drop", payload), true);
  }
  assert.equal(invalid.errors.length, 4);
  assert.ok(invalid.errors.every(error => error.includes("不支持文件夹")));
  assert.deepEqual(invalid.uploads, []);
});

test("Task attachment hint and pre-upload validation use the 8 / 200MiB limit", () => {
  assert.equal(composer.TASK_ATTACHMENT_MAX_COUNT, 8);
  assert.equal(composer.TASK_ATTACHMENT_MAX_BYTES, 200 * MiB);
  assert.equal(composer.taskAttachmentLimitHint(), "每条消息最多 8 个，单文件 ≤200MiB");

  assert.equal(
    composer.taskAttachmentValidationError(7, [{name: "exact.bin", size: 200 * MiB}]),
    "",
    "the boundary size and count are accepted",
  );
  assert.match(
    composer.taskAttachmentValidationError(8, [{name: "ninth.bin", size: 1}]),
    /最多发送 8 个附件/,
  );
  const oversized = composer.taskAttachmentValidationError(0, [
    {name: "ok.bin", size: 1},
    {name: "too-big.bin", size: 200 * MiB + 1},
  ]);
  assert.match(oversized, /超过 200MiB/);
  assert.match(oversized, /too-big\.bin/);
  assert.doesNotMatch(oversized, /ok\.bin/);

  assert.match(appSource, /taskAttachmentLimitHint\(\)/, "the composer title shares the limit hint");
  const validationIndex = appSource.indexOf("taskAttachmentValidationError(drafts.length, files)");
  const uploadIndex = appSource.indexOf("api.uploadAttachment(taskID, file)");
  assert.ok(validationIndex >= 0, "uploads run the shared validator");
  assert.ok(uploadIndex > validationIndex, "oversized selections never reach the upload call");
});

test("mail attachment hint keeps 10 / 50MiB / 100MiB and marks executable rows unavailable", () => {
  assert.equal(mailTask.MAIL_ATTACHMENT_MAX_COUNT, 10);
  assert.equal(mailTask.MAIL_ATTACHMENT_MAX_BYTES, 50 * MiB);
  assert.equal(mailTask.MAIL_TOTAL_ATTACHMENT_MAX_BYTES, 100 * MiB);
  assert.equal(
    mailTask.MAIL_ATTACHMENT_LIMIT_HINT,
    "最多 10 个、单文件 ≤50MiB、合计 ≤100MiB、可执行/脚本附件不支持",
  );

  for (const name of ["setup.EXE", "run.Bat", "task.cmd", "tool.ps1", "app.JS", "v.vbs", "s.scr", "pkg.msi", "dir/sub/tool.ps1"]) {
    assert.equal(mailTask.mailAttachmentUnavailableReason(name), "可执行或脚本附件不支持", name);
  }
  for (const name of ["report.pdf", "notes.exe.txt", "archive.jsx", "readme", ""]) {
    assert.equal(mailTask.mailAttachmentUnavailableReason(name), "", name);
  }

  assert.equal(mailTask.mailAttachmentSelectionError([{name: "report.pdf", size: 50 * MiB}]), "");
  assert.equal(
    mailTask.mailAttachmentSelectionError([
      {name: "first.bin", size: 50 * MiB},
      {name: "second.bin", size: 50 * MiB},
    ]),
    "",
    "exactly 100MiB in total is accepted",
  );
  assert.match(
    mailTask.mailAttachmentSelectionError(Array.from({length: 11}, (_, index) => ({name: `a${index}.txt`, size: 1}))),
    /最多 10 个附件/,
  );
  assert.match(
    mailTask.mailAttachmentSelectionError([{name: "big.bin", size: 50 * MiB + 1}]),
    /big\.bin.*超过 50MiB/,
  );
  assert.match(
    mailTask.mailAttachmentSelectionError([
      {name: "first.bin", size: 50 * MiB},
      {name: "second.bin", size: 50 * MiB},
      {name: "third.bin", size: 1},
    ]),
    /合计超过 100MiB/,
  );
  assert.match(
    mailTask.mailAttachmentSelectionError([{name: "setup.exe", size: 1}]),
    /可执行或脚本/,
  );

  assert.equal(
    mailTask.mailArtifactSourceName({label: "installer", attachment_id: "att-1"}, [{id: "att-1", name: "setup.exe"}]),
    "setup.exe",
    "build artifact checks use the underlying attachment name",
  );
  assert.equal(
    mailTask.mailArtifactSourceName({label: "setup.exe", attachment_id: "missing"}, []),
    "setup.exe",
    "the label remains the fallback when the source is unavailable",
  );
  assert.match(mailSource, /mailArtifactSourceName\(artifact, options\.attachments/, "artifact rows resolve the source name");
  assert.match(mailSource, /data-mail-name="\$\{escapeHTML\(sourceName\)\}"/, "validation stores the source name, not the label");

  assert.match(mailSource, /data-mail-attachment-limit/, "the mail limit hint is rendered");
  assert.match(mailSource, /MAIL_ATTACHMENT_LIMIT_HINT/, "the rendered hint uses the shared constant");
  assert.match(mailSource, /unavailable \? " disabled" : ""/, "executable or script rows disable their checkbox");
  assert.match(mailSource, /不支持：\$\{escapeHTML\(unavailable\)\}/, "the disabled reason is visible");
  assert.match(mailSource, /attachmentSelectionValid\(\)/, "preview and submit validate the selection");
});
