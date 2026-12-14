/**
 * The comic reader (/read-comic?uuid=…&format=cbz): CBZ and CBR, a page or
 * two at a time, as the PDF reader shows a PDF (paged-reader.ts: zoom,
 * pinch, the magnifier, taps, keys). Manga read right to left: each book
 * remembers its own direction on this device; until it's chosen, a book
 * whose ComicInfo.xml says so, or tagged as manga, opens right to left.
 *
 * Its place is its page number, saved as the PDF reader saves one, but not
 * shared with KOReader or sent to Hardcover (noteReading, progress.go). There
 * are no highlights (pictures have no text); copies are kept offline in
 * IndexedDB (book-cache.ts) just like EPUBs and PDFs.
 */

import { createActivityTracker } from "./activity.js";
import { currentUser, getBook, registerWorker, updateBook, type CachedBook } from "./book-cache.js";
import { createComicView, openComic, openComicFromBuffer, type Comic } from "./comic-view.js";
import { byId, el, maybeId } from "./dom.js";
import { isComicFormat, type ComicFormat } from "./formats.js";
import { syncGuestBook } from "./guest-sync.js";
import { noteFormatOpened } from "./last-format.js";
import { keepCover } from "./offline-books.js";
import { holdBackgroundDownloads } from "./page-busy.js";
import { setupPagedReader } from "./paged-reader.js";
import type { PagedView } from "./paged-view.js";
import { offerSignIn, setupChrome } from "./reader-chrome.js";
import { keepsHistory, leaveReader, previewSync, readerBook, type ReaderBook } from "./reader-preview.js";
import { createReadingSync, pageAtPercent, renderBookmarks, type Bookmark, type BookmarkHandlers } from "./reading-sync.js";
import { shouldKeep, storeBook, sweep } from "./retention.js";
import { createSyncIndicator } from "./sync-indicator.js";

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
if (!preview) noteFormatOpened(sync.user, uuid, format);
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
    if (turning && lastShown !== null && first > lastShown) activity?.pagesRead(lastShown + 1, last);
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

// ---- open & offline cache -------------------------------------------------------
// Opening a comic, as the EPUB and PDF readers do:
//   - a copy kept in this browser (book-cache.ts) opens at once, offline too;
//   - otherwise Range requests read the first pages immediately and the whole
//     comic zip downloads in the background; once here, page turns read from
//     memory and the copy is kept for next time and offline reading.
// A preview neither uses nor keeps a copy in this browser.

if (!preview) registerWorker();
const downloadUrl = target.file(format);
const syncButton = preview ? null : createSyncIndicator(uuid, format);

async function keepCopy(buf: Uint8Array, lastModified: string, had: CachedBook | null): Promise<void> {
    if (preview || !shouldKeep(uuid, buf.length)) return;
    await storeBook({
        uuid,
        format,
        user: currentUser(),
        bytes: new Blob([buf as BlobPart], { type: "application/vnd.comicbook+zip" }),
        lastModified,
        size: buf.length,
        title: bookTitle() || document.title,
        authors: had?.authors ?? "",
        lastOpened: Date.now(),
        statusSeen: had?.statusSeen,
        savedAt: had?.savedAt,
    });
    void keepCover(uuid).catch(() => {});
}

async function downloadComic(onProgress?: (fraction: number | null) => void): Promise<{ buf: Uint8Array; lastModified: string }> {
    const res = await fetch(downloadUrl, { credentials: "same-origin" });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const lastModified = res.headers.get("last-modified") ?? "";
    const total = Number(res.headers.get("content-length")) || 0;
    if (!res.body || !total) {
        onProgress?.(null);
        return { buf: new Uint8Array(await res.arrayBuffer()), lastModified };
    }
    const reader = res.body.getReader();
    const parts: Uint8Array[] = [];
    let got = 0;
    for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        parts.push(value);
        got += value.length;
        onProgress?.(Math.min(1, got / total));
    }
    const buf = new Uint8Array(got);
    let at = 0;
    for (const p of parts) {
        buf.set(p, at);
        at += p.length;
    }
    return { buf, lastModified };
}

async function revalidate(cached: CachedBook): Promise<void> {
    const res = await fetch(downloadUrl, { method: "HEAD", credentials: "same-origin" });
    if (res.ok) void sweep(undefined, uuid).catch(() => {});
    const lm = res.headers.get("last-modified") ?? "";
    if (!res.ok || !lm || lm === cached.lastModified) return;
    const { buf, lastModified } = await downloadComic();
    await keepCopy(buf, lastModified, cached);
    chrome.toast("A newer copy of this book was downloaded. Reopen it to see it.");
}

async function keepRest(opened: Comic, release: () => void): Promise<void> {
    try {
        if (opened.remote) {
            syncButton?.setSize(opened.remote.size);
            if (!shouldKeep(uuid, opened.remote.size)) return;
            if (opened.remote.whole) {
                syncButton?.downloading(null);
                const buf = await opened.remote.complete;
                await keepCopy(buf, opened.remote.lastModified, null);
                return;
            }
            syncButton?.downloading(0);
            const { buf, lastModified } = await downloadComic((f) => syncButton?.downloading(f));
            if (lastModified === opened.remote.lastModified) opened.remote.useBuffer(buf);
            await keepCopy(buf, lastModified, null);
        } else if (opened.downloaded) {
            syncButton?.setSize(opened.downloaded.buf.length);
            if (!shouldKeep(uuid, opened.downloaded.buf.length)) return;
            syncButton?.downloading(null);
            await keepCopy(opened.downloaded.buf, opened.downloaded.lastModified, null);
        }
    } catch (err) {
        console.warn("keeping the comic on this device failed:", err);
    } finally {
        syncButton?.downloading(false);
        release();
    }
}

async function openBook(): Promise<{ opened: Comic; afterFirstPage: (() => void) | null }> {
    const release = preview ? (): void => {} : holdBackgroundDownloads();
    const cached = preview ? null : await getBook(uuid, format).catch(() => null);
    if (cached) {
        if (cached.title) {
            const titleEl = document.getElementById("book-title");
            if (titleEl && !titleEl.textContent?.trim()) {
                titleEl.textContent = cached.title;
                document.title = cached.title;
            }
        }
        try {
            const opened = await openComicFromBuffer(new Uint8Array(await cached.bytes.arrayBuffer()), cached.lastModified);
            release();
            void updateBook(uuid, format, { lastOpened: Date.now() }).catch(() => {});
            void revalidate(cached).catch(() => {});
            return { opened, afterFirstPage: null };
        } catch (err) {
            console.warn("the copy kept here didn't open, reading it from the server:", err);
        }
    }
    const opened = await openComic(downloadUrl).catch((err: unknown) => {
        release();
        throw err;
    });
    if (preview) {
        release();
        return { opened, afterFirstPage: null };
    }
    void sweep(undefined, uuid).catch(() => {});
    return { opened, afterFirstPage: () => void keepRest(opened, release) };
}

async function init(): Promise<void> {
    let afterFirstPage: (() => void) | null = null;
    try {
        const res = await openBook();
        comic = res.opened;
        afterFirstPage = res.afterFirstPage;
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
    await view.show(Math.min(comic.pages.length, start)).finally(() => afterFirstPage?.());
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
