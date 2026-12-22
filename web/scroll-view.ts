/**
 * Shows a document of fixed pages as one vertical strip, scrolled by the
 * browser: the PDF reader's scrolling layout. The same interface as the paged
 * view (paged-view.ts), over the same pages (a PageSource).
 *
 * Every page has a place in the strip from the start, but only those near the
 * window have an element, and only those are read and drawn:
 *   - a page not read yet is taken to be the usual size. When its real size
 *     turns out different, what's on screen stays where it is (keep);
 *   - a page wider than the usual one is shrunk to its width, so one fold-out
 *     doesn't make the whole strip scroll sideways;
 *   - pages in the window are drawn first, then those around it, one at a
 *     time. Pages flung past are never read, and far ones are dropped, with
 *     the canvases of those kept bounded in all (MAX_CANVAS_AREA).
 */

import type { Anchor, Page, PagedView, PagedViewOptions, PagePlace, PagePoint } from "./paged-view.js";

const SETTLE_MS = 140;
/** CSS pixels between two pages. */
const GAP = 8;
/** Windows above and below the one on screen: pages that near are drawn ahead, and dropped once this far. */
const AHEAD = 1;
const KEPT = 2;
/** Canvas pixels in all for the pages out of the window (iOS gives a page a few hundred MB, at 4 bytes each). */
const MAX_CANVAS_AREA = 32_000_000;
/** Browsers stop laying out a box around 17.9 million pixels tall (Firefox; the others go further). */
const MAX_STRIP = 17_000_000;
/** Scrolling faster than this (windows a second) goes past pages without reading them. */
const FLUNG = 6;
const FLUNG_WAIT_MS = 80;

export interface ScrollViewOptions extends PagedViewOptions {
    /** The largest canvas a page is drawn on, in canvas pixels. */
    maxPageArea: number;
    /** Another page is the one being read, while the strip still moves (onShown follows once it stops). */
    onPassing(page: number): void;
    /** A page got its element. */
    onPage(page: number): void;
}

interface Size {
    w: number;
    h: number;
}

/** A page near the window: a blank box, then the page itself once it's read. */
interface Slot {
    readonly num: number;
    el: HTMLElement;
    page: Page | null;
    loading: Promise<void> | null;
    /** The scale it's being drawn at (0: it isn't), and the one it was last drawn at (0: never). */
    drawing: number;
    drawn: number;
    /** Counts its drawings: a newer one replaces the older. */
    run: number;
    work: Promise<void> | null;
    shown: boolean;
    gone: boolean;
}

