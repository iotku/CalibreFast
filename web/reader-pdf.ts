import { colorValue, setupAnnotationUI } from "./annotation-ui.js";
import { currentUser, getBook, registerWorker, updateBook, type CachedBook } from "./book-cache.js";
import { shouldKeep, storeBook, sweep } from "./retention.js";
import { holdBackgroundDownloads } from "./page-busy.js";
import { createSyncIndicator } from "./sync-indicator.js";
import { createAnnotationStore, parsePdfAnchor, type Annotation, type PdfAnchor } from "./annotations.js";
import { byId, el, maybeId, modalOpen } from "./dom.js";
import { setupPagedReader } from "./paged-reader.js";
import {
    bookPdfFilter,
    pdfFilterLabel,
    resolvePdfFilter,
    saveBookPdfFilter,
    togglePdfFilter,
    type ActivePdfFilter,
    type PdfFilterChoice,
    type PdfFilterPref,
} from "./pdf-filter.js";
import { searchPageItems, type PdfSearchHit } from "./pdf-search.js";
import { textItems, type PdfTextItem } from "./pdf-text.js";
import { ACTUAL_SIZE, createPdfView, type PdfView } from "./pdf-view.js";
import { accountPrefs, PDF_FILTER_PREFS } from "./prefs.js";
import { syncGuestBook } from "./guest-sync.js";
import { noteFormatOpened } from "./last-format.js";
import { keepCover } from "./offline-books.js";
import { coverPath } from "./tts-media.js";
import { readAloudPlace } from "./tts-place.js";
import { offerSignIn, setupChrome } from "./reader-chrome.js";
import { keepsHistory, leaveReader, previewSync, readerBook, type ReaderBook } from "./reader-preview.js";
import { getSettings } from "./reader-settings.js";
import { createActivityTracker } from "./activity.js";
import { setupPdfReadAloud } from "./reader-pdf-tts.js";
import { createReadingSync, pageAtPercent, renderBookmarks, type Bookmark, type BookmarkHandlers } from "./reading-sync.js";
import { loadPdfJs, openPdf, openPdfStreaming, type StreamedPdf } from "./vendor.js";

const found = readerBook();
if (!found) {
    document.body.replaceChildren(el("p", {}, "No book specified."));
    throw new Error("missing uuid");
}
const target: ReaderBook = found;
const uuid: string = target.id;
/** Opened from the metadata editor: nothing is saved (reader-preview.ts). */
const preview = target.preview;

const container = byId("pdf-container");
let view: PdfView | null = null;
let pdfDoc: PdfJS.Document | null = null;
let resolvePdfReady!: (pdf: PdfJS.Document | null) => void;
const pdfReady = new Promise<PdfJS.Document | null>((r) => (resolvePdfReady = r));
const numPages = (): number => view?.numPages ?? 1;

const chrome = setupChrome({
    onScrub(fraction, done) {
        const page = Math.min(numPages(), Math.max(1, Math.round(fraction * (numPages() - 1)) + 1));
        if (!done) return `Page ${page} of ${numPages()}`;
        jump(page);
    },
    onTheme: () => applyPdfFilter(),
});
chrome.setScrubbable(false);

// ---- color filter: this book's own (falls back to /preferences default) -----

const darkScheme = matchMedia("(prefers-color-scheme: dark)");
const filterButtons = [...document.querySelectorAll<HTMLButtonElement>("#pdf-filter-seg button[data-pdf-filter]")];
const lightOnlyBox = byId("pdf-filter-light-only", HTMLInputElement);
const defaultFilter = (): PdfFilterChoice => {
    const p = accountPrefs();
    return { filter: p.pdf_filter, lightOnly: p.pdf_filter_light_only };
};
let pdfFilter: PdfFilterChoice = bookPdfFilter(uuid, defaultFilter());
let lastActiveFilter: ActivePdfFilter = pdfFilter.filter === "off" ? "dark" : pdfFilter.filter;

