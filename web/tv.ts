// TV mode: the whole app by remote. Loaded only where <html data-tv> is set
// (appHead's inline script, sw.go): in the Fire TV app, or in any browser
// with localStorage "cf-tv" = "1", for testing with a keyboard.
//
//   arrows          ← → along a line, ↑ ↓ to the next one (tv-focus.ts)
//   Select (Enter)  press it; on a book's page, show or hide the bars
//   Back (Escape)   close what's open, then go back, then leave the app
//   Menu            ☰, or a book's bars
//   Play/Pause      read the open book, read aloud, pause
//   Rewind, Fast Forward   a screen of books, the book beside this one, a
//                   page, or a sentence while reading aloud
//
// It presses the page's own controls and never does their work itself, so
// what the buttons do is the web app's business. The keys the page's parts
// already handle (the grid's cards, menus, sliders) stay theirs: arrows are
// taken here last (bubbling), except in the book popup, where ← and →
// would otherwise change the book.

import { el, modalOpen } from "./dom.js";
import { inShell, onShell, tellShell } from "./shell.js";
import { followClosely, glideBy, glideIntoView, gliding, readyToSlide, toGo } from "./tv-glide.js";
import { beside, columnOf, nextLine, type Box, type Dir, type Stop } from "./tv-focus.js";

type Button = "back" | "menu" | "play" | "rewind" | "forward";

const ARROWS: Record<string, Dir> = { ArrowLeft: "left", ArrowRight: "right", ArrowUp: "up", ArrowDown: "down" };
const BUTTONS: Record<string, Button> = {
    Escape: "back",
    GoBack: "back",
    BrowserBack: "back",
    ContextMenu: "menu",
    MediaPlayPause: "play",
    MediaRewind: "rewind",
    MediaFastForward: "forward",
};

const inReader = (): boolean => document.body.classList.contains("reader-page");
const find = (selector: string): HTMLElement | null => document.querySelector<HTMLElement>(selector);
const last = (selector: string): HTMLElement | null => [...document.querySelectorAll<HTMLElement>(selector)].pop() ?? null;
const shown = (e: Element | null): e is HTMLElement =>
    e instanceof HTMLElement && e.getClientRects().length > 0 && !e.closest("[inert], [hidden]") && getComputedStyle(e).visibility !== "hidden";

/** The control with the focus, or null when it's on the page itself. */
function focused(): HTMLElement | null {
    const a = document.activeElement;
    return a instanceof HTMLElement && a !== document.body && a.tagName !== "IFRAME" && shown(a) ? a : null;
}

// ---- moving the focus ------------------------------------------------------

const CONTROLS = "a[href], button, input, select, textarea, summary, [tabindex]";
/** The links of an aggregate page, in reading order, and its groups of lines (aggregate.ts groupLines). */
const CLOUD = ".agg-cloud";
const LINES = "agg-lines";
/** Bars that stay on screen: reached only when the page has nothing more that way. */
const FIXED = ".site-bar, .page-head";
/** A panel that stays on screen beside the page: from the page, sideways only. */
const RAIL = ".filter-rail";
const READER_PANEL = ".r-sidebar.open, .r-sheet.open";

/** The part of the page the focus stays in: the topmost thing that's open. */
function scope(): HTMLElement {
    const over = last("dialog:modal") ?? last("[popover]:popover-open") ?? last(".modal-overlay.open") ?? last(READER_PANEL);
    return over ?? focused()?.closest<HTMLElement>(".nav-open .tb-nav, .tb-menu-list") ?? document.body;
}

function isStop(e: HTMLElement): boolean {
    if ((e as HTMLButtonElement).disabled || (e.tabIndex < 0 && e.getAttribute("role") !== "tab")) return false;
    // A card is one stop: what its small buttons do is in the popup.
    const card = e.closest(".book");
    if (card && !e.classList.contains("book-link") && card.querySelector(".book-link")) return false;
    // The popup's arrows: Rewind and Fast Forward press them.
    return !e.matches(".r-handle, .modal-nav");
}

