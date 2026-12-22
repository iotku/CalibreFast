/**
 * The mouse wheel turning pages, for every reader. A mouse wheel sends one
 * event per notch, so every notch turns one and spinning it scrubs through
 * the book. A trackpad (or a Magic Mouse) sends a steady stream for one
 * swipe, momentum included: that turns one page, and another every 350ms if
 * the stream goes on.
 *
 * Times come from this page's clock, not e.timeStamp: each chapter of an EPUB
 * is its own document with its own clock, starting again at 0 when it loads,
 * so its timestamps can't be compared with the page's or the last chapter's.
 */

/** Which way the wheel went, when it turns a page. sideways: mostly across, not down. */
export interface WheelTurn {
    dir: 1 | -1;
    sideways: boolean;
}

/** Give it every wheel event that may turn a page; null: this one doesn't. */
export function createWheelTurner(): (e: WheelEvent) => WheelTurn | null {
    let lastAt = -Infinity; // the previous wheel event
    let turnAt = -Infinity; // the previous turn
    return (e) => {
        const now = performance.now();
        const gap = now - lastAt;
        lastAt = now;
        const sideways = Math.abs(e.deltaX) > Math.abs(e.deltaY);
        const d = sideways ? e.deltaX : e.deltaY;
        // Tiny pixel deltas are a resting finger on a trackpad. (A slow notch
        // on a Mac mouse is ~4px, sometimes 3.99, so the line is well below.)
        if (d === 0 || (e.deltaMode === WheelEvent.DOM_DELTA_PIXEL && Math.abs(d) < 1.5)) return null;
        const sinceTurn = now - turnAt;
        // A trackpad stream comes every frame (8–16ms); a pause this long
        // starts a new gesture, or is the next notch of a wheel (a Mac's
        // wheelDelta isn't in steps of 120 when it accelerates).
        const newGesture = gap > 50;
        // A wheel notch: line/page deltas (Firefox), or the legacy wheelDelta in
        // steps of 120 (Chromium, Safari), set apart from the events around it.
        const legacy = (e as WheelEvent & { wheelDeltaY?: number }).wheelDeltaY;
        const notch = e.deltaMode !== WheelEvent.DOM_DELTA_PIXEL || (gap > 30 && e.deltaX === 0 && !!legacy && legacy % 120 === 0);
        if (!newGesture && !notch && sinceTurn < 350) return null;
        if (sinceTurn < 40) return null; // a wheel spun freely: no faster than the pages can follow
        turnAt = now;
        return { dir: d > 0 ? 1 : -1, sideways };
    };
}
