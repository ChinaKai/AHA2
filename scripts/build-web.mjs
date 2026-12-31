import {readFile, readdir, mkdir, writeFile, copyFile, rm, cp} from "node:fs/promises";
import {createHash} from "node:crypto";
import {createRequire, stripTypeScriptTypes} from "node:module";
import {resolve, basename} from "node:path";
// Settings -> Font size: rewrites px text sizes to follow --font-scale.
import {scaleFontSizes} from "./web-font-scale.mjs";

// Two outputs come out of one build:
//   web/build/  readable ES modules, one file per source module. Tests and the
//               optional browser checks read it, so identifiers and strings
//               stay intact; it is never embedded into the Go binary.
//   web/dist/   production assets: one minified ESM bundle, one minified
//               stylesheet, both with content-hashed names, plus assets and
//               vendor files. This is what Go embeds and serves.
const root = resolve(import.meta.dirname, "..");
const source = resolve(root, "web");
const modulesOutput = resolve(source, "build");
const output = resolve(source, "dist");
const terminalStylesBlock = /\/\* workspace-terminal:start \*\/([\s\S]*?)\/\* workspace-terminal:end \*\//;
const viewerStylesBlock = /\/\* workspace-viewer:start \*\/([\s\S]*?)\/\* workspace-viewer:end \*\//;
const onboardingStylesBlock = /\/\* onboarding:start \*\/([\s\S]*?)\/\* onboarding:end \*\//;

async function readStyles() {
  const [styles, mailStyles] = await Promise.all(["styles.css", "mail.css"].map(async name =>
    scaleFontSizes(await readFile(resolve(source, "src", name), "utf8"))));
  const [block, terminalStyles] = styles.match(terminalStylesBlock) || [];
  if (!block) throw new Error("workspace terminal styles are missing");
  const [viewerBlock, viewerStyles] = styles.match(viewerStylesBlock) || [];
  if (!viewerBlock) throw new Error("workspace viewer styles are missing");
  const [onboardingBlock, onboardingStyles] = styles.match(onboardingStylesBlock) || [];
  if (!onboardingBlock) throw new Error("onboarding styles are missing");
  return [`${styles.replace(block, "").replace(viewerBlock, "").replace(onboardingBlock, "")}\n${mailStyles}`, terminalStyles, viewerStyles, onboardingStyles];
}

// esbuild is pinned in web/package.json. Resolve it from there so a plain
// `node scripts/build-web.mjs` works from the repository root.
let esbuild;
try {
  esbuild = createRequire(resolve(source, "package.json"))("esbuild");
} catch {
  throw new Error("esbuild is not installed; run `npm ci` in web/ before building");
}

const moduleNames = ["api", "i18n", "icons", "types", "date_time", "lazy_page", "pet_bubble", "pet_character", "pet_navigation", "pet_inspection_settings", "pet_approvals", "pet_workbench", "pet_desk", "pet_lifecycle", "runtime_picker", "task_agents", "task_composer", "task_attachment_drop", "task_drafts", "task_filters", "task_delete_job", "hardware_terminal", "hardware_panel", "hardware_resources", "browser_kinds", "browser_login", "browser_resources", "app_resources", "app_viewer", "task_apps", "browser_task_panel", "mail_cards", "mail_editor", "mail_resources", "mail_task", "task_channel_panel", "task_channel_handoff", "resources", "shared_control_state", "desktop_panel", "task_tools", "mcp_page", "markdown", "conversation_ui", "ui_helpers", "model_health", "model_add", "model_add_dialog", "model_selection", "prompt_admin", "proxy_settings", "data_retention", "system_update", "settings_nav", "update_badge", "sync_settings", "account_actions", "codex_accounts", "agy_accounts", "claude_accounts", "skill_groups", "knowledge_workspace", "knowledge_vault", "knowledge_vault_settings", "task_vault_skills", "model_source_picker", "channels", "assistant", "backends", "onboarding", "onboarding_spotlight", "pet_first_wake", "project_list", "workspace_entry", "workspace_viewer", "workspace_terminal", "terminal_assets", "command_palette", "main"];

