/**
 * Edit mode's drag and drop: the rows on the Discover page, the lists on
 * /shelves, and the books of a list or shelf (list-edit.ts).
 *
 * The whole item is what moves. A mouse or pen drags it straight away; a
 * finger holds it a moment first (so a swipe still scrolls the page), then
 * it lifts. A copy follows the pointer while the item's place stays open
 * among the others, which slide aside. Lists laid out in a grid move in two
 * directions. Escape mid-drag puts it back.
 *
 * Several items can be moved at once. A tap or click selects or unselects
 * an item (Shift + click selects a run). Dragging an item takes the whole
 * selection along, the dragged item joining it if it wasn't in it,
 * gathered in its order where it's put down. Several stay selected after
 * a move; a single item is unselected once it has moved. A finger always holds first, selected item or not, so a swipe
 * anywhere still scrolls the page. While anything is selected, a bar at
 * the bottom of the screen (the library's selection bar) says how many and
 * has Clear, Move to start / end, and any actions of the caller's own (a
 * shelf's Remove), for the whole selection.
 *
 * Keyboard and screen readers: each item takes focus; Enter selects or
 * unselects it; Space picks it up, the arrow keys (and Home, End) move it,
 * Space or Enter puts it down, Escape puts it back. Each step is announced.
 *
 * Each item has data-id. After every move, onChange gets the whole list in
 * its new order: the server stores it as given, so two tabs end with the
 * last one's order rather than a mix.
 */

import { el, icon, type SvgShape } from "./dom.js";

export interface Reorderable {
    /** Take the handles and buttons away again. */
    stop(): void;
    /** Move an item by delta (-1 up/back, +1 down/forward) with FLIP animation and onChange. */
    move?(item: HTMLElement, delta: number): boolean;
    /** Re-attach grip and keyboard attributes to any newly added items. */
    sync?(): void;
}

/** A button of the selection bar besides the moves. */
export interface ReorderAction {
    label: string;
    run(): void;
    /** For several selected items at once (to ask once, say); without it, run for each. */
    runAll?(items: HTMLElement[]): void;
    danger?: boolean;
}

export interface ReorderOptions {
    list: HTMLElement;
    /** Selector for the items: children of list. */
    items: string;
    /** The item's name, for labels and announcements. */
    label(item: HTMLElement): string;
    onChange(ids: string[]): void;
    /** Where in the item the grip goes (default: the item itself). */
    slot?(item: HTMLElement): HTMLElement;
    /** Optional selector inside an item that starts a pointer drag (default: the whole item). */
    handle?: string;
    /** Optional compact drag preview element to follow the pointer instead of cloning the whole item. */
    ghost?(item: HTMLElement): HTMLElement;
    /** Whether tapping selects items for batch moves (default true). */
    selectable?: boolean;
    /** A grip (⠿) to show the item can be dragged (default true). */
    grip?: boolean;
    /** More buttons for the selection bar. */
    actions?(item: HTMLElement): ReorderAction[];
    /**
     * A pointer drag lifts / lets go: to change how the list looks while
     * dragging (the Discover page folds its sections to their headings, so
     * each step is a short move). The list is scrolled to keep the dragged
     * item under the pointer (or the drop under the copy), and the others
     * slide to their new places.
     */
    onLift?(item: HTMLElement): void;
    /** keep: false when Escape put it back (undo what onLift's caller changed). */
    onDrop?(item: HTMLElement, keep: boolean): void;
    /**
     * Items that can sit two to a line, each beside the one before it (the
     * Discover page's sections on a wide screen). While on(), dragging an
     * item well to the left or right of the line under it puts it beside
     * that line's item there; in the middle, it takes a line of its own.
     * Moved any other way (the keys, Move up / down), it leaves its pair.
     */
    beside?: Beside;
}

export interface Beside {
    /** Whether items sit two to a line now (the screen is wide enough). */
    on(): boolean;
    /** Whether item sits beside the one before it. */
    get(item: HTMLElement): boolean;
    set(item: HTMLElement, beside: boolean): void;
    /** Lay the pairs out again after a change. */
    update(): void;
}

const HOLD_MS = 250; // a finger's press before the item lifts
const TOUCH_SLOP = 8; // px a finger moves during the hold: a scroll, not a drag
const MOUSE_SLOP = 4; // px a mouse moves before a press becomes a drag
const EDGE = 56; // px from the screen's edge (below the top bar) where it scrolls
const SLIDE_MS = 160;
const SETTLE = 6; // px the pointer moves after a move before the next can happen
/** A press on these does what they do; it doesn't drag. */
const CONTROLS = "button, input, select, textarea, label, summary, [contenteditable]";

const GRIP = (): SVGSVGElement =>
    icon(
        { width: 16, height: 16, fill: "currentColor" },
        ...[6, 12, 18].flatMap((cy): SvgShape[] => [
            ["circle", { cx: 9, cy, r: 1.6 }],
            ["circle", { cx: 15, cy, r: 1.6 }],
        ]),
    );

const still = (): boolean => matchMedia("(prefers-reduced-motion: reduce)").matches;

