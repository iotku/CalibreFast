import { colorValue, setupAnnotationUI } from "./annotation-ui.js";
import { createAnnotationStore, type Annotation } from "./annotations.js";
import { currentUser, getBook, registerWorker, updateBook, type CachedBook } from "./book-cache.js";
import { shouldKeep, storeBook, sweep } from "./retention.js";
import { holdBackgroundDownloads } from "./page-busy.js";
import { createSyncIndicator } from "./sync-indicator.js";
import { keepCover } from "./offline-books.js";
import { byId, el, errorMessage, maybeId, modalOpen } from "./dom.js";
import { isolateChapter, openEpub } from "./epub-open.js";
import { chapterInput } from "./chapter-input.js";
import { setupFootnotes } from "./footnote-popup.js";
import { setupJumpBack } from "./jump-back.js";
import { markWide, PICTURE_ATTR, setupZoomMarks, WIDE_ATTR, zoomedAt } from "./zoom-marks.js";
import { setupZoomViewer } from "./zoom-viewer.js";
import { allowEpubChapters } from "./trusted.js";
import { canInflate, FetchError, openBuffer, openRemote, type EpubSource } from "./epub-source.js";
import { syncGuestBook } from "./guest-sync.js";
import { offerSignIn, pageColors, setupChrome } from "./reader-chrome.js";
import { keepsHistory, leaveReader, previewSync, readerBook, type ReaderBook } from "./reader-preview.js";
import { getSettings, onSettingsChange, type ReaderSettings } from "./reader-settings.js";
import { blankPages } from "./reader-blank.js";
import { runChaptersOn } from "./reader-run.js";
import { noteFormatOpened } from "./last-format.js";
import { createActivityTracker } from "./activity.js";
import { clearScrollPadding } from "./pdf-scroll.js";
import { setupReadAloud } from "./reader-tts.js";
import { coverPath } from "./tts-media.js";
import type { ReadingMark } from "./reader-tts.js";
import { elementById, noteBlocks } from "./footnote-text.js";
import { readAloudPlace } from "./tts-place.js";
import { createWheelTurner } from "./wheel-turn.js";
import { createReadingSync, renderBookmarks, type Bookmark, type BookmarkHandlers } from "./reading-sync.js";

const found = readerBook();
if (!found) {
    document.body.replaceChildren(el("p", {}, "No book specified."));
    throw new Error("missing uuid");
}
const target: ReaderBook = found;
const uuid: string = target.id;
/** Opened from the metadata editor: nothing is kept or saved (reader-preview.ts). */
const preview = target.preview;
/**
 * "epub", or a Kindle format read converted to EPUB (formats.ts): places are
 * saved under it. A converted book isn't kept in this browser (there is no
 * store for it): it is read from the server each time, as with "never keep".
 */
const format = target.format;
const keeps = !preview && format === "epub";

const container = byId("reader-container");
const settings = getSettings;
document.body.dataset.margin = settings().margin;
document.body.dataset.flow = settings().flow;

/** A book of fixed pages (pictures of pages, mostly): they're scaled to fit, not reflowed. */
let fixedPages = false;
/**
 * The narrowest text area (px) shown as two pages. epub.js's own 800 made
 * columns of about 45 letters, where justified text is full of wide gaps. Each
 * page of a spread gets 5/12 of the area (the rest is the gap between them):
 * 450px at the default text size, more for larger text.
 */
const minSpreadWidth = (): number => (fixedPages ? 800 : Math.round((1080 * settings().fontSize) / 100));
/** Tells the stylesheet, which keeps a page on its own from getting too wide to read. */
const stylePageWidth = (): void => {
    document.body.style.setProperty("--r-text-scale", String(settings().fontSize / 100));
    document.body.style.setProperty("--r-min-spread", `${minSpreadWidth()}px`);
    document.body.toggleAttribute("data-fixed-pages", fixedPages);
};
stylePageWidth();

const chrome = setupChrome({
    onScrub: (fraction, done) => scrub(fraction, done),
    onTheme: () => restyle(),
});
chrome.setScrubbable(false);

/**
 * Opening a book:
 *   - a copy kept in this browser (book-cache.ts) opens at once, offline too;
 *   - otherwise only what the first page needs is read from the server
 *     (epub-source.ts: HTTP ranges of the .epub), and the whole file follows
 *     in the background, to be kept for next time and for offline reading;
 *   - browsers without DecompressionStream download it whole first, as before.
 * Chapters are always rendered by epub.js in a sandboxed iframe without
 * scripts; nothing from the book is served by our origin as a page.
 * A preview neither uses nor keeps a copy in this browser.
 */
allowEpubChapters(); // epub.js sets each chapter as its sandboxed iframe's srcdoc
if (!preview) registerWorker();
// Background book downloads in other tabs wait while this book loads (page-busy.ts).
const releaseDownloads = preview ? (): void => {} : holdBackgroundDownloads();
// The top bar's sync button: saved offline, and synced with the server (sync-indicator.ts).
const syncButton = keeps ? createSyncIndicator(uuid, "epub") : null;
const downloadUrl = target.file(format);
/** Below this the whole file is fetched at once: it usually beats the ranges. */
const SMALL_BOOK = 3 << 20;

/** The whole .epub, streamed; onProgress gets the text to show, and the fraction (null: size unknown). */
async function downloadBook(onProgress?: (text: string, fraction: number | null) => void): Promise<{ buf: Uint8Array; lastModified: string }> {
    const res = await fetch(downloadUrl, { credentials: "same-origin" });
    // 422: a Kindle book that can't be converted (DRM); the server says which (convert_read.go).
    if (res.status === 422) throw new Error((await res.text()).trim().slice(0, 200));
    if (!res.ok || !res.body) throw new Error(`HTTP ${res.status}`);
    const total = Number(res.headers.get("content-length")) || 0;
    const chunks: Uint8Array[] = [];
    let got = 0;
    const reader = res.body.getReader();
    for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        chunks.push(value);
        got += value.length;
        onProgress?.(total ? `Loading ${Math.round((got / total) * 100)}%` : `Loading ${(got / 1048576).toFixed(1)} MB`, total ? got / total : null);
    }
    const buf = new Uint8Array(got);
    let at = 0;
    for (const c of chunks) {
        buf.set(c, at);
        at += c.length;
    }
    return { buf, lastModified: res.headers.get("last-modified") ?? "" };
}

let source: EpubSource | null = null;
let cached: CachedBook | null = null;
let book: EpubJS.Book;
/** A file's path inside the book from a URL epub.js made. */
let pathOf = (url: string): string => decodeURIComponent(url.replace(/^\/+/, "").split("#")[0] ?? "");
try {
    cached = keeps ? await getBook(uuid).catch(() => null) : null;
    if (cached?.title) {
        const titleEl = document.getElementById("book-title");
        if (titleEl && !titleEl.textContent?.trim()) {
            titleEl.textContent = cached.title;
            document.title = cached.title;
        }
    }
    if (cached && canInflate) {
        source = openBuffer(new Uint8Array(await cached.bytes.arrayBuffer()), cached.lastModified);
    } else if (canInflate) {
        source = await openRemote(downloadUrl).catch((err: unknown) => {
            console.warn("reading the book in parts failed, downloading it whole:", err);
            return null;
        });
        if (!source) {
            const { buf, lastModified } = await downloadBook((t) => chrome.setPosition(t));
            source = openBuffer(buf, lastModified);
        }
    }
    if (source) {
        const opened = openEpub(source, uuid);
        book = opened.book;
        pathOf = opened.pathOf;
    } else {
        const { buf } = await downloadBook((t) => chrome.setPosition(t));
        book = ePub(buf.buffer as ArrayBuffer); // JSZip, in memory
        // Once opened: epub.js's own hook, which makes the blob: URLs, comes first.
        const { opened, spine } = book;
        opened.then(
            () => spine.hooks.serialize.register((output, section) => void (section.output = isolateChapter(section.output ?? output))),
            () => {}, // a book that can't be opened is reported below
        );
    }
    chrome.setPosition("—");
} catch (err) {
    showFailed(err);
    throw err;
}

/** The book won't show: says so in its place. */
function showFailed(err: unknown): void {
    releaseDownloads(); // nothing more is loading: background downloads needn't wait
    chrome.setPosition("Failed to load");
    container.className = "reader-message";
    container.textContent = `Couldn't load this book (${errorMessage(err)}).`;
}

/** Page numbers generated for the file being read, to keep with it. */
let pageLocations: string | undefined;

/**
 * Keep the whole file in this browser, with the book's title for the offline
 * page. sameFile: it is the file being read, so its page numbers go with it.
 */
async function keepCopy(buf: Uint8Array, lastModified: string, sameFile: boolean): Promise<void> {
    // The book's own choice (offline-control.ts), then the device's (prefs.ts, retention.ts).
    if (!keeps || !shouldKeep(uuid, buf.length)) return;
    await book.ready;
    const meta = book.packaging?.metadata;
    await storeBook({
        uuid,
        format: "epub",
        user: currentUser(),
        bytes: new Blob([buf as BlobPart], { type: "application/epub+zip" }),
        lastModified,
        size: buf.length,
        title: meta?.title || document.title,
        authors: meta?.creator ?? "",
        // Read now, not when called: generated while this waited, they would
        // otherwise be lost (updateBook below finds no copy to add them to).
        locations: sameFile ? pageLocations : undefined,
        lastOpened: Date.now(),
        statusSeen: cached?.statusSeen,
        savedAt: cached?.savedAt,
    });
    void keepCover(uuid).catch(() => {}); // for the offline Reading page (offline-books.ts)
}

