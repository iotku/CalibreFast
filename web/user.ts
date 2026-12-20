/**
 * The per-user controls under a book's read/download buttons (favorite,
 * reading status, shelves). The server renders them (/book/me/<uuid>); this
 * file loads them into each book page's .book-user-actions and wires up
 * clicks.
 *
 * In the book modal they're fetched as soon as the modal starts loading the
 * book, so they arrive with it rather than a round trip after it. Not on
 * hover: the grid's marks (reading.ts) already say what the cover buttons
 * need. Each time the controls load, what they show is reported
 * ("cf:book-state") so the grid can check its marks against the server;
 * changes saved here are reported too ("cf:status"), for the grid to apply.
 *
 * A slow or missing server doesn't hold them up: if they haven't arrived
 * shortly, the favorite and status controls are built here from the marks
 * kept on this device (reading.ts), and replaced by the server's once they
 * come (shelves need the server). Favorite and status changes are noted
 * and sent now or once the server answers (pending-marks.ts, send-pending.ts),
 * and laid over whatever the server renders until it has them.
 */

import { startBookSync } from "./book-sync.js";
import { api, el, errorMessage, icon, lineIcon } from "./dom.js";
import { serverHtml } from "./trusted.js";
import { fitTagRows } from "./tag-row.js";
import { deleteBooks } from "./delete-books.js";
import { wireHardcoverBook } from "./hardcover-book.js";
import "./book-files.js"; // the book page's Files row (admins)
import "./series-shelf.js"; // a series on shelves: the series popup's and the series page's (via app-htmx.ts)
import "./offline-control.js"; // "On this device" and keeping the book (book.html)
import "./read-link.js"; // the cover opens the format last read (book.html)
import "./placeholder-save.js"; // Save in a placeholder's popup (placeholder.html)
import "./report-dialog.js"; // "Report a problem" (book.html)
import { ICONS, applyChange, cachedMarks, changeWaits, saveMarks, statusOf, type BookChange, type BookState } from "./reading.js";
import { lastKnownUser } from "./local-keys.js";
import { MARK_REFUSED, STATUS_OPTIONS, noteMark, refusalReason, statusName, pendingMark, refusalMessage, type MarkRefusal } from "./pending-marks.js";
import { sendPending } from "./send-pending.js";
import { onServerBack } from "./server-watch.js";
import { mountStarRating } from "./rating.js";
import { announce } from "./announce.js";
import { showAnchoredNote } from "./anchored-note.js";

const PREFETCH_TTL_MS = 30_000; // like the book page's own max-age
const prefetched = new Map<string, { html: Promise<string | null>; expires: number }>();

function fetchControls(uuid: string): Promise<string | null> {
    return fetch(`/book/me/${encodeURIComponent(uuid)}`, { credentials: "same-origin" })
        .then((res) => (res.ok ? res.text() : null))
        .catch(() => null); // offline: the throbber stays
}

/** Start fetching a book's controls, for the next time they're shown. */
export function prefetchControls(uuid: string): void {
    const now = Date.now();
    for (const [k, v] of prefetched) if (v.expires <= now) prefetched.delete(k);
    if (prefetched.has(uuid)) return;
    prefetched.set(uuid, { html: fetchControls(uuid), expires: now + PREFETCH_TTL_MS });
}

/** A prefetch this young is kept by forgetControls: nothing can have changed yet. */
const FRESH_MS = 5_000;

/**
 * Forget a prefetch of a book's controls (its state may have changed
 * elsewhere: back to the book after reading it). Not one just made: a
 * click on a book link reaches the popup the way Back does (modal.ts), and
 * the row's hover had just fetched them (book-list.ts).
 */
export function forgetControls(uuid: string): void {
    const hit = prefetched.get(uuid);
    if (hit && hit.expires - PREFETCH_TTL_MS < Date.now() - FRESH_MS) prefetched.delete(uuid);
}

/** How long the server's controls are waited for before the ones built here show. */
const LOCAL_AFTER_MS = 300;

