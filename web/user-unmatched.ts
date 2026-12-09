/**
 * The user's own books this library doesn't have (Go: user_placeholders.go):
 * /me/unmatched lists them, /me/missing/<uuid> shows one. Each
 * [data-unmatched] entry (templates/user-unmatched.html,
 * "user-placeholder-tools") can be
 *
 *   - filled: search the library (/api/search, the search page's own
 *     results: library books, then books not in the library yet), pick one,
 *     "Use this book" (POST /api/me/user-placeholders/<uuid>/fill); the
 *     user's reading moves to it;
 *   - deleted, with the user's data about it, after a confirm
 *     (DELETE /api/me/user-placeholders/<uuid>).
 *
 * Titles and authors here come from files and the library: hostile, so
 * they are only ever set as text.
 */

import { api, el, errorMessage, statusLine } from "./dom.js";
import type { Book } from "./types.js";

/** How many search results are offered. */
const MAX_RESULTS = 8;

const say = statusLine("unmatched-status");
/** On a book's own page: where to go once it's filled or deleted. */
const onItsPage = location.pathname.startsWith("/me/missing/");

function wire(entry: HTMLElement): void {
    const uuid = entry.dataset["unmatched"] ?? "";
    const title = entry.dataset["title"] ?? "";
    const form = entry.querySelector<HTMLFormElement>(".unmatched-find");
    const found = entry.querySelector<HTMLUListElement>(".unmatched-results");
    const del = entry.querySelector<HTMLButtonElement>(".unmatched-delete");
    if (!uuid || !form || !found || !del) return;
    const results: HTMLUListElement = found;

    form.addEventListener("submit", (e) => {
        e.preventDefault();
        const q = (new FormData(form).get("q") ?? "").toString().trim();
        if (!q) return;
        results.hidden = false;
        results.replaceChildren(el("li", { className: "auth-muted" }, "Searching…"));
        api<Book[]>("GET", `/api/search?q=${encodeURIComponent(q)}&page=1`)
            .then((books) => show(books ?? []))
            .catch((err: unknown) => results.replaceChildren(el("li", { className: "auth-error" }, `Couldn't search: ${errorMessage(err)}`)));
    });

    function show(books: Book[]): void {
        const picks = books.filter((b) => !b.series_card && !b.placeholder?.mine).slice(0, MAX_RESULTS);
        if (picks.length === 0) {
            results.replaceChildren(el("li", { className: "auth-muted" }, "Nothing found. Try fewer words, or the author."));
            return;
        }
        results.replaceChildren(
            ...picks.map((b) => {
                const use = el("button", { type: "button", className: "btn-standard btn-primary" }, "Use this book");
                use.addEventListener("click", () => fill(b, use));
                const facts = el("span", { className: "unmatched-result-text" }, el("span", { className: "unmatched-result-title" }, b.title || "Untitled"));
                if (b.authors) facts.append(el("span", { className: "unmatched-authors" }, `by ${b.authors}`));
                if (b.placeholder) facts.append(el("span", { className: "pill" }, "Not in library yet"));
                return el("li", { className: "unmatched-result" }, facts, use);
            }),
        );
    }

    function fill(b: Book, btn: HTMLButtonElement): void {
        btn.disabled = true;
        api<{ book_uuid: string; href: string }>("POST", `/api/me/user-placeholders/${encodeURIComponent(uuid)}/fill`, { book_uuid: b.uuid })
            .then((ans) => {
                const href = ans?.href ?? "";
                // A path the server made for this site: nothing else is followed.
                const safe = href.startsWith("/") && !href.startsWith("//") ? href : "";
                if (onItsPage && safe) {
                    location.assign(safe);
                    return;
                }
                done(`Your reading of “${title}” moved to “${b.title || "Untitled"}”.`, safe);
            })
            .catch((err: unknown) => {
                btn.disabled = false;
                say(`Couldn't use it: ${errorMessage(err)}`, true);
            });
    }

    del.addEventListener("click", () => {
        void confirmDelete(title).then((yes) => {
            if (!yes) return;
            del.disabled = true;
            api("DELETE", `/api/me/user-placeholders/${encodeURIComponent(uuid)}`)
                .then(() => {
                    if (onItsPage) {
                        location.assign("/me/unmatched");
                        return;
                    }
                    done(`“${title}” and your reading of it were deleted.`, "");
                })
                .catch((err: unknown) => {
                    del.disabled = false;
                    say(`Couldn't delete it: ${errorMessage(err)}`, true);
                });
        });
    });

    /** It's gone from the list: say so, with a link to where it went. */
    function done(text: string, href: string): void {
        entry.closest(".unmatched-book")?.remove();
        say(text);
        const line = document.getElementById("unmatched-status");
        if (line && href) line.append(" ", el("a", { href, className: "meta-link" }, "Open it"));
    }
}

/** Asks before deleting a book and the user's data about it. */
function confirmDelete(title: string): Promise<boolean> {
    return new Promise((resolve) => {
        const head = el("h2", { id: "unmatched-delete-title" }, "Delete “", el("b", {}, title), "”?");
        const note = el("p", {}, "Your status, progress, highlights, notes and reading stats for this book are deleted too. This can't be undone.");
        const cancel = el("button", { type: "button", className: "btn-standard" }, "Cancel");
        const go = el("button", { type: "submit", className: "btn-standard btn-danger" }, "Delete");
        const form = el("form", { method: "dialog" }, head, note, el("div", { className: "dialog-actions" }, cancel, go));
        const dialog = el("dialog", { className: "dialog dialog--danger" }, form);
        dialog.setAttribute("aria-labelledby", "unmatched-delete-title");
        let answer = false;
        cancel.addEventListener("click", () => dialog.close());
        form.addEventListener("submit", () => {
            answer = true;
        });
        dialog.addEventListener("close", () => {
            dialog.remove();
            resolve(answer);
        });
        document.body.append(dialog);
        dialog.showModal();
        cancel.focus();
    });
}

for (const entry of document.querySelectorAll<HTMLElement>("[data-unmatched]")) wire(entry);
