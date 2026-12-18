// A short message beside the control the user just used: "couldn't do
// that, and why" (nav.ts, for a refused favorite or Saved). It floats over
// the page (nothing moves to make room), sits just above the control (below
// it when there's no room above) and follows it as the page scrolls. When
// the control isn't on screen (scrolled away, its card gone from the
// virtual grid, behind the book popup) it's a small toast in the bottom
// corner of the window instead. Click, tap or Escape dismisses it; it goes
// by itself after NOTE_SHOWN_MS. Screen readers hear it once, from one
// shared live region. One note at a time: a second while one shows joins
// it, so neither is lost.

import { el } from "./dom.js";

/** How long a note stays, unless dismissed sooner or pointed at. */
export const NOTE_SHOWN_MS = 12_000;
/** The most messages one note holds; the oldest go first. */
const MAX_LINES = 3;
/** Space between the note and its control, and from the window's edges (px). */
const GAP = 8;
const EDGE = 8;

/** The control the note belongs to: an element, or how to find it again (a repaint may replace it). */
export type NoteAnchor = Element | (() => Element | null);

export interface NoteOptions {
    anchor?: NoteAnchor | null;
    /** How long it stays; NOTE_SHOWN_MS by default. */
    ms?: number;
}

interface Rect {
    top: number;
    bottom: number;
    left: number;
    right: number;
}

/**
 * Where a note w×h goes for a control at r in a window vw×vh: centred
 * above it, or below when there's no room above, kept inside the window.
 */
export function placeNear(r: Rect, w: number, h: number, vw: number, vh: number): { left: number; top: number } {
    const centre = (r.left + r.right) / 2;
    const left = Math.max(EDGE, Math.min(centre - w / 2, vw - w - EDGE));
    const above = r.top - GAP - h;
    const top = above >= EDGE ? above : Math.min(r.bottom + GAP, vh - h - EDGE);
    return { left: Math.round(left), top: Math.round(Math.max(EDGE, top)) };
}

/**
 * Whether el is on screen where the user can see it: laid out, inside the
 * window, and not behind the book popup (unless it's in the popup).
 */
export function onScreen(e: Element | null): e is Element {
    if (!e?.isConnected || e.getClientRects().length === 0) return false;
    const r = e.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) return false;
    if (r.bottom <= 0 || r.right <= 0 || r.top >= window.innerHeight || r.left >= window.innerWidth) return false;
    const popup = document.querySelector(".modal-overlay.open");
    return !popup || popup.contains(e);
}

let live: HTMLElement | null = null;

/** Says text to screen readers, once, through the page's one polite live region. */
export function announce(text: string): void {
    if (!live?.isConnected) {
        live = el("div", { className: "sr-only" });
        live.setAttribute("role", "status");
        live.setAttribute("aria-live", "polite");
        document.body.append(live);
    }
    // A new node each time, so the same words twice are read twice.
    live.replaceChildren(el("span", {}, text));
}

let note: HTMLElement | null = null;
let lines: HTMLElement | null = null;
let anchorOf: NoteAnchor | null = null;
let timer: ReturnType<typeof setTimeout> | undefined;
let frame = 0;
let hovered = false;
let shownFor = NOTE_SHOWN_MS;

function anchorEl(): Element | null {
    if (!anchorOf) return null;
    return typeof anchorOf === "function" ? anchorOf() : anchorOf;
}

/** Puts the note by its control, or in the corner when the control isn't on screen. */
function place(): void {
    if (!note) return;
    const a = anchorEl();
    const anchored = onScreen(a);
    note.classList.toggle("is-toast", !anchored);
    if (!anchored) {
        note.style.removeProperty("left");
        note.style.removeProperty("top");
        return;
    }
    const at = placeNear(a.getBoundingClientRect(), note.offsetWidth, note.offsetHeight, window.innerWidth, window.innerHeight);
    note.style.setProperty("left", `${at.left}px`);
    note.style.setProperty("top", `${at.top}px`);
}

function follow(): void {
    if (frame) return;
    frame = requestAnimationFrame(() => {
        frame = 0;
        place();
    });
}

function onKey(e: KeyboardEvent): void {
    if (e.key !== "Escape" || !note) return;
    // This Escape is the note's; the next one closes the popup as usual.
    e.preventDefault();
    e.stopPropagation();
    dismissNote();
}

function startTimer(): void {
    clearTimeout(timer);
    if (!hovered) timer = setTimeout(dismissNote, shownFor);
}

/** Takes the note away (and its listeners), if one shows. */
export function dismissNote(): void {
    clearTimeout(timer);
    if (frame) cancelAnimationFrame(frame);
    frame = 0;
    hovered = false;
    window.removeEventListener("scroll", follow, true);
    window.removeEventListener("resize", follow);
    document.removeEventListener("keydown", onKey, true);
    note?.remove();
    note = lines = anchorOf = null;
}

/** The note showing now, if any (for tests and for code that wants to know). */
export function currentNote(): HTMLElement | null {
    return note;
}

/**
 * Shows text by the anchor (see the top of the file), or as a toast when
 * there's no anchor or it isn't on screen. Text only: never parsed.
 */
export function showAnchoredNote(text: string, opts: NoteOptions = {}): HTMLElement {
    announce(text);
    anchorOf = opts.anchor ?? null;
    shownFor = opts.ms ?? NOTE_SHOWN_MS;
    if (!note || !lines) {
        lines = el("div", { className: "anchored-note-text" });
        const close = el("button", { type: "button", className: "anchored-note-close", title: "Dismiss" }, "×");
        close.setAttribute("aria-label", "Dismiss");
        // Its words were said by the live region; the note itself is for the eye
        // (and its Dismiss button for the keyboard).
        note = el("div", { className: "anchored-note" }, lines, close);
        note.addEventListener("click", dismissNote);
        note.addEventListener("pointerenter", () => {
            hovered = true;
            clearTimeout(timer);
        });
        note.addEventListener("pointerleave", () => {
            hovered = false;
            startTimer();
        });
        document.body.append(note);
        window.addEventListener("scroll", follow, { capture: true, passive: true });
        window.addEventListener("resize", follow, { passive: true });
        document.addEventListener("keydown", onKey, true);
    }
    lines.append(el("p", {}, text));
    while (lines.children.length > MAX_LINES) lines.firstElementChild?.remove();
    place();
    startTimer();
    return note;
}
