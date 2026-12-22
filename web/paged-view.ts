/**
 * Shows a document of fixed pages one page (or two, side by side) at a time,
 * at any zoom: the PDF reader (pdf-view.ts) and the comic reader
 * (comic-view.ts) are this with their own pages.
 *
 * Each page is a box sized in CSS pixels (`scale` = CSS pixels per unit of
 * the page: a PDF point, an image pixel). What fills it is the page's own
 * (a PageSource's Page): a canvas, a picture. Whatever it puts inside is
 * placed in percentages, so a zoom only changes the box.
 *
 * The PDF reader's scrolling layout is the same interface over the same
 * pages in one long strip: scroll-view.ts.
 *
 * While a zoom gesture is under way only CSS sizes change (pictures
 * stretch); pages draw again when it settles.
 */

const SETTLE_MS = 140;

export type ZoomMode = "page" | "width" | "custom";

export interface ViewLayout {
    dual: boolean;
    /** Right-to-left: in a spread the first page is on the right. */
    rtl: boolean;
    /** Dual: page 1 (the cover) stands alone, so later spreads are 2–3, 4–5, … */
    coverAlone: boolean;
    zoom: ZoomMode;
    /** The scale for zoom "custom". */
    scale: number;
}

/** A point of the spread, as fractions of it, and where on screen it should be. */
export interface Anchor {
    /** In a strip (scroll-view.ts): the page fx and fy are fractions of. */
    page?: number;
    fx: number;
    fy: number;
    x: number;
    y: number;
}

export interface PagePoint {
    page: number;
    /** In the page's units from its top left. */
    x: number;
    y: number;
}

/** A point of a page to bring to the window's top left corner, as near as scrolling allows. */
export interface PagePlace {
    /** In the page's units from its top left. Without x the page keeps its usual side. */
    x?: number;
    y: number;
    /** CSS pixels to leave above and beside it. */
    pad?: { x: number; y: number };
}

/** Drawing under way (a pdf.js RenderTask is one). */
export interface Drawing {
    promise: Promise<unknown>;
    cancel(): void;
}

export interface PagedView {
    readonly container: HTMLElement;
    readonly numPages: number;
    /** All the pages are in one strip that scrolls (scroll-view.ts). */
    readonly scrolls: boolean;
    /** Pages on screen (last === first for a single page). In a strip: the one being read. */
    readonly first: number;
    readonly last: number;
    readonly scale: number;
    /** Whether the spread is wider or taller than the window. */
    overflows(): { x: boolean; y: boolean };
    /** Shows the spread that holds a page, from its top, or scrolled to a place on the page. */
    show(page: number, at?: PagePlace): Promise<void>;
    /** The point at the window's top left, to come back to; null when the spread fits the window. */
    place(): PagePoint | null;
    /** The page just before (-1) or after (1) the spread shown (or on its way), or null at either end. */
    neighbour(dir: 1 | -1): number | null;
    setLayout(layout: ViewLayout): Promise<void>;
    fitScale(mode: "page" | "width"): number;
    anchorAt(x: number, y: number): Anchor;
    /** Zooms, keeping the anchor's point where it says. Pages draw again once changes stop. */
    setScale(scale: number, anchor?: Anchor): void;
    /** The page and point under a screen position. */
    pointAt(x: number, y: number): PagePoint | null;
    /** Draws a region of a page (in its units, from its top left) to fill a canvas. */
    renderRegion(page: number, region: { x: number; y: number; w: number; h: number }, canvas: HTMLCanvasElement): Drawing | null;
    /** The element of a page on screen (annotations are drawn into it). */
    pageElement(page: number): HTMLElement | null;
    pageSize(page: number): { w: number; h: number } | null;
    /** The pages that have an element now: the spread, or in a strip those near the window. */
    pages(): number[];
    /** Takes the view off the container for good. Returns the place it was at, for the view after it. */
    close(): { page: number; at?: PagePlace };
}

/** What a page can ask of the view. */
export interface ViewContext {
    readonly container: HTMLElement;
    /** The scale now (it changes while a page draws). */
    scale(): number;
    /** Whether a page is (still) the one on screen for its number. */
    isShown(page: Page): boolean;
}

