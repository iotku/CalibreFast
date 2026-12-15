/**
 * Chrome-aware viewport following for the PDF reader (web/reader-pdf-tts.ts).
 *
 * Keeps an entire highlighted sentence inside the unobstructed viewport with
 * extra wiggle room for text/image layer misalignment and reading comfort,
 * while accounting for visible reader chrome (top bar, bottom bar, floating
 * TTS bar, and open sidebar).
 */

export interface Rect {
    top: number;
    bottom: number;
    left: number;
    right: number;
}

export interface Insets {
    top: number;
    bottom: number;
    left: number;
    right: number;
}

export interface ScrollOptions {
    /** Scroll container rect in viewport coordinates. */
    viewport: Rect;
    /** Bounding rect of the full highlighted sentence in viewport coordinates. */
    target: Rect;
    /** Space currently occupied by visible reader chrome on each edge. */
    chrome: Insets;
    /** Which axes actually overflow and can scroll. */
    overflow: { x: boolean; y: boolean };
    /** Optional vertical wiggle room override (px). */
    wiggleY?: number;
    /** Optional horizontal wiggle room override (px). */
    wiggleX?: number;
}

export interface ScrollDelta {
    dx: number;
    dy: number;
    padX: number;
    padY: number;
}

/** Bounding box enclosing all non-empty rects, or null if none. */
export function unionRect(rects: readonly Rect[]): Rect | null {
    let top = Infinity;
    let bottom = -Infinity;
    let left = Infinity;
    let right = -Infinity;
    let any = false;
    for (const r of rects) {
        if (r.right <= r.left && r.bottom <= r.top) continue;
        top = Math.min(top, r.top);
        bottom = Math.max(bottom, r.bottom);
        left = Math.min(left, r.left);
        right = Math.max(right, r.right);
        any = true;
    }
    return any ? { top, bottom, left, right } : null;
}

/** Adaptive wiggle room along one axis: at least minPad, up to 25% of safeSize. */
function axisPad(safeSize: number, minPad: number, ratio: number): number {
    if (safeSize <= 0) return 0;
    return Math.min(Math.max(minPad, Math.round(safeSize * ratio)), Math.floor(safeSize * 0.25));
}

/**
 * Minimal scroll delta along one axis to bring [targetStart, targetEnd] into
 * [viewStart + pad, viewEnd - pad]. Positive scrolls forward (down/right).
 */
function computeAxisDelta(viewStart: number, viewEnd: number, targetStart: number, targetEnd: number, pad: number): number {
    const safeSize = Math.max(0, viewEnd - viewStart);
    if (safeSize <= 0) return 0;
    const targetSize = Math.max(0, targetEnd - targetStart);

    // Sentence is taller/wider than the entire unobstructed viewport: align its leading edge.
    if (targetSize > safeSize) {
        const smallPad = Math.min(16, Math.floor(safeSize * 0.08));
        return targetStart - (viewStart + smallPad);
    }

    // Shrink wiggle room if needed so the entire sentence still fits cleanly.
    const effPad = Math.min(pad, Math.floor((safeSize - targetSize) / 2));
    const bandStart = viewStart + effPad;
    const bandEnd = viewEnd - effPad;

    if (targetStart >= bandStart && targetEnd <= bandEnd) return 0;
    if (targetEnd > bandEnd) return targetEnd - bandEnd;
    if (targetStart < bandStart) return targetStart - bandStart;
    return 0;
}

/**
 * Computes the scroll offset (dx, dy) needed to show the entire target rect
 * inside the chrome-free viewport with wiggle room.
 */
export function computeScrollDelta(opts: ScrollOptions): ScrollDelta {
    const safeTop = opts.viewport.top + opts.chrome.top;
    const safeBottom = opts.viewport.bottom - opts.chrome.bottom;
    const safeLeft = opts.viewport.left + opts.chrome.left;
    const safeRight = opts.viewport.right - opts.chrome.right;

    const padY = opts.wiggleY ?? axisPad(safeBottom - safeTop, 36, 0.12);
    const padX = opts.wiggleX ?? axisPad(safeRight - safeLeft, 24, 0.08);

    const dy = opts.overflow.y ? computeAxisDelta(safeTop, safeBottom, opts.target.top, opts.target.bottom, padY) : 0;
    const dx = opts.overflow.x ? computeAxisDelta(safeLeft, safeRight, opts.target.left, opts.target.right, padX) : 0;

    return { dx, dy, padX, padY };
}

