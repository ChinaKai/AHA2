// Global command palette: index/filter/keyboard logic, recent-Task storage and
// the interaction controller (mount, listeners, IME/debounce, selection and
// focus lifecycle). Application data and routing stay in main.ts so this module
// remains dependency-free and directly testable in Node.

export type CommandKind = "task" | "project" | "workspace" | "page" | "action";
export type CommandSectionID = CommandKind | "recent";

export interface CommandItem {
  /** Unique across all sections, e.g. "task:abc" or "page:models". */
  id: string;
  kind: CommandKind;
  /** Primary line, usually the Task title or the page name. */
  label: string;
  /** Secondary line with code/project/status. Also searchable. */
  detail: string;
  /** Extra searchable terms (code without prefix, status label, English name). */
  keywords: string[];
  /** Task ID, Project ID, view name or action ID, interpreted by main.ts. */
  target: string;
  /** Optional command handler co-located with the command descriptor. */
  run?: () => unknown;
  /** Optional post-navigation focus hook; returning true keeps that focus. */
  focusAfter?: () => boolean | void;
}

export function createCommandItem(
  kind: CommandKind,
  id: string,
  label: string,
  detail: string,
  keywords: string[],
  target = id,
  run?: () => unknown,
  focusAfter?: () => boolean | void,
): CommandItem {
  return {id: `${kind}:${id}`, kind, label, detail, keywords, target, run, focusAfter};
}

export interface CommandSection {
  id: CommandSectionID;
  label: string;
  items: CommandItem[];
}

export const COMMAND_GROUP_LABELS: Record<CommandSectionID, string> = {
  tasks: "任务",
  projects: "项目",
  workspaces: "Workspace",
  pages: "页面",
  actions: "动作",
  recent: "最近打开",
};

// Search results show the most specific matches first; empty input shows the
// stable entry points instead.
const SEARCH_SECTION_ORDER: CommandSectionID[] = ["tasks", "projects", "workspaces", "pages", "actions"];

export interface CommandSectionsInput {
  query: string;
  items: CommandItem[];
  recent?: CommandItem[];
  taskLimit?: number;
  otherLimit?: number;
  /** Localized group headings; falls back to the Chinese defaults. */
  labels?: Partial<Record<CommandSectionID, string>>;
}

export function buildCommandSections({
  query,
  items,
  recent = [],
  taskLimit = 8,
  otherLimit = 5,
  labels,
}: CommandSectionsInput): CommandSection[] {
  const needle = query.trim().toLowerCase();
  if (!needle) {
    return [
      makeSection("recent", recent.slice(0, 5), labels),
      makeSection("pages", items.filter(item => item.kind === "page"), labels),
      makeSection("actions", items.filter(item => item.kind === "action"), labels),
    ].filter(section => section.items.length > 0);
  }
  const maxTasks = Math.max(1, taskLimit);
  const maxOthers = Math.max(1, otherLimit);
  const ranked = items
    .map(item => ({item, score: commandMatchScore(item, needle)}))
    .filter(entry => entry.score > 0)
    .sort((a, b) => b.score - a.score)
    .map(entry => entry.item);
  return SEARCH_SECTION_ORDER.map(id => {
    const kind = id.slice(0, -1) as CommandKind;
    return makeSection(id, ranked.filter(item => item.kind === kind).slice(0, kind === "task" ? maxTasks : maxOthers), labels);
  }).filter(section => section.items.length > 0);
}

function makeSection(id: CommandSectionID, items: CommandItem[], labels?: Partial<Record<CommandSectionID, string>>): CommandSection {
  return {id, label: labels?.[id] || COMMAND_GROUP_LABELS[id], items};
}

// Exact matches beat prefixes, prefixes beat substrings. An empty query only
// needs the score to be non-zero, so callers never treat it as "no match".
export function commandMatchScore(item: CommandItem, query: string): number {
  const needle = query.trim().toLowerCase();
  if (!needle) return 1;
  let best = 0;
  for (const field of [item.label, item.detail, ...(item.keywords || [])]) {
    const value = String(field || "").toLowerCase();
    if (!value) continue;
    if (value === needle) return 100;
    if (value.startsWith(needle)) best = 80;
    else if (best < 40 && value.includes(needle)) best = 40;
  }
  return best;
}

export function flattenCommandSections(sections: CommandSection[]): CommandItem[] {
  return sections.flatMap(section => section.items);
}

export function activeCommandItem(sections: CommandSection[], activeIndex: number): CommandItem | null {
  const items = flattenCommandSections(sections);
  if (!items.length) return null;
  const index = ((activeIndex % items.length) + items.length) % items.length;
  return items[index];
}

