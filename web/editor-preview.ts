// The metadata editor's book preview, shown beside the form.
//
// The reader opens in preview mode (reader-preview.ts: nothing is saved) in
// an iframe on this page, not in a new tab: closing a tab from script leaves
// the browser to choose which tab comes next, and Firefox's split view picks
// the one after it rather than the editor. Here the page closes the panel
// itself: its Close button, Escape, or the reader's own Back, which posts
// "cf-preview-close" to this page when the reader is embedded.
//
// Under 900px the panel covers the form. Its Editor button puts it behind
// the form (hidden, not closed: the book keeps its page) and "Show preview"
// in the form's action bar brings it back, to copy things across by hand.
//
// A click with a modifier (or the middle button) still opens the link in a
// tab, as before.

import { el } from "./dom.js";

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
    let opener: HTMLAnchorElement | null = null;
    let showBtn: HTMLButtonElement | null = null;
    let shown = "";

    /** The panel is open but behind the form (only under 900px; wider, both show). */
    const behind = (): boolean => !!panel && covering.matches && document.body.classList.contains("preview-behind");

    const showEditor = (): void => {
        document.body.classList.add("preview-behind");
        showBtn?.focus();
    };

    const showPreview = (): void => {
        document.body.classList.remove("preview-behind");
        frame?.focus();
    };

    const close = (): void => {
        if (!panel) return;
        panel.remove();
        showBtn?.remove();
        panel = frame = showBtn = null;
        shown = "";
        document.body.classList.remove("has-preview", "preview-behind");
        opener?.setAttribute("aria-expanded", "false");
        opener?.focus();
        opener = null;
    };

    const open = (link: HTMLAnchorElement, path: string): void => {
        if (opener && opener !== link) opener.setAttribute("aria-expanded", "false");
        opener = link;
        link.setAttribute("aria-expanded", "true");
        if (panel && frame) {
            if (shown !== path) frame.src = path;
        } else {
            frame = el("iframe", { className: "edit-preview-frame", title: "Book preview" });
            frame.src = path;
            const newTab = el("a", { className: "btn-link edit-preview-tab", href: path, target: "_blank", title: "Open the preview in a new tab instead" }, "Open in new tab");
            const closeBtn = el("button", { type: "button", className: "btn-standard btn-secondary edit-preview-close", title: "Close the preview (Esc)" }, "Close preview");
            closeBtn.addEventListener("click", close);
            const toEditor = el("button", { type: "button", className: "btn-standard btn-secondary edit-preview-swap", title: "Show the metadata editor; the book keeps its page" }, "Editor");
            toEditor.addEventListener("click", showEditor);
            showBtn = el("button", { type: "button", className: "btn-standard btn-secondary edit-preview-show", title: "Back to the book, at the page you left" }, "Show preview");
            showBtn.addEventListener("click", showPreview);
            (document.querySelector(".edit-actions .action-buttons") ?? document.querySelector(".edit-actions") ?? document.body).append(showBtn);
            newTab.addEventListener("click", () => close());
            panel = el(
                "aside",
                { className: "edit-preview", ariaLabel: "Book preview" },
                resizeHandle(),
                el("div", { className: "edit-preview-bar" }, el("span", { className: "edit-preview-title" }, "Preview — nothing is saved"), toEditor, newTab, closeBtn),
                frame,
            );
            document.body.append(panel);
            document.body.classList.add("has-preview");
        }
        document.body.classList.remove("preview-behind");
        shown = path;
        panel.querySelector<HTMLAnchorElement>(".edit-preview-tab")?.setAttribute("href", path);
    };

    document.addEventListener("click", (e) => {
        if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
        const link = (e.target as Element | null)?.closest<HTMLAnchorElement>("a[data-preview]");
        if (!link) return;
        const path = sitePath(link.href);
        if (!path) return;
        e.preventDefault();
        if (panel && opener === link && shown === path && !behind()) close();
        else open(link, path);
    });

    document.addEventListener("keydown", (e) => {
        if (e.key !== "Escape" || !panel || behind() || e.defaultPrevented) return;
        if (document.querySelector("dialog[open]")) return; // Escape is the dialog's
        close();
    });

    window.addEventListener("message", (e) => {
        if (e.origin !== location.origin || !frame || e.source !== frame.contentWindow) return;
        if ((e.data as { type?: unknown } | null)?.type === previewCloseMessage) close();
    });
}