interface Found {
    item: HTMLElement;
    box: DOMRect;
}

/**
 * The controls at least partly between two heights on screen. With from,
 * going up or down from there: of each cloud, only the lines nearest to it,
 * however far off they are, as none behind those can be nearer.
 */
function controls(within: HTMLElement, top: number, bottom: number, from?: Box): Found[] {
    const found: Found[] = [];
    const add = (item: HTMLElement): void => {
        const box = item.getBoundingClientRect();
        if ((box.width > 0 || box.height > 0) && box.bottom >= top && box.top <= bottom && isStop(item)) found.push({ item, box });
    };
    const look = (part: Element): void => {
        if (part.matches(CLOUD)) {
            if (!part.getClientRects().length) return;
            const cloud = part.getBoundingClientRect();
            const reach = from ? Math.max(0, cloud.top - from.bottom, from.top - cloud.bottom) + innerHeight / 4 : Infinity;
            cloudRun(part, Math.max(top, from ? from.top - reach : -Infinity), Math.min(bottom, from ? from.bottom + reach : Infinity)).forEach(add);
        } else if (part.querySelector(CLOUD)) {
            for (const child of part.children) {
                if (child instanceof HTMLElement && child.matches(CONTROLS)) add(child);
                look(child);
            }
        } else {
            part.querySelectorAll<HTMLElement>(CONTROLS).forEach(add);
        }
    };
    look(within);
    return found;
}

/**
 * The links of a cloud (the Authors page has thousands) around those heights,
 * found by halving, as they're in reading order: asking each one where it is
 * at every press is slow on a TV.
 */
function cloudRun(cloud: Element, top: number, bottom: number): HTMLElement[] {
    const kids = cloud.children;
    // A line's links differ in size, so their edges aren't quite in order.
    const line = 80;
    let from = 0;
    for (let to = kids.length; from < to; ) {
        const mid = (from + to) >> 1;
        if (kids[mid]!.getBoundingClientRect().bottom < top - line) from = mid + 1;
        else to = mid;
    }
    const run: HTMLElement[] = [];
    for (let k: Element | null = kids[from] ?? null; k && k.getBoundingClientRect().top <= bottom + line; k = k.nextElementSibling) {
        if (k.classList.contains(LINES)) run.push(...cloudRun(k, top, bottom));
        else if (k instanceof HTMLElement && k.matches(CONTROLS)) run.push(k);
    }
    return run;
}

/** A held arrow has run ahead of the glide: the control with the focus isn't all on the screen yet. */
function ahead(): boolean {
    const r = gliding() ? focused()?.getBoundingClientRect() : undefined;
    return !!r && (r.bottom > innerHeight || r.top < 0 || r.right > innerWidth || r.left < 0);
}

/**
 * ↑ and ↓ held go a line of books this often (ms). A remote sends 20 presses
 * a second, more than a TV can draw lines for: they'd pile up, run to the
 * last line drawn, and stop there until the next ones are.
 */
const LINE_EVERY = 100;
/** The arrow that's down, and when it last moved. */
let down = { key: "", at: -Infinity };

/** An arrow held down is to wait. Not by e.repeat alone: a Fire TV's remote doesn't set it. */
function tooSoon(e: KeyboardEvent): boolean {
    const held = e.repeat || e.key === down.key;
    const now = performance.now();
    const lines = (e.key === "ArrowUp" || e.key === "ArrowDown") && !!focused()?.closest(".book") && !modalOpen();
    if (lines ? held && now - down.at < LINE_EVERY : e.repeat && ahead()) return true;
    down = { key: e.key, at: now };
    followClosely(held && lines);
    return false;
}
addEventListener("keyup", () => (down.key = ""), true);
addEventListener("blur", () => (down.key = "")); // the window's: capturing, it would be every control's