async function writeAssets(target) {
  await mkdir(resolve(target, "vendor"), {recursive: true});
  await cp(resolve(source, "src", "assets", "assistant"), resolve(target, "assets", "assistant"), {recursive: true});
  // The head scale script is part of the first-screen transfer; ship it
  // without its comments like the app bundle.
  const scaleScript = resolve(target, "assets", "assistant", "ui-scale.js");
  await writeFile(scaleScript, (await esbuild.transform(await readFile(scaleScript, "utf8"), {loader: "js", minify: true, legalComments: "none"})).code);
  await copyFile(resolve(root, "assets", "aha-logo.svg"), resolve(target, "assets", "aha-logo.svg"));
  await copyFile(resolve(root, "assets", "aha2-logo.png"), resolve(target, "assets", "aha2-logo.png"));
  await copyFile(resolve(root, "assets", "aha2.ico"), resolve(target, "favicon.ico"));
  // Static start page for the shared browser's new tabs. Served at
  // /browser-newtab by internal/httpapi/web.go; no script or data.
  await copyFile(resolve(source, "browser-newtab.html"), resolve(target, "browser-newtab.html"));
  for (const name of ["xterm.js", "xterm.css", "xterm.LICENSE"]) {
    await copyFile(resolve(source, "vendor", name), resolve(target, "vendor", name));
  }
}

