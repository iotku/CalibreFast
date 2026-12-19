/**
 * The list view: the grid (app-htmx.ts) as one column of rows, with
 * the column heads held under the page's sticky heading
 * (templates/book-list.html).
 * The grid keeps doing what it does (rows are fetched and rendered around
 * the screen); this module builds the rows and owns the selection:
 *
 *   ↑/↓, PgUp/PgDn, Home/End  move it, scrolling it into view
 *   Enter                     opens the selected book's popup (a
 *                             placeholder's or a series' page)
 *   a click                   selects (and shows the book in the details
 *                             pane, book-pane.ts); with no pane, opens it
 *   a click on the selected   opens its popup (so a double click does too)
 *   Ctrl+click, long press    selecting several (select-books.ts)
 *
 * The view is a cookie (main.go listViewCookie), so the server draws the
 * page in it from the start, on every page of books (book_view.go). The
 * page scrolls, as with covers, the heads held under its name. Each page's
 * rows come from its own API, in its own order (?fields=list: browse.go,
 * userdata.go serveUUIDList, search.go).
 *
 * Columns: the cover, Title and Author always; then those of COLUMNS the
 * user chose (Columns, kept in localStorage), and no others. The list
 * scrolls sideways (heads and rows together, not the page) when they don't
 * fit. Every row carries every column; body[data-list-cols] says which
 * show, and --bl-cols lays them out. A head's right edge resizes its column
 * (a drag, or ←/→ on the focused handle; a double click, the usual width),
 * kept in localStorage too.
 *
 * Every value is book metadata: text only (el, textContent).
 */

import { el, icon, lineIcon, modalOpen, safeUrl } from "./dom.js";
import type { Book } from "./types.js";
import { coverUrl, seriesLabel } from "./utils.js";
import { paneActive, prefetchPane, showEntryInPane, showInPane } from "./book-pane.js";
import { prefetchPopup } from "./modal.js";
import { reverseSort, sortBy } from "./grid-sort.js";

/** A list row's book: a grid entry and the rest (browse.go listBook). */
export interface ListBook extends Book {
    series?: string;
    rating?: number; // 0–10 half-stars
    added?: string; // YYYY-MM-DD
    formats?: string[];
    publisher?: string;
    tags?: string[];
    languages?: string[];
}

interface Column {
    key: string; // its class is bl-<key>, in the rows and templates/book-list.html
    label: string;
    track: string; // its grid track
    min: number; // px it needs
    text(b: ListBook): string;
}

/** A pubdate's year; none for Calibre's "unknown" (year 101) or a blank one. */
function year(pubdate: string | undefined): string {
    const y = (pubdate ?? "").slice(0, 4);
    return /^\d{4}$/.test(y) && y !== "0101" ? y : "";
}

const ratingText = (r: number): string => {
    const stars = Math.round(r / 2);
    return stars > 0 ? "★".repeat(stars) + "☆".repeat(5 - stars) : "";
};

/** The columns after Author, in their order (templates/book-list.html has their heads). */
const COLUMNS: Column[] = [
    { key: "series", label: "Series", track: "minmax(120px, 2fr)", min: 120, text: (b) => (b.series ? `${b.series} #${formatIndex(b.series_index)}` : "") },
    { key: "rating", label: "Rating", track: "88px", min: 88, text: (b) => ratingText(b.rating ?? 0) },
    { key: "added", label: "Added", track: "96px", min: 96, text: (b) => b.added ?? "" },
    { key: "published", label: "Published", track: "80px", min: 80, text: (b) => year(b.pubdate) },
    { key: "publisher", label: "Publisher", track: "minmax(120px, 2fr)", min: 120, text: (b) => b.publisher ?? "" },
    { key: "tags", label: "Tags", track: "minmax(160px, 2fr)", min: 160, text: (b) => (b.tags ?? []).join(", ") },
    { key: "lang", label: "Language", track: "minmax(90px, 1fr)", min: 90, text: (b) => (b.languages ?? []).join(", ") },
    { key: "formats", label: "Formats", track: "84px", min: 84, text: (b) => (b.formats ?? []).map((f) => f.toUpperCase()).join(" ") },
];

