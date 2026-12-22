/**
 * The controls of the readers of fixed pages (PDF: reader-pdf.ts, comics:
 * reader-comic.ts) over a paged view (paged-view.ts): the layout from the
 * settings, turning pages, zooming, the magnifier, taps, the wheel and keys.
 */

import { byId, maybeId, modalOpen } from "./dom.js";
import type { PagedView, ViewLayout } from "./paged-view.js";
import { setupPdfGestures } from "./pdf-gestures.js";
import { setupLoupe, type Loupe } from "./pdf-loupe.js";
import type { Chrome } from "./reader-chrome.js";
import { createWheelTurner } from "./wheel-turn.js";
import { getSettings, onSettingsChange, setSettings, type ReaderSettings } from "./reader-settings.js";

/** The settings a reader keeps its layout in. */
export interface LayoutKeys {
    dual: "pdfDual" | "comicDual";
    cover: "pdfCover" | "comicCover";
    zoom: "pdfZoom" | "comicZoom";
}

export interface PagedReaderOptions {
    container: HTMLElement;
    chrome: Chrome;
    view(): PagedView | null;
    keys: LayoutKeys;
    /** Right to left (a setting, or the book's own). */
    rtl(): boolean;
    /** The scale shown as 100%, and set by the 100% button. */
    actualSize: number;
    /** The scrolling layout (scroll-view.ts), for a reader that has it. */
    scrolling?: {
        /** Whether it's chosen: nothing but the buttons and ←/→ then goes page by page. */
        on(): boolean;
        /** The layout was changed: the view is replaced by the other kind. */
        change(): Promise<void>;
    };
    /** A turn by hand is starting: to (a page), or null at either end. */
    onTurn?(to: number | null): void;
    /** A press on the page: true when it only closed something (it does nothing else). */
    onPress?(): boolean;
    /** A tap on the page: true when it was taken (a highlight). */
    onTap?(e: MouseEvent): boolean;
    /** A key pressed on the page: true when it was taken (read aloud's). */
    onKey?(e: KeyboardEvent): boolean;
}

export interface PagedReader {
    layout(): ViewLayout;
    /** The view takes the layout again (the reading direction changed). */
    relayout(): void;
    showZoom(): void;
    /** The view's onZoom: the reader zoomed by hand. */
    onZoom(scale: number): void;
    /** Forward (1) or back (-1) by what is on screen: one page, or two. */
    turn(dir: 1 | -1, fromPage?: boolean): void;
    /** A turn towards the right (1) or left (-1) side of the screen. */
    turnSide(side: 1 | -1, fromPage?: boolean): void;
    readonly loupe: Loupe;
}

/** CSS pixels ↑ and ↓ scroll a strip by, about what browsers do. */
const LINE = 60;

