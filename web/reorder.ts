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
 * Several items can be moved at once. A finger's tap selects or unselects
 * an item; a mouse click selects just that one, Ctrl (⌘) + click adds or
 * takes one away, Shift + click selects a run. Dragging a selected item
 * takes the whole selection along, gathered in its order where it's put
 * down. The selection stays after a drop, and a finger on a selected item
 * drags at once, without the hold, so letting go too soon costs nothing.
 * Only selected items (or the one the keyboard is on) show ⋯, whose moves
 * and actions apply to the whole selection.
 *
 * Keyboard and screen readers: each item takes focus; Space or Enter picks
 * it up, the arrow keys (and Home, End) move it, Space or Enter puts it
 * down, Escape puts it back. Each step is announced. The ⋯ button
 * opens a menu with Move to start / end, and any actions of the
 * caller's own (a shelf's Remove).
 *
 * Each item has data-id. After every move, onChange gets the whole list in
 * its new order: the server stores it as given, so two tabs end with the
 * last one's order rather than a mix.
 */

import { el, icon, type SvgShape } from "./dom.js";

export interface Reorderable {
    /** Take the handles and buttons away again. */
    stop(): void;
}

/** An entry of an item's ⋯ menu besides the moves. */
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
    /** Where in the item the grip and ⋯ go (default: the item itself). */
    slot?(item: HTMLElement): HTMLElement;
    /** A grip (⠿) to show the item can be dragged (default true). */
    grip?: boolean;
    /** More entries for an item's ⋯ menu. */
    actions?(item: HTMLElement): ReorderAction[];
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
const MORE = (): SVGSVGElement =>
    icon({ width: 18, height: 18, fill: "currentColor" }, ...[5, 12, 19].map((cx): SvgShape => ["circle", { cx, cy: 12, r: 1.8 }]));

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
                "Press Space to pick up, the arrow keys to move, Space to put down, Escape to put back.",
            ),
        );
    }
    return HINT_ID;
}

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
    function changed(o: Origin): void {
        const after = ids();
        if (after.join() !== o.before.join()) opts.onChange(after);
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

    // Moving one item slides the others from where they were (FLIP).
    const sliding = new Map<HTMLElement, Animation>();
    function rearrange(change: () => void): void {
        const all = items();
        const was = new Map(all.map((e) => [e, e.getBoundingClientRect()]));
        for (const a of sliding.values()) a.cancel();
        sliding.clear();
        change();
        measure();
        if (still()) return;
        for (const e of all) {
            const from = was.get(e);
            if (!from || !e.isConnected) continue;
            const to = e.getBoundingClientRect();
            const dx = from.left - to.left;
            const dy = from.top - to.top;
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
            const others = items().filter((e) => e !== item);
            const ref = others[index];
            if (ref) ref.before(item);
            else others.at(-1)?.after(item);
        });
        if (hadFocus) focus.focus({ preventScroll: true });
        refocusing = false;
        item.scrollIntoView({ block: "nearest", behavior: still() ? "auto" : "smooth" });
    }

    // ── The selection ──────────────────────────────────────────────────
    const selection = new Set<HTMLElement>();
    let anchor: HTMLElement | null = null; // where a Shift + click run starts
    function setSelection(next: Iterable<HTMLElement>): void {
        const want = new Set(next);
        for (const e of selection) if (!want.has(e)) e.classList.remove("reorder-selected");
        for (const e of want) e.classList.add("reorder-selected");
        selection.clear();
        for (const e of want) selection.add(e);
        const owner = menu && itemOf(menu.btn);
        if (owner && !selection.has(owner)) closeMenu();
    }
    /** The selected items still in the list, in its order. */
    const selected = (): HTMLElement[] => items().filter((e) => selection.has(e));
    function selectOnly(item: HTMLElement): void {
        setSelection([item]);
        anchor = item;
    }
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
    /** What a move of item takes along: the selection, if item is in it. */
    const group = (item: HTMLElement): HTMLElement[] => (selection.has(item) ? selected() : [item]);

    // ── The controls on each item ──────────────────────────────────────
    const added: [HTMLElement, string][] = []; // attributes we set, to take off again
    function setAttr(e: HTMLElement, name: string, value: string): void {
        if (e.hasAttribute(name)) return;
        e.setAttribute(name, value);
        added.push([e, name]);
    }
    function controls(item: HTMLElement): void {
        const name = opts.label(item);
        const slot = opts.slot?.(item) ?? item;
        if (opts.grip !== false) {
            const g = el("span", { className: "reorder-grip" }, GRIP());
            g.setAttribute("aria-hidden", "true");
            slot.prepend(g);
        }
        const more = el("button", { type: "button", className: "reorder-more", title: "Move…" }, MORE());
        more.setAttribute("aria-label", opts.actions ? `Move or remove ${name}` : `Move ${name}`);
        more.setAttribute("aria-haspopup", "menu");
        more.setAttribute("aria-expanded", "false");
        slot.append(more);
        setAttr(item, "tabindex", "0");
        setAttr(item, "aria-roledescription", "movable item");
        setAttr(item, "aria-describedby", hint());
    }
    for (const item of items()) controls(item);
    list.classList.add("reordering");

    // ── The ⋯ menu ─────────────────────────────────────────────────────
    let menu: { el: HTMLElement; btn: HTMLButtonElement } | null = null;
    function closeMenu(focusBtn = false): void {
        if (!menu) return;
        const { el: m, btn } = menu;
        menu = null;
        m.remove();
        btn.setAttribute("aria-expanded", "false");
        if (focusBtn) btn.focus();
    }
    function openMenu(btn: HTMLButtonElement, item: HTMLElement): void {
        closeMenu();
        const all = items();
        const moving = group(item);
        const n = moving.length;
        const at = moving.map((e) => all.indexOf(e));
        const name = n > 1 ? `${n} selected` : opts.label(item);
        const count = n > 1 ? ` (${n})` : "";
        const entries: (ReorderAction & { disabled?: boolean })[] = [
            {
                label: n > 1 ? `Move ${n} to start` : "Move to start",
                disabled: at.every((p, k) => p === k),
                run: () => moveFromMenu(btn, moving, false),
            },
            {
                label: n > 1 ? `Move ${n} to end` : "Move to end",
                disabled: at.every((p, k) => p === all.length - n + k),
                run: () => moveFromMenu(btn, moving, true),
            },
            // The caller's own, for each item moving (by label).
            ...(opts.actions?.(item) ?? []).map((a) => ({
                ...a,
                label: a.label + count,
                run: () => {
                    if (n > 1 && a.runAll) a.runAll(moving);
                    else for (const e of moving) opts.actions?.(e).find((b) => b.label === a.label)?.run();
                },
            })),
        ];
        const m = el("div", { className: "reorder-menu" });
        m.setAttribute("role", "menu");
        m.setAttribute("aria-label", name);
        for (const entry of entries) {
            const b = el("button", { type: "button", className: `reorder-menu-item${entry.danger ? " danger" : ""}` }, entry.label);
            b.setAttribute("role", "menuitem");
            b.disabled = !!entry.disabled;
            b.addEventListener("click", () => {
                closeMenu();
                entry.run();
            });
            m.append(b);
        }
        m.addEventListener("keydown", (e) => {
            const choices = [...m.querySelectorAll<HTMLButtonElement>("button:not(:disabled)")];
            const at = choices.indexOf(document.activeElement as HTMLButtonElement);
            if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                e.preventDefault();
                const n = choices.length;
                choices[(at + (e.key === "ArrowDown" ? 1 : n - 1)) % n]?.focus();
            } else if (e.key === "Home" || e.key === "End") {
                e.preventDefault();
                (e.key === "Home" ? choices[0] : choices.at(-1))?.focus();
            } else if (e.key === "Escape") {
                e.preventDefault();
                e.stopPropagation();
                closeMenu(true);
            } else if (e.key === "Tab") closeMenu();
        });
        document.body.append(m);
        // Under the button, its right edge on the button's, inside the screen.
        const r = btn.getBoundingClientRect();
        const w = m.offsetWidth;
        const h = m.offsetHeight;
        m.style.left = `${Math.max(8, Math.min(r.right - w, innerWidth - w - 8))}px`;
        m.style.top = `${r.bottom + 4 + h > innerHeight - 8 ? Math.max(8, r.top - 4 - h) : r.bottom + 4}px`;
        menu = { el: m, btn };
        btn.setAttribute("aria-expanded", "true");
        m.querySelector<HTMLButtonElement>("button:not(:disabled)")?.focus();
    }
    function moveFromMenu(btn: HTMLButtonElement, moving: HTMLElement[], toEnd: boolean): void {
        const item = itemOf(btn);
        if (!item || !moving[0]) return;
        const o = origin(item);
        refocusing = true;
        rearrange(() => {
            const others = items().filter((e) => !moving.includes(e));
            if (toEnd) others.at(-1)?.after(...moving);
            else others[0]?.before(...moving);
        });
        btn.focus({ preventScroll: true });
        refocusing = false;
        item.scrollIntoView({ block: "nearest", behavior: still() ? "auto" : "smooth" });
        const where = toEnd ? "the end" : "the start";
        announce(moving.length > 1 ? `${moving.length} moved to ${where}.` : `${opts.label(item)} moved to ${place(item)}.`);
        changed(o);
    }
    const onMenuOutside = (e: PointerEvent): void => {
        if (menu && !(e.target instanceof Node && (menu.el.contains(e.target) || menu.btn.contains(e.target)))) closeMenu();
    };
    const onViewport = (): void => closeMenu();

    // ── Dragging with a pointer ────────────────────────────────────────
    interface Press {
        item: HTMLElement;
        id: number;
        touch: boolean;
        x0: number;
        y0: number;
        x: number;
        y: number;
        /** Ctrl or ⌘, and Shift, held at the press. */
        add: boolean;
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
        closeMenu();
        const { item } = p;
        if (!selection.has(item)) {
            if (p.add) setSelection([...selected(), item]);
            else selectOnly(item);
        }
        const moving = selected();
        const carried = moving.filter((e) => e !== item);
        const all = items();
        const r = item.getBoundingClientRect();
        // The copy that follows the pointer. In the list, so the list's
        // styles reach it; out of its flow (fixed), so it takes no place.
        const ghost = item.cloneNode(true) as HTMLElement;
        for (const n of [ghost, ...ghost.querySelectorAll("[id]")]) n.removeAttribute("id");
        ghost.removeAttribute("tabindex");
        ghost.setAttribute("aria-hidden", "true");
        ghost.inert = true;
        ghost.classList.add("reorder-ghost");
        if (moving.length > 1) {
            const badge = el("span", { className: "reorder-count" }, String(moving.length));
            ghost.append(badge);
        }
        Object.assign(ghost.style, { left: `${r.left}px`, top: `${r.top}px`, width: `${r.width}px`, height: `${r.height}px` });
        list.append(ghost);
        const o = origin(item);
        item.classList.add("reorder-placeholder");
        list.classList.add("reorder-dragging");
        // The rest of the selection gathers into the one place being moved.
        if (carried.length) rearrange(() => carried.forEach((e) => e.classList.add("reorder-carried")));
        measure();
        drag = {
            ...o,
            id: p.id,
            ghost,
            x0: p.x0,
            y0: p.y0,
            x: p.x,
            y: p.y,
            cx: r.left + r.width / 2 - p.x0,
            cy: r.top + r.height / 2 - p.y0,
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

    function follow(): void {
        if (drag) drag.ghost.style.translate = `${drag.x - drag.x0}px ${drag.y - drag.y0}px`;
    }

    /**
     * Opens the item's place where it is being dragged. In a grid, as
     * soon as the middle of the dragged item is over another item, it
     * takes that one's place and the others slide aside, so covers never
     * sit on top of each other. In a column, it goes next to the nearest
     * other item, on the side of its middle the pointer is.
     */
    function reposition(): void {
        if (!drag) return;
        const { item, grid } = drag;
        // A grid goes by the middle of the dragged item, a column by the
        // pointer (rows differ in height, so a middle can be far from it).
        const x = drag.x + scrollX + (grid ? drag.cx : 0);
        const y = drag.y + scrollY + (grid ? drag.cy : 0);
        // A finger at rest still wavers a pixel or two: on the line between
        // two places that would swap the item back and forth.
        if (drag.moved && Math.hypot(x - drag.moved.x, y - drag.moved.y) < SETTLE) return;
        const cur = drag;
        const move = (change: () => void): void => {
            cur.moved = { x, y };
            rearrange(change);
        };
        const inside = (b: Box): boolean => x >= b.l && x <= b.r && y >= b.t && y <= b.b;
        const own = layout.get(item);
        if (own && inside(own)) return;
        // Past the last other item (right of it on its line, or below it):
        // the end. Nearest alone would swing between the item above a gap
        // in a grid's last row and the one beside it, as each move changes
        // which is nearer.
        const others = [...layout.keys()].filter((e) => e !== item);
        const last = others.at(-1);
        const end = last && layout.get(last);
        if (last && end && y > end.t && (y > end.b || (grid && x > end.r))) {
            if (last.nextElementSibling !== item) move(() => last.after(item));
            return;
        }
        if (grid) {
            // Take the place of the item under the middle; in the gaps
            // between items, stay put. Items in a grid are the same size, so
            // after the move the middle is over the item's own place again.
            const under = others.find((e) => inside(layout.get(e)!));
            if (!under) return;
            const later = item.compareDocumentPosition(under) & Node.DOCUMENT_POSITION_FOLLOWING;
            move(() => (later ? under.after(item) : under.before(item)));
            return;
        }
        let near: HTMLElement | null = null;
        let best = Infinity;
        for (const [e, b] of layout) {
            if (e === item) continue;
            const dx = Math.max(b.l - x, 0, x - b.r);
            const dy = Math.max(b.t - y, 0, y - b.b);
            const d = dx * dx + dy * dy;
            if (d < best) {
                best = d;
                near = e;
            }
        }
        const b = near && layout.get(near);
        if (!near || !b) return;
        const after = y > (b.t + b.b) / 2;
        if (after ? near.nextElementSibling === item : near.previousElementSibling === item) return;
        const target = near;
        move(() => (after ? target.after(item) : target.before(item)));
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
        });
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
        if (keep) changed(d);
    }

    const onDown = (e: PointerEvent): void => {
        if (press || drag || held || !e.isPrimary || (e.pointerType === "mouse" && e.button !== 0)) return;
        const item = itemOf(e.target);
        const control = e.target instanceof Element ? e.target.closest(CONTROLS) : null;
        if (!item || (control && item.contains(control))) return;
        const touch = e.pointerType !== "mouse" && e.pointerType !== "pen";
        press = {
            item,
            id: e.pointerId,
            touch,
            x0: e.clientX,
            y0: e.clientY,
            x: e.clientX,
            y: e.clientY,
            add: e.ctrlKey || e.metaKey,
            run: e.shiftKey,
            timer: undefined,
        };
        if (touch) {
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
            // A finger on a selected item drags at once; on another, a
            // swipe before the hold is over scrolls the page.
            if (press.touch && !selection.has(press.item)) {
                if (d > TOUCH_SLOP) endPress();
            } else if (d > (press.touch ? TOUCH_SLOP : MOUSE_SLOP)) lift(press);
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
        if (p.touch || p.add) toggle(p.item);
        else if (p.run) selectRun(p.item);
        else selectOnly(p.item);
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
        if (drag || (press && selection.has(press.item))) e.preventDefault();
    };
    const onContextMenu = (e: Event): void => {
        if (press || drag) e.preventDefault();
    };
    const onNativeDrag = (e: DragEvent): void => e.preventDefault();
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
        closeMenu();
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
            if (e.key === " " || e.key === "Enter") {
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

    const onClick = (e: MouseEvent): void => {
        const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>(".reorder-more") : null;
        const item = itemOf(btn);
        if (!btn || !item) return;
        e.preventDefault();
        if (menu?.btn === btn) closeMenu();
        else openMenu(btn, item);
    };

    list.addEventListener("pointerdown", onDown);
    list.addEventListener("click", onClick);
    list.addEventListener("keydown", onKey);
    list.addEventListener("focusout", onFocusOut);
    list.addEventListener("touchmove", onTouchMove, { passive: false });
    list.addEventListener("contextmenu", onContextMenu);
    list.addEventListener("dragstart", onNativeDrag);
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
    window.addEventListener("pointercancel", onUp);
    window.addEventListener("keydown", onEscape, true);
    window.addEventListener("pointerdown", onMenuOutside, true);
    window.addEventListener("scroll", onViewport, { passive: true });
    window.addEventListener("resize", onViewport);

    return {
        stop(): void {
            endPress();
            if (drag) drop(true);
            if (held) put(true);
            closeMenu();
            setSelection([]);
            list.removeEventListener("pointerdown", onDown);
            list.removeEventListener("click", onClick);
            list.removeEventListener("keydown", onKey);
            list.removeEventListener("focusout", onFocusOut);
            list.removeEventListener("touchmove", onTouchMove);
            list.removeEventListener("contextmenu", onContextMenu);
            list.removeEventListener("dragstart", onNativeDrag);
            window.removeEventListener("pointermove", onMove);
            window.removeEventListener("pointerup", onUp);
            window.removeEventListener("pointercancel", onUp);
            window.removeEventListener("keydown", onEscape, true);
            window.removeEventListener("pointerdown", onMenuOutside, true);
            window.removeEventListener("scroll", onViewport);
            window.removeEventListener("resize", onViewport);
            list.classList.remove("reordering");
            for (const c of list.querySelectorAll(".reorder-grip, .reorder-more")) c.remove();
            for (const [e, name] of added) e.removeAttribute(name);
            added.length = 0;
        },
    };
}