/** (Re)load the controls into their container. A prefetch is used once; fresh skips it. */
async function loadControls(container: HTMLElement, fresh = false): Promise<void> {
    const uuid = container.dataset["uuid"] ?? "";
    const hit = prefetched.get(uuid);
    prefetched.delete(uuid);
    const answer = !fresh && hit && hit.expires > Date.now() ? hit.html : fetchControls(uuid);
    const timer = setTimeout(() => showLocal(container, uuid), LOCAL_AFTER_MS);
    const html = await answer;
    clearTimeout(timer);
    if (!container.isConnected) return;
    if (html === null) {
        showLocal(container, uuid); // offline: what this device knows
        return;
    }
    serverHtml(container, html); // html/template output from our server
    pointSignInHere(container);
    placeShelves(container);
    const controls = container.querySelector<HTMLElement>(".book-user-controls");
    if (controls) applyPending(controls, uuid);
    paintFormatProgress(container);
    reportState(container, uuid);
}

/**
 * Signed out, the controls are a Sign in link. The server points it at the
 * book's own page; send it back to where the book is shown instead: the
 * grid or list with its #book/<uuid> popup, or the pane. Again on click, as
 * the page may have moved on since the controls loaded.
 */
function pointSignInHere(root: ParentNode): void {
    const next = encodeURIComponent(location.pathname + location.search + location.hash);
    for (const a of root.querySelectorAll<HTMLAnchorElement>("a.user-signin-hint")) a.href = `/login?next=${next}`;
}
document.addEventListener("click", (e) => {
    const a = (e.target as Element | null)?.closest?.("a.user-signin-hint");
    if (a?.parentElement) pointSignInHere(a.parentElement);
}, true);

/**
 * The book page, the popup and the list view's pane keep the shelves with
 * the tags, away from the controls: they move into the page's slot.
 * bind() keeps hold of them wherever they are.
 */
function placeShelves(container: HTMLElement): void {
    const slot = container.closest(".book-page")?.querySelector<HTMLElement>(".book-shelves-slot");
    if (!slot) return;
    const shelves = container.querySelector<HTMLElement>(".book-user-controls .book-shelves");
    if (shelves) slot.replaceChildren(shelves);
    else slot.replaceChildren();
}

/** Past this many shelves, the menu gets a box to find one by name. */
const SHELF_FILTER_MIN = 9;
/** Phones: the menu is a sheet along the bottom (user-controls.css), not placed by script. */
const SHEET = window.matchMedia("(max-width: 640px)");

/**
 * "+ Add" and its checklist: a popover (in the top layer, so the popup's
 * and the pane's boxes can't clip it, and it never moves them), placed by
 * the chip: under it, or over it when there's more room there, and kept
 * on screen. It follows the chip while what holds it scrolls.
 */