function applyPdfFilter(): void {
    const effective = resolvePdfFilter(pdfFilter.filter, getSettings().theme, darkScheme.matches);
    if (effective === "off") delete document.body.dataset.pdfFilter;
    else document.body.dataset.pdfFilter = effective;
    if (pdfFilter.lightOnly) document.body.dataset.pdfLightOnly = "1";
    else delete document.body.dataset.pdfLightOnly;
    for (const b of filterButtons) b.setAttribute("aria-pressed", String(b.dataset.pdfFilter === pdfFilter.filter));
    lightOnlyBox.checked = pdfFilter.lightOnly;
    lightOnlyBox.disabled = pdfFilter.filter === "off";
}

function setPdfFilter(next: PdfFilterChoice): void {
    pdfFilter = next;
    if (next.filter !== "off") lastActiveFilter = next.filter;
    if (!preview) saveBookPdfFilter(uuid, next);
    applyPdfFilter();
}

for (const b of filterButtons) {
    b.addEventListener("click", () => {
        const v = b.dataset.pdfFilter as PdfFilterPref | undefined;
        if (v && PDF_FILTER_PREFS.includes(v)) setPdfFilter({ ...pdfFilter, filter: v });
    });
}
lightOnlyBox.addEventListener("change", () => setPdfFilter({ ...pdfFilter, lightOnly: lightOnlyBox.checked }));
applyPdfFilter();

/** The book's title as the page shows it, for the Reading list kept for offline (offline-books.ts). */
const bookTitle = (): string => document.getElementById("book-title")?.textContent?.trim() ?? "";

// Resume from this device or the server (whichever is newer).
const sync = preview
    ? previewSync(chrome.setStatus)
    : await createReadingSync(uuid, "pdf", { legacyKey: `pdf-page-${uuid}`, onStatus: chrome.setStatus, title: bookTitle });
if (!preview) noteFormatOpened(sync.user, uuid, "pdf"); // the book's cover opens this format next time (last-format.ts)
// Just signed in from this page: what was read here signed out goes to the
// account first, so the place below is the synced one.
if (sync.signedIn && !preview) await syncGuestBook(uuid, chrome.setStatus);
const saved = await sync.loadProgress();
// Re-resolve the fallback once the signed-in user is known (for books without a per-book choice).
{
    const p = accountPrefs(sync.user);
    pdfFilter = bookPdfFilter(uuid, { filter: p.pdf_filter, lightOnly: p.pdf_filter_light_only });
    if (pdfFilter.filter !== "off") lastActiveFilter = pdfFilter.filter;
    applyPdfFilter();
}
if (!sync.signedIn && !preview) {
    chrome.setStatus("Position saved on this device");
    offerSignIn();
}

// ---- layout, turning, zoom, the magnifier, taps and keys (paged-reader.ts) ----

const reader = setupPagedReader({
    container,
    chrome,
    view: () => view,
    keys: { dual: "pdfDual", cover: "pdfCover", zoom: "pdfZoom" },
    rtl: () => getSettings().pdfRtl,
    actualSize: ACTUAL_SIZE,
    onTurn(to) {
        turning = !!to;
    },
    onPress: () => notesUI.dismiss(),
    onTap(e) {
        const hit = highlightAt(e.clientX, e.clientY);
        if (hit) notesUI.offerExisting(hit.rect, hit.annotation);
        return !!hit;
    },
});
const { loupe } = reader;

// ---- position ---------------------------------------------------------------

/** history.state on reader entries; depth = jumps since the reader opened. */
interface PdfState {
    page?: number;
    depth?: number;
}
const state = (): PdfState => (history.state as PdfState | null) ?? {};

// The first page shown is just the book opening; only moving away from it is
// saved (and marks the book as being read).
let openingPage: number | null = null;

// ---- reading stats (activity.ts): pages read by turning, not jumped to -------

const activity = preview
    ? null
    : createActivityTracker(sync.user, uuid, "pdf", (n) => chrome.toast(`Daily goal reached: ${n} pages read today 🎉`));
/** The page shown last, and whether the move to the next one is a turn. */
let lastShown: number | null = null;
let turning = false;

