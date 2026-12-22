/**
 * A note shown by its marker: a popover with the note's text and a button to
 * go to it in the book. The page stays where it is.
 *
 * It's a modal <dialog> without a scrim, so a tap elsewhere only closes it,
 * the focus goes in and comes back, and Escape is its own.
 *
 * The text comes from the book, so the content is built here from strings
 * (footnote-text.ts), with el(): no node, attribute or address of the book's
 * gets into this page. A link in a note is a button that asks the reader to
 * follow it.
 */
import { closeOnBackdropClick, el, icon, lineIcon } from "./dom.js";
import { isItsNote, markerOf, refKind } from "./footnote-ref.js";
import { elementById, noteBlocks, noteText, refFacts, refIds, targetFacts, type Paragraph, type Resolve } from "./footnote-text.js";

/** Reading a note in another file may take this long (ms) before the popover says it's loading, and before the link is followed instead. */
const SAY_LOADING = 100;
const GIVE_UP = 1500;

export interface NoteLink {
    /** The link in the chapter, and where it is on screen. */
    a: Element;
    at: DOMRect;
    /** The file it's in, and the file and id it leads to. */
    from: string;
    path: string;
    id: string;
    /** The chapter with the note: the one on screen, or its file read again (never shown). */
    load(): Document | Promise<Document | null>;
    /** Opened with the keyboard: the focus goes back to the link. */
    keyboard: boolean;
    /** Follow the link. byKey: asked for with the keyboard. toNote: from the note shown ("Go to note"). */
    go(byKey: boolean, toNote?: boolean): void;
    /** Follow a link in the note, as the book wrote it. */
    follow(href: string): void;
}

export interface Footnotes {
    /** Shows the note a link leads to, or follows it when it isn't a note reference. */
    open(link: NoteLink): void;
    /** The page turned: puts the popover away, and doesn't open one still being read. */
    hide(): void;
}

