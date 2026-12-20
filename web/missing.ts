// /missing (templates/missing.html, placeholders.go):
//
//   - restoring a placeholder from the list of recently removed ones, say
//     one a library book replaced in error. The restore is in the edit log,
//     so it can be undone too.
//   - for admins, users' own books not in the library, grouped across users
//     (user_placeholders_admin.go; also on a group's page, /missing/users/<key>,
//     templates/missing-users.html). Each [data-user-group] can be filled
//     with a library book found with /api/search ("Use this book", POST
//     /api/admin/user-placeholders/fill), or made a global placeholder
//     ("Make a placeholder", POST /api/admin/user-placeholders/promote).
//     Either moves every user's reading in the group there.
//
// Titles and authors here come from files and the library: hostile, so they
// are only ever set as text.

import { confirmDialog } from "./dialog.js";
import { api, el, errorMessage, statusLine } from "./dom.js";
import type { Book } from "./types.js";

const say = statusLine("ph-removed-status");

document.querySelector("#ph-removed")?.addEventListener("click", async (e) => {
    const btn = (e.target as Element).closest<HTMLButtonElement>("button.ph-restore");
    const row = btn?.closest<HTMLElement>("li.ph-removed");
    const id = row?.dataset["uuid"];
    if (!btn || !row || !id) return;
    btn.disabled = true;
    try {
        await api("POST", `/api/placeholders/${encodeURIComponent(id)}/restore`);
        const title = row.querySelector(".ph-title")?.textContent ?? "The placeholder";
        row.remove();
        say(`${title} is a placeholder again. Reload to see it in its series.`);
    } catch (err) {
        btn.disabled = false;
        say(`Couldn't restore it: ${errorMessage(err)}`, true);
    }
});

// ---- users' books not in the library (admins) ------------------------------

/** How many search results are offered. */
const MAX_RESULTS = 8;

const sayUsers = statusLine("user-ph-status");
/** On a group's own page: where to go once it's filled. */
const onGroupPage = location.pathname.startsWith("/missing/users/");

/** POST /api/admin/user-placeholders/{fill,promote}'s answer. */
interface Filled {
    filled: number;
    href: string;
}

/** A path the server made for this site, or "": nothing else is followed. */
const sitePath = (href: string | undefined): string => (href && href.startsWith("/") && !href.startsWith("//") ? href : "");

function wireGroup(entry: HTMLElement): void {
    const key = entry.dataset["userGroup"] ?? "";
    const title = entry.dataset["title"] ?? "";
    const form = entry.querySelector<HTMLFormElement>(".unmatched-find");
    const found = entry.querySelector<HTMLUListElement>(".unmatched-results");
    if (!key || !form || !found) return;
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
                use.addEventListener("click", () => {
                    use.disabled = true;
                    void act("fill", { key, book_uuid: b.uuid }, `“${b.title || "Untitled"}”`).finally(() => {
                        use.disabled = false;
                    });
                });
                const facts = el("span", { className: "unmatched-result-text" }, el("span", { className: "unmatched-result-title" }, b.title || "Untitled"));
                if (b.authors) facts.append(el("span", { className: "unmatched-authors" }, `by ${b.authors}`));
                if (b.placeholder) facts.append(el("span", { className: "pill" }, "Not in library yet"));
                return el("li", { className: "unmatched-result" }, facts, use);
            }),
        );
    }

    const promote = entry.querySelector<HTMLButtonElement>(".user-ph-promote");
    promote?.addEventListener("click", async () => {
        const ok = await confirmDialog({
            title: `Make a placeholder of “${title}”?`,
            body: "Everyone who can browse the library sees it, and these users' reading moves to it.",
            confirmLabel: "Make placeholder",
            danger: false,
        });
        if (!ok) return;
        promote.disabled = true;
        void act("promote", { key }, "a new placeholder").finally(() => {
            promote.disabled = false;
        });
    });

    /** Fills the group (fill or promote); says where its reading went. */
    async function act(what: "fill" | "promote", body: object, target: string): Promise<void> {
        try {
            const ans = await api<Filled>("POST", `/api/admin/user-placeholders/${what}`, body);
            const href = sitePath(ans?.href);
            const n = ans?.filled ?? 0;
            if (onGroupPage && href) {
                location.assign(href);
                return;
            }
            entry.closest(".unmatched-book")?.remove();
            sayUsers(`${n} user${n === 1 ? "'s" : "s'"} reading of “${title}” moved to ${target}.`);
            const line = document.getElementById("user-ph-status");
            if (line && href) line.append(" ", el("a", { href, className: "meta-link" }, "Open it"));
        } catch (err) {
            sayUsers(`Couldn't do it: ${errorMessage(err)}`, true);
        }
    }
}

for (const entry of document.querySelectorAll<HTMLElement>("[data-user-group]")) wireGroup(entry);
