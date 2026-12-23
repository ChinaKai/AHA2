import {api, workspaceViewerEndpoints} from "./api.js";
import {t} from "./i18n.js";

async function workspaceAvailability(task: string, workspace: string, signal: AbortSignal): Promise<string> {
  const endpoint = workspaceViewerEndpoints(task, workspace);
  try {
    const result = await api.request<{available: boolean}>(`${endpoint.view}/state?availability=1`, {signal});
    if (result?.available) return "";
  } catch (error) {
    if (!signal.aborted && (error as {code?: string})?.code === "workspace_viewer_transport_unsupported") {
      // Windows SSH can provide a PTY even when the POSIX viewer cannot run.
      const terminal = await api.request<{cwd?: string}>(endpoint.terminal, {signal}).catch(() => null);
      return terminal?.cwd ? "" : t("workspaceViewer.transport");
    }
  }
  return t(task ? "workspaceViewer.unavailable" : "workspaceViewer.workspaceUnavailable");
}

// The task toolbar, project chooser and pet records share these links.
// Rendering them must not contact any of the listed workspaces.
export function bindWorkspaceLinks(root: ParentNode, announce: (message: string) => void): void {
  for (const link of root.querySelectorAll<HTMLAnchorElement>("[data-workspace-entry]")) {
    const {workspaceEntry: task = "", workspaceId: workspace = "", workspaceProject: project} = link.dataset;
    // Locally disabled entries carry neither ID. Keep their existing reason.
    if ((!task && !workspace) || link.onclick) continue;
    const label = link.getAttribute("aria-label") || t("workspaceViewer.open");
    link.href = `/workspace-viewer?${new URLSearchParams(task ? {task} : {workspace})}`;
    const href = link.href;
    const reason = link.querySelector<HTMLElement>("[data-workspace-entry-reason]");
    function showError(message: string): void {
      link.title = message;
      link.setAttribute("aria-label", `${label} — ${message}`);
      if (reason) {
        reason.textContent = message;
        reason.hidden = false;
      }
      announce(message);
    }
    link.title = label;
    link.removeAttribute("aria-disabled");
    link.onclick = async event => {
      event.preventDefault();
      if (!link.hasAttribute("href") || link.hasAttribute("aria-busy")) return;

      // Reserve the tab during the gesture. Waiting for SSH first can lose
      // browser activation. Detach the opener before loading any content.
      const tab = window.open("about:blank", "_blank");
      if (!tab) {
        showError(t("workspaceViewer.popupBlocked"));
        return;
      }
      tab.opener = null;
      tab.document.title = label;
      tab.document.body.textContent = t("common.loading");
      link.title = label;
      link.setAttribute("aria-label", label);
      if (reason) reason.hidden = true;
      link.setAttribute("aria-busy", "true");
      const dialog = link.closest("dialog");
      const controller = new AbortController();
      const cancel = () => controller.abort();
      const close = () => { cancel(); tab.close(); };
      // Do not access the tab's event listeners after it may have navigated away.
      const listeners = new AbortController();
      tab.addEventListener("pagehide", cancel, {signal: listeners.signal});
      window.addEventListener("pagehide", close, {signal: listeners.signal});
      dialog?.addEventListener("close", close, {signal: listeners.signal});
      let error: string;
      try {
        const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(30_000)]);
        error = await workspaceAvailability(task, workspace, signal);
      } finally {
        link.removeAttribute("aria-busy");
        listeners.abort();
      }
      if (controller.signal.aborted || tab.closed) return;
      if (!link.isConnected || link.href !== href || (dialog && !dialog.open)) {
        tab.close();
        return;
      }
      if (error) {
        tab.close();
        link.removeAttribute("href");
        link.setAttribute("aria-disabled", "true");
        showError(error);
        return;
      }
      tab.location.replace(href);
      if (project) {
        try { localStorage.setItem(`aha2.projectWorkspace.${project}`, workspace); } catch {}
        dialog?.close();
      }
    };
  }
}
