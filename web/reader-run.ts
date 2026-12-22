/**
 * Chapters that run on in the EPUB reader's pages layout.
 *
 * epub.js holds one chapter at a time and starts each on a new screen, so a
 * spread's right page is blank after a chapter with an odd number of pages,
 * and a section with nothing in it (common before the contents) is a blank
 * screen. Here the next chapter is laid out right after the last page of the
 * one before, in the same strip of pages, a screen before it's needed;
 * sections with nothing in them take no room.
 *
 * The strip ("run") starts with the chapter that was displayed, on a left
 * page, and grows at its end as the reader nears it. Chapters left behind are
 * dropped once what is left still starts on a left page. Turning back past
 * the start begins a new run that ends with the chapter before, with enough
 * of the ones before that for it to end on a right page.
 *
 * It replaces next(), prev(), display(), moveTo() and some more on epub.js's view
 * manager. Scrolling, fixed-layout books and vertical writing are left to
 * epub.js as it is.
 */

import { chapterIsBlank } from "./reader-blank.js";

/** How long to wait for a chapter's styles (the content hooks), at most. */
const STYLED_MS = 1000;
/** How many more chapters turning back may lay out for the run to end on a right page. */
const MOST_BEHIND = 4;

export interface Run {
    /** The last page of the book's last chapter with anything in it is on screen. */
    atEnd(): boolean;
    /** The chapter with this spine index, if it's laid out. */
    contentsOf(index: number): EpubJS.Contents | null;
    /** The spine index of the chapter the strip starts with, if there's a strip. */
    first(): number | null;
    /**
     * The next display() starts the strip with this chapter, a little before
     * the one displayed: coming back to a place, a spread then has the same two
     * pages on it as before.
     */
    startWith(index: number | null): void;
}