/**
 * The rest of the book in the background (when it was read in parts), then
 * kept for next time. Resolves when that is over, whether it worked or not:
 * page numbers and search wait for it, and otherwise read chapter by chapter.
 */
let wholeDone: Promise<void> = Promise.resolve();
function fetchRest(): void {
    const src = source;
    if (!src || src.whole) return;
    syncButton?.downloading(null);
    wholeDone = downloadBook((_, f) => syncButton?.downloading(f))
        .then(async ({ buf, lastModified }) => {
            // The file changed since the first page was read: keep the new one for next time only.
            const same = lastModified === src.lastModified;
            if (same) src.useBuffer(buf);
            await keepCopy(buf, lastModified, same);
        })
        .catch((err: unknown) => console.warn("downloading the rest of the book failed:", err))
        .finally(() => syncButton?.downloading(false));
}
if (source) syncButton?.setSize(source.size);
if (source && !source.whole && source.size < SMALL_BOOK) fetchRest();

if (cached) {
    void updateBook(uuid, "epub", { lastOpened: Date.now() }).catch(() => {});
    // The copy kept here may be out of date: check, and fetch the new one for next time.
    void fetch(downloadUrl, { method: "HEAD", credentials: "same-origin" })
        .then(async (res) => {
            if (res.ok) void sweep(undefined, uuid).catch(() => {}); // online: tidy up other kept books
            const lm = res.headers.get("last-modified") ?? "";
            if (!res.ok || !lm || lm === cached?.lastModified) return;
            const { buf, lastModified } = await downloadBook();
            await keepCopy(buf, lastModified, false);
            chrome.toast("A newer copy of this book was downloaded. Reopen it to see it.");
        })
        .catch(() => {}); // offline
} else if (source && !preview) {
    void sweep(undefined, uuid).catch(() => {}); // the server answered: tidy up other kept books
}
if (!cached && source?.whole) {
    // Downloaded whole (small book, or no Range support): keep it.
    syncButton?.downloading(null);
    void source.complete
        .then((buf) => keepCopy(buf, source?.lastModified ?? "", true))
        .catch(() => {})
        .finally(() => syncButton?.downloading(false));
}

const epubFlow = (s: ReaderSettings): string => (s.flow === "scrolled" ? "scrolled-doc" : "paginated");
const rendition = book.renderTo(container, { width: "100%", height: "100%", flow: epubFlow(settings()), minSpreadWidth: minSpreadWidth() });
/** One page or two, for the current text size. Takes effect at the next resize(). */
const updatePageWidth = (): void => {
    stylePageWidth();
    // Not rendition.spread(): it lays out at once, and resize() would then see nothing to do.
    rendition.settings.minSpreadWidth = minSpreadWidth();
    rendition._layout?.spread(undefined, minSpreadWidth());
};
// When a chapter fails to load, epub.js only emits this: display() would never
// settle, and everything queued after it (page turns too) would wait forever.
rendition.on("displayerror", (err) => rendition.displaying?.reject(err));
/** Each chapter starts on the page after the one before (reader-run.ts). */
const run = runChaptersOn(rendition);
rendition.on("relocated", (loc) => {
    // Sections with nothing in them may follow, which epub.js counts.
    if (loc && run.atEnd()) loc.atEnd = true;
});

let bookLang = "";
/** Right-to-left books turn the other way: "forward" is to the left. */
let rtl = false;
void book.ready.then(() => {
    const meta = book.packaging?.metadata;
    bookLang = meta?.language ?? "";
    rtl = meta?.direction === "rtl";
    if (meta?.layout === "pre-paginated") {
        fixedPages = true;
        updatePageWidth();
    }
    const title = byId("book-title");
    if (!title.textContent && meta?.title) title.textContent = meta.title;
    if (meta?.title) document.title = meta.title;
});

// ---- typography and colours -------------------------------------------------
// A stylesheet of ours in every chapter, after the book's own.

const FONTS = {
    serif: '"Iowan Old Style", "Palatino Linotype", Palatino, Georgia, serif',
    sans: 'system-ui, -apple-system, "Segoe UI", Roboto, sans-serif',
    mono: 'ui-monospace, "SF Mono", Menlo, Consolas, monospace',
};
const STYLE_ID = "cf-reader-style";

function contentCss(): string {
    const s = settings();
    const c = pageColors();
    const text = "body p, body li, body dd, body blockquote";
    const rules = [
        `html { font-size: ${s.fontSize}% !important; }`,
        // The page colour is ours (the window's), so the margins match. An
        // iframe is only see-through when its colour scheme matches ours.
        `:root { color-scheme: ${c.dark ? "dark" : "light"}; }`,
        "html, body { background: transparent !important; }",
        `body { color: ${c.fg}; }`,
        "img, svg, video { max-width: 100% !important; max-height: 100vh !important; object-fit: contain; break-inside: avoid; }",
        // A code block wider than its page is clipped to it rather than
        // running into the next page; a flagged one (markWide) fades out at
        // the cut and opens in the zoom viewer when tapped, as pictures do.
        "pre { max-width: 100% !important; box-sizing: border-box !important; overflow-x: clip !important; }",
        `pre[${WIDE_ATTR}] { cursor: zoom-in; mask-image: linear-gradient(to left, transparent, #000 3em); -webkit-mask-image: linear-gradient(to left, transparent, #000 3em); }`,
        `[${PICTURE_ATTR}] { cursor: zoom-in; }`,
        // The sentence being read aloud (reader-tts.ts).
        `::highlight(cf-tts) { background-color: color-mix(in srgb, ${c.link} 28%, transparent); }`,
    ];
    // Light keeps the book's own colours. Every other theme replaces text
    // and background colours (images are left alone).
    const lightNow = s.theme === "light" || (s.theme === "auto" && !c.dark);
    if (!lightNow) {
        rules.push(
            `body { color: ${c.fg} !important; }`,
            "body * { color: inherit !important; background-color: transparent !important; border-color: currentColor !important; }",
            `a:link, a:visited, a:link *, a:visited * { color: ${c.link} !important; }`,
        );
    }
    if (s.font !== "publisher") {
        rules.push(`body, body *:not(pre):not(code):not(kbd):not(samp) { font-family: ${FONTS[s.font]} !important; }`);
    }
    if (s.lineHeight) rules.push(`body, ${text}, body div { line-height: ${s.lineHeight} !important; }`);
    if (s.align !== "publisher") rules.push(`${text} { text-align: ${s.align} !important; }`);
    if (s.hyphens) {
        rules.push(
            `body, ${text} { hyphens: auto !important; -webkit-hyphens: auto !important; }`,
            // Not headings, nor code, where a hyphen would read as part of it.
            "body :is(h1, h2, h3, h4, h5, h6, pre, code, kbd, samp) { hyphens: manual !important; -webkit-hyphens: manual !important; }",
        );
    }
    // In scrolled mode epub.js sizes body to the full container width before
    // subtracting a vertical scrollbar, which causes horizontal overflow; keep
    // the chapter fitted to the iframe and wrap long words/code cleanly.
    if (s.flow === "scrolled") {
        rules.push(
            "html, body { width: auto !important; max-width: 100% !important; overflow-x: hidden !important; box-sizing: border-box !important; }",
            "body { overflow-wrap: break-word; word-wrap: break-word; }",
            "pre { white-space: pre-wrap; overflow-wrap: anywhere; }",
            "code { overflow-wrap: break-word; }",
            "table { max-width: 100% !important; }",
        );
    }
    return rules.join("\n");
}

function styleDocument(doc: Document): void {
    let el = doc.getElementById(STYLE_ID);
    if (!el) {
        el = doc.createElement("style");
        el.id = STYLE_ID;
        (doc.head ?? doc.documentElement).appendChild(el);
    }
    el.textContent = contentCss();
    // Hyphenation needs to know the language.
    if (bookLang && !doc.documentElement.getAttribute("lang")) doc.documentElement.setAttribute("lang", bookLang);
}

/** Applies the current settings to the chapters on screen. */
function restyle(): void {
    for (const c of rendition.getContents()) {
        styleDocument(c.document);
        markWide(c.document);
    }
}
rendition.hooks.content.register((contents) => {
    relativeFontSizes(contents.document);
    styleDocument(contents.document);
});

// ---- the book's font sizes --------------------------------------------------
// The reader's text size is the root size (html, above). A book that sizes its
// text in absolute units (p { font-size: 12pt }, or px, or "small") ignores
// it, so those sizes become the same size in rem: what the publisher meant at
// the default text size, scaled by the reader's. Relative sizes (em, %, rem)
// already follow the root and are left alone, so headings, small print and
// the like keep their proportions.

/** One rem is the default 16px (12pt). */
const REM_PER_UNIT: Record<string, number> = { px: 1 / 16, pt: 1 / 12, pc: 1, in: 6, cm: 6 / 2.54, mm: 0.6 / 2.54, q: 0.15 / 2.54 };
/** The CSS absolute-size keywords, as browsers size them from a 16px medium. */
const KEYWORD_REM: Record<string, number> = {
    "xx-small": 9 / 16, "x-small": 10 / 16, small: 13 / 16, medium: 1, large: 18 / 16, "x-large": 1.5, "xx-large": 2, "xxx-large": 3,
};

