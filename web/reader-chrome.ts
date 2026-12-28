/**
 * What both readers share around the page (templates/reader-parts.html):
 *   - a top bar (back, title, tools) and a bottom bar (previous/next, a
 *     scrubber, the position), which hide together while reading and, with a
 *     mouse, each slide out as it nears their edge;
 *   - panels: the Contents/Bookmarks/Search sidebar and the settings sheet;
 *   - the theme (light, sepia, dark, black, or the system's).
 *
 * The readers decide what a tap or key means; this module only offers
 * toggleBars(), closePanels() and friends.
 */

import { SYNC_PARAM } from "./guest-sync.js";
import { byId, maybeId, modalOpen } from "./dom.js";
import { announce } from "./announce.js";
import { pageTurned, setupKeepAwake } from "./keep-awake.js";
import { bindSettingControls, getSettings, onSettingsChange } from "./reader-settings.js";

export interface Panel {
    isOpen(): boolean;
    open(): void;
    close(): void;
}

export interface Sidebar extends Panel {
    /** Opens on a tab: "contents", "bookmarks", "search", … */
    show(tab: string): void;
}

export interface Chrome {
    sidebar: Sidebar;
    settings: Panel;
    barsHidden(): boolean;
    showBars(): void;
    hideBars(): void;
    toggleBars(): void;
    /**
     * The mouse is at viewport height y, or (out) left the window there (for
     * pointers that don't come to the document itself, as in the EPUB reader's
     * chapter iframes).
     */
    pointerAt(y: number, out?: boolean): void;
    /** Closes any open panel. True if one was open (the press that did it shouldn't also turn the page). */
    closePanels(): boolean;
    /** The line under the book's title. */
    /**
     * The chapter line. name (the chapter's own, without the screen count;
     * text by default) is announced when it changes; null: not known yet.
     */
    setChapter(text: string, name?: string | null): void;
    /** Position text, and how far through the book (0..1) for the scrubber. */
    setPosition(text: string, fraction?: number): void;
    /** Whether the scrubber can be used yet (EPUB locations take a moment). */
    setScrubbable(on: boolean): void;
    /** The quiet sync line in the settings sheet. */
    setStatus(text: string): void;
    /** A short message that fades, for things the reader just did. */
    toast(text: string): void;
}

export interface ChromeOptions {
    /**
     * The scrubber moved to fraction (0..1). While dragging (done false)
     * return the text to preview; on release (done true) go there.
     */
    onScrub(fraction: number, done: boolean): string | void;
    /** The page colours changed (theme setting, or the system's with "auto"). */
    onTheme?(): void;
}

/** The current theme's page colours, as CSS sets them (web/reader.css). */
export function pageColors(): { bg: string; fg: string; link: string; dark: boolean } {
    const css = getComputedStyle(document.documentElement);
    const v = (name: string): string => css.getPropertyValue(name).trim();
    return { bg: v("--page-bg"), fg: v("--page-fg"), link: v("--page-link"), dark: v("--page-dark") === "1" };
}

const SCRUB_MAX = 1000;