// One live region and one hint for the page, whatever is arranged on it.
let live: HTMLElement | null = null;
function announce(text: string): void {
    if (!live) {
        live = el("div", { className: "sr-only" });
        live.setAttribute("aria-live", "assertive");
        document.body.append(live);
    }
    const region = live;
    region.textContent = "";
    requestAnimationFrame(() => (region.textContent = text)); // the same words twice are still read
}
const HINT_ID = "reorder-hint";
function hint(): string {
    if (!document.getElementById(HINT_ID)) {
        document.body.append(
            el(
                "p",
                { className: "sr-only", id: HINT_ID },
                "Press Enter to select, Space to pick up, the arrow keys to move, Space to put down, Escape to put back.",
            ),
        );
    }
    return HINT_ID;
}

// The lists being arranged on the page: one holds a selection (and shows
// the selection bar) at a time.
const arranged = new Set<{ unselect(): void }>();

/** A rectangle in page coordinates: scrolling doesn't change it. */
interface Box {
    l: number;
    t: number;
    r: number;
    b: number;
}

interface Origin {
    item: HTMLElement;
    before: string[];
    /** Its neighbours when it was picked up, to put it back between. */
    next: HTMLElement | null;
    prev: HTMLElement | null;
}

export function makeReorderable(opts: ReorderOptions): Reorderable {
    const { list } = opts;
    const items = (): HTMLElement[] =>
        [...list.querySelectorAll<HTMLElement>(`:scope > ${opts.items}`)].filter((e) => !e.classList.contains("reorder-ghost"));
    const ids = (): string[] => items().map((e) => e.dataset["id"] ?? "");
    /** The item an event happened in, if it's one of this list's. */
    const itemOf = (t: EventTarget | null): HTMLElement | null => {
        const item = t instanceof Element ? t.closest<HTMLElement>(opts.items) : null;
        return item && item.parentElement === list && !item.classList.contains("reorder-ghost") ? item : null;
    };
    const place = (item: HTMLElement): string => {
        const all = items();
        return `position ${all.indexOf(item) + 1} of ${all.length}`;
    };
    function origin(item: HTMLElement): Origin {
        const all = items();
        const i = all.indexOf(item);
        return { item, before: ids(), next: all[i + 1] ?? null, prev: all[i - 1] ?? null };
    }
    /** Saves the order if it changed; says whether it did. */
    function changed(o: Origin): boolean {
        const after = ids();
        if (after.join() === o.before.join()) return false;
        opts.onChange(after);
        return true;
    }

    // Where each item is laid out, measured after every move (never while
    // the others are sliding), for finding the one under the pointer.
    let layout = new Map<HTMLElement, Box>();
    function measure(): void {
        layout = new Map();
        for (const e of items()) {
            const r = e.getBoundingClientRect();
            if (!r.width && !r.height) continue; // carried along in a drag: out of the flow
            layout.set(e, { l: r.left + scrollX, t: r.top + scrollY, r: r.right + scrollX, b: r.bottom + scrollY });
        }
    }
    /** More than one item to a line: left and right matter, not just up and down. */
    function isGrid(): boolean {
        if (opts.beside) return false; // two to a line are pairs in a column, not a grid
        const boxes = [...layout.values()];
        return boxes.some((a, i) => {
            const b = boxes[i + 1];
            return !!b && a.t < b.b && b.t < a.b;
        });
    }
    /** Items to a line, for the up and down keys. */
    function columns(): number {
        const boxes = [...layout.values()];
        const top = boxes[0]?.t ?? 0;
        return isGrid() ? Math.max(1, boxes.filter((b) => Math.abs(b.t - top) < 2).length) : 1;
    }

    // Moving one item slides the others from where they were (FLIP). An
    // item that was hidden (carried in a drag) comes from `from` instead:
    // the stack being put down, not the screen's corner.
    const sliding = new Map<HTMLElement, Animation>();
    function rearrange(change: () => void, from?: DOMRect): void {
        const all = items();
        const was = new Map(all.map((e) => [e, e.getBoundingClientRect()]));
        for (const a of sliding.values()) a.cancel();
        sliding.clear();
        change();
        measure();
        if (still()) return;
        for (const e of all) {
            let start = was.get(e);
            if (!start || !e.isConnected) continue;
            if (!start.width && !start.height) {
                if (!from) continue;
                start = from;
            }
            const to = e.getBoundingClientRect();
            const dx = start.left - to.left;
            const dy = start.top - to.top;
            if (Math.abs(dx) < 1 && Math.abs(dy) < 1) continue;
            const a = e.animate([{ translate: `${dx}px ${dy}px` }, { translate: "0 0" }], {
                duration: SLIDE_MS,
                easing: "cubic-bezier(.2,.7,.3,1)",
            });
            sliding.set(e, a);
            a.onfinish = () => sliding.delete(e);
        }
    }
    function putBack(o: Origin): void {
        rearrange(() => {
            if (o.next?.parentElement === list) o.next.before(o.item);
            else if (o.prev?.parentElement === list) o.prev.after(o.item);
        });
    }
    /** Puts the items back in the order given (the others stay after them). */
    function restore(order: HTMLElement[]): void {
        const live = order.filter((e) => e.parentElement === list);
        const first = items()[0];
        if (!first || !live[0]) return;
        first.before(live[0]);
        for (let i = 1; i < live.length; i++) live[i - 1]!.after(live[i]!);
    }
    /**
     * Moves item to index among the others, keeping the keyboard on it.
     * Moving a focused element blurs it: while refocusing, that isn't the
     * user tabbing away (onFocusOut).
     */
    let refocusing = false;
    function moveTo(item: HTMLElement, index: number, focus: HTMLElement = item): void {
        const hadFocus = item.contains(document.activeElement);
        refocusing = true;
        rearrange(() => {
            unpair(item);
            const others = items().filter((e) => e !== item);
            const ref = others[index];
            if (ref) ref.before(item);
            else others.at(-1)?.after(item);
            alone(item);
        });
        if (hadFocus) focus.focus({ preventScroll: true });
        refocusing = false;
        item.scrollIntoView({ block: "nearest", behavior: still() ? "auto" : "smooth" });
    }

    // ── Pairs (opts.beside) ─────────────────────────────────────────────
    const nextOf = (item: HTMLElement): HTMLElement | undefined => {
        const all = items();
        return all[all.indexOf(item) + 1];
    };
    /** Takes item out of its pair, before it moves: the one beside it stays, alone. */
    function unpair(item: HTMLElement): void {
        const b = opts.beside;
        if (!b) return;
        const n = nextOf(item);
        if (n && b.get(n)) b.set(n, false);
        b.set(item, false);
    }
    /** After item has moved in on a line of its own: what follows starts its own. */
    function alone(item: HTMLElement): void {
        const b = opts.beside;
        if (!b) return;
        const n = nextOf(item);
        if (n && b.get(n)) b.set(n, false);
        b.update();
    }
    /** Puts item beside target, on that side of it; what was beside target goes to a line of its own. */
    function placeBeside(item: HTMLElement, target: HTMLElement, side: "left" | "right"): void {
        const b = opts.beside!;
        unpair(item);
        const n = nextOf(target);
        if (n && n !== item && b.get(n)) b.set(n, false);
        if (side === "right") {
            b.set(target, false);
            target.after(item);
            b.set(item, true);
        } else {
            target.before(item);
            b.set(target, true);
        }
        b.update();
    }

    // ── The selection ──────────────────────────────────────────────────
    const selection = new Set<HTMLElement>();
    let anchor: HTMLElement | null = null; // where a Shift + click run starts
    function setSelection(next: Iterable<HTMLElement>): void {
        const want = new Set(next);
        if (want.size) for (const other of arranged) if (other !== self) other.unselect();
        for (const e of selection) if (!want.has(e)) e.classList.remove("reorder-selected");
        for (const e of want) e.classList.add("reorder-selected");
        selection.clear();
        for (const e of want) selection.add(e);
        updateBar();
    }
    /** The selected items still in the list, in its order. */
    const selected = (): HTMLElement[] => items().filter((e) => selection.has(e));
    function toggle(item: HTMLElement): void {
        const next = new Set(selected());
        if (next.has(item)) next.delete(item);
        else next.add(item);
        setSelection(next);
        anchor = item;
        const n = next.size;
        announce(`${opts.label(item)} ${next.has(item) ? "selected" : "unselected"}. ${n} selected.`);
    }
    function selectRun(item: HTMLElement): void {
        const all = items();
        const a = anchor && all.includes(anchor) ? all.indexOf(anchor) : all.indexOf(item);
        const b = all.indexOf(item);
        setSelection(all.slice(Math.min(a, b), Math.max(a, b) + 1));
        announce(`${selection.size} selected.`);
    }

    // ── The grip and attributes on each item ──────────────────────────────────────
    const added: [HTMLElement, string][] = []; // attributes we set, to take off again
    function setAttr(e: HTMLElement, name: string, value: string): void {
        if (e.hasAttribute(name)) return;
        e.setAttribute(name, value);
        added.push([e, name]);
    }
    function controls(item: HTMLElement): void {
        const slot = opts.slot?.(item) ?? item;
        if (opts.grip !== false && !slot.querySelector(":scope > .reorder-grip")) {
            const g = el("span", { className: "reorder-grip" }, GRIP());
            g.setAttribute("aria-hidden", "true");
            slot.prepend(g);
        }
        setAttr(item, "tabindex", "0");
        setAttr(item, "aria-roledescription", "movable item");
        setAttr(item, "aria-describedby", hint());
    }
    const sync = (): void => {
        for (const item of items()) controls(item);
    };
    sync();
    const self = { unselect: (): void => setSelection([]) };
    arranged.add(self);
    list.classList.add("reordering");

    // ── The selection bar ──────────────────────────────────────────────
    // The library's (select-books.ts): how many, Clear, and what can be
    // done to them all.
    const action = (label: string, run: () => void, danger = false): HTMLButtonElement => {
        const b = el("button", { type: "button", className: `btn-action${danger ? " btn-danger" : ""}` }, label);
        b.addEventListener("click", run);
        return b;
    };
    const countEl = el("span", { className: "select-count", role: "status" });
    const toStart = action("Move to start", () => moveSelection(false));
    const toEnd = action("Move to end", () => moveSelection(true));
    // The caller's own, run for each selected item (by label), or once for
    // them all.
    const sample = items()[0];
    const own = (sample ? (opts.actions?.(sample) ?? []) : []).map((a) =>
        action(
            a.label,
            () => {
                const moving = selected();
                if (moving.length > 1 && a.runAll) a.runAll(moving);
                else for (const e of moving) opts.actions?.(e).find((b) => b.label === a.label)?.run();
            },
            a.danger,
        ),
    );
    const bar = el(
        "div",
        { className: "select-bar reorder-bar", hidden: true },
        countEl,
        el("span", { className: "select-bar-actions" }, action("Clear", () => {
            setSelection([]);
            announce("Selection cleared.");
        }), toStart, toEnd, ...own),
    );
    bar.setAttribute("aria-label", "Selected");
    document.body.append(bar);
    function updateBar(): void {
        const moving = selected();
        const n = moving.length;
        bar.hidden = n === 0;
        if (!n) return;
        countEl.textContent = `${n} selected`;
        const all = items();
        const at = moving.map((e) => all.indexOf(e));
        toStart.disabled = at.every((p, k) => p === k);
        toEnd.disabled = at.every((p, k) => p === all.length - n + k);
    }
    // Items moved or taken away (a shelf's Remove): what's left selected.
    const watch = new MutationObserver(() => {
        for (const e of selection) if (e.parentElement !== list) selection.delete(e);
        updateBar();
    });
    watch.observe(list, { childList: true });
    function moveSelection(toEnd: boolean): void {
        const moving = selected();
        const first = moving[0];
        if (!first) return;
        const o = origin(first);
        rearrange(() => {
            const others = items().filter((e) => !moving.includes(e));
            if (toEnd) others.at(-1)?.after(...moving);
            else others[0]?.before(...moving);
        });
        first.scrollIntoView({ block: "nearest", behavior: still() ? "auto" : "smooth" });
        const where = toEnd ? "the end" : "the start";
        announce(moving.length > 1 ? `${moving.length} moved to ${where}.` : `${opts.label(first)} moved to ${place(first)}.`);
        if (changed(o) && moving.length === 1) {
            setSelection([]); // the bar goes: focus to the item that moved
            first.focus({ preventScroll: true });
        }
        updateBar();
    }

    const selectable = opts.selectable !== false;

    // ── Dragging with a pointer ────────────────────────────────────────
    interface Press {
        item: HTMLElement;
        id: number;
        touch: boolean;
        /** Started directly on the drag grip: lift immediately on move, no hold delay. */
        immediate: boolean;
        x0: number;
        y0: number;
        x: number;
        y: number;
        /** Shift held at the press. */
        run: boolean;
        timer: ReturnType<typeof setTimeout> | undefined;
    }
    interface Drag extends Origin {
        id: number;
        ghost: HTMLElement;
        x0: number;
        y0: number;
        x: number;
        y: number;
        /** From the pointer to the middle of the item, as it was picked up. */
        cx: number;
        cy: number;
        grid: boolean;
        frame: number;
        /** Where (page coordinates) the pointer was at the last move. */
        moved: { x: number; y: number } | null;
        /** The other selected items, out of the flow until the drop. */
        carried: HTMLElement[];
        /** Every item's order at the lift, to put back on Escape. */
        all: HTMLElement[];
    }
    let press: Press | null = null;
    let drag: Drag | null = null;
    const top = (): number => document.querySelector<HTMLElement>(".top-bar")?.getBoundingClientRect().bottom ?? 0;

    function endPress(): void {
        if (!press) return;
        clearTimeout(press.timer);
        press.item.classList.remove("reorder-pressing");
        press = null;
    }

    function lift(p: Press): void {
        endPress();
        const { item } = p;
        // It joins the selection, as a tap on it would.
        if (selectable && !selection.has(item)) {
            setSelection([...selected(), item]);
            anchor = item;
        }
        const moving = selectable ? selected() : [item];
        const carried = moving.filter((e) => e !== item);
        const all = items();
        const grabbed = item.getBoundingClientRect();
        // The list changes shape for the drag (onLift) and the rest of the
        // selection gathers into the one place being moved, in one slide.
        // (rearrange measures as soon as it's done: measuring again here
        // would catch the others mid-slide, at their old places.)
        if (carried.length || opts.onLift) {
            rearrange(() => {
                carried.forEach((e) => e.classList.add("reorder-carried"));
                if (opts.onLift) {
                    opts.onLift(item);
                    keepAt(item, grabbed.top, true);
                }
            });
        } else measure();
        const r = item.getBoundingClientRect();
        // The copy that follows the pointer. In the list, so the list's
        // styles reach it; out of its flow (fixed), so it takes no place.
        const customGhost = opts.ghost?.(item);
        const ghost = customGhost ?? (item.cloneNode(true) as HTMLElement);
        for (const n of [ghost, ...ghost.querySelectorAll("[id]")]) n.removeAttribute("id");
        ghost.removeAttribute("tabindex");
        ghost.setAttribute("aria-hidden", "true");
        ghost.inert = true;
        ghost.classList.add("reorder-ghost");
        if (moving.length > 1) {
            const badge = el("span", { className: "reorder-count" }, String(moving.length));
            ghost.append(badge);
        }
        if (customGhost) {
            // At the top of the item where it was grabbed: under the pointer
            // even if the page couldn't scroll far enough to keep it there.
            Object.assign(ghost.style, { left: `${r.left}px`, top: `${Math.max(grabbed.top, p.y0 - 28)}px`, width: `${r.width}px` });
        } else {
            Object.assign(ghost.style, { left: `${r.left}px`, top: `${r.top}px`, width: `${r.width}px`, height: `${r.height}px` });
        }
        list.append(ghost);
        const o = origin(item);
        item.classList.add("reorder-placeholder");
        list.classList.add("reorder-dragging");
        drag = {
            ...o,
            id: p.id,
            ghost,
            x0: p.x0,
            y0: p.y0,
            x: p.x,
            y: p.y,
            cx: r.left + r.width / 2 - p.x0,
            cy: parseFloat(ghost.style.top) + r.height / 2 - p.y0,
            grid: isGrid(),
            frame: 0,
            moved: null,
            carried,
            all,
        };
        if (moving.length > 1) announce(`Moving ${moving.length} items.`);
        follow();
        drag.frame = requestAnimationFrame(autoScroll);
        if (p.touch) navigator.vibrate?.(10);
    }

    /**
     * Scrolls the page so item's top is at y (viewport) again. With pad,
     * where the page has become too short to scroll that far, the list
     * takes room above or below for the drag (unpad gives it back), so
     * the item isn't moved by lifting it.
     */
    let padded = false;
    function keepAt(item: HTMLElement, y: number, pad = false): void {
        let dy = item.getBoundingClientRect().top - y;
        if (Math.abs(dy) >= 1) scrollBy({ top: dy, behavior: "instant" });
        dy = item.getBoundingClientRect().top - y;
        if (!pad || Math.abs(dy) < 1) return;
        const cs = getComputedStyle(list);
        padded = true;
        if (dy < 0) list.style.paddingTop = `${parseFloat(cs.paddingTop) - dy}px`;
        else list.style.paddingBottom = `${parseFloat(cs.paddingBottom) + dy}px`;
        keepAt(item, y);
    }
    function unpad(): void {
        if (!padded) return;
        padded = false;
        list.style.paddingTop = "";
        list.style.paddingBottom = "";
    }

    /** The copy follows the pointer, never past the list's sides (off the screen). */
    function follow(): void {
        if (!drag) return;
        const { ghost } = drag;
        const lb = list.getBoundingClientRect();
        const left = parseFloat(ghost.style.left);
        const min = lb.left - left;
        const max = Math.max(min, lb.right - left - ghost.offsetWidth);
        const dx = Math.min(max, Math.max(min, drag.x - drag.x0));
        ghost.style.translate = `${dx}px ${drag.y - drag.y0}px`;
    }

    /**
     * Opens the item's place where it is being dragged. In a grid, as
     * soon as the middle of the dragged item is over another item, it
     * takes that one's place and the others slide aside, so covers never
     * sit on top of each other. In a column, it takes the place whose
     * opening (as tall as itself) the middle of the dragged copy is in:
     * half a neighbour's height moves it past that neighbour, and once
     * moved the middle is in its own place, so it doesn't swap back.
     */
    function reposition(): void {
        if (!drag) return;
        const { item, grid } = drag;
        // Both go by the middle of the copy under the pointer.
        const x = drag.x + scrollX + drag.cx;
        const y = drag.y + scrollY + drag.cy;
        // A finger at rest still wavers a pixel or two: on the line between
        // two places that would swap the item back and forth.
        if (drag.moved && Math.hypot(x - drag.moved.x, y - drag.moved.y) < SETTLE) return;
        const cur = drag;
        const move = (change: () => void): void => {
            cur.moved = { x, y };
            rearrange(change);
            // Half a line or a whole one: the copy is as wide as its place.
            const now = layout.get(item);
            if (opts.beside && now) {
                cur.ghost.style.width = `${now.r - now.l}px`;
                follow();
            }
        };
        const inside = (b: Box): boolean => x >= b.l && x <= b.r && y >= b.t && y <= b.b;
        const own = layout.get(item);
        if (own && inside(own)) return;
        const others = [...layout.keys()].filter((e) => e !== item);
        if (!own || !others.length) return;
        if (grid) {
            // Past the last other item (right of it on its line, or below
            // it): the end. Nearest alone would swing between the item above
            // a gap in the last row and the one beside it.
            const last = others.at(-1)!;
            const end = layout.get(last)!;
            if (y > end.t && (y > end.b || x > end.r)) {
                if (last.nextElementSibling !== item) move(() => last.after(item));
                return;
            }
            // Take the place of the item under the middle; in the gaps
            // between items, stay put. Items in a grid are the same size, so
            // after the move the middle is over the item's own place again.
            const under = others.find((e) => inside(layout.get(e)!));
            if (!under) return;
            const later = item.compareDocumentPosition(under) & Node.DOCUMENT_POSITION_FOLLOWING;
            move(() => (later ? under.after(item) : under.before(item)));
            return;
        }
        if (opts.beside?.on()) {
            besideReposition(item, own, x, y, move);
            return;
        }
        // Where each place would open: the others laid out without the
        // item (those after it up by its height and a gap), and the item
        // in front of one of them, or after the last.
        const all = [item, ...others].sort((a, b) => layout.get(a)!.t - layout.get(b)!.t);
        const i = all.indexOf(item);
        const h = own.b - own.t;
        const nextBox = all[i + 1] && layout.get(all[i + 1]!);
        const prevBox = all[i - 1] && layout.get(all[i - 1]!);
        const gap = nextBox ? nextBox.t - own.b : prevBox ? own.t - prevBox.b : 0;
        const without = (e: HTMLElement): Box => {
            const b = layout.get(e)!;
            const up = all.indexOf(e) > i ? h + gap : 0;
            return { ...b, t: b.t - up, b: b.b - up };
        };
        const rest = all.filter((e) => e !== item);
        const opening = (k: number): number => (k < rest.length ? without(rest[k]!).t : without(rest[k - 1]!).b + gap);
        let to = -1;
        if (y < opening(0)) to = 0;
        else if (y > opening(rest.length) + h) to = rest.length;
        else for (let k = 0; k <= rest.length && to < 0; k++) if (y >= opening(k) && y <= opening(k) + h) to = k;
        if (to < 0 || to === i) return;
        const ref = rest[to];
        move(() => (ref ? ref.before(item) : rest.at(-1)!.after(item)));
    }

    /**
     * reposition() for items that can sit two to a line. Where the middle
     * of the copy would be without the list's sides holding it back (x),
     * across the list, says the side: the left or right third, beside the
     * line under it; the middle, a line of its own. Lines open as in a
     * column (half a line's height moves it); one of a pair stays in it
     * until it's taken up or down out of its line.
     */
    function besideReposition(item: HTMLElement, own: Box, x: number, y: number, move: (change: () => void) => void): void {
        const lb = list.getBoundingClientRect();
        const u = (x - scrollX - lb.left) / lb.width;
        const side = u < 0.35 ? "left" : u > 0.65 ? "right" : null;
        // The lines, top to bottom: one item, or two beside each other.
        const lines: HTMLElement[][] = [];
        const span = (line: HTMLElement[]): { t: number; b: number } => ({
            t: Math.min(...line.map((e) => layout.get(e)!.t)),
            b: Math.max(...line.map((e) => layout.get(e)!.b)),
        });
        for (const e of layout.keys()) {
            const last = lines.at(-1);
            const b = layout.get(e)!;
            if (last && b.t < span(last).b && span(last).t < b.b) last.push(e);
            else lines.push([e]);
        }
        const mine = lines.find((l) => l.includes(item))!;
        const at = lines.find((l) => y >= span(l).t && y <= span(l).b);
        if (side && at) {
            if (at === mine) {
                // In a pair, to the other side of it: they swap.
                const other = at.find((e) => e !== item);
                const isLeft = at[0] === item;
                if (other && (side === "left") !== isLeft) move(() => placeBeside(item, other, side));
                return;
            }
            const target = at.length === 1 ? at[0]! : side === "left" ? at[0]! : at.at(-1)!;
            move(() => placeBeside(item, target, side));
            return;
        }
        // In the middle of its pair's line it stays in the pair (so it can
        // be swept across to the other side): up or down, out of the line,
        // takes it out.
        if (at === mine) return;
        // A line of its own: where the openings would be with it taken out.
        const k = lines.indexOf(mine);
        const solo = mine.length === 1;
        const h = own.b - own.t;
        const near = lines[k + 1] ?? lines[k - 1];
        const gap = !near ? 0 : near === lines[k + 1] ? span(near).t - span(mine).b : span(mine).t - span(near).b;
        const rest = lines.map((l, j) => ({ l: l.filter((e) => e !== item), up: solo && j > k ? h + gap : 0 })).filter((r) => r.l.length);
        const opening = (j: number): number => {
            const r = rest[j] ?? rest.at(-1)!;
            const s = span(r.l);
            return j < rest.length ? s.t - r.up : s.b - r.up + gap;
        };
        let to = -1;
        if (y < opening(0)) to = 0;
        else if (y > opening(rest.length) + h) to = rest.length;
        else for (let j = 0; j <= rest.length && to < 0; j++) if (y >= opening(j) && y <= opening(j) + h) to = j;
        if (to < 0 || (solo && to === k)) return;
        const before = rest[to]?.l[0];
        const last = rest.at(-1)?.l.at(-1);
        move(() => {
            unpair(item);
            if (before) before.before(item);
            else last?.after(item);
            alone(item);
        });
    }

    function autoScroll(): void {
        if (!drag) return;
        const { y } = drag;
        const t = top();
        const step =
            y < t + EDGE ? -Math.ceil((t + EDGE - y) / 4) : y > innerHeight - EDGE ? Math.ceil((y - innerHeight + EDGE) / 4) : 0;
        if (step) {
            const was = scrollY;
            scrollBy(0, step);
            if (scrollY !== was) reposition();
        }
        drag.frame = requestAnimationFrame(autoScroll);
    }

    /** Lets go: the copy settles into the item's place (or back where it was). */
    function drop(keep: boolean): void {
        if (!drag) return;
        const d = drag;
        drag = null;
        cancelAnimationFrame(d.frame);
        const stack = d.ghost.getBoundingClientRect();
        rearrange(() => {
            for (const e of d.carried) e.classList.remove("reorder-carried");
            if (!keep) restore(d.all);
            else {
                // The selection, in its order, around the item put down.
                const moving = d.all.filter((e) => e === d.item || d.carried.includes(e));
                const i = moving.indexOf(d.item);
                d.item.before(...moving.slice(0, i));
                d.item.after(...moving.slice(i + 1));
            }
            if (opts.onDrop) {
                unpad();
                opts.onDrop(d.item, keep);
                keepAt(d.item, stack.top);
            }
        }, stack);
        const done = (): void => {
            d.ghost.remove();
            d.item.classList.remove("reorder-placeholder");
            if (!drag) list.classList.remove("reorder-dragging");
        };
        const b = layout.get(d.item);
        if (still() || !b) done();
        else {
            const dx = b.l - scrollX - parseFloat(d.ghost.style.left);
            const dy = b.t - scrollY - parseFloat(d.ghost.style.top);
            const a = d.ghost.animate({ translate: `${dx}px ${dy}px`, scale: "1" }, { duration: SLIDE_MS, easing: "ease-out", fill: "forwards" });
            a.onfinish = done;
            a.oncancel = done;
        }
        // The click the release is about to make isn't a click on the item.
        const swallow = (c: MouseEvent): void => {
            c.preventDefault();
            c.stopPropagation();
        };
        window.addEventListener("click", swallow, { capture: true, once: true });
        setTimeout(() => window.removeEventListener("click", swallow, { capture: true }), 0);
        // One item moved is done with; several stay selected, to move on
        // together. Put down where it was, it stays selected too.
        if (keep && changed(d) && !d.carried.length) setSelection([]);
    }

    const onDown = (e: PointerEvent): void => {
        if (press || drag || held || !e.isPrimary || (e.pointerType === "mouse" && e.button !== 0)) return;
        const item = itemOf(e.target);
        const control = e.target instanceof Element ? e.target.closest(CONTROLS) : null;
        if (!item || (control && item.contains(control))) return;
        if (opts.handle) {
            const h = e.target instanceof Element ? e.target.closest(opts.handle) : null;
            if (!h || !item.contains(h)) return;
        }
        const touch = e.pointerType !== "mouse" && e.pointerType !== "pen";
        const onGrip = e.target instanceof Element && !!e.target.closest(".reorder-grip");
        press = {
            item,
            id: e.pointerId,
            touch,
            immediate: !touch || onGrip,
            x0: e.clientX,
            y0: e.clientY,
            x: e.clientX,
            y: e.clientY,
            run: e.shiftKey,
            timer: undefined,
        };
        if (touch && !onGrip) {
            item.classList.add("reorder-pressing");
            const p = press;
            p.timer = setTimeout(() => press === p && lift(p), HOLD_MS);
        }
    };
    const onMove = (e: PointerEvent): void => {
        if (press && e.pointerId === press.id) {
            press.x = e.clientX;
            press.y = e.clientY;
            const d = Math.hypot(e.clientX - press.x0, e.clientY - press.y0);
            // A finger's swipe before the hold is over scrolls the page;
            // grabbing the drag grip lifts immediately.
            if (!press.immediate) {
                if (d > TOUCH_SLOP) endPress();
            } else if (d > MOUSE_SLOP) lift(press);
            return;
        }
        if (drag && e.pointerId === drag.id) {
            drag.x = e.clientX;
            drag.y = e.clientY;
            follow();
            reposition();
        }
    };
    // A cancel (the system took the touch) keeps the place it was shown in.
    // A press let go of before it became a drag is a tap. (Not on click:
    // iOS doesn't send one for an item without a handler of its own.)
    function tap(p: Press): void {
        if (!selectable) return;
        if (p.run) selectRun(p.item);
        else toggle(p.item);
    }
    const onUp = (e: PointerEvent): void => {
        if (press && e.pointerId === press.id) {
            const p = press;
            endPress();
            if (e.type === "pointerup") tap(p);
        }
        else if (drag && e.pointerId === drag.id) drop(true);
    };
    // Once lifted, a finger moves the item, not the page.
    const onTouchMove = (e: TouchEvent): void => {
        if (drag) e.preventDefault();
    };
    const onContextMenu = (e: Event): void => {
        if (press || drag) e.preventDefault();
    };
    const onNativeDrag = (e: DragEvent): void => e.preventDefault();
    // An item may be (or hold) a link: a click selects it, it doesn't go there.
    const onClick = (e: MouseEvent): void => {
        if (itemOf(e.target) && e.target instanceof Element && e.target.closest("a")) e.preventDefault();
    };
    const onEscape = (e: KeyboardEvent): void => {
        if (e.key !== "Escape") return;
        if (drag) {
            e.preventDefault();
            e.stopPropagation();
            drop(false);
        } else endPress();
    };

    // ── The keyboard ───────────────────────────────────────────────────
    let held: Origin | null = null;
    function pick(item: HTMLElement): void {
        measure();
        held = origin(item);
        item.classList.add("reorder-lifted");
        announce(`Picked up ${opts.label(item)}, ${place(item)}. Arrow keys move it, Space puts it down, Escape puts it back.`);
    }
    function put(keep: boolean): void {
        if (!held) return;
        const o = held;
        held = null;
        if (!keep) {
            const hadFocus = document.activeElement === o.item;
            putBack(o);
            if (hadFocus) o.item.focus({ preventScroll: true });
        }
        o.item.classList.remove("reorder-lifted");
        announce(keep ? `${opts.label(o.item)} put down, ${place(o.item)}.` : `${opts.label(o.item)} put back, ${place(o.item)}.`);
        if (keep) changed(o);
    }
    const onKey = (e: KeyboardEvent): void => {
        const item = itemOf(e.target);
        if (!item || e.target !== item || e.altKey || e.ctrlKey || e.metaKey) return;
        if (!held) {
            if (e.key === "Enter" && selectable) {
                e.preventDefault();
                toggle(item);
            } else if (e.key === " ") {
                e.preventDefault();
                pick(item);
            }
            return;
        }
        if (held.item !== item) return;
        const all = items();
        const i = all.indexOf(item);
        const rows = columns();
        let to: number;
        switch (e.key) {
            case " ":
            case "Enter":
                e.preventDefault();
                put(true);
                return;
            case "Escape":
                e.preventDefault();
                e.stopPropagation(); // not the page's Escape, which ends editing
                put(false);
                return;
            case "ArrowLeft":
                to = i - 1;
                break;
            case "ArrowRight":
                to = i + 1;
                break;
            case "ArrowUp":
                to = i - rows;
                break;
            case "ArrowDown":
                to = i + rows;
                break;
            case "Home":
                to = 0;
                break;
            case "End":
                to = all.length - 1;
                break;
            default:
                return;
        }
        e.preventDefault();
        to = Math.max(0, Math.min(all.length - 1, to));
        if (to === i) return;
        moveTo(item, to);
        announce(`${opts.label(item)}, ${place(item)}.`);
    };
    // Tabbing (or clicking) away puts the item down where it is.
    const onFocusOut = (e: FocusEvent): void => {
        if (held && e.target === held.item && !refocusing) put(true);
    };

    list.addEventListener("pointerdown", onDown);
    list.addEventListener("keydown", onKey);
    list.addEventListener("focusout", onFocusOut);
    list.addEventListener("touchmove", onTouchMove, { passive: false });
    list.addEventListener("contextmenu", onContextMenu);
    list.addEventListener("click", onClick);
    list.addEventListener("dragstart", onNativeDrag);
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
    window.addEventListener("pointercancel", onUp);
    window.addEventListener("keydown", onEscape, true);

    function move(item: HTMLElement, delta: number): boolean {
        const all = items();
        const i = all.indexOf(item);
        if (i < 0) return false;
        const to = Math.max(0, Math.min(all.length - 1, i + delta));
        if (to === i) return false;
        const o = origin(item);
        const focus = document.activeElement instanceof HTMLElement && item.contains(document.activeElement) ? document.activeElement : item;
        moveTo(item, to, focus);
        announce(`${opts.label(item)}, ${place(item)}.`);
        return changed(o);
    }

    return {
        move,
        sync,
        stop(): void {
            endPress();
            if (drag) drop(true);
            if (held) put(true);
            setSelection([]);
            watch.disconnect();
            bar.remove();
            list.removeEventListener("pointerdown", onDown);
            list.removeEventListener("keydown", onKey);
            list.removeEventListener("focusout", onFocusOut);
            list.removeEventListener("touchmove", onTouchMove);
            list.removeEventListener("contextmenu", onContextMenu);
            list.removeEventListener("click", onClick);
            arranged.delete(self);
            list.removeEventListener("dragstart", onNativeDrag);
            window.removeEventListener("pointermove", onMove);
            window.removeEventListener("pointerup", onUp);
            window.removeEventListener("pointercancel", onUp);
            window.removeEventListener("keydown", onEscape, true);
            list.classList.remove("reordering");
            for (const c of list.querySelectorAll(".reorder-grip")) c.remove();
            for (const [e, name] of added) e.removeAttribute(name);
            added.length = 0;
        },
    };
}