/** An absolute font size as rem, or "" for a relative one (or anything else). */
function remFontSize(value: string): string {
    const v = value.trim().toLowerCase();
    const kw = KEYWORD_REM[v];
    if (kw !== undefined) return `${+kw.toFixed(4)}rem`;
    const m = /^(\d*\.?\d+)(px|pt|pc|in|cm|mm|q)$/.exec(v);
    if (!m) return "";
    return `${+(parseFloat(m[1]) * REM_PER_UNIT[m[2]]).toFixed(4)}rem`;
}

function relativeStyle(style: CSSStyleDeclaration): void {
    const rem = style.fontSize ? remFontSize(style.fontSize) : "";
    if (rem) style.setProperty("font-size", rem, style.getPropertyPriority("font-size"));
}

// Duck-typed: a chapter's frame has CSSOM classes of its own, so instanceof
// with ours would never match.
function relativeRules(rules: CSSRuleList, depth: number): void {
    for (const rule of Array.from(rules)) {
        const r = rule as Partial<CSSImportRule & CSSStyleRule & CSSGroupingRule>;
        if (r.styleSheet) {
            if (depth < 8) relativeSheet(r.styleSheet, depth + 1);
            continue;
        }
        // Style rules, and the ones inside @media, @supports and the like.
        if (r.style) relativeStyle(r.style);
        if (r.cssRules) relativeRules(r.cssRules, depth);
    }
}

function relativeSheet(sheet: CSSStyleSheet, depth: number): void {
    try {
        relativeRules(sheet.cssRules, depth);
    } catch {
        // A sheet we may not read (another origin): it keeps its sizes.
    }
}

/** Turns the chapter's absolute font sizes, in its stylesheets and style attributes, into rem. */
function relativeFontSizes(doc: Document): void {
    const done = new WeakSet<StyleSheet>();
    const sweep = (): void => {
        for (const sheet of Array.from(doc.styleSheets)) {
            if (done.has(sheet) || (sheet.ownerNode as Element | null)?.id === STYLE_ID) continue;
            done.add(sheet);
            relativeSheet(sheet, 0);
        }
    };
    sweep();
    // Sheets still loading are done when they arrive.
    for (const link of Array.from(doc.querySelectorAll<HTMLLinkElement>('link[rel~="stylesheet"]'))) {
        if (!link.sheet) link.addEventListener("load", sweep, { once: true });
    }
    for (const el of Array.from(doc.querySelectorAll<HTMLElement>("[style]"))) relativeStyle(el.style);
}

// Settings that change how much fits on a page: lay out again, once the
// taps on a stepper have stopped.
let relayoutTimer: ReturnType<typeof setTimeout> | undefined;
// epub.js places highlights again only when a chapter's frame changes size,
// and resize() does nothing when the window hasn't. Text that moved inside
// the same frame (line spacing, font, alignment) would leave them where the
// words were, so they're placed again after every relayout, and once it has
// settled on a page (a resize that does take shows the chapter again, later).
const placeMarks = (): void => {
    requestAnimationFrame(() => {
        const views = rendition.views();
        const all = Array.isArray(views) ? views : views.all();
        for (const v of all) v.pane?.render();
        zoomMarks.place(all); // the magnifiers on pictures and code blocks
    });
};
const zoomViewer = setupZoomViewer();
const zoomMarks = setupZoomMarks({ container, scrolled: () => settings().flow === "scrolled", open: (what) => zoomViewer.open(what) });
/** Told after each relayout: read aloud keeps the sentence being read on screen. */
const relayoutListeners: (() => void)[] = [];
/** A place to go back to after a relayout. */
interface LayoutAnchor {
    /** What to display: a CFI, or a chapter's href for its very start. */
    target: string;
    /** The picture at the top of the screen, as its number among the chapter's: a CFI only finds text. */
    picture?: number;
}
/**
 * Where the reader was when a layout setting started changing: the start of
 * the page then on screen. Text reflows under a fixed scroll offset, so
 * without going back to it a size change lands on unrelated text, and each
 * further step drifts further. Going back shows the page holding that word,
 * which seldom starts with it: the next change starts again from the same
 * word, not from the new page's start (that would creep back a little each
 * step), until the reader leaves the page it led to. A chapter's first screen
 * is the exception: whatever led there, it stays the chapter's first screen.
 */
let layoutAnchor: LayoutAnchor | null = null;
let keptAnchor: { anchor: LayoutAnchor; page: string | null } | null = null;
const PICTURES = "img, svg, video";
const anchorNow = (cfi: string): LayoutAnchor => {
    const start = chapterStart();
    return start ? { target: start } : (keptAnchor?.anchor ?? screenAnchor(cfi));
};
const anchorLayout = (): void => {
    if (!layoutAnchor && currentCfi) layoutAnchor = anchorNow(currentCfi);
};
/** The box epub.js scrolls (or, in pages, moves a screen at a time). */
const scroller = (): HTMLElement | null => container.querySelector<HTMLElement>(".epub-container");
/** The chapter's href when its first screen is the one showing. */
function chapterStart(): string | null {
    if (!currentStart) return null;
    const sc = scroller();
    const first = settings().flow === "scrolled" ? !!sc && sc.scrollTop <= 2 : currentStart.displayed?.page === 1;
    return first ? (book.spine.get(currentStart.index)?.href ?? null) : null;
}
/** What the screen starts with. cfi: epub.js's idea of it, which is about text only, and sometimes early. */
function screenAnchor(cfi: string): LayoutAnchor {
    const contents = currentStart ? run.contentsOf(currentStart.index) : null;
    const range = rendition.getRange(cfi);
    if (!contents || !range) return { target: cfi };
    let target = cfi;
    const node = range.startContainer;
    if (node.nodeType === Node.TEXT_NODE) {
        // epub.js counts from the first letter, not from the white space
        // before it, so the place is that much too early: maybe a page.
        const text = node.textContent ?? "";
        const lead = text.length - text.trimStart().length;
        if (lead && range.startOffset + lead < text.length) {
            range.setStart(node, range.startOffset + lead);
            range.collapse(true);
            target = contents.cfiFromRange(range);
        }
    }
    // moveTo (below) has no right-to-left form: those go by the text.
    const frame = contents.window.frameElement;
    if (rtl || !frame) return { target };
    const box = container.getBoundingClientRect();
    const at = frame.getBoundingClientRect();
    const picture = Array.from(contents.document.querySelectorAll(PICTURES)).findIndex((p) => {
        const r = p.getBoundingClientRect();
        if (r.width < 2 || r.height < 2) return false;
        const left = at.left + r.left;
        const top = at.top + r.top;
        return left >= box.left - 1 && left < box.right && top >= box.top - 1 && top < box.bottom && range.comparePoint(p, 0) < 0;
    });
    return picture < 0 ? { target } : { target, picture };
}
async function showAnchor({ target, picture }: LayoutAnchor): Promise<void> {
    await rendition.display(target);
    if (picture !== undefined) {
        const p = run.contentsOf(book.spine.get(target)?.index ?? -1)?.document.querySelectorAll(PICTURES)[picture];
        const r = p?.getBoundingClientRect();
        if (r?.width) rendition.moveTo({ left: r.left, top: r.top });
    }
    await rendition.reportLocation();
}
const relayout = async (): Promise<void> => {
    updatePageWidth();
    rendition.resize();
    const anchor = layoutAnchor;
    layoutAnchor = null;
    // Before the listeners: read aloud then follows its sentence from here.
    if (anchor) {
        try {
            keptAnchor = null;
            await showAnchor(anchor);
            keptAnchor = { anchor, page: currentCfi };
        } catch (e) {
            console.error(e);
        }
    }
    placeMarks();
    for (const cb of relayoutListeners) cb();
};
rendition.on("relocated", placeMarks);

/**
 * Sizes each chapter's view to its text again. epub.js measures a chapter
 * when it loads (and once at fonts.ready), but it doesn't see text that
 * reflows into another column later: the page's own box doesn't change size.
 * The view is then a page short, and from what is now the second-to-last
 * page epub.js decides the chapter is over and skips its last page.
 */
const remeasure = (): void => {
    for (const c of rendition.getContents()) c.resizeCheck();
};
// A font that arrives after the text was laid out moves it again.
rendition.hooks.content.register((contents) =>
    contents.document.fonts.addEventListener("loadingdone", () => {
        contents.resizeCheck();
        placeMarks();
    }),
);
onSettingsChange((s, changed) => {
    if (changed.includes("margin")) document.body.dataset.margin = s.margin;
    if (changed.includes("flow")) {
        document.body.dataset.flow = s.flow;
        if (s.flow !== "scrolled") clearScrollPadding(container, "--epub-scroll-pad-bottom");
        rendition.flow(epubFlow(s));
        restyle();
        if (currentCfi) void rendition.display(currentCfi);
        return;
    }
    const layout: (keyof ReaderSettings)[] = ["font", "fontSize", "lineHeight", "margin", "align", "hyphens"];
    if (!changed.some((k) => layout.includes(k))) return;
    anchorLayout();
    restyle();
    clearTimeout(relayoutTimer);
    relayoutTimer = setTimeout(() => void relayout(), 150);
});
// The page's box moves with the bars' measured heights, which epub.js
// (watching only the window) wouldn't notice.
new ResizeObserver(() => {
    clearTimeout(relayoutTimer);
    relayoutTimer = setTimeout(() => void relayout(), 150);
}).observe(container);

