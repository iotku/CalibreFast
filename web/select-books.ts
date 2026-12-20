// Choosing books in a grid (or the Discover page's rows): to put them on a shelf (anyone signed in), or
// to merge, edit or remove them (editors, with -allow-writes). A Ctrl+click
// on a card or a long press on one on a touch screen turns taps on cards into ticks (then Shift+click ticks every
// book from the last one ticked to this one, as in a file manager); a bar at the bottom counts them and
// offers Add to shelf (shelf-picker.ts), on a shelf's own page that the viewer may change
// Remove from shelf (shelf-remove.ts), and, for editors, Merge (the
// metadata editor's merge mode, Go: merge.go), Edit in table (the bulk
// editor, library-edit.ts), Update covers (library-covers.ts) and Remove (the confirmation, delete-books.ts). A placeholder (a book not in the library
// yet, data-placeholder) can be picked too, to merge with the library books
// that are it (Go: merge_placeholder.go); Edit and Remove leave it out. The
// choice survives scrolling: cards are marked again as they're re-rendered
// (markSelected, from app-htmx.ts).

import { showAnchoredNote } from "./anchored-note.js";
import { el, errorMessage, modalOpen } from "./dom.js";
import { deleteBooks, type BookToDelete } from "./delete-books.js";
import { addToShelf } from "./shelf-picker.js";
import { confirmShelfRemove, removeFromShelf } from "./shelf-remove.js";

const LONG_PRESS_MS = 450; // before Android opens its link menu (~500 ms)
const LONG_PRESS_SLOP_PX = 10; // a finger moving further is scrolling

const chosen = new Map<string, BookToDelete>(); // uuid -> book, in the order picked
const chosenPlaceholders = new Set<string>(); // the chosen that are placeholders
let selecting = false;
let bar: HTMLElement | null = null;
let countEl: HTMLElement | null = null;
let removeBtn: HTMLButtonElement | null = null;
let mergeBtn: HTMLAnchorElement | null = null;
let tableBtn: HTMLButtonElement | null = null;
let coversBtn: HTMLButtonElement | null = null;
let shelfBtn: HTMLButtonElement | null = null;
let unshelveBtn: HTMLButtonElement | null = null;
/** The card ticked or unticked last: where a Shift+click's range starts. */
let anchor: { index: number; card: HTMLElement } | null = null;

/** At most this many books are merged at once (Go: mergeMaxBooks). */
const MERGE_MAX = 20;
/** sessionStorage: the books to show in the bulk editor (library-edit.ts). */
export const BULK_SELECTION_KEY = "cf-bulk-selection";
/** sessionStorage: the books for the cover updater (library-covers.ts). */
const COVER_SELECTION_KEY = "cf-cover-selection";
/** At most this many books get new covers at once (Go: coverRefreshMax). */
const COVERS_MAX = 200;
/** At most this many books in one Shift+click: the pages between are fetched. */
const RANGE_MAX = 2000;

/** A card's id: a library book's uuid, or a placeholder's. */
function cardId(card: HTMLElement): string | undefined {
    return card.dataset["uuid"] ?? card.dataset["placeholder"];
}

/** Mark a freshly rendered card if it's chosen. */
export function markSelected(card: HTMLElement): void {
    const uuid = cardId(card);
    if (uuid) paint(card, chosen.has(uuid));
}

function paint(card: HTMLElement, on: boolean): void {
    card.classList.toggle("selected", on);
    if (selecting) card.setAttribute("aria-checked", String(on));
    else card.removeAttribute("aria-checked");
}

function cardsOf(grid: HTMLElement): NodeListOf<HTMLElement> {
    return grid.querySelectorAll<HTMLElement>(CARD);
}

const CARD = ".book[data-uuid], .book[data-placeholder]";

/** The chosen library books, without placeholders. */
function chosenBooks(): BookToDelete[] {
    return [...chosen.values()].filter((b) => !chosenPlaceholders.has(b.uuid));
}