export function runChaptersOn(rendition: EpubJS.Rendition): Run {
    let m!: EpubJS.Manager;
    /** Sections with nothing in them: laid out, but taking no room. */
    const empty = new WeakSet<EpubJS.View>();
    /** Chapters written vertically: they can't share a strip with the others. */
    const apart = new Set<number>();
    /** The chapter the screen starts in, and how far into it (px). */
    let at: { view: EpubJS.View; offset: number } | null = null;
    /** What startWith asked for. */
    let lead: number | null = null;
    /** Fills the strip up to whole screens. Kept last by its CSS order. */
    const spacer = document.createElement("div");
    spacer.className = "r-run-end";

    const runs = (): boolean => m.isPaginated && m.settings.axis === "horizontal" && m.layout.name === "reflowable";
    const rtl = (): boolean => m.settings.direction === "rtl";
    const screen = (): number => m.layout.delta;

    // ---- the strip: px from its start, whichever way the book reads ----

    const width = (v: EpubJS.View): number => (empty.has(v) ? 0 : v.width() || 0);
    const total = (): number => m.views.all().reduce((sum, v) => sum + width(v), 0);
    const startOf = (view: EpubJS.View): number => {
        let x = 0;
        for (const v of m.views.all()) {
            if (v === view) break;
            x += width(v);
        }
        return x;
    };
    const lastScreen = (): number => Math.max(0, Math.ceil((total() - 1) / screen()) - 1) * screen();
    const position = (): number => Math.abs(m.container.scrollLeft);
    /** Shows the screen holding x. */
    const goTo = (x: number): void => {
        fit();
        const to = Math.min(lastScreen(), Math.max(0, Math.floor((x + 0.5) / screen()) * screen()));
        m.scrollTo(rtl() ? -to : to, 0, true);
        mark(to);
    };
    const mark = (x: number): void => {
        at = null;
        let start = 0;
        for (const v of m.views.all()) {
            const end = start + width(v);
            if (end > x + 1) {
                at = { view: v, offset: x - start };
                return;
            }
            start = end;
        }
    };
    /** Makes the strip a whole number of screens, so the last one can be scrolled to. */
    const fit = (): void => {
        if (!runs()) {
            spacer.remove();
            return;
        }
        spacer.style.width = `${Math.max(0, lastScreen() + screen() - total())}px`;
        if (spacer.parentNode !== m.container) m.container.append(spacer);
    };
    const remeasure = (): void => {
        for (const v of m.views.all()) if (!empty.has(v)) v.contents?.resizeCheck();
    };

    /**
     * epub.js rounds a chapter's width to whole px, then up to whole pages. A
     * spread of an odd width has pages of half a px, so a chapter could be
     * taken for half a px over its last page, and got an empty one after it.
     */
    function wholePages(contents: EpubJS.Contents): void {
        const measure = contents.textWidth.bind(contents);
        contents.textWidth = () => {
            const w = measure();
            const page = m.layout.pageWidth;
            const pages = Math.round(w / page);
            return runs() && pages > 0 && Math.abs(w - pages * page) <= 1 ? pages * page : w;
        };
    }

    // ---- laying chapters out ----

    const styled = new WeakMap<EpubJS.View, () => void>();
    rendition.on("rendered", (_section, view) => styled.get(view)?.());

    /**
     * Counting the book's pages (and search) loads and unloads every chapter in
     * the background; one unloaded while it's laid out came up as the word
     * "undefined". Unloading waits until release is called.
     */
    function keepLoaded(section: EpubJS.Section): () => void {
        const unload = section.unload.bind(section);
        let asked = false;
        section.unload = () => {
            asked = true;
        };
        return () => {
            section.unload = unload;
            if (asked) unload();
        };
    }

    /** Lays a chapter out at the end (or start) of the strip, with the reader's styles on. Not shown yet. */
    async function lay(section: EpubJS.Section, atStart = false): Promise<EpubJS.View> {
        const release = keepLoaded(section);
        const loaded = (atStart ? m.prepend(section) : m.append(section)).finally(release);
        const view = (atStart ? m.views.first() : m.views.last()) as EpubJS.View;
        const ready = new Promise<void>((resolve) => {
            styled.set(view, resolve);
            setTimeout(resolve, STYLED_MS);
        });
        await loaded;
        await ready;
        if (runs() && view.contents) {
            wholePages(view.contents);
            view.contents.resizeCheck();
            view.expand();
            if (chapterIsBlank(view.contents.document)) {
                empty.add(view);
                view.element.classList.add("r-run-empty");
            }
        }
        return view;
    }

    /** Lays out a chapter beside the ones there. Null when there's none that way, or it can't be. */
    async function extend(dir: 1 | -1): Promise<EpubJS.View | null> {
        const end = (): EpubJS.View | undefined => (dir > 0 ? m.views.last() : m.views.first());
        const was = end();
        const section = dir > 0 ? was?.section.next() : was?.section.prev();
        if (!section || apart.has(section.index)) return null;
        try {
            const view = await lay(section, dir < 0);
            if (runs()) return view;
            apart.add(section.index);
            m.views.remove(view);
            m.updateAxis("horizontal");
            m.updateLayout();
        } catch (e) {
            // Turning to it tries again.
            console.warn("loading a chapter ahead failed:", e);
            const failed = end();
            if (failed && failed !== was) m.views.remove(failed);
        }
        return null;
    }

    /** Lays out the chapters that follow until the strip reaches x, or the book ends. */
    async function fill(x: number): Promise<void> {
        while (runs() && total() < x - 1) {
            const view = await extend(1);
            if (!view) break;
            view.show();
            fit();
        }
        fit();
    }
    /** Whether the strip ends with a whole screen. */
    const even = (): boolean => lastScreen() + screen() - total() < 1;

    /** Drops chapters more than a screen behind, when the rest still starts on a left page. */
    function trim(): void {
        const x = position();
        let sum = 0;
        let count = 0;
        let cut = 0;
        m.views.all().forEach((v, i) => {
            sum += width(v);
            const over = sum % screen();
            if (sum > 0 && sum <= x - screen() + 1 && Math.min(over, screen() - over) < 1) {
                count = i + 1;
                cut = sum;
            }
        });
        if (!count) return;
        for (const v of m.views.all().slice(0, count)) m.views.remove(v);
        goTo(x - cut);
    }

    /**
     * Starts a new run with section, or the nearest one that way (dir) with
     * something in it: at target or its start, or going back at its last
     * screen. With nothing that way, the nearest the other way.
     */
    async function begin(section: EpubJS.Section, dir: 1 | -1, target?: string, from: number | null = null): Promise<void> {
        let turned = false;
        for (let s = section; ; ) {
            m.clear();
            m.updateLayout();
            at = null;
            const view = await lay(s);
            if (!runs()) {
                fit();
                break;
            }
            const next = dir > 0 ? s.next() : s.prev();
            if (empty.has(view) && (next || !turned)) {
                if (next) s = next;
                else {
                    turned = true;
                    dir = -dir as 1 | -1;
                    const back = dir > 0 ? section.next() : section.prev();
                    if (!back) {
                        unhide(view);
                        break;
                    }
                    s = back;
                }
                continue;
            }
            unhide(view); // the whole book is blank: shown as it is
            for (let i = 0; dir < 0 && !even() && i < MOST_BEHIND; i++) if (!(await extend(-1))) break;
            for (let i = 0; from !== null && s === section && (m.views.first()?.section.index ?? 0) > from && i < MOST_BEHIND; i++) if (!(await extend(-1))) break;
            goTo(target && s === section ? placeOf(view, target) : dir > 0 ? startOf(view) : lastScreen());
            break;
        }
        m.views.show();
        if (runs()) await fill(position() + screen());
    }
    function unhide(view: EpubJS.View): void {
        empty.delete(view);
        view.element.classList.remove("r-run-empty");
        fit();
    }

    /** Where a place (a CFI or #id) in a laid out chapter is in the strip. */
    function placeOf(view: EpubJS.View, target: string): number {
        const { left } = view.locationOf(target);
        return startOf(view) + Math.max(0, rtl() ? width(view) - left - 1 : left);
    }

    // ---- in place of the manager's own ----

    function install(manager: EpubJS.Manager): void {
        m = manager;
        const own = {
            next: m.next.bind(m),
            prev: m.prev.bind(m),
            display: m.display.bind(m),
            moveTo: m.moveTo.bind(m),
            isVisible: m.isVisible.bind(m),
            afterResized: m.afterResized.bind(m),
            counter: m.counter.bind(m),
        };
        m.viewSettings.forceEvenPages = false;

        m.next = () => {
            if (!runs()) return own.next();
            const x = position() + screen();
            if (x <= lastScreen() + 1) {
                goTo(x);
                return fill(x + screen());
            }
            const section = m.views.last()?.section.next();
            return section ? begin(section, 1) : undefined;
        };
        m.prev = () => {
            if (!runs()) return own.prev();
            const x = position();
            if (x >= 1) {
                goTo(x - screen());
                return;
            }
            const section = m.views.first()?.section.prev();
            return section ? begin(section, -1) : undefined;
        };
        m.display = async (section, target) => {
            const place = typeof target === "string" && target !== section.href ? target : undefined;
            const from = lead;
            lead = null;
            if (runs()) {
                const view = m.views.find(section);
                if (view && !empty.has(view) && (place || startOf(view) === 0) && (from === null || m.views.first()?.section.index === from)) {
                    remeasure();
                    goTo(place ? placeOf(view, place) : 0);
                    return fill(position() + screen());
                }
                await begin(section, 1, place, from);
                if (runs()) return;
                // Written vertically, as it turns out: epub.js goes to the place.
            }
            fit();
            await own.display(section, target);
        };
        // Called with a place within the chapter the screen starts in.
        m.moveTo = (place, viewWidth) => {
            if (!runs()) return own.moveTo(place, viewWidth);
            if (at) goTo(startOf(at.view) + place.left);
        };
        // A chapter that only touches the edge of the screen (scroll offsets
        // sit on device pixels) isn't on it.
        m.isVisible = (view, before, after, box) => (runs() ? own.isVisible(view, before - 2, after - 2, box) : own.isVisible(view, before, after, box));
        // epub.js scrolls on by what a chapter put before the others takes up: afterResized does.
        m.counter = (size) => {
            if (!runs()) own.counter(size);
        };
        // Text that reflowed made a chapter longer or shorter: stay where we were.
        m.afterResized = (view) => {
            own.afterResized(view);
            if (!runs() || !at) return;
            fit();
            const x = startOf(at.view) + at.offset;
            if (Math.abs(x - position()) >= 1) goTo(x);
        };
    }
    void rendition.q.enqueue(() => {
        if (rendition.manager) install(rendition.manager);
    });

    // A screen ahead, once the page turned to is up.
    rendition.on("relocated", () => {
        if (!runs()) return;
        void rendition.q
            .enqueue(async () => {
                if (!runs() || !m.views.length) return;
                await fill(position() + 2 * screen());
                trim();
            })
            .catch((e: unknown) => console.error(e));
    });

    return {
        atEnd() {
            if (!m || !runs()) return false;
            const last = m.views.last();
            return !!last && !last.section.next() && position() >= lastScreen() - 1;
        },
        contentsOf(index) {
            return rendition.getContents().find((c) => c.sectionIndex === index) ?? null;
        },
        first: () => (m && runs() ? (m.views.first()?.section.index ?? null) : null),
        startWith(index) {
            lead = index;
        },
    };
}