export function setupChrome(opts: ChromeOptions): Chrome {
    const body = document.body;
    const bars = [...document.querySelectorAll<HTMLElement>(".r-bar")];
    const sidebarEl = byId("toc-sidebar");
    const sheetEl = byId("settings-sheet");

    // ---- theme ------------------------------------------------------------

    const themeMeta = document.querySelector<HTMLMetaElement>('meta[name="theme-color"]');
    const applyTheme = (): void => {
        document.documentElement.dataset.theme = getSettings().theme;
        if (themeMeta) themeMeta.content = getComputedStyle(document.documentElement).getPropertyValue("--chrome-bg").trim();
    };
    applyTheme();
    const themeChanged = (): void => {
        applyTheme();
        opts.onTheme?.();
    };
    onSettingsChange((_s, changed) => {
        if (changed.includes("theme")) themeChanged();
    });
    matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
        if (getSettings().theme === "auto") themeChanged();
    });

    // ---- bars -------------------------------------------------------------

    const barsHidden = (): boolean => body.classList.contains("bars-hidden");
    const setBars = (hidden: boolean): void => {
        body.classList.toggle("bars-hidden", hidden);
        if (!hidden) revealed = false;
        render();
    };
    const showBars = (): void => setBars(false);
    // Bars the mouse brought out (the bars themselves hidden): put away, as by
    // their handles. A click on the page or Escape does this rather than
    // pinning them. True if there were any.
    const stowPeeking = (): boolean => {
        if (!barsHidden()) return false;
        const out = bars.filter((b) => (peek.get(b) ?? 0) > 0);
        for (const b of out) {
            stopGoing(b);
            // At the bar's edge: kept away until the pointer leaves it, as by the handle.
            if (nearness(b, last.y, last.out) > 0) stowed.add(b);
            peek.set(b, 0);
        }
        render();
        return out.length > 0;
    };
    // After a panel closes: hidden now, keyboard focus or not, and without the
    // usual linger (a bar the mouse is at stays out, as it would anyway).
    const barsAway = (): void => {
        revealed = false;
        for (const b of bars) {
            stopGoing(b);
            peek.set(b, target(b));
        }
        setBars(true);
    };
    const hideBars = (): void => {
        if (anyOpen()) return; // a panel hangs off the bars
        // Don't pull the bar from under a keyboard user.
        if (bars.some((b) => b.matches(":focus-within") && b.querySelector(":focus-visible"))) return;
        setBars(true);
    };

    // With a mouse, a hidden bar slides and fades in as the pointer nears its
    // edge of the window, in step with how near it is. Each bar goes by its own
    // edge. One partway out goes back in step too; once all the way out, moving
    // away doesn't pull it back: it lingers a moment (LINGER),
    // then goes by itself, or stays until put away. With the pointer off the window altogether, both are out. A bar
    // holds while it is in use (a typed-in field, the scrubber being dragged),
    // and a panel opened from a peeking bar keeps both out until it closes. The
    // handle on a bar's inner edge puts it away until the pointer has left that
    // edge, for getting at what's underneath. Bars shown any other way (a tap,
    // a key) stay until hidden as usual.
    const finePointer = matchMedia("(hover: hover) and (pointer: fine)");
    // All the way out once the pointer is at the bar itself (the handle,
    // which hangs off it, only shows then); it starts coming out RAMP px before.
    const FULL = 4;
    const RAMP = 92;
    const LINGER = 500; // ms a bar the mouse brought out stays after it leaves
    const HANDLE = 16; // px the handle hangs beyond a bar (web/reader.css), with a little slack
    const peek = new Map<HTMLElement, number>(bars.map((b) => [b, 0]));
    const going = new Map<HTMLElement, ReturnType<typeof setTimeout>>(); // lingering, then away
    const stowed = new Set<HTMLElement>(); // put away by the handle
    let held: HTMLElement | null = null; // a press began on this bar
    let revealed = false; // shown by a panel opened while peeking
    let last = { y: window.innerHeight / 2, out: false }; // where the pointer was last seen (to start: nowhere near a bar)
    let outTimer: ReturnType<typeof setTimeout> | undefined;
    const inUse = (b: HTMLElement): boolean =>
        b === held || !!b.querySelector("input:focus:not([type=range]), select:focus");
    // How far past its inner edge a shown .r-hang inside the bar reaches (px), with a little slack.
    const hang = (b: HTMLElement): number => {
        let n = 0;
        for (const h of b.querySelectorAll<HTMLElement>(".r-hang:not([hidden])")) {
            n = Math.max(n, b.classList.contains("r-top") ? h.offsetTop + h.offsetHeight - b.offsetHeight : -h.offsetTop);
        }
        return n > 0 ? n + 4 : 0;
    };
    // 0..1: how far out the bar should be for the pointer at y (or off the window).
    const nearness = (b: HTMLElement, y: number, out: boolean): number => {
        if (out) return 1;
        const d = b.classList.contains("r-top") ? y - b.offsetHeight : window.innerHeight - b.offsetHeight - y;
        // A bar that's out stays out while the pointer is on its way to the handle,
        // or to what hangs off it (read aloud's controls).
        if (peek.get(b) === 1 && d <= Math.max(HANDLE, hang(b))) return 1;
        return Math.min(1, Math.max(0, 1 - (d - FULL) / RAMP));
    };
    const target = (b: HTMLElement): number => {
        let n = nearness(b, last.y, last.out);
        if (n === 0) stowed.delete(b);
        if (stowed.has(b)) n = 0;
        else if (inUse(b) && (peek.get(b) ?? 0) > 0) n = 1;
        return n;
    };
    const stopGoing = (b: HTMLElement): void => {
        clearTimeout(going.get(b));
        going.delete(b);
    };
    function render(): void {
        const hidden = barsHidden();
        for (const b of bars) {
            const show = !hidden ? 1 : (peek.get(b) ?? 0);
            b.classList.toggle("r-peek", hidden && show > 0);
            b.classList.toggle("r-out", show === 1);
            if (hidden && show > 0) b.style.setProperty("--show", show.toFixed(3));
            else b.style.removeProperty("--show");
            b.inert = show === 0;
        }
    }
    const update = (): void => {
        // Back to following the pointer once the panel that held the bars is closed.
        if (revealed && !anyOpen()) {
            revealed = false;
            hideBars();
        }
        for (const b of bars) {
            const n = target(b);
            // Only a bar that came all the way out lingers; one partway follows the pointer back.
            if (n >= (peek.get(b) ?? 0) || peek.get(b) !== 1 || stowed.has(b)) {
                stopGoing(b);
                peek.set(b, n);
            } else if (!going.has(b)) {
                going.set(
                    b,
                    setTimeout(() => {
                        going.delete(b);
                        // All the way unless the pointer is back at the bar.
                        peek.set(b, target(b) === 1 ? 1 : 0);
                        render();
                    }, LINGER),
                );
            }
        }
        render();
    };
    const pointerAt = (y: number, out = false): void => {
        if (!finePointer.matches) return;
        clearTimeout(outTimer);
        if (out) {
            // Leaving one document for another (the EPUB chapter iframes) looks
            // the same as leaving the window, until the next move says otherwise.
            outTimer = setTimeout(() => {
                last = { y, out: true };
                update();
            }, 80);
            return;
        }
        last = { y, out };
        update();
    };
    document.addEventListener("mousemove", (e) => pointerAt(e.clientY));
    // Out of the window altogether.
    document.addEventListener("mouseout", (e) => {
        if (!e.relatedTarget) pointerAt(e.clientY, true);
    });
    for (const b of bars) {
        b.addEventListener("pointerdown", () => (held = b));
        const handle = document.createElement("button");
        handle.type = "button";
        handle.className = "r-handle";
        handle.title = "Hide the bar";
        handle.setAttribute("aria-label", "Hide the bar");
        handle.addEventListener("click", (e) => {
            e.stopPropagation();
            if (!barsHidden()) {
                if (anyOpen()) closePanels();
                hideBars();
                if (!barsHidden()) return; // a keyboard user is in the bar
            }
            stowed.add(b);
            update();
        });
        b.append(handle);
    }
    document.addEventListener("pointerup", () => {
        if (!held) return;
        held = null;
        update();
    });

    // The sidebar starts below the top bar and the sheet above the bottom one.
    const measure = (): void => {
        const top = bars.find((b) => b.classList.contains("r-top"));
        const bottom = bars.find((b) => b.classList.contains("r-bottom"));
        if (top) body.style.setProperty("--bar-top", `${top.offsetHeight}px`);
        if (bottom) body.style.setProperty("--bar-bottom", `${bottom.offsetHeight}px`);
    };
    const ro = new ResizeObserver(measure);
    for (const b of bars) ro.observe(b);

    // ---- panels -----------------------------------------------------------

    const panels: { el: HTMLElement; panel: Panel; shut(putAway: boolean): void }[] = [];
    function makePanel(el: HTMLElement, btn: HTMLElement | null, onOpen?: () => void): Panel {
        const panel: Panel = {
            isOpen: () => el.classList.contains("open"),
            open() {
                for (const p of panels) if (p.panel !== panel) p.shut(false); // switching: the bars stay
                // Opened from a bar the mouse brought out: back to following the mouse once it's closed.
                const peeking = barsHidden() && finePointer.matches;
                showBars();
                revealed = peeking;
                el.classList.add("open");
                el.inert = false;
                btn?.setAttribute("aria-expanded", "true");
                onOpen?.();
            },
            close: () => shut(true),
        };
        // Closed for good (not for another panel): the bars go too, at once.
        function shut(putAway: boolean): void {
            if (!panel.isOpen()) return;
            // Focus goes back to the button rather than being lost in a hidden panel.
            if (el.contains(document.activeElement)) btn?.focus();
            el.classList.remove("open");
            el.inert = true;
            btn?.setAttribute("aria-expanded", "false");
            if (putAway && !anyOpen()) barsAway();
        }
        el.inert = true;
        btn?.addEventListener("click", () => (panel.isOpen() ? panel.close() : panel.open()));
        for (const c of el.querySelectorAll<HTMLElement>("[data-close]")) c.addEventListener("click", () => panel.close());
        panels.push({ el, panel, shut });
        return panel;
    }
    const anyOpen = (): boolean => panels.some((p) => p.panel.isOpen());
    const closePanels = (): boolean => {
        const was = anyOpen();
        for (const p of panels) p.panel.close();
        return was;
    };

    // Sidebar, with tabs.
    const tabs = [...sidebarEl.querySelectorAll<HTMLElement>("[role=tab]")];
    const selectTab = (name: string): void => {
        for (const t of tabs) {
            const on = t.dataset.tab === name;
            t.setAttribute("aria-selected", String(on));
            t.tabIndex = on ? 0 : -1;
            const p = maybeId(t.getAttribute("aria-controls") ?? "");
            if (p) p.hidden = !on;
        }
        sidebarEl.dataset.tab = name;
        sidebarEl.dispatchEvent(new CustomEvent("cf:tab", { detail: name }));
    };
    for (const t of tabs) {
        t.addEventListener("click", () => selectTab(t.dataset.tab ?? ""));
        t.addEventListener("keydown", (e) => {
            const d = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
            if (!d) return;
            const next = tabs[(tabs.indexOf(t) + d + tabs.length) % tabs.length];
            if (next) {
                selectTab(next.dataset.tab ?? "");
                next.focus();
            }
        });
    }
    // Opened: the current chapter in view, and the keyboard on it (or on
    // the tab shown), so Tab and Enter go on from there.
    const sidebarPanel = makePanel(sidebarEl, maybeId("toc-btn"), () => {
        const current = sidebarEl.querySelector<HTMLElement>("[role=tabpanel]:not([hidden]) [aria-current]");
        current?.scrollIntoView({ block: "center" });
        (current ?? sidebarEl.querySelector<HTMLElement>("[role=tab][aria-selected=true]"))?.focus({ preventScroll: true });
    });
    const sidebar: Sidebar = {
        ...sidebarPanel,
        show(tab) {
            selectTab(tab);
            sidebarPanel.open();
        },
    };
    selectTab(tabs[0]?.dataset.tab ?? "contents");

    const settings = makePanel(sheetEl, maybeId("settings-btn"));
    bindSettingControls(sheetEl);
    setupKeepAwake();

    document.addEventListener("keydown", (e) => {
        if (modalOpen()) return; // Escape there closes the dialog, nothing else
        if (e.key === "Escape") {
            if (!closePanels() && !stowPeeking()) setBars(!barsHidden());
        } else if (e.key === "Tab" && barsHidden()) {
            showBars(); // the controls are in the bars
        }
    });

    // A press outside an open panel (and outside the bars, whose buttons
    // toggle them) closes it, and the click it turns into does nothing else.
    let dismissedAt = 0;
    document.addEventListener(
        "pointerdown",
        (e) => {
            const t = e.target;
            if (!anyOpen() || !(t instanceof Element)) return;
            if (t.closest(".r-bar") || panels.some((p) => p.panel.isOpen() && p.el.contains(t))) return;
            closePanels();
            dismissedAt = e.timeStamp;
        },
        true,
    );
    document.addEventListener(
        "click",
        (e) => {
            if (dismissedAt && e.timeStamp - dismissedAt < 1000) {
                e.stopPropagation();
                e.preventDefault();
            }
            dismissedAt = 0;
        },
        true,
    );

    // ---- position ---------------------------------------------------------

    const label = byId("progress-label");
    const mini = byId("reader-mini");
    const scrubber = byId("scrubber", HTMLInputElement);
    scrubber.max = String(SCRUB_MAX);
    let scrubbing = false;
    let positionText = "";
    scrubber.addEventListener("input", () => {
        scrubbing = true;
        const preview = opts.onScrub(Number(scrubber.value) / SCRUB_MAX, false);
        if (preview) label.textContent = preview;
    });
    scrubber.addEventListener("change", () => {
        scrubbing = false;
        label.textContent = positionText;
        opts.onScrub(Number(scrubber.value) / SCRUB_MAX, true);
    });

    const chapter = byId("chapter-title");
    const status = maybeId("sync-status");
    const toastEl = byId("reader-toast");
    let heardChapter: string | null = null;
    let toastTimer: ReturnType<typeof setTimeout> | undefined;

    return {
        sidebar,
        settings,
        barsHidden,
        showBars,
        hideBars,
        toggleBars: () => {
            if (stowPeeking()) return;
            if (barsHidden()) showBars();
            else hideBars();
        },
        pointerAt,
        closePanels,
        setChapter(text, name = text) {
            chapter.textContent = text;
            chapter.hidden = !text;
            // Screen readers hear a new chapter, not every page (the
            // scrubber's value says where in the book, when asked). Not the
            // first, which the page title already says.
            if (name === null) return;
            if (heardChapter !== null && name && name !== heardChapter) announce(name);
            heardChapter = name;
        },
        setPosition(text, fraction) {
            if (text !== positionText) pageTurned();
            positionText = text;
            if (mini.textContent !== text) {
                mini.textContent = text;
                // Restart the PDF reader's fade (web/reader.css).
                mini.classList.remove("flash");
                void mini.offsetWidth;
                mini.classList.add("flash");
            }
            if (scrubbing) return;
            label.textContent = text;
            if (fraction !== undefined) {
                scrubber.value = String(Math.round(fraction * SCRUB_MAX));
                scrubber.setAttribute("aria-valuetext", text);
            }
        },
        setScrubbable(on) {
            scrubber.disabled = !on;
        },
        setStatus(text) {
            if (status) status.textContent = text;
        },
        toast(text) {
            toastEl.textContent = text;
            toastEl.classList.add("show");
            clearTimeout(toastTimer);
            toastTimer = setTimeout(() => toastEl.classList.remove("show"), 2200);
        },
    };
}

/**
 * For a signed-out reader: the top bar's Sign in. After signing in (or
 * creating an account) it comes straight back to this page, marked so the
 * reader adds what was read here to the account (syncGuestBook,
 * guest-sync.ts).
 */
export function offerSignIn(): void {
    const link = document.getElementById("reader-signin");
    if (!(link instanceof HTMLAnchorElement)) return;
    const back = new URL(location.href);
    back.searchParams.set(SYNC_PARAM, "1");
    link.href = `/login?next=${encodeURIComponent(back.pathname + back.search)}`;
    link.hidden = false;
}
