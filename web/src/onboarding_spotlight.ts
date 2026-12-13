// The setup guide's spotlight (task-1106): it dims the page, leaves a hole
// over the one area the owner should use next (plus the popups that area
// needs and the guide's own controls), lets that area's edge breathe, and
// puts a bubble beside it with the step number, what to do and why.
//
// It never clicks or submits anything itself. Each target gets its own hole,
// cut with an evenodd clip-path, which also cuts hit testing, so the page
// under a hole takes clicks and typing exactly as without the guide while
// everything else, including whatever lies between two targets, stays out of
// reach. A form can only be submitted from the step whose area holds its
// submit button, so Enter in a field cannot skip ahead. Inside a native modal
// dialog the layer moves into that dialog, the only place the page still
// takes input. "Hide" (or Escape in the bubble) removes it at once.

export interface SpotAction {
  id: string;
  label: string;
  primary?: boolean;
}

export interface SpotStep {
  /** Changes whenever the step or its wording changes. */
  key: string;
  index: number;
  total: number;
  title: string;
  body: string;
  /** The area to use; each element gets its own hole. */
  targets: () => Element[];
  /** Further elements that stay usable, e.g. a menu the area opens. */
  allow?: () => Element[];
  actions?: SpotAction[];
  /** Said when no target is on screen; nothing is dimmed meanwhile. */
  missing: string;
  /** A result to report in the bubble, e.g. a failed save. */
  status?: string;
  /** Dim the whole page with no hole (a save being confirmed). */
  block?: boolean;
}

export interface SpotLabels {
  hide: string;
  progress: (index: number, total: number) => string;
  region: string;
}

const PAD = 6;
const GAP = 12;
const MARGIN = 8;
const MIN_TEXT = 44;

function visible(element: Element): boolean {
  return element.isConnected && element.getClientRects().length > 0;
}

function escapeHTML(value: string): string {
  return value.replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;");
}

const FOCUSABLE = "button:not([disabled]),input:not([disabled]):not([type=hidden]),select:not([disabled]),textarea:not([disabled]),a[href],[tabindex]:not([tabindex='-1'])";

// The visible controls Tab stops at in and under these roots, in page order.
function tabStops(roots: Element[]): HTMLElement[] {
  const stops = new Set(roots.flatMap(root => [root, ...root.querySelectorAll(FOCUSABLE)]).filter(element => element.matches(FOCUSABLE) && visible(element)));
  return [...stops].sort((a, b) => a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1) as HTMLElement[];
}

type Box = {left: number; top: number; right: number; bottom: number};

// The part of an element left on screen by the boxes that scroll or clip it
// (a dialog's scrolling body, the dialog itself), up to the layer's host;
// null when none is. A hole never opens over what those boxes hide.
function shownBox(element: Element, host: Element): Box | null {
  const rect = element.getBoundingClientRect();
  let box: Box = {left: rect.left, top: rect.top, right: rect.right, bottom: rect.bottom};
  for (let parent = element.parentElement; parent && parent !== document.body && parent !== document.documentElement; parent = parent.parentElement) {
    const style = getComputedStyle(parent);
    if (style.overflowX !== "visible" || style.overflowY !== "visible") {
      const edge = parent.getBoundingClientRect();
      box = {left: Math.max(box.left, edge.left), top: Math.max(box.top, edge.top), right: Math.min(box.right, edge.right), bottom: Math.min(box.bottom, edge.bottom)};
    }
    if (parent === host) break;
  }
  return box.right > box.left && box.bottom > box.top ? box : null;
}

// The union of boxes as disjoint rectangles. Overlapping holes drawn as
// separate evenodd subpaths would cancel out where they overlap; cells of
// the grid their edges make never overlap, and each row's covered cells
// merge into runs.
export function unionBoxes(boxes: Box[]): Box[] {
  if (boxes.length < 2) return boxes;
  const xs = [...new Set(boxes.flatMap(box => [box.left, box.right]))].sort((a, b) => a - b);
  const ys = [...new Set(boxes.flatMap(box => [box.top, box.bottom]))].sort((a, b) => a - b);
  const result: Box[] = [];
  for (let row = 0; row + 1 < ys.length; row++) {
    const top = ys[row], bottom = ys[row + 1];
    let run: Box | null = null;
    for (let column = 0; column + 1 < xs.length; column++) {
      const left = xs[column], right = xs[column + 1];
      const covered = boxes.some(box => box.left <= left && box.right >= right && box.top <= top && box.bottom >= bottom);
      if (covered && run && run.right === left) run.right = right;
      else if (covered) result.push(run = {left, top, right, bottom});
      else run = null;
    }
  }
  return result;
}

