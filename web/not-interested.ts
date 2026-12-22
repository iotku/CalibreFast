// The Not interested page (templates/not-interested.html,
// recommendations_state.go): Undo lets a book be recommended again. It stays
// in the list, saying so, with Hide again, until the page is next loaded.

import { showAnchoredNote } from "./anchored-note.js";
import { api, errorMessage } from "./dom.js";

for (const item of document.querySelectorAll<HTMLElement>(".hidden-book")) {
    const btn = item.querySelector("button");
    const state = item.querySelector<HTMLElement>("[data-state]");
    const uuid = item.dataset["uuid"];
    if (!btn || !state || !uuid) continue;
    const title = item.querySelector("a")?.textContent ?? "";
    const since = state.textContent;
    let hidden = true; // as the screen says
    let saved = true; // as the server last said
    let sending = false;

    const paint = (): void => {
        item.classList.toggle("is-back", !hidden);
        state.textContent = hidden ? since : "Can be recommended again";
        btn.textContent = hidden ? "Undo" : "Hide again";
        btn.setAttribute("aria-label", hidden ? `Undo Not interested: ${title}` : `Hide again: ${title}`);
    };
    // One request at a time, so the last click is what the server keeps.
    const send = async (): Promise<void> => {
        if (sending) return;
        sending = true;
        try {
            while (hidden !== saved) {
                const want = hidden;
                await api("PUT", `/api/me/books/${encodeURIComponent(uuid)}/not-interested`, { not_interested: want });
                saved = want;
            }
        } catch (err) {
            hidden = saved;
            paint();
            showAnchoredNote(errorMessage(err), { anchor: btn });
        } finally {
            sending = false;
        }
    };
    btn.addEventListener("click", () => {
        hidden = !hidden;
        paint();
        void send();
    });
}
