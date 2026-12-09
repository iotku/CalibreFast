/**
 * The comic reader (/read-comic?uuid=…&format=cbz): CBZ and CBR, a page or
 * two at a time, as the PDF reader shows a PDF (paged-reader.ts: zoom,
 * pinch, the magnifier, taps, keys). Manga read right to left: each book
 * remembers its own direction on this device; until it's chosen, a book
 * whose ComicInfo.xml says so, or tagged as manga, opens right to left.
 *
 * Its place is its page number, saved as the PDF reader saves one, but not
 * shared with KOReader or sent to Hardcover (noteReading, progress.go). There
 * are no highlights (pictures have no text), and no copy is kept offline.
 */

import { createActivityTracker } from "./activity.js";
import { createComicView, openComic, type Comic } from "./comic-view.js";
import { byId, el, maybeId } from "./dom.js";
import { isComicFormat, type ComicFormat } from "./formats.js";
import { syncGuestBook } from "./guest-sync.js";
import { setupPagedReader } from "./paged-reader.js";
import type { PagedView } from "./paged-view.js";
import { offerSignIn, setupChrome } from "./reader-chrome.js";
import { keepsHistory, leaveReader, previewSync, readerBook, type ReaderBook } from "./reader-preview.js";
import { createReadingSync, pageAtPercent, renderBookmarks, type Bookmark, type BookmarkHandlers } from "./reading-sync.js";

const found = readerBook();
if (!found || !isComicFormat(found.format)) {
    document.body.replaceChildren(el("p", {}, "No comic specified."));
    throw new Error("missing uuid or format");
}
const target: ReaderBook = found;
const uuid: string = target.id;
const format: ComicFormat = found.format;
const preview = target.preview;

const container = byId("pdf-container");
let view: PagedView | null = null;
let comic: Comic | null = null;
const numPages = (): number => view?.numPages ?? 1;

const chrome = setupChrome({
    onScrub(fraction, done) {
        const page = Math.min(numPages(), Math.max(1, Math.round(fraction * (numPages() - 1)) + 1));
        if (!done) return `Page ${page} of ${numPages()}`;
        jump(page);
    },
});
chrome.setScrubbable(false);
// Pictures have no text to highlight.
for (const id of ["tab-notes", "panel-notes"]) {
    const tab = maybeId(id);
    if (tab) tab.hidden = true;
}

const bookTitle = (): string => document.getElementById("book-title")?.textContent?.trim() ?? "";

const sync = preview ? previewSync(chrome.setStatus) : await createReadingSync(uuid, format, { onStatus: chrome.setStatus, title: bookTitle });
if (sync.signedIn && !preview) await syncGuestBook(uuid, chrome.setStatus);
const saved = await sync.loadProgress();
if (!sync.signedIn && !preview) {
    chrome.setStatus("Position saved on this device");
    offerSignIn();
}

// ---- reading direction: this book's own -------------------------------------

/** uuid -> right to left, as chosen on this device. */
const DIRECTIONS_KEY = "cf-comic-rtl";
const MAX_DIRECTIONS = 1000;

function chosenDirections(): Record<string, boolean> {
    try {
        const v = JSON.parse(localStorage.getItem(DIRECTIONS_KEY) ?? "{}") as unknown;
        return v && typeof v === "object" ? (v as Record<string, boolean>) : {};
    } catch {
        return {};
    }
}
function chooseDirection(rtl: boolean): void {
    const all = chosenDirections();
    delete all[uuid];
    all[uuid] = rtl; // last, as the newest
    const keys = Object.keys(all);
    for (const k of keys.slice(0, Math.max(0, keys.length - MAX_DIRECTIONS))) delete all[k];
    try {
        localStorage.setItem(DIRECTIONS_KEY, JSON.stringify(all));
    } catch {
        /* storage full or blocked: this visit only */
    }
}

let rtl = chosenDirections()[uuid] ?? document.body.hasAttribute("data-manga");
const rtlBox = byId("comic-rtl") as HTMLInputElement;
rtlBox.checked = rtl;
rtlBox.addEventListener("change", () => {
    rtl = rtlBox.checked;
    chooseDirection(rtl);
    reader.relayout();
});

// ---- layout, turning, zoom, the magnifier, taps and keys (paged-reader.ts) ----

/** 100%: a pixel of the picture to a pixel of the screen. */
const actualSize = 1 / (window.devicePixelRatio || 1);

const reader = setupPagedReader({
    container,
    chrome,
    view: () => view,
    keys: { dual: "comicDual", cover: "comicCover", zoom: "comicZoom" },
    rtl: () => rtl,
    actualSize,
    onTurn(to) {
        turning = !!to;
    },
});

// ---- position ---------------------------------------------------------------

/** history.state on reader entries; depth = jumps since the reader opened. */
interface ComicState {
    page?: number;
    depth?: number;
}
const state = (): ComicState => (history.state as ComicState | null) ?? {};

