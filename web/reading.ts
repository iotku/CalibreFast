/**
 * The signed-in user's marks on the library grid's cards: a ring colored by
 * reading status (dashed for saved; solid for reading and finished,
 * with a bar along the bottom showing how far along, full once finished),
 * and every card gets two buttons over its cover on hover:
 *   - top left: favorite (☆/★; a ★ stays shown without hover);
 *   - top right, by reading status: "save" for a book not started
 *     (a toggle: /me/saved), "continue reading" for one being read (opens
 *     the reader in the format last read), a check mark once finished.
 *
 * The last answer is kept in localStorage (with whose it is), so on repeat
 * visits cards are marked as they render; the request then corrects it.
 * Changes made here (cover buttons, the book popup's controls) are applied
 * to the marks in place rather than asking the server again; the popup's
 * controls, loaded fresh whenever it opens, are checked against them
 * (agrees), and a disagreement fetches them anew.
 */

import { el, icon, safeUrl } from "./dom.js";
import { meRequest } from "./me.js";
import { addStatus, clearStatus, noteMark, overlayPending, pendingMark } from "./pending-marks.js";
import { announce } from "./announce.js";
import { sendPending } from "./send-pending.js";

export interface Marks {
    /** Whose marks these are; null when signed out. */
    user: string | null;
    signedIn: boolean;
    /** uuid -> fraction read (0..1), or null when no position is known. */
    reading: Map<string, number | null>;
    /** uuid -> reader URL, for books being read. */
    resume: Map<string, string>;
    wanted: Set<string>;
    paused: Set<string>;
    finished: Set<string>;
    dropped: Set<string>;
    favorites: Set<string>;
}

const KEY = "cf-reading";
/** The tag of the marks kept under KEY (listtag.go): sent back, the server answers only if they changed. */
export const TAG_KEY = "cf-reading-tag";

/** /api/me/reading's answer, as stored. */
export interface StoredMarks {
    user: string;
    reading: Record<string, number | null>;
    resume?: Record<string, string>;
    wanted?: string[];
    paused?: string[];
    finished?: string[];
    dropped?: string[];
    favorites?: string[];
}

/** Marks as stored, with the changes made here that the server doesn't have yet laid over them (pending-marks.ts). */
function toMarks(v: StoredMarks | null): Marks {
    return overlayPending({
        user: v?.user ?? null,
        signedIn: v !== null,
        reading: new Map(Object.entries(v?.reading ?? {})),
        resume: new Map(Object.entries(v?.resume ?? {})),
        wanted: new Set(v?.wanted),
        paused: new Set(v?.paused),
        finished: new Set(v?.finished),
        dropped: new Set(v?.dropped),
        favorites: new Set(v?.favorites),
    });
}

/** Who nav.ts last saw signed in (its cached /api/me answer), if anyone. */
function lastUser(): string | null | undefined {
    try {
        const me = localStorage.getItem("cf-me");
        return me === null ? undefined : (JSON.parse(me) as { username: string | null }).username;
    } catch {
        return undefined;
    }
}

function store(v: StoredMarks | null, tag: string | null = null): void {
    try {
        if (v) localStorage.setItem(KEY, JSON.stringify(v));
        else localStorage.removeItem(KEY);
        // A tag only with the answer it came with: marks changed here have none.
        if (tag && v) localStorage.setItem(TAG_KEY, tag);
        else localStorage.removeItem(TAG_KEY);
    } catch {
        /* storage blocked: cards are marked once the request answers */
    }
}

/** The tag of the marks kept here, if they're whole as the server sent them. */
function storedTag(): string | null {
    try {
        return localStorage.getItem(TAG_KEY);
    } catch {
        return null;
    }
}

/** The marks kept here, as stored (whoever they belong to). */
function storedMarks(): StoredMarks | null {
    try {
        return JSON.parse(localStorage.getItem(KEY) ?? "null") as StoredMarks | null;
    } catch {
        return null;
    }
}

/** The last known marks, if they belong to whoever is signed in now. */
export function cachedMarks(): Marks {
    try {
        const v = JSON.parse(localStorage.getItem(KEY) ?? "null") as StoredMarks | null;
        if (v && v.user === lastUser()) return toMarks(v);
    } catch {
        /* blocked or unreadable */
    }
    return toMarks(null);
}

/** Marks from an answer that carries them (/api/me/home), kept as the cache. */
export function marksFromAnswer(v: StoredMarks | null): Marks {
    store(v);
    return toMarks(v);
}