async function buildModules() {
  await rm(modulesOutput, {recursive: true, force: true});
  await mkdir(modulesOutput, {recursive: true});
  await writeAssets(modulesOutput);

  for (const name of moduleNames) {
    const input = await readFile(resolve(source, "src", `${name}.ts`), "utf8");
    const transformed = stripTypeScriptTypes(input, {mode: "transform", sourceMap: false});
    const outputName = name === "main" ? "app" : name;
    await writeFile(resolve(modulesOutput, `${outputName}.js`), transformed);
  }
  await copyFile(resolve(source, "index.html"), resolve(modulesOutput, "index.html"));
  const [styles, terminalStyles, viewerStyles, onboardingStyles] = await readStyles();
  await writeFile(resolve(modulesOutput, "workspace-terminal.css"), terminalStyles);
  await writeFile(resolve(modulesOutput, "workspace-viewer.css"), viewerStyles);
  await writeFile(resolve(modulesOutput, "onboarding.css"), onboardingStyles);
  await writeFile(resolve(modulesOutput, "styles.css"), styles);

  // A single build version keeps every shared singleton module on the exact
  // same URL; two URLs would instantiate api.js twice and drop the CSRF token.
  const versionSource = await Promise.all([
    ...moduleNames.map(name => readFile(resolve(modulesOutput, `${name === "main" ? "app" : name}.js`))),
    readFile(resolve(modulesOutput, "styles.css")),
    readFile(resolve(modulesOutput, "workspace-terminal.css")),
    readFile(resolve(modulesOutput, "workspace-viewer.css")),
    readFile(resolve(modulesOutput, "onboarding.css")),
    readFile(resolve(modulesOutput, "vendor", "xterm.js")),
    readFile(resolve(modulesOutput, "vendor", "xterm.css")),
  ]);
  const version = createHash("sha256").update(Buffer.concat(versionSource)).digest("hex").slice(0, 12);

  // Rewrite each module's relative imports to the versioned URLs of the modules
  // that hold shared state. Missing a rewrite here duplicates a singleton at
  // runtime, so the list stays explicit per file.
  const importers = {
    "app.js": ["api", "i18n", "icons", "lazy_page", "pet_approvals", "pet_workbench", "pet_desk", "runtime_picker", "task_agents", "task_composer", "task_attachment_drop", "task_drafts", "task_filters", "task_delete_job", "hardware_panel", "terminal_assets", "desktop_panel", "hardware_terminal", "task_tools", "markdown", "conversation_ui", "assistant", "backends", "ui_helpers", "model_health", "model_add_dialog", "model_selection", "prompt_admin", "proxy_settings", "data_retention", "system_update", "settings_nav", "update_badge", "sync_settings", "codex_accounts", "agy_accounts", "claude_accounts", "hardware_resources", "browser_resources", "knowledge_workspace", "knowledge_vault", "knowledge_vault_settings", "task_vault_skills", "channels", "resources", "mail_task", "task_channel_panel", "task_channel_handoff", "mail_cards", "mail_resources", "command_palette", "onboarding", "mcp_page", "project_list", "workspace_entry", "workspace_viewer", "workspace_terminal"],
    "task_delete_job.js": ["api", "i18n"],
    "project_list.js": ["api", "i18n", "icons"],
    "workspace_entry.js": ["api", "i18n"],
    "workspace_viewer.js": ["markdown", "api", "i18n", "icons", "workspace_terminal"],
    "workspace_terminal.js": ["api", "i18n", "icons", "terminal_assets"],
    "model_add.js": ["backends"],
    "model_add_dialog.js": ["api", "backends", "i18n", "icons", "model_add", "ui_helpers"],
    "model_selection.js": ["ui_helpers"],
    "ui_helpers.js": ["i18n"],
    "onboarding.js": ["api", "i18n", "model_health", "onboarding_spotlight"],
    "pet_first_wake.js": ["api", "i18n", "terminal_assets"],
    "runtime_picker.js": ["i18n", "backends"],
    "task_agents.js": ["i18n", "icons", "runtime_picker", "ui_helpers"],
    "conversation_ui.js": ["i18n", "icons", "mail_cards", "markdown", "task_agents", "ui_helpers"],
    "task_composer.js": ["icons", "i18n"],
    "task_attachment_drop.js": ["i18n"],
    "task_tools.js": ["i18n", "icons", "hardware_panel", "shared_control_state", "task_agents"],
    "hardware_panel.js": ["i18n", "api", "icons", "hardware_terminal", "terminal_assets"],
    "hardware_terminal.js": ["ui_helpers"],
    "hardware_resources.js": ["api", "icons", "i18n"],
    "browser_resources.js": ["api", "icons", "browser_kinds", "browser_login"],
    "browser_login.js": ["api", "browser_task_panel"],
    "browser_task_panel.js": ["api", "i18n", "icons", "browser_kinds", "ui_helpers"],
    "mail_cards.js": ["icons"],
    "mail_resources.js": ["api", "icons", "mail_cards"],
    "mail_task.js": ["api", "i18n", "icons", "mail_cards"],
    "task_channel_panel.js": ["api", "date_time", "i18n", "icons"],
    "task_channel_handoff.js": ["api", "i18n"],
    "resources.js": ["icons", "hardware_resources", "mail_resources", "browser_resources", "app_resources"],
    "app_resources.js": ["api", "i18n", "icons", "app_viewer"],
    "app_viewer.js": ["api", "i18n", "icons"],
    "mcp_page.js": ["api", "i18n", "icons"],
    "task_apps.js": ["api", "i18n", "icons", "app_viewer"],
    "desktop_panel.js": ["task_apps", "api", "i18n", "icons", "browser_task_panel", "shared_control_state"],
    "prompt_admin.js": ["api", "i18n"],
    "proxy_settings.js": ["api", "icons"],
    "data_retention.js": ["i18n"],
    "system_update.js": ["api", "i18n", "markdown", "update_badge"],
    "settings_nav.js": ["icons", "i18n", "update_badge"],
    "update_badge.js": ["api", "i18n"],
    "sync_settings.js": ["api", "icons", "i18n"],
    "account_actions.js": ["api", "i18n", "icons"],
    "codex_accounts.js": ["api", "icons", "i18n", "account_actions"],
    "agy_accounts.js": ["api", "i18n", "icons", "account_actions"],
    "claude_accounts.js": ["api", "date_time", "icons", "i18n", "account_actions"],
    "knowledge_workspace.js": ["api", "icons", "i18n", "markdown", "skill_groups"],
    "knowledge_vault.js": ["api", "icons", "i18n", "markdown", "skill_groups"],
    "knowledge_vault_settings.js": ["api", "i18n"],
    "task_vault_skills.js": ["api"],
    "model_source_picker.js": ["i18n"],
    "channels.js": ["api", "icons", "i18n", "model_source_picker"],
    "pet_desk.js": ["i18n", "icons", "pet_approvals", "pet_lifecycle", "ui_helpers"],
    "pet_lifecycle.js": ["i18n"],
    "assistant.js": ["api", "i18n", "pet_bubble", "pet_character", "pet_navigation", "model_source_picker", "pet_inspection_settings", "pet_first_wake"],
    "pet_inspection_settings.js": ["i18n"],
  };
  for (const [file, dependencies] of Object.entries(importers)) {
    const path = resolve(modulesOutput, file);
    let text = await readFile(path, "utf8");
    for (const dependency of dependencies) {
      text = text.replaceAll(`"./${dependency}.js"`, `"./${dependency}.js?v=${version}"`);
    }
    await writeFile(path, text);
  }

  const indexPath = resolve(modulesOutput, "index.html");
  const indexText = await readFile(indexPath, "utf8");
  const versionedIndex = indexText
    .replace('href="/vendor/xterm.css"', `href="/vendor/xterm.css?v=${version}"`)
    .replace('href="/styles.css"', `href="/styles.css?v=${version}"`)
    .replace('src="/vendor/xterm.js"', `src="/vendor/xterm.js?v=${version}"`)
    .replace('src="/app.js"', `src="/app.js?v=${version}"`);
  await writeFile(indexPath, versionedIndex);
  return version;
}

