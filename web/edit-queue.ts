// Editing books one by one (the bulk editor's "Edit one by one"): the
// metadata editor walks through the books chosen in the table, as the import
// queue walks through waiting books. Apply saves and opens the next one; a
// strip above the form says where we are and offers Previous, Skip and End.
// Nothing is kept on the server: the list lives in sessionStorage (this tab
// only), and a page only counts as part of it when its URL says ?queue=1.
// After the last book, the table opens again with those books selected.

import { el } from "./dom.js";

const QUEUE_KEY = "cf-edit-queue";
/** sessionStorage: the books to select in the bulk editor (library-edit.ts; select-books.ts has the same). */
const BULK_SELECTION_KEY = "cf-bulk-selection";

interface EditQueue {
    ids: string[];
    titles: string[];
    /** The bulk editor's path and query, to go back to. */
    back: string;
}

export interface QueuePosition {
    /** 0-based. */
    index: number;
    total: number;
    prev?: string;
    next?: string;
}

function load(): EditQueue | null {
    try {
        const q = JSON.parse(sessionStorage.getItem(QUEUE_KEY) ?? "null") as unknown;
        if (!q || typeof q !== "object") return null;
        const { ids, titles, back } = q as Partial<EditQueue>;
        if (!Array.isArray(ids) || !ids.every((x) => typeof x === "string")) return null;
        return {
            ids,
            titles: Array.isArray(titles) ? titles.map((t) => (typeof t === "string" ? t : "")) : [],
            // Only a path of ours: never another site.
            back: typeof back === "string" && back.startsWith("/") && !back.startsWith("//") ? back : "/library/edit",
        };
    } catch {
        return null;
    }
}

const editUrl = (uuid: string, extra = ""): string => `/book/edit/${encodeURIComponent(uuid)}?queue=1${extra}`;

/**
 * Start editing these books one by one, from the first. False when there's
 * no storage to keep the list in (the caller says so).
 */
export function startEditQueue(ids: string[], titles: string[]): boolean {
    if (!ids.length) return false;
    try {
        const q: EditQueue = { ids, titles, back: location.pathname + location.search };
        sessionStorage.setItem(QUEUE_KEY, JSON.stringify(q));
    } catch {
        return false;
    }
    location.assign(editUrl(ids[0]!));
    return true;
}

/** Where this book is in the queue, if this page is one of its steps. */
export function queuePosition(uuid: string): QueuePosition | null {
    if (!new URLSearchParams(location.search).has("queue")) return null;
    const q = load();
    const index = q?.ids.indexOf(uuid) ?? -1;
    if (!q || index < 0) return null;
    return {
        index,
        total: q.ids.length,
        ...(index > 0 ? { prev: q.ids[index - 1] } : {}),
        ...(index < q.ids.length - 1 ? { next: q.ids[index + 1] } : {}),
    };
}

/** The bulk editor again, with the queue's books selected; the queue is over. */
function finishUrl(): string {
    const q = load();
    try {
        sessionStorage.removeItem(QUEUE_KEY);
        if (q) sessionStorage.setItem(BULK_SELECTION_KEY, JSON.stringify(q.ids));
    } catch {
        /* no storage: the table opens as it was */
    }
    const back = new URL(q?.back ?? "/library/edit", location.origin);
    if (q) back.searchParams.set("selected", "1");
    return back.pathname + back.search;
}

/**
 * After applying this book: the next one's editor, or back to the table
 * after the last. title: as saved, for the next page's "Saved" note.
 */
export function queueNextUrl(uuid: string, title: string): string {
    const pos = queuePosition(uuid);
    const q = load();
    if (q && pos) {
        q.titles[pos.index] = title;
        try {
            sessionStorage.setItem(QUEUE_KEY, JSON.stringify(q));
        } catch {
            /* the note shows the old title */
        }
    }
    if (pos?.next) return editUrl(pos.next, `&saved=${encodeURIComponent(uuid)}`);
    return finishUrl();
}

/**
 * The strip above the form: "Book 3 of 12", the book just saved, Previous,
 * Skip and End. Plain links, so the editor's guard (beforeunload) asks
 * before unsaved changes are left behind. Alt+← / Alt+→ do the same.
 */
export function mountQueueBar(form: HTMLFormElement, pos: QueuePosition): void {
    const q = load();
    const last = pos.index === pos.total - 1;
    const prev = pos.prev
        ? el("a", { className: "btn-standard btn-secondary", href: editUrl(pos.prev), title: "The book before this one (Alt+←)" }, "‹ Previous")
        : null;
    const skip = el(
        "a",
        { className: "btn-standard btn-secondary", href: pos.next ? editUrl(pos.next) : "#", title: last ? "Leave this book as it is and go back to the table (Alt+→)" : "Leave this book as it is and open the next one (Alt+→)" },
        last ? "Skip and finish" : "Skip ›",
    );
    const end = el("a", { className: "btn-link", href: "#", title: "Stop editing one by one and go back to the table" }, "End");
    const toTable = (e: Event): void => {
        e.preventDefault();
        location.assign(finishUrl());
    };
    if (last) skip.addEventListener("click", toTable);
    end.addEventListener("click", toTable);

    const count = el("span", { className: "edit-queue-count" }, `Book ${pos.index + 1} of ${pos.total}`);
    const bar = el("nav", { className: "edit-queue" }, count);
    bar.setAttribute("aria-label", "Editing one by one");
    // The book just saved: its title from the list (never from the URL).
    const saved = new URLSearchParams(location.search).get("saved");
    const savedAt = saved && q ? q.ids.indexOf(saved) : -1;
    if (savedAt >= 0) {
        const note = el("span", { className: "edit-queue-saved", role: "status" }, `✓ Saved “${q!.titles[savedAt] || "Untitled"}”`);
        bar.append(note);
    }
    bar.append(el("span", { className: "edit-queue-actions" }, ...(prev ? [prev] : []), skip, end));
    form.before(bar);

    document.addEventListener("keydown", (e) => {
        if (!e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
        if (e.target instanceof Element && e.target.closest("input, textarea, select, [contenteditable]")) return;
        const go = e.key === "ArrowLeft" ? prev : e.key === "ArrowRight" ? skip : null;
        if (!go) return;
        e.preventDefault();
        go.click();
    });
}
