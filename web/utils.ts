/**
 * CalibreFast Utilities
 * Functions for transforming book data and generating UI elements
 */

import { el, safeUrl } from "./dom.js";
import type { Book } from "./types.js";

/**
 * Generate a hash from a string
 * @param str - String to hash
 * @returns Hash value
 */
export function hashString(str: string): number {
    let h = 0;
    for (let i = 0; i < str.length; i++) {
        h = (h << 5) - h + str.charCodeAt(i);
        h |= 0;
    }
    return Math.abs(h);
}

/**
 * Hue of a book's placeholder cover (CSS --cover-hue). coverHue in book.go
 * computes the same for the book page: keep them in step.
 */
export function coverHue(book: Pick<Book, "uuid">): number {
    return hashString(book.uuid) % 360;
}

/**
 * Generate a color from a book's UUID
 * @param book - Book object with uuid property
 * @returns HSL color string
 */
export function colorFromBook(book: Pick<Book, "uuid">): string {
    return `hsl(${coverHue(book)}, 55%, 35%)`;
}

/**
 * Generate a text-based cover canvas for books without cover images
 * @param book - Book object with title and authors
 * @returns Canvas element with book info
 */
export function generateCoverText(book: Pick<Book, "uuid" | "title" | "authors">): HTMLCanvasElement {
    const canvas = document.createElement("canvas");
    canvas.className = "cover-text";
    canvas.width = 200;
    canvas.height = 300;

    const ctx = canvas.getContext("2d");
    if (!ctx) return canvas;
    const scale = Math.min(window.devicePixelRatio || 1, 3);
    canvas.width *= scale;
    canvas.height *= scale;
    ctx.scale(scale, scale);

    ctx.fillStyle = colorFromBook(book);
    ctx.fillRect(0, 0, 200, 300);

    ctx.fillStyle = "white";
    ctx.textAlign = "center";

    ctx.font = "bold 16px sans-serif";
    wrapText(ctx, book.title, 100, 120, 180, 20);

    ctx.font = "12px sans-serif";
    ctx.fillText(book.authors || "", 100, 260);

    return canvas;
}

/**
 * Wrap text to fit within a maximum width
 */
function wrapText(ctx: CanvasRenderingContext2D, text: string, x: number, y: number, maxWidth: number, lineHeight: number): void {
    const words = (text || "").split(" ");
    let line = "";

    for (let i = 0; i < words.length; i++) {
        const test = line + words[i] + " ";
        const width = ctx.measureText(test).width;

        if (width > maxWidth && i > 0) {
            ctx.fillText(line, x, y);
            line = `${words[i]} `;
            y += lineHeight;
        } else {
            line = test;
        }
    }
    ctx.fillText(line, x, y);
}

const HTML_ESCAPES: Record<string, string> = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };

/**
 * Escape a string for HTML text or a quoted attribute value. Quotes are
 * escaped too: a name with " in it mustn't end an attribute early.
 */
