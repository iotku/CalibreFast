/**
 * Favorite, reading-status and rating changes the server doesn't have yet.
 *
 * The book popup's controls (user.ts) and the cover buttons (reading.ts)
 * show a change at once and note it here, per user and per book
 * (localStorage `cf-u/<user>/mark-<uuid>`); send-pending.ts sends it, now
 * or once the server can be reached again (server-watch.ts). So a slow or
 * missing connection never undoes a click, and what waits survives a
 * reload.
 *
 * Changes to one field coalesce: favorite, unfavorite, favorite sends one
 * request, the last. Each keeps when it was made, sent as how long ago
 * (age_ms, so the devices' clocks needn't agree): the server keeps the
 * newest change (mark_changes, userdata.go), so one made earlier offline
 * doesn't undo a later one made elsewhere meanwhile. That's also why a
 * change back to what the server had is still sent: the server may have
 * changed since. Marks fetched from the server (reading.ts) and controls it
 * renders get what waits laid over them, so nothing jumps back while it's
 * on its way; the server's answer, applied or not, is what then shows.
 *
 * A change the server refuses for good (the book is gone, or it won't take
 * the value) is put back to what the server had (kept as `was` when the
 * change was noted) and the page is told why (MARK_REFUSED): the popup's
 * controls say it by the status (user.ts), elsewhere the top bar does
 * (nav.ts), as DESIGN.md asks of a refused optimistic change.
 */

import { forgetBookActivity } from "./activity.js";
import { localKey } from "./local-keys.js";
import type { BookChange, Marks } from "./reading.js";

export interface MarkFields {
    favorite?: boolean;
    status?: string;
    /** The user's own rating, in half stars (1–10); 0 clears it (user_rating.go). */
    rating?: number;
}

/** A book's changes waiting to be sent, and when each was made (Date.now()). */
export interface PendingMark extends MarkFields {
    at: { favorite?: number; status?: number; rating?: number };
    /**
     * What the server had for each field before the change waiting: shown
     * again if the server refuses the change for good (sendMark). Absent in
     * records from before it was kept.
     */
    was?: MarkFields;
}

/** A change the server refused for good ("cf:mark-refused", on document), already put back. */
export interface MarkRefusal {
    uuid: string;
    field: "favorite" | "status" | "rating";
    /** What was asked for. */
    value: boolean | string | number;
    /** What shows again, as the server still has it; undefined if not known (an old record). */
    was?: boolean | string | number;
    /** The HTTP status: 400, 404 or 409. */
    status?: number;
    /** Why, in words, if the server's answer said so readably; "" otherwise. */
    reason: string;
}

/** The reading statuses and their names, in the status menu's order (book-user-actions.html). */
export const STATUS_OPTIONS = [
    ["", "Not reading"],
    ["wanted", "Saved"],
    ["reading", "Reading"],
    ["paused", "Paused"],
    ["finished", "Finished"],
    ["dropped", "Dropped"],
] as const;

export const statusName = (s: unknown): string => STATUS_OPTIONS.find(([v]) => v === s)?.[1] ?? String(s);

/**
 * A refused change in words: what didn't happen, why, and what shows again.
 * book names it: "this book" by its own controls, its title elsewhere.
 */
export function refusalMessage(r: MarkRefusal, book: string): string {
    const why = r.status === 404 ? "it's no longer in the library" : r.reason || "the server refused it";
    if (r.field === "favorite") return `Couldn't ${r.value ? `add ${book} to` : `remove ${book} from`} favorites: ${why}.`;
    if (r.field === "rating") return `Couldn't ${r.value ? "save" : "clear"} your rating of ${book}: ${why}.`;
    const back = r.was !== undefined ? ` It's back to ${statusName(r.was)}.` : "";
    return `Couldn't set ${book} to ${statusName(r.value)}: ${why}.${back}`;
}

/** The event that tells the page a change was refused (MarkRefusal). */
export const MARK_REFUSED = "cf:mark-refused";

const PREFIX = "mark-";
const FIELDS = ["favorite", "status", "rating"] as const;