export function setupPagedReader(opts: PagedReaderOptions): PagedReader {
    const { container, chrome, keys } = opts;
    const view = opts.view;
    const scrolls = (): boolean => opts.scrolling?.on() ?? false;
    const ours = new Set<keyof ReaderSettings>([keys.dual, keys.cover, keys.zoom]);

    // ---- layout from the settings -------------------------------------------

    // Two pages in a window wider than tall, one otherwise, following the window
    // as it turns, until the reader chooses for themself (for this visit).
    const wide = (): boolean => container.offsetWidth > container.offsetHeight;
    let dualChosen = false;
    let dualFollowing = false; // the change under way is ours, not the reader's
    function followWindow(): void {
        if (dualChosen) return;
        dualFollowing = true;
        setSettings({ [keys.dual]: wide() });
        dualFollowing = false;
    }
    followWindow();
    window.addEventListener("resize", followWindow);

    /** The scale set by hand (pinch, wheel, the zoom buttons), until a fit is chosen again. */
    let handZoom: number | null = null;

    function layoutFor(s: ReaderSettings): ViewLayout {
        return {
            dual: s[keys.dual],
            rtl: opts.rtl(),
            coverAlone: s[keys.cover],
            zoom: handZoom === null ? s[keys.zoom] : "custom",
            scale: handZoom ?? 1,
        };
    }
    function applyLayout(): void {
        void view()?.setLayout(layoutFor(getSettings())).then(showZoom);
    }
    /** Back to fitting the page or its width. */
    function fit(mode: "page" | "width"): void {
        handZoom = null;
        setSettings({ [keys.zoom]: mode });
        applyLayout();
    }

    const zoomLabel = byId("zoom-label");
    const fitButtons = [...document.querySelectorAll<HTMLElement>(`[data-setting="${keys.zoom}"]`)];
    function showZoom(): void {
        const v = view();
        if (v) zoomLabel.textContent = `${Math.round((v.scale / opts.actualSize) * 100)}%`;
        // Neither fit is in effect after zooming by hand.
        for (const b of fitButtons) b.setAttribute("aria-pressed", String(handZoom === null && b.dataset.value === getSettings()[keys.zoom]));
    }
    for (const b of fitButtons) b.addEventListener("click", () => fit(b.dataset.value === "width" ? "width" : "page"));

    function showDirection(): void {
        const rtl = opts.rtl();
        // The buttons stay where they are; what they do follows the reading direction.
        const label = (id: string, text: string): void => {
            const b = byId(id);
            b.title = text;
            b.setAttribute("aria-label", text);
        };
        label("prev-btn", rtl ? "Next page" : "Previous page");
        label("next-btn", rtl ? "Previous page" : "Next page");
        byId("scrubber").dir = rtl ? "rtl" : "ltr";
        const cover = document.querySelector<HTMLInputElement>(`[data-setting="${keys.cover}"]`);
        if (cover) cover.disabled = scrolls() || !getSettings()[keys.dual];
        // One strip has no pairs of pages, nor a direction across.
        if (opts.scrolling) {
            for (const box of document.querySelectorAll<HTMLInputElement>(`[data-setting="${keys.dual}"], [data-setting="pdfRtl"]`)) box.disabled = scrolls();
        }
    }
    showDirection();

    /** The fit in the pages layout, for going back to it. */
    let pagesZoom: "page" | "width" = "page";
    let changingFlow = false;
    /** Scrolling starts out fitted to the width, the pages layout as it was (or to the page). */
    function onFlowChange(): void {
        handZoom = null;
        const was = getSettings()[keys.zoom];
        if (scrolls()) pagesZoom = was;
        changingFlow = true;
        setSettings({ [keys.zoom]: scrolls() ? "width" : pagesZoom });
        changingFlow = false;
        showDirection();
        void opts.scrolling?.change().then(showZoom);
    }

    function onLayoutChange(s: ReaderSettings, changed: (keyof ReaderSettings)[]): void {
        // One page's zoom doesn't suit two (or the other way round): fit the new spread.
        if (changed.includes(keys.dual) || changed.includes(keys.cover)) handZoom = null;
        if (changed.includes(keys.dual) && !dualFollowing) dualChosen = true;
        const asked = dualChosen && changed.includes(keys.dual);
        void view()
            ?.setLayout(layoutFor(s))
            .then(() => {
                showZoom();
                // Two pages were asked for and one is showing: say why.
                const v = view();
                if (asked && s[keys.dual] && s[keys.cover] && v && v.first === 1 && v.last === 1 && v.numPages > 1) {
                    chrome.toast("The first page stands alone, as a cover. Two pages show from the next.");
                }
            });
    }
    onSettingsChange((s, changed) => {
        if (changingFlow) return; // onFlowChange sees to it
        if (opts.scrolling && changed.includes("pdfFlow")) return onFlowChange();
        showDirection();
        // Of the layout's settings only the fit means anything to a strip (the others follow the window all the same).
        if (scrolls() && !changed.includes(keys.zoom)) showZoom();
        else if (changed.some((k) => ours.has(k) || k === "pdfRtl")) onLayoutChange(s, changed);
        else showZoom();
    });

    // ---- turning ------------------------------------------------------------

    function turn(dir: 1 | -1, fromPage = true): void {
        if (fromPage) chrome.hideBars();
        const to = view()?.neighbour(dir) ?? null;
        opts.onTurn?.(to);
        if (to) void view()?.show(to);
    }
    const turnSide = (side: 1 | -1, fromPage = true): void => turn(opts.rtl() ? (-side as 1 | -1) : side, fromPage);

    // ---- gestures, taps and keys ----------------------------------------------

    const gestures = setupPdfGestures(container, view, (side) => {
        if (!scrolls()) turnSide(side);
    });
    const loupeBtn = maybeId("loupe-btn");
    const loupe = setupLoupe(container, view, (on) => {
        loupeBtn?.setAttribute("aria-pressed", String(on));
        if (on) chrome.toast("Magnifier on. Scroll to change its strength; M or Esc turns it off.");
    });
    loupeBtn?.addEventListener("click", () => loupe.set(!loupe.isOn()));

    function zoomBy(factor: number): void {
        const v = view();
        v?.setScale(v.scale * factor);
    }
    /** What zooming out by a double tap or 0 goes back to: the page, or in a strip the fit chosen for it. */
    const homeFit = (): "page" | "width" => (scrolls() ? getSettings()[keys.zoom] : "page");
    function doubleTap(x: number, y: number): void {
        const v = view();
        if (!v) return;
        const fitted = v.fitScale(homeFit());
        if (v.scale > fitted * 1.05) fit(homeFit());
        else v.setScale(fitted * 2.5, v.anchorAt(x, y));
    }

    // A tap on the left or right third turns the page; in the middle it shows or
    // hides the bars, and two taps zoom in on that spot (or back out). A page
    // zoomed wider than the window has no turning zones: taps there would mostly
    // be mistakes. Nor has a strip: scrolling is how it moves.
    let pendingTap: { x: number; y: number; t: number; timer: ReturnType<typeof setTimeout> } | null = null;
    let pressDismissed = false;
    container.addEventListener("pointerdown", () => {
        pressDismissed = opts.onPress?.() ?? false; // that press does nothing else
    });
    container.addEventListener("click", (e) => {
        const v = view();
        if (!v || gestures.wasGesture(e) || loupe.isOn() || pressDismissed) return;
        const t = e.target instanceof Element ? e.target : null;
        if (t?.closest("a") || window.getSelection()?.toString()) return;
        if (opts.onTap?.(e)) return;
        if (!v.scrolls && !v.overflows().x) {
            if (e.clientX < window.innerWidth * 0.3) return turnSide(-1);
            if (e.clientX > window.innerWidth * 0.7) return turnSide(1);
        }
        if (pendingTap && e.timeStamp - pendingTap.t < 320 && Math.hypot(e.clientX - pendingTap.x, e.clientY - pendingTap.y) < 30) {
            clearTimeout(pendingTap.timer);
            pendingTap = null;
            // A double click on text selects the word, as anywhere else.
            if (!((e as PointerEvent).pointerType === "mouse" && t?.closest(".textLayer span"))) doubleTap(e.clientX, e.clientY);
            return;
        }
        if (pendingTap) clearTimeout(pendingTap.timer);
        const timer = setTimeout(() => {
            pendingTap = null;
            chrome.toggleBars();
        }, 280);
        pendingTap = { x: e.clientX, y: e.clientY, t: e.timeStamp, timer };
    });

    // The wheel turns pages when the page fits the window (wheel-turn.ts). When it doesn't, it
    // scrolls, and a new wheel gesture at the top or bottom edge turns.
    const wheelTurn = createWheelTurner();
    let wheelAt = -Infinity;
    container.addEventListener(
        "wheel",
        (e) => {
            const v = view();
            if (!v || v.scrolls || e.ctrlKey || e.metaKey) return; // zooming: web/pdf-gestures.ts
            const over = v.overflows();
            const since = e.timeStamp - wheelAt;
            wheelAt = e.timeStamp;
            if (over.x || over.y) {
                const dir = e.deltaY > 0 ? 1 : -1;
                if (Math.abs(e.deltaY) < Math.abs(e.deltaX) || since < 250) return;
                const max = container.scrollHeight - container.clientHeight;
                const atEdge = dir > 0 ? container.scrollTop >= max - 1 : container.scrollTop <= 0;
                if (atEdge && !over.x) turn(dir);
                return;
            }
            e.preventDefault();
            const t = wheelTurn(e);
            if (t?.sideways) turnSide(t.dir);
            else if (t) turn(t.dir);
        },
        { passive: false },
    );

    // Scrolling on by hand is reading: the bars get out of the way, as when a
    // page is turned. Not scrolling back, nor what the reader does by itself
    // (following read aloud, a zoom).
    if (opts.scrolling) {
        let handAt = -Infinity;
        let lastTop = 0;
        const byHand = (): void => void (handAt = performance.now());
        container.addEventListener("wheel", (e) => !e.ctrlKey && !e.metaKey && byHand(), { passive: true });
        container.addEventListener("touchmove", (e) => e.touches.length === 1 && byHand(), { passive: true });
        container.addEventListener(
            "scroll",
            () => {
                const down = container.scrollTop - lastTop;
                lastTop = container.scrollTop;
                if (scrolls() && down > 0 && performance.now() - handAt < 500 && !chrome.barsHidden()) chrome.hideBars();
            },
            { passive: true },
        );
    }

    const reducedMotion = matchMedia("(prefers-reduced-motion: reduce)");
    /** Scrolls a strip by a key. A held key's steps are too quick to ease each one. */
    function scrollStrip(by: number, held: boolean): void {
        if (by > 0) chrome.hideBars();
        container.scrollBy({ top: by, behavior: held || reducedMotion.matches ? "instant" : "smooth" });
    }

    window.addEventListener(
        "keydown",
        (e) => {
            if (modalOpen()) return; // typing a note
            if (opts.onKey?.(e)) return;
            if (e.key === "Escape" && loupe.isOn()) {
                loupe.set(false);
                e.stopImmediatePropagation(); // not also the bars
                return;
            }
            const v = view();
            if (e.ctrlKey || e.metaKey || e.altKey || !v) return;
            // Keys belong to the control that has focus (the scrubber, a tab).
            if (e.target instanceof Element && e.target.closest(".r-bar, .r-sidebar, .r-sheet")) return;
            const page = (dir: 1 | -1): void => {
                if (v.scrolls) return scrollStrip(dir * container.clientHeight * 0.9, e.repeat);
                // Most of a screen first, when the page is taller than the window.
                const max = container.scrollHeight - container.clientHeight;
                const atEdge = dir > 0 ? container.scrollTop >= max - 1 : container.scrollTop <= 0;
                if (atEdge) turn(dir);
                else container.scrollBy({ top: dir * container.clientHeight * 0.9 });
            };
            switch (e.key) {
                case "ArrowRight":
                    turnSide(1);
                    break;
                case "ArrowLeft":
                    turnSide(-1);
                    break;
                case "ArrowDown":
                case "ArrowUp":
                    if (!v.scrolls) return;
                    scrollStrip((e.key === "ArrowDown" ? 1 : -1) * LINE, e.repeat);
                    break;
                case "PageDown":
                    page(1);
                    break;
                case "PageUp":
                    page(-1);
                    break;
                case " ":
                    page(e.shiftKey ? -1 : 1);
                    break;
                case "Home":
                    void v.show(1);
                    break;
                case "End":
                    void v.show(v.numPages);
                    break;
                case "+":
                case "=":
                    zoomBy(1.25);
                    break;
                case "-":
                    zoomBy(0.8);
                    break;
                case "0":
                    fit(homeFit());
                    break;
                case "m":
                case "M":
                    loupe.set(!loupe.isOn());
                    break;
                default:
                    return;
            }
            e.preventDefault();
        },
        true,
    );

    byId("prev-btn").addEventListener("click", () => turnSide(-1, false));
    byId("next-btn").addEventListener("click", () => turnSide(1, false));
    byId("zoom-in").addEventListener("click", () => zoomBy(1.25));
    byId("zoom-out").addEventListener("click", () => zoomBy(0.8));
    byId("zoom-actual").addEventListener("click", () => view()?.setScale(opts.actualSize));

    return {
        layout: () => layoutFor(getSettings()),
        relayout() {
            showDirection();
            onLayoutChange(getSettings(), []);
        },
        showZoom,
        onZoom(scale) {
            handZoom = scale;
            showZoom();
        },
        turn,
        turnSide,
        loupe,
    };
}
