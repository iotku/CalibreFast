/**
 * Which pages on screen are blank? Some books open on an empty page (a cover that is
 * only a background, a spacer before the title page), and a blank screen
 * looks like a book that hasn't loaded. The EPUB reader says so on the
 * page (on each blank page of a spread), turns past blank screens, and leaves
 * out sections with nothing in them (reader-run.ts).
 *
 * A page has something on it when a non-blank text node, an image (or
 * SVG, video, canvas, …) or an element with a background image is inside
 * its part of the reader's box. Only the chapters' own documents are looked at, which
 * epub.js has already laid out: their frames sit where the page shows them,
 * so a box in a chapter plus its frame's place is a box on the screen.
 */

/** Elements that show something with no text in them. */
const MEDIA = new Set(["img", "svg", "image", "video", "canvas", "object", "embed", "iframe", "picture", "math", "hr"]);

/** Stop looking after this many boxes: an unusually long chapter counts as not blank. */
const MOST = 20000;

interface Area {
    left: number;
    top: number;
    right: number;
    bottom: number;
}

/** r (in a chapter) touches the area (on the screen); a zero-sized box at its edge counts. */
function touches(r: DOMRect, dx: number, dy: number, a: Area): boolean {
    return r.right + dx >= a.left && r.left + dx <= a.right && r.bottom + dy >= a.top && r.top + dy <= a.bottom;
}
/** r overlaps the area: has some size inside it. */
function inside(r: DOMRect, dx: number, dy: number, a: Area): boolean {
    return r.width > 0 && r.height > 0 && r.right + dx > a.left && r.left + dx < a.right && r.bottom + dy > a.top && r.top + dy < a.bottom;
}

/** Whether a chapter document shows anything in the area; null when it can't tell. */
function docShowsSomething(doc: Document, area: Area): boolean | null {
    const frame = doc.defaultView?.frameElement?.getBoundingClientRect();
    const view = doc.defaultView;
    if (!frame || !view || !doc.body) return null;
    const dx = frame.left;
    const dy = frame.top;
    const range = doc.createRange();
    let seen = 0;

    const walk = (node: Element): boolean => {
        for (let child = node.firstChild; child; child = child.nextSibling) {
            if (++seen > MOST) return true;
            if (child.nodeType === Node.TEXT_NODE) {
                if (!/\S/.test(child.nodeValue ?? "")) continue;
                range.selectNodeContents(child);
                for (const r of Array.from(range.getClientRects())) if (inside(r, dx, dy, area)) return true;
                continue;
            }
            if (child.nodeType !== Node.ELEMENT_NODE) continue;
            const e = child as Element;
            const tag = e.localName.toLowerCase();
            if (tag === "script" || tag === "style" || tag === "head" || tag === "title") continue;
            const r = e.getBoundingClientRect();
            if (MEDIA.has(tag)) {
                // An image still loading may have no size yet: where it is counts.
                if (touches(r, dx, dy, area) && view.getComputedStyle(e).visibility !== "hidden") return true;
                continue;
            }
            // A box that spans columns is as big as all of them: nothing in a
            // box off the screen is on it (but its positioned children may be).
            const style = view.getComputedStyle(e);
            if (style.display === "none") continue;
            if (inside(r, dx, dy, area) && style.backgroundImage !== "none" && style.visibility !== "hidden") return true;
            if (!touches(r, dx, dy, area) && style.position === "static" && r.width + r.height > 0) continue;
            if (walk(e)) return true;
        }
        return false;
    };
    // A chapter beside this page (its frame ends before it) shows nothing on it.
    if (!inside(frame, 0, 0, area)) return false;
    // A cover may be the page's own background.
    for (const e of [doc.documentElement, doc.body]) {
        if (view.getComputedStyle(e).backgroundImage !== "none") return true;
    }
    return walk(doc.body);
}

/**
 * For each page on screen, left to right (two in a spread), whether the
 * chapters show nothing on it. box is the reader's page area, which epub.js
 * splits evenly into pages. All false when there is nothing to look at yet (no
 * chapter, or one not laid out): only a page known to be empty is blank.
 */
export function blankPages(docs: Document[], box: HTMLElement, pages: number): boolean[] {
    const b = box.getBoundingClientRect();
    const width = b.width / pages;
    return Array.from({ length: pages }, (_, i) => {
        if (width < 1 || b.height < 1 || !docs.length) return false;
        // A pixel in from each edge: the next page's first line may just touch it.
        const left = b.left + i * width;
        const area: Area = { left: left + 1, top: b.top + 1, right: left + width - 1, bottom: b.bottom - 1 };
        return docs.every((doc) => docShowsSomething(doc, area) === false);
    });
}

/** Whether a whole chapter shows nothing, on whichever of its pages. */
export function chapterIsBlank(doc: Document): boolean {
    return docShowsSomething(doc, { left: -Infinity, top: -Infinity, right: Infinity, bottom: Infinity }) === false;
}