export interface CommandKeyEvent {
  key: string;
  /** Physical key ("KeyP"); unlike `key` it does not change with Option on macOS. */
  code?: string;
  isComposing?: boolean;
  keyCode?: number;
  ctrlKey?: boolean;
  metaKey?: boolean;
  altKey?: boolean;
  shiftKey?: boolean;
}

export interface CommandKeyContext {
  count: number;
  activeIndex: number;
  composing?: boolean;
  /**
   * WebKit commits a composition by firing compositionend before the Enter
   * keydown, so that keydown has isComposing=false and keyCode=13. Treat an
   * Enter within the post-composition guard window as part of the commit.
   */
  justComposed?: boolean;
}

export interface CommandKeyResult {
  handled: boolean;
  action?: "up" | "down" | "select" | "close" | "none";
  activeIndex?: number;
}

export function isPaletteShortcut(event: CommandKeyEvent): boolean {
  if (event.altKey || event.shiftKey) return false;
  if (!event.ctrlKey && !event.metaKey) return false;
  return String(event.key || "").toLowerCase() === "k";
}

const isApplePlatform = (platform: string): boolean => /Mac|iPhone|iPad/.test(platform);

export function paletteShortcutLabel(platform = globalThis.navigator?.platform || ""): string {
  return isApplePlatform(platform) ? "⌘K" : "Ctrl K";
}

// The pet workbench shortcut. Alt+P is unassigned in Chrome and Edge on
// Windows (their Alt+letter keys are D, E and F; Alt+Shift uses A, B, I, N
// and T) and in this app. Matching the physical key keeps it working on
// macOS, where Option+P types "π" instead of reporting key "p".
export const PET_WORKBENCH_SHORTCUT = {code: "KeyP", label: "Alt+P", macLabel: "⌥P"} as const;