function focusOn(e: HTMLElement): void {
    e.focus({ preventScroll: true });
    // A cloud's lines are short and many, and scrolling a long page is slow
    // on a TV: only once the focus gets near the edge of the screen.
    if (e.closest(CLOUD)) {
        const r = e.getBoundingClientRect();
        if (r.top > innerHeight / 4 && r.bottom < innerHeight * 0.8) return;
    }
    // Cards are centred by the focusin listener below, whoever focused them.
    // A bar itself never scrolls, but the menus that hang off it do.
    // Menus, panels and the popup just step: their lines are short.
    if (e.closest(".tb-nav, .tb-menu-list")) e.scrollIntoView({ block: "nearest", inline: "nearest" });
    else if (e.matches(".book-link") || e.closest(FIXED)) return;
    else if (scope() === document.body) glideIntoView(e, { block: "center", inline: "nearest" });
    else e.scrollIntoView({ block: "nearest", inline: "nearest" });
}

/**
 * Up or down past text with nothing to focus (a long description): scroll it
 * rather than jump over it. True if it scrolled.
 */
function readOn(from: HTMLElement, to: HTMLElement | undefined, dir: Dir): boolean {
    if (dir !== "up" && dir !== "down") return false;
    const popup = last(".modal-overlay.open");
    if (scope() !== popup && scope() !== document.body) return false;
    const main = popup?.querySelector<HTMLElement>(".book-page-main");
    const scroller = main && main.scrollHeight > main.clientHeight ? main : (popup?.querySelector<HTMLElement>(".modal-content") ?? document.documentElement);
    const step = scroller.clientHeight * 0.4;
    // Mid-glide: as things will be at its end. The page itself is there already (tv-glide.ts).
    const lag = toGo(scroller, "scrollTop");
    const top = scroller.scrollTop + (scroller === document.documentElement ? 0 : lag);
    const room = dir === "down" ? scroller.scrollHeight - scroller.clientHeight - top : top;
    if (room < 1) return false;
    const r = to?.getBoundingClientRect();
    const f = from.getBoundingClientRect();
    if (dir === "down" ? r && r.top - lag < innerHeight + step : f.bottom - lag > 0 && r && r.bottom - lag > -step) return false;
    glideBy(scroller, dir === "down" ? step : -step);
    return true;
}

/** The column ↑ and ↓ keep to (columnOf): a line that has nothing in it doesn't change it. */
let column: number | null = null;

/** What of a control's surroundings tv-focus.ts needs: the elements it's in, from within down. */
function placed({ item, box }: Found, within: HTMLElement): Stop<HTMLElement> {
    const path: HTMLElement[] = [];
    for (let e: HTMLElement | null = item; e && e !== within; e = e.parentElement) path.push(e);
    // The page may still be sliding under the bars (tv-glide.ts): where it will be.
    const off = within !== document.body || item.closest(`${FIXED}, ${RAIL}`) ? 0 : toGo(document.documentElement, "scrollTop");
    return { item, box: { left: box.left, right: box.right, top: box.top - off, bottom: box.bottom - off }, path: path.reverse() };
}

/** Move the focus. False: there's nothing that way. */
function move(dir: Dir): boolean {
    const from = focused();
    const within = scope();
    if (!from || !within.contains(from)) return focusFirst(within);
    const here = placed({ item: from, box: from.getBoundingClientRect() }, within);
    // Sideways, only what's on screen: a line, or the column beside it.
    const across = dir === "left" || dir === "right";
    const page: Stop<HTMLElement>[] = [];
    const bars: Stop<HTMLElement>[] = [];
    const rail: Stop<HTMLElement>[] = [];
    const now = from.getBoundingClientRect();
    const top = across ? Math.min(0, now.top) : -Infinity;
    const bottom = across ? Math.max(innerHeight, now.bottom) : Infinity;
    for (const c of controls(within, top, bottom, across ? undefined : now)) {
        if (c.item === from) continue;
        (c.item.closest(FIXED) ? bars : c.item.closest(RAIL) ? rail : page).push(placed(c, within));
    }
    const inBar = !!from.closest(FIXED);
    const inRail = !!from.closest(RAIL);
    if (across) {
        // In a bar, sideways stays in it.
        for (const group of inBar ? [bars] : inRail ? [rail, page] : [page, rail]) {
            const to = beside(here, group.filter((s) => shown(s.item)), dir, (part) => placed({ item: part as HTMLElement, box: (part as Element).getBoundingClientRect() }, within).box);
            if (to) {
                focusOn(to);
                return true;
            }
        }
        return false;
    }
    column ??= columnOf(here.box);
    // Up from the page's top, or the rail's, are the bars; down from those, whatever is on screen.
    const groups = inBar ? (dir === "up" ? [bars] : [[...bars, ...rail, ...page]]) : dir === "up" ? [inRail ? rail : page, bars] : [inRail ? rail : page];
    for (const group of groups) {
        const to = nextLine(here, group.filter((s) => shown(s.item)), dir, column);
        if (group === groups[0] && !inRail && readOn(from, to, dir)) return true;
        if (to) {
            focusOn(to);
            return true;
        }
    }
    return inRail; // its end: the page behind it stays where it is
}