/** Title and Author: always there, after the cover. */
const FIXED: Pick<Column, "key" | "track" | "min">[] = [
    { key: "title", track: "minmax(120px, 3fr)", min: 120 },
    { key: "author", track: "minmax(80px, 2fr)", min: 80 },
];
const COVER_TRACK = "36px";
const GAP = 12; // book-list.css column-gap
const PADDING = 20; // its row padding, both sides
const PINS_KEY = "cf-list-columns";
const WIDTHS_KEY = "cf-list-widths";
/** The least a resized column keeps, and the most it takes. */
const MIN_WIDTH = 48;
const MAX_WIDTH = 1200;

/** What the list needs from the grid (app-htmx.ts). */
export interface ListGrid {
    total: number;
    /** Book i's row, if it's in the DOM. */
    row(i: number): HTMLElement | undefined;
    /** Book i, if its page has arrived (else asks for it). */
    book(i: number): ListBook | undefined;
    /** Where row i's top is, from the top of #books; and the row pitch. */
    rowTop(i: number): number;
    rowHeight(): number;
    /** The part of the list on screen (under the heads), as rowTop measures. */
    visible(): { top: number; bottom: number };
    /** Scroll the page by dy px. */
    scrollBy(dy: number): void;
}

const VIEW_COOKIE = "cf-view"; // main.go listViewCookie

export const listMode = document.body.classList.contains("view-list");

let grid: ListGrid | null = null;
let selected = -1;
let pending = false; // the selected book's page hadn't arrived: show it when it does

/** An entry on a list that isn't a library book. */
interface Entry {
    kind: string; // what it is: "Not in library", "Series · 5 books"
    title: string;
    href: string; // its page
    cover: string; // its picture's URL, "" for none
}

/** A row's entry, when it isn't a library book: a placeholder, or a shelf's whole series (as bookCard draws them). */
function entryOf(book: ListBook): Entry | null {
    const s = book.series_card;
    if (s) return { kind: seriesLabel(s.count), title: s.name || book.title, href: s.href, cover: coverUrl(book) };
    const p = book.placeholder;
    if (p) return { kind: p.mine ? "Not in this library" : "Not in library", title: book.title, href: p.href, cover: p.cover ?? "" };
    return null;
}

/**
 * An entry's row: its picture, its name with what it is, and its author,
 * linking to its page; no other columns. Like its card, no data-uuid, so
 * reading marks pass it by (data-placeholder, data-series-key instead).
 */
function entryRow(book: ListBook, entry: Entry, i: number): HTMLElement {
    const link = el("a", { href: safeUrl(entry.href), className: "book-link bl-cover", tabIndex: -1 });
    if (entry.cover) link.append(el("img", { className: "book-cover loaded", src: safeUrl(entry.cover), alt: "" }));
    link.setAttribute("aria-label", `${entry.title || "Untitled"}, ${entry.kind}`);
    const row = el(
        "div",
        { className: "book book-row book-row--entry", id: `bl-row-${i}` },
        link,
        el("span", { className: "bl-title", title: entry.title }, entry.title || "Untitled", el("span", { className: "bl-note" }, entry.kind)),
        el("span", { className: "bl-author", textContent: book.authors, title: book.authors }),
        ...COLUMNS.map((c) => el("span", { className: `bl-${c.key}` })),
    );
    row.setAttribute("role", "option");
    if (book.placeholder) row.dataset["placeholder"] = book.uuid;
    else row.dataset["seriesKey"] = book.uuid;
    row.dataset["index"] = String(i);
    markRow(row, i);
    return row;
}