function countPages(first: number, last: number): void {
    // Forward by a turn: the pages now on screen that come after those before
    // (each counts once, however often it's turned to).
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
    markCurrentChapter(first);
    loupe.refresh();
    notesUI.hide();
    drawMarks();
    drawSearchHit();
    readAloud.shown(first, last);
    history.replaceState({ depth: state().depth ?? 0, page: first } satisfies PdfState, "");
    if (openingPage === null) {
        openingPage = first;
    } else if (first !== openingPage) {
        openingPage = -1; // moved: from now on every page change is saved
        sync.saveProgress(first, last / n);
    }
}

// Read on with the screen locked, the page stays put: the page read to is
// kept from here, so a reload (the phone dropping the page after an alarm
// took the audio) comes back to it, not to where reading began.
const readAloudAt = readAloudPlace<number>(
    (page) => history.replaceState({ depth: state().depth ?? 0, page } satisfies PdfState, ""),
    (page) => {
        openingPage = -1; // moved on, by ear
        sync.saveProgress(page, page / Math.max(1, numPages()));
    },
);

// Read aloud (reader-pdf-tts.ts).
const readAloud = setupPdfReadAloud({
    view: () => view,
    pdf: () => pdfDoc,
    turnForward: () => reader.turn(1, false),
    goTo: (n) => void view?.show(n),
    lang: () => "",
    mediaInfo: () => ({ title: bookTitle() || document.title, author: pdfAuthor, cover: coverPath(uuid) }),
    toast: chrome.toast,
    onPlaying: (on) => {
        activity?.listening(on);
        if (!on) readAloudAt.flush();
    },
    onHeard: (page) => activity?.listenedTo(page),
    onReadOffScreen: (page) => readAloudAt.heard(page),
});
/** The PDF's own author, for the lock screen while reading aloud. */
let pdfAuthor = "";

/** Goes to a page from somewhere else in the book; Back returns. */
function jump(page: number): void {
    if (keepsHistory(target)) history.pushState({ depth: (state().depth ?? 0) + 1 } satisfies PdfState, "");
    void view?.show(page);
}
window.addEventListener("popstate", () => {
    // Back out of the note editor lands on the entry for the page already shown.
    const page = state().page;
    if (page && page !== view?.first) void view?.show(page);
});
// The top-bar Back leaves the reader, skipping the in-book jumps.
document.querySelector(".btn-back")?.addEventListener("click", () => leaveReader(target, state().depth ?? 0, chrome.setStatus));

async function destPage(dest: PdfJS.Dest, pdf: PdfJS.Document): Promise<number | null> {
    try {
        const d = typeof dest === "string" ? await pdf.getDestination(dest) : dest;
        if (!d || d[0] === undefined) return null;
        // A page reference, or (rarely) the page's index itself.
        return typeof d[0] === "number" ? d[0] + 1 : (await pdf.getPageIndex(d[0])) + 1;
    } catch {
        return null;
    }
}

// ---- contents -------------------------------------------------------------------

/** Contents entries with the page each starts on, once known. */
const tocEntries: { link: HTMLAnchorElement; label: string; page: number | null }[] = [];

/** The last contents entry starting on or before a page. */
function chapterAt(page: number): (typeof tocEntries)[number] | undefined {
    let current: (typeof tocEntries)[number] | undefined;
    for (const t of tocEntries) if (t.page !== null && t.page <= page && (!current || t.page >= (current.page ?? 0))) current = t;
    return current;
}

function markCurrentChapter(page: number): void {
    const current = chapterAt(page);
    for (const t of tocEntries) {
        if (t === current) t.link.setAttribute("aria-current", "true");
        else t.link.removeAttribute("aria-current");
    }
    chrome.setChapter(current?.label ?? "");
}

