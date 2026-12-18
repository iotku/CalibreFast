// The metadata editor's book preview, shown beside the form.
//
// The reader opens in preview mode (reader-preview.ts: nothing is saved) in
// an iframe on this page, not in a new tab: closing a tab from script leaves
// the browser to choose which tab comes next, and Firefox's split view picks
// the one after it rather than the editor.
//
// The top bar's Show Book button shows and hides the panel. Hiding never
// unloads the book, so it is still at its page when shown again. From 900px
// the panel sits beside the form (Show Book stays, pressed while shown);
// under 900px it covers the form and the button reads Show Editor while it
// does. Escape hides it too. Only the reader's own Back closes it, by
// posting "cf-preview-close" to this page when the reader is embedded.
//
// A click with a modifier (or the middle button) still opens the link in a
// tab, as before.

import { el, icon, lineIcon } from "./dom.js";

/** The message an embedded preview's Back sends to the page around it. */
export const previewCloseMessage = "cf-preview-close";

/** The panel's width in vw (from 900px wide; below it covers the page), kept in localStorage. */
const WIDTH_KEY = "cf-edit-preview-width";
const WIDTH_MIN = 25;
const WIDTH_MAX = 75;
const WIDTH_DEFAULT = 50;

function savedWidth(): number {
    try {
        const w = Number(localStorage.getItem(WIDTH_KEY));
        return w >= WIDTH_MIN && w <= WIDTH_MAX ? w : WIDTH_DEFAULT;
    } catch {
        return WIDTH_DEFAULT;
    }
}

function saveWidth(w: number): void {
    try {
        if (w === WIDTH_DEFAULT) localStorage.removeItem(WIDTH_KEY);
        else localStorage.setItem(WIDTH_KEY, String(w));
    } catch {
        /* this page's width only */
    }
}

/**
 * The handle on the panel's left edge: drag it (or use the arrow keys) to
 * give the form or the book more room; double-click for half and half.
 */
function resizeHandle(): HTMLElement {
    let width = savedWidth();
    const grip = el("div", {
        className: "edit-preview-resize",
        role: "separator",
        tabIndex: 0,
        title: "Drag to resize; double-click for half and half",
        ariaLabel: "Resize the preview",
    });
    grip.setAttribute("aria-orientation", "vertical");
    grip.setAttribute("aria-valuemin", String(WIDTH_MIN));
    grip.setAttribute("aria-valuemax", String(WIDTH_MAX));
    const set = (w: number): void => {
        width = Math.round(Math.min(WIDTH_MAX, Math.max(WIDTH_MIN, w)) * 10) / 10;
        document.body.style.setProperty("--edit-preview-width", `${width}vw`);
        grip.setAttribute("aria-valuenow", String(Math.round(width)));
    };
    set(width);
    grip.addEventListener("pointerdown", (e) => {
        if (e.button !== 0) return;
        e.preventDefault();
        grip.setPointerCapture(e.pointerId);
        document.body.classList.add("edit-preview-resizing"); // the reader's iframe mustn't take the pointer
        let frame = 0;
        const move = (ev: PointerEvent): void => {
            cancelAnimationFrame(frame);
            frame = requestAnimationFrame(() => set(((window.innerWidth - ev.clientX) / window.innerWidth) * 100));
        };
        const up = (): void => {
            cancelAnimationFrame(frame);
            grip.removeEventListener("pointermove", move);
            grip.removeEventListener("pointerup", up);
            grip.removeEventListener("pointercancel", up);
            document.body.classList.remove("edit-preview-resizing");
            saveWidth(width);
        };
        grip.addEventListener("pointermove", move);
        grip.addEventListener("pointerup", up);
        grip.addEventListener("pointercancel", up);
    });
    grip.addEventListener("dblclick", () => {
        set(WIDTH_DEFAULT);
        saveWidth(width);
    });
    grip.addEventListener("keydown", (e) => {
        if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
        e.preventDefault();
        set(width + (e.key === "ArrowLeft" ? 2 : -2));
        saveWidth(width);
    });
    return grip;
}

