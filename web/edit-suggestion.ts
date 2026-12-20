/**
 * The metadata editor opened for a reader's suggestion (/book/edit/{uuid}
 * ?suggestion=<id>, from /review; Go: suggestions.go). Its proposed fields
 * come as one more source (GetOptionsForBook), so the usual buttons beside
 * each field offer them; saving sends the id, and the server settles the
 * suggestion by what the save kept (accepted, partly, or left open).
 * Decline… closes it without a save, with an optional reply to the reader.
 */

import type { BookTarget } from "./book-target.js";
import { api, errorMessage } from "./dom.js";
import { askReply } from "./contributions.js";

const OUTCOME: Record<string, string> = {
    accepted: "Saved: the suggestion is accepted, and the reader is told.",
    partial: "Saved: the suggestion is partly accepted, and the reader is told.",
};

export function mountEditSuggestion(book: BookTarget, form: HTMLFormElement): void {
    const id = form.dataset["suggestion"];
    const card = document.getElementById("edit-suggestion");
    if (!id || !/^\d+$/.test(id) || !card || book.pending || book.merge) return;
    const status = card.querySelector<HTMLElement>(".edit-suggestion-status");
    const say = (text: string, error = false): void => {
        if (!status) return;
        status.textContent = text;
        status.classList.toggle("error", error);
    };

    const sep = book.metadata.includes("?") ? "&" : "?";
    book.metadata = `${book.metadata}${sep}suggestion=${encodeURIComponent(id)}`;
    if (card.dataset["source"]) book.startFrom = card.dataset["source"];
    const before = book.extra;
    // Read when saving: a declined suggestion is no longer sent.
    book.extra = () => ({ ...before?.(), ...(form.dataset["suggestion"] ? { suggestion: Number(form.dataset["suggestion"]) } : {}) });

    const accept = card.querySelector<HTMLButtonElement>("[data-accept-suggestion]");
    const decline = card.querySelector<HTMLButtonElement>("[data-decline-suggestion]");

    accept?.addEventListener("click", () => {
        form.requestSubmit();
    });

    form.addEventListener("metadata-applied", (e) => {
        const outcome = (e as CustomEvent<{ suggestion?: string }>).detail.suggestion ?? "";
        say(OUTCOME[outcome] ?? "Saved. None of the suggestion's values were kept, so it stays open.");
        if (outcome === "accepted" || outcome === "partial") {
            delete form.dataset["suggestion"];
            if (accept) accept.hidden = true;
            if (decline) decline.hidden = true;
        }
    });

    decline?.addEventListener("click", async () => {
        const reply = await askReply("Decline this suggestion?", "The reader is told it was declined, with your reply if you write one.", "Decline", false);
        if (reply === null) return;
        decline.disabled = true;
        if (accept) accept.disabled = true;
        // Optimistic: no longer settled by a save, put back if refused.
        delete form.dataset["suggestion"];
        say("Declined. The reader is told.");
        try {
            await api("POST", `/api/review/suggestions/${encodeURIComponent(id)}`, { status: "declined", reply });
            decline.hidden = true;
            if (accept) accept.hidden = true;
        } catch (err) {
            form.dataset["suggestion"] = id;
            decline.disabled = false;
            if (accept) accept.disabled = false;
            say(`Couldn't decline it: ${errorMessage(err)}`, true);
        }
    });
}