/** A book's row. i: its index in the list. */
export function listRow(book: ListBook, i: number, coverReady: boolean): HTMLElement {
    const entry = entryOf(book);
    if (entry) return entryRow(book, entry, i);
    const id = encodeURIComponent(book.uuid);
    const img = el("img", { className: coverReady ? "book-cover loaded" : "book-cover", alt: "" });
    if (coverReady) img.src = coverUrl(book);
    else {
        img.dataset["src"] = coverUrl(book);
        img.setAttribute("fetchpriority", "low");
    }
    img.dataset["id"] = book.uuid;
    const link = el("a", { href: `#book/${id}`, className: "book-link bl-cover", tabIndex: -1 }, img);
    link.setAttribute("hx-get", `/book/get/${id}`);
    link.setAttribute("hx-trigger", "none"); // the whole row preloads (onHover), not the link
    link.setAttribute("aria-label", book.title || "Untitled");

    const row = el(
        "div",
        { className: "book book-row", id: `bl-row-${i}` },
        link,
        el("span", { className: "bl-title", title: book.title }, book.title || "Untitled", ...(book.why ? [el("span", { className: "bl-note" }, book.why)] : [])),
        el("span", { className: "bl-author", textContent: book.authors || "Unknown Author", title: book.authors }),
        ...COLUMNS.map((c) => {
            const text = c.text(book);
            return el("span", { className: `bl-${c.key}`, textContent: text, title: c.key === "rating" ? "" : text });
        }),
    );
    row.setAttribute("role", "option");
    row.dataset["uuid"] = book.uuid;
    row.dataset["index"] = String(i);
    markRow(row, i);
    return row;
}

function formatIndex(n: number): string {
    return Number.isInteger(n) ? String(n) : String(Math.round(n * 100) / 100);
}

/** A row was (re)rendered: mark it if it's the selected one. */
export function markRow(row: HTMLElement, i: number): void {
    const on = i === selected;
    row.classList.toggle("is-current", on);
    row.setAttribute("aria-selected", String(on));
    if (on && pending && grid?.book(i)) {
        pending = false;
        showSelected();
    }
}

function showSelected(): void {
    const book = grid?.book(selected);
    if (!book) {
        pending = true;
        return;
    }
    if (paneActive()) {
        const entry = entryOf(book);
        if (entry) showEntryInPane(book.uuid, entry);
        else showInPane(book.uuid);
        prefetchNeighbours();
    }
    document.getElementById("books")?.setAttribute("aria-activedescendant", `bl-row-${selected}`);
}

function select(i: number, scroll = true): void {
    if (!grid || !grid.total) return;
    i = Math.max(0, Math.min(grid.total - 1, i));
    const old = selected;
    selected = i;
    if (old >= 0) {
        const r = grid.row(old);
        if (r) markRow(r, old);
    }
    const r = grid.row(i);
    if (r) markRow(r, i);
    if (scroll) scrollIntoView(i);
    showSelected();
}

function scrollIntoView(i: number): void {
    if (!grid) return;
    const top = grid.rowTop(i);
    const h = grid.rowHeight();
    const view = grid.visible();
    if (top < view.top) grid.scrollBy((i === 0 ? 0 : top) - view.top);
    else if (top + h > view.bottom) grid.scrollBy(top + h - view.bottom);
}

/** The first row on screen, under the heading. */
function firstOnScreen(): number {
    if (!grid) return 0;
    return Math.max(0, Math.ceil((grid.visible().top - grid.rowTop(0)) / grid.rowHeight()));
}

/** The selected book's popup: through its link, so the popup and history act as on a click. */
function openSelected(): void {
    const link = grid?.row(selected)?.querySelector<HTMLAnchorElement>(".book-link");
    if (!link) return;
    opening = true;
    link.click();
    opening = false;
}
let opening = false;

function onKey(e: KeyboardEvent): void {
    if (!grid || e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey) return;
    if (modalOpen() || document.body.classList.contains("selecting")) return;
    const t = e.target;
    if (t instanceof Element && t.closest("input, textarea, select, button, [contenteditable], .filter-rail, .book-pane")) return;
    const view = grid.visible();
    const viewH = view.bottom - view.top;
    const screen = Math.max(1, Math.floor(viewH / grid.rowHeight()) - 1);
    const from = selected < 0 ? firstOnScreen() - 1 : selected;
    let to: number;
    switch (e.key) {
        case "ArrowDown":
            to = from + 1;
            break;
        case "ArrowUp":
            to = selected < 0 ? firstOnScreen() : from - 1;
            break;
        case "PageDown":
            to = from + screen;
            break;
        case "PageUp":
            to = from - screen;
            break;
        case "Home":
            to = 0;
            break;
        case "End":
            to = grid.total - 1;
            break;
        case "Enter":
            if (selected < 0) return;
            e.preventDefault();
            openSelected();
            return;
        default:
            return;
    }
    e.preventDefault(); // not the page's own scroll (nor the grid's Home/End)
    select(to);
}

