// task-1083 / task-1086: Settings -> Font size and interface scale, saved on
// the server and applied on desktop only, plus the stylesheet split that pays
// for it. Reads web/build and web/dist, so run the Web build first (npm test
// does not build).
import assert from "node:assert/strict";
import {readFile, readdir} from "node:fs/promises";
import {resolve} from "node:path";
import test from "node:test";
import vm from "node:vm";

const root = resolve(import.meta.dirname, "..");

// Runs the head script against a stub document. `injected` is what the server
// wrote onto <html>; storage holds old per-browser values that must be ignored.
async function boot(injected = {}, {width = 1440, height = 900, touchOnly = false, file = "src/assets/assistant/ui-scale.js"} = {}) {
  const script = await readFile(resolve(root, file), "utf8");
  const properties = new Map();
  const listeners = [];
  const attributes = new Set();
  const documentElement = {
    dataset: {...injected},
    style: {zoom: "", setProperty: (name, value) => properties.set(name, value)},
    toggleAttribute: (name, force) => force ? attributes.add(name) : attributes.delete(name),
  };
  const media = {matches: touchOnly, listeners: [], addEventListener(type, listener) { this.listeners.push(listener); }};
  const context = {
    document: {documentElement},
    innerWidth: width,
    innerHeight: height,
    matchMedia: query => {
      assert.equal(query, "(pointer: coarse) and (hover: none)");
      return media;
    },
    window: {addEventListener: (type, listener) => listeners.push([type, listener])},
    localStorage: {getItem: () => { throw new Error("ui-scale.js must not read local storage"); }},
  };
  vm.runInNewContext(script, context);
  const resize = (nextWidth = context.innerWidth, nextHeight = context.innerHeight) => {
    context.innerWidth = nextWidth;
    context.innerHeight = nextHeight;
    listeners.filter(([type]) => type === "resize").forEach(([, listener]) => listener());
  };
  return {
    dataset: documentElement.dataset, properties, resize, media,
    zoom: () => documentElement.style.zoom,
    mobile: () => attributes.has("data-mobile-scale"),
  };
}

test("the head script applies the server-injected sizes before the app loads", async () => {
  for (const [saved, preference, scale] of [
    [undefined, "100", "1"], ["110", "110", "1.1"], ["120", "120", "1.2"], ["130", "130", "1.3"],
    ["150", "150", "1.5"], ["175", "175", "1.75"], ["200", "200", "2"],
    ["100", "100", "1"], ["999", "100", "1"], ["1.2", "100", "1"], ["", "100", "1"], ["125", "100", "1"],
  ]) {
    const page = await boot(saved === undefined ? {} : {fontScalePreference: saved});
    assert.equal(page.dataset.fontScalePreference, preference, `injected ${saved}`);
    assert.equal(page.properties.get("--font-scale"), scale, `injected ${saved}`);
  }
  for (const [saved, preference, zoom] of [[undefined, "auto", "1"], ["125", "125", "1.25"], ["200", "200", "2"], ["110", "auto", "1"], ["x", "auto", "1"]]) {
    const page = await boot(saved === undefined ? {} : {uiScalePreference: saved});
    assert.equal(page.dataset.uiScalePreference, preference, `injected ui ${saved}`);
    assert.equal(page.zoom(), zoom, `injected ui ${saved}`);
  }
  // The shipped (minified) copy behaves the same.
  const shipped = await boot({uiScalePreference: "150", fontScalePreference: "200"}, {file: "dist/assets/assistant/ui-scale.js"});
  assert.equal(shipped.zoom(), "1.5");
  assert.equal(shipped.properties.get("--font-scale"), "2");
  assert.doesNotMatch(await readFile(resolve(root, "dist/assets/assistant/ui-scale.js"), "utf8"), /\/\/|\/\*/, "shipped without comments");
});

test("font size and interface scale are independent and both re-apply on resize", async () => {
  const page = await boot({fontScalePreference: "120", uiScalePreference: "150"});
  assert.equal(page.zoom(), "1.5");
  assert.equal(page.properties.get("--ui-scale"), "1.5");
  assert.equal(page.properties.get("--font-scale"), "1.2");
  // The settings page writes the dataset and dispatches resize.
  page.dataset.fontScalePreference = "200";
  page.resize();
  assert.equal(page.properties.get("--font-scale"), "2");
  assert.equal(page.zoom(), "1.5", "changing the font size leaves the zoom alone");
  page.dataset.uiScalePreference = "100";
  page.resize();
  assert.equal(page.zoom(), "1");
  assert.equal(page.properties.get("--font-scale"), "2", "changing the zoom leaves the font size alone");
});