export class Spotlight {
  private root: HTMLElement | null = null;
  private shade!: HTMLElement;
  private ring!: HTMLElement;
  private bubble!: HTMLElement;
  private step: SpotStep | null = null;
  private frame = 0;
  private geometry = "";
  private content = "";
  private signature = "";
  private scrolled = "";
  private focusedKey = "";
  // The targets brought into view on this step, by their height then: one
  // that comes up or grows later (a panel unfolding) is scrolled to once,
  // then left to the owner.
  private revealed = new WeakMap<Element, number>();
  private missingNow = false;
  private parts: HTMLElement[] = [];
  private readonly onFocus = (event: FocusEvent) => this.keepFocus(event);
  private readonly onKey = (event: KeyboardEvent) => this.keydown(event);
  private readonly onSubmit = (event: SubmitEvent) => this.guardSubmit(event);

  constructor(private labels: SpotLabels, private onAction: (id: string) => void) {}

  get shown(): boolean {
    return Boolean(this.step);
  }

  /** Whether an element is inside the step's own targets (a hole). */
  hits(element: Element): boolean {
    return this.targets().some(target => target.contains(element));
  }

  /** The step on screen, or "" when hidden. */
  get key(): string {
    return this.step?.key || "";
  }

  show(step: SpotStep): void {
    const changed = step.key !== this.step?.key || step.status !== this.step?.status;
    this.step = step;
    if (!this.root) this.create();
    if (changed) this.geometry = "";
    this.layout();
    if (!this.frame) this.frame = requestAnimationFrame(this.tick);
  }

  hide(): void {
    this.step = null;
    cancelAnimationFrame(this.frame);
    this.frame = 0;
    if (!this.root) return;
    document.removeEventListener("focusin", this.onFocus, true);
    document.removeEventListener("keydown", this.onKey, true);
    document.removeEventListener("submit", this.onSubmit, true);
    this.root.remove();
    this.root = null;
    this.parts = [];
    this.geometry = this.content = this.signature = this.scrolled = this.focusedKey = "";
    this.revealed = new WeakMap();
  }

  private create(): void {
    const root = document.createElement("div");
    root.className = "ob-spot";
    root.dataset.obSpot = "";
    root.innerHTML = `<div class="ob-spot-shade"></div><div class="ob-spot-ring" aria-hidden="true"></div>
      <section class="ob-spot-bubble" role="dialog" aria-modal="false" aria-labelledby="ob-spot-title" aria-describedby="ob-spot-body"></section>`;
    this.shade = root.querySelector(".ob-spot-shade")!;
    this.ring = root.querySelector(".ob-spot-ring")!;
    this.bubble = root.querySelector(".ob-spot-bubble")!;
    this.bubble.setAttribute("aria-label", this.labels.region);
    this.bubble.addEventListener("click", event => {
      const button = (event.target as Element).closest<HTMLButtonElement>("[data-ob-spot-action]");
      if (button && !button.disabled) this.onAction(button.dataset.obSpotAction!);
    });
    // The shade swallows clicks outside the hole; it never acts on them.
    this.shade.addEventListener("click", event => event.preventDefault());
    this.root = root;
    document.addEventListener("focusin", this.onFocus, true);
    document.addEventListener("keydown", this.onKey, true);
    document.addEventListener("submit", this.onSubmit, true);
  }

  private readonly tick = () => {
    this.frame = requestAnimationFrame(this.tick);
    this.layout();
  };

  // The topmost open modal dialog other than the guide's own: the rest of
  // the page is inert while it is open, so the layer has to live inside it.
  private host(): Element {
    const modal = [...document.querySelectorAll("dialog[open]")]
      .filter(dialog => dialog.matches(":modal") && !dialog.classList.contains("onboarding-dialog")).at(-1);
    return modal || document.body;
  }

  private targets(): Element[] {
    return this.step ? this.step.targets().filter(visible) : [];
  }

