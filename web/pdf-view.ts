/**
 * Shows a PDF one page (or two, side by side) at a time, or all of it in one
 * strip that scrolls, sharp at any zoom: the pages of the paged view
 * (paged-view.ts) and of the strip (scroll-view.ts), which do layout and zoom.
 *
 * Each page's box (`scale` = CSS pixels per PDF point) holds:
 *   - a base canvas: the whole page at scale × devicePixelRatio, so one
 *     canvas pixel is one screen pixel. Past MAX_BASE_AREA the base stays at
 *     the largest size that fits and is stretched;
 *   - a detail canvas, only then: the part of the page on screen at full
 *     resolution, drawn again when scrolling or zooming settles. Its size is
 *     bounded by the window, not the zoom;
 *   - pdf.js's text layer (transparent, selectable text) and the links.
 *     Both are placed in percentages, so zooming never rebuilds them.
 */

import { createPagedView, pairSpread, type Page, type PagedView, type PageSource, type ViewContext, type ViewLayout } from "./paged-view.js";
import { isLightCanvas } from "./pdf-filter.js";
import { createScrollView } from "./scroll-view.js";

export type { Anchor, PagePoint, ViewLayout, ZoomMode } from "./paged-view.js";
export type PdfView = PagedView;

/** Canvas pixels per page before the detail canvas takes over (iOS allows 16.7M per canvas). */
const MAX_BASE_AREA = 8_000_000;
const MAX_DETAIL_AREA = 14_000_000;
/** 100% is the page's printed size at CSS's 96 pixels an inch. */
export const ACTUAL_SIZE = 96 / 72;
const MAX_SCALE = ACTUAL_SIZE * 10;

export interface PdfViewOptions {
    container: HTMLElement;
    pdf: PdfJS.Document;
    lib: PdfJS.Lib;
    layout: ViewLayout;
    /** All the pages in one strip, scrolled, rather than a spread at a time. */
    scrolls: boolean;
    /** A spread is on screen (its text and links may still be loading). byHand: the reader scrolled there. */
    onShown(first: number, last: number, byHand?: boolean): void;
    /** Scrolling: another page is the one being read, while the strip still moves. */
    onPassing(page: number): void;
    /** Scrolling: a page got its element (highlights are drawn into it). */
    onPage(page: number): void;
    /** The reader zoomed by hand: the scale to remember. */
    onZoom(scale: number): void;
    /** A link to a place in the document was clicked. */
    onDest(dest: PdfJS.Dest): void;
}

/** Rendering that was cancelled isn't an error. */
const ignoreCancel = (e: unknown): void => {
    if ((e as { name?: string } | null)?.name !== "RenderingCancelledException") console.error(e);
};

const dpr = (): number => window.devicePixelRatio || 1;

export function createPdfView(opts: PdfViewOptions): PdfView {
    const { pdf, lib } = opts;
    /** The size of the last page read, for one that can't be. */
    let usual = { w: 612, h: 792 };
    const view = {
        container: opts.container,
        layout: opts.layout,
        maxScale: MAX_SCALE,
        spreadClass: "pdf-spread",
        onShown: opts.onShown,
        onZoom: opts.onZoom,
        source: {
            numPages: pdf.numPages,
            spread: (page, layout) => Promise.resolve(pairSpread(page, pdf.numPages, layout)),
            async page(num, ctx) {
                try {
                    const page = pdfPage(num, await pdf.getPage(num), ctx, lib, opts.onDest);
                    usual = { w: page.w, h: page.h };
                    return page;
                } catch (e) {
                    console.warn(`PDF page ${num}:`, e);
                    return brokenPage(num, usual);
                }
            },
            prefetch(num) {
                void pdf.getPage(num).catch(() => {});
            },
        } satisfies PageSource,
    };
    if (!opts.scrolls) return createPagedView(view);
    return createScrollView({ ...view, maxPageArea: MAX_BASE_AREA, onPassing: opts.onPassing, onPage: opts.onPage });
}

const brokenText = (num: number): string => `Page ${num} couldn't be shown. It may be damaged, or the connection was lost.`;

/** In place of a page that can't be read, so the pages around it can still be turned to. */
function brokenPage(num: number, { w, h }: { w: number; h: number }): Page {
    const el = document.createElement("div");
    el.className = "pdf-page page-broken";
    el.textContent = brokenText(num);
    return { num, w, h, el, draw: () => Promise.resolve(), renderRegion: () => null, discard() {} };
}

