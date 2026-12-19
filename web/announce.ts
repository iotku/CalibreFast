// What screen readers hear about a change that has no focus move of its own:
// a mark shown at once (status, Saved, favorite, rating, shelves), the same
// mark put back when the server refuses it (anchored-note.ts), a row moved
// in Edit mode (reorder.ts). One polite region for the page, and one in each
// open modal: while the book popup (aria-modal) or a modal <dialog> is open,
// screen readers ignore everything outside it, a live region included.
//
// Text only: set with textContent, never parsed.

import { el } from "./dom.js";

const regions = new WeakMap<Element, { polite: HTMLElement; assertive: HTMLElement }>();

/** The open modal, innermost first: a live region outside it isn't heard. */
function host(): Element {
    const open = [...document.querySelectorAll("dialog[open], .modal-overlay.open")].filter((d) => d.tagName !== "DIALOG" || d.matches(":modal"));
    return open.at(-1) ?? document.body;
}

function region(where: Element, assertive: boolean): HTMLElement {
    let r = regions.get(where);
    if (!r || !r.polite.isConnected || !r.assertive.isConnected) {
        const make = (live: "polite" | "assertive"): HTMLElement => {
            const e = el("div", { className: "sr-only" });
            e.setAttribute("aria-live", live);
            e.setAttribute("aria-atomic", "true");
            if (live === "polite") e.setAttribute("role", "status");
            e.setAttribute("data-announce", live);
            return e;
        };
        r = { polite: make("polite"), assertive: make("assertive") };
        where.append(r.polite, r.assertive);
        regions.set(where, r);
    }
    return assertive ? r.assertive : r.polite;
}

/**
 * Make the live regions in where now, before anything is said: a region
 * added and filled in the same moment is often not read. The book popup
 * calls it as it opens (modal.ts).
 */
export function prepareAnnouncer(where: Element): void {
    region(where, false);
}

/**
 * Say text once. Polite by default (after what's being read now);
 * assertive only for the moment-to-moment feedback of a drag by keyboard.
 */
export function announce(text: string, opts: { assertive?: boolean } = {}): void {
    const where = host();
    const fresh = !regions.get(where)?.polite.isConnected;
    const r = region(where, !!opts.assertive);
    // A new node each time, so the same words twice are read twice; a
    // region just made gets its words a frame later, once it's in the tree.
    const say = (): void => r.replaceChildren(el("span", {}, text));
    if (fresh) requestAnimationFrame(say);
    else say();
}