function onClick(e: MouseEvent): void {
    if (!e.isTrusted || opening || !grid || e.defaultPrevented || document.body.classList.contains("selecting")) return;
    if (e.ctrlKey || e.metaKey || e.shiftKey || e.button !== 0) return; // a new tab, the browser's
    const target = e.target instanceof Element ? e.target : null;
    const row = target?.closest<HTMLElement>(".book-row");
    if (!row || target?.closest(".cover-actions")) return;
    const i = Number(row.dataset["index"]);
    if (!Number.isInteger(i)) return;
    if (paneActive()) {
        e.preventDefault(); // the pane, not the popup
        if (i === selected) openSelected(); // a second click: the whole book
        else select(i, false);
        return;
    }
    select(i, false);
    if (!target?.closest(".book-link")) openSelected(); // the whole row opens it
}

/* ------------------------------------------------------------------ */
/* Preloading: what a click or an arrow key will show, fetched ahead  */
/* ------------------------------------------------------------------ */

/** Hover this long on a row before its book is fetched: not every row the pointer crosses. */
const HOVER_MS = 60;
/** The selection this long in place before the rows either side are fetched (not while an arrow is held). */
const NEIGHBOURS_MS = 250;

let hoverTimer: ReturnType<typeof setTimeout> | undefined;
let neighbourTimer: ReturnType<typeof setTimeout> | undefined;

/** What a click on row i opens: the pane, or (the selected row, or no pane) the popup. */
function prefetchRow(i: number): void {
    const book = grid?.book(i);
    if (!book || entryOf(book)) return; // a link to its page: nothing to fetch
    if (paneActive() && i !== selected) prefetchPane(book.uuid);
    else prefetchPopup(book.uuid);
}

function onHover(e: PointerEvent): void {
    if (document.body.classList.contains("selecting")) return;
    const row = e.target instanceof Element ? e.target.closest<HTMLElement>(".book-row") : null;
    clearTimeout(hoverTimer);
    if (!row) return;
    const i = Number(row.dataset["index"]);
    if (Number.isInteger(i)) hoverTimer = setTimeout(() => prefetchRow(i), HOVER_MS);
}

/** The panes of the books either side of the selection, for ↑ and ↓. */
function prefetchNeighbours(): void {
    clearTimeout(neighbourTimer);
    neighbourTimer = setTimeout(() => {
        if (!paneActive()) return;
        for (const i of [selected + 1, selected - 1]) {
            const book = grid?.book(i);
            if (book && !entryOf(book)) prefetchPane(book.uuid);
        }
    }, NEIGHBOURS_MS);
}

/** Reset list selection when the grid's contents are replaced in place (filter-rail.ts). */
export function resetListSelection(newTotal: number): void {
    if (!grid) return;
    grid.total = newTotal;
    selected = -1;
    pending = false;
    clearTimeout(hoverTimer);
    clearTimeout(neighbourTimer);
    document.getElementById("books")?.removeAttribute("aria-activedescendant");
}

