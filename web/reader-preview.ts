// Which book a reader shows, and whether it is a preview.
//
// A preview is the reader opened from the metadata editor (its Show Book
// button, in a panel beside the form: editor-preview.ts) to look something
// up: the copyright page, an ISBN, the series. It reads the book like any
// other visit but saves nothing about it: no position (which
// would also mark the book as being read, progress.go), no bookmarks or
// highlights, no copy kept in this browser. Books in the import queue
// (?import=<id>) are always previews: they aren't in the library yet.

import { isComicFormat, isConvertedFormat, type BookFormat } from "./formats.js";
import type { ReadingSync } from "./reading-sync.js";
import { previewCloseMessage } from "./editor-preview.js";

export interface ReaderBook {
    /** The library book's uuid, or a waiting book's id in the import queue. */
    id: string;
    preview: boolean;
    /**
     * The format read: "epub", a Kindle format the server converts to EPUB
     * (?format=azw3, formats.ts), or a comic's (?format=cbz). Not used by
     * the PDF reader.
     */
    format: BookFormat;
    /** The book's file in a format (a Kindle format: converted to EPUB). */
    file(format: string): string;
    /** Its metadata editor, where a preview's Back goes when it has nowhere else. */
    editor: string;
}

/**
 * A book uuid or import id from the address, or null when it isn't one. The
 * id goes into API paths unescaped (/api/me/progress/${uuid}, …), so only the
 * characters the server accepts (isSafeUUIDComponent, covers.go) get through:
 * nothing like "../" can point a request at another endpoint.
 */
function bookId(value: string | null): string | null {
    return value && /^[a-fA-F0-9-]+$/.test(value) && !value.includes("..") ? value : null;
}

/**
 * The format this page's reader opens: each takes its own, the comic reader
 * comics, the EPUB reader EPUB and Kindle formats (anything else reads the EPUB).
 */
function readerFormat(format: string | null): BookFormat {
    if (location.pathname === "/read-comic") return isComicFormat(format) ? format : "cbz";
    return isConvertedFormat(format) ? format : "epub";
}

/** The book named by the page's address, or null when there is none. */
export function readerBook(): ReaderBook | null {
    const params = new URLSearchParams(window.location.search);
    const format = params.get("format");
    const importId = bookId(params.get("import"));
    if (importId) {
        const base = `/import/${encodeURIComponent(importId)}`;
        return {
            id: importId,
            preview: true,
            format: readerFormat(format),
            file(f) {
                if (isConvertedFormat(f)) return `${base}/as-epub/${f}`;
                if (isComicFormat(f)) return `${base}/comic/${f}`; // as a zip (comic.go)
                return `${base}/file/${encodeURIComponent(f)}`;
            },
            editor: base,
        };
    }
    const uuid = bookId(params.get("uuid"));
    if (!uuid) return null;
    const id = encodeURIComponent(uuid);
    return {
        id: uuid,
        preview: !!params.get("preview"),
        format: readerFormat(format),
        file(f) {
            if (isConvertedFormat(f)) return `/book/as-epub/${id}/${f}`;
            if (isComicFormat(f)) return `/book/comic/${id}/${f}`; // as a zip (comic.go)
            return `/download/${id}/${encodeURIComponent(f)}`;
        },
        editor: `/book/edit/${id}`,
    };
}

/** A ReadingSync that keeps nothing: no saved place, no bookmarks. */
export function previewSync(onStatus: (text: string) => void): ReadingSync {
    onStatus("Preview — nothing is saved");
    return {
        signedIn: false,
        user: null,
        loadProgress: () => Promise.resolve(null),
        saveProgress: () => {},
        loadBookmarks: () => Promise.resolve([]),
        addBookmark: (position, label) => ({ id: "", format: "epub", position: String(position), label, created_at: Date.now() }),
        removeBookmark: () => {},
        bookmarks: () => [],
    };
}

/** Whether a page of the library led here (a link, not an address typed or bookmarked). */
function fromLibraryPage(): boolean {
    if (!document.referrer) return false;
    try {
        return new URL(document.referrer).origin === location.origin;
    } catch {
        return false;
    }
}

/**
 * Whether the browser's Back, past `depth` in-book jumps, returns to a page
 * of the library. A reader opened in a new tab, from a bookmark or from
 * another site has nothing of ours behind it: Back would do nothing, or
 * leave the library.
 */
const canGoBack = (depth: number): boolean => history.length > depth + 1 && fromLibraryPage();

/**
 * The top bar's Back: leaves the reader, skipping its `depth` in-book jumps,
 * or goes to the book's page when there is nothing to go back to.
 * A preview shown in the metadata editor's panel (editor-preview.ts) asks
 * the editor to close the panel. One in a tab of its own closes the tab (or
 * split view, or window) instead: it was opened beside the editor, which is
 * still there. If the browser won't close it,
 * `onStuck` says so; a preview opened on its own (no page of ours led to it)
 * goes to the editor instead.
 */
export function leaveReader(book: ReaderBook, depth: number, onStuck: (text: string) => void): void {
    if (!book.preview) {
        if (canGoBack(depth)) history.go(-(depth + 1));
        else location.assign(book.id ? `/book/get/${encodeURIComponent(book.id)}` : "/");
        return;
    }
    if (window.parent !== window) {
        window.parent.postMessage({ type: previewCloseMessage }, location.origin);
        return;
    }
    window.close();
    // Still here: the browser keeps tabs it didn't let a script open.
    setTimeout(() => {
        if (fromLibraryPage() || window.opener) onStuck("Preview — close this tab when you're done");
        else location.assign(book.editor);
    }, 150);
}

/**
 * In-book jumps in a preview don't add history entries: a tab with more than
 * one may not be closed by a script, and Back has to close it.
 */
export const keepsHistory = (book: ReaderBook): boolean => !book.preview;
