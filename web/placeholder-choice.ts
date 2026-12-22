// Which placeholders a book being added replaces, when it matches more than
// one (Go: tooManyPlaceholdersError): a tick box for each, and the button
// that adds the book, whose label says what the ticks mean. Used by the
// import review (metadata.ts) and the upload page (upload.ts).

import { el } from "./dom.js";
import type { PlaceholderChoice } from "./types.js";

/** The add button's label with `picked` of `total` placeholders ticked. */
export function placeholderChoiceLabel(picked: number, total: number): string {
    if (!picked) return "Add, replacing none";
    if (total === 1) return "Add, replacing it";
    return picked === total ? `Add, replacing all ${total}` : `Add, replacing ${picked} of ${total}`;
}

/** What to send as `placeholders` (Go: placeholdersToReplace): the ticked ones' uuids, or "none". */
export function placeholderChoiceValue(picked: string[]): string {
    return picked.join(",") || "none";
}

/**
 * The matched placeholders as tick boxes, none ticked, keeping `button`'s
 * label in step. value() is what to send for the ticks as they are.
 */
export function placeholderPicker(ps: PlaceholderChoice[], button: HTMLButtonElement): { list: HTMLUListElement; value: () => string } {
    const boxes = ps.map((p) => el("input", { type: "checkbox", value: p.uuid }));
    const picked = () => boxes.filter((b) => b.checked).map((b) => b.value);
    const relabel = () => {
        button.textContent = placeholderChoiceLabel(picked().length, ps.length);
    };
    const list = el("ul", { className: "ph-pick" }, ...ps.map((p, i) => {
        const where = p.series ? ` — ${p.series}${p.index ? ` #${p.index}` : ""}` : "";
        return el(
            "li",
            {},
            el("label", {}, boxes[i]!, el("span", {}, `Replace “${p.title}”${p.authors ? ` by ${p.authors}` : ""}${where} (${p.why})`)),
            el("a", { href: `/missing/${encodeURIComponent(p.uuid)}`, target: "_blank", ariaLabel: `Open the placeholder “${p.title}”` }, "Open"),
        );
    }));
    list.addEventListener("change", relabel);
    // Enter in a tick box would submit the form around it, without the ticks.
    list.addEventListener("keydown", (e) => {
        if (e.key !== "Enter" || !(e.target instanceof HTMLInputElement)) return;
        e.preventDefault();
        button.click();
    });
    relabel();
    return { list, value: () => placeholderChoiceValue(picked()) };
}
