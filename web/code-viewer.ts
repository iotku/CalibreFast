/**
 * Wide code blocks in EPUB chapters.
 *
 * In the pages layout each page is a CSS column, and a <pre> wider than its
 * column spills into the next one, over that page's text. contentCss
 * (reader.ts) clips every <pre> to its column instead (overflow-x: clip, which
 * still splits a long block across pages), and markWide() flags the ones
 * that lost something, so they get a fade at the cut edge. A tap on one
 * opens it here, unwrapped, to pan (native scrolling) and zoom (pinch,
 * ctrl+wheel, +/-, or the buttons).
 *
 * Only the block's text (textContent) comes into this page, never the
 * book's nodes or markup.
 */
import { byId } from "./dom.js";

/** Set on a chapter's <pre> that is wider than its column. */
export const WIDE_ATTR = "data-cf-wide";

/** Flags (or unflags) each <pre> in a chapter by whether it is clipped. */
export function markWide(doc: Document): void {
    for (const pre of doc.querySelectorAll("pre")) {
        pre.toggleAttribute(WIDE_ATTR, pre.scrollWidth > pre.clientWidth + 1);
    }
}

const MIN = 0.5;
const MAX = 4;
const STEP = 1.25;

export interface CodeViewer {
    open(text: string): void;
    isOpen(): boolean;
}

export function setupCodeViewer(): CodeViewer {
    const dialog = byId("code-viewer", HTMLDialogElement);
    const scroller = byId("code-viewer-scroll");
    const pre = byId("code-viewer-text");
    const label = byId("code-viewer-zoom");
    // Kept between opens: the next listing is likely the same kind.
    let zoom = 1;

    /** Zooms to `z`, keeping the content point under (x, y) (in the scroller's box) where it is. */
    const setZoom = (z: number, x = scroller.clientWidth / 2, y = scroller.clientHeight / 2): void => {
        z = Math.min(MAX, Math.max(MIN, z));
        const r = z / zoom;
        const left = (scroller.scrollLeft + x) * r - x;
        const top = (scroller.scrollTop + y) * r - y;
        zoom = z;
        scroller.style.setProperty("--code-zoom", String(z));
        label.textContent = `${Math.round(z * 100)}%`;
        scroller.scrollLeft = left;
        scroller.scrollTop = top;
    };

    byId("code-viewer-out").addEventListener("click", () => setZoom(zoom / STEP));
    byId("code-viewer-in").addEventListener("click", () => setZoom(zoom * STEP));
    byId("code-viewer-close").addEventListener("click", () => dialog.close());
    // A click on the backdrop (the dialog itself, outside its box) closes it.
    dialog.addEventListener("click", (e) => {
        if (e.target === dialog) dialog.close();
    });
    dialog.addEventListener("keydown", (e) => {
        if (e.ctrlKey || e.metaKey || e.altKey) return;
        if (e.key === "+" || e.key === "=") setZoom(zoom * STEP);
        else if (e.key === "-") setZoom(zoom / STEP);
        else if (e.key === "0") setZoom(1);
        else return;
        e.preventDefault();
    });

    const at = (clientX: number, clientY: number): [number, number] => {
        const b = scroller.getBoundingClientRect();
        return [clientX - b.left, clientY - b.top];
    };
    scroller.addEventListener(
        "wheel",
        (e) => {
            if (!e.ctrlKey) return; // ctrl+wheel, and trackpad pinches, zoom; the rest scrolls
            e.preventDefault();
            setZoom(zoom * Math.exp(-e.deltaY / 200), ...at(e.clientX, e.clientY));
        },
        { passive: false },
    );

    // Two fingers zoom; one pans (native scrolling: touch-action keeps the
    // browser from zooming the whole page instead).
    let pinch: { dist: number; zoom: number } | null = null;
    const spread = (t: TouchList): number => Math.hypot(t[0].clientX - t[1].clientX, t[0].clientY - t[1].clientY);
    scroller.addEventListener(
        "touchstart",
        (e) => {
            pinch = e.touches.length === 2 ? { dist: spread(e.touches), zoom } : null;
        },
        { passive: true },
    );
    scroller.addEventListener(
        "touchmove",
        (e) => {
            if (!pinch || e.touches.length !== 2) return;
            e.preventDefault();
            const [a, b] = [e.touches[0], e.touches[1]];
            setZoom((pinch.zoom * spread(e.touches)) / pinch.dist, ...at((a.clientX + b.clientX) / 2, (a.clientY + b.clientY) / 2));
        },
        { passive: false },
    );
    scroller.addEventListener("touchend", (e) => {
        if (e.touches.length < 2) pinch = null;
    });

    return {
        open(text: string): void {
            pre.textContent = text;
            dialog.showModal();
            setZoom(zoom);
            scroller.scrollLeft = scroller.scrollTop = 0;
            scroller.focus();
        },
        isOpen: () => dialog.open,
    };
}
