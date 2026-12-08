/**
 * "Editing" while a page is in edit mode (the home page's Edit, arranging
 * a list's books), as the reader shows "Preview": after the name in the
 * page's heading (the bar under the top bar) where there is one, so it
 * says what is being edited; otherwise in the top bar.
 */
import { el } from "./dom.js";

const ID = "tb-editing";

export function showEditing(on: boolean): void {
    document.getElementById(ID)?.remove();
    if (!on) return;
    const tag = el("span", { className: "tb-editing", id: ID }, "Editing");
    const heading = document.querySelector(".page-head h1");
    if (heading) {
        heading.after(tag);
        return;
    }
    const bar = document.querySelector(".site-bar");
    (bar?.querySelector(".tb-title") ?? bar?.querySelector(".tb-brand"))?.after(tag);
}
