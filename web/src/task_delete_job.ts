// The batch Task delete runs on the server. This panel lives on document.body,
// outside the page the app re-renders, so it stays through view switches and is
// rebuilt from the server after a reload.
import {api} from "./api.js";
import {t} from "./i18n.js";
import type {TaskDeleteFailure, TaskDeleteJob} from "./task_filters.js";

const RUNNING_POLL_MS = 1000;
const RETRY_POLL_MS = 3000;

export interface TaskDeleteJobPanel {
  /** Follow the server: call after sign-in, on reconnect and on job events. */
  refresh(): Promise<void>;
  /** Show the job a start request just returned. */
  adopt(job: TaskDeleteJob): void;
  /** Redraw, for example after a language change. */
  render(): void;
  /** Forget everything on sign-out. */
  stop(): void;
  running(): boolean;
}

export function taskDeleteJobHeadline(job: TaskDeleteJob): string {
  if (job.status === "running") return t("taskDelete.running");
  if (job.error === "interrupted") return t("taskDelete.interrupted");
  if (job.status === "failed") return t("taskDelete.failed");
  return t(job.failed ? "taskDelete.partial" : "taskDelete.completed");
}

export function taskDeleteJobSummary(job: TaskDeleteJob): string {
  const values = {
    deleted: job.deleted,
    total: job.total,
    failed: job.failed,
    rest: Math.max(0, job.total - job.deleted - job.failed),
  };
  const lines: string[] = [];
  if (job.status === "running") {
    lines.push(t("taskDelete.progress", values));
    if (job.failed) lines.push(t("taskDelete.failedCount", values));
    if (job.current_code) lines.push(t("taskDelete.current", {code: job.current_code}));
  } else {
    lines.push(t("taskDelete.deleted", values));
    if (job.failed) lines.push(t("taskDelete.failedCount", values));
    if (job.error) lines.push(t("taskDelete.unprocessed", values));
  }
  if (job.cleanup_failed) lines.push(t("taskDelete.cleanupFailed", {count: job.cleanup_failed}));
  return lines.join(" · ");
}

export function taskDeleteFailureText(failure: TaskDeleteFailure): string {
  const reason = failure.reason === "changed" ? t("taskDelete.reason.changed")
    : failure.reason === "busy" ? t("taskDelete.reason.busy")
      : t("taskDelete.reason.error", {message: failure.message});
  return `${failure.code || failure.task_id}: ${reason}`;
}