/** The grid is ready in list mode: rows, keys, clicks. */
export function setupList(g: ListGrid, books: HTMLElement): void {
    grid = g;
    books.setAttribute("role", "listbox");
    books.setAttribute("aria-label", "Books");
    // One tab stop for the whole list: the arrows move the selection, which
    // screen readers follow through aria-activedescendant. Tabbed to with
    // nothing selected, the first row on screen is.
    books.tabIndex = 0;
    books.addEventListener("focus", () => {
        if (selected < 0 && books.matches(":focus-visible")) select(firstOnScreen(), false);
    });
    document.addEventListener("keydown", onKey);
    books.addEventListener("click", onClick);
    books.addEventListener("pointerover", onHover);
    books.addEventListener("pointerleave", () => clearTimeout(hoverTimer));
    // The columns that fit, again whenever the room changes (the window, the
    // rail, the details pane opening, or #books's scrollbar appearing).
    const ro = new ResizeObserver(() => layout());
    ro.observe(document.body);
    ro.observe(books);
    syncSideways(books);
    // The pane opened (or came back): show what's selected.
    document.addEventListener("cf:pane-ready", () => {
        if (selected >= 0) showSelected();
    });
}

/* ------------------------------------------------------------------ */
/* Columns                                                            */
/* ------------------------------------------------------------------ */

function pinned(): Set<string> {
    try {
        const keys = JSON.parse(localStorage.getItem(PINS_KEY) ?? "[]") as unknown;
        return new Set(Array.isArray(keys) ? keys.filter((k) => COLUMNS.some((c) => c.key === k)) : []);
    } catch {
        return new Set();
    }
}

function setPinned(keys: Set<string>): void {
    try {
        if (keys.size) localStorage.setItem(PINS_KEY, JSON.stringify([...keys]));
        else localStorage.removeItem(PINS_KEY);
    } catch {
        /* storage blocked: this page only */
    }
    layout();
}

/** Columns the user resized: key → px. */
let widths: Record<string, number> = (() => {
    try {
        const kept = JSON.parse(localStorage.getItem(WIDTHS_KEY) ?? "{}") as unknown;
        const out: Record<string, number> = {};
        if (kept && typeof kept === "object") {
            for (const [k, v] of Object.entries(kept)) {
                if (typeof v === "number" && Number.isFinite(v)) out[k] = clampWidth(v);
            }
        }
        return out;
    } catch {
        return {};
    }
})();

function clampWidth(px: number): number {
    return Math.round(Math.max(MIN_WIDTH, Math.min(MAX_WIDTH, px)));
}

function saveWidths(): void {
    try {
        if (Object.keys(widths).length) localStorage.setItem(WIDTHS_KEY, JSON.stringify(widths));
        else localStorage.removeItem(WIDTHS_KEY);
    } catch {
        /* storage blocked: this page only */
    }
}

/**
 * Which columns show (Title, Author and the chosen ones), their grid
 * tracks (a resized one at its width), and the least width they need.
 */
function layout(): void {
    if (!listMode) return;
    // The room the page gives the list: the window less the body's padding
    // (the layout's gutters, the docked rail and the pane are in it), not
    // the body's own width, which wide columns stretch (book-list.css).
    const css = getComputedStyle(document.body);
    const room = document.documentElement.clientWidth - parseFloat(css.paddingLeft) - parseFloat(css.paddingRight);
    const shown = pinned();
    const cols = [...FIXED, ...COLUMNS.filter((c) => shown.has(c.key))];
    let need = PADDING + 36;
    const tracks = [COVER_TRACK];
    for (const c of cols) {
        const w = widths[c.key];
        tracks.push(w ? `${w}px` : c.track);
        need += GAP + (w ?? c.min);
    }
    const body = document.body;
    body.dataset["listCols"] = cols
        .slice(FIXED.length)
        .map((c) => c.key)
        .join(" ");
    body.style.setProperty("--bl-cols", tracks.join(" "));
    body.style.setProperty("--bl-min", `${Math.ceil(need)}px`);
    // Wider than the room: the heads and rows scroll sideways (book-list.css).
    body.classList.toggle("list-wide", need > room);
}

/** The heads and the rows scroll sideways together: a swipe on either moves both. */
function syncSideways(books: HTMLElement): void {
    const head = document.querySelector<HTMLElement>(".book-list-head");
    if (!head) return;
    const follow = (from: HTMLElement, to: HTMLElement) => () => {
        if (to.scrollLeft !== from.scrollLeft) to.scrollLeft = from.scrollLeft;
    };
    head.addEventListener("scroll", follow(head, books), { passive: true });
    books.addEventListener("scroll", follow(books, head), { passive: true });
}