async function renderToc(pdf: PdfJS.Document): Promise<void> {
    const outline = await pdf.getOutline().catch(() => null);
    const list = byId("toc-list");
    if (!outline?.length) {
        list.replaceChildren(el("li", { className: "toc-empty" }, "This PDF has no contents."));
        return;
    }
    const build = (items: PdfJS.OutlineItem[], el: HTMLElement): void => {
        for (const item of items) {
            const li = document.createElement("li");
            const a = document.createElement("a");
            a.textContent = item.title;
            a.href = "#";
            const entry = { link: a, label: item.title, page: null as number | null, dest: item.dest };
            tocEntries.push(entry);
            a.addEventListener("click", async (e) => {
                e.preventDefault();
                chrome.sidebar.close();
                const page = entry.page ?? (await destPage(item.dest, pdf));
                if (page) jump(page);
            });
            li.appendChild(a);
            if (item.items?.length) {
                const sub = document.createElement("ul");
                build(item.items, sub);
                li.appendChild(sub);
            }
            el.appendChild(li);
        }
    };
    build(outline, list);
    // Which page each entry is on, for marking the current chapter. In the
    // background: a long outline takes a while.
    for (const t of tocEntries as ((typeof tocEntries)[number] & { dest: PdfJS.Dest })[]) t.page = await destPage(t.dest, pdf);
    if (view) markCurrentChapter(view.first);
}

// ---- open -----------------------------------------------------------------------
// Opening a PDF, as the EPUB reader does (reader.ts):
//   - a copy kept in this browser (book-cache.ts) opens at once, offline too;
//   - otherwise pdf.js reads what the first pages need from the server (HTTP
//     ranges) and fetches the rest in the background; once all of it is
//     here, it's kept for next time and for reading offline.
// A preview neither uses nor keeps a copy in this browser.

if (!preview) registerWorker();
const downloadUrl = target.file("pdf");

/** Keep the whole file in this browser, with a title and authors for the offline page. */
async function keepCopy(pdf: PdfJS.Document | null, bytes: Uint8Array, lastModified: string, had: CachedBook | null): Promise<void> {
    // The book's own choice (offline-control.ts), then the device's (prefs.ts, retention.ts).
    if (preview || !shouldKeep(uuid, bytes.length)) return;
    const info = pdf ? (await pdf.getMetadata().catch(() => null))?.info : undefined;
    const text = (v: unknown): string => (typeof v === "string" ? v.trim() : "");
    await storeBook({
        uuid,
        format: "pdf",
        user: currentUser(),
        bytes: new Blob([bytes as BlobPart], { type: "application/pdf" }),
        lastModified,
        size: bytes.length,
        title: byId("book-title").textContent?.trim() || text(info?.Title) || document.title,
        authors: text(info?.Author) || had?.authors || "",
        lastOpened: Date.now(),
        statusSeen: had?.statusSeen,
        savedAt: had?.savedAt,
    });
    void keepCover(uuid).catch(() => {}); // for the offline Reading page (offline-books.ts)
}

/** The whole file, from the server. */
async function download(): Promise<{ bytes: Uint8Array; lastModified: string }> {
    const res = await fetch(downloadUrl, { credentials: "same-origin" });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    return { bytes: new Uint8Array(await res.arrayBuffer()), lastModified: res.headers.get("last-modified") ?? "" };
}

// The top bar's sync button: saved offline, and synced with the server (sync-indicator.ts).
const syncButton = preview ? null : createSyncIndicator(uuid, "pdf");

/**
 * Read from the server: once the first page is up, the rest of the file
 * streams in (to pdf.js too, which then needn't ask for it) and is kept,
 * unless this device wouldn't keep it. Background downloads in other tabs
 * wait until then (release).
 */
async function keepRest(opened: StreamedPdf, release: () => void): Promise<void> {
    try {
        syncButton?.setSize(opened.size);
        if (!shouldKeep(uuid, opened.size)) return; // pages are read as they're shown
        syncButton?.downloading(0);
        const { bytes, lastModified } = await opened.rest((loaded, total) => syncButton?.downloading(Math.min(1, loaded / total)));
        await keepCopy(opened.pdf, bytes, lastModified, null);
    } catch (err) {
        console.warn("keeping the PDF on this device failed:", err);
    } finally {
        syncButton?.downloading(false);
        release();
    }
}

/** The copy kept here may be out of date: check, and fetch the new one for next time. */
async function revalidate(cached: CachedBook): Promise<void> {
    const res = await fetch(downloadUrl, { method: "HEAD", credentials: "same-origin" });
    if (res.ok) void sweep(undefined, uuid).catch(() => {}); // online: tidy up other kept books
    const lm = res.headers.get("last-modified") ?? "";
    if (!res.ok || !lm || lm === cached.lastModified) return;
    const { bytes, lastModified } = await download();
    await keepCopy(null, bytes, lastModified, cached);
    chrome.toast("A newer copy of this book was downloaded. Reopen it to see it.");
}