/** The first book on screen, else the first control. */
function focusFirst(within: HTMLElement): boolean {
    const onScreen = controls(within, 1, innerHeight - 1)
        .filter((c) => c.box.right > 0 && c.box.left < innerWidth && shown(c.item))
        .map((c) => c.item);
    const to =
        onScreen.find((e) => e.matches(".book-link")) ??
        onScreen.find((e) => !e.closest(FIXED)) ??
        onScreen[0] ??
        controls(within, -Infinity, Infinity).find((c) => shown(c.item))?.item;
    if (!to) return false;
    focusOn(to);
    return true;
}

document.addEventListener("focusin", (e) => {
    const link = e.target instanceof HTMLElement && e.target.matches(".book-link") ? e.target : null;
    if (!link) return;
    remember(link);
    if (starting) return;
    glideIntoView(link, { block: "center", inline: "nearest" });
});

// ---- where the focus was ---------------------------------------------------
// Coming back to a page (from the reader, from an author) starts on the card
// it was left from. Kept for this visit, per address.

const PLACE_KEY = "cf-tv-focus";
/** This page's address, without the grid's ?page, which follows the scrolling (app-htmx.ts). */
function address(): string {
    const q = new URLSearchParams(location.search);
    q.delete("page");
    return `${location.pathname}?${q}`;
}
let place: { card: string; row: string } | null = null;

const cardId = (card: HTMLElement): string => card.dataset["uuid"] ?? card.dataset["placeholder"] ?? card.dataset["seriesKey"] ?? "";

function remember(link: HTMLElement): void {
    const card = link.closest<HTMLElement>(".book");
    if (card) place = { card: cardId(card), row: card.closest("section[id]")?.id ?? "" };
}

addEventListener("pagehide", () => {
    if (!place) return;
    try {
        sessionStorage.setItem(PLACE_KEY, JSON.stringify({ at: address(), ...place }));
    } catch {
        /* storage blocked: start at the top next time */
    }
});

function savedPlace(): typeof place {
    try {
        const p = JSON.parse(sessionStorage.getItem(PLACE_KEY) ?? "null") as { at?: string; card?: string; row?: string } | null;
        return p?.at === address() && p.card ? { card: p.card, row: p.row ?? "" } : null;
    } catch {
        return null;
    }
}

function restore(p: NonNullable<typeof place>): boolean {
    const cards = [...document.querySelectorAll<HTMLElement>(".book")].filter((c) => cardId(c) === p.card);
    const card = cards.find((c) => (c.closest("section[id]")?.id ?? "") === p.row) ?? cards[0];
    const link = card?.querySelector<HTMLElement>(".book-link") ?? null;
    if (!shown(link)) return false;
    focusOn(link);
    return true;
}

/** Where a page starts: going on with the book being read (Discover), else the first book. */
const firstStop = (): HTMLElement | null =>
    [".spread-actions a", ".book-link"].map((s) => [...document.querySelectorAll<HTMLElement>(s)].find(shown)).find(Boolean) ?? null;

