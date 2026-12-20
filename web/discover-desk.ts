/**
 * The Discover page's reading desk (templates/discover.html #desk): the book
 * read last, large, over its own cover blurred, with how far along it is,
 * where and when it was last read, and Resume; the other books being read
 * under it; and Up next beside it: On deck (the next book of a series the
 * user finished one of), then Saved in its order, each with Read.
 *
 * Books being read but not opened for IDLE_DAYS leave the desk for Finish
 * what you started (with the paused ones), so the desk is about now.
 *
 * Bundled into discover.js; discover.ts decides what to show and when.
 */

import { el, icon, lineIcon, safeUrl } from "./dom.js";
import type { Book } from "./types.js";
import { coverUrl } from "./utils.js";
import { splitAuthors } from "./authors.js";
import { splitBookTitle } from "./book-title.js";
import { setupBookClickHandlers } from "./modal.js";
import { makeReorderable, type Reorderable } from "./reorder.js";

/** A book being read and not opened for this long waits in Finish what you started. */
export const IDLE_DAYS = 30;

/** Where a book is up to (Go: homeProgress). */
export interface HomeProgress {
    percent: number;
    at: number; // ms
    device?: string; // KOReader's name; none for the web readers
    format?: string;
}

/** A book of Up next. */
export interface QueueBook {
    book: Book;
    deck: boolean; // On deck: the next of a series (✕ takes it off); else Saved
    start?: string; // a reader link
    series?: string; // its series' name, when in one
}

/** What the desk shows. */
export interface Desk {
    /** Being read, most recently active first (the idle ones already taken out). */
    reading: Book[];
    readingCount: number;
    progress: Record<string, HomeProgress>;
    resume: (uuid: string) => string | undefined;
    queue: QueueBook[];
    series?: Record<string, string>;
    heroTags?: string[];
    heroPublisher?: string;
    /** A signed-out visitor: this device's reading, no Up next. */
    guest: boolean;
}

/** reading split into the books read within IDLE_DAYS (or with no place yet) and the rest. */
export function splitIdle(reading: Book[], progress: Record<string, HomeProgress>, now = Date.now()): { active: Book[]; idle: Book[] } {
    const cutoff = now - IDLE_DAYS * 86_400_000;
    const active: Book[] = [];
    const idle: Book[] = [];
    for (const b of reading) {
        const p = progress[b.uuid];
        (p && p.at < cutoff ? idle : active).push(b);
    }
    return { active, idle };
}

const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });

/** "2 hours ago", "yesterday", "3 weeks ago". */
export function ago(ms: number, now = Date.now()): string {
    const s = Math.round((ms - now) / 1000);
    const steps: [Intl.RelativeTimeFormatUnit, number][] = [
        ["year", 31_536_000],
        ["month", 2_592_000],
        ["week", 604_800],
        ["day", 86_400],
        ["hour", 3_600],
        ["minute", 60],
    ];
    for (const [unit, size] of steps) {
        if (Math.abs(s) >= size) return rtf.format(Math.round(s / size), unit);
    }
    return "just now";
}

/** Where and when it was last read, in words. */
function lastRead(p: HomeProgress, guest: boolean): string {
    const where = guest ? "on this device" : p.device ? `on ${p.device}` : "in the web reader";
    return `Last read ${where}, ${ago(p.at)}`;
}

/** The authors, each a link to their page, separated by commas. */
function authorLinks(authors: string | undefined): (Node | string)[] {
    const names = splitAuthors(authors);
    if (!names.length) return ["Unknown Author"];
    return names.flatMap((name, i) => {
        const a = el("a", { className: "spread-author-link", href: `/author/${encodeURIComponent(name)}` }, name);
        return i ? [", ", a] : [a];
    });
}

/** A link that opens the book's popup, as a card's cover does (modal.ts). */
function popupLink(b: Book, className: string, ...children: (Node | string)[]): HTMLAnchorElement {
    const id = encodeURIComponent(b.uuid);
    const a = el("a", { href: `#book/${id}`, className: `book-link ${className}` }, ...children);
    a.setAttribute("hx-get", `/book/get/${id}`);
    a.setAttribute("hx-trigger", "none");
    a.setAttribute("hx-preload", "mouseover");
    return a;
}