function toStored(m: Marks): StoredMarks | null {
    if (m.user === null) return null;
    return {
        user: m.user,
        reading: Object.fromEntries(m.reading),
        resume: Object.fromEntries(m.resume),
        wanted: [...m.wanted],
        paused: [...m.paused],
        finished: [...m.finished],
        dropped: [...m.dropped],
        favorites: [...m.favorites],
    };
}

/** Keep marks changed in place as the cache; returns them as stored (null for a guest's). */
export function saveMarks(m: Marks): StoredMarks | null {
    const v = toStored(m);
    if (v) store(v);
    return v;
}

/** A book's reading status as the server has it: "", "wanted", "reading", "paused", "finished" or "dropped". */
export function statusOf(m: Marks, uuid: string): string {
    if (m.finished.has(uuid)) return "finished";
    if (m.dropped.has(uuid)) return "dropped";
    if (m.reading.has(uuid)) return "reading";
    if (m.paused.has(uuid)) return "paused";
    return m.wanted.has(uuid) ? "wanted" : "";
}

/** A change to one book, made and saved elsewhere (the book popup's controls). */
export interface BookChange {
    uuid: string;
    favorite?: boolean;
    status?: string;
    rating?: number; // the user's own, half stars; 0: none (not shown on cards)
}

/**
 * Apply a saved change to marks, in place. False when marks can't show it
 * without the server: a book newly marked "reading" (where to resume it,
 * how far along).
 */
export function applyChange(m: Marks, c: BookChange): boolean {
    if (c.favorite !== undefined) {
        if (c.favorite) m.favorites.add(c.uuid);
        else m.favorites.delete(c.uuid);
    }
    if (c.status === undefined || c.status === statusOf(m, c.uuid)) return true;
    if (c.status === "reading") return false;
    clearStatus(m, c.uuid);
    addStatus(m, c.uuid, c.status);
    return true;
}

/** What the book popup's controls show for a book, just loaded from the server. */
export interface BookState {
    uuid: string;
    signedIn: boolean;
    favorite: boolean;
    status: string;
}

/** Whether marks agree with what the server just said about a book. */
export function agrees(m: Marks, s: BookState): boolean {
    if (s.signedIn !== m.signedIn) return false;
    return !s.signedIn || (s.favorite === m.favorites.has(s.uuid) && s.status === statusOf(m, s.uuid));
}

/**
 * The current marks; none when signed out, null when they couldn't be fetched.
 * first: the page's first look, which takes them from its /api/me answer
 * (me.ts asks for them on the grids) rather than asking separately.
 */
export async function fetchMarks(first = false): Promise<Marks | null> {
    if (first) {
        try {
            const me = await meRequest();
            if (me.status === 401) {
                store(null);
                return toMarks(null);
            }
            if (me.ok && me.body.reading) {
                store(me.body.reading, me.body.reading_tag ?? null);
                return toMarks(me.body.reading);
            }
            // Unchanged since the copy kept here (me.ts sent its tag).
            const kept = storedMarks();
            if (me.ok && me.body.reading_same && kept) return toMarks(kept);
        } catch {
            /* offline, or no marks in the answer: ask /api/me/reading */
        }
    }
    try {
        const kept = storedMarks();
        const tag = kept ? storedTag() : null;
        const res = await fetch("/api/me/reading", { credentials: "same-origin", headers: tag ? { "if-none-match": tag } : {} });
        if (res.status === 401) {
            store(null);
            return toMarks(null);
        }
        if (res.status === 304 && kept) return toMarks(kept); // the copy kept here is current
        if (!res.ok) return null;
        const body = (await res.json()) as StoredMarks;
        store(body, res.headers.get("etag"));
        return toMarks(body);
    } catch {
        return null; // offline: keep what's shown
    }
}

/** The book a card is: a library book's uuid, or a placeholder's (utils.ts placeholderCard). */
export function cardBook(card: HTMLElement): string | undefined {
    return card.dataset["uuid"] ?? card.dataset["placeholder"];
}