/** A path on this site, the only thing the panel loads ("" for anything else). */
function sitePath(href: string): string {
    const url = new URL(href, location.href);
    return url.origin === location.origin ? url.pathname + url.search : "";
}

/** Where the panel covers the form (book-edit.css). */
const covering = window.matchMedia("(max-width: 899.98px)");

export function mountEditorPreview(): void {
    let panel: HTMLElement | null = null;
    let frame: HTMLIFrameElement | null = null;
    let shown = "";
    // The top bar's toggle; a merge page whose kept book has no readable
    // file has none, so one is added for previews of the other books' files.
    let toggle = document.getElementById("read-preview");
    if (!toggle) {
        toggle = el(
            "button",
            { type: "button", className: "tb-btn tb-view-book", id: "read-preview", hidden: true },
            icon({ ...lineIcon(18), class: "tb-btn-icon" }, "M2 5h6a4 4 0 0 1 4 4v11a3 3 0 0 0-3-3H2zM22 5h-6a4 4 0 0 0-4 4v11a3 3 0 0 1 3-3h7z"),
            el("span", { className: "tb-label" }, "Show Book"),
        );
        document.querySelector(".tb-view-book")?.before(toggle);
    }
    const button = toggle;
    /** Its words (the icon stays); a page's own toggle without a label is all words. */
    const label = button.querySelector(".tb-label") ?? button;

    const visible = (): boolean => !!panel && !document.body.classList.contains("preview-hidden");

    const update = (): void => {
        const on = visible();
        const covers = on && covering.matches;
        label.textContent = covers ? "Show Editor" : "Show Book";
        button.title = covers
            ? "Back to the metadata editor; the book keeps its page"
            : on
              ? "Hide the book; it keeps its page"
              : "Show the book beside the editor, to look things up. Your place and reading status aren't changed.";
        button.setAttribute("aria-pressed", String(on));
        if (panel) button.hidden = false;
    };

    const hide = (): void => {
        if (!panel) return;
        document.body.classList.add("preview-hidden");
        if (document.activeElement === frame) button.focus();
        update();
    };

    const show = (): void => {
        if (!panel) return;
        document.body.classList.remove("preview-hidden");
        update();
    };

    /** The reader's Back: unloads the book. */
    const close = (): void => {
        if (!panel) return;
        panel.remove();
        panel = frame = null;
        shown = "";
        document.body.classList.remove("has-preview", "preview-hidden");
        if (button.tagName === "BUTTON") button.hidden = true;
        update();
        button.focus();
    };

    const load = (path: string): void => {
        if (frame) {
            if (shown !== path) frame.src = path;
        } else {
            frame = el("iframe", { className: "edit-preview-frame", title: "Book preview" });
            frame.src = path;
            panel = el("aside", { className: "edit-preview", ariaLabel: "Book preview" }, resizeHandle(), frame);
            document.body.append(panel);
            document.body.classList.add("has-preview");
        }
        shown = path;
        show();
    };

    document.addEventListener("click", (e) => {
        if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
        const target = e.target as Element | null;
        if (target?.closest("#read-preview") && panel) {
            e.preventDefault();
            if (visible()) hide();
            else show();
            return;
        }
        const link = target?.closest<HTMLAnchorElement>("a[data-preview]");
        if (!link) return;
        const path = sitePath(link.href);
        if (!path) return;
        e.preventDefault();
        if (visible() && shown === path) hide();
        else load(path);
    });

    document.addEventListener("keydown", (e) => {
        if (e.key !== "Escape" || !visible() || e.defaultPrevented) return;
        if (document.querySelector("dialog[open]")) return; // Escape is the dialog's
        hide();
    });

    window.addEventListener("message", (e) => {
        if (e.origin !== location.origin || !frame || e.source !== frame.contentWindow) return;
        if ((e.data as { type?: unknown } | null)?.type === previewCloseMessage) close();
    });

    covering.addEventListener("change", update);
    update();
}