export function escapeHtml(str: string): string {
    return str.replace(/[&<>"']/g, (c) => HTML_ESCAPES[c]!);
}

/**
 * fn, run only once calls have paused for ms (trailing edge), with the last
 * call's arguments. cancel() drops a run still waiting.
 */
export function debounce<A extends unknown[]>(fn: (...args: A) => void, ms: number): ((...args: A) => void) & { cancel(): void } {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const run = (...args: A): void => {
        clearTimeout(timer);
        timer = setTimeout(() => fn(...args), ms);
    };
    return Object.assign(run, { cancel: () => clearTimeout(timer) });
}

/**
 * The sharper (600px, server/covers.go thumb2x) thumbnail on a screen with
 * more than 1.5 device pixels per CSS pixel: the 400px one covers the
 * largest card (scales.css --cover-lg, at most 280 CSS px) up to 1.5. Read
 * once per page, so every card, preload and loaded-cover check agrees on
 * one URL per cover. The cookie tells the server (covers.go thumb2xCookie),
 * so the popup and the list's pane ask for the same thumbnail the grid
 * loaded.
 */
const thumb2x = window.devicePixelRatio > 1.5;
const coverSize = thumb2x ? "&s=2" : "";
const THUMB2X_COOKIE = "cf-thumb2x";
if (document.cookie.split(";").some((c) => c.trim() === `${THUMB2X_COOKIE}=1`) !== thumb2x) {
    document.cookie = thumb2x ? `${THUMB2X_COOKIE}=1; Path=/; Max-Age=31536000; SameSite=Lax` : `${THUMB2X_COOKIE}=; Path=/; Max-Age=0; SameSite=Lax`;
}

/** URL of a book's grid thumbnail. */
export function coverUrl(book: Pick<Book, "uuid" | "last_modified" | "series_card">): string {
    const coverOf = book.series_card?.cover ?? book.uuid; // a series: its first book's
    return `/cover-thumb/${encodeURIComponent(coverOf)}?t=${encodeURIComponent(book.last_modified)}${coverSize}`;
}

/** "Series · 5 books", a series card's banner and its Arrange row's line. */
export function seriesLabel(count: number): string {
    return `Series · ${count} ${count === 1 ? "book" : "books"}`;
}

/** A card's cover <img>: shown at once when coverReady, else waiting in data-src for the download queue. */
function coverImg(src: string, coverReady: boolean, uuid?: string): HTMLImageElement {
    const img = el("img", { className: coverReady ? "book-cover loaded" : "book-cover" });
    // On load; a cover the page has already shown is fitted sooner (fittedCover).
    img.addEventListener("load", () => fitCover(img), { once: true });
    if (coverReady) img.src = src;
    else {
        img.dataset["src"] = src;
        img.setAttribute("fetchpriority", "low");
    }
    if (uuid !== undefined) img.dataset["id"] = uuid;
    else img.alt = "";
    return img;
}

/** A card's cover box's width / height: --card-cover-ratio in book-card.css. */
const CARD_COVER_RATIO = 0.65;
/** How far (as a fraction) a cover's shape may be off the box's before it's shown whole rather than cropped. */
const COVER_CROP_TOLERANCE = 0.06;

/**
 * A loaded card cover close to the card's shape fills it (losing a sliver);
 * one further off is shown whole, over a blurred copy of itself that fills
 * the bars. The card's size never changes, so the grid's rows stay the
 * same height.
 */
export function fitCover(img: HTMLImageElement): void {
    const { naturalWidth: w, naturalHeight: h } = img;
    if (!w || !h) return;
    const contain = Math.abs(w / h / CARD_COVER_RATIO - 1) > COVER_CROP_TOLERANCE;
    img.classList.toggle("fit-contain", contain);
    const prev = img.previousElementSibling;
    const backdrop = prev instanceof HTMLImageElement && prev.classList.contains("cover-backdrop") ? prev : null;
    if (!contain) return backdrop?.remove();
    // The same (already loaded) image, so no second download.
    const copy = backdrop ?? el("img", { className: "cover-backdrop", alt: "" });
    copy.setAttribute("aria-hidden", "true");
    copy.src = img.currentSrc || img.src;
    if (!backdrop) img.before(copy);
}

/**
 * A card's cover box holding a cover the page already has (coverImg's
 * coverReady): the browser knows its size as soon as src is set, so it's
 * fitted now rather than on load, which comes after the first frame. Until
 * then it would paint cropped, then jump to whole (a redraw of the home
 * page's rows, or the grid's, with covers already seen).
 */
function fittedCover(wrapper: HTMLDivElement): HTMLDivElement {
    const img = wrapper.querySelector<HTMLImageElement>(".book-cover.loaded");
    if (img?.complete) fitCover(img);
    return wrapper;
}

/** A card's cover box: --cover-hue, then the image (if any) and a banner. */
function coverWrapper(book: Pick<Book, "uuid">, ...children: (Node | string)[]): HTMLDivElement {
    const w = el("div", { className: "cover-wrapper" }, ...children);
    w.style.setProperty("--cover-hue", String(coverHue(book)));
    return w;
}

/** A card's title, author and (empty) formats under the cover. */
function bookInfo(title: string, author: string): HTMLDivElement {
    return el(
        "div",
        { className: "book-info" },
        el("h2", {}, title),
        el("div", { className: "book-author" }, author),
        el("div", { className: "formats" }),
    );
}

/**
 * A shelf's whole series (Book.series_card): the first book's cover under
 * a "Series · N books" banner, stacked, linking to the series page. No
 * data-uuid, so the reading marks, cover buttons and selection pass it by;
 * data-series-key (its "series:<name>" key) is what the popup's arrows step
 * onto (modal.ts).
 */
function seriesCard(book: Book, s: NonNullable<Book["series_card"]>, coverReady: boolean): HTMLElement {
    const name = s.name || book.title;
    const label = seriesLabel(s.count);
    const link = el("a", { href: safeUrl(s.href), className: "book-link series-link" });
    link.setAttribute("aria-label", `${name}, ${label}`);
    const banner = el("span", { className: "series-banner" }, label);
    banner.setAttribute("aria-hidden", "true");
    link.append(fittedCover(coverWrapper(book, coverImg(coverUrl(book), coverReady), banner)));
    const card = el("div", { className: "book series-card" }, link, bookInfo(name, book.authors || ""));
    card.dataset["series"] = name;
    card.dataset["seriesKey"] = book.uuid;
    return card;
}

/**
 * A book not in the library yet (Book.placeholder): its picture, or its
 * title and author on the card's colour, under a "Not in library" banner,
 * linking to its page. No data-uuid, so reading marks pass it by;
 * data-placeholder names it (On deck's ✕, the popup's arrows, which step
 * onto it: modal.ts, and selection, to merge it with library books:
 * select-books.ts).
 */
function placeholderCard(book: Book, p: NonNullable<Book["placeholder"]>): HTMLElement {
    const title = book.title || "Untitled";
    const index = p.number ? ` #${p.number}` : "";
    const link = el("a", { href: safeUrl(p.href), className: "book-link placeholder-link" });
    link.setAttribute("aria-label", `${title}${index}, not in ${p.mine ? "this" : "the"} library`);
    const banner = el("span", { className: "placeholder-banner" }, p.mine ? "Not in this library" : "Not in library");
    // Its number in its series, under the banner's text.
    if (p.number) banner.append(el("span", { className: "placeholder-banner-number" }, `#${p.number}`));
    banner.setAttribute("aria-hidden", "true");
    const wrapper = p.cover
        ? coverWrapper(book, el("img", { className: "book-cover loaded", src: safeUrl(p.cover), alt: "" }), banner)
        : coverWrapper(book, banner);
    if (!p.cover) wrapper.classList.add("no-cover");
    link.append(wrapper);
    const card = el("div", { className: "book placeholder-card" }, link, bookInfo(title, book.authors || ""));
    card.dataset["placeholder"] = book.uuid;
    return card;
}

/**
 * A book's card.
 * Plain link to #book/<uuid>; modal logic lives in setupModal(). htmx only
 * preloads the book on hover (hx-trigger="none": the click is the hash
 * change, and modal.ts's loadBook uses the preloaded response). Run
 * htmx.process on the container once it's in the page (setupBookClickHandlers
 * does).
 *
 * The cover waits in data-src for the grid's download queue, unless
 * coverReady says the browser already has it: then it's shown at once,
 * without the fade-in.
 */
export function bookCard(book: Book, coverReady = false): HTMLElement {
    if (book.series_card) return seriesCard(book, book.series_card, coverReady);
    if (book.placeholder) return placeholderCard(book, book.placeholder);
    const id = encodeURIComponent(book.uuid);
    const link = el("a", { href: `#book/${id}`, className: "book-link" });
    link.setAttribute("hx-get", `/book/get/${id}`);
    link.setAttribute("hx-trigger", "none");
    link.setAttribute("hx-preload", "mouseover");
    link.append(fittedCover(coverWrapper(book, coverImg(coverUrl(book), coverReady, book.uuid))));
    const card = el("div", { className: "book" }, link, bookInfo(book.title || "Untitled", book.authors || "Unknown Author"));
    card.dataset["uuid"] = book.uuid;
    if (book.why) {
        const why = el("p", { className: "book-why" }, book.why);
        why.title = book.why;
        card.append(why);
    }
    return card;
}

/** Covers fade in once loaded; one that fails leaves the card's title and author showing. */
export function setupCoverStates(container: HTMLElement): void {
    container.addEventListener(
        "load",
        (e) => {
            if (e.target instanceof HTMLImageElement && e.target.matches(".book-cover"))
                e.target.classList.add("loaded");
        },
        true,
    );

    container.addEventListener(
        "error",
        (e) => {
            const img = e.target;
            if (!(img instanceof HTMLImageElement) || !img.matches(".book-cover")) return;
            img.parentElement?.classList.add("no-cover"); // title/author info stays visible
            img.remove();
        },
        true,
    );
}
