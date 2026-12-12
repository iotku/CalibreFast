// Taking books off a shelf, several at once: the confirmation shared by the
// shelf page's selection bar (select-books.ts) and its Arrange mode
// (list-edit.ts), and the bulk call (POST /api/shelves/{id}/books/remove,
// shelves.go).
import { api, el } from "./dom.js";

/** At most this many books per call (Go: maxBulkShelfAdd). */
const PER_CALL = 500;

/** An entry to take off: its title, and its authors when known. */
export interface ShelfEntry {
    title: string;
    authors?: string;
}

/**
 * Asks before taking these entries off the shelf. Every one is named (the
 * list scrolls when long): one missing would look like it was left out.
 */
export function confirmShelfRemove(entries: ShelfEntry[]): Promise<boolean> {
    return new Promise((resolve) => {
        const n = entries.length;
        const list = el(
            "ul",
            { className: "shelf-remove-list" },
            ...entries.map((b) => el("li", {}, el("strong", {}, b.title || "Untitled"), b.authors ? ` — ${b.authors}` : "")),
        );
        const title = el("h2", { id: "shelf-remove-title" }, `Remove ${n} from this shelf?`);
        const note = el("p", { className: "auth-muted" }, "They stay in the library; only this shelf loses them.");
        const cancel = el("button", { type: "button", className: "btn-action" }, "Cancel");
        const go = el("button", { type: "submit", className: "btn-action btn-danger" }, `Remove ${n}`);
        const form = el("form", { method: "dialog" }, title, list, note, el("div", { className: "dialog-actions" }, cancel, go));
        const dialog = el("dialog", { className: "dialog dialog--danger" }, form);
        dialog.setAttribute("aria-labelledby", "shelf-remove-title");
        let yes = false;
        cancel.addEventListener("click", () => dialog.close());
        form.addEventListener("submit", () => (yes = true));
        dialog.addEventListener("close", () => {
            dialog.remove();
            resolve(yes);
        });
        document.body.append(dialog);
        dialog.showModal();
        cancel.focus(); // the safe answer is the default one
    });
}

/**
 * Takes these books off the shelf whose books live at booksPath
 * (/api/shelves/N/books): how many came off. Throws when a call fails; the
 * calls before it stand.
 */
export async function removeFromShelf(booksPath: string, uuids: string[]): Promise<number> {
    let removed = 0;
    for (let i = 0; i < uuids.length; i += PER_CALL) {
        const res = await api<{ removed: number }>("POST", `${booksPath}/remove`, { uuids: uuids.slice(i, i + PER_CALL) });
        removed += res.removed;
    }
    return removed;
}
