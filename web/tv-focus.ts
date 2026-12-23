// Which control an arrow key leads to in TV mode (tv.ts): places on screen
// and what's inside what, so it can be tested without a browser
// (web-tests/tv-focus.test.ts).
//
// Up and down go a line at a time and never pass one over, wherever along
// the line its controls are. What's nearest on screen isn't enough to tell
// the next line: beside a row there may be a column with lines of its own.
// So the page's structure decides. The focus goes on within the innermost
// part (a list, a section, a column) that has more that way, and only then
// leaves it for the next one.

export type Dir = "left" | "right" | "up" | "down";

/** A control's place on screen (a DOMRect will do). */
export interface Box {
    left: number;
    top: number;
    right: number;
    bottom: number;
}

/** A control: where it is, and the parts it's in, outermost first, itself last. */
export interface Stop<T> {
    item: T;
    box: Box;
    path: readonly unknown[];
}

/** Edges may overlap this much (px) and still count as beside each other. */
const SLACK = 4;
/** Of a wide control (a search box), only its start says which column it's in. */
const WIDE = 160;

/** The space between two spans, 0 when they overlap. */
const gap = (a0: number, a1: number, b0: number, b1: number): number => Math.max(0, b0 - a1, a0 - b1);
const middle = (b: Box): number => (b.top + b.bottom) / 2;

/** The column a control is in: up and down keep to it, line after line, until something moves sideways. */
export const columnOf = (b: Box): number => b.left + Math.min(b.right - b.left, WIDE) / 2;

/** How many of the outermost parts two controls share. */
function shared(a: readonly unknown[], b: readonly unknown[]): number {
    let n = 0;
    while (n < a.length && n < b.length && a[n] === b[n]) n++;
    return n;
}

interface Part<T> {
    box: Box;
    stops: Stop<T>[];
}

/** The parts the stops are in at a depth, each as big as its stops together. */
function partsAt<T>(stops: readonly Stop<T>[], depth: number): Map<unknown, Part<T>> {
    const parts = new Map<unknown, Part<T>>();
    for (const s of stops) {
        const key = s.path[depth] ?? s;
        const p = parts.get(key);
        if (!p) parts.set(key, { box: { left: s.box.left, top: s.box.top, right: s.box.right, bottom: s.box.bottom }, stops: [s] });
        else {
            p.box.left = Math.min(p.box.left, s.box.left);
            p.box.top = Math.min(p.box.top, s.box.top);
            p.box.right = Math.max(p.box.right, s.box.right);
            p.box.bottom = Math.max(p.box.bottom, s.box.bottom);
            p.stops.push(s);
        }
    }
    return parts;
}

/** Whether two are at about the same height: a line, or columns side by side. */
const sameHeight = (a: Box, b: Box): boolean =>
    Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > Math.min(a.bottom - a.top, b.bottom - b.top) / 2;

/**
 * Of those ahead, the ones in the innermost part that from is in too, and
 * how deep that is. Not those in a column beside from's own, which only
 * start higher or end lower than it: they're reached sideways.
 */
function closest<T>(from: Stop<T>, ahead: readonly Stop<T>[], all: readonly Stop<T>[]): { stops: Stop<T>[]; depth: number } {
    const byDepth: Stop<T>[][] = [];
    for (const s of ahead) (byDepth[shared(from.path, s.path)] ??= []).push(s);
    for (let depth = byDepth.length - 1; depth >= 0; depth--) {
        if (!byDepth[depth]) continue;
        const parts = partsAt([from, ...all.filter((s) => shared(from.path, s.path) >= depth)], depth);
        const { box: mine, stops: column } = parts.get(from.path[depth] ?? from)!;
        const stops = byDepth[depth]!.filter((s) => {
            const theirs = parts.get(s.path[depth] ?? s)!.box;
            // A control by itself (the popup's ✕) isn't a column.
            return column.length === 1 || gap(mine.left, mine.right, theirs.left, theirs.right) === 0 || !sameHeight(mine, theirs);
        });
        if (stops.length) return { stops, depth };
    }
    return { stops: [], depth: 0 };
}

/**
 * The control up or down from here, in the next line, nearest to the column;
 * undefined when there's none that way.
 */
export function nextLine<T>(from: Stop<T>, stops: readonly Stop<T>[], dir: "up" | "down", column: number): T | undefined {
    const down = dir === "down";
    const isAhead = (of: Box, b: Box): boolean => (down ? b.top >= of.bottom - SLACK : b.bottom <= of.top + SLACK);
    const ahead = stops.filter((s) => isAhead(from.box, s.box));
    let { stops: left, depth } = closest(from, ahead, stops);
    // Into the next part, then the next part of that, down to one control.
    for (; left.length > 1; depth++) {
        const all = [...partsAt(left, depth).values()];
        if (all.length === 1) continue;
        const first = all.reduce((a, b) => ((down ? b.box.top < a.box.top : b.box.bottom > a.box.bottom) ? b : a));
        // What's beside it is the same line, or a column that starts in it.
        const line = all.filter((p) => p === first || sameHeight(p.box, first.box));
        const off = (p: Part<T>): number => gap(column, column, p.box.left, p.box.right) + Math.abs(columnOf(p.box) - column) * 0.001;
        left = line.reduce((a, b) => (off(b) < off(a) ? b : a)).stops;
    }
    const to = left[0];
    if (!to) return undefined;
    // The structure doesn't always follow the screen (the popup's cover is
    // drawn between two controls it isn't beside in the page): nothing right
    // between the two is passed over.
    const between = ahead.filter(
        (s) =>
            isAhead(s.box, to.box) &&
            gap(Math.max(from.box.left, to.box.left), Math.min(from.box.right, to.box.right), s.box.left, s.box.right) === 0,
    );
    const next = between.length ? between.reduce((a, b) => ((down ? b.box.top < a.box.top : b.box.bottom > a.box.bottom) ? b : a)) : to;
    return next.item;
}

/**
 * The control to the left or right: the nearest at the same height, so the
 * end of a row is an end. Failing that, one in a column beside the part this
 * one is in (the popup's two halves), where lines needn't match: the nearest
 * in height. boxOf says how much room a part takes, controls or not.
 */
export function beside<T>(from: Stop<T>, stops: readonly Stop<T>[], dir: "left" | "right", boxOf: (part: unknown) => Box): T | undefined {
    const right = dir === "right";
    const away = (b: Box): number => (right ? b.left - from.box.right : from.box.left - b.right);
    const height = middle(from.box);
    let best: Stop<T> | undefined;
    let least = Infinity;
    const ahead = stops.filter((s) => away(s.box) >= -SLACK);
    for (const s of ahead) {
        if (gap(from.box.top, from.box.bottom, s.box.top, s.box.bottom) > 0) continue;
        const d = Math.max(0, away(s.box)) + Math.abs(middle(s.box) - height) * 0.1;
        if (d < least) [best, least] = [s, d];
    }
    if (best) return best.item;
    const level = (s: Stop<T>): boolean => {
        const n = shared(from.path, s.path);
        const mine = from.path[n];
        const theirs = s.path[n];
        if (mine === undefined || theirs === undefined) return false;
        const a = boxOf(mine);
        const b = boxOf(theirs);
        return (right ? b.left >= a.right - SLACK : b.right <= a.left + SLACK) && height >= b.top && height <= b.bottom;
    };
    for (const s of ahead) {
        const d = gap(from.box.top, from.box.bottom, s.box.top, s.box.bottom) + Math.max(0, away(s.box)) * 0.1;
        if (d < least && level(s)) [best, least] = [s, d];
    }
    return best?.item;
}