test("mobile viewports ignore the saved desktop sizes and resize switches back and forth", async () => {
  const saved = {uiScalePreference: "200", fontScalePreference: "200"};
  const phone = await boot(saved, {width: 390, height: 844});
  assert.equal(phone.mobile(), true);
  assert.equal(phone.zoom(), "1");
  assert.equal(phone.properties.get("--ui-scale"), "1");
  assert.equal(phone.properties.get("--font-scale"), "1");
  assert.equal(phone.dataset.uiScalePreference, "200", "the saved value is kept, only not applied");
  // 760 is mobile, 761 desktop (styles.css: max-width 760px).
  phone.resize(760, 900);
  assert.equal(phone.mobile(), true);
  phone.resize(761, 900);
  assert.equal(phone.mobile(), false);
  assert.equal(phone.zoom(), "2");
  assert.equal(phone.properties.get("--font-scale"), "2");
  phone.resize(700, 900);
  assert.equal([phone.mobile(), phone.zoom(), phone.properties.get("--font-scale")].join(), "true,1,1");

  // The breakpoint is the window, not the zoomed layout: 1440 at 200% is a
  // 720px layout but still a desktop.
  const desktop = await boot(saved, {width: 1440, height: 900});
  assert.equal([desktop.mobile(), desktop.zoom(), desktop.properties.get("--font-scale")].join(), "false,2,2");

  // A touch-screen laptop (fine pointer that hovers) stays desktop; a
  // touch-only phone held sideways is mobile even past 760px.
  const laptop = await boot(saved, {width: 1366, height: 768, touchOnly: false});
  assert.equal(laptop.mobile(), false);
  const landscape = await boot(saved, {width: 915, height: 412, touchOnly: true});
  assert.equal([landscape.mobile(), landscape.zoom()].join(), "true,1");
  const tablet = await boot(saved, {width: 1180, height: 820, touchOnly: true});
  assert.equal(tablet.mobile(), false, "a large touch tablet keeps the desktop sizes");
  // Docking a keyboard/mouse flips the media query without a resize.
  landscape.media.matches = false;
  landscape.media.listeners.forEach(listener => listener());
  assert.equal([landscape.mobile(), landscape.zoom()].join(), "false,2");
});

test("the settings card saves both sizes to the server and hides them on mobile", async () => {
  const source = await readFile(resolve(root, "src/main.ts"), "utf8");
  assert.match(source, /<select id="ui-scale-setting">/);
  assert.match(source, /<select id="font-scale-setting">/);
  assert.match(source, /const fontScaleOptions = \["100", "110", "120", "130", "150", "175", "200"\];/);
  assert.match(source, /\["font-scale", "fontScalePreference", "font_scale"\]/);
  assert.equal((source.match(/class="language-settings-field desktop-scale"/g) || []).length, 2);
  assert.doesNotMatch(source, /aha2\.(?:ui|font)-scale/, "no per-browser copy any more");
  const css = await readFile(resolve(root, "src/styles.css"), "utf8");
  assert.match(css, /\[data-mobile-scale\] \.desktop-scale \{ display: none; \}/);
  const {t, applyLocale} = await import(resolve(root, "build/i18n.js"));
  for (const [locale, title, labels, note] of [
    ["zh-CN", "字体大小", ["标准 100%", "偏大 110%", "大 120%", "特大 130%", "超大 150%", "巨大 175%", "最大 200%"], /保存到服务端，仅桌面端生效/],
    ["en-US", "Font size", ["Standard 100%", "Large 110%", "Larger 120%", "Very large 130%", "Extra large 150%", "Huge 175%", "Maximum 200%"], /Saved on the server; desktop only/],
  ]) {
    applyLocale(locale);
    assert.equal(t("fontScale.title"), title);
    assert.deepEqual(["100", "110", "120", "130", "150", "175", "200"].map(value => t(`fontScale.${value}`)), labels);
    for (const key of ["fontScale.note", "uiScale.note"]) {
      assert.match(t(key), note, `${locale} ${key}`);
      assert.doesNotMatch(t(key), /浏览器|browser/i, `${locale} ${key}`);
    }
    assert.notEqual(t("scale.saveFailed"), "scale.saveFailed");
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
  assert.deepEqual(sheets.map(name => name.replace(/\.[a-f0-9]{12}\./, ".")).sort(), ["onboarding.css", "styles.css", "workspace-terminal.css", "workspace-viewer.css"]);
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