export function createTaskDeleteJobPanel(host: {
  // previous is undefined for the first state seen since sign-in.
  changed(job: TaskDeleteJob | null, previous: TaskDeleteJob | null | undefined): void;
  errorText(error: unknown): string;
}): TaskDeleteJobPanel {
  let job: TaskDeleteJob | null = null;
  let panel: HTMLElement | null = null;
  let timer = 0;
  // A response that started before the last local change is out of date.
  let generation = 0;
  let loading = false;
  let again = false;
  let stale = false;
  let collapsed = false;
  let dismissing = false;
  let dismissError = "";
  let known = false;

  function set(next: TaskDeleteJob | null): void {
    const previous = known ? job : undefined;
    known = true;
    if (next?.id !== previous?.id) {
      collapsed = false;
      dismissError = "";
    }
    job = next;
    render();
    if (JSON.stringify(previous) !== JSON.stringify(next)) host.changed(next, previous);
  }

  function schedule(delay: number): void {
    window.clearTimeout(timer);
    timer = window.setTimeout(() => void refresh(), delay);
  }

  async function refresh(): Promise<void> {
    if (loading) {
      again = true;
      return;
    }
    loading = true;
    window.clearTimeout(timer);
    const started = generation;
    try {
      const result = await api.taskDeleteJob();
      if (started !== generation) return;
      stale = false;
      set(result.job || null);
      if (job?.status === "running") schedule(RUNNING_POLL_MS);
    } catch (error) {
      if (started !== generation || (error as {status?: number}).status === 401) return;
      stale = true;
      render();
      // Without a known job the next event or return to the page asks again.
      if (job?.status === "running") schedule(RETRY_POLL_MS);
    } finally {
      loading = false;
      if (again) {
        again = false;
        void refresh();
      }
    }
  }

  async function dismiss(): Promise<void> {
    if (!job || job.status === "running" || dismissing) return;
    const id = job.id;
    const started = generation;
    dismissing = true;
    dismissError = "";
    render();
    try {
      await api.dismissTaskDeleteJob(id);
      if (started !== generation) return;
      generation++;
      if (job?.id === id) set(null);
    } catch (error) {
      if (started === generation) dismissError = host.errorText(error);
    } finally {
      dismissing = false;
      render();
      void refresh();
    }
  }

  function create(): HTMLElement {
    const element = document.createElement("aside");
    element.id = "task-delete-job";
    element.innerHTML = `<header><strong role="status"></strong>
      <button type="button" data-task-delete-collapse></button>
      <button type="button" data-task-delete-dismiss></button></header>
      <div data-task-delete-body>
        <progress></progress>
        <p data-task-delete-summary></p>
        <p data-task-delete-note hidden></p>
        <details><summary></summary><ul></ul></details>
      </div>`;
    element.querySelector("[data-task-delete-collapse]")?.addEventListener("click", () => {
      collapsed = !collapsed;
      render();
    });
    element.querySelector("[data-task-delete-dismiss]")?.addEventListener("click", () => void dismiss());
    document.body.append(element);
    return element;
  }

  // Parts are updated in place: polling must not reset focus or an open list.
  function render(): void {
    if (!job) {
      panel?.remove();
      panel = null;
      return;
    }
    panel ||= create();
    const part = <T extends HTMLElement>(selector: string): T => panel!.querySelector<T>(selector)!;
    const text = (element: HTMLElement, value: string): void => {
      if (element.textContent !== value) element.textContent = value;
    };
    const running = job.status === "running";
    const state = running ? "running" : job.status === "failed" ? "failed" : job.failed ? "partial" : "done";
    panel.className = `task-delete-job ${state}${collapsed ? " collapsed" : ""}`;
    panel.setAttribute("aria-label", t("taskDelete.label"));
    const headline = taskDeleteJobHeadline(job);
    text(part("strong"), collapsed && running ? `${headline} ${job.deleted}/${job.total}` : headline);
    const toggle = part<HTMLButtonElement>("[data-task-delete-collapse]");
    text(toggle, collapsed ? "+" : "−");
    toggle.setAttribute("aria-label", t(collapsed ? "taskDelete.expand" : "taskDelete.collapse"));
    toggle.setAttribute("aria-expanded", String(!collapsed));
    const close = part<HTMLButtonElement>("[data-task-delete-dismiss]");
    close.hidden = running;
    close.disabled = dismissing;
    text(close, "×");
    close.setAttribute("aria-label", t("taskDelete.dismiss"));
    close.title = t("taskDelete.dismiss");
    part("[data-task-delete-body]").hidden = collapsed;
    const progress = part<HTMLProgressElement>("progress");
    progress.max = Math.max(1, job.total);
    progress.value = job.deleted + job.failed;
    progress.setAttribute("aria-label", t("taskDelete.progress", {deleted: job.deleted, total: job.total}));
    text(part("[data-task-delete-summary]"), taskDeleteJobSummary(job));
    const note = part("[data-task-delete-note]");
    const message = dismissError || (stale && running ? t("taskDelete.stale") : "");
    note.hidden = !message;
    text(note, message);
    const details = part<HTMLDetailsElement>("details");
    details.hidden = !job.failures.length;
    text(part("summary"), t("taskDelete.reasons", {count: job.failed}));
    const list = part("ul");
    const lines = job.failures.map(taskDeleteFailureText);
    if (job.failed > job.failures.length && job.failures.length) lines.push(t("taskDelete.moreReasons", {count: job.failed - job.failures.length}));
    const signature = JSON.stringify(lines);
    if (list.dataset.signature !== signature) {
      list.dataset.signature = signature;
      list.replaceChildren(...lines.map(line => Object.assign(document.createElement("li"), {textContent: line})));
    }
  }

  return {
    refresh,
    adopt(next) {
      generation++;
      stale = false;
      set(next);
      if (next.status === "running") schedule(RUNNING_POLL_MS);
    },
    render,
    stop() {
      generation++;
      again = false;
      window.clearTimeout(timer);
      job = null;
      known = false;
      stale = false;
      render();
    },
    running: () => job?.status === "running",
  };
}
