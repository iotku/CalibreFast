/**
 * A user's own requests, suggestions and reports (/me/contributions,
 * templates/me-contributions.html; Go: contributions.go), with what the
 * staff decided. Withdrawing one acts at once and offers Undo; a
 * request's withdrawal is deleting it, the user's own placeholder, which
 * Undo can't bring back, so it asks first.
 */

import { api, byId, el, errorMessage } from "./dom.js";
import { announce } from "./announce.js";
import { FIELDS, STATUS_WORDS, day, fieldText, type BookRequest, type Report, type Suggestion } from "./contributions.js";

interface Mine {
    suggestions: Suggestion[];
    reports: Report[];
    requests: BookRequest[];
}

const status = byId("mine-status");

function list(kind: string): HTMLUListElement {
    return document.querySelector<HTMLUListElement>(`[data-mine="${kind}"]`)!;
}

function say(text: string, isError = false, undo?: () => void): void {
    status.hidden = false;
    status.classList.toggle("auth-error", isError);
    status.replaceChildren(text);
    if (undo) {
        const btn = el("button", { type: "button", className: "btn-link" }, "Undo");
        btn.addEventListener("click", () => {
            status.hidden = true;
            undo();
        });
        status.append(" ", btn);
    }
    announce(text);
}

function decided(status: string, reviewer: string | undefined, at: number, reply: string): HTMLElement {
    const words = STATUS_WORDS[status] ?? status;
    const line = el("p", { className: "unmatched-meta" }, `${words}${reviewer && status !== "withdrawn" ? ` by ${reviewer}` : ""}${at ? ` · ${day(at)}` : ""}`);
    if (reply) line.append(el("span", { className: "review-note" }, ` “${reply}”`));
    return line;
}

function withdrawButton(kind: "report" | "suggestion", id: number, title: string): HTMLButtonElement {
    const btn = el("button", { type: "button", className: "btn-standard" }, "Withdraw");
    btn.addEventListener("click", async () => {
        btn.disabled = true;
        try {
            await api("POST", `/api/me/contributions/${kind}/${id}/withdraw`);
            say(`Withdrew your ${kind} for “${title}”.`, false, () => {
                void api("POST", `/api/me/contributions/${kind}/${id}/restore`)
                    .then(load)
                    .catch((err: unknown) => say(`Couldn't undo it: ${errorMessage(err)}`, true));
            });
            void load();
        } catch (err) {
            btn.disabled = false;
            say(`Couldn't withdraw it: ${errorMessage(err)}`, true);
        }
    });
    return btn;
}

function bookTitle(b: Suggestion["book"]): HTMLElement {
    return b.in_library
        ? el("a", { className: "unmatched-title", href: `/book/get/${encodeURIComponent(b.uuid)}` }, b.title || "Untitled")
        : el("span", { className: "unmatched-title" }, b.title || "Untitled");
}

function suggestionItem(s: Suggestion): HTMLLIElement {
    const changes = el("ul", { className: "review-changes" });
    for (const [name, label] of FIELDS) {
        const v = fieldText(s.proposed, name);
        if (v !== null) changes.append(el("li", {}, el("strong", {}, `${label}: `), v.length > 200 ? `${v.slice(0, 200)}…` : v || "(none)"));
    }
    const li = el("li", { className: "card review-item" }, el("div", { className: "unmatched-head" }, bookTitle(s.book)), el("div", { className: "unmatched-meta" }, `Sent ${day(s.created_at)}`), changes);
    if (s.status === "open") li.append(el("div", { className: "review-actions" }, el("span", { className: "pill" }, "Waiting"), withdrawButton("suggestion", s.id, s.book.title)));
    else li.append(decided(s.status, s.reviewer, s.reviewed_at, s.reply));
    return li;
}

function reportItem(r: Report): HTMLLIElement {
    const facts = el("div", { className: "unmatched-facts" }, el("span", { className: "pill" }, r.label || r.reason));
    if (r.format) facts.append(el("span", { className: "pill" }, r.format.toUpperCase()));
    const li = el("li", { className: "card review-item" }, el("div", { className: "unmatched-head" }, bookTitle(r.book)), el("div", { className: "unmatched-meta" }, `Sent ${day(r.created_at)}`), facts);
    if (r.note) li.append(el("p", { className: "review-note" }, r.note));
    if (r.status === "open") li.append(el("div", { className: "review-actions" }, el("span", { className: "pill" }, "Waiting"), withdrawButton("report", r.id, r.book.title)));
    else if (r.status === "wanted") li.append(el("p", { className: "unmatched-meta" }, "The editors are keeping it on their list for a better copy."));
    else li.append(decided(r.status, r.reviewer, r.reviewed_at, r.reply));
    return li;
}

function requestItem(r: BookRequest): HTMLLIElement {
    const head = el("div", { className: "unmatched-head" }, el("a", { className: "unmatched-title", href: r.href }, r.title || "Untitled"));
    if (r.authors) head.append(el("span", { className: "unmatched-authors" }, `by ${r.authors}`));
    const li = el("li", { className: "card review-item" }, head, el("div", { className: "unmatched-meta" }, `Asked ${day(r.created_at)}${r.series ? ` · ${r.series}${r.number ? ` #${r.number}` : ""}` : ""}`));
    if (r.note) li.append(el("p", { className: "review-note" }, r.note));
    const withdraw = el("button", { type: "button", className: "btn-standard" }, "Withdraw…");
    withdraw.addEventListener("click", async () => {
        if (!confirm(`Withdraw your request for “${r.title}”? It's taken out of your Saved books too.`)) return;
        withdraw.disabled = true;
        try {
            await api("DELETE", `/api/me/user-placeholders/${encodeURIComponent(r.uuid)}`);
            say(`Withdrew your request for “${r.title}”.`);
            void load();
        } catch (err) {
            withdraw.disabled = false;
            say(`Couldn't withdraw it: ${errorMessage(err)}`, true);
        }
    });
    li.append(el("div", { className: "review-actions" }, el("span", { className: "pill" }, "Waiting"), withdraw));
    return li;
}

function fill<T>(kind: string, items: T[], draw: (t: T) => HTMLLIElement, none: string): void {
    const ul = list(kind);
    if (!items.length) ul.replaceChildren(el("li", { className: "auth-muted review-empty" }, none));
    else ul.replaceChildren(...items.map(draw));
}

async function load(): Promise<void> {
    try {
        const mine = await api<Mine>("GET", "/api/me/contributions");
        fill("requests", mine.requests ?? [], requestItem, "You haven't asked for a book.");
        fill("suggestions", mine.suggestions ?? [], suggestionItem, "You haven't suggested an edit.");
        fill("reports", mine.reports ?? [], reportItem, "You haven't reported a problem.");
    } catch (err) {
        say(`Couldn't load them: ${errorMessage(err)}`, true);
    }
}

void load();