function cover(b: Book, className: string): HTMLImageElement {
    const img = el("img", { className, alt: "" });
    img.decoding = "async";
    img.src = coverUrl(b);
    img.addEventListener("error", () => img.classList.add("is-missing"), { once: true });
    return img;
}

const PLAY = () => icon({ width: 16, height: 16 }, ["path", { d: "M8 5v14l11-7z", fill: "currentColor" }]);

/**
 * The spread: the book large, over its own cover blurred. resume: its
 * reader link (Resume), or for a book not started, Start reading.
 */
function spread(
    b: Book,
    p: HomeProgress | undefined,
    href: string | undefined,
    start: boolean,
    guest: boolean,
    seriesName?: string,
    meta?: { publisher?: string; tags?: string[] },
): HTMLElement {
    const title = b.title || "Untitled";
    const parts = splitBookTitle(title);
    // What the book is: its label, the title split as the book page splits
    // it (the edition after the name, the subheading under it).
    const head = el(
        "div",
        { className: "spread-head" },
        // Labelled as Up next and Also reading are; a book not started is Up next's first.
        el("p", { className: "spread-label" }, start && !p ? "Up next" : "Reading"),
        el("h3", { className: "spread-title" }, popupLink(b, "spread-title-link", parts.name || title)),
    );
    if (parts.edition) head.lastElementChild!.append(" ", el("span", { className: "pill spread-edition" }, parts.edition));
    if (parts.subtitle) head.append(el("p", { className: "spread-subtitle" }, parts.subtitle));
    head.append(el("p", { className: "spread-author" }, ...authorLinks(b.authors)));
    if (seriesName) {
        head.append(
            el(
                "p",
                { className: "spread-series" },
                el("a", { className: "spread-series-link", href: `/series/${encodeURIComponent(seriesName)}` }, seriesText(seriesName, b.series_index)),
            ),
        );
    }
    const text = el("div", { className: "spread-text" }, head);
    if (meta) {
        const year = b.pubdate && b.pubdate.length >= 4 && b.pubdate.slice(0, 4) !== "0101" ? b.pubdate.slice(0, 4) : "";
        const bits = [meta.publisher, year].filter(Boolean);
        if (bits.length || meta.tags?.length) {
            const detail = el("div", { className: "spread-meta" });
            if (bits.length) detail.append(el("p", { className: "spread-pub" }, bits.join(" · ")));
            if (meta.tags?.length) {
                detail.append(
                    el(
                        "div",
                        { className: "spread-tags" },
                        ...meta.tags.map((t) => el("a", { className: "pill spread-tag", href: `/tag/${encodeURIComponent(t)}` }, t)),
                    ),
                );
            }
            text.append(detail);
        }
    }
    // Where the reader is: the bar and when it was last read, together.
    const where = el("div", { className: "spread-where" });
    if (p) {
        const pct = Math.round(p.percent * 100);
        const bar = el("div", { className: "spread-bar" }, el("span"));
        bar.setAttribute("role", "progressbar");
        bar.setAttribute("aria-valuemin", "0");
        bar.setAttribute("aria-valuemax", "100");
        bar.setAttribute("aria-valuenow", String(pct));
        bar.setAttribute("aria-label", `${pct}% read`);
        (bar.firstElementChild as HTMLElement).style.width = `${Math.max(0, Math.min(100, pct))}%`;
        where.append(el("div", { className: "spread-progress" }, bar, el("span", { className: "spread-pct" }, `${pct}%`)));
        if (p.at) where.append(el("p", { className: "spread-when" }, lastRead(p, guest)));
    } else if (start) {
        where.append(el("p", { className: "spread-when" }, "First in Up next"));
    }
    if (where.childElementCount) text.append(where);
    const actions = el("div", { className: "spread-actions" });
    if (href) actions.append(el("a", { className: "btn-standard btn-primary spread-go", href: safeUrl(href) }, PLAY(), start ? "Start reading" : "Resume"));
    actions.append(popupLink(b, "btn-standard spread-details", "Details"));
    text.append(actions);
    const art = el(
        "article",
        { className: "spread-book" },
        withHidden(cover(b, "spread-backdrop")),
        coverLink(b, "spread-cover", cover(b, "spread-cover-img")),
        text,
    );
    art.dataset["uuid"] = b.uuid;
    art.setAttribute("aria-label", title);
    return art;
}

