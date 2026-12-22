/**
 * "Go back": a pill at the bottom of a reader after following a link inside
 * the book, back to where the reader was. It goes when it's used, dismissed,
 * or the reader has read on. It knows nothing of the book: the reader says
 * how to go back, and tells it about each move.
 */
import { announce } from "./announce.js";
import { el, icon, lineIcon } from "./dom.js";
import { measureReaderChrome } from "./pdf-scroll.js";

/** This many moves after the jump, the reader is reading there. */
const READ_ON = 3;

export interface JumpBack {
    /** Offers to go back from a jump. focus: move there (the jump was made from the keyboard). */
    show(onBack: () => void, opts?: { focus?: boolean }): void;
    hide(): void;
    /**
     * The reader is at `place` now (anything that differs from one screen to
     * the next). The first after show() is where the jump landed.
     */
    at(place: string): void;
}

export function setupJumpBack(): JumpBack {
    const back = el("button", { type: "button", className: "r-jump-back-go" }, icon(lineIcon(18), "M9 7l-5 5 5 5M4 12h10a5 5 0 0 1 5 5v1"), "Go back");
    const close = el("button", { type: "button", className: "r-jump-back-close", title: "Dismiss" }, icon(lineIcon(16), "M6 6l12 12M18 6L6 18"));
    close.setAttribute("aria-label", "Dismiss Go back");
    const pill = el("div", { className: "r-jump-back", hidden: true }, back, close);
    pill.setAttribute("role", "group");
    pill.setAttribute("aria-label", "After a jump");
    document.body.append(pill);

    let goBack: (() => void) | null = null;
    let last: string | null = null;
    let moves = 0;

    // Clear of the bottom bar and the read-aloud controls over it, as they come and go.
    const place = (): void => {
        if (!pill.hidden) pill.style.setProperty("--jump-clear", `${measureReaderChrome().bottom}px`);
    };
    const watch = new MutationObserver(place);
    const bar = document.querySelector<HTMLElement>(".r-bar.r-bottom");
    bar?.addEventListener("transitionend", place);
    window.addEventListener("resize", place);

    const hide = (): void => {
        if (pill.hidden) return;
        pill.hidden = true;
        goBack = null;
        watch.disconnect();
    };
    back.addEventListener("click", () => {
        const go = goBack;
        hide();
        go?.();
    });
    close.addEventListener("click", hide);

    return {
        show(onBack, { focus = false } = {}) {
            goBack = onBack;
            last = null;
            moves = 0;
            pill.hidden = false;
            watch.observe(document.body, { attributes: true, attributeFilter: ["class"] });
            if (bar) watch.observe(bar, { attributes: true, subtree: true, attributeFilter: ["class", "style", "hidden"] });
            place();
            if (focus) back.focus({ preventScroll: true });
            else announce("Go back is at the bottom of the page");
        },
        hide,
        at(where) {
            if (pill.hidden || where === last) return;
            if (last !== null && ++moves >= READ_ON) hide();
            last = where;
        },
    };
}