function read(key: string): PendingMark | null {
    try {
        return JSON.parse(localStorage.getItem(key) ?? "null") as PendingMark | null;
    } catch {
        return null;
    }
}

function write(key: string, p: PendingMark | null): void {
    try {
        if (p && FIELDS.some((f) => p[f] !== undefined)) localStorage.setItem(key, JSON.stringify(p));
        else localStorage.removeItem(key);
    } catch (err) {
        console.warn("pending-marks: couldn't keep a favorite, status or rating change in localStorage (storage full, or blocked); it's sent only if the server answers now:", err);
    }
}

/** The changes waiting for one book of user's. */
export function pendingMark(user: string | null, uuid: string): PendingMark | null {
    return user ? read(localKey(user, PREFIX + uuid)) : null;
}

/** Every book of user's with changes waiting. */
export function pendingMarks(user: string | null): Map<string, PendingMark> {
    const out = new Map<string, PendingMark>();
    if (!user) return out;
    const prefix = localKey(user, PREFIX);
    let keys: string[];
    try {
        keys = Object.keys(localStorage).filter((k) => k.startsWith(prefix));
    } catch {
        return out;
    }
    for (const k of keys) {
        const p = read(k);
        if (p) out.set(k.slice(prefix.length), p);
    }
    return out;
}

/**
 * Note a change made here, now; it replaces one to the same field still
 * waiting. was: what the field showed before it (the server's, when nothing
 * waits), put back should the server refuse the change.
 */
export function noteMark(user: string, uuid: string, change: MarkFields, was: MarkFields = {}): void {
    const key = localKey(user, PREFIX + uuid);
    const p: PendingMark = read(key) ?? { at: {} };
    p.at ??= {}; // a record from before change times were kept
    const now = Date.now();
    for (const f of FIELDS) {
        const v = change[f];
        if (v === undefined) continue;
        // A change already waiting keeps what the server had before it.
        if (p[f] === undefined && was[f] !== undefined) (p.was ??= {})[f] = was[f] as never;
        (p as unknown as Record<string, unknown>)[f] = v;
        p.at[f] = Math.max(now, (p.at[f] ?? 0) + 1); // a later change is told from the one before, even in the same ms
    }
    write(key, p);
    // Not reading: its pages read don't count (activity.ts).
    if (change.status === "") forgetBookActivity(user, uuid);
    window.dispatchEvent(new CustomEvent("cf:sync")); // the sync button counts what's left
}

/** Take a book off every status list in marks (in place), to set another. */
export function clearStatus(m: Marks, uuid: string): void {
    m.reading.delete(uuid);
    m.resume.delete(uuid);
    m.wanted.delete(uuid);
    m.paused.delete(uuid);
    m.finished.delete(uuid);
    m.dropped.delete(uuid);
}

/** Put a book on a status's list in marks (in place); "reading" isn't one (it needs the server's position). */
export function addStatus(m: Marks, uuid: string, status: string): void {
    if (status === "wanted") m.wanted.add(uuid);
    else if (status === "paused") m.paused.add(uuid);
    else if (status === "finished") m.finished.add(uuid);
    else if (status === "dropped") m.dropped.add(uuid);
}

/** Lay what waits over marks from the server (in place). */
export function overlayPending(m: Marks): Marks {
    for (const [uuid, p] of pendingMarks(m.user)) {
        if (p.favorite !== undefined) {
            if (p.favorite) m.favorites.add(uuid);
            else m.favorites.delete(uuid);
        }
        if (p.status === undefined) continue;
        const wasReading = m.reading.get(uuid);
        const resume = m.resume.get(uuid);
        clearStatus(m, uuid);
        if (p.status === "reading") {
            m.reading.set(uuid, wasReading ?? null);
            if (resume !== undefined) m.resume.set(uuid, resume);
        } else addStatus(m, uuid, p.status);
    }
    return m;
}

/**
 * Why the server refused, in words to show (set as text, never parsed): its
 * own short plain-text answer, or a JSON one's "error"; "" when it said
 * nothing readable (then the message says it generically).
 */