function wireShelfMenu(edit: HTMLButtonElement, menu: HTMLElement): void {
    edit.popoverTargetElement = menu;
    edit.popoverTargetAction = "toggle";

    const labels = [...menu.querySelectorAll<HTMLLabelElement>("label.book-shelf")];
    let find: HTMLInputElement | null = null;
    if (labels.length >= SHELF_FILTER_MIN) {
        find = el("input", { type: "search", className: "shelf-menu-find", placeholder: "Find a shelf…", autocomplete: "off" });
        find.setAttribute("aria-label", "Find a shelf");
        const box = find;
        box.addEventListener("input", () => {
            const q = box.value.trim().toLowerCase();
            for (const l of labels) {
                const name = l.querySelector<HTMLInputElement>("input[data-shelf]")?.dataset["name"] ?? l.textContent ?? "";
                l.hidden = q !== "" && !name.toLowerCase().includes(q);
            }
        });
        (menu.querySelector(".shelf-menu-list") ?? menu.firstChild)?.before(box);
    }
    wireSheetHead(menu);

    let frame = 0;
    const place = (): void => {
        frame = 0;
        if (SHEET.matches || !menu.matches(":popover-open")) {
            menu.style.removeProperty("top");
            menu.style.removeProperty("left");
            menu.style.removeProperty("max-height");
            return;
        }
        if (!edit.isConnected || edit.getClientRects().length === 0) {
            menu.hidePopover();
            return;
        }
        const gap = 6;
        const edge = 8;
        const r = edit.getBoundingClientRect();
        const below = window.innerHeight - r.bottom - gap - edge;
        const above = r.top - gap - edge;
        const cap = 24 * parseFloat(getComputedStyle(document.documentElement).fontSize);
        menu.style.maxHeight = `${Math.round(Math.min(cap, Math.max(below, above)))}px`;
        const h = menu.offsetHeight;
        const w = menu.offsetWidth;
        const top = below >= h || below >= above ? r.bottom + gap : r.top - gap - h;
        const left = Math.min(Math.max(edge, r.left), window.innerWidth - w - edge);
        menu.style.top = `${Math.round(top)}px`;
        menu.style.left = `${Math.round(Math.max(edge, left))}px`;
    };
    const queue = (): void => {
        if (!frame) frame = requestAnimationFrame(place);
    };
    // Not drawn where the browser first puts a popover (the middle of the
    // screen) before it's placed.
    menu.addEventListener("beforetoggle", (e) => {
        if ((e as ToggleEvent).newState === "open" && !SHEET.matches) menu.style.visibility = "hidden";
    });
    menu.addEventListener("toggle", (e) => {
        const open = (e as ToggleEvent).newState === "open";
        if (open) {
            place();
            menu.style.removeProperty("visibility");
            window.addEventListener("resize", queue);
            document.addEventListener("scroll", queue, { capture: true, passive: true });
            menu.style.removeProperty("transform");
            // A phone's keyboard comes up only when asked for: not for the find box.
            const first = menu.querySelector<HTMLInputElement>(".shelf-menu-list input:not(:disabled)");
            (SHEET.matches ? first : (find ?? first))?.focus();
        } else {
            window.removeEventListener("resize", queue);
            document.removeEventListener("scroll", queue, { capture: true });
            if (find && find.value) {
                find.value = "";
                labels.forEach((l) => (l.hidden = false));
            }
        }
    });
    // Escape closes the menu only, not the book's popup (modal.ts), and a
    // swipe in it doesn't step to another book.
    menu.addEventListener("keydown", (e) => {
        if (e.key === "Escape") e.stopPropagation();
        if (e.key === "ArrowLeft" || e.key === "ArrowRight") e.stopPropagation();
    });
    for (const type of ["touchstart", "touchmove", "touchend"] as const) {
        menu.addEventListener(type, (e) => e.stopPropagation(), { passive: true });
    }
}

/** How far down a drag on the sheet's head closes it (px), or how fast (px/ms). */
const SHEET_CLOSE_PX = 80;
const SHEET_CLOSE_SPEED = 0.5;

/**
 * The phone sheet's head (user-controls.css shows it only there): a grab
 * handle and ✕. Dragging the head down moves the sheet with the finger;
 * let go far enough (or flicked) and it closes, otherwise it goes back.
 */
function wireSheetHead(menu: HTMLElement): void {
    const close = el("button", { type: "button", className: "shelf-menu-close", title: "Close" });
    close.setAttribute("aria-label", "Close shelves");
    close.append(icon(lineIcon(18, 2.25), "M6 6l12 12M18 6L6 18"));
    close.popoverTargetElement = menu;
    close.popoverTargetAction = "hide";
    const grip = el("span", { className: "shelf-menu-grip" });
    grip.setAttribute("aria-hidden", "true");
    const head = el("div", { className: "shelf-menu-head" }, grip, el("span", { className: "shelf-menu-title", textContent: "Shelves" }), close);
    menu.prepend(head);

    let start: { y: number; t: number; id: number } | null = null;
    let dy = 0;
    head.addEventListener("pointerdown", (e) => {
        if (!SHEET.matches || e.button !== 0 || (e.target instanceof Element && e.target.closest("button"))) return;
        start = { y: e.clientY, t: e.timeStamp, id: e.pointerId };
        dy = 0;
        head.setPointerCapture(e.pointerId);
        menu.classList.add("is-dragging");
    });
    head.addEventListener("pointermove", (e) => {
        if (!start || e.pointerId !== start.id) return;
        dy = Math.max(0, e.clientY - start.y);
        menu.style.transform = `translateY(${dy}px)`;
    });
    // Let go (or the browser took the pointer: a cancel has no position,
    // so it goes by the last move).
    const end = (e: PointerEvent): void => {
        if (!start || e.pointerId !== start.id) return;
        if (e.type === "pointerup") dy = Math.max(0, e.clientY - start.y);
        const speed = dy / Math.max(1, e.timeStamp - start.t);
        start = null;
        menu.classList.remove("is-dragging");
        if (dy > SHEET_CLOSE_PX || (dy > 20 && speed > SHEET_CLOSE_SPEED)) menu.hidePopover();
        else menu.style.removeProperty("transform");
    };
    head.addEventListener("pointerup", end);
    head.addEventListener("pointercancel", end);
    head.addEventListener("dragstart", (e) => e.preventDefault()); // a mouse drag moves the sheet, not the title's text
}

