// task-1083: Settings -> Font size (this browser only) and the stylesheet
// split that pays for it. Reads web/build and web/dist, so run the Web build
// first (npm test does not build).
import assert from "node:assert/strict";
import {readFile, readdir} from "node:fs/promises";
import {resolve} from "node:path";
import test from "node:test";
import vm from "node:vm";

const root = resolve(import.meta.dirname, "..");

// Runs the head script against a stub document; storage is a Map, or null for
// a browser that refuses local storage.
async function boot(storage) {
  const script = await readFile(resolve(root, "src/assets/assistant/ui-scale.js"), "utf8");
  const properties = new Map();
  const listeners = [];
  const documentElement = {dataset: {}, style: {zoom: "", setProperty: (name, value) => properties.set(name, value)}};
  const context = {
    document: {documentElement},
    innerWidth: 1440,
    innerHeight: 900,
    window: {addEventListener: (type, listener) => listeners.push([type, listener])},
    localStorage: {
      getItem(key) {
        if (!storage) throw new Error("SecurityError");
        return storage.get(key) ?? null;
      },
    },
  };
  vm.runInNewContext(script, context);
  const resize = () => listeners.filter(([type]) => type === "resize").forEach(([, listener]) => listener());
  return {dataset: documentElement.dataset, properties, zoom: () => documentElement.style.zoom, resize};
}

test("the head script applies the saved font size before the app loads", async () => {
  for (const [saved, preference, scale] of [
    [undefined, "100", "1"], ["110", "110", "1.1"], ["120", "120", "1.2"], ["130", "130", "1.3"],
    ["100", "100", "1"], ["999", "100", "1"], ["1.2", "100", "1"], ["", "100", "1"],
  ]) {
    const storage = new Map(saved === undefined ? [] : [["aha2.font-scale", saved]]);
    const page = await boot(storage);
    assert.equal(page.dataset.fontScalePreference, preference, `stored ${saved}`);
    assert.equal(page.properties.get("--font-scale"), scale, `stored ${saved}`);
  }
});

test("font size and interface scale are independent and both re-apply on resize", async () => {
  const page = await boot(new Map([["aha2.font-scale", "120"], ["aha2.ui-scale", "150"]]));
  assert.equal(page.zoom(), "1.5");
  assert.equal(page.properties.get("--ui-scale"), "1.5");
  assert.equal(page.properties.get("--font-scale"), "1.2");
  // The settings page writes the dataset and dispatches resize.
  page.dataset.fontScalePreference = "130";
  page.resize();
  assert.equal(page.properties.get("--font-scale"), "1.3");
  assert.equal(page.zoom(), "1.5", "changing the font size leaves the zoom alone");
  page.dataset.uiScalePreference = "100";
  page.resize();
  assert.equal(page.zoom(), "1");
  assert.equal(page.properties.get("--font-scale"), "1.3", "changing the zoom leaves the font size alone");
});

test("blocked local storage falls back to 100% text and auto scale", async () => {
  const page = await boot(null);
  assert.equal(page.dataset.fontScalePreference, "100");
  assert.equal(page.dataset.uiScalePreference, "auto");
  assert.equal(page.properties.get("--font-scale"), "1");
});

test("the settings card offers the font size next to, not instead of, the interface scale", async () => {
  const source = await readFile(resolve(root, "src/main.ts"), "utf8");
  assert.match(source, /<select id="ui-scale-setting">/);
  assert.match(source, /<select id="font-scale-setting">/);
  assert.match(source, /const fontScaleOptions = \["100", "110", "120", "130"\];/);
  // Stored per browser under the same scheme as the interface scale; never
  // sent to the settings API.
  assert.match(source, /localStorage\.setItem\(`aha2\.\$\{name\}`, value\)/);
  assert.match(source, /\["font-scale", "fontScalePreference", fontScaleOptions\]/);
  const {t, applyLocale} = await import(resolve(root, "build/i18n.js"));
  for (const [locale, title, labels] of [
    ["zh-CN", "字体大小", ["标准 100%", "偏大 110%", "大 120%", "特大 130%"]],
    ["en-US", "Font size", ["Standard 100%", "Large 110%", "Larger 120%", "Largest 130%"]],
  ]) {
    applyLocale(locale);
    assert.equal(t("fontScale.title"), title);
    assert.deepEqual(["100", "110", "120", "130"].map(value => t(`fontScale.${value}`)), labels);
    assert.notEqual(t("fontScale.note"), "fontScale.note");
  }
});