/**
 * The handles at the heads' right edges: a drag (mouse, pen or finger)
 * sets that column's width; ←/→ on a focused one by 16px (Shift: 64px);
 * a double click, or Delete, gives it back its usual width.
 */
function setupResize(): void {
    const minOf = (key: string): number => Math.max(MIN_WIDTH, [...FIXED, ...COLUMNS].find((c) => c.key === key)?.min ?? MIN_WIDTH);
    const set = (key: string, px: number | null, handle: HTMLElement): void => {
        if (px === null) delete widths[key];
        else widths[key] = Math.max(minOf(key), clampWidth(px));
        layout();
        const now = handle.parentElement?.getBoundingClientRect().width;
        if (now) handle.setAttribute("aria-valuenow", String(Math.round(now)));
    };
    for (const handle of document.querySelectorAll<HTMLElement>(".book-list-head .bl-resize")) {
        const cell = handle.parentElement;
        const key = cell?.dataset["col"];
        if (!cell || !key) continue;
        handle.setAttribute("aria-valuemin", String(minOf(key)));
        handle.setAttribute("aria-valuemax", String(MAX_WIDTH));
        handle.addEventListener("pointerdown", (e) => {
            if (e.button !== 0) return;
            e.preventDefault(); // no text selection, no scroll
            const startX = e.clientX;
            const startW = cell.getBoundingClientRect().width;
            handle.setPointerCapture(e.pointerId);
            document.body.classList.add("bl-resizing");
            let frame = 0;
            let x = startX;
            const move = (ev: PointerEvent): void => {
                x = ev.clientX;
                if (frame) return;
                frame = requestAnimationFrame(() => {
                    frame = 0;
                    set(key, startW + x - startX, handle);
                });
            };
            const end = (): void => {
                handle.removeEventListener("pointermove", move);
                handle.removeEventListener("pointerup", end);
                handle.removeEventListener("pointercancel", end);
                document.body.classList.remove("bl-resizing");
                if (x !== startX) saveWidths();
            };
            handle.addEventListener("pointermove", move);
            handle.addEventListener("pointerup", end);
            handle.addEventListener("pointercancel", end);
        });
        handle.addEventListener("dblclick", () => {
            set(key, null, handle);
            saveWidths();
        });
        handle.addEventListener("keydown", (e) => {
            const step = e.shiftKey ? 64 : 16;
            const w = cell.getBoundingClientRect().width;
            if (e.key === "ArrowLeft") set(key, w - step, handle);
            else if (e.key === "ArrowRight") set(key, w + step, handle);
            else if (e.key === "Delete" || e.key === "Backspace") set(key, null, handle);
            else return;
            e.preventDefault();
            saveWidths();
        });
    }
}