async function openBook(): Promise<PdfJS.Document> {
    // Background book downloads in other tabs wait while this book loads (page-busy.ts).
    const release = preview ? (): void => {} : holdBackgroundDownloads();
    const cached = preview ? null : await getBook(uuid, "pdf").catch(() => null);
    if (cached) {
        if (cached.title) {
            const titleEl = document.getElementById("book-title");
            if (titleEl && !titleEl.textContent?.trim()) {
                titleEl.textContent = cached.title;
                document.title = cached.title;
            }
        }
        try {
            const pdf = await openPdf(new Uint8Array(await cached.bytes.arrayBuffer()));
            release();
            void updateBook(uuid, "pdf", { lastOpened: Date.now() }).catch(() => {});
            void revalidate(cached).catch(() => {}); // offline
            return pdf;
        } catch (err) {
            console.warn("the copy kept here didn't open, reading it from the server:", err);
        }
    }
    // The first pages by range request; the rest once they're up (afterFirstPage).
    const opened = await openPdfStreaming(downloadUrl).catch((err: unknown) => {
        release();
        throw err;
    });
    if (preview) release(); // only what's shown is read
    else {
        void sweep(undefined, uuid).catch(() => {}); // the server answered: tidy up other kept books
        afterFirstPage = () => void keepRest(opened, release);
    }
    return opened.pdf;
}

/** Set by openBook when the file is still to be fetched whole: done once the first page is shown. */
let afterFirstPage: (() => void) | null = null;

async function init(): Promise<void> {
    let pdf: PdfJS.Document;
    try {
        pdf = await openBook();
    } catch (err) {
        resolvePdfReady(null);
        container.className = "reader-message";
        container.textContent = "Couldn't load this PDF.";
        throw err;
    }
    pdfDoc = pdf;
    resolvePdfReady(pdf);
    void pdf
        .getMetadata()
        .then((m) => (pdfAuthor = typeof m?.info?.Author === "string" ? m.info.Author.trim() : ""))
        .catch(() => {});
    view = createPdfView({
        container,
        pdf,
        lib: await loadPdfJs(),
        layout: reader.layout(),
        onShown,
        onZoom: reader.onZoom,
        onDest: (dest) => void destPage(dest, pdf).then((page) => page && jump(page)),
    });
    chrome.setScrubbable(pdf.numPages > 1);
    // A reload returns to where this tab was, which may be newer than what was saved.
    const start = state().page || parseInt(saved?.position || "", 10) || pageAtPercent(saved?.percent, pdf.numPages);
    await view.show(Math.min(pdf.numPages, start)).finally(() => afterFirstPage?.());
    void renderToc(pdf);
}
void init();

// ---- highlights and notes ---------------------------------------------------------
// An annotation's anchor is its page and rectangles in PDF points from the
// page's top left, so it lands on the same words at any zoom. Highlights are
// drawn in percentages of the page, under the text layer.

const anchors = new Map<string, PdfAnchor | null>(); // parsed once per annotation
function anchorOf(a: Annotation): PdfAnchor | null {
    if (!anchors.has(a.id)) anchors.set(a.id, parsePdfAnchor(a.anchor));
    return anchors.get(a.id) ?? null;
}

/** The highlights to show: none in a preview. */
const marks = (): Annotation[] => (preview ? [] : store.list());

function drawMarks(): void {
    if (!view) return;
    const all = marks();
    for (let page = view.first; page <= view.last; page++) {
        const pageEl = view.pageElement(page);
        const size = view.pageSize(page);
        if (!pageEl || !size) continue;
        let layer = pageEl.querySelector<HTMLElement>(".pdf-marks");
        if (!layer) {
            layer = document.createElement("div");
            layer.className = "pdf-marks";
            pageEl.append(layer);
        }
        layer.replaceChildren();
        for (const a of all) {
            const anchor = anchorOf(a);
            if (anchor?.page !== page) continue;
            for (const [x0, y0, x1, y1] of anchor.rects) {
                const mark = document.createElement("div");
                if (a.note) mark.className = "has-note";
                mark.style.setProperty("--hl", colorValue(a.color));
                mark.style.left = `${(x0 / size.w) * 100}%`;
                mark.style.top = `${(y0 / size.h) * 100}%`;
                mark.style.width = `${((x1 - x0) / size.w) * 100}%`;
                mark.style.height = `${((y1 - y0) / size.h) * 100}%`;
                layer.append(mark);
            }
        }
    }
}