function withHidden<T extends Element>(e: T): T {
    e.setAttribute("aria-hidden", "true");
    return e;
}

/** A cover that opens the popup too: a second way to the title's link, so out of the tab order. */
function coverLink(b: Book, className: string, img: HTMLImageElement): HTMLAnchorElement {
    const a = withHidden(popupLink(b, className, img));
    a.tabIndex = -1;
    return a;
}

/**
 * Show the desk. fill puts cards in a row (discover.ts fillRow: the grid's
 * cards, marked and with their buttons). Returns the book in the spread.
 */
export function showDesk(d: Desk, fill: (row: HTMLElement, books: Book[]) => void): string | null {
    const main = document.getElementById("spread-main")!;
    const hint = document.getElementById("spread-hint")!;
    const also = document.getElementById("spread-also")!;
    const all = document.getElementById("spread-all") as HTMLAnchorElement;

    // Nothing being read: the first of Up next, to start.
    let queue = d.queue;
    spreadSaved = null;
    let shown: string | null = null;
    const first = d.reading[0];
    const solo = d.reading.length <= 1;
    const heroMeta = solo ? { publisher: d.heroPublisher, tags: d.heroTags } : undefined;
    if (first) {
        main.replaceChildren(
            spread(
                first,
                d.progress[first.uuid],
                d.resume(first.uuid),
                false,
                d.guest,
                d.series?.[first.uuid],
                heroMeta,
            ),
        );
        shown = first.uuid;
    } else if (queue[0]) {
        const q = queue[0];
        main.replaceChildren(spread(q.book, undefined, q.start, true, d.guest, q.series ?? d.series?.[q.book.uuid], heroMeta));
        shown = q.book.uuid;
        queue = queue.slice(1);
        if (!q.deck) spreadSaved = q.book.uuid;
    } else {
        main.replaceChildren();
    }
    main.hidden = !shown;
    hint.hidden = !!shown;
    setupBookClickHandlers(main);
    // Up next first: showing or hiding it changes the spread's width, which
    // splitAlso measures. Measured before, the spread would paint a frame at
    // the old width's split until the ResizeObserver caught up (a jump).
    showQueue(queue, d.guest);

    // Every other book being read: as many as fit inside a wide spread, the
    // rest (or all of them, narrower) in the row under it, to scroll through.
    const others = d.reading.slice(1);
    // The row under the spread keeps the last draw's cards until splitAlso.
    document.querySelector("#spread-more .row-books")!.replaceChildren();
    fill(also, others);
    alsoCount = others.length;
    document.getElementById("spread-stage")!.classList.toggle("has-also", others.length > 0 && !!first);
    splitAlso();
    watchSpread();
    all.hidden = d.guest;
    all.querySelector("span")!.textContent = `See all ${d.readingCount}`;
    return shown;
}

/** How many others are being read (showDesk), for splitAlso. */
let alsoCount = 0;

/**
 * Inside a wide spread (desk.css's container query), the others being read
 * show as many as fit whole, without scrolling; the rest go to the row under
 * it, which has See all. Narrower, they're all in that row, titled Also
 * reading. Run again whenever the spread's width changes. The cards move
 * rather than being rebuilt, so they keep their state.
 */