test("every shipped px font size follows --font-scale", async () => {
  const css = await readFile(resolve(root, "src/styles.css"), "utf8");
  for (const size of [11, 12, 13, 14, 16, 20, 26]) {
    assert.match(css, new RegExp(`--font-size-${size}: calc\\(${size}px \\* var\\(--font-scale\\)\\);`));
  }
  assert.match(css, /--font-scale: 1;/);
  const dist = resolve(root, "dist");
  const sheets = (await readdir(dist)).filter(name => name.endsWith(".css"));
  assert.deepEqual(sheets.map(name => name.replace(/\.[a-f0-9]{12}\./, ".")).sort(), ["styles.css", "workspace-terminal.css", "workspace-viewer.css"]);
  for (const name of sheets) {
    // Terminal character grids are the one exception (see the next test).
    const rules = (await readFile(resolve(dist, name), "utf8")).split("}").filter(rule => !/xterm|mobile-terminal/.test(rule.split("{")[0]));
    for (const rule of rules) {
      assert.doesNotMatch(rule, /font-size:\s*\d*\.?\d+px/, `${name} has an unscaled font-size: ${rule}`);
      assert.doesNotMatch(rule, /[{;]font:(?:[a-z0-9-]+\s+)*\d*\.?\d+px/, `${name} has an unscaled font shorthand: ${rule}`);
    }
  }
  const app = await readFile(resolve(dist, sheets.find(name => name.startsWith("styles."))), "utf8");
  // A px line-height next to a px size grows with it; terminal rows sized by
  // JavaScript keep their !important line-height.
  assert.match(app, /\.composer textarea\{[^}]*font-size:calc\(13px \* var\(--font-scale\)\);line-height:calc\(20px \* var\(--font-scale\)\)/);
  assert.match(app, /\.page-head h1\{[^}]*font-size:calc\(24px \* var\(--font-scale\)\);line-height:calc\(32px \* var\(--font-scale\)\)/);
  assert.match(app, /\.hardware-xterm \.xterm-rows>div\{[^}]*line-height:15px!important/);
  assert.match(app, /font:600 calc\(9px \* var\(--font-scale\)\)\/1 /);
  // Spacing and layout sizes are not text and stay as written.
  assert.match(app, /\.language-settings-panel\{[^}]*padding:14px 16px/);
  // Lazy modules that inject their own rules use the same factor.
  for (const name of ["knowledge_vault.ts", "knowledge_vault_settings.ts"]) {
    const source = await readFile(resolve(root, "src", name), "utf8");
    assert.doesNotMatch(source, /font-size:\s*\d+px/, `${name} has an unscaled font-size`);
  }
});

test("terminal character grids keep their written size at every font size", async () => {
  const dist = resolve(root, "dist");
  const app = await readFile(resolve(dist, (await readdir(dist)).find(name => /^styles\.[a-f0-9]{12}\.css$/.test(name))), "utf8");
  // Rows are clipped 15px boxes; a scaled 13px font would cut accents and
  // line ends off (task-1085 review, 390px touch at 130%).
  assert.match(app, /\.hardware-xterm \.xterm-rows\{[^}]*font:13px\/15px ui-monospace/);
  assert.match(app, /\.hardware-mobile-terminal-view\{[^}]*font:13px\/15px ui-monospace/);
  assert.match(app, /\.hardware-mobile-terminal-input\{[^}]*font-size:16px/);
  assert.ok(!/\.hardware-xterm[^{}]*\{[^}]*--font-scale/.test(app), "no hardware terminal rule follows --font-scale");
  // Terminal chrome around the grid (soft keys, toolbar labels) still scales.
  assert.match(app, /\.hardware-terminal-keys button\{[^}]*font:calc\(10px \* var\(--font-scale\)\)/);
});

test("the build rewrite touches real declarations only", async () => {
  const {scaleFontSizes, FIXED_FONT_SELECTOR} = await import(resolve(root, "../scripts/web-font-scale.mjs"));
  // Custom properties are not font sizes, even when their name says so.
  assert.equal(scaleFontSizes(".a { --example-font-size: 14px; --x-font: 12px Inter; --line-height: 9px; }"),
    ".a { --example-font-size: 14px; --x-font: 12px Inter; --line-height: 9px; }");
  // Comments, both outside and inside a block, are copied as written.
  assert.equal(scaleFontSizes("/* font-size: 14px; } .x { font-size: 1px */ .a { /* font-size: 14px */ color: red; }"),
    "/* font-size: 14px; } .x { font-size: 1px */ .a { /* font-size: 14px */ color: red; }");
  // So are strings, including ones with braces, semicolons and escapes.
  assert.equal(scaleFontSizes(`.a::before { content: "font: 12px; }"; } .b::after { content: 'font-size: 9px \\' }'; }`),
    `.a::before { content: "font: 12px; }"; } .b::after { content: 'font-size: 9px \\' }'; }`);
  // Next to them, real declarations still change.
  assert.equal(scaleFontSizes(`.a { content: "font-size: 1px"; font-size: 14px; line-height: 20px; --font-size-x: 3px; } /* c */ .b { font: 600 9px/12px mono; }`),
    `.a { content: "font-size: 1px"; font-size: calc(14px * var(--font-scale)); line-height: calc(20px * var(--font-scale)); --font-size-x: 3px; } /* c */ .b { font: 600 calc(9px * var(--font-scale))/calc(12px * var(--font-scale)) mono; }`);
  // A px line-height only follows a size scaled in the same rule; !important
  // ones stay.
  assert.equal(scaleFontSizes(".a { line-height: 15px; } .b { font-size: 10px; line-height: 15px !important; }"),
    ".a { line-height: 15px; } .b { font-size: calc(10px * var(--font-scale)); line-height: 15px !important; }");
  // Terminal grids keep their size, also inside at-rules.
  assert.equal(scaleFontSizes("@media (max-width: 1px) { .hardware-xterm .xterm-rows { font: 13px/15px mono; } }"),
    "@media (max-width: 1px) { .hardware-xterm .xterm-rows { font: 13px/15px mono; } }");
  assert.ok(FIXED_FONT_SELECTOR.test(".hardware-mobile-terminal-view") && !FIXED_FONT_SELECTOR.test(".hardware-terminal-keys button"));
});

test("the workspace viewer's rules load with the viewer, not on the first screen", async () => {
  const dist = resolve(root, "dist");
  const names = await readdir(dist);
  const app = await readFile(resolve(dist, names.find(name => /^styles\.[a-f0-9]{12}\.css$/.test(name))), "utf8");
  const viewer = await readFile(resolve(dist, "workspace-viewer.css"), "utf8");
  for (const rule of [".workspace-viewer{", ".wv-header{", ".wv-layout{", ".wv-code{", ".wv-drawers{"]) {
    assert.ok(viewer.includes(rule), `workspace-viewer.css misses ${rule}`);
    assert.ok(!app.includes(rule), `the first-screen stylesheet still has ${rule}`);
  }
  // The entry links live on ordinary pages and keep their styles there.
  assert.ok(app.includes(".workspace-viewer-entry{"));
  assert.ok(!viewer.includes(".workspace-viewer-entry"));
  assert.ok(!viewer.includes(".wv-terminal"), "terminal rules stay in workspace-terminal.css");
  // The readable build has the same split, and the entry waits for the sheet.
  const build = resolve(root, "build");
  assert.match(await readFile(resolve(build, "workspace-viewer.css"), "utf8"), /\.wv-header \{/);
  assert.doesNotMatch(await readFile(resolve(build, "styles.css"), "utf8"), /\.wv-header \{/);
  const main = await readFile(resolve(build, "app.js"), "utf8");
  assert.match(main, /Promise\.all\(\[\s*import\("\.\/workspace_viewer\.js\?v=[a-f0-9]{12}"\),\s*loadStylesheet\("\/workspace-viewer\.css"\)\s*\]\)/);
  assert.match(main, /from "\.\/terminal_assets\.js\?v=[a-f0-9]{12}"/, "app.js shares the versioned stylesheet loader");
  const entry = names.find(name => /^app\.[a-f0-9]{12}\.js$/.test(name));
  assert.ok((await readFile(resolve(dist, entry), "utf8")).includes('"/workspace-viewer.css"'));
});

test("the pet records nav links to the pet workspace in the Workspace Viewer", async () => {
  const {renderPetRecords} = await import(resolve(root, "build/pet_desk.js"));
  // pet_desk.js reads the locale from the versioned i18n singleton.
  const versioned = (await readFile(resolve(root, "build/pet_desk.js"), "utf8")).match(/from "\.\/(i18n\.js\?v=[^"]+)"/)[1];
  const {applyLocale, t} = await import(new URL(`../build/${versioned}`, import.meta.url).href);
  assert.match(await readFile(resolve(root, "build/pet_desk.js"), "utf8"), /from "\.\/icons\.js\?v=[a-f0-9]{12}"/);
  const calls = [];
  const workspaceEntry = (className, options) => {
    calls.push({className, ...options});
    return `<a class="${className}" data-workspace-id="${options.workspace}">${options.content}</a>`;
  };
  for (const [locale, label] of [["zh-CN", "浏览宠物工作区"], ["en-US", "Browse pet workspace"]]) {
    applyLocale(locale);
    calls.length = 0;
    const html = renderPetRecords([], [], {translate: t, emptyCore: "", emptyWorklog: "", group: "judgment", workspaceEntry});
    assert.deepEqual(calls.map(({className, workspace, label}) => ({className, workspace, label})),
      [{className: "pet-record-workspace", workspace: "workspace_pet", label}]);
    assert.ok(calls[0].content.includes(`<span>${label}</span>`));
    assert.ok(calls[0].content.includes("<small data-workspace-entry-reason hidden></small>"));
    // Inside the records nav, after the six group buttons.
    const nav = html.slice(html.indexOf('<nav id="pet-record-toc-nav"'), html.indexOf("</nav>"));
    assert.ok(nav.lastIndexOf("data-pet-record-group") < nav.indexOf('data-workspace-id="workspace_pet"'));
  }
  // Without the main-page link builder (other callers) nothing is added.
  assert.ok(!renderPetRecords([], [], {translate: t, emptyCore: "", emptyWorklog: ""}).includes("workspace_pet"));
});