  private allowed(): Element[] {
    const extra = this.step?.allow?.() || [];
    // The guide's bar, and a failed load's Retry: a failure stays fixable.
    return [...extra, ...document.querySelectorAll(".onboarding-return-bar, .resource-error")].filter(visible);
  }

  private layout(): void {
    const step = this.step;
    const root = this.root;
    if (!step || !root) return;
    const host = this.host();
    if (root.parentElement !== host) {
      host.append(root);
      this.geometry = "";
    }
    const frame = root.getBoundingClientRect();
    // CSS zoom on <html> (the interface scale) can make client rectangles and
    // the layer's own pixels differ; convert through the layer's box.
    const scale = root.offsetWidth ? frame.width / root.offsetWidth : 1;
    const width = root.offsetWidth, height = root.offsetHeight;
    const local = (rect: Box): Box => ({
      left: (rect.left - frame.left) / scale, top: (rect.top - frame.top) / scale,
      right: (rect.right - frame.left) / scale, bottom: (rect.bottom - frame.top) / scale,
    });
    const targets = this.targets();
    const block = Boolean(step.block);
    const rects = block ? [] : targets.map(element => shownBox(element, host)).filter((rect): rect is Box => rect !== null);
    const missing = !block && rects.length === 0;
    root.classList.toggle("ob-spot-block", block);
    if (missing !== this.missingNow) {
      this.missingNow = missing;
      root.classList.toggle("ob-spot-missing", missing);
      this.geometry = "";
    }
    this.render(step);
    if (!missing && !block && this.scrolled !== step.key) {
      this.scrolled = step.key;
      this.revealed = new WeakMap();
      const first = targets[0].getBoundingClientRect();
      if (first.top < 0 || first.bottom > innerHeight || first.left < 0 || first.right > innerWidth) {
        targets[0].scrollIntoView({block: "center", inline: "nearest"});
        return;
      }
    }
    // A target partly scrolled out of its box (a panel further up a
    // dialog's scrolling body, or one that just came up or unfolded) is
    // brought in once, so the pointer can reach it through its hole.
    if (!block) {
      for (const target of targets) {
        const rect = target.getBoundingClientRect(), shown = shownBox(target, host);
        if (this.revealed.get(target) === Math.round(rect.height)) continue;
        this.revealed.set(target, Math.round(rect.height));
        if (rect.height < innerHeight && (!shown || shown.top > rect.top + 1 || shown.bottom < rect.bottom - 1)) {
          target.scrollIntoView({block: "nearest", inline: "nearest"});
          return;
        }
      }
    }
    const round = (value: number) => Math.round(value * 10) / 10;
    // One hole per target: what lies between two targets stays dimmed and
    // out of reach. hole is their outline, which the bubble keeps clear of.
    const boxes = rects.map(local).map(box => ({
      left: round(Math.max(0, box.left - PAD)), top: round(Math.max(0, box.top - PAD)),
      right: round(Math.min(width, box.right + PAD)), bottom: round(Math.min(height, box.bottom + PAD)),
    }));
    const hole: Box | null = missing ? null : {
      left: Math.min(...boxes.map(box => box.left)), top: Math.min(...boxes.map(box => box.top)),
      right: Math.max(...boxes.map(box => box.right)), bottom: Math.max(...boxes.map(box => box.bottom)),
    };
    const extras = missing ? [] : this.allowed().map(element => local(element.getBoundingClientRect() as Box))
      .map(box => ({left: round(box.left), top: round(box.top), right: round(box.right), bottom: round(box.bottom)}));
    const bw = this.bubble.offsetWidth, bh = this.bubble.offsetHeight;
    const flat = (list: Box[]) => list.map(box => [box.left, box.top, box.right, box.bottom].map(Math.round));
    const key = JSON.stringify([block, width, height, bw, bh, flat(missing ? [] : boxes), flat(extras)]);
    if (key === this.geometry) return;
    this.geometry = key;
    if (block) {
      this.shade.style.clipPath = "none";
      for (const part of this.parts.splice(0)) part.remove();
    } else if (hole) {
      const holes = unionBoxes([...boxes, ...extras]).map(box => `M${box.left} ${box.top}H${box.right}V${box.bottom}H${box.left}Z`).join("");
      this.shade.style.clipPath = `path(evenodd, "M0 0H${width}V${height}H0Z${holes}")`;
      const at = (element: HTMLElement, box: Box) => Object.assign(element.style, {left: `${box.left}px`, top: `${box.top}px`, width: `${box.right - box.left}px`, height: `${box.bottom - box.top}px`});
      at(this.ring, hole);
      // Several targets: the outline only places things, each hole gets
      // its own breathing edge.
      const split = boxes.length > 1;
      this.ring.classList.toggle("ob-spot-ring-outline", split);
      while (this.parts.length < (split ? boxes.length : 0)) {
        const part = document.createElement("div");
        part.className = "ob-spot-ring ob-spot-ring-part";
        part.setAttribute("aria-hidden", "true");
        this.ring.after(part);
        this.parts.push(part);
      }
      for (const part of this.parts.splice(split ? boxes.length : 0)) part.remove();
      this.parts.forEach((part, index) => at(part, boxes[index]));
    }
    this.place(hole, width, height, bw, bh);
    this.settleFocus(step, targets);
  }