// ---- position: resume (local or synced), save as the reader moves ----------

/** The book's title as the page shows it, for the Reading list kept for offline (offline-books.ts). */
const bookTitle = (): string => document.getElementById("book-title")?.textContent?.trim() ?? "";

const sync = preview
    ? previewSync(chrome.setStatus)
    : await createReadingSync(uuid, format, {
          legacyKey: format === "epub" ? `reader-cfi-${uuid}` : undefined,
          onStatus: chrome.setStatus,
          title: bookTitle,
      });
if (keeps) noteFormatOpened(sync.user, uuid, "epub"); // the book's cover opens this format next time (last-format.ts)
// Just signed in from this page: what was read here signed out goes to the
// account first, so the place below is the synced one.
if (sync.signedIn && !preview) await syncGuestBook(uuid, chrome.setStatus);
const saved = await sync.loadProgress();
if (!sync.signedIn && !preview) {
    chrome.setStatus("Position saved on this device");
    offerSignIn();
}

let locationsReady = false;
let currentCfi: string | null = null;
/** Where the screen starts, as epub.js reported it: the chapter, and the screen within it. */
let currentStart: EpubJS.Location["start"] | null = null;
/** The last place on screen: with currentCfi, the pages the screen shows. */
let currentEndCfi: string | null = null;
/** This screen within its chapter ("3 of 12"); "" when scrolled or the chapter is one screen. */
let currentScreen = "";
let currentPercent = 0;
// The first "relocated" is just the book opening (epub.js may normalise the
// saved CFI to the page start). Only moving away from it is saved — and that
// is what marks the book as being read.
let openingCfi: string | null = null;

function percentFor(loc: EpubJS.Location): number {
    if (loc.atEnd) return 1;
    if (!locationsReady) return 0;
    return book.locations.percentageFromCfi(loc.start.cfi) || 0;
}

/**
 * "p. N of M": the print edition's page numbers when the book has a page
 * list, otherwise synthetic pages (~1600 characters, roughly a printed page;
 * the same on every device and font size). Given where the screen ends too,
 * "pp. N–E of M": a wide screen or small font shows several pages at once,
 * and a range says so instead of seeming to skip pages on every turn.
 */
const CHARS_PER_PAGE = 1600;
function pageText(cfi: string, endCfi?: string | null): string {
    const page = pageAt(cfi);
    if (!page) return "";
    const end = endCfi ? pageAt(endCfi) : null;
    if (end && end.of === page.of && end.n > page.n) return `pp. ${page.n}–${end.n} of ${page.of}`;
    return `p. ${page.n} of ${page.of}`;
}
/** The page (1-based) cfi is on, of how many: as pageText shows it; null until locations are ready. */
function pageAt(cfi: string): { n: number; of: number | string } | null {
    const pl = book.pageList;
    const printed = pl?.pages.length ? pl.pageFromCfi(cfi) : -1;
    if (printed > 0) return { n: printed, of: pl?.lastPage ?? "" };
    if (!locationsReady) return null;
    return { n: book.locations.locationFromCfi(cfi) + 1, of: book.locations.length() };
}
function positionText(cfi: string, percent: number, endCfi?: string | null): string {
    const page = pageText(cfi, endCfi);
    if (!page) return "—";
    return locationsReady ? `${page} · ${Math.round(percent * 100)}%` : page;
}
/** The contents are in (book.ready): chapter names are known, so a change of chapter is announced. */
let tocRendered = false;
function showPosition(): void {
    if (!currentCfi) return;
    chrome.setPosition(positionText(currentCfi, currentPercent, currentEndCfi), currentPercent);
    const label = currentTocEntry()?.label ?? "";
    chrome.setChapter(currentScreen ? (label ? `${label} · ${currentScreen}` : `${currentScreen} in this chapter`) : label, tocRendered ? label : null);
}

/**
 * The screen within its chapter, from epub.js: "3 of 12", moving on by one
 * each turn whatever the screen or font size. epub.js counts columns, two to
 * a screen in a spread, where a chapter may also start on the right page: its
 * screens are counted from the next one.
 */
function screenInChapter(loc: EpubJS.Location): string {
    const d = loc.start.displayed;
    if (!d || settings().flow === "scrolled") return "";
    const per = Math.max(1, rendition._layout?.divisor ?? 1);
    const before = (per - ((d.page - 1) % per)) % per; // its pages on the screen it started on
    const total = Math.ceil((d.total - before) / per);
    if (total <= 1) return "";
    return `${Math.min(total, Math.ceil((d.page - before) / per))} of ${total}`;
}

// ---- reading stats (activity.ts): pages read forward, not jumped to -------

const activity = preview
    ? null
    : createActivityTracker(sync.user, uuid, format, (n) => chrome.toast(`Daily goal reached: ${n} pages read today 🎉`));
/** The page the reader was last on (pageAt); null: unknown, or after a jump. */
let lastPage: number | null = null;
/** How many pages that screen showed: a turn moves on about that many. */
let lastSpan = 1;
/** The next "relocated" comes from going somewhere (display), not from reading on. */
let jumped = true;
const display = rendition.display.bind(rendition);
rendition.display = (target?: string): Promise<void> => {
    jumped = true;
    lastTurn = 1;
    return display(target);
};

function countPages(cfi: string, endCfi: string | null, atEnd: boolean): void {
    const n = pageAt(cfi)?.n ?? null;
    const e = endCfi ? (pageAt(endCfi)?.n ?? null) : null;
    // Reading on: a screen's worth at most (a wide screen shows several
    // pages), or a few for scrolling. More than that skipped pages unread.
    const most = Math.max(5, lastSpan + 1);
    if (!jumped && n !== null && lastPage !== null && n > lastPage && n - lastPage <= most) {
        // The pages left behind were read; the one now at the top isn't done yet,
        // unless this is the end of the book.
        activity?.pagesRead(lastPage, atEnd && e !== null && e >= n ? e : n - 1);
    } else activity?.touch();
    lastSpan = n !== null && e !== null && e >= n ? Math.min(20, e - n + 1) : 1;
    lastPage = n;
    jumped = false;
}

rendition.on("relocated", (loc) => {
    if (!loc?.start?.cfi) return;
    currentCfi = loc.start.cfi;
    currentStart = loc.start;
    // Turned away: coming back to this page later, the word that led to it no longer counts.
    if (keptAnchor && keptAnchor.page !== currentCfi) keptAnchor = null;
    currentEndCfi = loc.end?.cfi ?? null;
    currentScreen = screenInChapter(loc);
    currentPercent = percentFor(loc);
    countPages(currentCfi, currentEndCfi, !!loc.atEnd);
    showPosition();
    markCurrentChapter();
    if (openingCfi === null) {
        openingCfi = currentCfi;
        return;
    }
    if (currentCfi === openingCfi) return;
    openingCfi = ""; // moved: from now on every change is saved
    sync.saveProgress(currentCfi, currentPercent);
});

/** The scrubber: preview while dragging, jump on release. */
function scrub(fraction: number, done: boolean): string | void {
    if (!locationsReady) return;
    const cfi = book.locations.cfiFromPercentage(fraction);
    if (!cfi) return;
    if (!done) return positionText(cfi, fraction);
    pushJump();
    void rendition.display(cfi);
}

// ---- history: in-book jumps (links, contents) can be undone with Back ------

/** history.state on reader entries; depth = jumps since the reader opened. */
interface ReaderState {
    cfi?: string;
    depth?: number;
}
const state = (): ReaderState => (history.state as ReaderState | null) ?? {};

// Keep the current entry pointing at where the reader is now.
rendition.on("relocated", (loc) => {
    if (loc?.start?.cfi) history.replaceState({ depth: state().depth ?? 0, cfi: loc.start.cfi } satisfies ReaderState, "");
});

/** Exactly what was on screen before a jump: an entry's cfi alone can be a little early (screenAnchor). */
interface Place {
    cfi: string;
    anchor: LayoutAnchor;
    /** The chapter the strip of pages started with (reader-run.ts): it decides which pages share a spread. */
    first: number | null;
    /** Scrolling: how far, and in how long a chapter (it no longer holds once that changes). */
    scroll: { top: number; height: number } | null;
    /** The sentence being read aloud, if one was. */
    reading: ReadingMark | null;
}
/** Where each jump left from, by its entry's depth. Gone after a reload: the entry's cfi does then. */
const places = new Map<number, Place>();
const returnTo = (place: Place): Promise<void> => (place.reading ? readAloud.backTo(place.reading, () => showPlace(place)) : showPlace(place));
async function showPlace({ anchor, first, scroll }: Place): Promise<void> {
    run.startWith(first);
    await showAnchor(anchor);
    const sc = scroller();
    if (scroll && sc && settings().flow === "scrolled" && Math.abs(sc.scrollHeight - scroll.height) <= 1) sc.scrollTop = scroll.top;
}

