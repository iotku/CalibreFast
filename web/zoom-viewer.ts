/**
 * The EPUB reader's zoom viewer: a picture, or a code block too wide for its
 * page, over the whole screen to pan (native scrolling, or dragging a picture
 * with the mouse) and zoom (pinch, ctrl+wheel, +/-/0, a double tap, or the
 * buttons). What can be opened, and the button on it, is zoom-marks.ts.
 *
 * Only a code block's text (textContent) and a picture's blob: or data: URL
 * come into this page, never the book's nodes or markup. An SVG shown by an
 * <img> runs and loads nothing.
 */
import { byId, closeOnBackdropClick } from "./dom.js";

export type Zoomed =
    | { kind: "code"; text: string }
    /** width, height: its size in the chapter, for a picture without one of its own. */
    | { kind: "picture"; src: string; alt: string; width: number; height: number };

export interface ZoomViewer {
    open(what: Zoomed): void;
}

const STEP = 1.25;
/** Two taps this close in time (ms) and place (px) are a double tap. */
const DOUBLE_MS = 300;
const DOUBLE_PX = 30;

export function setupZoomViewer(): ZoomViewer {
    const dialog = byId("zoom-viewer", HTMLDialogElement);
    const scroller = byId("zoom-viewer-scroll");
    const pre = byId("zoom-viewer-text");
    const img = byId("zoom-viewer-picture", HTMLImageElement);
    const label = byId("zoom-viewer-zoom");

    let kind: Zoomed["kind"] = "code";
    /** 1 is a code block's usual text size, or a picture's own size. */
    let zoom = 1;
    // Kept between opens: the next listing is likely the same kind.
    let codeZoom = 1;
    /** The picture's own size (CSS px), once it has loaded. */
    let natural = { width: 1, height: 1 };

    /** The zoom at which all of the picture is on screen. */
    const fit = (): number => Math.min(scroller.clientWidth / natural.width, scroller.clientHeight / natural.height) || 1;
    const home = (): number => (kind === "code" ? 1 : fit());
    const limits = (): [number, number] => (kind === "code" ? [0.5, 4] : [Math.min(1, fit()), Math.max(6, fit() * 6)]);

    /** Zooms to `z`, keeping the content point under (x, y) (window px) where it is. */
    const setZoom = (z: number, x?: number, y?: number): void => {
        const [min, max] = limits();
        zoom = Math.min(max, Math.max(min, z));
        const content = kind === "code" ? pre : img;
        const box = scroller.getBoundingClientRect();
        x ??= box.left + scroller.clientWidth / 2;
        y ??= box.top + scroller.clientHeight / 2;
        const was = content.getBoundingClientRect();
        if (kind === "code") {
            codeZoom = zoom;
            scroller.style.setProperty("--code-zoom", String(zoom));
        } else {
            img.style.width = `${natural.width * zoom}px`;
            img.style.height = `${natural.height * zoom}px`;
        }
        label.textContent = `${Math.round(zoom * 100)}%`;
        const now = content.getBoundingClientRect();
        if (!was.width || !was.height) return;
        scroller.scrollLeft += now.left + ((x - was.left) / was.width) * now.width - x;
        scroller.scrollTop += now.top + ((y - was.top) / was.height) * now.height - y;
    };
    /** Between the size it opens at and a closer look. */
    const toggle = (x: number, y: number): void => {
        const from = home();
        // A picture's own size, when that's clearly closer than all of it.
        const closer = kind === "picture" && from < 0.7 ? 1 : from * 2;
        setZoom(zoom > from * 1.05 ? from : closer, x, y);
    };

    byId("zoom-viewer-out").addEventListener("click", () => setZoom(zoom / STEP));
    byId("zoom-viewer-in").addEventListener("click", () => setZoom(zoom * STEP));
    byId("zoom-viewer-close").addEventListener("click", () => dialog.close());
    closeOnBackdropClick(dialog);
    dialog.addEventListener("close", () => {
        if (!dialog.open) img.removeAttribute("src"); // the event comes later: it may be open again
    });
    dialog.addEventListener("keydown", (e) => {
        if (e.ctrlKey || e.metaKey || e.altKey) return;
        if (e.key === "+" || e.key === "=") setZoom(zoom * STEP);
        else if (e.key === "-") setZoom(zoom / STEP);
        else if (e.key === "0") setZoom(home());
        else return;
        e.preventDefault();
    });

    scroller.addEventListener(
        "wheel",
        (e) => {
            if (!e.ctrlKey) return; // ctrl+wheel, and trackpad pinches, zoom; the rest scrolls
            e.preventDefault();
            setZoom(zoom * Math.exp(-e.deltaY / 200), e.clientX, e.clientY);
        },
        { passive: false },
    );

    // Two fingers zoom; one pans (native scrolling: touch-action keeps the
    // browser from zooming the whole page instead); two quick taps toggle.
    let pinch: { dist: number; zoom: number } | null = null;
    let press: { x: number; y: number } | null = null;
    let tap: { x: number; y: number; t: number } | null = null;
    const spread = (t: TouchList): number => Math.hypot(t[0].clientX - t[1].clientX, t[0].clientY - t[1].clientY);
    scroller.addEventListener(
        "touchstart",
        (e) => {
            pinch = e.touches.length === 2 ? { dist: spread(e.touches), zoom } : null;
            press = e.touches.length === 1 ? { x: e.touches[0].clientX, y: e.touches[0].clientY } : null;
            if (!press) tap = null;
        },
        { passive: true },
    );
    scroller.addEventListener(
        "touchmove",
        (e) => {
            const [a, b] = [e.touches[0], e.touches[1]];
            if (press && Math.hypot(a.clientX - press.x, a.clientY - press.y) > 10) press = tap = null;
            if (!pinch || e.touches.length !== 2) return;
            e.preventDefault();
            setZoom((pinch.zoom * spread(e.touches)) / pinch.dist, (a.clientX + b.clientX) / 2, (a.clientY + b.clientY) / 2);
        },
        { passive: false },
    );
    scroller.addEventListener("touchend", (e) => {
        if (e.touches.length < 2) pinch = null;
        if (!press) return;
        const { x, y } = press;
        press = null;
        if (tap && e.timeStamp - tap.t < DOUBLE_MS && Math.hypot(x - tap.x, y - tap.y) < DOUBLE_PX) {
            tap = null;
            e.preventDefault(); // no double click as well
            toggle(x, y);
        } else tap = { x, y, t: e.timeStamp };
    });

    // The mouse: a picture is dragged about and double-clicked; a code block's
    // text is selected, as anywhere.
    scroller.addEventListener("dblclick", (e) => {
        if (kind === "picture") toggle(e.clientX, e.clientY);
    });
    scroller.addEventListener("pointerdown", (e) => {
        if (kind !== "picture" || e.pointerType !== "mouse" || e.button !== 0) return;
        const box = scroller.getBoundingClientRect();
        if (e.clientX > box.left + scroller.clientWidth || e.clientY > box.top + scroller.clientHeight) return; // a scrollbar
        const from = { x: e.clientX + scroller.scrollLeft, y: e.clientY + scroller.scrollTop };
        const move = (m: PointerEvent): void => {
            scroller.scrollLeft = from.x - m.clientX;
            scroller.scrollTop = from.y - m.clientY;
        };
        const stop = new AbortController();
        window.addEventListener("pointermove", move, { signal: stop.signal });
        for (const end of ["pointerup", "pointercancel"]) window.addEventListener(end, () => stop.abort(), { signal: stop.signal });
    });

    // A picture shown whole stays whole as the window turns or resizes.
    let fitted = 0;
    new ResizeObserver(() => {
        if (!dialog.open || kind !== "picture") return;
        const whole = Math.abs(zoom - fitted) < 0.001;
        fitted = fit();
        setZoom(whole ? fitted : zoom);
    }).observe(scroller);

    let size = { width: 0, height: 0 };
    img.addEventListener("load", () => {
        natural = { width: img.naturalWidth || size.width, height: img.naturalHeight || size.height };
        fitted = fit();
        setZoom(fitted);
        img.hidden = false;
    });
    img.addEventListener("error", () => {
        if (img.hasAttribute("src")) dialog.close();
    });

    return {
        open(what) {
            kind = what.kind;
            scroller.dataset.kind = kind;
            pre.hidden = kind !== "code";
            img.hidden = true; // until it's loaded and sized
            pre.textContent = what.kind === "code" ? what.text : "";
            dialog.setAttribute("aria-label", what.kind === "code" ? "Code block" : "Picture");
            dialog.showModal();
            if (what.kind === "code") setZoom(codeZoom);
            else {
                size = { width: what.width, height: what.height };
                img.alt = what.alt;
                img.src = what.src;
            }
            scroller.scrollLeft = scroller.scrollTop = 0;
            scroller.focus();
        },
    };
}