/** Mark a card: status ring and bar, and the buttons over its cover. */
export function markCard(card: HTMLElement, marks: Marks): void {
    const placeholder = card.dataset["placeholder"];
    if (placeholder) {
        markPlaceholder(card, placeholder, marks);
        return;
    }
    const uuid = card.dataset["uuid"];
    if (!uuid) return;
    // Same precedence as the right button (rightState).
    const s = statusOf(marks, uuid);
    const finished = s === "finished";
    const reading = s === "reading";
    card.classList.toggle("is-finished", finished);
    card.classList.toggle("is-reading", reading);
    card.classList.toggle("is-wanted", s === "wanted");
    card.classList.toggle("is-paused", s === "paused");
    card.classList.toggle("is-dropped", s === "dropped");
    paintProgress(card, finished ? 1 : reading ? (marks.reading.get(uuid) ?? null) : undefined, finished);
    paintActions(card, uuid, marks);
}

/**
 * A placeholder's card (a book not in the library yet) has no progress or
 * cover buttons; saved (placeholder-save.ts), it has the saved ring and a
 * bookmark in its "Not in library" banner, always shown.
 */
function markPlaceholder(card: HTMLElement, uuid: string, marks: Marks): void {
    const saved = marks.signedIn && marks.wanted.has(uuid);
    card.classList.toggle("is-wanted", saved);
    const link = card.querySelector<HTMLElement>(".placeholder-link");
    const label = link?.getAttribute("aria-label")?.replace(/, saved$/, "");
    if (link && label !== undefined) link.setAttribute("aria-label", saved ? `${label}, saved` : label);
    const banner = card.querySelector<HTMLElement>(".placeholder-banner");
    const mark = banner?.querySelector(".placeholder-saved");
    if (!saved) {
        mark?.remove();
        return;
    }
    if (banner && !mark) banner.prepend(el("span", { className: "placeholder-saved" }, ICONS.wanted()));
}

function paintProgress(card: HTMLElement, progress: number | null | undefined, finished = false): void {
    let bar = card.querySelector<HTMLElement>(".book-progress");
    if (progress === undefined || progress === null) {
        bar?.remove();
        return;
    }
    if (!bar) {
        bar = document.createElement("div");
        bar.className = "book-progress";
        bar.setAttribute("role", "progressbar");
        bar.setAttribute("aria-valuemin", "0");
        bar.setAttribute("aria-valuemax", "100");
        bar.append(document.createElement("span"));
        card.append(bar);
    }
    const pct = Math.round(progress * 100);
    bar.setAttribute("aria-valuenow", String(pct));
    const label = finished ? "Finished" : `${pct}% read`;
    bar.setAttribute("aria-label", label);
    bar.title = label;
    (bar.firstElementChild as HTMLElement).style.width = `${Math.max(0, Math.min(100, progress * 100))}%`;
}

const BOOKMARK_PATH = "M6 3h12a1 1 0 0 1 1 1v17l-7-4.5L5 21V4a1 1 0 0 1 1-1z";
/** The cover buttons' icons (also the book popup's Save button, user.ts). Each call makes a new one. */
export const ICONS = {
    want: () => icon({}, ["path", { d: BOOKMARK_PATH, fill: "none", stroke: "currentColor", "stroke-width": 2, "stroke-linejoin": "round" }]),
    wanted: () => icon({}, ["path", { d: BOOKMARK_PATH, fill: "currentColor", stroke: "currentColor", "stroke-width": 2, "stroke-linejoin": "round" }]),
    read: () => icon({}, ["path", { d: "M8 5v14l11-7z", fill: "currentColor" }]),
    done: () =>
        icon({}, ["path", { d: "M5 12.5l4.5 4.5L19 7.5", fill: "none", stroke: "currentColor", "stroke-width": 2.5, "stroke-linecap": "round", "stroke-linejoin": "round" }]),
    paused: () => icon({}, ["path", { d: "M8 5h3v14H8zM13 5h3v14h-3z", fill: "currentColor" }]),
    dropped: () =>
        icon({}, ["path", { d: "M6.5 6.5l11 11M17.5 6.5l-11 11", fill: "none", stroke: "currentColor", "stroke-width": 2.5, "stroke-linecap": "round" }]),
};

/** A cover button (or link, or badge) with a title, label and icon. */
function coverButton<K extends "button" | "a" | "span">(tag: K, cls: string, title: string, ...children: (Node | string)[]): HTMLElementTagNameMap[K] {
    const b = el(tag, { className: `cover-action ${cls}`, title } as Partial<HTMLElementTagNameMap[K]>, ...children);
    b.setAttribute("aria-label", title);
    if (b instanceof HTMLButtonElement) b.type = "button";
    return b;
}

