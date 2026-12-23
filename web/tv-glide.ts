// Scrolling on a TV (tv.ts): the page and its rows glide to what's selected.
//
// Not the browser's own smooth scrolling. Aimed anew while it's under way (a
// held arrow, a quick second press), that starts again from where the page's
// scripts last saw it, which on a slow processor is behind what's on the
// screen, and from a standstill: the page steps back, then goes on. Here a
// new aim keeps the place and the speed.
//
// The page itself is where it's going at once, and what's in it slides there
// from where it was: an animation the browser runs apart from the scripts,
// so it stays smooth while they draw the next books. A row, whose scripts do
// little, is scrolled frame by frame.

/** How eagerly it follows: higher is quicker. At 12 a line of books takes about 0.4 s, most of it in the first half. */
const PULL = 12;
/** While an arrow is held: the selection would be off the screen before the page got there. */
const PULL_HELD = 24;

export interface Motion {
    at: number;
    speed: number; // px per second
}

/** Where a glide to target is after secs: a critically damped spring, which never swings past. */
export function follow({ at, speed }: Motion, target: number, secs: number, pull = PULL): Motion {
    const off = at - target;
    const drive = (speed + pull * off) * secs;
    const fade = Math.exp(-pull * secs);
    return { at: target + (off + drive) * fade, speed: (speed - pull * drive) * fade };
}

type Axis = "scrollTop" | "scrollLeft";

interface Glide extends Motion {
    el: Element;
    axis: Axis;
    target: number;
    /** What the browser made of the place last set (it rounds, and stops at the ends). */
    set: number;
}

const glides: Glide[] = [];
const still = matchMedia("(prefers-reduced-motion: reduce)");
let last = 0;

const find = (el: Element, axis: Axis): Glide | undefined => glides.find((g) => g.el === el && g.axis === axis);

// ---- the page --------------------------------------------------------------

const STEP_MS = 25;
/** About when what a key press changes reaches the screen. */
const SOON_MS = 25;

/** What slides, and how far from its place it was at the start (px down, px per second). */
let slide: { from: Motion; pull: number; animations: Animation[] } | null = null;
let pull = PULL;

/** Whether the page's next slides keep closer to the selection. */
export function followClosely(on: boolean): void {
    pull = on ? PULL_HELD : PULL;
}

const page = (): Element => document.scrollingElement ?? document.documentElement;

/** What scrolls with the page: not the bars, panels and popups fixed over it. */
const content = (): HTMLElement[] =>
    [...document.body.children].filter((e): e is HTMLElement => e instanceof HTMLElement && e.offsetHeight > 0 && /^(static|relative)$/.test(getComputedStyle(e).position));

/** Pages with something fixed or sticky inside what would slide: these jump. */
const canSlide = (): boolean => !still.matches && !document.querySelector(".agg-letters");

/** Readies what's in the page for sliding, or the first press has all of it to draw. */
export function readyToSlide(): void {
    if (canSlide()) for (const e of content()) e.style.willChange = "translate";
}

/** How far what's in the page is from its place at a time (performance.now's). */
function slidAt(time: number): Motion {
    if (!slide) return { at: 0, speed: 0 };
    const began = slide.animations[0]?.startTime;
    return typeof began === "number" ? follow(slide.from, 0, Math.max(0, time - began) / 1000, slide.pull) : slide.from;
}

/** Scrolls the page with set, and lets what's in it slide there. */
function slidePage(set: () => void): void {
    const p = page();
    const going = slide !== null;
    const at = performance.now() + SOON_MS;
    const was = slidAt(at);
    // Off while set measures.
    slide?.animations.forEach((a) => a.cancel());
    slide = null;
    const top = p.scrollTop;
    set();
    const from = { at: was.at + p.scrollTop - top, speed: was.speed };
    if (!canSlide() || (Math.abs(from.at) < 1 && Math.abs(from.speed) < 20)) return;
    const frames: string[] = [];
    let m = from;
    while (Math.abs(m.at) >= 0.5 || Math.abs(m.speed) >= 20) {
        frames.push(`0 ${m.at.toFixed(2)}px`);
        m = follow(m, 0, STEP_MS / 1000, pull);
    }
    frames.push("0 0px");
    const animations = content().map((e) => {
        e.style.willChange = "translate"; // also what came since readyToSlide
        const a = e.animate({ translate: frames }, { duration: (frames.length - 1) * STEP_MS, fill: "backwards" });
        if (going) a.startTime = at; // carries on from the one before, at that moment
        return a;
    });
    const mine = (slide = { from, pull, animations });
    animations[0]?.finished.then(
        () => {
            if (slide === mine) slide = null;
        },
        () => {}, // cancelled: another took over
    );
}

