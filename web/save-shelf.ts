// Save as shelf: the filters and search on screen (the filter rail's, or the
// search page's) as a dynamic shelf (shelf_from_browse.go). The server writes
// them as a Calibre search; the dialog shows it, with how many books it finds
// and what couldn't be kept, to check or change before saving. Saved, the
// new shelf opens.
//
// Names, searches and the server's answers are shown as text only.

import { api, closeOnBackdropClick, el, errorMessage } from "./dom.js";
import { cachedMarks } from "./reading.js";
import { queryField } from "./shelf-query.js";

interface FromBrowse {
    query: string;
    name: string;
    left_out: string[];
    count?: number;
    error?: string;
}

let open = false;

/** Opens the dialog for params (as /api/browse takes them). */
export function saveAsShelf(params: URLSearchParams): void {
    if (open) return;
    open = true;
    const title = el("h2", { id: "save-shelf-title" }, "Save as a shelf");
    const intro = el("p", { className: "auth-muted" }, "A dynamic shelf: it holds the books this search finds, and follows the library as it changes.");
    const name = el("input", { type: "text", name: "name", maxLength: 100, required: true, autocomplete: "off" });
    const field = queryField("", () => name.value.trim(), false);
    field.input.rows = 4; // a saved search runs longer than one typed
    field.input.disabled = true;
    field.input.placeholder = "Writing the search…";
    const left = el("p", { className: "auth-muted save-shelf-left", hidden: true });
    const status = el("p", { className: "auth-error", role: "alert", hidden: true });
    const cancel = el("button", { type: "button", className: "btn-action" }, "Cancel");
    const save = el("button", { type: "submit", className: "btn-action btn-action-read", disabled: true }, "Save shelf");
    const form = el(
        "form",
        { method: "dialog" },
        title,
        intro,
        el("label", { className: "shelf-edit-field" }, el("span", {}, "Name"), name),
        field.box,
        left,
        status,
        el("div", { className: "dialog-actions" }, cancel, save),
    );
    const dialog = el("dialog", { className: "dialog save-shelf" }, form);
    dialog.setAttribute("aria-labelledby", "save-shelf-title");
    closeOnBackdropClick(dialog);
    const fail = (err: unknown): void => {
        status.textContent = errorMessage(err);
        status.hidden = false;
    };

    cancel.addEventListener("click", () => dialog.close());
    form.addEventListener("submit", async (e) => {
        e.preventDefault();
        save.disabled = cancel.disabled = true;
        status.hidden = true;
        try {
            const shelf = await api<{ id: number }>("POST", "/api/shelves", { name: name.value.trim(), query: field.value() });
            location.assign(`/shelf/${encodeURIComponent(String(shelf.id))}`);
        } catch (err) {
            fail(err);
            save.disabled = cancel.disabled = false;
        }
    });
    dialog.addEventListener("close", () => {
        dialog.remove();
        open = false;
    });
    document.body.append(dialog);
    dialog.showModal();
    name.focus();

    void api<FromBrowse>("GET", `/api/shelves/from-browse?${params}`)
        .then((res) => {
            if (!name.value) name.value = res.name;
            field.input.disabled = false;
            field.input.placeholder = "";
            field.input.value = res.query;
            field.input.dispatchEvent(new Event("input")); // checked, as if typed
            if (res.left_out.length > 0) {
                left.textContent = `Not kept: ${res.left_out.join(" and ")}, which are yours, not the library's. The shelf may hold books this page leaves out.`;
                left.hidden = false;
            }
            save.disabled = false;
            if (res.name) field.input.focus();
        })
        .catch(fail);
}

// The search page's button (templates/search.html), for whoever is signed in.
const searchButton = document.querySelector<HTMLButtonElement>(".search-save-shelf");
if (searchButton && cachedMarks().signedIn) {
    searchButton.hidden = false;
    searchButton.addEventListener("click", () => saveAsShelf(new URLSearchParams({ q: searchButton.dataset["q"] ?? "" })));
}