/** Offers the way back after following a link (jump-back.ts). */
const jumpBack = setupJumpBack();
/** The depth of the entry the last link led to. */
let jumpDepth = 0;
rendition.on("relocated", (loc) => {
    if (!loc?.start?.cfi) return;
    // Scrolling reports every stop: a screen's worth of it counts as a move.
    const sc = settings().flow === "scrolled" ? scroller() : null;
    jumpBack.at(sc ? `${loc.start.index}:${Math.round(sc.scrollTop / Math.max(1, sc.clientHeight))}` : loc.start.cfi);
});

/** Call before an in-book jump: the current spot stays behind as a Back entry. Returns it. */
function pushJump(): Place | null {
    jumpBack.hide();
    const cfi = state().cfi ?? currentCfi;
    const sc = scroller();
    const place = currentCfi && cfi ? { cfi, anchor: anchorNow(currentCfi), first: run.first(), scroll: sc && { top: sc.scrollTop, height: sc.scrollHeight }, reading: readAloud.mark() } : null;
    if (!keepsHistory(target)) return place;
    const depth = state().depth ?? 0;
    if (place) places.set(depth, place);
    history.pushState({ depth: depth + 1 } satisfies ReaderState, "");
    return place;
}

/** Follows a link inside the book, and offers the way back. byKey: the focus goes to that. note: it leads to a note, which is all that's read aloud. */
function jumpByLink(to: string, byKey: boolean, note?: { index: number; id: string }): void {
    const place = pushJump();
    const show = (): Promise<unknown> => rendition.display(to);
    if (note) {
        void readAloud.toNote(show, note.index, (doc) => {
            const at = elementById(doc, note.id);
            return at && noteBlocks(at);
        });
    } else void show();
    if (!place) return;
    jumpDepth = state().depth ?? 0;
    // The entry left behind is where Back goes, so using it leaves none too many.
    jumpBack.show(() => (keepsHistory(target) ? history.back() : void returnTo(place)), { focus: byKey });
}

window.addEventListener("popstate", () => {
    const { cfi, depth = 0 } = state();
    if (depth !== jumpDepth) jumpBack.hide();
    const place = places.get(depth);
    places.delete(depth);
    if (place && place.cfi === cfi) void returnTo(place);
    // Back out of the note editor lands on the entry for where we already are.
    else if (cfi && cfi !== currentCfi) void rendition.display(cfi);
});

// The top-bar Back leaves the reader, skipping the in-book jumps.
document.querySelector(".btn-back")?.addEventListener("click", () => leaveReader(target, state().depth ?? 0, chrome.setStatus));

// ---- turning pages ----------------------------------------------------------

/**
 * Screens are a whole number of px apart, but where devicePixelRatio isn't a
 * whole number (2.25 on a Pixel 8 Pro) the browser keeps scroll offsets on
 * the device-pixel grid: the second screen is at 394.67 rather than 394, the
 * first at 0.44. epub.js compares the offset exactly (offset + width + delta
 * <= scrollWidth: is there another screen; offset > 0: is there one before),
 * so it skipped a chapter's last screen. Setting the offset doesn't help (the
 * browser moves it off again), so reads of the page container's scrollLeft
 * give the screen edge instead when they're within a pixel of one.
 */
function snapScrollLeft(sc: HTMLElement): void {
    const native = Object.getOwnPropertyDescriptor(Element.prototype, "scrollLeft");
    const get = native?.get;
    const set = native?.set;
    if (!get || !set || Object.hasOwn(sc, "scrollLeft")) return;
    Object.defineProperty(sc, "scrollLeft", {
        configurable: true,
        get(this: HTMLElement): number {
            const v = get.call(this) as number;
            const d = rendition._layout?.delta;
            if (!d || settings().flow === "scrolled") return v;
            const edge = Math.round(v / d) * d;
            return Math.abs(v - edge) < 1 ? edge : v;
        },
        set(this: HTMLElement, v: number) {
            set.call(this, v);
        },
    });
}

/** Which way the reader last went: blank screens are passed over that way. */
let lastTurn: 1 | -1 = 1;

const reducedMotion = matchMedia("(prefers-reduced-motion: reduce)");

/**
 * Forward (1) or back (-1). In the scrolling layout that is most of a
 * screen, then the next chapter. fromPage: the reader did it on the page
 * (tap, swipe, key), so the bars get out of the way.
 */
function turn(dir: 1 | -1, fromPage = true): void {
    lastTurn = dir;
    if (fromPage) chrome.hideBars();
    if (settings().flow === "scrolled") {
        const sc = container.querySelector<HTMLElement>(".epub-container");
        if (sc) {
            const max = sc.scrollHeight - sc.clientHeight;
            const atEdge = dir > 0 ? sc.scrollTop >= max - 2 : sc.scrollTop <= 2;
            if (!atEdge) {
                sc.scrollBy({ top: dir * sc.clientHeight * 0.9, behavior: reducedMotion.matches ? "auto" : "smooth" });
                return;
            }
        }
    }
    remeasure();
    (dir > 0 ? rendition.next() : rendition.prev()).catch((e: unknown) => {
        // The first and last pages have nowhere to go.
        if (!errorMessage(e).includes("No Section Found")) console.error(e);
    });
}
/** A turn towards the right (1) or left (-1) side of the screen. */
const turnSide = (side: 1 | -1, fromPage = true): void => turn(rtl ? (-side as 1 | -1) : side, fromPage);

byId("prev-btn").addEventListener("click", () => turn(-1, false));
byId("next-btn").addEventListener("click", () => turn(1, false));

// By chapter: the TV remote's Rewind and Fast Forward (tv.ts). Back goes to
// this chapter's start first, then to the one before.
document.addEventListener("cf:chapter", (e) => {
    const dir = (e as CustomEvent<1 | -1>).detail;
    if (!currentStart) return;
    const restart = dir < 0 && chapterStart() === null;
    const to = book.spine.get(restart ? currentStart.index : currentStart.index + dir)?.href;
    if (!to) return;
    chrome.hideBars();
    void rendition.display(to);
});

// ---- blank pages (reader-blank.ts) -------------------------------------------
// A blank page looks like a book that hasn't loaded, so it says it's blank.
// Whole blank screens are turned past, whichever way the reader was going;
// sections with nothing in them never get this far (reader-run.ts).

/** The note on one page of the screen: the left (or only) one, or a spread's right one. */
function makeBlankNote(): { note: HTMLElement; next: HTMLElement } {
    const next = el("button", { type: "button", className: "r-blank-btn" }, "Next page");
    const note = el("div", { className: "r-blank", hidden: true }, el("p", {}, "This page is blank."), next);
    next.addEventListener("click", () => turn(1, false));
    container.append(note);
    return { note, next };
}
const blankNotes = [makeBlankNote(), makeBlankNote()];
// One is enough to announce when both pages are blank.
blankNotes[0]?.note.setAttribute("role", "status");
const hideBlankNotes = (): void => {
    for (const { note } of blankNotes) note.hidden = true;
};

/** The screen a skip turned away from: epub.js may report the same place twice. */
let skippedFrom: string | null = null;
let skips = 0;
/** However many blank screens follow one another, this many are turned past at most. */
const MOST_SKIPS = 12;

function checkBlank(): void {
    const cfi = currentCfi;
    if (!cfi) return;
    const spread = settings().flow !== "scrolled" && (rendition._layout?.divisor ?? 1) > 1;
    const pages = blankPages(
        rendition.getContents().map((c) => c.document),
        container,
        spread ? 2 : 1,
    );
    const blank = pages.every(Boolean); // the whole screen
    if (!blank) {
        skips = 0;
        skippedFrom = null;
    }
    if (blank && settings().flow !== "scrolled" && skips < MOST_SKIPS) {
        if (cfi === skippedFrom) return;
        skippedFrom = cfi;
        skips++;
        // Where the skipping stops is where the book opened: not saved, not read.
        if (openingCfi === cfi) openingCfi = null;
        jumped = true;
        turn(lastTurn, false);
        return;
    }
    // The page after the book's last one is meant to be empty.
    const over = !blank && run.atEnd();
    blankNotes.forEach(({ note, next }, i) => {
        note.classList.toggle("r-blank--left", spread && i === 0);
        note.classList.toggle("r-blank--right", spread && i === 1);
        // Next turns the whole screen: not offered with a page still to read after this one.
        const after = rtl ? pages.slice(0, i) : pages.slice(i + 1);
        next.hidden = !after.every(Boolean);
        note.hidden = !pages[i] || over;
    });
}
rendition.on("relocated", () => {
    hideBlankNotes();
    requestAnimationFrame(checkBlank);
});
relayoutListeners.push(() => requestAnimationFrame(checkBlank));

// ---- read aloud (reader-tts.ts) ----------------------------------------------

