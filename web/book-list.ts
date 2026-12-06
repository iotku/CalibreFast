/**
 * All books' list view: the grid (app-htmx.ts) as one column of rows, with
 * the column heads in the page's sticky heading (templates/book-list.html).
 * The grid keeps doing what it does (rows are fetched and rendered around
 * the screen); this module builds the rows and owns the selection:
 *
 *   ↑/↓, PgUp/PgDn, Home/End  move it, scrolling it into view
 *   Enter                     opens the selected book's popup
 *   a click                   selects (and shows the book in the details
 *                             pane, book-pane.ts); with no pane, opens it
 *
 * The view is a cookie (main.go listViewCookie), so the server draws the
 * page in it from the start.
 *
 * Every value is book metadata: text only (el, textContent).
 */

import { el, icon, lineIcon, modalOpen } from "./dom.js";
import type { Book } from "./types.js";
import { coverUrl } from "./utils.js";
import { paneActive, showInPane } from "./book-pane.js";
import { sortBy } from "./grid-sort.js";

/** A list row's book: a grid entry and the rest (browse.go listBook). */
export interface ListBook extends Book {
    series?: string;
    rating?: number; // 0–10 half-stars
    added?: string; // YYYY-MM-DD
    formats?: string[];
}

/** What the list needs from the grid (app-htmx.ts). */
export interface ListGrid {
    total: number;
    /** Book i's row, if it's in the DOM. */
    row(i: number): HTMLElement | undefined;
    /** Book i, if its page has arrived (else asks for it). */
    book(i: number): ListBook | undefined;
    /** Where row i's top is, in document coordinates; and the row pitch. */
    rowTop(i: number): number;
    rowHeight(): number;
    /** The fixed bar and sticky heading's height. */
    headerHeight(): number;
}

const VIEW_COOKIE = "cf-view"; // main.go listViewCookie

export const listMode = document.body.classList.contains("view-list");

let grid: ListGrid | null = null;
let selected = -1;
let pending = false; // the selected book's page hadn't arrived: show it when it does

const ratingText = (r: number): string => {
    const stars = Math.round(r / 2);
    return stars > 0 ? "★".repeat(stars) + "☆".repeat(5 - stars) : "";
};

/** A book's row. i: its index in the list. */
export function listRow(book: ListBook, i: number, coverReady: boolean): HTMLElement {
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
    link.setAttribute("hx-trigger", "none");
    link.setAttribute("hx-preload", "mouseover");
    link.setAttribute("aria-label", book.title || "Untitled");

    const series = book.series ? `${book.series} #${formatIndex(book.series_index)}` : "";
    const row = el(
        "div",
        { className: "book book-row", id: `bl-row-${i}` },
        link,
        el("span", { className: "bl-title", textContent: book.title || "Untitled", title: book.title }),
        el("span", { className: "bl-author", textContent: book.authors || "Unknown Author", title: book.authors }),
        el("span", { className: "bl-series", textContent: series, title: series }),
        el("span", { className: "bl-rating", textContent: ratingText(book.rating ?? 0) }),
        el("span", { className: "bl-added", textContent: book.added ?? "" }),
        el("span", { className: "bl-formats", textContent: (book.formats ?? []).map((f) => f.toUpperCase()).join(" ") }),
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
    if (paneActive()) showInPane(book.uuid, book.title);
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
    const head = grid.headerHeight();
    if (top < window.scrollY + head) window.scrollTo({ top: top - head });
    else if (top + h > window.scrollY + window.innerHeight) window.scrollTo({ top: top + h - window.innerHeight });
}

/** The first row on screen, under the heading. */
function firstOnScreen(): number {
    if (!grid) return 0;
    const y = window.scrollY + grid.headerHeight();
    return Math.max(0, Math.ceil((y - grid.rowTop(0)) / grid.rowHeight()));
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
    const screen = Math.max(1, Math.floor((window.innerHeight - grid.headerHeight()) / grid.rowHeight()) - 1);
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
        select(i, false);
        return;
    }
    select(i, false);
    if (!target?.closest(".book-link")) openSelected(); // the whole row opens it
}

/** The grid is ready in list mode: rows, keys, clicks. */
export function setupList(g: ListGrid, books: HTMLElement): void {
    grid = g;
    books.setAttribute("role", "listbox");
    books.setAttribute("aria-label", "Books");
    document.addEventListener("keydown", onKey);
    books.addEventListener("click", onClick);
    books.addEventListener("dblclick", (e) => {
        if (paneActive() && e.target instanceof Element && e.target.closest(".book-row")) openSelected();
    });
    // Columns drop out as the list narrows (book-list.css).
    new ResizeObserver(([entry]) => {
        const w = entry?.contentRect.width ?? 0;
        document.body.dataset["listWidth"] = w < 520 ? "s" : w < 820 ? "m" : "l";
    }).observe(books);
    // The pane opened (or came back): show what's selected.
    document.addEventListener("cf:pane-ready", () => {
        if (selected >= 0) showSelected();
    });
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

for (const btn of document.querySelectorAll<HTMLButtonElement>(".book-list-head button[data-sort]")) {
    btn.addEventListener("click", () => sortBy(btn.dataset["sort"] ?? ""));
}