// The first page shown is just the book opening; only moving away from it is
// saved (and marks the book as being read).
let openingPage: number | null = null;

const activity = preview
    ? null
    : createActivityTracker(sync.user, uuid, format, (n) => chrome.toast(`Daily goal reached: ${n} pages read today 🎉`));
let lastShown: number | null = null;
let turning = false;

function countPages(first: number, last: number): void {
    if (turning && lastShown !== null && first > lastShown && first - lastShown <= 5) activity?.pagesRead(lastShown + 1, last);
    else activity?.touch();
    lastShown = last;
    turning = false;
}

function onShown(first: number, last: number): void {
    countPages(first, last);
    const n = numPages();
    chrome.setPosition(last > first ? `Pages ${first}–${last} of ${n}` : `Page ${first} of ${n}`, n > 1 ? (first - 1) / (n - 1) : 0);
    reader.showZoom();
    reader.loupe.refresh();
    markCurrentChapter(first);
    history.replaceState({ depth: state().depth ?? 0, page: first } satisfies ComicState, "");
    if (openingPage === null) {
        openingPage = first;
    } else if (first !== openingPage) {
        openingPage = -1; // moved: from now on every page change is saved
        sync.saveProgress(first, last / n);
    }
}

/** Goes to a page from somewhere else in the book; Back returns. */
function jump(page: number): void {
    if (keepsHistory(target)) history.pushState({ depth: (state().depth ?? 0) + 1 } satisfies ComicState, "");
    void view?.show(page);
}
window.addEventListener("popstate", () => {
    const page = state().page;
    if (page && page !== view?.first) void view?.show(page);
});
document.querySelector(".btn-back")?.addEventListener("click", () => leaveReader(target, state().depth ?? 0, chrome.setStatus));

// ---- contents: a chapter per folder of pages -----------------------------------

const tocLinks: { link: HTMLAnchorElement; label: string; page: number }[] = [];

function markCurrentChapter(page: number): void {
    let current: (typeof tocLinks)[number] | undefined;
    for (const t of tocLinks) if (t.page <= page) current = t;
    for (const t of tocLinks) {
        if (t === current) t.link.setAttribute("aria-current", "true");
        else t.link.removeAttribute("aria-current");
    }
    chrome.setChapter(current?.label ?? "");
}

function renderToc(c: Comic): void {
    const list = byId("toc-list");
    if (!c.chapters.length) {
        list.replaceChildren(el("li", { className: "toc-empty" }, "This comic has no contents."));
        return;
    }
    list.replaceChildren(
        ...c.chapters.map((ch) => {
            const a = el("a", { href: "#" }, ch.label);
            a.addEventListener("click", (e) => {
                e.preventDefault();
                chrome.sidebar.close();
                jump(ch.page);
            });
            tocLinks.push({ link: a, label: ch.label, page: ch.page });
            return el("li", {}, a);
        }),
    );
}

// ---- open -----------------------------------------------------------------------

async function init(): Promise<void> {
    try {
        comic = await openComic(target.file(format));
    } catch (err) {
        container.className = "reader-message";
        container.textContent = "Couldn't open this comic. Its file may be damaged, password-protected or in a format this reader doesn't know.";
        throw err;
    }
    // Until chosen for this book, its ComicInfo.xml may say it's read right to left.
    if (chosenDirections()[uuid] === undefined && comic.mangaInfo && !rtl) {
        rtl = true;
        rtlBox.checked = true;
    }
    view = createComicView({
        container,
        comic,
        layout: reader.layout(),
        maxScale: actualSize * 8,
        onShown,
        onZoom: reader.onZoom,
    });
    chrome.setScrubbable(comic.pages.length > 1);
    renderToc(comic);
    // A reload returns to where this tab was, which may be newer than what was saved.
    const start = state().page || parseInt(saved?.position || "", 10) || pageAtPercent(saved?.percent, comic.pages.length);
    await view.show(Math.min(comic.pages.length, start));
}
void init();

// ---- bookmarks --------------------------------------------------------------------

const bookmarkHandlers: BookmarkHandlers = {
    onGo: (b) => {
        jump(Math.min(numPages(), Math.max(1, parseInt(b.position, 10) || 1)));
        chrome.sidebar.close();
    },
    onDelete: (b) => {
        sync.removeBookmark(b.id);
        showBookmarks(sync.bookmarks());
    },
};
const showBookmarks = (items: Bookmark[]): void => renderBookmarks(byId("bookmark-list"), items, bookmarkHandlers);
void sync.loadBookmarks().then(showBookmarks);
byId("bookmark-btn").addEventListener("click", () => {
    if (!view || preview) return;
    sync.addBookmark(view.first, `Page ${view.first} of ${numPages()}`);
    showBookmarks(sync.bookmarks());
    chrome.toast("Bookmark added");
});