/** The highlight under a screen position, with where it is on screen. */
function highlightAt(x: number, y: number): { annotation: Annotation; rect: DOMRect } | null {
    const p = view?.pointAt(x, y);
    const pageEl = p ? view?.pageElement(p.page) : null;
    const size = p ? view?.pageSize(p.page) : null;
    if (!p || !pageEl || !size) return null;
    for (const a of marks()) {
        const anchor = anchorOf(a);
        if (anchor?.page !== p.page) continue;
        if (!anchor.rects.some(([x0, y0, x1, y1]) => p.x >= x0 - 1 && p.x <= x1 + 1 && p.y >= y0 - 1 && p.y <= y1 + 1)) continue;
        const r = pageEl.getBoundingClientRect();
        const left = Math.min(...anchor.rects.map((q) => q[0]));
        const top = Math.min(...anchor.rects.map((q) => q[1]));
        const right = Math.max(...anchor.rects.map((q) => q[2]));
        const bottom = Math.max(...anchor.rects.map((q) => q[3]));
        const sx = r.width / size.w;
        const sy = r.height / size.h;
        return { annotation: a, rect: new DOMRect(r.left + left * sx, r.top + top * sy, (right - left) * sx, (bottom - top) * sy) };
    }
    return null;
}

/**
 * The selection as an anchor: its rectangles on the page it starts on, in
 * points, with the pieces of each line joined (the text layer has a span
 * per run of text).
 */
function selectionAnchor(range: Range): PdfAnchor | null {
    const start = range.startContainer instanceof Element ? range.startContainer : range.startContainer.parentElement;
    const pageEl = start?.closest<HTMLElement>(".pdf-page");
    const page = Number(pageEl?.dataset.page);
    const size = view?.pageSize(page);
    if (!pageEl || !size || !start?.closest(".textLayer")) return null;
    const pr = pageEl.getBoundingClientRect();
    const sx = size.w / pr.width;
    const sy = size.h / pr.height;
    const boxes: [number, number, number, number][] = [];
    for (const r of range.getClientRects()) {
        // Not the layer itself (a whole page selected), nor anything on another page.
        if (r.width < 1 || r.height < 1 || r.height > pr.height / 2 || r.right <= pr.left || r.left >= pr.right || r.bottom <= pr.top || r.top >= pr.bottom) continue;
        boxes.push([
            Math.max(0, (r.left - pr.left) * sx),
            Math.max(0, (r.top - pr.top) * sy),
            Math.min(size.w, (r.right - pr.left) * sx),
            Math.min(size.h, (r.bottom - pr.top) * sy),
        ]);
    }
    boxes.sort((a, b) => a[1] - b[1] || a[0] - b[0]);
    const lines: [number, number, number, number][] = [];
    for (const b of boxes) {
        const last = lines[lines.length - 1];
        const overlap = last ? Math.min(last[3], b[3]) - Math.max(last[1], b[1]) : 0;
        // Same line: mostly the same height span, and next to each other.
        if (last && overlap > 0.5 * Math.min(last[3] - last[1], b[3] - b[1]) && b[0] <= last[2] + (b[3] - b[1])) {
            last[0] = Math.min(last[0], b[0]);
            last[1] = Math.min(last[1], b[1]);
            last[2] = Math.max(last[2], b[2]);
            last[3] = Math.max(last[3], b[3]);
        } else lines.push([...b]);
    }
    if (!lines.length) return null;
    const round = (n: number): number => Math.round(n * 10) / 10;
    return { page, rects: lines.slice(0, 200).map((l) => l.map(round) as [number, number, number, number]) };
}