// ---- rows, and what scrolls by itself ----------------------------------------

/** px the element has still to go on that axis: 0 when it's at rest. */
export function toGo(el: Element, axis: Axis): number {
    if (el === page()) return axis === "scrollTop" ? slidAt(performance.now()).at : 0;
    const g = find(el, axis);
    return g ? g.target - g.at : 0;
}

export const gliding = (): boolean => glides.length > 0 || slide !== null;

function frame(now: number): void {
    const secs = Math.min(Math.max(now - last, 0), 100) / 1000;
    last = now;
    for (const g of [...glides]) {
        // Moved by something else too (a row dropping the cards it's long past): so is the way.
        const moved = g.el[g.axis] - g.set;
        if (Math.abs(moved) > 1) {
            g.at += moved;
            g.target += moved;
        }
        Object.assign(g, follow(g, g.target, secs));
        const there = Math.abs(g.target - g.at) < 0.5 && Math.abs(g.speed) < 20;
        g.el[g.axis] = there ? g.target : g.at;
        g.set = g.el[g.axis];
        if (there || !g.el.isConnected) glides.splice(glides.indexOf(g), 1);
    }
    if (glides.length) requestAnimationFrame(frame);
}

function glideTo(el: Element, axis: Axis, target: number): void {
    const g = find(el, axis);
    if (g) {
        g.target = target;
        return;
    }
    const at = el[axis];
    if (Math.abs(target - at) < 1) return;
    if (!glides.length) {
        last = performance.now();
        requestAnimationFrame(frame);
    }
    glides.push({ el, axis, at, speed: 0, target, set: at });
}

/** scrollIntoView, gliding: in everything it's in that scrolls. */
export function glideIntoView(e: Element, where: ScrollIntoViewOptions): void {
    if (still.matches) return e.scrollIntoView({ ...where, behavior: "instant" });
    slidePage(() => rowsIntoView(e, where));
}

function rowsIntoView(e: Element, where: ScrollIntoViewOptions): void {
    const was: { el: Element; top: number; left: number }[] = [];
    for (let el: Element | null = e.parentElement; el && el !== document.body; el = el.parentElement) {
        if (el.scrollHeight > el.clientHeight || el.scrollWidth > el.clientWidth) was.push({ el, top: el.scrollTop, left: el.scrollLeft });
    }
    // The browser works out where to (margins, edges, bars), and rows are put
    // back before anything is drawn.
    e.scrollIntoView({ ...where, behavior: "instant" });
    const to = was.map(({ el }) => ({ top: el.scrollTop, left: el.scrollLeft }));
    was.forEach(({ el, top, left }, i) => {
        if (to[i]!.top !== top) el.scrollTop = top;
        if (to[i]!.left !== left) el.scrollLeft = left;
        if (to[i]!.top !== top || find(el, "scrollTop")) glideTo(el, "scrollTop", to[i]!.top);
        if (to[i]!.left !== left || find(el, "scrollLeft")) glideTo(el, "scrollLeft", to[i]!.left);
    });
}

/** Scroll by so much, from where it's going already. */
export function glideBy(el: Element, px: number): void {
    if (el === page()) return slidePage(() => (el.scrollTop += px));
    const to = Math.max(0, Math.min(el.scrollTop + toGo(el, "scrollTop") + px, el.scrollHeight - el.clientHeight));
    if (still.matches) el.scrollTop = to;
    else glideTo(el, "scrollTop", to);
}