/** One showing of a page: made by the source for each spread it's in. */
export interface Page {
    readonly num: number;
    /** Size in the page's units. */
    readonly w: number;
    readonly h: number;
    /** The page's box: the view sizes it, the page fills it. */
    readonly el: HTMLDivElement;
    /**
     * Draws the page for the current scale, keeping what it shows until the
     * new picture is ready. Before the page is first shown (the old spread
     * stays until this is done) and each time zooming or scrolling settles.
     */
    draw(): Promise<void>;
    /** After draw, once on screen: what depends on the part in the window. */
    refine?(): Promise<void>;
    /** First on screen (PDF: its text and links). */
    shown?(): void;
    /** Its box was resized for a scale. */
    resized?(scale: number): void;
    renderRegion(region: { x: number; y: number; w: number; h: number }, canvas: HTMLCanvasElement): Drawing | null;
    /** In a strip: out of the window but kept. Drops what only suits the part on screen. */
    rest?(): void;
    /** Off screen for good: stop anything under way. forget: and free the memory it holds (a strip passes many pages). */
    discard(forget?: boolean): void;
}

export interface PageSource {
    readonly numPages: number;
    /** The pages shown together with `page`, in reading order (it among them). */
    spread(page: number, layout: ViewLayout): Promise<number[]>;
    page(num: number, ctx: ViewContext): Promise<Page>;
    /** The page after a spread just shown: have it ready by the time it's asked for. */
    prefetch?(num: number): void;
}

export interface PagedViewOptions {
    container: HTMLElement;
    source: PageSource;
    layout: ViewLayout;
    maxScale: number;
    /** Classes of the element holding a spread. */
    spreadClass: string;
    /** A spread is on screen (a PDF's text and links may still be loading). byHand: scrolled there, in a strip. */
    onShown(first: number, last: number, byHand?: boolean): void;
    /** The reader zoomed by hand: the scale to remember. */
    onZoom(scale: number): void;
}

/**
 * The pages of a spread by page number alone: pairs from page 1 (or 2–3,
 * 4–5, … with the cover alone), a single page when not dual.
 */
export function pairSpread(page: number, numPages: number, layout: ViewLayout): number[] {
    if (!layout.dual) return [page];
    const offset = layout.coverAlone ? 0 : 1; // pairs start on even pages, or odd
    if (layout.coverAlone && page === 1) return [1];
    const start = page - ((page + offset) % 2);
    return start + 1 <= numPages ? [start, start + 1] : [start];
}