/**
 * How far through each format the user is (the controls carry it, one
 * span per format opened): a bar along the bottom of that format's Read
 * button, and its percentage in the button's name.
 */
function paintFormatProgress(container: HTMLElement): void {
    const page = container.closest(".book-page");
    if (!page) return;
    const read = new Map<string, number>();
    for (const s of container.querySelectorAll<HTMLElement>(".book-format-progress")) {
        const format = s.dataset["format"];
        const pct = Number(s.dataset["percent"]);
        if (format && Number.isFinite(pct)) read.set(format, Math.min(100, Math.max(0, pct)));
    }
    for (const btn of page.querySelectorAll<HTMLElement>(".book-actions .btn-action-read[data-format]")) {
        const format = btn.dataset["format"] ?? "";
        const pct = read.get(format);
        btn.classList.toggle("has-progress", pct !== undefined);
        if (pct === undefined) {
            btn.style.removeProperty("--progress");
            btn.setAttribute("aria-label", `Read ${format}`);
            btn.title = `Read ${format}`;
            continue;
        }
        btn.style.setProperty("--progress", `${pct}%`);
        btn.setAttribute("aria-label", `Read ${format}, ${pct}% read`);
        btn.title = `Read ${format} · ${pct}% read`;
    }
}

/**
 * The favorite and status controls as this device knows them (cached marks,
 * with what waits laid over), while the server's are slow or can't come.
 * Same markup as book-user-actions.html, so bind() wires them up the same.
 * Only when the marks say someone is signed in and nothing is showing yet.
 */
function showLocal(container: HTMLElement, uuid: string): void {
    const m = cachedMarks();
    if (!container.isConnected || !m.signedIn || container.querySelector(".book-user-controls")) return;
    const fav = m.favorites.has(uuid);
    const status = statusOf(m, uuid);
    const star = el("button", { type: "button", className: `btn-action btn-favorite${fav ? " is-favorite" : ""}` });
    paintStar(star, fav);
    const select = el("select", { className: "book-status", title: "Reading status" });
    select.setAttribute("aria-label", "Reading status");
    for (const [value, label] of STATUS_OPTIONS) {
        select.append(el("option", { value, textContent: label, selected: value === status }));
    }
    const read = m.reading.get(uuid);
    const progress = status === "reading" && read != null ? `${Math.round(read * 100)}% read` : "";
    const note = el("span", { className: "book-status-note", role: "status", textContent: progress });
    note.dataset["progress"] = progress;
    // This device doesn't keep ratings: the row waits for the server, as shelves do.
    const rating = el(
        "div",
        { className: "book-my-rating-row" },
        el("span", { className: "book-my-rating-label", textContent: "Your rating" }),
        el("span", { className: "book-my-rating-wait", textContent: "shows once the server answers" }),
    );
    const shelves = el(
        "div",
        { className: "book-shelves" },
        el("p", { className: "book-shelves-wait", textContent: "Shelves show once the server answers." }),
    );
    const controls = el(
        "div",
        { className: "book-user-controls" },
        el("div", { className: "book-user-row" }, star, el("div", { className: "book-status-split" }, el("button", { type: "button", className: "btn-action btn-want" }), select)),
        note,
        rating,
        shelves,
    );
    controls.dataset["uuid"] = uuid;
    controls.dataset["local"] = "1";
    container.replaceChildren(controls);
    placeShelves(container);
}

/** Paint the favorite button. */
function paintStar(star: HTMLButtonElement, on: boolean): void {
    star.setAttribute("aria-pressed", String(on));
    star.classList.toggle("is-favorite", on);
    star.textContent = `${on ? "★" : "☆"} Favorite`;
    star.title = on ? "Remove from favorites" : "Add to favorites";
}

/**
 * Show a rating (half stars; 0: none) set from elsewhere: the server's
 * answer, or a change still waiting. The picker redraws on "input"; bind()
 * tells it from the user's own by data-shown, which this keeps in step.
 */