async function buildProduction() {
  await rm(output, {recursive: true, force: true});
  await mkdir(output, {recursive: true});
  await writeAssets(output);

  // Route pages are imported with `import()`, so production emits one entry
  // chunk plus one content-hashed chunk per lazily entered route. The entry
  // keeps a 12-hex sha256 name; chunks take esbuild's content hash.
  const js = await esbuild.build({
    entryPoints: {app: resolve(source, "src", "main.ts")},
    outdir: output,
    bundle: true,
    write: false,
    splitting: true,
    format: "esm",
    platform: "browser",
    target: "esnext",
    minify: true,
    charset: "utf8",
    legalComments: "none",
    logLevel: "silent",
    entryNames: "[name].[hash]",
    chunkNames: "[name].[hash]",
    metafile: true,
  });
  const jsOutputs = js.outputFiles.filter(file => file.path.endsWith(".js"));
  const entry = jsOutputs.find(file => basename(file.path).startsWith("app."));
  if (!entry) throw new Error("production build produced no entry chunk");
  const jsHash = contentHash(entry.text);

  const [styles, terminalStyles, viewerStyles, onboardingStyles] = await readStyles();
  const cssOptions = {loader: "css", minify: true, charset: "utf8", legalComments: "none"};
  const [css, terminalCSS, viewerCSS, onboardingCSS] = await Promise.all([
    esbuild.transform(styles, cssOptions),
    esbuild.transform(terminalStyles, cssOptions),
    esbuild.transform(viewerStyles, cssOptions),
    esbuild.transform(onboardingStyles, cssOptions),
  ]);
  const cssHash = contentHash(css.code);

  // terminal_assets.ts copies the app script's ?v= query onto the lazily loaded
  // /vendor/xterm.js and /vendor/xterm.css URLs. The query therefore has to
  // cover the vendor bytes too: a vendor-only change must not keep serving the
  // old terminal from the immutable cache. It also covers every route chunk,
  // so one version stays valid for the whole build.
  const vendorNames = (await readdir(resolve(output, "vendor"))).sort();
  const vendorContent = await Promise.all(vendorNames.map(name => readFile(resolve(output, "vendor", name))));
  const buildHash = contentHash(Buffer.concat([
    ...jsOutputs.map(file => Buffer.from(file.text, "utf8")),
    Buffer.from(css.code, "utf8"),
    Buffer.from(terminalCSS.code, "utf8"),
    Buffer.from(viewerCSS.code, "utf8"),
    Buffer.from(onboardingCSS.code, "utf8"),
    ...vendorContent,
  ]));

  // Every static and dynamic import gets the build-wide version so the Go
  // server treats all chunks as immutable and a rebuild never mixes versions.
  const names = new Map(jsOutputs.map(file => [basename(file.path), basename(file.path)]));
  names.set(basename(entry.path), `app.${jsHash}.js`);
  for (const file of jsOutputs) {
    const text = file.text.replace(/(["'])\.\/([^"'?]+\.js)\1/g, (match, quote, name) => {
      const finalName = names.get(name);
      return finalName ? `${quote}./${finalName}?v=${buildHash}${quote}` : match;
    });
    const name = basename(file.path) === basename(entry.path) ? `app.${jsHash}.js` : basename(file.path);
    await writeFile(resolve(output, name), text);
  }
  await writeFile(resolve(output, `styles.${cssHash}.css`), css.code);
  await writeFile(resolve(output, "workspace-terminal.css"), terminalCSS.code);
  await writeFile(resolve(output, "workspace-viewer.css"), viewerCSS.code);
  await writeFile(resolve(output, "onboarding.css"), onboardingCSS.code);

  const template = await readFile(resolve(source, "index.html"), "utf8");
  // The file name stays the app bundle hash (that is the true cache key); the
  // query is the build-wide version consumed by the vendor loader.
  const appURL = `/app.${jsHash}.js?v=${buildHash}`;
  const index = template
    .replace(
      '<link rel="stylesheet" href="/styles.css">',
      `<link rel="stylesheet" href="/styles.${cssHash}.css">\n  <link rel="modulepreload" href="${appURL}">`,
    )
    .replace('<script type="module" src="/app.js"></script>', `<script type="module" src="${appURL}"></script>`);
  if (index === template) throw new Error("index.html template no longer matches the build entry points");
  await writeFile(resolve(output, "index.html"), index);
  return {jsHash, cssHash, buildHash, chunks: jsOutputs.length - 1};
}

function contentHash(content) {
  return createHash("sha256").update(content).digest("hex").slice(0, 12);
}

await buildModules();
const production = await buildProduction();
console.log(`Built ${modulesOutput} and ${output}`);
console.log(`Production assets: app.${production.jsHash}.js styles.${production.cssHash}.css ${production.chunks} route chunks vendor v=${production.buildHash}`);