/** Columns: a menu of the columns to show besides Title and Author. */
function setupColumnsMenu(): void {
    const btn = document.querySelector<HTMLButtonElement>(".list-columns-btn");
    if (!btn) return;
    btn.replaceChildren(icon(lineIcon(16), "M4 5h16v14H4zM10 5v14M15 5v14"));
    const menu = el("div", { className: "popover list-columns-menu", id: "list-columns-menu", hidden: true, role: "group", ariaLabel: "Columns to show" });
    btn.setAttribute("aria-controls", menu.id);
    const pins = pinned();
    const box = (text: string, checked: boolean, disabled: boolean, onChange?: (on: boolean) => void): HTMLElement => {
        const input = el("input", { type: "checkbox", checked, disabled });
        if (onChange) input.addEventListener("change", () => onChange(input.checked));
        return el("label", { className: "list-columns-item" }, input, ` ${text}`);
    };
    const reset = el("button", { type: "button", className: "btn-link list-columns-reset", textContent: "Usual widths" });
    reset.hidden = Object.keys(widths).length === 0;
    reset.addEventListener("click", () => {
        widths = {};
        saveWidths();
        layout();
        reset.hidden = true;
    });
    menu.append(
        el("p", { className: "list-columns-note", textContent: "Title and Author always show. The list scrolls sideways if the columns don't fit; drag a column's edge to resize it." }),
        box("Title", true, true),
        box("Author", true, true),
        ...COLUMNS.map((c) =>
            box(c.label, pins.has(c.key), false, (on) => {
                const now = pinned();
                if (on) now.add(c.key);
                else now.delete(c.key);
                setPinned(now);
            }),
        ),
        reset,
    );
    document.body.append(menu); // not in the heads, which may scroll (and clip it)
    const setShown = (open: boolean): void => {
        if (open) {
            reset.hidden = Object.keys(widths).length === 0;
            const r = btn.getBoundingClientRect();
            menu.style.top = `${Math.round(r.bottom + 6)}px`;
            menu.style.left = `${Math.round(Math.max(8, r.left))}px`;
        }
        menu.hidden = !open;
        btn.setAttribute("aria-expanded", String(open));
        if (open) menu.querySelector<HTMLInputElement>("input:not(:disabled)")?.focus();
    };
    // Its button moves with the heads: the menu closes rather than float apart.
    document.querySelector(".book-list-head")?.addEventListener("scroll", () => setShown(false), { passive: true });
    window.addEventListener("resize", () => setShown(false));
    window.addEventListener("scroll", () => setShown(false), { passive: true });
    btn.addEventListener("click", () => setShown(btn.getAttribute("aria-expanded") !== "true"));
    document.addEventListener("pointerdown", (e) => {
        if (!menu.hidden && e.target instanceof Node && !menu.contains(e.target) && !btn.contains(e.target)) setShown(false);
    });
    menu.addEventListener("keydown", (e) => {
        if (e.key !== "Escape") return;
        e.preventDefault();
        setShown(false);
        btn.focus();
    });
}

if (listMode) {
    layout();
    setupColumnsMenu();
    setupResize();
}

/* ------------------------------------------------------------------ */
/* The switch and the column heads                                    */
/* ------------------------------------------------------------------ */

const GRID_ICON = () => icon(lineIcon(16), ["rect", { x: 4, y: 4, width: 7, height: 7, rx: 1 }], ["rect", { x: 13, y: 4, width: 7, height: 7, rx: 1 }], ["rect", { x: 4, y: 13, width: 7, height: 7, rx: 1 }], ["rect", { x: 13, y: 13, width: 7, height: 7, rx: 1 }]);
const LIST_ICON = () => icon(lineIcon(16), "M9 6h11M9 12h11M9 18h11M4 6h.01M4 12h.01M4 18h.01");

function setView(view: "grid" | "list"): void {
    document.cookie = view === "list" ? `${VIEW_COOKIE}=list; Path=/; Max-Age=31536000; SameSite=Lax` : `${VIEW_COOKIE}=; Path=/; Max-Age=0; SameSite=Lax`;
    const params = new URLSearchParams(window.location.search);
    params.delete("page"); // the rows' pages aren't the covers'
    const q = params.toString();
    window.location.assign(window.location.pathname + (q ? `?${q}` : ""));
}

for (const btn of document.querySelectorAll<HTMLButtonElement>(".view-switch-btn")) {
    const view = btn.dataset["view"] === "list" ? "list" : "grid";
    btn.append(view === "list" ? LIST_ICON() : GRID_ICON());
    btn.setAttribute("aria-pressed", String(listMode === (view === "list")));
    btn.addEventListener("click", () => {
        if (listMode !== (view === "list")) setView(view);
    });
}

// A head sorts by its column; the current one, the other way round.
for (const btn of document.querySelectorAll<HTMLButtonElement>(".book-list-head button[data-sort]")) {
    const current = btn.getAttribute("aria-current") === "true";
    btn.title = current ? "Sort the other way" : `Sort by ${btn.textContent?.trim().toLowerCase() ?? ""}`;
    btn.addEventListener("click", () => (current ? reverseSort() : sortBy(btn.dataset["sort"] ?? "")));
}