function setRating(controls: HTMLElement, rating: number): void {
    const input = controls.querySelector<HTMLInputElement>(".book-my-rating-value");
    if (!input) return;
    const v = rating > 0 && rating <= 10 ? String(rating) : "";
    input.dataset["shown"] = v;
    if (input.value === v) return;
    input.value = v;
    input.dispatchEvent(new Event("input"));
}

/** Lay the changes the server doesn't have yet over its controls (before bind() reads them). */
function applyPending(controls: HTMLElement, uuid: string): void {
    const p = pendingMark(lastKnownUser(), uuid);
    if (!p) return;
    const star = controls.querySelector<HTMLButtonElement>(".btn-favorite");
    if (star && p.favorite !== undefined) paintStar(star, p.favorite);
    if (p.rating !== undefined) setRating(controls, p.rating);
    const select = controls.querySelector<HTMLSelectElement>(".book-status");
    if (select && p.status !== undefined) {
        select.value = p.status;
        const note = controls.querySelector<HTMLElement>(".book-status-note");
        if (note) note.textContent = note.dataset["progress"] ?? "";
    }
}

// A change the server took, or turned down for a later one made elsewhere
// (pending-marks.ts), or made on a cover: shown controls follow, unless a
// newer change to that field still waits here.
document.addEventListener("cf:status", (e) => {
    const c = (e as CustomEvent<BookChange>).detail;
    const user = lastKnownUser();
    for (const controls of document.querySelectorAll<HTMLElement>(".book-user-controls")) {
        if (controls.dataset["uuid"] !== c.uuid) continue;
        const star = controls.querySelector<HTMLButtonElement>(".btn-favorite");
        if (star && c.favorite !== undefined && !changeWaits(user, c.uuid, "favorite")) paintStar(star, c.favorite);
        const select = controls.querySelector<HTMLSelectElement>(".book-status");
        if (select && c.status !== undefined && !changeWaits(user, c.uuid, "status")) {
            select.value = c.status;
            select.dataset["shown"] = c.status;
            const btn = controls.querySelector<HTMLButtonElement>(".btn-want");
            if (btn) paintWant(btn, c.status);
        }
        if (c.rating !== undefined && !changeWaits(user, c.uuid, "rating")) setRating(controls, c.rating);
    }
});

/**
 * The line under the status: where the user is in the book, or why a
 * change was refused (until the next change). reset: a status was chosen
 * here, so it's no longer one "set by the reader" either.
 */
function showNote(controls: HTMLElement, refusal = "", reset = false): void {
    const note = controls.querySelector<HTMLElement>(".book-status-note");
    if (!note || (!refusal && !reset && !note.classList.contains("is-error"))) return;
    note.classList.toggle("is-error", refusal !== "");
    note.textContent = refusal || (note.dataset["progress"] ?? ""); // set here, not by the reader
}

// A change the server refused for good (pending-marks.ts) is already put
// back ("cf:status", above); the book's controls say why, under the status.
// With none shown for the book, the top bar says it (nav.ts). The marks
// kept on this device (a cover button or Save changed them at once) go
// back too, for pages without a grid of their own to keep them.
document.addEventListener(MARK_REFUSED, (e) => {
    const r = (e as CustomEvent<MarkRefusal>).detail;
    if (r.was !== undefined && r.field !== "rating") {
        const marks = cachedMarks();
        if (marks.user && applyChange(marks, { uuid: r.uuid, [r.field]: r.was } as BookChange)) saveMarks(marks);
    }
    let said = false;
    for (const controls of document.querySelectorAll<HTMLElement>(".book-user-controls")) {
        if (controls.dataset["uuid"] !== r.uuid) continue;
        const words = refusalMessage(r, "this book");
        showNote(controls, words);
        // Heard once, when the controls are on screen (otherwise the top
        // bar's note says it, nav.ts). The box is display: contents.
        if (!said && [...controls.children].some((p) => p.getClientRects().length > 0)) {
            said = true;
            announce(words);
        }
    }
});

// The server answers again: controls built here give way to its own (shelves too).
onServerBack(() => {
    for (const c of document.querySelectorAll<HTMLElement>(".book-user-controls[data-local]")) {
        const container = c.closest<HTMLElement>(".book-user-actions");
        if (container) void loadControls(container, true);
    }
});