function splitAlso(): void {
    const stage = document.getElementById("spread-stage")!;
    const also = document.getElementById("spread-also")!;
    const more = document.getElementById("spread-more")!;
    const row = also.querySelector<HTMLElement>(".row-books")!;
    const moreRow = more.querySelector<HTMLElement>(".row-books")!;
    row.append(...moreRow.children);
    row.scrollLeft = 0;
    moreRow.scrollLeft = 0;
    const cards = [...row.children] as HTMLElement[];
    let fit = 0;
    if (alsoCount > 0 && getComputedStyle(stage).display === "grid") {
        // At its widest (the room the spread gives it), which cards fit whole.
        also.hidden = false;
        stage.style.setProperty("--also-n", String(cards.length));
        const edge = row.getBoundingClientRect().right + 1;
        fit = Math.max(1, cards.filter((c) => c.getBoundingClientRect().right <= edge).length);
        // Only as wide as those, so the spread's words get the rest.
        stage.style.setProperty("--also-n", String(fit));
    } else {
        stage.style.removeProperty("--also-n");
    }
    also.hidden = fit === 0;
    moreRow.append(...cards.slice(fit));
    more.hidden = cards.length <= fit;
    document.getElementById("spread-more-title")!.textContent = fit > 0 ? "More you're reading" : "Also reading";
}

let spreadWidth = 0;
let spreadWatch: ResizeObserver | null = null;
function watchSpread(): void {
    if (spreadWatch) return;
    const spread = document.getElementById("spread")!;
    spreadWatch = new ResizeObserver(() => {
        const w = spread.clientWidth;
        if (w === spreadWidth) return;
        spreadWidth = w;
        splitAlso();
    });
    spreadWatch.observe(spread);
}

/** Up next: On deck first, then every Saved book, in the order they're read in (the list scrolls). */
function showQueue(queue: QueueBook[], guest: boolean): void {
    const section = document.getElementById("up-next")!;
    const list = document.getElementById("next-list")!;
    const items = queue.map(queueItem);
    list.replaceChildren(...items);
    list.hidden = items.length === 0;
    document.getElementById("up-next-hint")!.hidden = items.length > 0;
    section.hidden = guest;
    setupBookClickHandlers(list);
}

function queueItem(q: QueueBook): HTMLLIElement {
    const b = q.book;
    const title = b.title || "Untitled";
    const li = el(
        "li",
        { className: `next-item ${q.deck ? "is-deck" : "is-saved"}` },
        coverLink(b, "next-cover", cover(b, "next-cover-img")),
        el(
            "div",
            { className: "next-text" },
            ...(q.deck ? [el("span", { className: "next-deck", title: "Next in a series you're reading" }, "On deck")] : []),
            popupLink(b, "next-title", title),
            el("span", { className: "next-author" }, b.authors || "Unknown Author"),
            ...(q.series ? [el("span", { className: "next-series" }, seriesText(q.series, b.series_index))] : []),
        ),
    );
    li.dataset["id"] = b.uuid;
    const tools = el("div", { className: "next-tools" });
    if (q.deck) {
        const x = el("button", { type: "button", className: "row-btn row-x next-x" }, icon(lineIcon(16, 2.5), "M6 6l12 12M18 6L6 18"));
        x.dataset["act"] = "deck-hide";
        x.title = "Remove from Up next";
        x.setAttribute("aria-label", `Remove ${title} from Up next`);
        tools.append(x);
    }
    li.append(tools);
    return li;
}

/** "Name #3", or the name alone when the book has no number. */
function seriesText(name: string, index: number): string {
    if (!(index > 0)) return name;
    return `${name} #${Number.isInteger(index) ? index : Math.round(index * 100) / 100}`;
}

let arranging: Reorderable | null = null;
/** A saved book in the spread (nothing being read): first of Saved, whatever the queue's order. */
let spreadSaved: string | null = null;

/**
 * Arrange Up next (while the page is being edited): the saved books drag
 * into a new order, On deck staying first. save gets the saved books shown,
 * in their new order: the head of Saved.
 */
export function arrangeQueue(on: boolean, save: (order: string[]) => void): void {
    arranging?.stop();
    arranging = null;
    const list = document.getElementById("next-list")!;
    list.classList.toggle("is-arranging", on);
    if (!on) return;
    arranging = makeReorderable({
        list,
        items: ".next-item.is-saved",
        label: (li) => li.querySelector(".next-title")?.textContent ?? "",
        slot: (li) => li.querySelector<HTMLElement>(".next-tools")!,
        onChange: (ids) => {
            save(spreadSaved ? [spreadSaved, ...ids] : ids);
        },
    });
}