let lastLocation: EpubJS.Location | null = null;
rendition.on("relocated", (loc) => {
    if (loc?.start?.cfi) lastLocation = loc;
});
// Read on with the screen locked, the page stays put: the place read to is
// kept from here, so a reload (the phone dropping the page after an alarm
// took the audio) comes back to it, not to where reading began.
const readAloudAt = readAloudPlace<string>(
    (cfi) => history.replaceState({ depth: state().depth ?? 0, cfi } satisfies ReaderState, ""),
    (cfi) => {
        openingCfi = ""; // moved on, by ear
        sync.saveProgress(cfi, (locationsReady && book.locations.percentageFromCfi(cfi)) || currentPercent);
    },
);
const readAloud = setupReadAloud({
    rendition,
    book,
    mediaInfo: () => ({ title: bookTitle() || (book.packaging?.metadata?.title ?? ""), author: book.packaging?.metadata?.creator ?? "", cover: coverPath(uuid) }),
    lang: () => bookLang,
    location: () => lastLocation,
    turnForward: () => turn(1, false),
    container: () => container,
    scrolled: () => settings().flow === "scrolled",
    onRelocated: (cb) =>
        rendition.on("relocated", (loc) => {
            if (loc?.start?.cfi) cb(loc);
        }),
    onRelayout: (cb) => relayoutListeners.push(cb),
    toast: chrome.toast,
    onPlaying: (on) => {
        activity?.listening(on);
        if (!on) readAloudAt.flush();
    },
    onHeard: (cfi) => {
        const n = pageAt(cfi)?.n;
        if (n) activity?.listenedTo(n);
    },
    onReadOffScreen: (cfi) => readAloudAt.heard(cfi),
});

function onKey(e: KeyboardEvent): void {
    if (modalOpen()) return; // typing a note
    if (readAloud.handleKey(e)) return;
    if (e.ctrlKey || e.metaKey || e.altKey) {
        if ((e.ctrlKey || e.metaKey) && e.key === "f") {
            e.preventDefault();
            openSearch();
        }
        return;
    }
    // Keys belong to the control that has focus (the scrubber, a tab, the search box).
    const t = e.target as Element | null;
    if (t?.ownerDocument === document && t.closest?.(".r-bar, .r-sidebar, .r-sheet")) return;
    if (e.key === " " && t?.closest?.(".r-zoom-btn, .r-jump-back")) return; // presses it
    switch (e.key) {
        case "ArrowRight":
            turnSide(1);
            break;
        case "ArrowLeft":
            turnSide(-1);
            break;
        case "PageDown":
            turn(1);
            break;
        case "PageUp":
            turn(-1);
            break;
        case " ":
            turn(e.shiftKey ? -1 : 1);
            break;
        default:
            return;
    }
    e.preventDefault();
}
window.addEventListener("keydown", onKey);

const wheelTurn = createWheelTurner(); // wheel-turn.ts
const onWheel = (e: WheelEvent): void => {
    if (settings().flow === "scrolled" || e.ctrlKey) return;
    e.preventDefault();
    const t = wheelTurn(e);
    if (t) turn(t.dir);
};
// The margins around the chapter take the wheel too.
container.addEventListener("wheel", onWheel, { passive: false });

/**
 * Each chapter is its own document (an iframe), so presses, taps, swipes,
 * the wheel and keys are listened for there, or (Safari) on a surface over
 * it: see chapter-input.ts. A tap on the left or right third turns the
 * page; in the middle it shows or hides the bars.
 */
// Column widths follow the window, and with them which code blocks are clipped.
rendition.on("resized", () => {
    for (const c of rendition.getContents()) markWide(c.document);
    placeMarks();
});

rendition.on("rendered", (section, view) => {
    const sc = container.querySelector<HTMLElement>(".epub-container");
    if (sc) snapScrollLeft(sc);
    const doc = view.document;
    markWide(doc);
    placeMarks();
    // The chapter's box follows its text: a new size is a new layout.
    new ResizeObserver(placeMarks).observe(view.element);
    const input = chapterInput(view);
    const on = input.target;
    // Using the chapter itself is reading too.
    for (const ev of ["keydown", "pointerdown", "wheel", "touchstart"]) on.addEventListener(ev, () => activity?.touch(), { passive: true });
    if (!input.surface) {
        // The surface is part of this page: its pointer, wheel and keys reach
        // this page's own listeners.
        const frameTop = (): number => doc.defaultView?.frameElement?.getBoundingClientRect().top ?? 0;
        doc.addEventListener("mousemove", (e) => chrome.pointerAt(frameTop() + e.clientY));
        // Out of the chapter: to the page around it (whose own mousemove follows) or the window.
        doc.addEventListener("mouseout", (e) => {
            if (!e.relatedTarget) chrome.pointerAt(frameTop() + e.clientY, true);
        });
        doc.addEventListener("wheel", onWheel, { passive: false });
        doc.addEventListener("keydown", onKey);
    }
    // A press that closed a panel does nothing else.
    let swallow = false;
    on.addEventListener("pointerdown", () => {
        const closed = chrome.closePanels();
        swallow = notesUI.dismiss() || closed;
    });

    // Links are handled here (capture phase, before epub.js): in-book links
    // become a history entry plus a jump; external links open in a new tab
    // from this page (the chapter iframe is sandboxed and can't open windows).
    on.addEventListener(
        "click",
        (ev) => {
            const e = ev as MouseEvent;
            const t = input.hit(e);
            const a = t?.closest("a[href]");
            const href = a?.getAttribute("href");
            if (href) {
                e.preventDefault();
                e.stopImmediatePropagation();
            }
            if (swallow) {
                swallow = false;
                return;
            }
            if (a && href) {
                openLink(a, href, section, e.detail === 0);
                return;
            }
            const p = input.toChapter(e);
            const hit = preview ? null : highlightAt(doc, p.x, p.y);
            if (hit) {
                notesUI.offerExisting(toScreen(doc, hit.rect), hit.annotation);
                return;
            }
            if (doc.getSelection()?.toString() || t?.closest("input, button, select, textarea, audio, video, summary")) return;
            const x = (doc.defaultView?.frameElement?.getBoundingClientRect().left ?? 0) + p.x;
            if (x < window.innerWidth * 0.3) turnSide(-1);
            else if (x > window.innerWidth * 0.7) turnSide(1);
            else {
                // The middle of a picture or a clipped code block opens it; the sides still turn.
                const zoomed = zoomedAt(t);
                if (zoomed) zoomViewer.open(zoomed);
                else chrome.toggleBars();
            }
        },
        true,
    );

    swipeToTurn(on, doc);
});

/**
 * Swipe sideways to turn the page (pages layout only: the scrolling layout
 * leaves touches to the browser). The page follows the finger, showing the
 * next one beside it (the container holds the chapter and what follows it,
 * and clips them to one screen). Let go and it finishes the turn, or goes back,
 * at about the speed the finger was moving: a slow peek turns slowly, a
 * flick at once. Taps (the click handler) still turn without any animation.
 */
function swipeToTurn(on: EventTarget, doc: Document): void {
    type Sample = { x: number; t: number };
    let start: { x: number; y: number } | null = null;
    let dragging = false;
    let samples: Sample[] = [];
    let anim: Animation | null = null;
    const strip = (): HTMLElement[] => Array.from(container.querySelectorAll<HTMLElement>(".epub-container > .epub-view"));

    const screenWidth = (): number => container.querySelector<HTMLElement>(".epub-container")?.clientWidth || window.innerWidth;
    const shift = (x: number): void => {
        for (const v of strip()) v.style.transform = x ? `translateX(${x}px)` : "";
    };
    // px/ms over the last ~100ms of the drag (+ is rightwards).
    const velocity = (): number => {
        const last = samples[samples.length - 1];
        const first = samples.find((s) => last.t - s.t <= 100) ?? last;
        return last.t > first.t ? (last.x - first.x) / (last.t - first.t) : 0;
    };
    const slide = (from: number, to: number, speed: number, done: () => void): void => {
        // An ease-out curve that leaves at twice its average speed: twice the
        // distance over the finger's speed keeps the page going as fast as it was.
        const ms = speed > 0.05 ? Math.min(450, Math.max(90, (2 * Math.abs(to - from)) / speed)) : 300;
        const [first, ...rest] = strip().map((v) =>
            v.animate([{ transform: `translateX(${from}px)` }, { transform: `translateX(${to}px)` }], {
                duration: ms,
                easing: "cubic-bezier(0.25, 0.5, 0.5, 1)",
            }),
        );
        shift(to);
        if (!first) return done();
        anim = first;
        anim.onfinish = anim.oncancel = () => {
            for (const a of rest) a.finish();
            anim = null;
            done();
        };
    };
    // Turn while the view still sits a screen over, and put it back in the
    // same queued task as epub.js scrolls, so no frame shows either page
    // twice. It has to be back before epub.js looks: a view shifted left
    // shrinks the container's scrollWidth by a screen, and epub.js reads that
    // to choose between the next page and the next chapter, so the
    // chapter's last page was skipped. Slides back if nothing moved (the
    // first or last page of the book).
    const turnFrom = (offset: number, side: 1 | -1): void => {
        const dir = rtl ? -side : side;
        const sc = container.querySelector<HTMLElement>(".epub-container");
        rendition.q
            .enqueue(() => {
                shift(0);
                remeasure();
                const before = sc?.scrollLeft;
                const shown = strip()[0];
                lastTurn = dir > 0 ? 1 : -1;
                const m = rendition.manager;
                const done = m && (dir > 0 ? m.next() : m.prev());
                // A page turn scrolls at once; a new chapter removes this view at once.
                if (shown?.isConnected && sc?.scrollLeft === before) {
                    shift(offset);
                    slide(offset, 0, 0, () => undefined);
                }
                return done;
            })
            .then(() => rendition.reportLocation())
            .catch((e: unknown) => console.error(e));
    };

    on.addEventListener(
        "touchstart",
        (ev) => {
            const e = ev as TouchEvent;
            anim?.finish(); // a new swipe doesn't wait for the last one
            const p = e.touches.length === 1 ? e.touches[0] : undefined;
            start = p && settings().flow !== "scrolled" ? { x: p.screenX, y: p.screenY } : null;
            dragging = false;
            samples = p ? [{ x: p.screenX, t: e.timeStamp }] : [];
        },
        { passive: true },
    );
    on.addEventListener(
        "touchmove",
        (ev) => {
            const e = ev as TouchEvent;
            const p = e.touches.length === 1 ? e.touches[0] : undefined;
            if (!start || !p) return;
            const dx = p.screenX - start.x;
            const dy = p.screenY - start.y;
            if (!dragging) {
                if (Math.abs(dx) < 10 && Math.abs(dy) < 10) return;
                // Mostly sideways, and not extending a selection: a page drag.
                if (Math.abs(dx) <= 1.2 * Math.abs(dy) || doc.getSelection()?.toString()) {
                    start = null;
                    return;
                }
                dragging = true;
                chrome.hideBars();
            }
            e.preventDefault();
            samples.push({ x: p.screenX, t: e.timeStamp });
            if (samples.length > 20) samples.shift();
            if (!reducedMotion.matches) shift(dx);
        },
        { passive: false },
    );
    const end = (e: TouchEvent): void => {
        const p = e.changedTouches[0];
        if (!start || !dragging || !p) {
            start = null;
            return;
        }
        samples.push({ x: p.screenX, t: e.timeStamp });
        const dx = p.screenX - start.x;
        start = null;
        dragging = false;
        const v = velocity();
        const w = screenWidth();
        // Far enough, or flicked that way (and not pulled back at the end).
        const go = e.type === "touchend" && ((Math.abs(dx) > w * 0.3 && v * dx >= -0.1 * Math.abs(dx)) || (Math.abs(dx) > 20 && v * Math.sign(dx) > 0.3));
        const side = dx < 0 ? 1 : -1;
        if (reducedMotion.matches) {
            if (go) turnSide(side);
            return;
        }
        if (go) slide(dx, -side * w, Math.abs(v), () => turnFrom(-side * w, side));
        else slide(dx, 0, Math.abs(v), () => undefined);
    };
    on.addEventListener("touchend", (e) => end(e as TouchEvent), { passive: true });
    on.addEventListener("touchcancel", (e) => end(e as TouchEvent), { passive: true });
}

