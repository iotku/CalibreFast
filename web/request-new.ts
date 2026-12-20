/**
 * Asking for a book the library doesn't have (/me/requests/new,
 * templates/request-new.html; server/requests.go). As the title or ISBN is
 * typed, the library is searched (/api/search, which answers from memory)
 * and books that look like it are shown, so a reader opens or saves the
 * one that's here instead of asking for it. Sending makes the request and
 * goes to the user's list.
 */

import { api, byId, el, errorMessage, safeUrl } from "./dom.js";
import { attachSuggest } from "./suggest.js";
import { debounce } from "./utils.js";
import type { Book } from "./types.js";

const form = byId("request-form", HTMLFormElement);
const errorLine = byId("request-error");
const matches = byId("request-matches");
const send = form.querySelector<HTMLButtonElement>('button[type="submit"]')!;

const value = (name: string): string => ((form.elements.namedItem(name) as HTMLInputElement | HTMLTextAreaElement).value ?? "").trim();

// The library's authors and series offered as you type ("&" between authors).
attachSuggest(form.elements.namedItem("authors") as HTMLInputElement, { category: "author", multi: true, separators: "&" });
attachSuggest(form.elements.namedItem("series") as HTMLInputElement, { category: "series" });

let asked = 0;
const lookUp = debounce(() => {
    const q = value("isbn") || value("title");
    const n = ++asked;
    if (q.length < 3) {
        matches.hidden = true;
        return;
    }
    api<Book[]>("GET", `/api/search?q=${encodeURIComponent(q)}&page=1`)
        .then((books) => {
            if (n !== asked) return; // a later search is on its way
            const shown = (books ?? []).filter((b) => !b.series_card && !b.placeholder?.mine).slice(0, 4);
            if (!shown.length) {
                matches.hidden = true;
                return;
            }
            matches.replaceChildren(
                el("p", { className: "auth-muted" }, "Is it one of these? Then there's no need to ask:"),
                el(
                    "ul",
                    { className: "unmatched-results" },
                    ...shown.map((b) => {
                        const href = b.placeholder ? safeUrl(b.placeholder.href) : `/book/get/${encodeURIComponent(b.uuid)}`;
                        const text = el("span", { className: "unmatched-result-text" }, el("span", { className: "unmatched-result-title" }, b.title || "Untitled"));
                        if (b.authors) text.append(el("span", { className: "unmatched-authors" }, `by ${b.authors}`));
                        text.append(el("span", { className: "pill" }, b.placeholder ? "Listed as coming: save it to be told" : "In the library"));
                        return el("li", { className: "unmatched-result" }, text, el("a", { className: "btn-standard", href }, "Open"));
                    }),
                ),
            );
            matches.hidden = false;
        })
        .catch(() => {
            matches.hidden = true; // only a help: asking still works
        });
}, 300);

form.addEventListener("input", (e) => {
    const name = (e.target as HTMLInputElement).name;
    if (name === "title" || name === "isbn") lookUp();
});
if (value("title")) lookUp();

form.addEventListener("submit", (e) => {
    e.preventDefault();
    if (!value("title")) {
        errorLine.textContent = "Give the book's title.";
        errorLine.hidden = false;
        (form.elements.namedItem("title") as HTMLInputElement).focus();
        return;
    }
    errorLine.hidden = true;
    send.disabled = true;
    api("POST", "/api/me/requests", {
        title: value("title"),
        authors: value("authors")
            .split(/\s*&\s*/)
            .filter(Boolean),
        series: value("series"),
        series_index: value("series_index"),
        isbn: value("isbn"),
        note: value("note"),
    })
        .then(() => location.assign("/me/contributions"))
        .catch((err: unknown) => {
            // The library has it: say so, with the book (requestCreateHandler's 409).
            let msg = errorMessage(err);
            try {
                const ans = JSON.parse(msg) as { error?: string; book?: { uuid: string; title: string } };
                if (ans.error) msg = ans.error;
                if (ans.book) {
                    errorLine.replaceChildren(msg, " ", el("a", { className: "meta-link", href: `/book/get/${encodeURIComponent(ans.book.uuid)}` }, `Open “${ans.book.title}”`));
                    errorLine.hidden = false;
                    send.disabled = false;
                    return;
                }
            } catch {
                /* plain text */
            }
            errorLine.textContent = msg;
            errorLine.hidden = false;
            send.disabled = false;
        });
});