  // Below the hole if it fits, else above, else beside it, else at the
  // bottom of the screen. Narrow screens get a full-width card.
  private place(hole: Box | null, width: number, height: number, bw: number, bh: number): void {
    const style = this.bubble.style;
    if (!hole) {
      style.left = `${Math.max(MARGIN, (width - bw) / 2)}px`;
      style.top = `${Math.max(MARGIN, (height - bh) / 2)}px`;
      return;
    }
    const narrow = width < 560;
    const clampX = (x: number) => Math.min(Math.max(MARGIN, x), Math.max(MARGIN, width - bw - MARGIN));
    const clampY = (y: number) => Math.min(Math.max(MARGIN, y), Math.max(MARGIN, height - bh - MARGIN));
    let left = narrow ? MARGIN : clampX(hole.left);
    let top: number;
    if (height - hole.bottom - GAP >= bh + MARGIN) top = hole.bottom + GAP;
    else if (hole.top - GAP >= bh + MARGIN) top = hole.top - GAP - bh;
    else if (!narrow && width - hole.right - GAP >= bw + MARGIN) { left = hole.right + GAP; top = clampY(hole.top); }
    else if (!narrow && hole.left - GAP >= bw + MARGIN) { left = hole.left - GAP - bw; top = clampY(hole.top); }
    else {
      // No side fits the whole bubble: shrink it into the larger free band
      // (its text scrolls, the buttons stay) rather than cover the area.
      // Only a band too thin for that leaves the bubble over the area.
      const above = hole.top - GAP - MARGIN, below = height - hole.bottom - GAP - MARGIN;
      const band = Math.floor(Math.max(above, below));
      // Everything but the text keeps its size; the text keeps two lines.
      const body = this.bubble.querySelector<HTMLElement>("#ob-spot-body");
      const minimum = bh - (body?.offsetHeight || 0) + MIN_TEXT;
      if (band >= minimum) {
        style.maxHeight = `${band}px`;
        top = above >= below ? hole.top - GAP - Math.min(bh, band) : hole.bottom + GAP;
      } else {
        const center = (hole.top + hole.bottom) / 2;
        top = center > height / 2 ? MARGIN : height - bh - MARGIN;
      }
    }
    style.left = `${left}px`;
    style.top = `${clampY(top)}px`;
  }

  // The text changes only with the step, so it never flickers while the
  // hole follows scrolling or resizing.
  private render(step: SpotStep): void {
    const signature = `${step.key}\u0000${this.missingNow}\u0000${step.status || ""}`;
    if (signature === this.signature) return;
    this.signature = signature;
    const text = this.missingNow ? step.missing : step.body;
    const actions = (step.actions || []).map(action =>
      `<button type="button" class="${action.primary ? "primary" : ""}" data-ob-spot-action="${escapeHTML(action.id)}">${escapeHTML(action.label)}</button>`).join("");
    const html = `<p class="ob-spot-progress">${escapeHTML(this.labels.progress(step.index, step.total))}</p>
      <h2 id="ob-spot-title" tabindex="-1">${escapeHTML(step.title)}</h2>
      <p id="ob-spot-body">${escapeHTML(text)}</p>
      ${step.status ? `<p class="ob-spot-status" role="alert">${escapeHTML(step.status)}</p>` : ""}
      <div class="ob-spot-actions"><button type="button" data-ob-spot-action="hide">${escapeHTML(this.labels.hide)}</button><span class="ob-spot-spacer"></span>${actions}</div>`;
    if (html === this.content) return;
    const hadFocus = this.bubble.contains(document.activeElement);
    const focusedAction = (document.activeElement as HTMLElement | null)?.dataset?.obSpotAction;
    this.content = html;
    this.bubble.innerHTML = html;
    // New text is measured at its natural height before placing it.
    this.bubble.style.maxHeight = "";
    if (hadFocus) (this.bubble.querySelector<HTMLElement>(`[data-ob-spot-action="${focusedAction}"]`) || this.bubble.querySelector<HTMLElement>("#ob-spot-title"))?.focus();
  }

