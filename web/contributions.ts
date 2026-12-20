/**
 * Shapes and wording shared by the pages about what readers send the staff
 * (server/contributions.go): /review (review.ts), a user's own list
 * (me-contributions.ts) and the suggestion form (book-suggest.ts). Every
 * value here came from a reader or a book (hostile): shown as text only.
 */

import { closeOnBackdropClick, el } from "./dom.js";

/** A book's suggestable fields (suggestionFields in server/suggestions.go); absent: not part of it. */
export interface SuggestionFields {
    title?: string;
    authors?: string[];
    series?: string;
    series_index?: string;
    publisher?: string;
    pubdate?: string;
    languages?: string[];
    isbn?: string;
    tags?: string[];
    /** Plain text, both ways (the server keeps it as sanitized HTML). */
    description?: string;
}

export type FieldName = keyof SuggestionFields;

/** Every field, in the order forms and diffs show them, with its label. */
export const FIELDS: [FieldName, string][] = [
    ["title", "Title"],
    ["authors", "Authors"],
    ["series", "Series"],
    ["series_index", "Number in series"],
    ["publisher", "Publisher"],
    ["pubdate", "Published"],
    ["languages", "Languages"],
    ["isbn", "ISBN"],
    ["tags", "Tags"],
    ["description", "Description"],
];

/** A contribution's book (contributionBook). */
export interface ContributionBook {
    uuid: string;
    title: string;
    authors: string;
    last_modified: string;
    in_library: boolean;
    formats?: string[];
}

export interface Suggestion {
    id: number;
    book: ContributionBook;
    base: SuggestionFields;
    proposed: SuggestionFields;
    now?: SuggestionFields;
    note: string;
    status: string;
    reply: string;
    user?: string;
    reviewer?: string;
    created_at: number;
    reviewed_at: number;
}

export interface Report {
    id: number;
    book: ContributionBook;
    format: string;
    reason: string;
    label: string;
    note: string;
    status: string;
    reply: string;
    user?: string;
    reviewer?: string;
    files_changed_at: number;
    created_at: number;
    reviewed_at: number;
}

export interface BookRequest {
    uuid: string;
    title: string;
    authors: string;
    series?: string;
    number?: string;
    isbns?: string[];
    note: string;
    created_at: number;
    href: string;
}

/** A field's value as text: lists joined. (The server sends descriptions as text in these lists.) */
export function fieldText(f: SuggestionFields, name: FieldName): string | null {
    const v = f[name];
    if (v === undefined) return null;
    if (Array.isArray(v)) return v.join(name === "authors" ? " & " : ", ");
    return v;
}

/** A unix time as a day. */
export function day(unix: number): string {
    return unix ? new Date(unix * 1000).toLocaleDateString() : "";
}

/** How a status reads. */
export const STATUS_WORDS: Record<string, string> = {
    open: "Waiting",
    accepted: "Accepted",
    partial: "Partly accepted",
    declined: "Declined",
    withdrawn: "Withdrawn",
    wanted: "Better copy wanted",
    resolved: "Resolved",
    dismissed: "Dismissed",
};

/** Asks for an optional reply; resolves with it, or null if cancelled. */
export function askReply(title: string, lead: string, confirmLabel: string, danger: boolean): Promise<string | null> {
    return new Promise((resolve) => {
        const d = el("dialog", { className: "dialog" + (danger ? " dialog--danger" : "") });
        d.setAttribute("aria-labelledby", "review-reply-title");
        const reply = el("textarea", { rows: 3, maxLength: 1000, placeholder: "Optional: why, for the reader" });
        const ok = el("button", { type: "submit", className: "btn-standard btn-primary" }, confirmLabel);
        const cancel = el("button", { type: "button", className: "btn-standard" }, "Cancel");
        const form = el(
            "form",
            { method: "dialog" },
            el("h2", { id: "review-reply-title" }, title),
            el("p", { className: "auth-muted" }, lead),
            el("label", { className: "report-field" }, "Reply", reply),
            el("div", { className: "dialog-actions" }, cancel, ok),
        );
        let answer: string | null = null;
        form.addEventListener("submit", (e) => {
            e.preventDefault();
            answer = reply.value;
            d.close();
        });
        cancel.addEventListener("click", () => d.close());
        const back = document.activeElement as HTMLElement | null;
        d.addEventListener("close", () => {
            d.remove();
            back?.focus();
            resolve(answer);
        });
        d.append(form);
        closeOnBackdropClick(d);
        document.body.append(d);
        d.showModal();
        reply.focus();
    });
}
