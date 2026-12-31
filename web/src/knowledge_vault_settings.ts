// The knowledge page owns the settings snapshot and the lifetime of the dialog.
import {api} from "./api.js";
import {t} from "./i18n.js";
import type {KnowledgeVaultSettings, KnowledgeVaultMigrationResponse, KnowledgeVaultImportResponse} from "./types.js";

export type VaultAction = "init" | "migrate" | "import" | "enable";

export function newVaultSetup() {
  return {
    kind: "local" as "local" | "git", path: "", remote: "", branch: "",
    open: false, busy: "" as VaultAction | "", error: "",
  };
}
type VaultSetup = ReturnType<typeof newVaultSetup>;

export function vaultActions(settings: KnowledgeVaultSettings) {
  const legacy = settings.legacy;
  const hasLegacy = Boolean(legacy?.entries || legacy?.skills || legacy?.skill_packages);
  const needsMigration = settings.readiness?.status === "needs_migration";
  const empty = settings.vault_initialized === false;
  return {
    init: empty && !hasLegacy && !needsMigration,
    migrate: needsMigration && !settings.enabled,
    enable: !settings.enabled && !needsMigration && Boolean(settings.readiness?.can_enable),
    import: empty || Boolean(settings.can_import_over_bootstrap),
  };
}

// Keep actionable diagnostics next to the index status, even if legacy data
// also exists. Older servers may only include counts or a top-level message.
export function vaultIssues(settings: KnowledgeVaultSettings): string[] {
  const readiness = settings.readiness;
  const issues = new Set<string>();
  const unbound = readiness?.unbound_projects?.length || 0;
  const warnings = settings.index_warnings || 0;
  if (unbound) issues.add(t(unbound === 1 ? "kvs.health.unboundOne" : "kvs.health.unbound", {count: unbound}));
  if (warnings) issues.add(t(warnings === 1 ? "kvs.check.indexWarningsOne" : "kvs.check.indexWarnings", {count: warnings}));
  if (settings.index_ready && settings.entry_count === 0) issues.add(t("kvs.health.emptyEntries"));
  const labels: Record<string, string> = {
    vault_initialized: t("kvs.check.vaultInitFail"),
    vault_writable: t("kvs.check.vaultWritableFail"),
    index_schema: settings.index_error ? t("kvs.check.indexSchemaError", {reason: settings.index_error}) : t("kvs.check.indexSchemaFail"),
    index_writable: t("kvs.check.indexWritableFail"),
    index_fresh: t(settings.index_stale ? "kvs.check.indexStale" : "kvs.check.indexMissing"),
    index_entries: t("kvs.health.emptyEntries"),
    migration: t("kvs.status.needsMigration"),
  };
  for (const check of readiness?.checks || []) {
    if (check.status === "ok" || (check.id === "manifest_binding" && unbound) || (check.id === "index_warnings" && warnings)) continue;
    issues.add(labels[check.id] || check.message || check.id);
  }
  for (const id of readiness?.missing || []) issues.add(labels[id] || id);
  if (readiness && readiness.status !== "ready" && !issues.size) {
    issues.add(readiness.message || t("settings.checkDetails"));
  }
  return [...issues];
}

function escape(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;");
}

export function vaultSetupHTML(settings: KnowledgeVaultSettings, draft: VaultSetup, disabled: boolean): string {
  const actions = vaultActions(settings);
  // A zero-length index alone does not authorize replacing an existing directory.
  const showImport = actions.import || settings.entry_count === 0;
  if (!showImport && !actions.enable && !actions.migrate && !actions.init) return "";
  const button = (action: VaultAction) => `<button type="button" id="knowledge-vault-${action}" data-vault-action="${action}" ${disabled || draft.busy ? "disabled" : ""}>${t(`kvs.action.${draft.busy === action ? "busy" : action}`)}</button>`;
  const git = draft.kind === "git";
  const fields = actions.import ? `<fieldset ${disabled || draft.busy ? "disabled" : ""}>
    <legend>${t("kvs.import.legend")}</legend>
    <div class="kv-import-modes">
      <label><input type="radio" name="knowledge-vault-import-kind" value="local" ${git ? "" : "checked"}>${t("kvs.import.local")}</label>
      <label><input type="radio" name="knowledge-vault-import-kind" value="git" ${git ? "checked" : ""}>${t("kvs.import.remote")}</label>
    </div>
    <div data-import-kind="local"${git ? " hidden" : ""}>
      <label>${t("kvs.import.local")}<input id="knowledge-vault-import-path" autocomplete="off" value="${escape(draft.path)}" placeholder="${t("kvs.import.localPlaceholder")}"></label>
    </div>
    <div data-import-kind="git"${git ? "" : " hidden"}>
      <label>${t("kvs.import.remote")}<input id="knowledge-vault-import-remote" autocomplete="off" value="${escape(draft.remote)}" placeholder="${t("kvs.import.remotePlaceholder")}"></label>
      <label>${t("kvs.import.branch")}<input id="knowledge-vault-import-branch" autocomplete="off" value="${escape(draft.branch)}" placeholder="${t("kvs.import.branchPlaceholder")}"></label>
    </div>
    <p class="kv-hint">${t(settings.can_import_over_bootstrap ? "kvs.import.bootstrapHelp" : "kvs.import.help")}</p>
    ${button("import")}
  </fieldset>` : `<p class="kv-hint">${t("kvs.import.occupied")}</p>`;
  return `<section class="kv-settings-section kv-storage">
    ${actions.migrate ? button("migrate") : ""}
    ${actions.init ? button("init") : ""}
    ${actions.enable ? button("enable") : ""}
    ${showImport ? `<details class="knowledge-vault-import"${draft.open ? " open" : ""}>
      <summary>${t("kvs.import.title")}</summary>
      ${fields}
    </details>` : ""}
    ${draft.error ? `<p class="kv-settings-notice error" role="alert">${escape(draft.error)}</p>` : ""}
  </section>`;
}