/** Measures space currently occupied by visible reader bars, TTS menu, and sidebar. */
export function measureReaderChrome(doc: Document = document): Insets {
    const barsHidden = doc.body.classList.contains("bars-hidden");
    let top = 0;
    let bottom = 0;
    let right = 0;

    const topBar = doc.querySelector<HTMLElement>(".r-bar.r-top");
    if (topBar && !topBar.inert) {
        const handleH = topBar.querySelector<HTMLElement>(".r-handle")?.offsetHeight ?? 0;
        if (!barsHidden) {
            top = topBar.offsetHeight + handleH;
        } else {
            top = Math.max(0, topBar.getBoundingClientRect().bottom) + (topBar.classList.contains("r-out") ? handleH : 0);
        }
    }

    const bottomBar = doc.querySelector<HTMLElement>(".r-bar.r-bottom");
    if (bottomBar && !bottomBar.inert) {
        const hangs = [...bottomBar.querySelectorAll<HTMLElement>(".r-hang:not([hidden])")];
        const handleH = bottomBar.querySelector<HTMLElement>(".r-handle")?.offsetHeight ?? 0;
        if (!barsHidden) {
            let hangH = 0;
            for (const h of hangs) hangH = Math.max(hangH, -h.offsetTop);
            bottom = bottomBar.offsetHeight + Math.max(hangH, handleH);
        } else {
            let highestTop = bottomBar.getBoundingClientRect().top;
            for (const h of hangs) highestTop = Math.min(highestTop, h.getBoundingClientRect().top);
            const winH = doc.defaultView?.innerHeight ?? 0;
            bottom = Math.max(0, winH - highestTop);
        }
    }

    const sidebar = doc.getElementById("toc-sidebar");
    if (sidebar && sidebar.classList.contains("open")) {
        const winW = doc.defaultView?.innerWidth ?? 0;
        if (sidebar.offsetWidth > 0 && (winW === 0 || sidebar.offsetWidth < winW * 0.8)) {
            right = sidebar.offsetWidth;
        }
    }

    return { top, bottom, left: 0, right };
}

/** Clears any bottom scroll clearance added for the reader's bottom chrome. */
export function clearScrollPadding(container: HTMLElement | null): void {
    container?.style.removeProperty("--pdf-scroll-pad-bottom");
}

/**
 * Scrolls `container` so all `marks` of the active sentence are visible inside
 * the unobstructed viewport with wiggle room. Also updates bottom scroll
 * clearance when zoomed vertically with bottom chrome visible.
 */
export function scrollSentenceIntoView(container: HTMLElement, marks: Iterable<Element>, overflow: { x: boolean; y: boolean }): void {
    const rects: Rect[] = [];
    for (const el of marks) {
        const r = el.getBoundingClientRect();
        rects.push({ top: r.top, bottom: r.bottom, left: r.left, right: r.right });
    }
    const target = unionRect(rects);
    if (!target) return;

    const doc = container.ownerDocument;
    const chrome = measureReaderChrome(doc);
    const vp = container.getBoundingClientRect();
    const { dx, dy, padY } = computeScrollDelta({
        viewport: { top: vp.top, bottom: vp.bottom, left: vp.left, right: vp.right },
        target,
        chrome,
        overflow,
    });

    if (overflow.y && chrome.bottom > 0) {
        container.style.setProperty("--pdf-scroll-pad-bottom", `${Math.ceil(chrome.bottom + padY)}px`);
    } else {
        clearScrollPadding(container);
    }

    if (Math.abs(dx) < 1 && Math.abs(dy) < 1) return;
    const reduceMotion = doc.defaultView?.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
    container.scrollBy({ left: dx, top: dy, behavior: reduceMotion ? "instant" : "smooth" });
}
