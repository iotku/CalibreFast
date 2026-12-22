/**
 * What in an EPUB chapter opens in the zoom viewer (zoom-viewer.ts), and the
 * magnifier button on each: pictures, and code blocks too wide for their page.
 *
 * In the pages layout each page is a CSS column, and a <pre> wider than its
 * column spills into the next one, over that page's text. contentCss
 * (reader.ts) clips every <pre> to its column instead (overflow-x: clip, which
 * still splits a long block across pages), and markWide() flags the ones
 * that lost something, so they get a fade at the cut edge.
 *
 * The buttons are drawn in our page, in a layer over the chapter's frame:
 * nodes added to the chapter would shift the CFIs that saved places and
 * highlights are kept as, and turn up in selections and read aloud. The layer
 * is in the chapter's own box, so it scrolls and swipes along with it; the
 * buttons only move when the text is laid out again.
 */
import { el, icon, lineIcon } from "./dom.js";
import type { Zoomed } from "./zoom-viewer.js";

/** Set on a chapter's <pre> that is wider than its column. */
export const WIDE_ATTR = "data-cf-wide";
/** Set on a chapter's picture that a tap opens. */
export const PICTURE_ATTR = "data-cf-zoom";

const XLINK = "http://www.w3.org/1999/xlink";
/** The button's touch target (.r-zoom-btn in reader.css). */
const BUTTON = 44;

/** Flags (or unflags) each <pre> in a chapter by whether it is clipped. */
export function markWide(doc: Document): void {
    for (const pre of doc.querySelectorAll("pre")) {
        pre.toggleAttribute(WIDE_ATTR, pre.scrollWidth > pre.clientWidth + 1);
    }
}

/**
 * Whether a picture is worth a closer look, by its size on the page and its
 * own (0: not known): not an icon in a line of text, an ornament, a drop cap
 * or a rule between sections.
 */
export function worthZooming(width: number, height: number, naturalWidth: number, naturalHeight: number): boolean {
    if (width < 120 || height < 80) return false;
    if (Math.max(width / height, height / width) > 8) return false;
    return !naturalWidth || !naturalHeight || (naturalWidth >= 120 && naturalHeight >= 80);
}

/** The picture's URL when it's one the reader made of the book's own file (or data: in the chapter); null otherwise. */
function pictureUrl(e: Element): string | null {
    const url = e.localName === "img" ? (e as HTMLImageElement).currentSrc || e.getAttribute("src") : e.getAttribute("href") || e.getAttributeNS(XLINK, "href");
    return url && /^(blob:|data:image\/)/i.test(url) ? url : null;
}

/** Where a picture is within its box, which may be larger (object-fit: contain, see contentCss). */
function pictureBox(e: Element): DOMRect {
    const r = e.getBoundingClientRect();
    const { naturalWidth: w, naturalHeight: h } = e as Partial<HTMLImageElement>;
    if (!w || !h || !r.width || !r.height) return r;
    const s = Math.min(r.width / w, r.height / h);
    return new DOMRect(r.left + (r.width - w * s) / 2, r.top + (r.height - h * s) / 2, w * s, h * s);
}

/** What a tap on this element of a chapter opens, if anything. */
export function zoomedAt(e: Element | null): Zoomed | null {
    const wide = e?.closest(`pre[${WIDE_ATTR}]`);
    if (wide) return codeOf(wide);
    return e?.hasAttribute(PICTURE_ATTR) ? pictureOf(e) : null;
}

const codeOf = (pre: Element): Zoomed => ({ kind: "code", text: pre.textContent ?? "" });
function pictureOf(e: Element): Zoomed | null {
    const src = pictureUrl(e);
    const r = e.getBoundingClientRect();
    return src ? { kind: "picture", src, alt: e.getAttribute("alt") ?? "", width: r.width, height: r.height } : null;
}

/** The chapter's pictures worth zooming, flagged for a tap unless a link has the tap, and where they are. */
function pictures(doc: Document): { e: Element; box: DOMRect }[] {
    const out: { e: Element; box: DOMRect }[] = [];
    for (const e of doc.querySelectorAll("img, svg image")) {
        const box = pictureBox(e);
        const { naturalWidth = 0, naturalHeight = 0 } = e as Partial<HTMLImageElement>;
        const zooms = worthZooming(box.width, box.height, naturalWidth, naturalHeight) && !!pictureUrl(e);
        e.toggleAttribute(PICTURE_ATTR, zooms && !e.closest("a[href]"));
        if (zooms) out.push({ e, box });
    }
    return out;
}

export interface ZoomMarks {
    /** Puts the buttons where the pictures and code blocks of these chapters are now. */
    place(views: readonly EpubJS.View[]): void;
}

export function setupZoomMarks(opts: {
    container: HTMLElement;
    scrolled(): boolean;
    open(what: Zoomed): void;
}): ZoomMarks {
    interface Mark {
        button: HTMLButtonElement;
        of: Element;
    }
    const layers = new WeakMap<Element, { layer: HTMLElement; marks: Mark[] }>();

    const makeMark = (layer: HTMLElement): Mark => {
        const button = el("button", { type: "button", className: "r-zoom-btn" });
        button.append(el("span", {}, icon(lineIcon(18), ["circle", { cx: 10.5, cy: 10.5, r: 6 }], "M15 15l5 5M8 10.5h5M10.5 8v5")));
        const mark: Mark = { button, of: button };
        button.addEventListener("click", () => {
            const what = mark.of.localName === "pre" ? codeOf(mark.of) : pictureOf(mark.of);
            if (what) opts.open(what);
        });
        layer.append(button);
        return mark;
    };

    const placeIn = (view: EpubJS.View): void => {
        const doc = view.document;
        const frame = doc?.defaultView?.frameElement;
        if (!frame) return;
        const spots = pictures(doc).map(({ e, box }) => ({ e, box, name: "Zoom picture" }));
        // One on each page a long code block goes on over.
        for (const e of doc.querySelectorAll(`pre[${WIDE_ATTR}]`)) {
            for (const box of e.getClientRects()) if (box.height >= 20) spots.push({ e, box, name: "Zoom code block" });
        }
        let own = layers.get(view.element);
        if (!own) {
            if (!spots.length) return;
            own = { layer: el("div", { className: "r-zoom-layer" }), marks: [] };
            layers.set(view.element, own);
            view.element.append(own.layer);
        }
        const { layer, marks } = own;
        while (marks.length < spots.length) marks.push(makeMark(layer));
        for (const m of marks.splice(spots.length)) m.button.remove();
        const at = frame.getBoundingClientRect();
        const zero = layer.getBoundingClientRect();
        const screen = opts.container.getBoundingClientRect();
        spots.forEach(({ e, box, name }, i) => {
            const mark = marks[i];
            if (!mark) return;
            const { button } = mark;
            mark.of = e;
            const alt = e.localName === "pre" ? "" : (e.getAttribute("alt") ?? "").trim();
            const full = alt ? `${name}: ${alt.slice(0, 150)}` : name;
            button.title = name;
            button.setAttribute("aria-label", full);
            button.style.left = `${Math.max(0, box.right - BUTTON) + at.left - zero.left}px`;
            button.style.top = `${Math.max(0, box.top) + at.top - zero.top}px`;
            // Focus on a page that isn't showing would scroll the strip of pages to it.
            const middle = at.left + box.left + box.width / 2;
            button.tabIndex = opts.scrolled() || (middle > screen.left && middle < screen.right) ? 0 : -1;
        });
    };

    return {
        place(views) {
            for (const v of views) placeIn(v);
        },
    };
}