/** The page is opening: its rows come one by one, and nothing has been pressed. */
let starting = false;

/**
 * Something has the focus from the start, so the first press already moves:
 * the card left from, else the first stop. Rows above may still come in, so
 * until a key is pressed (or two seconds pass) it follows the first one.
 */
function start(): void {
    if (inReader()) {
        // The page itself: arrows turn it. How the bars go away isn't to be guessed.
        find(".r-top")?.append(el("p", { className: "tv-bars-hint" }, "Press ☰ to hide the bars"));
        return;
    }
    setTimeout(readyToSlide, 500);
    const saved = savedPlace();
    const until = performance.now() + 2000;
    let mine: HTMLElement | null = null;
    starting = !saved;
    addEventListener("keydown", () => (starting = false), { capture: true, once: true });
    const tryNow = (): void => {
        if (modalOpen() || (focused() && focused() !== mine)) starting = false;
        else if (saved && restore(saved)) return;
        else if (performance.now() > until) {
            starting = false;
            const first = firstStop();
            if (first && !focused()) focusOn(first);
            else if (!focused()) focusFirst(document.body);
        } else if (starting) {
            const first = firstStop();
            if (first && first !== mine) {
                mine = first;
                first.focus({ preventScroll: true });
                if (first.getBoundingClientRect().bottom > innerHeight) first.scrollIntoView({ block: "center" });
            }
        }
        if (starting || (saved && !focused() && !modalOpen())) setTimeout(tryNow, 50);
    };
    tryNow();
}

// ---- the buttons -----------------------------------------------------------

let sending = false;

/** Escape, as a keyboard would press it. True if something said it took it. */
function escape(): boolean {
    const e = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    sending = true;
    try {
        (document.activeElement ?? document.body).dispatchEvent(e);
    } finally {
        sending = false;
    }
    return e.defaultPrevented;
}

const barsShown = (): boolean => !document.body.classList.contains("bars-hidden");

/** Where the focus starts in the reader's top bar. */
const topOfBars = (): HTMLElement | null => find("#tts-btn") ?? find(".r-top button");

/** The reader's own Escape: closes a panel, else shows or hides the bars. */
function toggleBars(): void {
    // The bars go inert: the focus back on the page now, not a frame later.
    if (barsShown()) focused()?.blur();
    escape();
}

/**
 * Up or down in the reader's bars, and nothing more that way in that half of
 * the screen: on to the page, which puts the bars away. (From the page, up
 * and down bring them back, each at its own end.)
 */
function offTheBars(from: HTMLElement, dir: Dir): boolean {
    const middle = (e: HTMLElement): number => {
        const r = e.getBoundingClientRect();
        return (r.top + r.bottom) / 2;
    };
    const top = middle(from) < innerHeight / 2;
    if (dir !== (top ? "down" : "up")) return false;
    const group = controls(document.body, -Infinity, Infinity).filter(({ item }) => item !== from && shown(item) && middle(item) < innerHeight / 2 === top);
    const here = placed({ item: from, box: from.getBoundingClientRect() }, document.body);
    if (nextLine(here, group.map((c) => placed(c, document.body)), dir, 0)) return false;
    toggleBars();
    return true;
}

function back(): void {
    const dialog = last("dialog:modal") as HTMLDialogElement | null;
    if (dialog) {
        // As Escape does: whoever listens for cancel may refuse.
        if (dialog.dispatchEvent(new Event("cancel", { cancelable: true }))) dialog.close();
        return;
    }
    const popover = last("[popover]:popover-open");
    if (popover) {
        popover.hidePopover();
        return;
    }
    if (inReader()) {
        if (find(READER_PANEL)) escape();
        else find(".btn-back")?.click();
        return;
    }
    const open = find('.modal-overlay.open, .site-bar [aria-expanded="true"], .page-head [aria-expanded="true"]');
    if (escape() || open) return;
    if (location.pathname === "/") {
        if (inShell()) tellShell({ type: "exit" });
    } else if (history.length > 1) history.back();
    else location.assign("/");
}