function clearChosen(): void {
    chosen.clear();
    chosenPlaceholders.clear();
}

function update(): void {
    const n = chosen.size;
    const books = chosenBooks().map((b) => b.uuid);
    const nb = books.length;
    const np = chosenPlaceholders.size;
    if (countEl) countEl.textContent = n ? (np ? `${n} selected (${np} not in library)` : `${n} selected`) : "Tap books to select them";
    if (removeBtn) {
        removeBtn.disabled = nb === 0;
        removeBtn.textContent = nb ? `Remove ${nb} from library…` : "Remove from library…";
    }
    if (mergeBtn) {
        // A link, so a middle click opens the merge in a new tab. With a
        // placeholder: it and at least one library book, which replaces it.
        let title = "Make the selected books one book, with every format: pick its metadata, cover and files";
        let href = "";
        if (np > 1) title = "Merge one placeholder at a time";
        else if (nb > MERGE_MAX) title = `At most ${MERGE_MAX} books at a time`;
        else if (np === 1) {
            if (nb === 0) title = "Select the library book (or books) that is this placeholder";
            else {
                title = "The selected library books replace the placeholder: pick the metadata, cover and files";
                const q = new URLSearchParams({ ids: books.join(","), placeholder: [...chosenPlaceholders][0]! });
                href = `/book/merge?${q}`;
            }
        } else if (nb >= 2) href = `/book/merge?${new URLSearchParams({ ids: books.join(",") })}`;
        if (href) {
            mergeBtn.href = href;
            mergeBtn.removeAttribute("aria-disabled");
        } else {
            mergeBtn.removeAttribute("href");
            mergeBtn.setAttribute("aria-disabled", "true");
        }
        mergeBtn.title = title;
        mergeBtn.textContent = n >= 2 ? `Merge ${n}…` : "Merge…";
    }
    if (tableBtn) tableBtn.disabled = nb === 0;
    if (coversBtn) {
        coversBtn.disabled = nb === 0 || nb > COVERS_MAX;
        coversBtn.title = nb > COVERS_MAX ? `At most ${COVERS_MAX} books at a time` : "Look the selected books up on Hardcover and Open Library for better covers";
        coversBtn.textContent = nb ? `Update ${nb} ${nb === 1 ? "cover" : "covers"}…` : "Update covers…";
    }
    if (shelfBtn) {
        shelfBtn.disabled = nb === 0;
        shelfBtn.textContent = nb ? `Add ${nb} to shelf…` : "Add to shelf…";
    }
    // Every entry chosen is on this shelf: placeholders too.
    if (unshelveBtn) {
        unshelveBtn.disabled = n === 0;
        unshelveBtn.textContent = n ? `Remove ${n} from shelf…` : "Remove from shelf…";
    }
}

function setSelecting(grid: HTMLElement, on: boolean): void {
    selecting = on;
    document.body.classList.toggle("selecting", on);
    if (bar) bar.hidden = !on;
    if (!on) {
        clearChosen();
        anchor = null;
    }
    for (const card of cardsOf(grid)) markSelected(card);
    update();
}

export interface SelectionOptions {
    /**
     * Merge and Edit in table (default true). The Discover page leaves them
     * out: its books are a mix from all over the library, not a set to edit
     * together.
     */
    editing?: boolean;
    /**
     * Cards come and go on their own (the Discover page's rows refill and
     * shuffle): mark the new ones as they arrive. The library grid marks its
     * own (markSelected, from app-htmx.ts).
     */
    watch?: boolean;
    /**
     * The library books at grid places [from, to] (cards' data-index), for a
     * Shift+click's range: in a virtual grid most of them have no card, so
     * the grid looks them up (fetching their pages). Without it, the range
     * is the cards between, in the page's order.
     */
    range?: (from: number, to: number) => Promise<BookToDelete[]>;
}