  // A new step reads out where focus is not already on the area to use.
  private settleFocus(step: SpotStep, targets: Element[]): void {
    if (this.focusedKey === step.key) return;
    this.focusedKey = step.key;
    const active = document.activeElement;
    if (active && active !== document.body && (targets.some(target => target.contains(active)) || this.bubble.contains(active))) return;
    this.bubble.querySelector<HTMLElement>("#ob-spot-title")?.focus({preventScroll: true});
  }

  private inside(node: Node | null): boolean {
    if (!node || !this.root) return false;
    if (this.root.contains(node)) return true;
    return [...this.targets(), ...this.allowed()].some(element => element.contains(node));
  }

  // Tab stays between the area and the bubble: focus that lands elsewhere is
  // sent back, to the bubble when it came from the area and to the area
  // otherwise. Nothing is held while no target is on screen.
  private keepFocus(event: FocusEvent): void {
    if (!this.step || this.missingNow || this.inside(event.target as Node)) return;
    const fromArea = this.targets().some(element => element.contains(event.relatedTarget as Node));
    const area = tabStops(this.targets())[0];
    const bubble = this.bubble.querySelector<HTMLElement>(".ob-spot-actions button:last-child");
    const next = fromArea || !area ? bubble : area;
    if (next) queueMicrotask(() => next.focus());
  }

  // A form under the layer submits only from the step whose area holds its
  // submit button: Enter in a field on an earlier step (which submits with
  // the form's default button) or a button outside the holes does nothing.
  private guardSubmit(event: SubmitEvent): void {
    if (!this.step || this.missingNow) return;
    const form = event.target as HTMLFormElement;
    const areas = [...this.targets(), ...this.allowed()];
    const submitter = event.submitter;
    const allowed = submitter ? areas.some(area => area.contains(submitter))
      : areas.some(area => [...form.querySelectorAll("button[type=submit],input[type=submit],button:not([type])")].some(button => area.contains(button)));
    if (allowed) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    this.bubble.querySelector<HTMLElement>("#ob-spot-title")?.focus({preventScroll: true});
  }

  private keydown(event: KeyboardEvent): void {
    if (event.key === "Tab") this.wrapTab(event);
    else if (event.key === "Escape") this.escape(event);
  }

  // Tab and Shift+Tab go round the controls in the holes and the bubble's,
  // in page order, from wherever focus is: every lit control is reachable
  // both ways (a panel up the form as well as the buttons at its foot), and
  // nothing under the shade is.
  private wrapTab(event: KeyboardEvent): void {
    if (!this.step || this.missingNow) return;
    const host = this.host();
    const stops = tabStops([...this.targets(), ...this.allowed().filter(element => host.contains(element)), this.bubble]);
    if (!stops.length) return;
    const active = document.activeElement;
    const follows = (element: Element) => !active || active === document.body
      || Boolean(active.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING);
    const next = event.shiftKey
      ? stops.filter(element => element !== active && !follows(element)).at(-1) || stops.at(-1)
      : stops.find(element => element !== active && follows(element)) || stops[0];
    event.preventDefault();
    next?.focus();
  }

  // Escape in the bubble hides the guide. Elsewhere it keeps its own meaning
  // (closing a dialog), and on the bare page it hides the guide too.
  private escape(event: KeyboardEvent): void {
    if (!this.step || event.isComposing) return;
    const inBubble = this.bubble.contains(document.activeElement);
    if (!inBubble && this.host() !== document.body) return;
    event.preventDefault();
    event.stopPropagation();
    this.onAction("hide");
  }
}