export function setupFootnotes(resolve: Resolve): Footnotes {
    const body = el("div", { className: "r-note-text", tabIndex: 0 });
    const goBtn = el("button", { type: "button", className: "r-note-go" }, "Go to note");
    const closeBtn = el("button", { type: "button", className: "r-btn", title: "Close" }, icon(lineIcon(20, 1.75), "M6 6l12 12M18 6L6 18"));
    closeBtn.setAttribute("aria-label", "Close");
    const dialog = el("dialog", { className: "r-note" }, body, el("div", { className: "r-note-actions" }, goBtn, closeBtn));
    document.body.append(dialog);

    let shown: NoteLink | null = null;
    /** Counts opens and hides: a note that arrives after another is dropped. */
    let turn = 0;

    const hide = (): void => {
        turn++;
        if (dialog.open) dialog.close();
    };
    dialog.addEventListener("close", () => {
        if (dialog.open) return; // open again before the event came
        const link = shown;
        shown = null;
        turn++;
        // The browser gives the focus back to the chapter; for the keyboard, to the link in it.
        if (link?.keyboard && link.a.isConnected) (link.a as HTMLElement).focus?.({ preventScroll: true });
    });
    closeBtn.addEventListener("click", hide);
    closeOnBackdropClick(dialog);
    const outside = (e: Event): boolean => e.target === dialog;
    // A swipe or the wheel beside it puts it away as a tap does.
    dialog.addEventListener("touchmove", (e) => outside(e) && hide(), { passive: true });
    dialog.addEventListener("wheel", (e) => outside(e) && hide(), { passive: true });
    dialog.addEventListener("keydown", (e) => {
        // Turning the page: away with the note, and the reader takes the key.
        if (e.key === "ArrowLeft" || e.key === "ArrowRight") hide();
    });
    const leave = (then: (link: NoteLink) => void): void => {
        const link = shown;
        if (link) link.keyboard = false; // the focus goes with the jump
        hide();
        if (link) then(link);
    };
    goBtn.addEventListener("click", (e) => leave((link) => link.go(e.detail === 0, true)));

    /** By the marker: over or under it, wherever there's more room. */
    const place = (at: DOMRect): void => {
        const gap = 8;
        const above = at.top - 2 * gap;
        const below = window.innerHeight - at.bottom - 2 * gap;
        dialog.style.maxHeight = `${Math.max(120, Math.min(window.innerHeight * 0.5, Math.max(above, below)))}px`;
        const h = dialog.offsetHeight;
        const w = dialog.offsetWidth;
        const top = h <= below || below >= above ? at.bottom + gap : at.top - gap - h;
        dialog.style.top = `${Math.max(gap, Math.min(window.innerHeight - h - gap, top))}px`;
        dialog.style.left = `${Math.max(gap, Math.min(window.innerWidth - w - gap, at.left + at.width / 2 - w / 2))}px`;
    };

    const show = (link: NoteLink, content: Node[], canGo: boolean): void => {
        shown = link;
        const mark = markerOf(link.a.textContent ?? "")?.mark;
        dialog.setAttribute("aria-label", mark ? `Note ${mark}` : "Note");
        body.replaceChildren(...content);
        goBtn.hidden = !canGo;
        if (!dialog.open) dialog.showModal();
        place(link.at);
        body.scrollTop = 0;
        body.focus({ preventScroll: true });
    };

    /** The note's paragraphs, as elements of ours. */
    const render = (paragraphs: Paragraph[]): Node[] =>
        paragraphs.map((runs) => {
            const p = el("p", { dir: "auto" });
            for (const r of runs) {
                let node: Node = document.createTextNode(r.text);
                if (r.code) node = el("code", {}, node);
                if (r.em) node = el("em", {}, node);
                if (r.strong) node = el("strong", {}, node);
                if (r.sup) node = el("sup", {}, node);
                if (r.sub) node = el("sub", {}, node);
                if (r.href) {
                    const { href } = r;
                    node = el("button", { type: "button", className: "r-note-link", onclick: () => leave((link) => link.follow(href)) }, node);
                }
                p.append(node);
            }
            return p;
        });

    /** The note's text, and whether there's a place in the book to go to. Null: it isn't a note, or can't be found. */
    const read = (doc: Document, link: NoteLink, sure: boolean, raised: boolean): { text: Paragraph[]; canGo: boolean } | null => {
        const target = elementById(doc, link.id);
        const blocks = target && noteBlocks(target);
        if (!target || !blocks) return null;
        const ids = refIds(link.a);
        const linksBack = (href: string): boolean => {
            const to = resolve(href, link.path);
            return !!to && to.path === link.from && ids.has(to.id);
        };
        const ref = link.a.textContent ?? "";
        if (!sure && !isItsNote({ text: ref, raised }, targetFacts(target, blocks, linksBack))) return null;
        const text = noteText(blocks, ref, linksBack);
        if (!text.length) return null;
        // On screen's chapter, a note the book hides (an <aside> for popups like this) has no place to go to.
        const hidden = doc === link.a.ownerDocument && !blocks.some((b) => b.getClientRects().length);
        return { text, canGo: !hidden };
    };

    return {
        open(link) {
            hide();
            const mine = turn;
            const facts = refFacts(link.a, !!link.id);
            const kind = refKind(facts);
            if (kind === "link") return link.go(link.keyboard);
            const done = (doc: Document | null): void => {
                if (turn !== mine) return; // closed, or the page turned meanwhile
                clearTimeout(loading);
                clearTimeout(late);
                let note: ReturnType<typeof read> = null;
                try {
                    note = doc && read(doc, link, kind === "note", facts.raised);
                } catch (e) {
                    console.warn("reading a note failed:", e);
                }
                if (note) return show(link, render(note.text), note.canGo);
                hide();
                link.go(link.keyboard);
            };
            let loading: ReturnType<typeof setTimeout> | undefined;
            let late: ReturnType<typeof setTimeout> | undefined;
            const doc = link.load();
            if (!(doc instanceof Promise)) return done(doc);
            loading = setTimeout(() => {
                if (turn === mine) show(link, [el("p", { className: "r-note-loading" }, "Loading the note…")], false);
            }, SAY_LOADING);
            late = setTimeout(() => done(null), GIVE_UP);
            doc.then(done, () => done(null));
        },
        hide,
    };
}
