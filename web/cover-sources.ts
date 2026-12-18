// Where a book's cover can come from: its current cover, the first pages of
// its PDF or EPUB (or a Kindle file, read as the EPUB the server converts it
// to, as the reader does), an image found online or uploaded. Each is a CoverChoice
// that knows its size and saves itself as the cover. Used by the upload
// page's strip (cover-picker.ts) and the editor's dialog (cover-dialog.ts).

import type { BookTarget } from "./book-target.js";
import { openEpub } from "./epub-open.js";
import { canInflate, mediaType, openBuffer, openRemote, type EpubSource } from "./epub-source.js";
import { isConvertedFormat } from "./formats.js";
import { EPUBJS_URL, openPdfRanges } from "./vendor.js";
import { setVendorScriptSrc } from "./trusted.js";

/** Response of /upload-cover, /revert-cover and /cover-status. */
export interface CoverStatus {
    hasCover?: boolean;
    hasBackup?: boolean;
    /** A library book's last_modified before and after the cover was saved (Go: coverChanged). */
    previous?: string;
    modified?: string;
}

/** A picture that can become the book's cover. */
export interface CoverChoice {
    /** Where it's from: "Current cover", "PDF page 1", "EPUB cover"… */
    label: string;
    /** A same-origin URL showing it (often an object URL). */
    src: string;
    /** In pixels: an image's own size, a page's as it would be saved. */
    width: number;
    height: number;
    /** The image file's size, or a page's as the JPEG that would be saved. */
    bytes: number;
    /** Makes it the book's cover; absent for the current cover. */
    save?: () => Promise<CoverStatus>;
}

/**
 * Pages are drawn this wide. Pictures are sent as they are: the server keeps
 * a JPEG as it is, and encodes anything else, or one too wide or too big,
 * once (coverJPEG in cover_upload.go).
 */
const PAGE_MAX_WIDTH = 1200;
/** Pages of a book offered as covers. */
const PAGES = 5;
/** A text-only EPUB page is drawn at this size. */
const TEXT_PAGE = { width: 800, height: 1130 };

/** One block of readable text from an EPUB section. */
interface TextBlock {
    text: string;
    heading: boolean;
}

/** A canvas's 2D context; these canvases are always 2D-capable. */
function ctx2d(canvas: HTMLCanvasElement): CanvasRenderingContext2D {
    const ctx = canvas.getContext("2d");
    if (!ctx) throw new Error("2D canvas not supported");
    return ctx;
}

