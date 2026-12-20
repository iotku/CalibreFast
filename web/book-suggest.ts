/**
 * Suggesting better metadata for a book (/book/suggest/<uuid>,
 * templates/book-suggest.html; server/suggestions.go). The form starts
 * from the book's values (data-current), or from the user's open
 * suggestion for it (data-pending), and sends only the fields that differ
 * from the book's. Send stays off until something does.
 */

import { createChipInput } from "./chips.js";
import { api, byId, errorMessage } from "./dom.js";
import { attachSuggest } from "./suggest.js";
import { FIELDS, type FieldName, type SuggestionFields } from "./contributions.js";

const form = byId("suggest-form", HTMLFormElement);
const errorLine = byId("suggest-error");
const send = form.querySelector<HTMLButtonElement>('button[type="submit"]')!;
const uuid = form.dataset["uuid"] ?? "";

function parse<T>(json: string | undefined): T | null {
    try {
        return json ? (JSON.parse(json) as T) : null;
    } catch {
        return null;
    }
}

const current = parse<SuggestionFields>(form.dataset["current"]) ?? {};
const pending = parse<{ proposed: SuggestionFields; note: string }>(form.dataset["pending"]);

/** How each kind of field reads from and into its input. */
const LISTS: Partial<Record<FieldName, { sep: RegExp; join: string }>> = {
    authors: { sep: /\s*&\s*/, join: " & " },
    languages: { sep: /[\s,;]+/, join: ", " },
    tags: { sep: /\s*,\s*/, join: ", " },
};

function input(name: FieldName): HTMLInputElement | HTMLTextAreaElement {
    return form.elements.namedItem(name) as HTMLInputElement | HTMLTextAreaElement;
}

function shown(f: SuggestionFields, name: FieldName): string {
    const v = f[name];
    if (v === undefined) return "";
    return Array.isArray(v) ? v.join(LISTS[name]?.join ?? ", ") : v;
}

function read(name: FieldName): string | string[] {
    const raw = input(name).value;
    const list = LISTS[name];
    if (!list) return name === "description" ? raw.trim() : raw.trim();
    return raw
        .split(list.sep)
        .map((s) => s.trim())
        .filter(Boolean);
}

const norm = (v: string | string[]): string => (Array.isArray(v) ? v.join("\u0000") : v.replace(/\s+/g, " ").trim());

for (const [name] of FIELDS) {
    input(name).value = shown(current, name);
    if (pending && pending.proposed[name] !== undefined) input(name).value = shown(pending.proposed, name);
}
if (pending) {
    (form.elements.namedItem("note") as HTMLTextAreaElement).value = pending.note;
    byId("suggest-pending").hidden = false;
}

// The library's own values offered as you type, as in the placeholder
// editor: authors ("&" between them), series, publisher; tags as chips.
attachSuggest(input("authors") as HTMLInputElement, { category: "author", multi: true, separators: "&" });
attachSuggest(input("series") as HTMLInputElement, { category: "series" });
attachSuggest(input("publisher") as HTMLInputElement, { category: "publisher" });
const tagsInput = input("tags") as HTMLInputElement;
const tags = createChipInput(tagsInput, { placeholder: "Add tags…", splitOn: "," });
tags.textInput.setAttribute("aria-label", "Add a tag");
tagsInput.dispatchEvent(new Event("input")); // the chips take the starting value from an input event (chips.ts)
attachSuggest(tags.textInput, {
    category: "tag",
    multi: true,
    exclude: tags.activeValues,
    onPick: () => tags.commitPending(), // picking a suggestion adds it
});

/** The fields that differ from the book's. */
function changes(): SuggestionFields {
    const out: Record<string, string | string[]> = {};
    for (const [name] of FIELDS) {
        const now = read(name);
        const was = current[name];
        if (norm(now) !== norm(was ?? (LISTS[name] ? [] : ""))) out[name] = now;
    }
    return out as SuggestionFields;
}

function update(): void {
    send.disabled = Object.keys(changes()).length === 0;
}
form.addEventListener("input", update);
update();

form.addEventListener("submit", (e) => {
    e.preventDefault();
    tags.commitPending(); // what's half typed counts
    const fields = changes();
    if (!Object.keys(fields).length) return;
    errorLine.hidden = true;
    send.disabled = true;
    const note = (form.elements.namedItem("note") as HTMLTextAreaElement).value;
    api("POST", `/api/books/${encodeURIComponent(uuid)}/suggestions`, { fields, note })
        .then(() => {
            location.assign("/me/contributions#suggestions");
        })
        .catch((err: unknown) => {
            errorLine.textContent = errorMessage(err);
            errorLine.hidden = false;
            send.disabled = false;
        });
});