export function refusalReason(e: unknown): string {
    let text = e instanceof Error ? e.message : "";
    try {
        const j = JSON.parse(text) as { error?: unknown } | null;
        text = j && typeof j.error === "string" ? j.error : typeof j === "string" ? j : "";
    } catch {
        /* plain text, as http.Error writes it */
    }
    text = text.trim().replace(/\s+/g, " ").replace(/[.!]+$/, "");
    // An error page (a proxy's HTML), a bare "HTTP 409", or something too long to be a reason.
    if (!text || text.length > 160 || /[<>{}]/.test(text) || /^HTTP \d+$/.test(text)) return "";
    return text;
}

/**
 * Send one book's waiting changes (send-pending.ts calls it with its own
 * send, which stops the run when the server isn't there). A field changed
 * again while its request was out stays, for the next run. Each change the
 * server takes is told to the page ("cf:status", as the popup's controls
 * always have), for the grid and Discover to apply: only then, as their
 * rows come from the server.
 *
 * A change the server refuses for good (refused(e): 400, 404, 409) is
 * dropped and put back: what the server still has is told as "cf:status",
 * so everything that painted the change paints it back, and MARK_REFUSED
 * says why for the page to show. Not if the field changed again meanwhile:
 * that newer change is sent next, and shows until then. Other errors are
 * thrown, and the change waits for the next run.
 */
export async function sendMark(
    user: string,
    uuid: string,
    send: (method: string, url: string, body: unknown) => Promise<unknown>,
    refused: (e: unknown) => boolean = () => false,
): Promise<void> {
    const key = localKey(user, PREFIX + uuid);
    const p = read(key);
    if (!p) return;
    const path = `/api/me/books/${encodeURIComponent(uuid)}`;
    type Field = (typeof FIELDS)[number];
    const told = (change: BookChange): void => void document.dispatchEvent(new CustomEvent<BookChange>("cf:status", { detail: change }));
    // Done with a field, unless it changed again while its request was out:
    // then the server has this one (answer) to go back to, should the next be refused.
    const done = (f: Field, at: number | undefined, answer: unknown): void => {
        const now = read(key);
        if (!now) return;
        if (now.at?.[f] !== at) {
            if (answer !== undefined) (now.was ??= {})[f] = answer as never;
        } else {
            delete now[f];
            delete now.at[f];
            if (now.was) delete now.was[f];
        }
        write(key, now);
    };
    const giveUp = (f: Field, at: number | undefined, value: boolean | string | number, e: unknown): void => {
        const now = read(key);
        if (!now || now.at?.[f] !== at) return; // changed again meanwhile: the newer change goes next
        const was = now.was?.[f];
        delete now[f];
        delete now.at[f];
        if (now.was) delete now.was[f];
        write(key, now);
        if (was !== undefined) told({ uuid, [f]: was } as BookChange);
        const status = (e as { status?: number } | null)?.status;
        const detail: MarkRefusal = { uuid, field: f, value, reason: refusalReason(e), ...(was !== undefined ? { was } : {}), ...(status ? { status } : {}) };
        document.dispatchEvent(new CustomEvent<MarkRefusal>(MARK_REFUSED, { detail }));
        window.dispatchEvent(new CustomEvent("cf:sync")); // the sync button counts what's left
    };
    const age = (at: number | undefined): number => Math.max(0, Date.now() - (at ?? Date.now()));
    // The answer is the field as it stands: this change, or a later one made elsewhere.
    for (const f of FIELDS) {
        const value = p[f];
        if (value === undefined) continue;
        const at = p.at?.[f];
        let res: Record<string, unknown> | null;
        try {
            res = (await send("PUT", `${path}/${f}`, { [f]: value, age_ms: age(at) })) as Record<string, unknown> | null;
        } catch (e) {
            if (!refused(e)) throw e;
            giveUp(f, at, value, e);
            continue;
        }
        const answer = res?.[f] ?? value;
        done(f, at, answer);
        told({ uuid, [f]: answer } as BookChange);
    }
}