/** "1.2 MB", "245 KB". */
export function formatBytes(n: number): string {
    return n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(n / 1024))} KB`;
}

// ---- Saving ------------------------------------------------------------------

async function postCover(book: BookTarget, body: string | FormData): Promise<CoverStatus> {
    const resp = await fetch(book.saveCover, { method: "POST", body });
    if (!resp.ok) throw new Error(await resp.text());
    return followModified(book, await resp.json() as CoverStatus);
}

/** Brings back the cover before the last change. */
export async function revertCover(book: BookTarget): Promise<CoverStatus> {
    const resp = await fetch(book.revertCover, { method: "POST" });
    if (!resp.ok) throw new Error(await resp.text());
    return followModified(book, await resp.json() as CoverStatus);
}

/**
 * The editor's own cover change moves the book's last_modified: the editor
 * takes the new one to save against, but only if the old one was its own,
 * so a change made elsewhere before it still stops the save (Go:
 * foreign_writes.go).
 */
function followModified(book: BookTarget, status: CoverStatus): CoverStatus {
    if (book.modified && status.modified && status.previous === book.modified) book.modified = status.modified;
    return status;
}

/** Whether the book has a cover, and one to revert to. */
export async function fetchCoverStatus(book: BookTarget): Promise<CoverStatus> {
    try {
        const resp = await fetch(book.coverStatus);
        if (resp.ok) return resp.json();
    } catch {
        /* ignore */
    }
    return { hasCover: false, hasBackup: false };
}

function jpegBlob(canvas: HTMLCanvasElement): Promise<Blob> {
    return new Promise((resolve, reject) =>
        canvas.toBlob((b) => (b ? resolve(b) : reject(new Error("couldn't encode the page"))), "image/jpeg", 0.92));
}

async function decode(src: string): Promise<HTMLImageElement> {
    const img = new Image();
    img.src = src;
    await img.decode();
    return img;
}

// ---- Choices -------------------------------------------------------------------

/** A rendered page: shown and saved as the same JPEG. */
async function canvasChoice(book: BookTarget, label: string, canvas: HTMLCanvasElement): Promise<CoverChoice> {
    const blob = await jpegBlob(canvas);
    return {
        label,
        src: URL.createObjectURL(blob),
        width: canvas.width,
        height: canvas.height,
        bytes: blob.size,
        save: () => postCover(book, canvas.toDataURL("image/jpeg", 0.92)),
    };
}

/** An image at a same-origin (or blob:) URL; null if it can't be loaded. */
export async function imageChoice(book: BookTarget, url: string, label: string): Promise<CoverChoice | null> {
    try {
        const resp = await fetch(url, { credentials: "same-origin" });
        if (!resp.ok) return null;
        const blob = await resp.blob();
        const src = URL.createObjectURL(blob);
        const img = await decode(src);
        return {
            label,
            src,
            width: img.naturalWidth,
            height: img.naturalHeight,
            bytes: blob.size,
            // The file itself, not a redrawn copy: no second compression.
            save: () => {
                const fd = new FormData();
                fd.append("cover", blob, "cover");
                return postCover(book, fd);
            },
        };
    } catch {
        return null;
    }
}

/** The book's cover as it is now; null if it has none. */
export async function currentCover(book: BookTarget): Promise<CoverChoice | null> {
    const c = await imageChoice(book, `${book.cover}?t=${Date.now()}`, "Current cover");
    if (c) delete c.save;
    return c;
}

/** An image file picked by the admin; saved as uploaded. */
export async function fileChoice(book: BookTarget, file: File): Promise<CoverChoice> {
    const src = URL.createObjectURL(file);
    const img = await decode(src);
    const fd = new FormData();
    fd.append("cover", file);
    return {
        label: file.name,
        src,
        width: img.naturalWidth,
        height: img.naturalHeight,
        bytes: file.size,
        save: () => postCover(book, fd),
    };
}

/**
 * The first pages of the book's PDF, rendered as they would be saved. Read
 * with range requests only (openPdfRanges): the cross-reference table and
 * those pages' objects are fetched, not the whole file (pdf.js reads all of
 * it when the file's structure is broken).
 */
export async function* pdfPages(book: BookTarget): AsyncGenerator<CoverChoice> {
    const pdf = await openPdfRanges(book.file("pdf"), { disableAutoFetch: true, disableStream: true });
    try {
        for (let n = 1; n <= Math.min(pdf.numPages, PAGES); n++) {
            const page = await pdf.getPage(n);
            const scale = Math.min(PAGE_MAX_WIDTH / page.getViewport({ scale: 1 }).width, 3);
            const viewport = page.getViewport({ scale });
            const canvas = document.createElement("canvas");
            canvas.width = Math.round(viewport.width);
            canvas.height = Math.round(viewport.height);
            await page.render({ canvasContext: ctx2d(canvas), viewport }).promise;
            yield await canvasChoice(book, `PDF page ${n}`, canvas);
        }
    } finally {
        void pdf.destroy();
    }
}

/** Loads a classic <script> (the EPUB libraries). */
function loadScript(src: string): Promise<void> {
    return new Promise((resolve, reject) => {
        const s = document.createElement("script");
        setVendorScriptSrc(s, src);
        s.onload = () => resolve();
        s.onerror = () => reject(new Error(`failed to load ${src}`));
        document.head.appendChild(s);
    });
}

/**
 * The EPUB's declared cover, then its first sections: each section's first
 * image, or its text drawn as a page. The same picture is offered once.
 * format "azw3", "azw" or "mobi" reads that file converted to EPUB by the
 * server (convert_read.go); its choices are labelled "AZW3 cover"…
 */
export async function* epubPages(target: BookTarget, format = "epub"): AsyncGenerator<CoverChoice> {
    if (!canInflate) return; // no DecompressionStream to unzip it with
    if (typeof window.ePub === "undefined") await loadScript(EPUBJS_URL);
    // Read as the reader does (epub-open.ts): epub.js gets each file through
    // a requestMethod that parses it with parseInert, never a plain string
    // to DOMParser (refused under Trusted Types outside the reader). The zip
    // is read file by file with range requests, so only the files looked at
    // are fetched; the whole file where that can't be done.
    const url = isConvertedFormat(format) ? target.asEpub(format) : target.file("epub");
    const name = isConvertedFormat(format) ? format.toUpperCase() : "EPUB";
    let source: EpubSource;
    try {
        source = await openRemote(url);
    } catch {
        const res = await fetch(url, { credentials: "same-origin" });
        if (!res.ok) throw new Error((await res.text().catch(() => "")).trim() || `HTTP ${res.status}`);
        source = openBuffer(new Uint8Array(await res.arrayBuffer()), "");
    }
    const { book, pathOf } = openEpub(source, "cover-sources");
    await book.ready;
    /** A file in the book as a blob: URL (the choice's src, so kept); null if it isn't in the book. */
    const fileUrl = async (path: string): Promise<string | null> =>
        path && source.has(path) ? URL.createObjectURL(new Blob([(await source.read(path)) as BlobPart], { type: mediaType(path) })) : null;

    const seen = new Set<string>();
    const fresh = (c: CoverChoice | null): c is CoverChoice => {
        if (!c) return false;
        const key = `${c.width}x${c.height}:${c.bytes}`;
        if (seen.has(key)) return false;
        seen.add(key);
        return true;
    };

    try {
        const coverHref = await book.coverUrl();
        const coverUrl = coverHref ? await fileUrl(pathOf(coverHref)) : null;
        const cover = coverUrl ? await imageChoice(target, coverUrl, `${name} cover`) : null;
        if (fresh(cover)) yield cover;
    } catch {
        /* no declared cover */
    }

    for (let i = 0; i < Math.min(book.spine.length || 0, PAGES); i++) {
        const section = book.spine.get(i);
        if (!section) continue;
        try {
            const doc = await section.load(book.load.bind(book));
            if (!doc) continue;
            const label = `${name} section ${i + 1}`;
            const imgEl = doc.querySelector("img, image");
            const rawSrc = imgEl?.getAttribute("src") || imgEl?.getAttribute("href") || imgEl?.getAttribute("xlink:href");
            if (rawSrc) {
                // Resolve against the section's path inside the book; external
                // and data: URLs are left alone.
                const resolved = new URL(rawSrc, `epub:/${pathOf(section.url ?? "")}`);
                const url = resolved.protocol === "epub:" ? await fileUrl(safeDecode(resolved.pathname.slice(1))) : rawSrc;
                if (!url) continue;
                const c = await imageChoice(target, url, label);
                if (fresh(c)) yield c;
                continue;
            }
            const canvas = document.createElement("canvas");
            canvas.width = TEXT_PAGE.width;
            canvas.height = TEXT_PAGE.height;
            drawTextPage(ctx2d(canvas), canvas.width, canvas.height, sectionBlocks(doc), label);
            const c = await canvasChoice(target, label, canvas);
            if (fresh(c)) yield c;
        } catch (err: unknown) {
            console.warn("Could not load EPUB section", i, err);
        }
    }
}

function safeDecode(s: string): string {
    try {
        return decodeURIComponent(s);
    } catch {
        return s;
    }
}

// ---- Text pages ------------------------------------------------------------------

/**
 * Readable text blocks from an EPUB section. epub.js's section.load() gives
 * the section's root <html> element (not a Document), and EPUB XHTML is XML,
 * so there's no .body / .innerText: find <body> and read block elements.
 */
function sectionBlocks(root: Element | null): TextBlock[] {
    const body = root?.querySelector?.("body") || root;
    if (!body) return [];
    const blocks = [...body.querySelectorAll("h1,h2,h3,h4,h5,h6,p,li,blockquote,pre,dt,dd,figcaption,td")]
        .map((el) => ({
            text: (el.textContent || "").replace(/\s+/g, " ").trim(),
            heading: /^h[1-6]$/i.test(el.localName || el.tagName),
        }))
        .filter((b) => b.text);
    if (blocks.length) return blocks;
    const text = (body.textContent || "").replace(/\s+/g, " ").trim();
    return text ? [{ text, heading: false }] : [];
}

/**
 * Draw blocks onto a page-shaped canvas, word-wrapped to its width. The
 * first heading is bold and larger. Sizes are relative to the canvas width.
 */
function drawTextPage(ctx: CanvasRenderingContext2D, width: number, height: number, blocks: TextBlock[], fallbackTitle: string): void {
    const margin = Math.round(width * 0.08);
    const maxWidth = width - margin * 2;
    const bodySize = Math.max(6, Math.round(width * 0.045));
    const headSize = Math.round(bodySize * 1.6);
    ctx.fillStyle = "#fcfaf7";
    ctx.fillRect(0, 0, width, height);
    ctx.fillStyle = "#1a1a1a";
    ctx.textBaseline = "top";

    const items = blocks.length ? blocks : [{ text: fallbackTitle, heading: true }];
    let y = margin;
    let firstHeadingDone = false;
    for (const block of items) {
        const isHead = block.heading && !firstHeadingDone;
        if (block.heading) firstHeadingDone = true;
        const size = isHead ? headSize : bodySize;
        ctx.font = `${isHead ? "bold " : ""}${size}px Georgia, serif`;
        const lineHeight = Math.round(size * 1.35);
        let line = "";
        for (const word of block.text.split(" ")) {
            const test = line ? `${line} ${word}` : word;
            if (ctx.measureText(test).width > maxWidth && line) {
                if (y + lineHeight > height - margin) return;
                ctx.fillText(line, margin, y);
                y += lineHeight;
                line = word;
            } else {
                line = test;
            }
        }
        if (line) {
            if (y + lineHeight > height - margin) return;
            ctx.fillText(line, margin, y);
            y += lineHeight;
        }
        y += Math.round(lineHeight * (isHead ? 0.6 : 0.4)); // paragraph gap
    }
}