/** The book's file and #id a link in the file at `path` leads to; null: out of the book. */
function resolveLink(href: string, path: string): { path: string; id: string; hash: string } | null {
    try {
        const url = new URL(href, `epub:/${path}`);
        if (url.protocol !== "epub:") return null;
        const id = url.hash.slice(1);
        return { path: pathOf(url.pathname), id: /%(?![0-9a-f]{2})/i.test(id) ? id : decodeURIComponent(id), hash: url.hash };
    } catch {
        return null; // not a URL
    }
}
/** The chapter that is this file of the book. */
function sectionAt(path: string): EpubJS.Section | null {
    for (let i = 0; i < (book.spine.length ?? 0); i++) {
        const item = book.spine.get(i);
        if (item && pathOf(item.url) === path) return item;
    }
    return null;
}

/** A link was tapped: a note reference shows its note (footnote-popup.ts), anything else is followed. */
function openLink(a: Element, href: string, section: EpubJS.Section, keyboard: boolean): void {
    const from = pathOf(section.url);
    const to = resolveLink(href, from);
    const item = to && sectionAt(to.path);
    const doc = a.ownerDocument;
    if (!item) {
        followLink(href, section, keyboard);
        return;
    }
    footnotes.open({
        a,
        at: toScreen(doc, a.getClientRects()[0] ?? a.getBoundingClientRect()),
        from,
        path: to.path,
        id: to.id,
        // Another file is parsed again, into a document that is never shown.
        load: () => (to.path === from ? doc : book.load(item.url).then((d) => d as Document)),
        keyboard,
        go: (byKey, toNote) => jumpByLink(item.href + to.hash, byKey, toNote ? { index: item.index, id: to.id } : undefined),
        follow: (inNote) => followLink(inNote, item, false),
    });
}
const footnotes = setupFootnotes(resolveLink);
rendition.on("relocated", footnotes.hide);

function followLink(href: string, section: EpubJS.Section, byKey: boolean): void {
    const to = resolveLink(href, pathOf(section.url));
    if (to) {
        // Same-book target: its spine item (by path), and the #anchor.
        const item = sectionAt(to.path);
        if (item) jumpByLink(item.href + to.hash, byKey);
        return;
    }
    if (!URL.canParse(href)) return;
    const url = new URL(href);
    if (/^(https?|mailto):$/.test(url.protocol)) window.open(url.href, "_blank", "noopener,noreferrer");
}

// Taps in the margins around the chapter count too, out to the window's
// edges (the container is inset from them; outside it is the bare body).
document.addEventListener("click", (e) => {
    const t = e.target;
    if (t !== document.body && t !== document.documentElement && t !== container && !(t as Element).classList?.contains("epub-container")) return;
    if (e.clientX < window.innerWidth * 0.3) turnSide(-1);
    else if (e.clientX > window.innerWidth * 0.7) turnSide(1);
    else chrome.toggleBars();
});

// ---- open -------------------------------------------------------------------

// Handlers are attached first so the opening position is seen as such. A
// reload returns to where this tab was (history.state), which may be newer
// than what was saved.
let startCfi = state().cfi || saved?.position || null;
try {
    await rendition.display(startCfi || undefined);
} catch (e) {
    if (e instanceof FetchError) {
        // Not the place's fault: opening at the start would lose it.
        showFailed(e);
        throw e;
    }
    startCfi = null; // stale/invalid CFI (e.g. the book file changed)
    openingCfi = null;
    await rendition.display().catch((err: unknown) => {
        showFailed(err);
        throw err;
    });
}

// Larger books read in parts: the rest comes once the first page is up.
fetchRest();
void wholeDone.finally(releaseDownloads);

// Page numbers need every chapter: from the copy kept here, or generated
// once the whole book has arrived (then kept with it).
void book.ready
    .then(async () => {
        if (cached?.locations) {
            book.locations.load(cached.locations);
            return;
        }
        await wholeDone;
        // epub.js rests 100 ms after each chapter, seconds in all for a long
        // book; the queue already yields a frame between chapters.
        book.locations.pause = 0;
        await book.locations.generate(CHARS_PER_PAGE);
        pageLocations = book.locations.save();
        if (keeps) void updateBook(uuid, "epub", { locations: pageLocations }).catch(() => {});
    })
    .then(() => {
        locationsReady = true;
        if (currentCfi) currentPercent = book.locations.percentageFromCfi(currentCfi) || 0;
        chrome.setScrubbable(true);
        showPosition();
        openAtSavedPercent();
    });

/**
 * A place kept only as a percentage (reading moved over from another copy
 * of the book, whose positions don't point into this file: Go,
 * user_books.go): once the pages are counted, go there, unless the reader
 * opened somewhere else or has moved since.
 */
function openAtSavedPercent(): void {
    const pct = saved?.percent ?? 0;
    if (startCfi || saved?.position || !(pct > 0 && pct < 1) || openingCfi === "") return;
    const cfi = book.locations.cfiFromPercentage(pct);
    if (!cfi) return;
    openingCfi = null; // where it lands is the opening place: not saved until the reader moves
    void rendition.display(cfi);
}

// ---- contents --------------------------------------------------------------

/** Every contents entry, in order, with its link. */
const tocEntries: { href: string; label: string; link: HTMLAnchorElement }[] = [];

function renderToc(items: EpubJS.NavItem[], el: HTMLElement): void {
    for (const item of items) {
        const li = document.createElement("li");
        const a = document.createElement("a");
        const label = item.label.trim();
        a.textContent = label;
        a.href = "#";
        a.addEventListener("click", (e) => {
            e.preventDefault();
            pushJump();
            void rendition.display(item.href);
            chrome.sidebar.close();
        });
        tocEntries.push({ href: item.href, label, link: a });
        li.appendChild(a);
        if (item.subitems?.length) {
            const sub = document.createElement("ul");
            renderToc(item.subitems, sub);
            li.appendChild(sub);
        }
        el.appendChild(li);
    }
}

/** The contents entry for a place in the book (the first one in its file). */
function tocEntryFor(cfi: string | null): (typeof tocEntries)[number] | undefined {
    try {
        const href = (cfi ? book.spine.get(cfi) : null)?.href || "";
        if (!href) return undefined;
        return tocEntries.find((t) => {
            const file = t.href.split("#")[0];
            return !!file && href.endsWith(file);
        });
    } catch {
        return undefined;
    }
}
const currentTocEntry = (): (typeof tocEntries)[number] | undefined => tocEntryFor(currentCfi);

/** Highlight the current chapter in the contents. */
function markCurrentChapter(): void {
    const current = currentTocEntry()?.link;
    for (const { link } of tocEntries) {
        if (link === current) link.setAttribute("aria-current", "true");
        else link.removeAttribute("aria-current");
    }
}