export function createScrollView(opts: ScrollViewOptions): PagedView {
    const { container, source } = opts;
    const count = source.numPages;
    let layout = opts.layout;
    let scale = layout.scale;
    /** Until begin: nothing is laid out. */
    let usual: Size | null = null;
    const sizes = new Array<Size | undefined>(count + 1); // by page number, once read
    /** Each page's top in the strip, in CSS pixels; [count + 1] is where another would start. */
    const tops = new Float64Array(count + 2);
    const slots = new Map<number, Slot>();
    let isClosed = false;

    const strip = document.createElement("div");
    strip.className = "pdf-strip";
    container.replaceChildren(strip);
    container.classList.add("pdf-scrolls");

    const dpr = (): number => window.devicePixelRatio || 1;

    // ---- where everything is --------------------------------------------------

    const sizeOf = (num: number): Size => sizes[num] ?? usual ?? { w: 1, h: 1 };
    /** How much a page is shrunk to be no wider than the usual one. */
    const shrink = (num: number): number => Math.min(1, (usual?.w ?? 1) / sizeOf(num).w);
    const pageScale = (num: number): number => scale * shrink(num);
    /** Whole device pixels, so canvases map 1:1; down, so a page fitted to the width never overflows it. */
    const snap = (n: number): number => {
        const r = dpr();
        return Math.floor(n * r + 0.01) / r;
    };
    const widthOf = (num: number): number => snap(sizeOf(num).w * pageScale(num));
    const heightOf = (num: number): number => snap(sizeOf(num).h * pageScale(num));
    let stripW = 0;
    let stripH = 0;
    /** The strip's height at scale 1, without the gaps. */
    let points = 0;
    const leftOf = (num: number): number => snap((stripW - widthOf(num)) / 2);

    function placeSlot(s: Slot): void {
        s.el.style.top = `${tops[s.num]}px`;
        s.el.style.left = `${leftOf(s.num)}px`;
        s.el.style.width = `${widthOf(s.num)}px`;
        s.el.style.height = `${heightOf(s.num)}px`;
        s.page?.resized?.(pageScale(s.num));
    }

    function arrange(): void {
        if (!usual) return;
        let y = 0;
        points = 0;
        for (let n = 1; n <= count; n++) {
            tops[n] = y;
            y += heightOf(n) + GAP;
            points += sizeOf(n).h * shrink(n);
        }
        tops[count + 1] = y;
        stripH = y - GAP;
        stripW = Math.max(container.clientWidth, snap(usual.w * scale));
        strip.style.width = `${stripW}px`;
        strip.style.height = `${stripH}px`;
        container.classList.toggle("pdf-overflows-y", stripH > container.clientHeight + 1);
        for (const s of slots.values()) placeSlot(s);
    }

    /** The window's top in the strip (a strip shorter than the window is centred in it). */
    const windowTop = (): number => container.scrollTop - strip.offsetTop;

    /** The page at a height in the strip (or the gap under it). */
    function pageAt(y: number): number {
        let lo = 1;
        let hi = count;
        while (lo < hi) {
            const mid = (lo + hi + 1) >> 1;
            if ((tops[mid] ?? 0) <= y) lo = mid;
            else hi = mid - 1;
        }
        return lo;
    }

    // ---- scrolling to places --------------------------------------------------

    /**
     * The page gone to, until the reader scrolls away. It counts as the page
     * being read even where the strip's end keeps it from the window's top,
     * and is put back in its place when sizes change.
     */
    let pin: { page: number; at?: PagePlace; top: number } | null = null;
    /** The scroll position last set here: any other is the reader's doing. */
    let ownTop = 0;
    let byHand = false;

    function setTop(y: number): void {
        const top = Math.max(0, y);
        if (Math.abs(container.scrollTop - top) > 0.5) container.scrollTop = top;
        ownTop = container.scrollTop;
        lastTop = ownTop;
    }

    function goToPin(): void {
        if (!pin) return;
        const { page, at } = pin;
        const s = pageScale(page);
        setTop(strip.offsetTop + (tops[page] ?? 0) + (at ? at.y * s - (at.pad?.y ?? 0) : 0));
        if (at?.x !== undefined) container.scrollLeft = strip.offsetLeft + leftOf(page) + at.x * s - (at.pad?.x ?? 0);
        pin.top = ownTop;
    }

    /** Changes sizes or the scale without moving what's on screen. */
    function keep(change: () => void): void {
        if (!usual) return change();
        const top = windowTop();
        const height = container.clientHeight;
        // Hold on to a page whose own size is known, so it isn't the one changing.
        let ref = pageAt(top);
        for (let n = ref; n <= count && (tops[n] ?? 0) < top + height; n++) {
            if (sizes[n] && (tops[n] ?? 0) + heightOf(n) > top) {
                ref = n;
                break;
            }
        }
        const y = Math.max(top, tops[ref] ?? 0);
        const down = (y - (tops[ref] ?? 0)) / (heightOf(ref) || 1);
        const across = stripW ? (container.scrollLeft + container.clientWidth / 2) / stripW : 0.5;
        const wide = stripW;
        change();
        arrange();
        if (stripW !== wide) container.scrollLeft = across * stripW - container.clientWidth / 2;
        if (pin) goToPin();
        else setTop(strip.offsetTop + (tops[ref] ?? 0) + down * heightOf(ref) - (y - top));
    }

    /** The page being read: the one gone to, else the one that fills most of the window. */
    function current(): number {
        if (!usual) return pin?.page ?? 1;
        if (pin) return pin.page;
        const top = windowTop();
        const bottom = top + container.clientHeight;
        // The ends, however short their pages are.
        if (top <= 0) return 1;
        if (bottom >= stripH - 1) return count;
        let best = pageAt(top);
        let most = 0;
        for (let n = best; n <= count && (tops[n] ?? 0) < bottom; n++) {
            const seen = Math.min(bottom, (tops[n] ?? 0) + heightOf(n)) - Math.max(top, tops[n] ?? 0);
            if (seen > most + 1) {
                most = seen;
                best = n;
            }
        }
        return best;
    }

    // ---- zoom -------------------------------------------------------------------

    function fitScale(mode: "page" | "width"): number {
        if (!usual) return scale;
        const byWidth = container.clientWidth / usual.w;
        return mode === "width" ? byWidth : Math.min(byWidth, container.offsetHeight / usual.h);
    }
    function clampScale(s: number): number {
        const most = points > 0 ? Math.min(opts.maxScale, MAX_STRIP / points) : opts.maxScale;
        return Math.min(most, Math.max(s, fitScale("page")));
    }
    /** The scale the layout asks for: a fit, or the one set by hand (within its limits). */
    function layoutScale(): number {
        // Zoomed all the way out is fitting the page, and stays so as the window changes.
        if (layout.zoom === "custom" && usual && scale <= fitScale("page")) layout = { ...layout, zoom: "page" };
        return clampScale(layout.zoom === "custom" ? scale : fitScale(layout.zoom));
    }

    /** The point under a screen position, as fractions of the page it's on or beside. */
    function anchorAt(x: number, y: number): Anchor {
        const r = strip.getBoundingClientRect();
        const page = pageAt(y - r.top);
        return {
            page,
            fx: (x - r.left - leftOf(page)) / (widthOf(page) || 1),
            fy: (y - r.top - (tops[page] ?? 0)) / (heightOf(page) || 1),
            x,
            y,
        };
    }

    /** A zoom is under way: pages that have a picture stretch it until it stops. */
    let zooming = false;

    function setScale(next: number, anchor?: Anchor): void {
        if (!usual) return;
        next = clampScale(next);
        if (next === scale) return;
        const c = container.getBoundingClientRect();
        const a = anchor ?? anchorAt(c.left + container.clientWidth / 2, c.top + container.clientHeight / 2);
        const page = a.page ?? current();
        scale = next;
        layout = { ...layout, zoom: "custom", scale };
        layoutScale(); // at the limit, it's a fit again
        pin = null;
        zooming = true;
        arrange();
        // Scroll so the anchored point is back under the fingers (or pointer).
        const r = strip.getBoundingClientRect();
        container.scrollLeft += r.left + leftOf(page) + a.fx * widthOf(page) - a.x;
        setTop(container.scrollTop + r.top + (tops[page] ?? 0) + a.fy * heightOf(page) - a.y);
        update();
        settleSoon();
        opts.onZoom(scale);
    }

    /** The scale the layout asks for, with the same place in the window. */
    function rescale(): void {
        keep(() => (scale = layoutScale()));
        update();
        settleSoon();
    }

    // ---- the pages near the window ------------------------------------------------

    /** How far a page is from the window, in CSS pixels; 0 when any of it is inside. */
    function distance(num: number, top: number): number {
        const y = tops[num] ?? 0;
        return Math.max(0, y - (top + container.clientHeight), top - (y + heightOf(num)));
    }

    function addSlot(num: number): Slot {
        const el = document.createElement("div");
        el.className = "pdf-page";
        const s: Slot = { num, el, page: null, loading: null, drawing: 0, drawn: 0, run: 0, work: null, shown: false, gone: false };
        // In reading order, for selecting across pages and for screen readers.
        let after: Slot | null = null;
        for (const o of slots.values()) if (o.num > num && (!after || o.num < after.num)) after = o;
        strip.insertBefore(el, after?.el ?? null);
        slots.set(num, s);
        placeSlot(s);
        return s;
    }
    function dropSlot(s: Slot): void {
        s.gone = true;
        slots.delete(s.num);
        s.page?.discard(true);
        s.el.remove();
    }

    /** Reads a page and puts it in its box. */
    function load(s: Slot): Promise<void> {
        s.loading ??= source
            .page(s.num, { container, scale: () => pageScale(s.num), isShown: (p) => slots.get(s.num)?.page === p })
            .then((page) => {
                if (s.gone) {
                    page.discard(true);
                    return;
                }
                page.el.dataset.page = String(s.num);
                s.page = page;
                s.el.replaceWith(page.el);
                s.el = page.el;
                const was = sizeOf(s.num);
                if (usual && (was.w !== page.w || was.h !== page.h)) keep(() => (sizes[s.num] = { w: page.w, h: page.h }));
                else sizes[s.num] = { w: page.w, h: page.h };
                if (!usual) return; // begin lays it out
                placeSlot(s);
                opts.onPage(s.num);
            })
            .catch((e: unknown) => console.error(e));
        return s.loading;
    }

    async function draw(s: Slot): Promise<void> {
        const run = ++s.run;
        s.drawing = scale;
        await load(s);
        if (s.gone || run !== s.run) return;
        const at = scale; // it may have changed while the page was read
        s.drawing = at;
        await s.page?.draw();
        if (s.gone || run !== s.run) return;
        s.drawing = 0;
        s.drawn = at;
        if (!s.shown) {
            s.shown = true;
            s.page?.shown?.();
        }
        if (!zooming && at === scale && distance(s.num, windowTop()) === 0) void s.page?.refine?.();
        pump();
    }

    let flungTimer: ReturnType<typeof setTimeout> | undefined;
    /** Starts the next drawings: all of the window's pages, and once they're done the nearest other. */
    function pump(): void {
        clearTimeout(flungTimer);
        if (isClosed || !usual) return;
        if (speed > FLUNG) {
            // Going past. If no more scrolling comes, this is where it stopped.
            flungTimer = setTimeout(() => {
                speed = 0;
                pump();
            }, FLUNG_WAIT_MS);
            return;
        }
        const top = windowTop();
        const near = [...slots.values()].map((s) => ({ s, d: distance(s.num, top) })).sort((a, b) => a.d - b.d);
        let busy = false;
        for (const { s, d } of near) {
            const wants = s.drawn !== scale && s.drawing !== scale && !(zooming && (s.drawn || s.drawing));
            if (wants && (d === 0 || !busy)) s.work = draw(s);
            if (s.drawing) busy = true;
        }
    }

    /** Gives the pages near the window their boxes and drops the far ones. */
    function update(): void {
        if (isClosed || !usual) return;
        const top = windowTop();
        const height = container.clientHeight;
        const r = dpr();
        const near: { num: number; d: number }[] = [];
        const from = pageAt(Math.max(0, top - KEPT * height));
        for (let n = from; n <= count && (tops[n] ?? 0) < top + (1 + KEPT) * height; n++) near.push({ num: n, d: distance(n, top) });
        near.sort((a, b) => a.d - b.d);
        const wanted = new Set<number>();
        let area = 0;
        for (const { num, d } of near) {
            if (d > 0) {
                if (d > AHEAD * height && !slots.has(num)) continue;
                area += Math.min(opts.maxPageArea, widthOf(num) * heightOf(num) * r * r);
                if (area > MAX_CANVAS_AREA) break;
            }
            wanted.add(num);
        }
        for (const s of [...slots.values()]) if (!wanted.has(s.num)) dropSlot(s);
        for (const num of wanted) if (!slots.has(num)) addSlot(num);
        pump();
        const now = current();
        if (now !== passing) {
            passing = now;
            opts.onPassing(now);
        }
    }

    // ---- scrolling --------------------------------------------------------------

    let lastTop = 0;
    let lastAt = 0;
    /** Windows a second, now. */
    let speed = 0;
    let frame = 0;
    /** The page last told of with onPassing, and with onShown. */
    let passing = 0;
    let reported = 0;

    let settleTimer: ReturnType<typeof setTimeout> | undefined;
    /** Once zooming or scrolling has stopped: pages are drawn for where they are now, and the reader hears the page. */
    function settleSoon(): void {
        clearTimeout(settleTimer);
        settleTimer = setTimeout(() => {
            zooming = false;
            speed = 0;
            pump();
            const top = windowTop();
            for (const s of slots.values()) {
                if (distance(s.num, top) > 0) s.page?.rest?.();
                else if (s.drawn === scale) void s.page?.refine?.();
            }
            if (!arriving && current() !== reported) report();
        }, SETTLE_MS);
    }
    function report(): void {
        const page = current();
        const hand = byHand;
        byHand = false;
        passing = page;
        reported = page;
        opts.onShown(page, page, hand);
    }

    const closed = new AbortController();
    container.addEventListener(
        "scroll",
        () => {
            const top = container.scrollTop;
            const now = performance.now();
            speed = Math.abs(top - lastTop) / (container.clientHeight || 1) / (Math.max(8, now - lastAt) / 1000);
            lastTop = top;
            lastAt = now;
            if (Math.abs(top - ownTop) > 2) {
                byHand = true;
                pin = null;
                ownTop = NaN; // until it's set again
            } else if (Number.isNaN(ownTop)) byHand = true;
            if (!frame) {
                frame = requestAnimationFrame(() => {
                    frame = 0;
                    update();
                });
            }
            settleSoon();
        },
        { passive: true, signal: closed.signal },
    );

    // Left while still scrolling: the place isn't lost.
    window.addEventListener("pagehide", () => usual && arriving === null && current() !== reported && report(), { signal: closed.signal });

    // The window changed size: fit again.
    let lastSize = "";
    const resized = new ResizeObserver(() => {
        const size = `${container.clientWidth}x${container.clientHeight}`;
        const before = lastSize;
        lastSize = size;
        if (before === "" || size === before || !usual) return;
        rescale();
    });
    resized.observe(container);

    // ---- showing a page -----------------------------------------------------------

    let showing = 0; // counts show() calls: a newer one abandons the older
    let arriving: number | null = null;

    let beginning: Promise<void> | null = null;
    /** Reads the first page to show and takes it as the usual size: or the second page, as a cover is often its own. */
    async function begin(page: number): Promise<void> {
        const first = addSlot(page);
        const next = page === 1 && count > 1 ? addSlot(2) : null;
        await Promise.all([load(first), next && load(next)]);
        if (isClosed) return;
        usual = sizes[next?.num ?? page] ?? sizes[page] ?? { w: 612, h: 792 };
        arrange(); // for the limits
        scale = layoutScale();
        arrange();
        for (const s of slots.values()) if (s.page) opts.onPage(s.num);
    }

    async function show(page: number, at?: PagePlace): Promise<void> {
        const run = ++showing;
        page = Math.min(count, Math.max(1, page));
        arriving = page;
        try {
            await (usual ? null : (beginning ??= begin(page)));
            if (run !== showing) return;
            pin = { page, at, top: 0 };
            goToPin();
            speed = 0;
            byHand = false;
            update();
            const s = slots.get(page);
            if (!s) return;
            await load(s); // its real size may move it: keep puts it back
            if (run !== showing) return;
            report();
            await s.work;
        } finally {
            if (run === showing) arriving = null;
        }
    }

    function place(): PagePoint | null {
        if (!usual || (stripH <= container.clientHeight + 1 && stripW <= container.clientWidth + 1)) return null;
        const top = Math.max(0, windowTop());
        let page = pageAt(top);
        if (page < count && top >= (tops[page] ?? 0) + heightOf(page)) page++; // in the gap
        const s = pageScale(page);
        return { page, x: Math.max(0, container.scrollLeft - leftOf(page)) / s, y: Math.max(0, top - (tops[page] ?? 0)) / s };
    }

    const loaded = (num: number): Page | null => slots.get(num)?.page ?? null;

    return {
        container,
        numPages: count,
        scrolls: true,
        get first() {
            return current();
        },
        get last() {
            return current();
        },
        get scale() {
            return scale;
        },
        overflows: () => ({ x: stripW > container.clientWidth + 1, y: stripH > container.clientHeight + 1 }),
        show,
        place,
        neighbour(dir) {
            const to = (arriving ?? current()) + dir;
            return to < 1 || to > count ? null : to;
        },
        setLayout(next) {
            layout = next;
            if (next.zoom === "custom") scale = next.scale;
            if (usual) rescale();
            return Promise.resolve();
        },
        fitScale,
        anchorAt,
        setScale,
        pointAt(x, y) {
            for (const s of slots.values()) {
                if (!s.page) continue;
                const r = s.el.getBoundingClientRect();
                if (x >= r.left && x < r.right && y >= r.top && y < r.bottom) {
                    return { page: s.num, x: ((x - r.left) / r.width) * s.page.w, y: ((y - r.top) / r.height) * s.page.h };
                }
            }
            return null;
        },
        renderRegion: (page, region, canvas) => loaded(page)?.renderRegion(region, canvas) ?? null,
        pageElement: (page) => loaded(page)?.el ?? null,
        pageSize(page) {
            const p = loaded(page);
            return p ? { w: p.w, h: p.h } : null;
        },
        pages: () => [...slots.values()].filter((s) => s.page).map((s) => s.num).sort((a, b) => a - b),
        close() {
            const page = arriving ?? current();
            // The place in the page being read; the page before it may still be at the window's top.
            const at = arriving === null ? place() : null;
            isClosed = true;
            showing++;
            closed.abort();
            resized.disconnect();
            clearTimeout(settleTimer);
            clearTimeout(flungTimer);
            cancelAnimationFrame(frame);
            for (const s of [...slots.values()]) dropSlot(s);
            strip.remove();
            container.classList.remove("pdf-scrolls", "pdf-overflows-y");
            return { page, at: at?.page === page ? at : undefined };
        },
    };
}