export function bindVaultSetup(dialog: HTMLDialogElement, draft: VaultSetup, run: (action: VaultAction) => void): void {
  const details = dialog.querySelector<HTMLDetailsElement>(".knowledge-vault-import");
  details?.addEventListener("toggle", () => { if (details.isConnected) draft.open = details.open; });
  for (const name of ["path", "remote", "branch"] as const) {
    const input = dialog.querySelector<HTMLInputElement>(`#knowledge-vault-import-${name}`);
    input?.addEventListener("input", () => { draft[name] = input.value; });
  }
  dialog.querySelectorAll<HTMLInputElement>('input[name="knowledge-vault-import-kind"]').forEach(input => {
    input.addEventListener("change", () => {
      if (!input.checked) return;
      draft.kind = input.value === "git" ? "git" : "local";
      dialog.querySelectorAll<HTMLElement>("[data-import-kind]").forEach(field => {
        field.hidden = field.dataset.importKind !== draft.kind;
      });
    });
  });
  dialog.querySelectorAll<HTMLButtonElement>("[data-vault-action]").forEach(button => {
    button.addEventListener("click", () => {
      draft.open = Boolean(details?.open);
      run(button.dataset.vaultAction as VaultAction);
    });
  });
}

export async function performVaultSetup(settings: KnowledgeVaultSettings, draft: VaultSetup, action: VaultAction, render: () => void): Promise<string | undefined> {
  if (draft.busy || !vaultActions(settings)[action]) return;
  const path = draft.path.trim(), remote = draft.remote.trim(), branch = draft.branch.trim();
  const kind = draft.kind;
  if (action === "import" && !(kind === "git" ? remote : path)) {
    draft.error = t(kind === "git" ? "kvs.msg.importMissingRemote" : "kvs.msg.importMissingPath");
    render();
    return;
  }
  const confirmation = action === "migrate" ? t("kvs.msg.migrateConfirm", {
    entries: settings.legacy?.entries || 0,
    skills: Math.max(settings.legacy?.skills || 0, settings.legacy?.skill_packages || 0),
  }) : action === "init" ? t("kvs.msg.initConfirm")
    : action === "import" ? t(settings.can_import_over_bootstrap ? "kvs.msg.replaceConfirm" : "kvs.msg.importConfirm") : "";
  if (confirmation && !window.confirm(confirmation)) return;
  draft.busy = action;
  draft.error = "";
  render();
  try {
    if (action === "init") {
      const result = await api.initializeKnowledgeVaultSamples();
      return t("kvs.msg.initDone", {count: result.samples});
    }
    if (action === "enable") {
      await api.updateKnowledgeVaultSettings(true);
      return t("kvs.msg.enabled");
    }
    if (action === "migrate") {
      const {migration} = await api.request<KnowledgeVaultMigrationResponse>("/api/v1/settings/knowledge-vault/migrate", {method: "POST"});
      const done = t("kvs.msg.migrateDone", {entries: migration.verified_entries, skills: migration.verified_skills, backup: migration.backup_path});
      return migration.warnings?.length ? `${done} · ${t("kvs.msg.migrateWarnings", {count: migration.warnings.length})}` : done;
    }
    const payload = kind === "local" ? {kind, path} : {kind, remote, branch};
    const {import: report} = await api.request<KnowledgeVaultImportResponse>("/api/v1/settings/knowledge-vault/import", {method: "POST", body: JSON.stringify(payload)});
    const done = t("kvs.msg.importDone", {entries: report.indexed_entries, projects: report.project_count});
    return report.unbound_projects?.length ? `${done} · ${t("kvs.msg.importUnbound", {count: report.unbound_projects.length})}` : done;
  } catch (error) {
    draft.error = t("kvs.msg.failed", {error: error instanceof Error ? error.message : String(error)});
  } finally {
    draft.busy = "";
  }
}