const store = createAnnotationStore(uuid, "pdf", sync.user, () => {
    drawMarks();
    notesUI.renderList();
});
const notesUI = setupAnnotationUI({
    store,
    onGo(a) {
        const page = anchorOf(a)?.page;
        if (page) jump(page);
        if (window.innerWidth < 700) chrome.sidebar.close();
    },
    compare(a, b) {
        const [p, q] = [anchorOf(a), anchorOf(b)];
        return (p?.page ?? 0) - (q?.page ?? 0) || (p?.rects[0]?.[1] ?? 0) - (q?.rects[0]?.[1] ?? 0);
    },
    toast: chrome.toast,
    onSpeak: (a) => {
        const anc = anchorOf(a);
        if (anc) readAloud.startFromAnchor(anc);
    },
    koreader: sync.signedIn ? { uuid, format: "pdf", sync: () => store.load() } : undefined,
});
// A preview shows no highlights and makes none (selecting text still copies).
if (!preview) void store.load();

// Offer to highlight once a selection in a page's text has stopped changing
// and the pointer is up.
let selecting = false;
let offerTimer: ReturnType<typeof setTimeout> | undefined;
function offerSelection(): void {
    clearTimeout(offerTimer);
    offerTimer = setTimeout(() => {
        if (preview) return;
        const selection = window.getSelection();
        const text = selection?.toString().trim() ?? "";
        if (selecting || !selection?.rangeCount || selection.isCollapsed || !text) return;
        const range = selection.getRangeAt(0);
        const anchor = selectionAnchor(range);
        if (!anchor) return;
        notesUI.offerNew(
            range.getBoundingClientRect(),
            text,
            (color) => {
                const made = store.add({ anchor: JSON.stringify(anchor), text, color, chapter: chapterAt(anchor.page)?.label ?? "", page: anchor.page });
                window.getSelection()?.removeAllRanges();
                return made;
            },
            () => {
                window.getSelection()?.removeAllRanges();
                readAloud.startFromAnchor(anchor);
            },
        );
    }, 250);
}
document.addEventListener("selectionchange", offerSelection);
container.addEventListener("pointerdown", () => (selecting = true));
document.addEventListener("pointerup", () => {
    selecting = false;
    offerSelection();
});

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

// ---- search -----------------------------------------------------------------------
// Pages are searched one at a time, in reading order, so results appear as they
// are found and a new search cancels the old one. Extracted text items are kept
// per page for this visit so repeat searches are instant.

const searchInput = maybeId("search-input", HTMLInputElement);
const searchStatus = maybeId("search-status");
const searchResults = maybeId("search-results");
const MAX_HITS = 300;
const searchPageCache = new Map<number, PdfTextItem[]>();
let searchRun = 0;
let shownHit: PdfSearchHit | null = null;

function openSearch(): void {
    chrome.sidebar.show("search");
    searchInput?.focus();
    searchInput?.select();
}
maybeId("search-btn")?.addEventListener("click", openSearch);

window.addEventListener("keydown", (e) => {
    if (modalOpen()) return;
    if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === "f") {
        e.preventDefault();
        openSearch();
        return;
    }
    if (!e.ctrlKey && !e.metaKey && !e.altKey && (e.key === "i" || e.key === "I")) {
        if (e.target instanceof Element && e.target.closest(".r-bar, .r-sidebar, .r-sheet")) return;
        e.preventDefault();
        const next = togglePdfFilter(pdfFilter.filter, lastActiveFilter);
        setPdfFilter({ ...pdfFilter, filter: next });
        const effective = resolvePdfFilter(next, getSettings().theme, darkScheme.matches);
        chrome.toast(`Page color: ${pdfFilterLabel(next, effective)}`);
    }
});

function clearSearchHit(): void {
    shownHit = null;
    for (const layer of document.querySelectorAll(".pdf-search-hit")) layer.remove();
}