export function createPagedView(opts: PagedViewOptions): PagedView {
    const { container, source } = opts;
    let layout = opts.layout;
    let scale = layout.scale;
    let views: Page[] = [];
    let first = 1;
    let showing = 0; // counts show() calls: a newer one abandons the older
    /** The pages on their way to the screen: turning on goes from these. */
    let coming: number[] | null = null;

    const spread = document.createElement("div");
    spread.className = opts.spreadClass;
    container.replaceChildren(spread);

    const dpr = (): number => window.devicePixelRatio || 1;
    const ctx: ViewContext = { container, scale: () => scale, isShown: (p) => views.includes(p) };

    function fitScale(mode: "page" | "width", of: Page[] = views): number {
        if (!of.length) return scale;
        const gap = 4 * (of.length - 1);
        const w = of.reduce((sum, v) => sum + v.w, 0);
        const h = Math.max(...of.map((v) => v.h));
        // The whole box: a scrollbar from the zoom being left mustn't shrink the fit.
        const byWidth = (container.offsetWidth - gap) / w;
        return mode === "width" ? byWidth : Math.min(byWidth, container.offsetHeight / h);
    }
    /**
     * Zooming out stops once the whole spread is on screen: any further would
     * only shrink it, showing nothing more.
     */
    const clampScale = (s: number, of: Page[] = views): number => Math.max(Math.min(opts.maxScale, s), fitScale("page", of));
    /** The scale the layout asks for: a fit, or the one set by hand (within its limits). */
    function layoutScale(of: Page[] = views): number {
        // Zoomed all the way out is fitting the page, and stays so as the window or the pages change.
        if (layout.zoom === "custom" && of.length && scale <= fitScale("page", of)) layout = { ...layout, zoom: "page" };
        return layout.zoom === "custom" ? clampScale(scale, of) : fitScale(layout.zoom, of);
    }

    /** Page boxes at the current scale, on whole device pixels so canvases map 1:1. */
    function syncOverflow(): void {
        container.classList.toggle("pdf-overflows-y", spread.offsetHeight > container.clientHeight + 1);
    }

    function applyScale(of: Page[] = views): void {
        const r = dpr();
        for (const v of of) {
            v.el.style.width = `${Math.round(v.w * scale * r) / r}px`;
            v.el.style.height = `${Math.round(v.h * scale * r) / r}px`;
            v.resized?.(scale);
        }
        if (of === views) syncOverflow();
    }

    let settleTimer: ReturnType<typeof setTimeout> | undefined;
    /** Draws again at the current scale once zooming or scrolling has stopped. */
    function settleSoon(): void {
        clearTimeout(settleTimer);
        settleTimer = setTimeout(() => {
            for (const v of views) void v.draw().then(() => v.refine?.());
        }, SETTLE_MS);
    }
    const closed = new AbortController();
    container.addEventListener("scroll", settleSoon, { passive: true, signal: closed.signal });

    const discard = (old: Page[]): void => old.forEach((v) => v.discard());

    /** The box of the page at the window's top left, and that point of the page. */
    function place(): PagePoint | null {
        const c = container.getBoundingClientRect();
        if (spread.offsetWidth <= container.clientWidth + 1 && spread.offsetHeight <= container.clientHeight + 1) return null;
        for (const v of views) {
            const r = v.el.getBoundingClientRect();
            if (r.right <= c.left + 1 || r.bottom <= c.top || !r.width || !r.height) continue;
            return { page: v.num, x: (Math.max(0, c.left - r.left) / r.width) * v.w, y: (Math.max(0, c.top - r.top) / r.height) * v.h };
        }
        return null;
    }

    function scrollToPlace(page: number, at: PagePlace): void {
        const v = views.find((p) => p.num === page);
        if (!v) return;
        const r = v.el.getBoundingClientRect();
        const c = container.getBoundingClientRect();
        container.scrollTop += r.top + (at.y / v.h) * r.height - c.top - (at.pad?.y ?? 0);
        if (at.x !== undefined) container.scrollLeft += r.left + (at.x / v.w) * r.width - c.left - (at.pad?.x ?? 0);
    }

    async function show(page: number, at?: PagePlace): Promise<void> {
        const run = ++showing;
        page = Math.min(source.numPages, Math.max(1, page));
        coming = [page];
        try {
            await showRun(run, page, at);
        } finally {
            if (run === showing) coming = null;
        }
    }

    async function showRun(run: number, page: number, at?: PagePlace): Promise<void> {
        const nums = await source.spread(page, layout);
        if (run !== showing) return;
        coming = nums;
        const next = await Promise.all(nums.map((n) => source.page(n, ctx)));
        if (run !== showing) {
            discard(next);
            return;
        }
        for (const v of next) v.el.dataset.page = String(v.num);
        scale = layoutScale(next);
        applyScale(next);
        // The old spread stays until the new one has its picture.
        await Promise.all(next.map((v) => v.draw()));
        if (run !== showing) {
            discard(next);
            return;
        }
        // Zoomed (or the window resized) while it was drawn: the old spread took that, not this one.
        const drawnAt = scale;
        scale = layoutScale(next);
        applyScale(next);
        if (scale !== drawnAt) settleSoon();
        discard(views);
        views = next;
        first = nums[0] ?? 1;
        spread.classList.toggle("rtl", layout.rtl);
        spread.replaceChildren(...next.map((v) => v.el));
        syncOverflow();
        container.scrollTop = 0;
        // Reading starts at the leading edge: the right, for right-to-left.
        container.scrollLeft = layout.rtl ? container.scrollWidth : 0;
        if (at) scrollToPlace(page, at);
        coming = null;
        for (const v of next) {
            v.shown?.();
            void v.refine?.();
        }
        const last = next[next.length - 1]?.num ?? first;
        opts.onShown(first, last);
        if (last + 1 <= source.numPages) source.prefetch?.(last + 1);
    }

    function anchorAt(x: number, y: number): Anchor {
        const r = spread.getBoundingClientRect();
        return { fx: r.width ? (x - r.left) / r.width : 0.5, fy: r.height ? (y - r.top) / r.height : 0.5, x, y };
    }

    function setScale(next: number, anchor?: Anchor): void {
        next = clampScale(next);
        if (next === scale) return;
        const c = container.getBoundingClientRect();
        const a = anchor ?? anchorAt(c.left + c.width / 2, c.top + c.height / 2);
        scale = next;
        layout = { ...layout, zoom: "custom", scale };
        layoutScale(); // at the limit, it's a fit again
        applyScale();
        // Scroll so the anchored point is back under the fingers (or pointer).
        const r = spread.getBoundingClientRect();
        container.scrollLeft += r.left + a.fx * r.width - a.x;
        container.scrollTop += r.top + a.fy * r.height - a.y;
        settleSoon();
        opts.onZoom(scale);
    }

    /** The scale the layout asks for, with the same place at the top of the window. */
    function rescale(): void {
        const at = place();
        scale = layoutScale();
        applyScale();
        if (at) scrollToPlace(at.page, at);
    }

    // The window changed size: fit again.
    let lastSize = "";
    const resized = new ResizeObserver(() => {
        const size = `${container.clientWidth}x${container.clientHeight}`;
        const before = lastSize;
        lastSize = size;
        if (before === "" || size === before || !views.length) return;
        // A scale set by hand stays, unless the window grew past it.
        rescale();
        settleSoon();
    });
    resized.observe(container);

    const viewOf = (page: number): Page | undefined => views.find((v) => v.num === page);

    return {
        container,
        numPages: source.numPages,
        scrolls: false,
        get first() {
            return first;
        },
        get last() {
            return views[views.length - 1]?.num ?? first;
        },
        get scale() {
            return scale;
        },
        overflows: () => ({
            x: spread.offsetWidth > container.clientWidth + 1,
            y: spread.offsetHeight > container.clientHeight + 1,
        }),
        show,
        place,
        neighbour(dir) {
            const nums = coming ?? (views.length ? views.map((v) => v.num) : [first]);
            const to = dir > 0 ? Math.max(...nums) + 1 : Math.min(...nums) - 1;
            return to < 1 || to > source.numPages ? null : to;
        },
        async setLayout(next) {
            const respread = next.dual !== layout.dual || next.rtl !== layout.rtl || next.coverAlone !== layout.coverAlone;
            layout = next;
            if (next.zoom === "custom") scale = next.scale;
            if (respread || !views.length) {
                // The same place, unless another page is on its way.
                const at = coming ? null : place();
                await show(coming?.[0] ?? at?.page ?? first, at ?? undefined);
                return;
            }
            rescale();
            settleSoon();
        },
        fitScale: (mode) => fitScale(mode),
        anchorAt,
        setScale,
        pointAt(x, y) {
            for (const v of views) {
                const r = v.el.getBoundingClientRect();
                if (x >= r.left && x < r.right && y >= r.top && y < r.bottom) {
                    return { page: v.num, x: ((x - r.left) / r.width) * v.w, y: ((y - r.top) / r.height) * v.h };
                }
            }
            return null;
        },
        renderRegion: (page, region, canvas) => viewOf(page)?.renderRegion(region, canvas) ?? null,
        pageElement: (page) => viewOf(page)?.el ?? null,
        pageSize(page) {
            const v = viewOf(page);
            return v ? { w: v.w, h: v.h } : null;
        },
        pages: () => views.map((v) => v.num),
        close() {
            const at = coming ? null : place();
            const page = coming?.[0] ?? at?.page ?? first;
            showing++; // whatever is on its way is dropped
            closed.abort();
            resized.disconnect();
            clearTimeout(settleTimer);
            discard(views);
            views = [];
            spread.remove();
            container.classList.remove("pdf-overflows-y");
            return { page, at: at ?? undefined };
        },
    };
}