export function isPetWorkbenchShortcut(event: CommandKeyEvent): boolean {
  if (event.isComposing || event.keyCode === 229) return false;
  if (!event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return false;
  return event.code === PET_WORKBENCH_SHORTCUT.code;
}

export function petWorkbenchShortcutLabel(platform = globalThis.navigator?.platform || ""): string {
  return isApplePlatform(platform) ? PET_WORKBENCH_SHORTCUT.macLabel : PET_WORKBENCH_SHORTCUT.label;
}

// Chinese IME composition keydowns report keyCode 229 in Chrome and set
// isComposing in every modern browser. Neither Enter nor the arrow keys may act
// until the composition has been committed.
export function paletteKeyAction(event: CommandKeyEvent, context: CommandKeyContext): CommandKeyResult {
  if (context.composing || event.isComposing || event.keyCode === 229) return {handled: false};
  if (context.justComposed && event.key === "Enter") return {handled: false};
  const count = Math.max(0, context.count);
  if (event.key === "Escape") return {handled: true, action: "close"};
  const current = count ? ((context.activeIndex % count) + count) % count : 0;
  if (event.key === "ArrowDown" || event.key === "ArrowUp") {
    if (!count) return {handled: true, action: "none"};
    const delta = event.key === "ArrowDown" ? 1 : -1;
    return {handled: true, action: delta > 0 ? "down" : "up", activeIndex: (current + delta + count) % count};
  }
  if (event.key === "Enter") {
    return count ? {handled: true, action: "select", activeIndex: current} : {handled: true, action: "none"};
  }
  return {handled: false};
}

export interface DebouncerTimers {
  setTimeout(callback: () => void, delayMs: number): unknown;
  clearTimeout(handle: unknown): void;
}

export interface Debouncer {
  schedule(value: string): void;
  /** Runs a scheduled filter now; Enter must see the text already typed. */
  flush(): boolean;
  cancel(): void;
  pending(): boolean;
}

export const COMMAND_PALETTE_DEBOUNCE_MS = 100;
// Safari/WebKit fires compositionend before the Enter keydown that commits the
// text. Ignore an Enter this close to compositionend; a later Enter works.
export const COMMAND_PALETTE_COMPOSITION_GUARD_MS = 50;

export function createDebouncer(delayMs: number, run: (value: string) => void, timers?: DebouncerTimers): Debouncer {
  const clock: DebouncerTimers = timers || globalThis;
  let handle: unknown = null;
  let pendingValue: string | null = null;
  const take = (): string | null => {
    const next = pendingValue;
    pendingValue = null;
    handle = null;
    return next;
  };
  const cancel = (): void => {
    if (handle !== null) clock.clearTimeout(handle);
    take();
  };
  const fire = (): void => {
    const next = take();
    if (next !== null) run(next);
  };
  return {
    schedule(value) {
      cancel();
      pendingValue = value;
      handle = clock.setTimeout(fire, delayMs);
    },
    flush() {
      if (handle === null) return false;
      clock.clearTimeout(handle);
      fire();
      return true;
    },
    cancel,
    pending: () => handle !== null,
  };
}

export interface PaletteSelectionHooks {
  /** When true, focus returns to whatever opened the palette. */
  closePalette(restorePreviousFocus: boolean): void;
  focusTrigger(): void;
  navigate(): void | Promise<void>;
}

// Selecting an item navigates away. The old editor (often a Task composer)
// must lose focus before navigation starts, and must not get it back: main.ts
// defers renders while a #message-form textarea is focused, which would leave
// the previous Task on screen while the new one is already selected in state.
export async function runPaletteSelection(hooks: PaletteSelectionHooks): Promise<void> {
  hooks.closePalette(false);
  hooks.focusTrigger();
  await hooks.navigate();
}

export interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

export const RECENT_TASKS_STORAGE_KEY = "aha2.command-palette.recent-tasks";
export const RECENT_TASKS_LIMIT = 5;

export function readRecentTaskIDs(storage: StorageLike | null | undefined, limit = RECENT_TASKS_LIMIT): string[] {
  if (!storage) return [];
  try {
    const parsed = JSON.parse(storage.getItem(RECENT_TASKS_STORAGE_KEY) || "[]");
    if (!Array.isArray(parsed)) return [];
    const ids: string[] = [];
    for (const value of parsed) {
      if (typeof value !== "string" || !value || ids.includes(value)) continue;
      ids.push(value);
      if (ids.length >= limit) break;
    }
    return ids;
  } catch {
    return [];
  }
}

export function rememberRecentTaskID(storage: StorageLike | null | undefined, taskID: string, limit = RECENT_TASKS_LIMIT): string[] {
  if (!storage) return [];
  const previous = readRecentTaskIDs(storage, Number.MAX_SAFE_INTEGER).filter(id => id !== taskID);
  const ids = taskID ? [taskID, ...previous].slice(0, limit) : previous.slice(0, limit);
  try {
    storage.setItem(RECENT_TASKS_STORAGE_KEY, JSON.stringify(ids));
  } catch {
    // A full or disabled localStorage must not break opening a Task.
  }
  return ids;
}

// Resolve stored recent IDs against live Task items so deleted or invisible
// Tasks never reappear from localStorage.
export function resolveRecentCommandItems(
  items: CommandItem[],
  storage: StorageLike | null | undefined,
  limit = RECENT_TASKS_LIMIT,
): CommandItem[] {
  const tasks = new Map<string, CommandItem>();
  for (const item of items) if (item.kind === "task") tasks.set(item.target, item);
  return readRecentTaskIDs(storage, limit)
    .map(taskID => tasks.get(taskID))
    .filter((item): item is CommandItem => Boolean(item));
}

export function safeLocalStorage(): StorageLike | null {
  try {
    return globalThis.localStorage;
  } catch {
    return null;
  }
}

export interface CommandPaletteControllerOptions {
  canOpen(): boolean;
  items(): CommandItem[];
  select(item: CommandItem): void | Promise<void>;
  t?: (key: string, params?: Record<string, string | number>) => string;
  icon?: (name: "search" | "close") => string;
  storage?: () => StorageLike | null | undefined;
  afterFocus?: (item: CommandItem) => boolean;
  onError?: (error: unknown) => void;
  escape?: (value: unknown) => string;
  doc?: Document;
  now?: () => number;
  timers?: DebouncerTimers;
}

export interface CommandPaletteController {
  open(): void;
  close(restoreFocus?: boolean): void;
  isOpen(): boolean;
  rebuildIfOpen(): void;
  rememberTask(taskID: string): void;
  attach(target?: EventTarget): () => void;
  destroy(): void;
}

export function createCommandPaletteController({
  canOpen,
  items,
  select,
  t,
  icon,
  storage = safeLocalStorage,
  afterFocus,
  onError,
  escape = String,
  doc = document,
  now = () => performance.now(),
  timers,
}: CommandPaletteControllerOptions): CommandPaletteController {
  const tr = t || ((key: string, params?: Record<string, string | number>) => params ? `${params.count}` : key);

  let root: HTMLDialogElement | null = null;
  let input: HTMLInputElement | null = null;
  let listbox: HTMLElement | null = null;
  let count: HTMLElement | null = null;
  let allItems: CommandItem[] = [];
  let recentItems: CommandItem[] = [];
  let visible: CommandItem[] = [];
  let activeIndex = 0;
  let composing = false;
  let compositionEndedAt = 0;
  let openedFrom: HTMLElement | null = null;
  let execID = 0;
  let focusID = 0;
  let deferredError: [unknown] | null = null;
  let detach: (() => void) | null = null;

  const focusTrigger = (): void => {
    const triggers = [...doc.querySelectorAll<HTMLElement>("[data-command-palette-open]")];
    (triggers.find(trigger => trigger.getClientRects?.().length) || triggers[0])?.focus();
  };

  const rememberTask = (taskID: string): void => {
    rememberRecentTaskID(storage(), taskID);
  };

  const updateActive = (): void => {
    const optionsList = listbox?.querySelectorAll<HTMLElement>("[data-command-index]") || [];
    const activeOption = optionsList[activeIndex] || null;
    optionsList.forEach(option => {
      const active = option === activeOption;
      option.setAttribute("aria-selected", String(active));
      option.classList.toggle("active", active);
    });
    if (activeOption) {
      input?.setAttribute("aria-activedescendant", activeOption.id);
      activeOption.scrollIntoView?.({block: "nearest"});
    } else {
      input?.removeAttribute("aria-activedescendant");
    }
  };

  const applyQuery = (query: string): void => {
    const sections = buildCommandSections({
      query,
      items: allItems,
      recent: recentItems,
      labels: t ? {
        tasks: tr("nav.tasks"),
        projects: tr("nav.projects"),
        pages: tr("palette.group.pages"),
        actions: tr("palette.group.actions"),
        recent: tr("palette.group.recent"),
      } : undefined,
    });
    visible = flattenCommandSections(sections);
    activeIndex = 0;
    if (listbox && count) {
      let index = 0;
      const groups = sections.map(section => {
        const groupID = `command-palette-group-${section.id}`;
        const rows = section.items.map(item => {
          const optionIndex = index++;
          return `<div role="option" id="command-palette-option-${optionIndex}" data-command-index="${optionIndex}" class="command-palette-option" aria-selected="false"><span class="command-palette-option-label">${escape(item.label)}</span><small class="command-palette-option-detail">${escape(item.detail)}</small></div>`;
        }).join("");
        return `<section class="command-palette-group" role="group" aria-labelledby="${groupID}"><h3 id="${groupID}">${escape(section.label)}</h3>${rows}</section>`;
      }).join("");
      const noResults = tr("palette.noResults");
      listbox.innerHTML = groups || `<div class="command-palette-empty">${noResults}</div>`;
      count.textContent = visible.length ? tr("palette.resultCount", {count: visible.length}) : noResults;
    }
    updateActive();
  };

  const debouncer = createDebouncer(COMMAND_PALETTE_DEBOUNCE_MS, applyQuery, timers);

  const resetTransient = (): void => {
    debouncer.cancel();
    composing = false;
    compositionEndedAt = 0;
  };

  const refreshIndex = (query: string): void => {
    allItems = items();
    recentItems = resolveRecentCommandItems(allItems, storage());
    applyQuery(query);
  };

  const close = (restoreFocus = true): void => {
    resetTransient();
    if (root?.open) root.close();
    const previous = openedFrom;
    openedFrom = null;
    if (!restoreFocus) return;
    const pending = deferredError;
    deferredError = null;
    if (pending) onError?.(pending[0]);
    if (previous?.isConnected) previous.focus();
    else focusTrigger();
  };

  const execute = async (item: CommandItem | undefined): Promise<void> => {
    if (!item || !root?.open) return;
    const id = ++execID;
    const fid = ++focusID;
    deferredError = null;
    try {
      // Clear focus from any previous editor (such as a Task composer) before
      // navigation starts so main.ts does not defer rendering the new view.
      close(false);
      focusTrigger();
      if (item.kind === "task") rememberTask(item.target);
      await (item.run ? item.run() : select(item));
    } catch (error) {
      if (id === execID) {
        if (root?.open) deferredError = [error];
        else onError?.(error);
      }
    } finally {
      if (fid === focusID && !root?.open && !item.focusAfter?.() && !afterFocus?.(item)) focusTrigger();
    }
  };

  const ensureMounted = (): HTMLDialogElement | null => {
    if (!doc.body) return null;
    if (root) {
      if (!root.isConnected) doc.body.appendChild(root);
      return root;
    }
    const dialog = doc.createElement("dialog");
    const aria = tr("palette.ariaLabel");
    const placeholder = tr("palette.placeholder");
    const closeLabel = tr("palette.close");
    dialog.id = dialog.className = "command-palette";
    dialog.setAttribute("aria-label", aria);
    dialog.innerHTML = `<div class="command-palette-box"><div class="command-palette-field">${icon?.("search") || ""}<input id="command-palette-input" type="text" role="combobox" aria-expanded="true" aria-controls="command-palette-listbox" aria-autocomplete="list" aria-label="${placeholder}" placeholder="${placeholder}" autocomplete="off" spellcheck="false"><kbd class="command-palette-key">${paletteShortcutLabel()}</kbd><button type="button" class="icon-button" data-command-palette-close aria-label="${closeLabel}" title="${closeLabel}">${icon?.("close") || ""}</button></div><p id="command-palette-count" class="command-palette-count" role="status" aria-live="polite"></p><div id="command-palette-listbox" class="command-palette-results" role="listbox" aria-label="${aria}"></div><footer class="command-palette-help"><span>${tr("palette.selectHint")}</span><span>${tr("palette.openHint")}</span><span>${tr("palette.closeHint")}</span></footer></div>`;
    doc.body.appendChild(dialog);
    root = dialog;
    input = dialog.querySelector<HTMLInputElement>("#command-palette-input");
    listbox = dialog.querySelector<HTMLElement>("#command-palette-listbox");
    count = dialog.querySelector<HTMLElement>("#command-palette-count");
    if (input) {
      const field = input;
      field.addEventListener("input", () => { if (!composing) debouncer.schedule(field.value); });
      field.addEventListener("compositionstart", () => { composing = true; compositionEndedAt = 0; });
      field.addEventListener("compositionend", () => {
        composing = false;
        compositionEndedAt = now();
        debouncer.schedule(field.value);
      });
      field.addEventListener("keydown", event => {
        const justComposed = compositionEndedAt > 0 && now() - compositionEndedAt <= COMMAND_PALETTE_COMPOSITION_GUARD_MS;
        const result = paletteKeyAction(event, {count: visible.length, activeIndex, composing, justComposed});
        if (!result.handled) return;
        event.preventDefault();
        if (result.action === "close") close();
        else if (result.action === "up" || result.action === "down") {
          activeIndex = result.activeIndex ?? 0;
          updateActive();
        } else if (result.action === "select") {
          debouncer.flush();
          void execute(visible[activeIndex]);
        }
      });
    }
    dialog.addEventListener("click", event => {
      const target = event.target as Element | null;
      if (target === dialog || target?.closest?.("[data-command-palette-close]")) {
        close();
        return;
      }
      const rawIndex = target?.closest?.<HTMLElement>("[data-command-index]")?.dataset.commandIndex;
      if (rawIndex) void execute(visible[+rawIndex]);
    });
    dialog.addEventListener("cancel", event => {
      event.preventDefault();
      if (!composing) close();
    });
    return dialog;
  };

  const open = (): void => {
    if (!canOpen()) return;
    const dialog = ensureMounted();
    if (!dialog || !input) return;
    focusID++;
    const wasOpen = dialog.open;
    if (!wasOpen) {
      const active = doc.activeElement as HTMLElement | null;
      openedFrom = active?.focus ? active : null;
    }
    resetTransient();
    input.value = "";
    refreshIndex("");
    // The palette is a global search, not a popover of its trigger: it always
    // opens centered.
    if (!wasOpen) dialog.showModal();
    input.focus();
  };

  const rebuildIfOpen = (): void => {
    if (!root?.open) return;
    debouncer.cancel();
    refreshIndex(input?.value || "");
  };

  const attach = (target: EventTarget = doc): (() => void) => {
    if (detach) return detach;
    const onKey = (event: Event) => {
      const keyEvent = event as KeyboardEvent;
      if (keyEvent.defaultPrevented || !isPaletteShortcut(keyEvent)) return;
      keyEvent.preventDefault();
      if (root?.open) close();
      else open();
    };
    const onClick = (event: Event) => {
      if ((event.target as Element | null)?.closest?.("[data-command-palette-open]")) open();
    };
    target.addEventListener("keydown", onKey);
    target.addEventListener("click", onClick);
    return detach = () => {
      target.removeEventListener("keydown", onKey);
      target.removeEventListener("click", onClick);
      detach = null;
    };
  };

  const destroy = (): void => {
    execID++;
    focusID++;
    deferredError = null;
    detach?.();
    close(false);
    root?.remove?.();
    root = input = listbox = count = null;
  };

  return {
    open,
    close,
    isOpen: () => Boolean(root?.open),
    rebuildIfOpen,
    rememberTask,
    attach,
    destroy,
  };
}