/**
 * Offer selection on this grid once we know the viewer is signed in (and,
 * for the library's actions, may change it). The grid can be any element
 * holding cards, rows of them included: one book can be in several (the
 * Discover page), and they're ticked together.
 */
export function setupSelection(grid: HTMLElement, { editing = true, watch = false, range }: SelectionOptions = {}): void {
    let ready = false;
    let editorReady = false;
    const root = document.documentElement.dataset;

    // Merge, Edit in table and Remove: editors only, added once we know.
    const addEditorActions = (actions: HTMLElement): void => {
        if (editorReady || root["canEdit"] !== "1") return;
        editorReady = true;

        removeBtn = el("button", { type: "button", className: "btn-action btn-danger", disabled: true });
        coversBtn = el("button", { type: "button", className: "btn-action", disabled: true }, "Update covers…");
        if (editing) {
            mergeBtn = el("a", { className: "btn-action" }, "Merge…");
            mergeBtn.setAttribute("aria-disabled", "true");
            tableBtn = el("button", { type: "button", className: "btn-action", disabled: true, title: "Open the selected books in the bulk editor's table" }, "Edit in table");
            actions.append(tableBtn, coversBtn, mergeBtn, removeBtn);
            tableBtn.addEventListener("click", () => {
                try {
                    sessionStorage.setItem(BULK_SELECTION_KEY, JSON.stringify(chosenBooks().map((b) => b.uuid)));
                } catch {
                    /* no storage: the table opens with every book */
                }
                location.assign("/library/edit?selected=1");
            });
        } else actions.append(coversBtn, removeBtn);
        coversBtn.addEventListener("click", () => {
            try {
                sessionStorage.setItem(COVER_SELECTION_KEY, JSON.stringify(chosenBooks().map((b) => b.uuid)));
            } catch {
                return; // no storage: nothing to hand over
            }
            location.assign("/library/covers");
        });
        removeBtn.addEventListener("click", async () => {
            if (await deleteBooks(chosenBooks())) location.reload();
        });
        update();
    };

    let actions: HTMLElement | null = null;
    const start = (): void => {
        if (ready) {
            if (actions) addEditorActions(actions);
            return;
        }
        if (root["signedIn"] !== "1" && root["canEdit"] !== "1") return;
        ready = true;

        countEl = el("span", { className: "select-count", role: "status" });
        const clear = el("button", { type: "button", className: "btn-action" }, "Clear");
        shelfBtn = el("button", { type: "button", className: "btn-action btn-action-read", disabled: true, title: "Put the selected books on one of your shelves" }, "Add to shelf…");
        actions = el("span", { className: "select-bar-actions" }, clear, shelfBtn);
        // A shelf's own page, for whoever may change the shelf (shelves.go: ShelfBooks).
        const shelfBooks = grid.dataset["shelfBooks"];
        if (shelfBooks) {
            const btn = el("button", { type: "button", className: "btn-action", disabled: true, title: "Take the selected books off this shelf; they stay in the library" }, "Remove from shelf…");
            unshelveBtn = btn;
            actions.append(btn);
            btn.addEventListener("click", async () => {
                const picked = [...chosen.values()];
                if (!(await confirmShelfRemove(picked))) return;
                btn.disabled = true;
                try {
                    await removeFromShelf(shelfBooks, picked.map((b) => b.uuid));
                    location.reload();
                } catch (err) {
                    showAnchoredNote(`Not removed: ${errorMessage(err)}`, {
                        tone: "error",
                        action: { label: "Reload", onClick: () => location.reload() },
                    });
                    btn.disabled = false;
                }
            });
        }
        bar = el("div", { className: "select-bar", hidden: true }, countEl, actions);
        bar.setAttribute("aria-label", "Selected books");
        document.body.append(bar);

        // Clear ends selecting, as unticking the last book does: no Done.
        clear.addEventListener("click", () => setSelecting(grid, false));
        shelfBtn.addEventListener("click", async () => {
            const said = await addToShelf(chosenBooks().map((b) => b.uuid));
            if (!said) return;
            setSelecting(grid, false);
            showAnchoredNote(said, { tone: "notice", ms: 4000, replace: true }); // the bar's gone with the selection: say it where it was

        });
        addEditorActions(actions);
        // Arranging (list-edit.ts, the Discover page's Edit) has a selection bar of its own: this one
        // goes, with its selection, and none starts until it's over.
        document.addEventListener("cf:arranging", () => {
            if (selecting) setSelecting(grid, false);
        });
        const arranging = (): boolean => document.body.classList.contains("list-editing") || document.body.classList.contains("home-editing");
        if (watch) {
            new MutationObserver((records) => {
                for (const r of records)
                    for (const n of r.addedNodes) {
                        if (!(n instanceof HTMLElement)) continue;
                        if (n.matches(CARD)) markSelected(n);
                        for (const card of n.querySelectorAll<HTMLElement>(CARD)) markSelected(card);
                    }
            }).observe(grid, { childList: true, subtree: true });
        }

        const cardAt = (target: EventTarget | null): HTMLElement | null =>
            target instanceof Element ? target.closest<HTMLElement>(CARD) : null;
        const toggle = (card: HTMLElement): void => {
            const uuid = cardId(card)!;
            anchor = { index: Number(card.dataset["index"]), card };
            if (chosen.has(uuid)) {
                chosen.delete(uuid);
                chosenPlaceholders.delete(uuid);
            } else {
                if (card.dataset["placeholder"] === uuid) chosenPlaceholders.add(uuid);
                chosen.set(uuid, {
                    uuid,
                    title: card.querySelector(".book-info h2")?.textContent ?? "",
                    authors: card.querySelector(".book-author")?.textContent ?? "",
                });
            }
            if (!chosen.size) {
                setSelecting(grid, false); // the last one unticked: the bar goes
                return;
            }
            // The same book elsewhere on the page (another row) too.
            for (const c of cardsOf(grid)) if (cardId(c) === uuid) paint(c, chosen.has(uuid));
            update();
        };
        const bookOf = (card: HTMLElement): BookToDelete => ({
            uuid: cardId(card)!,
            title: card.querySelector(".book-info h2, .bl-title")?.textContent ?? "",
            authors: card.querySelector(".book-author, .bl-author")?.textContent ?? "",
        });
        // Shift+click: every book from the last card ticked to this one is
        // ticked (none unticked). The clicked card at once; the ones between
        // as the grid finds them.
        const rangeTo = async (card: HTMLElement): Promise<void> => {
            const from = anchor;
            if (!from || (!from.card.isConnected && !range)) {
                if (!chosen.has(cardId(card)!)) toggle(card);
                return;
            }
            const to = Number(card.dataset["index"]);
            anchor = { index: to, card };
            const add = (b: BookToDelete): void => {
                if (!chosen.has(b.uuid)) chosen.set(b.uuid, b);
            };
            if (!card.dataset["placeholder"]) add(bookOf(card));
            paint(card, true);
            let books: BookToDelete[] = [];
            if (range && Number.isInteger(from.index) && Number.isInteger(to)) {
                const lo = Math.min(from.index, to);
                const hi = Math.max(from.index, to);
                if (hi - lo + 1 > RANGE_MAX) {
                    update();
                    showAnchoredNote(`At most ${RANGE_MAX} books in one Shift+click`, { tone: "notice", ms: 4000, replace: true });
                    return;
                }
                if (countEl) countEl.textContent = "Selecting…";
                books = await range(lo, hi);
                if (!selecting) return; // cleared meanwhile
            } else {
                // The cards between, in the page's order (placeholders left out).
                const all = [...cardsOf(grid)];
                const a = all.indexOf(from.card);
                const b = all.indexOf(card);
                if (a >= 0 && b >= 0)
                    books = all.slice(Math.min(a, b), Math.max(a, b) + 1).filter((c) => !c.dataset["placeholder"]).map(bookOf);
            }
            for (const b of books) add(b);
            for (const c of cardsOf(grid)) markSelected(c);
            update();
        };

        // Long press (touch and pen): start selecting, with this book. The
        // click the lifted finger sends next is swallowed, so the popup
        // doesn't open (or the tick doesn't come straight off again).
        grid.classList.add("can-select"); // no iOS link preview or text selection on a long press
        let press: { timer: ReturnType<typeof setTimeout>; x: number; y: number } | null = null;
        // The click that follows a long press or a Mac's Ctrl+click, on the
        // same card: a click on another one is a pick of its own.
        let swallowClickUntil = 0;
        let swallowCard: HTMLElement | null = null;
        const cancelPress = (): void => {
            if (press) clearTimeout(press.timer);
            press = null;
        };
        grid.addEventListener("pointerdown", (e) => {
            cancelPress();
            if (e.pointerType === "mouse" || !e.isPrimary) return;
            const card = cardAt(e.target);
            if (!card || arranging()) return;
            press = {
                x: e.clientX,
                y: e.clientY,
                timer: setTimeout(() => {
                    press = null;
                    swallowClickUntil = Date.now() + 1500;
                    swallowCard = card;
                    if (!selecting) setSelecting(grid, true);
                    toggle(card);
                    navigator.vibrate?.(15);
                }, LONG_PRESS_MS),
            };
        });
        grid.addEventListener("pointermove", (e) => {
            if (press && Math.hypot(e.clientX - press.x, e.clientY - press.y) > LONG_PRESS_SLOP_PX) cancelPress();
        });
        for (const type of ["pointerup", "pointercancel", "pointerleave"]) grid.addEventListener(type, cancelPress);
        window.addEventListener("scroll", cancelPress, { passive: true });
        // Android's long-press menu for the link.
        grid.addEventListener("contextmenu", (e) => {
            if (Date.now() < swallowClickUntil || (press && cardAt(e.target))) e.preventDefault();
        });

        // Ctrl+click (a mouse's long press): start selecting, with this book.
        // On a Mac, Ctrl+click is a right click: it comes as contextmenu,
        // and no click follows.
        const ctrlPick = (card: HTMLElement): void => {
            if (arranging()) return;
            if (!selecting) setSelecting(grid, true);
            toggle(card);
        };
        grid.addEventListener("contextmenu", (e) => {
            const card = cardAt(e.target);
            if (!card || !e.ctrlKey) return;
            e.preventDefault();
            swallowClickUntil = Date.now() + 500;
            swallowCard = card;
            ctrlPick(card);
        });

        // Capture, so the card's own link (the book popup) never sees it.
        grid.addEventListener(
            "click",
            (e) => {
                const card = cardAt(e.target);
                if (card && card === swallowCard && Date.now() < swallowClickUntil) {
                    swallowClickUntil = 0;
                    swallowCard = null;
                    e.preventDefault();
                    e.stopPropagation();
                    return;
                }
                if (card && e.ctrlKey && !selecting) {
                    e.preventDefault(); // not a new tab
                    e.stopPropagation();
                    ctrlPick(card);
                    return;
                }
                if (!selecting || !card) return;
                e.preventDefault();
                e.stopPropagation();
                if (e.shiftKey) void rangeTo(card);
                else toggle(card);
            },
            true,
        );
        // Shift+press while selecting: not a text selection from the last click to here.
        grid.addEventListener("mousedown", (e) => {
            if (selecting && e.shiftKey && e.button === 0 && cardAt(e.target)) e.preventDefault();
        });
        document.addEventListener("keydown", (e) => {
            if (e.key === "Escape" && selecting && !modalOpen()) setSelecting(grid, false);
        });
        update();
    };
    start();
    document.addEventListener("cf:me", start); // nav.ts, once /api/me answers
}
