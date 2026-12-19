// The arrow keys between book cards. Each card's cover link is a tab stop;
// with one focused, ← and → go to the card before or after it, ↑ and ↓ to
// the nearest card in the line above or below (the grid's lines, a
// Discover row's strip). Enter opens the popup, as a click does. At an
// edge, or where the next card is still a skeleton, the key does what it
// always did (the page scrolls, and the virtual grid draws what comes).
//
// Not in the list view (book-list.ts has its own selection), not while
// selecting books or arranging them (reorder.ts has the arrows then), and
// never in a text field: only a focused cover link takes the keys.

import { modalOpen } from "./dom.js";

const KEYS = new Set(["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"]);

/** The cards beside this one that can take focus, in order. */
function cardsOf(parent: Element): HTMLElement[] {
    return [...parent.children].filter(
        (c): c is HTMLElement => c instanceof HTMLElement && c.classList.contains("book") && c.querySelector(".book-link") !== null,
    );
}

/** The card a key leads to from card, or null when there's none that way (yet). */
function cardToward(card: HTMLElement, key: string): HTMLElement | null {
    const parent = card.parentElement;
    if (!parent) return null;
    const cards = cardsOf(parent);
    const i = cards.indexOf(card);
    if (i < 0) return null;
    if (key === "ArrowLeft") return cards[i - 1] ?? null;
    if (key === "ArrowRight") return cards[i + 1] ?? null;
    const r = card.getBoundingClientRect();
    const mid = r.left + r.width / 2;
    const down = key === "ArrowDown";
    let best: HTMLElement | null = null;
    let bestTop = 0;
    let bestDx = Infinity;
    for (const c of cards) {
        if (c === card) continue;
        const cr = c.getBoundingClientRect();
        if (down ? cr.top < r.top + r.height / 2 : cr.top > r.top - r.height / 2) continue;
        const dx = Math.abs(cr.left + cr.width / 2 - mid);
        // The nearest line first, then the nearest card in it.
        const nearer = best === null || (down ? cr.top < bestTop - 1 : cr.top > bestTop + 1);
        const sameLine = best !== null && Math.abs(cr.top - bestTop) <= 1;
        if (nearer || (sameLine && dx < bestDx)) {
            best = c;
            bestTop = cr.top;
            bestDx = dx;
        }
    }
    return best;
}

document.addEventListener("keydown", (e) => {
    if (!KEYS.has(e.key) || e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
    const link = e.target instanceof HTMLElement && e.target.matches(".book .book-link") ? e.target : null;
    if (!link || link.tabIndex < 0 || modalOpen()) return;
    const body = document.body.classList;
    if (body.contains("view-list") || body.contains("selecting") || link.closest(".reordering")) return;
    const card = link.closest<HTMLElement>(".book");
    const next = card ? cardToward(card, e.key) : null;
    const to = next?.querySelector<HTMLElement>(".book-link");
    if (!to) return;
    e.preventDefault();
    to.focus(); // scrolled into view: the grid draws around it
});