function drawSearchHit(scroll = false): void {
    for (const layer of document.querySelectorAll(".pdf-search-hit")) layer.remove();
    if (!shownHit || !view) return;
    if (shownHit.page < view.first || shownHit.page > view.last) return;
    const pageEl = view.pageElement(shownHit.page);
    const size = view.pageSize(shownHit.page);
    if (!pageEl || !size || !shownHit.rects.length) return;

    const layer = document.createElement("div");
    layer.className = "pdf-search-hit";
    for (const [x0, y0, x1, y1] of shownHit.rects) {
        const mark = document.createElement("div");
        mark.style.setProperty("--hl", colorValue("yellow"));
        mark.style.left = `${(x0 / size.w) * 100}%`;
        mark.style.top = `${(y0 / size.h) * 100}%`;
        mark.style.width = `${((x1 - x0) / size.w) * 100}%`;
        mark.style.height = `${((y1 - y0) / size.h) * 100}%`;
        layer.append(mark);
    }
    pageEl.append(layer);

    if (scroll) {
        const o = view.overflows();
        if (o.x || o.y) layer.firstElementChild?.scrollIntoView({ block: "nearest", inline: "nearest" });
    }
}

async function pageSearchItems(pdf: PdfJS.Document, pageNum: number): Promise<PdfTextItem[]> {
    const cached = searchPageCache.get(pageNum);
    if (cached) return cached;
    const page = await pdf.getPage(pageNum);
    const vp = page.getViewport({ scale: 1 });
    const items = textItems((await page.getTextContent()).items, vp);
    searchPageCache.set(pageNum, items);
    return items;
}

function hitItem(hit: PdfSearchHit): HTMLLIElement {
    const li = document.createElement("li");
    const a = document.createElement("a");
    a.href = "#";
    const where = document.createElement("span");
    where.className = "hit-where";
    where.textContent = [chapterAt(hit.page)?.label, `Page ${hit.page}`].filter(Boolean).join(" · ");
    a.append(where);

    const { excerpt, matchStart, matchLen } = hit;
    if (matchLen <= 0 || matchStart < 0 || matchStart + matchLen > excerpt.length) {
        a.append(excerpt);
    } else {
        const mark = document.createElement("mark");
        mark.textContent = excerpt.slice(matchStart, matchStart + matchLen);
        a.append(excerpt.slice(0, matchStart), mark, excerpt.slice(matchStart + matchLen));
    }

    a.addEventListener("click", (e) => {
        e.preventDefault();
        shownHit = hit;
        if (view && hit.page >= view.first && hit.page <= view.last) {
            drawSearchHit(true);
        } else {
            if (keepsHistory(target)) history.pushState({ depth: (state().depth ?? 0) + 1 } satisfies PdfState, "");
            void view?.show(hit.page).then(() => drawSearchHit(true));
        }
        // On a phone the sidebar covers the page.
        if (window.innerWidth < 700) chrome.sidebar.close();
    });
    li.append(a);
    return li;
}

async function search(query: string): Promise<void> {
    if (!searchStatus || !searchResults) return;
    const run = ++searchRun;
    clearSearchHit();
    searchResults.replaceChildren();
    if (query.length < 2) {
        searchStatus.textContent = query ? "Type at least 2 characters." : "";
        return;
    }
    searchStatus.textContent = "Searching…";
    const pdf = pdfDoc ?? (await pdfReady);
    if (run !== searchRun) return;
    if (!pdf) {
        searchStatus.textContent = "Couldn't search this PDF.";
        return;
    }
    let hits = 0;
    const count = pdf.numPages;
    for (let p = 1; p <= count && hits < MAX_HITS; p++) {
        let found: PdfSearchHit[] = [];
        try {
            const items = await pageSearchItems(pdf, p);
            if (run !== searchRun) return;
            found = searchPageItems(items, p, query, MAX_HITS - hits);
        } catch {
            /* a page whose text can't be read has no matches */
        }
        if (run !== searchRun) return;
        for (const hit of found) searchResults.append(hitItem(hit));
        hits += found.length;
        searchStatus.textContent = `Searching… ${Math.round((p / count) * 100)}%`;
    }
    searchStatus.textContent = hits === 0 ? "No matches." : hits >= MAX_HITS ? `First ${MAX_HITS} matches.` : `${hits} match${hits === 1 ? "" : "es"}.`;
}

maybeId("search-form")?.addEventListener("submit", (e) => {
    e.preventDefault();
    void search(searchInput?.value.trim() ?? "");
});
searchInput?.addEventListener("input", () => {
    if (!searchInput.value) void search("");
});
