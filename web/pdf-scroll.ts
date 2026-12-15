/**
 * Chrome-aware viewport following for the PDF and EPUB readers
 * (web/reader-pdf-tts.ts, web/reader-tts.ts).
 *
 * Keeps an entire highlighted sentence inside the unobstructed viewport with
 * extra wiggle room for reading comfort (and PDF text/image layer alignment),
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
    /**
     * Vertical alignment strategy:
     * - "nearest" (default, PDF): minimal scroll to keep the sentence within the padded safe band.
     * - "center" (EPUB scrolled): center the sentence vertically in the unobstructed viewport.
     */
    alignY?: "nearest" | "center";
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
 * Scroll delta along one axis to position [targetStart, targetEnd] inside
 * [viewStart, viewEnd]. "nearest" makes the minimal move into [viewStart + pad,
 * viewEnd - pad]; "center" centers the target in [viewStart, viewEnd]. Positive
 * scrolls forward (down/right).
 */
function computeAxisDelta(
    viewStart: number,
    viewEnd: number,
    targetStart: number,
    targetEnd: number,
    pad: number,
    align: "nearest" | "center" = "nearest",
): number {
    const safeSize = Math.max(0, viewEnd - viewStart);
    if (safeSize <= 0) return 0;
    const targetSize = Math.max(0, targetEnd - targetStart);

    // Sentence is taller/wider than the entire unobstructed viewport: align its leading edge.
    if (targetSize > safeSize) {
        const smallPad = Math.min(16, Math.floor(safeSize * 0.08));
        return targetStart - (viewStart + smallPad);
    }

    if (align === "center") {
        const viewCenter = (viewStart + viewEnd) / 2;
        const targetCenter = (targetStart + targetEnd) / 2;
        return targetCenter - viewCenter;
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

    const dy = opts.overflow.y ? computeAxisDelta(safeTop, safeBottom, opts.target.top, opts.target.bottom, padY, opts.alignY) : 0;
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

/**
 * Converts window-edge reader chrome insets into the amount each edge of
 * `viewport` is actually overlapped by that chrome. When `viewport` fills the
 * window (PDF), this equals `chrome`; when `viewport` is already inset from
 * the window edges (EPUB), only the portion extending into `viewport` counts.
 */
export function clipChromeToViewport(viewport: Rect, chrome: Insets, winSize: { width: number; height: number }): Insets {
    return {
        top: Math.max(0, chrome.top - viewport.top),
        bottom: Math.max(0, chrome.bottom - Math.max(0, winSize.height - viewport.bottom)),
        left: Math.max(0, chrome.left - viewport.left),
        right: Math.max(0, chrome.right - Math.max(0, winSize.width - viewport.right)),
    };
}

/** Clears any bottom scroll clearance added for the reader's bottom chrome. */
export function clearScrollPadding(container: HTMLElement | null, prop = "--pdf-scroll-pad-bottom"): void {
    container?.style.removeProperty(prop);
}

/**
 * Converts a DOM Range's client rects (including ranges inside a chapter
 * iframe) into host-window viewport coordinates.
 */
export function rangeRectsInViewport(range: Range): Rect[] {
    const doc = range.startContainer.ownerDocument;
    const frame = doc?.defaultView?.frameElement?.getBoundingClientRect();
    const ox = frame?.left ?? 0;
    const oy = frame?.top ?? 0;
    const rects: Rect[] = [];
    for (const r of Array.from(range.getClientRects())) {
        rects.push({ top: oy + r.top, bottom: oy + r.bottom, left: ox + r.left, right: ox + r.right });
    }
    if (!rects.length) {
        const r = range.getBoundingClientRect();
        rects.push({ top: oy + r.top, bottom: oy + r.bottom, left: ox + r.left, right: ox + r.right });
    }
    return rects;
}

export interface ScrollIntoViewOptions {
    /** Which axes actually overflow and can scroll. */
    overflow: { x: boolean; y: boolean };
    /** Vertical alignment strategy (defaults to "nearest"). */
    alignY?: "nearest" | "center";
    /** Element receiving the bottom-clearance CSS custom property (defaults to `container`). */
    padTarget?: HTMLElement;
    /** CSS custom property name for bottom clearance (defaults to "--pdf-scroll-pad-bottom"). */
    padProp?: string;
}

/**
 * Scrolls `container` so all `rects` (in host-window viewport coordinates) of
 * the active sentence are visible inside the unobstructed viewport with wiggle
 * room. Also updates bottom scroll clearance when bottom chrome overlaps
 * `container`. Returns true if `container` was scrolled.
 */
export function scrollRectsIntoView(container: HTMLElement, rects: readonly Rect[], opts: ScrollIntoViewOptions): boolean {
    const target = unionRect(rects);
    if (!target) return false;

    const doc = container.ownerDocument;
    const win = doc.defaultView;
    const vp = container.getBoundingClientRect();
    const viewport: Rect = { top: vp.top, bottom: vp.bottom, left: vp.left, right: vp.right };
    const winSize = { width: win?.innerWidth ?? vp.right, height: win?.innerHeight ?? vp.bottom };
    const chrome = clipChromeToViewport(viewport, measureReaderChrome(doc), winSize);

    const { dx, dy, padY } = computeScrollDelta({
        viewport,
        target,
        chrome,
        overflow: opts.overflow,
        alignY: opts.alignY,
    });

    const padTarget = opts.padTarget ?? container;
    const padProp = opts.padProp ?? "--pdf-scroll-pad-bottom";
    if (opts.overflow.y && chrome.bottom > 0) {
        padTarget.style.setProperty(padProp, `${Math.ceil(chrome.bottom + padY)}px`);
    } else {
        clearScrollPadding(padTarget, padProp);
    }

    const maxY = Math.max(0, container.scrollHeight - container.clientHeight);
    const maxX = Math.max(0, container.scrollWidth - container.clientWidth);
    const effDy = dy > 0 ? Math.min(dy, Math.max(0, maxY - container.scrollTop)) : dy < 0 ? Math.max(dy, -container.scrollTop) : 0;
    const effDx = dx > 0 ? Math.min(dx, Math.max(0, maxX - container.scrollLeft)) : dx < 0 ? Math.max(dx, -container.scrollLeft) : 0;

    if (Math.abs(effDx) < 1 && Math.abs(effDy) < 1) return false;
    const reduceMotion = win?.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
    container.scrollBy({ left: effDx, top: effDy, behavior: reduceMotion ? "instant" : "smooth" });
    return true;
}

/**
 * Scrolls `container` so all `marks` of the active sentence are visible inside
 * the unobstructed viewport with wiggle room. Also updates bottom scroll
 * clearance when zoomed vertically with bottom chrome visible.
 */
export function scrollSentenceIntoView(container: HTMLElement, marks: Iterable<Element>, overflow: { x: boolean; y: boolean }): boolean {
    const rects: Rect[] = [];
    for (const el of marks) {
        const r = el.getBoundingClientRect();
        rects.push({ top: r.top, bottom: r.bottom, left: r.left, right: r.right });
    }
    return scrollRectsIntoView(container, rects, { overflow });
}

/**
 * Scrolls `container` vertically so the full DOM `range` (e.g. a sentence
 * inside an EPUB chapter iframe) is centered inside the unobstructed viewport
 * when scroll space allows. Returns true if `container` was scrolled.
 */
export function scrollRangeIntoView(
    container: HTMLElement,
    range: Range,
    opts: { padTarget?: HTMLElement; padProp?: string; alignY?: "nearest" | "center" } = {},
): boolean {
    return scrollRectsIntoView(container, rangeRectsInViewport(range), {
        overflow: { x: false, y: true },
        alignY: opts.alignY ?? "center",
        padTarget: opts.padTarget ?? container,
        padProp: opts.padProp ?? "--epub-scroll-pad-bottom",
    });
}
