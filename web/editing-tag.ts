/**
 * "Editing" in the top bar while a page is in edit mode (the home page's
 * Edit, arranging a list's books), as the reader shows "Preview": beside
 * the page's title, or the site's name where there is none.
 */
import { el } from "./dom.js";

const ID = "tb-editing";

export function showEditing(on: boolean): void {
    document.getElementById(ID)?.remove();
    if (!on) return;
    const bar = document.querySelector(".site-bar");
    const after = bar?.querySelector(".tb-title") ?? bar?.querySelector(".tb-brand");
    after?.after(el("span", { className: "tb-editing", id: ID }, "Editing"));
}