/** Tell the grid what the server says about the book, as the controls just loaded show it. */
function reportState(container: HTMLElement, uuid: string): void {
    const controls = container.querySelector<HTMLElement>(".book-user-controls");
    if (!controls) return;
    const star = controls.querySelector(".btn-favorite");
    const detail: BookState = {
        uuid,
        signedIn: star !== null,
        favorite: star?.getAttribute("aria-pressed") === "true",
        status: controls.querySelector<HTMLSelectElement>(".book-status")?.value ?? "",
    };
    document.dispatchEvent(new CustomEvent<BookState>("cf:book-state", { detail }));
}

/** Tell the grid about a change saved here, for it to apply to its marks. */
function reportChange(change: BookChange): void {
    document.dispatchEvent(new CustomEvent<BookChange>("cf:status", { detail: change }));
}

/** The Save button's look for a status that isn't Saved or none. */
const STATUS_LOOK: Record<string, [() => SVGSVGElement, string]> = {
    reading: [ICONS.read, "Reading"],
    paused: [ICONS.paused, "Paused"],
    finished: [ICONS.done, "Finished"],
    dropped: [ICONS.dropped, "Dropped"],
};

/** Paint the Save button for a status ("wanted" is shown as Saved). */
function paintWant(btn: HTMLButtonElement, status: string): void {
    const toggle = status === "" || status === "wanted";
    const on = status === "wanted";
    const look = STATUS_LOOK[status];
    const icon = look ? look[0] : on ? ICONS.wanted : ICONS.want;
    const label = look ? look[1] : on ? "Saved" : "Save";
    btn.replaceChildren(icon(), el("span", {}, label));
    btn.classList.toggle("is-on", status !== "");
    if (toggle) btn.setAttribute("aria-pressed", String(on));
    else btn.removeAttribute("aria-pressed");
    btn.title = on ? "Remove from Saved" : toggle ? "Save for later" : "Change reading status";
}