function pdfPage(num: number, page: PdfJS.Page, ctx: ViewContext, lib: PdfJS.Lib, onDest: (dest: PdfJS.Dest) => void): Page {
    const { container } = ctx;
    const size = page.getViewport({ scale: 1 });
    const w = size.width;
    const h = size.height;
    const el = document.createElement("div");
    el.className = "pdf-page";
    let base = document.createElement("canvas");
    base.className = "pdf-base";
    el.append(base);
    /** Canvas pixels per point the base was drawn at (0: not yet). */
    let baseScale = 0;
    let baseTask: PdfJS.RenderTask | null = null;
    let detail: HTMLCanvasElement | null = null;
    /** What the detail canvas covers, in CSS pixels of the page at detailScale. */
    let detailRect: { x0: number; y0: number; x1: number; y1: number } | null = null;
    let detailScale = 0;
    let detailTask: PdfJS.RenderTask | null = null;
    let textLayer: PdfJS.TextLayer | null = null;

    /** Draws the whole page at the current scale (or as large as allowed). */
    async function renderBase(): Promise<void> {
        const want = ctx.scale() * dpr();
        const s = Math.min(want, Math.sqrt(MAX_BASE_AREA / (w * h)));
        if (Math.abs(baseScale - s) < s * 0.001) return;
        baseTask?.cancel();
        // Draw off screen and swap, so the old picture stays until the new one is ready.
        const canvas = document.createElement("canvas");
        canvas.className = "pdf-base";
        canvas.width = Math.round(w * s);
        canvas.height = Math.round(h * s);
        const c2d = canvas.getContext("2d", { alpha: false });
        if (!c2d) return;
        const viewport = page.getViewport({ scale: s });
        const task = page.render({
            canvasContext: c2d,
            viewport,
            // The canvas is a whole number of pixels; the viewport rarely is.
            transform: [canvas.width / viewport.width, 0, 0, canvas.height / viewport.height, 0, 0],
        });
        baseTask = task;
        try {
            await task.promise;
        } catch (e) {
            ignoreCancel(e);
            // Nothing drawn yet, and it won't be: a blank page would look like the book's own.
            if ((e as { name?: string } | null)?.name !== "RenderingCancelledException" && !baseScale && !el.querySelector(".page-broken")) {
                const note = document.createElement("div");
                note.className = "page-broken page-broken--over";
                note.textContent = brokenText(num);
                base.after(note);
            }
            return;
        } finally {
            if (baseTask === task) baseTask = null;
        }
        el.querySelector(".page-broken")?.remove();
        if (el.dataset.pdfLight === undefined) el.dataset.pdfLight = isLightCanvas(canvas) ? "1" : "0";
        base.replaceWith(canvas);
        base = canvas;
        baseScale = s;
    }

    function dropDetail(): void {
        detailTask?.cancel();
        detailTask = null;
        detail?.remove();
        detail = null;
        detailRect = null;
    }

    /** The part of the page inside the window, in CSS pixels of the page; null when none is. */
    function visiblePart(): { x0: number; y0: number; x1: number; y1: number; rect: DOMRect } | null {
        const rect = el.getBoundingClientRect();
        const c = container.getBoundingClientRect();
        const x0 = Math.max(0, c.left - rect.left);
        const y0 = Math.max(0, c.top - rect.top);
        const x1 = Math.min(rect.width, c.right - rect.left);
        const y1 = Math.min(rect.height, c.bottom - rect.top);
        return x1 > x0 && y1 > y0 ? { x0, y0, x1, y1, rect } : null;
    }

    /** Draws what's on screen at full resolution, when the base canvas couldn't be that large. */
    async function renderDetail(): Promise<void> {
        const r = dpr();
        const scale = ctx.scale();
        if (baseScale >= scale * r * 0.999) {
            dropDetail();
            return;
        }
        const vis = visiblePart();
        if (!vis) return;
        const d = detailRect;
        if (d && detailScale === scale && vis.x0 >= d.x0 && vis.y0 >= d.y0 && vis.x1 <= d.x1 && vis.y1 <= d.y1) return;

        // Some of the surroundings too, so small scrolls don't need a redraw.
        let { x0, y0, x1, y1 } = vis;
        const fits = (mx: number, my: number): boolean => (x1 - x0 + 2 * mx) * (y1 - y0 + 2 * my) * r * r <= MAX_DETAIL_AREA;
        const mx = container.clientWidth / 4;
        const my = container.clientHeight / 4;
        if (fits(mx, my)) {
            x0 = Math.max(0, x0 - mx);
            y0 = Math.max(0, y0 - my);
            x1 = Math.min(vis.rect.width, x1 + mx);
            y1 = Math.min(vis.rect.height, y1 + my);
        }
        // Whole device pixels.
        const px0 = Math.floor(x0 * r);
        const py0 = Math.floor(y0 * r);
        const canvas = document.createElement("canvas");
        canvas.className = "pdf-detail";
        canvas.width = Math.ceil(x1 * r) - px0;
        canvas.height = Math.ceil(y1 * r) - py0;
        const c2d = canvas.getContext("2d", { alpha: false });
        if (!c2d) return;
        detailTask?.cancel();
        const sx = (vis.rect.width * r) / w; // canvas pixels per point, as laid out
        const sy = (vis.rect.height * r) / h;
        const viewport = page.getViewport({ scale: sx });
        const task = page.render({
            canvasContext: c2d,
            viewport,
            transform: [1, 0, 0, sy / sx, -px0, -py0],
        });
        detailTask = task;
        try {
            await task.promise;
        } catch (e) {
            ignoreCancel(e);
            return;
        } finally {
            if (detailTask === task) detailTask = null;
        }
        if (scale !== ctx.scale()) return; // zoomed meanwhile: the next settle draws again
        // In percentages of the page, so it stays in place while a zoom gesture stretches it.
        const pct = (n: number, of: number): string => `${(n / r / of) * 100}%`;
        canvas.style.left = pct(px0, vis.rect.width);
        canvas.style.top = pct(py0, vis.rect.height);
        canvas.style.width = pct(canvas.width, vis.rect.width);
        canvas.style.height = pct(canvas.height, vis.rect.height);
        detail?.remove();
        base.after(canvas);
        detail = canvas;
        detailRect = { x0: px0 / r, y0: py0 / r, x1: (px0 + canvas.width) / r, y1: (py0 + canvas.height) / r };
        detailScale = scale;
    }

    function addText(): void {
        const div = document.createElement("div");
        div.className = "textLayer";
        el.append(div);
        const layer = new lib.TextLayer({ textContentSource: page.streamTextContent(), container: div, viewport: page.getViewport({ scale: 1 }) });
        textLayer = layer;
        layer
            .render()
            .then(() => {
                // While selecting, this covers the page so the selection doesn't
                // jump when the pointer is between lines (as pdf.js's viewer does).
                const end = document.createElement("div");
                end.className = "endOfContent";
                div.append(end);
            })
            .catch(() => {
                /* cancelled with the page */
            });
        div.addEventListener("pointerdown", () => div.classList.add("selecting"));
    }

    async function addLinks(self: Page): Promise<void> {
        let annotations: PdfJS.Annotation[];
        try {
            annotations = await page.getAnnotations();
        } catch {
            return;
        }
        const links = annotations.filter((a) => a.subtype === "Link" && (a.url || a.dest));
        if (!links.length || !ctx.isShown(self)) return;
        const layer = document.createElement("div");
        layer.className = "pdf-links";
        const viewport = page.getViewport({ scale: 1 });
        for (const link of links) {
            const [ax, ay, bx, by] = viewport.convertToViewportRectangle(link.rect) as [number, number, number, number];
            const a = document.createElement("a");
            a.style.left = `${(Math.min(ax, bx) / w) * 100}%`;
            a.style.top = `${(Math.min(ay, by) / h) * 100}%`;
            a.style.width = `${(Math.abs(bx - ax) / w) * 100}%`;
            a.style.height = `${(Math.abs(by - ay) / h) * 100}%`;
            if (link.url) {
                // pdf.js only passes on http(s), mailto, ftp and tel URLs.
                a.href = link.url;
                a.target = "_blank";
                a.rel = "noopener noreferrer";
                a.title = link.url;
            } else {
                a.href = "#";
                a.title = "Go to this place in the document";
                a.addEventListener("click", (e) => {
                    e.preventDefault();
                    onDest(link.dest ?? null);
                });
            }
            layer.append(a);
        }
        el.append(layer);
    }

    const self: Page = {
        num,
        w,
        h,
        el,
        draw: renderBase,
        refine: renderDetail,
        shown() {
            addText();
            void addLinks(self);
        },
        resized(scale) {
            // pdf.js's text layer sizes its text from these.
            const r = dpr();
            el.style.setProperty("--total-scale-factor", String(scale));
            el.style.setProperty("--scale-round-x", `${1 / r}px`);
            el.style.setProperty("--scale-round-y", `${1 / r}px`);
        },
        renderRegion(region, canvas) {
            const c2d = canvas.getContext("2d", { alpha: false });
            if (!c2d) return null;
            const s = canvas.width / region.w;
            return page.render({
                canvasContext: c2d,
                viewport: page.getViewport({ scale: s }),
                transform: [1, 0, 0, canvas.height / region.h / s, -region.x * s, -region.y * (canvas.height / region.h)],
            });
        },
        rest: dropDetail,
        discard(forget = false) {
            baseTask?.cancel();
            detailTask?.cancel();
            textLayer?.cancel();
            if (!forget) return;
            dropDetail();
            base.width = base.height = 0; // Safari keeps a canvas's memory until it's collected
            page.cleanup();
        },
    };
    return self;
}

// While selecting, the text layer covers its page (addText); done on any pointer up.
document.addEventListener("pointerup", () => {
    for (const el of document.querySelectorAll(".textLayer.selecting")) el.classList.remove("selecting");
});