function menu(): void {
    if (inReader()) {
        const panel = find(READER_PANEL);
        toggleBars();
        if (!panel && barsShown()) topOfBars()?.focus();
        return;
    }
    if (modalOpen()) return;
    const btn = find(".tb-menu-btn");
    if (shown(btn)) btn.click();
    const to = [...document.querySelectorAll(".tb-nav a")].find(shown);
    if (to) focusOn(to as HTMLElement);
    else if (btn) btn.focus();
}

/** Read aloud is open, playing or paused. Its controls hide with the bars, so not whether they show. */
const readingAloud = (): boolean => find("#tts-bar")?.hidden === false;

function play(): void {
    if (inReader()) find(readingAloud() ? "#tts-play" : "#tts-btn")?.click();
    else find(".modal-overlay.open .cover-link, .book-view .cover-link")?.click();
}

/** A button held down goes by a sentence this often (ms), so it can be followed. */
const SENTENCE_EVERY = 120;
let sentence = { at: -Infinity, dir: 0 };

/** Rewind (-1) and Fast Forward (1). */
function skip(dir: 1 | -1): void {
    if (inReader()) {
        if (readingAloud()) {
            const now = performance.now();
            if (dir === sentence.dir && now - sentence.at < SENTENCE_EVERY) return;
            sentence = { at: now, dir };
            find(dir > 0 ? "#tts-forward" : "#tts-back")?.click();
        } else find(dir > 0 ? "#next-btn" : "#prev-btn")?.click();
        return;
    }
    if (find(".modal-overlay.open")) {
        const beside = find(`.modal-overlay.open .modal-nav[data-step="${dir}"]`);
        if (shown(beside)) beside.click();
        return;
    }
    if (modalOpen()) return;
    // A screen of books, and the focus on one of them once they're drawn.
    scrollBy({ top: dir * innerHeight * 0.8, behavior: "auto" });
    focused()?.blur();
    let tries = 0;
    const settle = (): void => {
        if (focused() || modalOpen()) return;
        const mid = innerHeight / 2;
        const links = [...document.querySelectorAll<HTMLElement>(".book-link")].filter((e) => {
            const r = e.getBoundingClientRect();
            return r.top < innerHeight && r.bottom > 0 && shown(e);
        });
        const off = (e: HTMLElement): number => {
            const r = e.getBoundingClientRect();
            return Math.abs((r.top + r.bottom) / 2 - mid) * 10 + r.left;
        };
        const to = links.sort((a, b) => off(a) - off(b))[0];
        if (to) focusOn(to);
        else if (tries++ < 40) setTimeout(settle, 50);
    };
    requestAnimationFrame(settle);
}

function press(button: Button): void {
    switch (button) {
        case "back":
            return back();
        case "menu":
            return menu();
        case "play":
            return play();
        case "rewind":
            return skip(-1);
        case "forward":
            return skip(1);
    }
}

// ---- the keys --------------------------------------------------------------

const TYPED = "input:not([type=checkbox], [type=radio], [type=range], [type=button], [type=submit]), textarea, [contenteditable=true]";

/** Left or right in a text field: the caret's, unless it's at that end already. */
function caretMoves(t: Element, dir: Dir): boolean {
    if (!t.matches(TYPED) || (dir !== "left" && dir !== "right")) return false;
    const f = t as HTMLInputElement;
    let at: number | null = null;
    try {
        at = f.selectionStart;
    } catch {
        /* a kind of field with no caret to ask about */
    }
    return at !== null && (dir === "left" ? at > 0 : at < f.value.length);
}

/**
 * The rating stars, while Select has them set by ← and →. Otherwise arrows
 * only pass over them: their own keys rate the book at once (rating.ts).
 */
let adjusting: HTMLElement | null = null;

function adjust(slider: HTMLElement | null): void {
    adjusting?.removeAttribute("data-tv-adjusting");
    adjusting = slider;
    slider?.setAttribute("data-tv-adjusting", "");
}