/** The right button's state, which decides what it shows and does. */
function rightState(uuid: string, marks: Marks): "want" | "wanted" | "read" | "done" | "paused" | "dropped" | "" {
    switch (statusOf(marks, uuid)) {
        case "finished":
            return "done";
        case "dropped":
            return "dropped";
        case "reading":
            return marks.resume.has(uuid) ? "read" : "";
        case "paused":
            return "paused";
        case "wanted":
            return "wanted";
        default:
            return "want";
    }
}

function paintActions(card: HTMLElement, uuid: string, marks: Marks): void {
    let box = card.querySelector<HTMLElement>(".cover-actions");
    if (!marks.signedIn) {
        box?.remove();
        return;
    }
    const fav = marks.favorites.has(uuid);
    const right = rightState(uuid, marks);
    const key = `${fav}:${right}`;
    if (box?.dataset["key"] === key) return;
    if (!box) {
        box = document.createElement("div");
        box.className = "cover-actions";
        card.append(box);
    }
    box.dataset["key"] = key;

    const favTitle = fav ? "Remove from favorites" : "Add to favorites";
    const favBtn = coverButton("button", `cover-fav${fav ? " is-on" : ""}`, favTitle, fav ? "★" : "☆");
    favBtn.dataset["action"] = "favorite";
    favBtn.setAttribute("aria-pressed", String(fav));
    const buttons: HTMLElement[] = [favBtn];
    switch (right) {
        case "want":
        case "wanted": {
            const title = right === "wanted" ? "Remove from Saved" : "Save for later";
            const b = coverButton("button", `cover-want${right === "wanted" ? " is-on" : ""}`, title, ICONS[right]());
            b.dataset["action"] = "want";
            b.setAttribute("aria-pressed", String(right === "wanted"));
            buttons.push(b);
            break;
        }
        case "read": {
            const a = coverButton("a", "cover-read", "Continue reading", ICONS.read());
            a.href = safeUrl(marks.resume.get(uuid));
            buttons.push(a);
            break;
        }
        case "done":
        case "paused":
        case "dropped": {
            const [cls, title, ico] =
                right === "done" ? ["cover-done", "Finished", ICONS.done] : right === "paused" ? ["cover-paused", "Paused", ICONS.paused] : ["cover-dropped", "Dropped", ICONS.dropped];
            const badge = coverButton("span", cls, title, ico());
            badge.setAttribute("role", "img");
            buttons.push(badge);
            break;
        }
    }
    // A button pressed from the keyboard is replaced by its new look: the
    // keyboard stays on it, not dropped to the page.
    const focused = box.contains(document.activeElement) ? (document.activeElement as HTMLElement).dataset["action"] : undefined;
    box.replaceChildren(...buttons);
    if (focused) buttons.find((b) => b.dataset["action"] === focused)?.focus({ preventScroll: true });
}

/**
 * Do a cover button's action for a book: toggle favorite, or toggle "want
 * to read" (only offered for books not started). marks is updated and kept
 * at once, and repaint called; the change is noted (pending-marks.ts) and
 * sent now, or when the server can be reached: a slow or missing
 * connection doesn't undo it. Once the server has it, "cf:status" says so
 * (for rows only the server fills). Resolves once this try is over.
 */
export async function coverAction(action: string, uuid: string, marks: Marks, repaint: () => void): Promise<void> {
    const user = marks.user;
    if (!user) return;
    // What showed before goes with the change: put back if the server refuses it.
    if (action === "favorite") {
        const on = !marks.favorites.has(uuid);
        if (on) marks.favorites.add(uuid);
        else marks.favorites.delete(uuid);
        noteMark(user, uuid, { favorite: on }, { favorite: !on });
        announce(on ? "Added to favorites" : "Removed from favorites");
    } else if (action === "want") {
        const was = statusOf(marks, uuid);
        const on = !marks.wanted.has(uuid);
        if (on) marks.wanted.add(uuid);
        else marks.wanted.delete(uuid);
        noteMark(user, uuid, { status: on ? "wanted" : "" }, { status: was });
        announce(on ? "Saved" : "Removed from Saved");
    } else return;
    saveMarks(marks);
    repaint();
    await sendPending(user);
}

/** Whether a change to a book is still waiting for the server (pending-marks.ts). */
export function changeWaits(user: string | null, uuid: string, field: "favorite" | "status" | "rating"): boolean {
    return pendingMark(user, uuid)?.[field] !== undefined;
}
