// Which control an arrow key leads to in TV mode (tv.ts): geometry only, so
// it can be tested without a browser (web-tests/tv-focus.test.ts).

export type Dir = "left" | "right" | "up" | "down";

/** A control's place on screen (a DOMRect will do). */
export interface Box {
    left: number;
    top: number;
    right: number;
    bottom: number;
}

/** Edges may overlap this much (px) and still count as beside each other. */
const SLACK = 4;
/** How much worse a step sideways is than one the way the key points. */
const SIDEWAYS = 3;

/** The space between two spans, 0 when they overlap. */
const gap = (a0: number, a1: number, b0: number, b1: number): number => Math.max(0, b0 - a1, a0 - b1);

/**
 * How far to is from from, going dir: smaller is nearer; null when it isn't
 * that way. Left and right stay in the line (some of the two must be at the
 * same height), so the end of a row is an end. Up and down go to whatever
 * is nearest, preferring what's straight above or below.
 */
export function distance(from: Box, to: Box, dir: Dir): number | null {
    const across = dir === "left" || dir === "right";
    const ahead =
        dir === "right" ? to.left - from.right : dir === "left" ? from.left - to.right : dir === "down" ? to.top - from.bottom : from.top - to.bottom;
    if (ahead < -SLACK) return null;
    const aside = across ? gap(from.top, from.bottom, to.top, to.bottom) : gap(from.left, from.right, to.left, to.right);
    if (across && aside > 0) return null;
    // Among those lined up, the one whose start (or middle, across) is closest.
    const off = across ? Math.abs((to.top + to.bottom - from.top - from.bottom) / 2) : Math.abs(to.left - from.left);
    return Math.max(0, ahead) + aside * SIDEWAYS + off * 0.1;
}

/** The items that way, nearest first. */
export function toward<T>(from: Box, items: readonly { item: T; box: Box }[], dir: Dir): T[] {
    const found: { item: T; d: number }[] = [];
    for (const { item, box } of items) {
        const d = distance(from, box, dir);
        if (d !== null) found.push({ item, d });
    }
    return found.sort((a, b) => a.d - b.d).map((f) => f.item);
}