document.addEventListener("focusout", (e) => {
    if (e.target === adjusting) adjust(null);
});

const plain = (e: KeyboardEvent): boolean => !(e.altKey || e.ctrlKey || e.metaKey || e.shiftKey);

function take(e: KeyboardEvent): void {
    e.preventDefault();
    e.stopImmediatePropagation();
}

addEventListener(
    "keydown",
    (e) => {
        if (sending || !plain(e)) return;
        // ↑ and ↓ after each other keep the column they started in, whoever moves the focus.
        if (e.key !== "ArrowUp" && e.key !== "ArrowDown") column = null;
        else if (column === null && focused()) column = columnOf(focused()!.getBoundingClientRect());
        if (ARROWS[e.key] && tooSoon(e)) return take(e);
        const button = BUTTONS[e.key];
        if (button) {
            take(e);
            if (button === "back" && adjusting) return adjust(null);
            if (!e.repeat || button === "rewind" || button === "forward") press(button);
            return;
        }
        const t = e.target instanceof HTMLElement ? e.target : document.body;
        const dir = ARROWS[e.key];
        const onPage = !focused();

        if (inReader() && onPage && !find(READER_PANEL) && !modalOpen()) {
            if (e.key === "Enter") {
                take(e);
                toggleBars();
            } else if (dir === "up" || dir === "down") {
                take(e);
                if (!barsShown()) toggleBars();
                const to = dir === "up" ? topOfBars() : find(readingAloud() ? "#tts-play" : "#next-btn");
                to?.focus();
            }
            return;
        }
        if (t.matches("[role=slider]:not(input)")) {
            if (e.key === "Enter") {
                take(e);
                adjust(adjusting ? null : t);
            } else if (dir && !(adjusting && (dir === "left" || dir === "right"))) {
                take(e);
                adjust(null);
                move(dir);
            }
            return;
        }
        // Enter does nothing by itself on these.
        if (e.key === "Enter" && t.matches("input[type=checkbox], input[type=radio]")) {
            take(e);
            t.click();
        } else if (e.key === "Enter" && t instanceof HTMLSelectElement) {
            take(e);
            try {
                t.showPicker();
            } catch {
                /* the browser opens it only its own way */
            }
        } else if ((dir === "left" || dir === "right") && last(".modal-overlay.open") === scope()) {
            // The popup's own ← and → change the book; here they move in it.
            if (caretMoves(t, dir) || t.closest("[role=radiogroup], [role=menu], [role=listbox]")) return;
            take(e);
            move(dir);
        }
    },
    true,
);

addEventListener("keydown", (e) => {
    const dir = ARROWS[e.key];
    if (!dir || sending || e.defaultPrevented || !plain(e)) return;
    const t = e.target instanceof HTMLElement ? e.target : document.body;
    const across = dir === "left" || dir === "right";
    if (caretMoves(t, dir)) return;
    if (across && t.matches("input[type=range], [role=tab], [role=slider]")) return; // theirs
    if (inReader() && !focused() && !find(READER_PANEL) && !modalOpen()) return; // the page turns
    if (inReader() && focused() && !find(READER_PANEL) && !modalOpen() && offTheBars(t, dir)) return e.preventDefault();
    // Kept even with nothing that way: a key left to it, Android's WebView
    // moves the focus with, to a control of its own choosing. (From the first
    // book of a row, ← went to one further on, and round again while held.)
    if (move(dir) || focused()) e.preventDefault();
});

// The remote has no pointer to take the focus back out of a chapter's frame.
addEventListener("blur", () => {
    setTimeout(() => {
        if (document.activeElement instanceof HTMLIFrameElement) document.activeElement.blur();
    });
});

onShell("button", (m) => {
    const button = String(m["button"]);
    if (!Object.values(BUTTONS).includes(button as Button)) return;
    tellShell({ type: "handled", id: m["id"] });
    if (button === "back" && adjusting) adjust(null);
    else press(button as Button);
});
tellShell({ type: "ready" });

if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", start, { once: true });
else start();