function bind(controls: HTMLElement): void {
    if (controls.dataset["bound"]) return;
    controls.dataset["bound"] = "1";
    const uuid = controls.dataset["uuid"] ?? "";
    const container = controls.closest<HTMLElement>(".book-user-actions");

    // Changes show at once and are noted, then sent (pending-marks.ts). Once
    // the server has one it says so ("cf:status"); one still waiting (slow,
    // or no server) is told to the grid here, for its marks.
    const user = lastKnownUser();
    const sendNoted = async (change: BookChange, field: "favorite" | "status" | "rating"): Promise<void> => {
        if (!user) return;
        await sendPending(user);
        if (changeWaits(user, uuid, field)) reportChange(change);
    };

    const star = controls.querySelector<HTMLButtonElement>(".btn-favorite");
    star?.addEventListener("click", () => {
        if (!user) return;
        const want = star.getAttribute("aria-pressed") !== "true";
        paintStar(star, want);
        announce(want ? "Added to favorites" : "Removed from favorites");
        showNote(controls);
        noteMark(user, uuid, { favorite: want }, { favorite: !want });
        void sendNoted({ uuid, favorite: want }, "favorite");
    });

    const status = controls.querySelector<HTMLSelectElement>(".book-status");
    const want = controls.querySelector<HTMLButtonElement>(".btn-want");
    if (want && status) paintWant(want, status.value);
    if (status) status.dataset["shown"] = status.value; // what it showed before a change: put back if refused
    let hcRefresh: (() => void) | null = null; // set below, once the Hardcover controls are wired
    const save = async (value: string): Promise<void> => {
        if (!status || !user) return;
        const was = status.dataset["shown"] ?? "";
        status.value = value;
        status.dataset["shown"] = value;
        if (want) paintWant(want, value);
        announce(value === "" ? (was === "wanted" ? "Removed from Saved" : "Status cleared") : value === "wanted" ? "Saved" : `Status: ${statusName(value)}`);
        showNote(controls, "", true);
        noteMark(user, uuid, { status: value }, { status: was });
        await sendNoted({ uuid, status: value }, "status");
        if (hcRefresh) setTimeout(hcRefresh, 3000); // a shared book is sent to Hardcover
    };
    status?.addEventListener("change", () => void save(status.value));
    // Like the cover's button: toggles Saved for a book not started.
    // Once reading or finished it shows that, and opens the menu.
    want?.addEventListener("click", () => {
        if (!status) return;
        if (status.value === "" || status.value === "wanted") {
            void save(status.value === "wanted" ? "" : "wanted");
            return;
        }
        try {
            status.showPicker();
        } catch {
            status.focus(); // no showPicker for selects (older Safari)
        }
    });

    // The user's own rating: half stars, kept only here (user_rating.go),
    // and sent to Hardcover with a shared book's status. Shown at once,
    // noted and sent like a status; a click on the rating shown clears it.
    const ratingBox = controls.querySelector<HTMLElement>(".book-my-rating");
    const ratingInput = controls.querySelector<HTMLInputElement>(".book-my-rating-value");
    if (ratingBox && ratingInput) {
        ratingInput.dataset["shown"] = ratingInput.value;
        mountStarRating(ratingBox, ratingInput);
        ratingBox.setAttribute("aria-label", "Your rating");
        ratingInput.addEventListener("input", () => {
            if (!user || ratingInput.value === ratingInput.dataset["shown"]) return; // set from elsewhere (setRating)
            const was = Number(ratingInput.dataset["shown"]) || 0;
            ratingInput.dataset["shown"] = ratingInput.value;
            const rating = Number(ratingInput.value) || 0;
            showNote(controls);
            noteMark(user, uuid, { rating }, { rating: was });
            void sendNoted({ uuid, rating }, "rating").then(() => {
                if (hcRefresh) setTimeout(hcRefresh, 3000); // a shared book is sent to Hardcover
            });
        });
    }

    // Sync to Hardcover: this book is sent to the user's Hardcover account
    // only once they tick it; how it stands, and choosing the right book.
    hcRefresh = wireHardcoverBook(controls, uuid);

    // Shelves: the ones it's on, as links (shelf names are data: text
    // only), and "+ Add" opening the checklist as a popover by it.
    // In the controls, or already moved to the page's slot (placeShelves).
    const shelves =
        controls.querySelector<HTMLElement>(".book-shelves") ??
        controls.closest(".book-page")?.querySelector<HTMLElement>(".book-shelves-slot > .book-shelves") ??
        controls;
    const on = shelves.querySelector<HTMLElement>(".book-shelves-on");
    const paintPills = (): void => {
        if (!on) return;
        const boxes = [...shelves.querySelectorAll<HTMLInputElement>("input[data-shelf]:checked")];
        const pills = boxes.map((b) => {
            const id = b.dataset["shelf"] ?? "";
            const a = el("a", { href: `/shelf/${encodeURIComponent(id)}`, className: "pill book-shelf-pill", textContent: b.dataset["name"] ?? "" });
            a.dataset["shelfPill"] = id;
            return a;
        });
        const none = el("span", { className: "book-shelves-none", textContent: "Not on a shelf", hidden: pills.length > 0 });
        on.replaceChildren(...pills, none);
    };
    const edit = shelves.querySelector<HTMLButtonElement>(".book-shelves-edit");
    const list = shelves.querySelector<HTMLElement>(".book-shelves-list");
    if (edit && list) wireShelfMenu(edit, list);
    // Shown at once; put back, and said why, if the server won't.
    shelves.querySelectorAll<HTMLInputElement>("input[data-shelf]").forEach((box) =>
        box.addEventListener("change", async () => {
            const adding = box.checked;
            const name = box.dataset["name"] ?? "the shelf";
            paintPills();
            announce(adding ? `Added to ${name}` : `Removed from ${name}`);
            try {
                await api(adding ? "PUT" : "DELETE", `/api/shelves/${box.dataset["shelf"]}/books/${uuid}`);
            } catch (err) {
                box.checked = !adding;
                paintPills();
                const why = err instanceof TypeError ? "the server can't be reached" : refusalReason(err);
                showAnchoredNote(`${adding ? `Couldn't add this book to ${name}` : `Couldn't take this book off ${name}`}${why ? `: ${why}.` : "."}`, {
                    anchor: () => (box.isConnected && box.getClientRects().length ? box : edit),
                });
            }
        }),
    );

    // Create a personal shelf with this book on it.
    const input = shelves.querySelector<HTMLInputElement>(".book-shelf-new");
    const create = async (): Promise<void> => {
        if (!input || !container) return;
        const name = input.value.trim();
        if (!name) return;
        try {
            const shelf = await api<{ id: number }>("POST", "/api/shelves", { name });
            await api("PUT", `/api/shelves/${shelf.id}/books/${uuid}`);
            await loadControls(container, true);
            // The menu again (the new controls' own), with the new shelf
            // ticked: through its chip, so Escape takes focus back there.
            const page = container.closest(".book-page") ?? container;
            page.querySelector<HTMLButtonElement>(".book-shelves-edit")?.click();
        } catch (err) {
            input.setCustomValidity(errorMessage(err));
            input.reportValidity();
        }
    };
    shelves.querySelector(".book-shelf-add")?.addEventListener("click", create);
    input?.addEventListener("input", () => input.setCustomValidity(""));
    input?.addEventListener("keydown", (e) => {
        if (e.key === "Enter") {
            e.preventDefault();
            void create();
        }
    });
}