void book.ready.then(() => {
    renderToc(book.navigation.toc, byId("toc-list"));
    tocRendered = true; // chapter names are known from here: a change of chapter is announced
    if (!tocEntries.length) byId("toc-list").replaceChildren(el("li", { className: "toc-empty" }, "This book has no contents."));
    markCurrentChapter();
    showPosition();
});

// ---- bookmarks -------------------------------------------------------------

const bookmarkHandlers: BookmarkHandlers = {
    onGo: (b) => {
        pushJump();
        void rendition.display(b.position);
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
    if (!currentCfi || preview) return;
    const page = pageText(currentCfi);
    sync.addBookmark(currentCfi, `${currentTocEntry()?.label || "Bookmark"}${page ? ` — ${page.split(" of ")[0]}` : ""}`);
    showBookmarks(sync.bookmarks());
    chrome.toast("Bookmark added");
});

// ---- highlights and notes ---------------------------------------------------
// An annotation's anchor is a CFI range, which epub.js turns back into a
// DOM range whatever the font size or layout. epub.js draws the highlights
// (an SVG layer over the chapter) and puts them back when a chapter is
// rendered again.

/** A rectangle inside a chapter's iframe, in this window's coordinates. */
function toScreen(doc: Document, r: DOMRect): DOMRect {
    const frame = doc.defaultView?.frameElement?.getBoundingClientRect();
    return new DOMRect(r.left + (frame?.left ?? 0), r.top + (frame?.top ?? 0), r.width, r.height);
}

function pageNumber(cfi: string): number {
    try {
        return locationsReady ? book.locations.locationFromCfi(cfi) + 1 : 0;
    } catch {
        return 0;
    }
}

/** Highlights on the page now: id -> what was drawn. */
const drawn = new Map<string, { anchor: string; color: string }>();
function drawHighlights(): void {
    const want = new Map(store.list().map((a) => [a.id, a]));
    for (const [id, d] of drawn) {
        if (want.get(id)?.color === d.color) continue;
        rendition.annotations.remove(d.anchor, "highlight");
        drawn.delete(id);
    }
    for (const a of want.values()) {
        if (drawn.has(a.id)) continue;
        try {
            rendition.annotations.highlight(a.anchor, {}, undefined, "cf-hl", { fill: colorValue(a.color), "fill-opacity": "0.38" });
            drawn.set(a.id, { anchor: a.anchor, color: a.color });
        } catch {
            /* an anchor this copy of the book doesn't have */
        }
    }
}

/** The highlight under a point of a chapter's document, if any. */
function highlightAt(doc: Document, x: number, y: number): { annotation: Annotation; rect: DOMRect } | null {
    for (const a of store.list()) {
        let range: Range | undefined;
        try {
            range = rendition.getRange(a.anchor);
        } catch {
            continue;
        }
        if (!range || range.startContainer.ownerDocument !== doc) continue;
        for (const r of range.getClientRects()) {
            if (x >= r.left && x <= r.right && y >= r.top && y <= r.bottom) return { annotation: a, rect: range.getBoundingClientRect() };
        }
    }
    return null;
}

const store = createAnnotationStore(uuid, format, sync.user, () => {
    drawHighlights();
    notesUI.renderList();
});
const notesUI = setupAnnotationUI({
    store,
    onGo(a) {
        pushJump();
        void rendition.display(a.anchor);
        if (window.innerWidth < 700) chrome.sidebar.close();
    },
    compare: (a, b) => a.page - b.page || a.created_at - b.created_at,
    toast: chrome.toast,
    onSpeak: (a) => readAloud.startFromCfi(a.anchor),
    // KOReader's places in a Kindle file don't map onto the converted EPUB (convert_read.go).
    koreader: sync.signedIn && format === "epub" ? { uuid, format: "epub", sync: () => store.load() } : undefined,
});
// A preview shows no highlights and makes none (selecting text still copies).
if (!preview) void store.load();

/**
 * A selection in the chapter gets the highlight toolbar. The chapter's
 * iframe is sandboxed without scripts, and Safari (WebKit, on every device)
 * then runs none of the listeners we put on it: no selectionchange, so
 * epub.js's "selected" never comes. This page can still read the frame's
 * selection, so it looks a few times a second instead, in every browser.
 * Offered once the selection has held still for a look (as epub.js waited
 * for it to settle), and taken away again when it's gone.
 */
let lastSel = ""; // the selection seen at the last look
let offeredSel = ""; // the selection the toolbar is showing for
function checkSelection(): void {
    if (preview || document.hidden) return;
    let found: { contents: EpubJS.Contents; range: Range; text: string } | null = null;
    for (const contents of rendition.getContents()) {
        const sel = contents.window?.getSelection();
        const text = sel?.toString().trim() ?? "";
        if (sel?.rangeCount && text && !sel.isCollapsed) {
            found = { contents, range: sel.getRangeAt(0), text };
            break;
        }
    }
    const key = found ? `${found.text}\u0000${found.range.startOffset}:${found.range.endOffset}` : "";
    const settled = key === lastSel;
    lastSel = key;
    if (!found) {
        if (offeredSel) notesUI.hideNew();
        offeredSel = "";
        return;
    }
    if (!settled || key === offeredSel) return;
    offeredSel = key;
    const { contents, range, text } = found;
    const cfiRange = contents.cfiFromRange(range);
    notesUI.offerNew(
        toScreen(contents.document, range.getBoundingClientRect()),
        text,
        (color) => {
            const made = store.add({ anchor: cfiRange, text, color, chapter: tocEntryFor(cfiRange)?.label ?? "", page: pageNumber(cfiRange) });
            contents.window.getSelection()?.removeAllRanges();
            return made;
        },
        () => {
            contents.window.getSelection()?.removeAllRanges();
            readAloud.startFromRange(range);
        },
    );
}
if (!preview) setInterval(checkSelection, 200);
rendition.on("relocated", () => notesUI.hide());

// ---- search ----------------------------------------------------------------
// Chapters are searched one at a time, in reading order, so results appear
// as they are found and a new search stops the old one.

const searchInput = maybeId("search-input", HTMLInputElement);
const searchStatus = byId("search-status");
const searchResults = byId("search-results");
const MAX_HITS = 300;
let searchRun = 0;
let shownHit: string | null = null;

function openSearch(): void {
    chrome.sidebar.show("search");
    searchInput?.focus();
    searchInput?.select();
}
maybeId("search-btn")?.addEventListener("click", openSearch);

function clearHit(): void {
    if (shownHit) rendition.annotations.remove(shownHit, "highlight");
    shownHit = null;
}

async function search(query: string): Promise<void> {
    const run = ++searchRun;
    clearHit();
    searchResults.replaceChildren();
    if (query.length < 2) {
        searchStatus.textContent = query ? "Type at least 2 characters." : "";
        return;
    }
    searchStatus.textContent = "Searching…";
    await book.ready;
    await wholeDone; // every chapter: from memory once the whole book is here
    let hits = 0;
    const count = book.spine.length ?? 0;
    for (let i = 0; i < count && hits < MAX_HITS; i++) {
        const item = book.spine.get(i);
        if (!item) continue;
        let found: { cfi: string; excerpt: string }[] = [];
        try {
            await item.load(book.load.bind(book));
            found = item.find(query);
        } catch {
            /* a chapter that can't be read has no matches */
        } finally {
            item.unload();
        }
        if (run !== searchRun) return; // a newer search took over
        for (const hit of found.slice(0, MAX_HITS - hits)) searchResults.append(hitItem(hit, query));
        hits += found.length;
        searchStatus.textContent = `Searching… ${Math.round(((i + 1) / count) * 100)}%`;
    }
    searchStatus.textContent = hits === 0 ? "No matches." : hits >= MAX_HITS ? `First ${MAX_HITS} matches.` : `${hits} match${hits === 1 ? "" : "es"}.`;
}

function hitItem(hit: { cfi: string; excerpt: string }, query: string): HTMLLIElement {
    const li = document.createElement("li");
    const a = document.createElement("a");
    a.href = "#";
    const where = document.createElement("span");
    where.className = "hit-where";
    where.textContent = [tocEntryFor(hit.cfi)?.label, pageText(hit.cfi).split(" of ")[0]].filter(Boolean).join(" · ");
    a.append(where);
    // The excerpt, with the match marked.
    const text = hit.excerpt.replace(/\s+/g, " ").trim();
    const at = text.toLowerCase().indexOf(query.toLowerCase());
    if (at < 0) a.append(text);
    else {
        const mark = document.createElement("mark");
        mark.textContent = text.slice(at, at + query.length);
        a.append(text.slice(0, at), mark, text.slice(at + query.length));
    }
    a.addEventListener("click", (e) => {
        e.preventDefault();
        pushJump();
        clearHit();
        void rendition.display(hit.cfi).then(() => {
            rendition.annotations.highlight(hit.cfi, {}, undefined, "cf-search-hit", { fill: "#f5c400", "fill-opacity": "0.35" });
            shownHit = hit.cfi;
        });
        // On a phone the sidebar covers the page.
        if (window.innerWidth < 700) chrome.sidebar.close();
    });
    li.append(a);
    return li;
}

maybeId("search-form")?.addEventListener("submit", (e) => {
    e.preventDefault();
    void search(searchInput?.value.trim() ?? "");
});
searchInput?.addEventListener("input", () => {
    if (!searchInput.value) void search("");
});