function scan(root: Node): void {
    if (!(root instanceof HTMLElement)) return;
    fitTagRows(root); // the book page's tags: a row or two, the rest behind "+N more"
    // Controls that arrived.
    if (root.matches(".book-user-controls")) bind(root);
    root.querySelectorAll<HTMLElement>(".book-user-controls").forEach(bind);
    // Book pages that arrived: load their controls.
    const containers = root.matches(".book-user-actions") ? [root] : [...root.querySelectorAll<HTMLElement>(".book-user-actions")];
    for (const c of containers) {
        if (c.dataset["loading"]) continue;
        c.dataset["loading"] = "1";
        c.dataset["expect"] = expected(c.dataset["uuid"] ?? "");
        void loadControls(c);
    }
}

/**
 * What the controls will most likely show, from the grid's cached marks
 * (reading.ts): the sign-in hint, or the buttons and Shelves, with a
 * progress note under the cover for a book being read from a known place. The
 * placeholders in book.html take that much room until they arrive. A guess
 * that's wrong only costs the shift there'd have been anyway.
 */
function expected(uuid: string): string {
    const m = cachedMarks();
    if (!m.signedIn) return "out";
    return m.reading.get(uuid) != null ? "in note" : "in"; // a position: "Page 5 of 25 · synced …"
}

/* "+N more" on a book's tags and authors: shows the rest, for good. */
document.addEventListener("click", (e) => {
    const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>(".more-toggle") : null;
    const list = btn?.closest(".more-list");
    if (!btn || !list) return;
    list.classList.add("show-all");
    btn.setAttribute("aria-expanded", "true");
});

new MutationObserver((records) => {
    for (const r of records) for (const n of r.addedNodes) scan(n);
}).observe(document.documentElement, { childList: true, subtree: true });

/**
 * Coming back to a book page or popup that's still showing (Back from the
 * reader restores the page as it was; another tab was in front): what was
 * read meanwhile changed its status and progress, so load the controls
 * again, fresh.
 */
const REFRESH_AFTER_MS = 5_000; // hidden at least this long
let hiddenAt = 0;
function refreshShownControls(): void {
    prefetched.clear();
    for (const c of document.querySelectorAll<HTMLElement>(".book-user-actions")) void loadControls(c, true);
}
window.addEventListener("pageshow", (e) => {
    if (e.persisted) refreshShownControls();
});
document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "hidden") hiddenAt = Date.now();
    else if (hiddenAt && Date.now() - hiddenAt >= REFRESH_AFTER_MS) refreshShownControls();
});

scan(document.documentElement);

// The book page's "Remove from library…" (admins): book.html, in the popup
// and on its own.
document.addEventListener("click", async (e) => {
    const btn = e.target instanceof Element ? e.target.closest<HTMLButtonElement>("[data-delete-book]") : null;
    if (!btn) return;
    const removed = await deleteBooks([
        { uuid: btn.dataset["deleteBook"] ?? "", title: btn.dataset["title"] ?? "", authors: btn.dataset["authors"] ?? "" },
    ]);
    if (!removed) return;
    // The popup's grid (without the #book/ entry), or the library.
    if (location.hash.startsWith("#book/")) location.replace(location.pathname + location.search);
    else location.href = "/";
});

// A library page: books for offline reading that this device is missing (book-sync.ts).
startBookSync();
