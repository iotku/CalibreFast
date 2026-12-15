import { describe, expect, test } from "bun:test";
import { clipChromeToViewport, computeScrollDelta, rangeRectsInViewport, unionRect, type Insets, type Rect } from "../web/pdf-scroll.ts";

const VP: Rect = { top: 0, bottom: 800, left: 0, right: 1200 };
const CHROME_SHOWN: Insets = { top: 62, bottom: 140, left: 0, right: 0 };
const CHROME_HIDDEN: Insets = { top: 0, bottom: 0, left: 0, right: 0 };

describe("unionRect", () => {
    test("encloses all lines of a multi-line sentence", () => {
        const u = unionRect([
            { top: 500, bottom: 520, left: 100, right: 900 },
            { top: 528, bottom: 548, left: 80, right: 920 },
            { top: 556, bottom: 576, left: 80, right: 420 },
        ]);
        expect(u).toEqual({ top: 500, bottom: 576, left: 80, right: 920 });
    });

    test("ignores zero-area rects and returns null when empty", () => {
        expect(unionRect([])).toBeNull();
        expect(unionRect([{ top: 10, bottom: 10, left: 20, right: 20 }])).toBeNull();
        expect(
            unionRect([
                { top: 10, bottom: 10, left: 20, right: 20 },
                { top: 100, bottom: 120, left: 50, right: 200 },
            ]),
        ).toEqual({ top: 100, bottom: 120, left: 50, right: 200 });
    });
});

describe("computeScrollDelta", () => {
    test("scrolls down enough for a multi-line sentence to clear bottom chrome plus wiggle room", () => {
        // safeTop = 62, safeBottom = 660, safeHeight = 598 -> padY = round(598 * 0.12) = 72
        // bandBottom = 660 - 72 = 588
        // Sentence spans y = 560..640 (first line is above safeBottom, rest is near/behind TTS bar).
        const res = computeScrollDelta({
            viewport: VP,
            target: { top: 560, bottom: 640, left: 100, right: 900 },
            chrome: CHROME_SHOWN,
            overflow: { x: false, y: true },
        });
        expect(res.dx).toBe(0);
        expect(res.padY).toBe(72);
        expect(res.dy).toBe(640 - (660 - 72));
        // After scrolling down by dy, the entire sentence sits inside [safeTop + padY, safeBottom - padY].
        expect(560 - res.dy).toBeGreaterThanOrEqual(62 + res.padY);
        expect(640 - res.dy).toBeLessThanOrEqual(660 - res.padY);
    });

    test("does not scroll when the entire sentence plus wiggle room is already in the safe band", () => {
        const res = computeScrollDelta({
            viewport: VP,
            target: { top: 250, bottom: 320, left: 100, right: 900 },
            chrome: CHROME_SHOWN,
            overflow: { x: false, y: true },
        });
        expect(res.dx).toBe(0);
        expect(res.dy).toBe(0);
    });

    test("scrolls up when sentence is obscured by or too close to the top bar", () => {
        // safeTop = 62, padY = 72 -> bandTop = 134
        const res = computeScrollDelta({
            viewport: VP,
            target: { top: 40, bottom: 90, left: 100, right: 900 },
            chrome: CHROME_SHOWN,
            overflow: { x: false, y: true },
        });
        expect(res.dy).toBe(40 - (62 + 72));
        expect(40 - res.dy).toBe(134);
    });

    test("uses full viewport height with wiggle room when reader bars are hidden", () => {
        // safeTop = 0, safeBottom = 800, safeHeight = 800 -> padY = 96, bandBottom = 704
        const res = computeScrollDelta({
            viewport: VP,
            target: { top: 680, bottom: 750, left: 100, right: 900 },
            chrome: CHROME_HIDDEN,
            overflow: { x: false, y: true },
        });
        expect(res.padY).toBe(96);
        expect(res.dy).toBe(750 - 704);
    });

    test("centers a tall sentence that fits in safeHeight but not with full wiggle room", () => {
        // Landscape phone: viewport 0..375, chrome top 48 + bottom 140 -> safeTop = 48, safeBottom = 235, safeHeight = 187
        // Sentence height = 160 (fits in 187, remaining = 27 -> effPad = 13)
        const res = computeScrollDelta({
            viewport: { top: 0, bottom: 375, left: 0, right: 800 },
            target: { top: 150, bottom: 310, left: 50, right: 700 },
            chrome: { top: 48, bottom: 140, left: 0, right: 0 },
            overflow: { x: false, y: true },
        });
        const newTop = 150 - res.dy;
        const newBottom = 310 - res.dy;
        expect(newTop).toBeGreaterThanOrEqual(48);
        expect(newBottom).toBeLessThanOrEqual(235);
    });

    test("aligns the top of an oversized sentence that is taller than the unobstructed viewport", () => {
        // safeTop = 48, safeBottom = 235, safeHeight = 187, smallPad = min(16, floor(187 * 0.08)) = 14
        const res = computeScrollDelta({
            viewport: { top: 0, bottom: 375, left: 0, right: 800 },
            target: { top: 200, bottom: 450, left: 50, right: 700 },
            chrome: { top: 48, bottom: 140, left: 0, right: 0 },
            overflow: { x: false, y: true },
        });
        expect(200 - res.dy).toBe(48 + 14);
    });

    test("scrolls horizontally when zoomed past width and respects open sidebar inset", () => {
        // viewport 0..1200, sidebar right = 340 -> safeRight = 860, safeWidth = 860 -> padX = round(860 * 0.08) = 69
        // bandRight = 860 - 69 = 791
        const res = computeScrollDelta({
            viewport: VP,
            target: { top: 250, bottom: 290, left: 600, right: 900 },
            chrome: { top: 62, bottom: 140, left: 0, right: 340 },
            overflow: { x: true, y: true },
        });
        expect(res.dy).toBe(0);
        expect(res.dx).toBe(900 - (860 - 69));
    });

    test("never scrolls axes that do not overflow", () => {
        const res = computeScrollDelta({
            viewport: VP,
            target: { top: 750, bottom: 820, left: 1100, right: 1300 },
            chrome: CHROME_SHOWN,
            overflow: { x: false, y: false },
        });
        expect(res.dx).toBe(0);
        expect(res.dy).toBe(0);
    });

    test("centers the sentence vertically in the unobstructed viewport when alignY is center", () => {
        // safeTop = 62, safeBottom = 670 -> safeCenter = 366
        // Sentence spans 500..548 -> targetCenter = 524 -> dy = 524 - 366 = 158
        const epubVp: Rect = { top: 58, bottom: 734, left: 72, right: 1128 };
        const chrome = clipChromeToViewport(epubVp, { top: 62, bottom: 130, left: 0, right: 0 }, { width: 1200, height: 800 });
        const res = computeScrollDelta({
            viewport: epubVp,
            target: { top: 500, bottom: 548, left: 80, right: 1000 },
            chrome,
            overflow: { x: false, y: true },
            alignY: "center",
        });
        expect(res.dx).toBe(0);
        expect(res.dy).toBe(158);
        expect((500 - res.dy + (548 - res.dy)) / 2).toBe(366);
    });

    test("aligns the top of an oversized sentence even when alignY is center", () => {
        // Landscape phone: safeTop = 48, safeBottom = 235, safeHeight = 187, smallPad = 14
        const res = computeScrollDelta({
            viewport: { top: 0, bottom: 375, left: 0, right: 800 },
            target: { top: 200, bottom: 450, left: 50, right: 700 },
            chrome: { top: 48, bottom: 140, left: 0, right: 0 },
            overflow: { x: false, y: true },
            alignY: "center",
        });
        expect(200 - res.dy).toBe(48 + 14);
    });
});

describe("clipChromeToViewport", () => {
    test("preserves full chrome insets when viewport fills the window (PDF)", () => {
        const clipped = clipChromeToViewport(VP, { top: 62, bottom: 140, left: 0, right: 340 }, { width: 1200, height: 800 });
        expect(clipped).toEqual({ top: 62, bottom: 140, left: 0, right: 340 });
    });

    test("clips chrome to only the portion overlapping an inset EPUB container", () => {
        // Desktop EPUB #reader-container: inset 58px from top, 66px from bottom, 72px on sides.
        const epubVp: Rect = { top: 58, bottom: 734, left: 72, right: 1128 };
        // Top bar + handle = 62px (4px overlap); bottom bar + floating TTS bar = 130px (64px overlap).
        const clipped = clipChromeToViewport(epubVp, { top: 62, bottom: 130, left: 0, right: 0 }, { width: 1200, height: 800 });
        expect(clipped).toEqual({ top: 4, bottom: 64, left: 0, right: 0 });
    });

    test("returns zero overlap when bars stay outside the EPUB container", () => {
        const epubVp: Rect = { top: 58, bottom: 734, left: 72, right: 1128 };
        const clipped = clipChromeToViewport(epubVp, { top: 48, bottom: 56, left: 0, right: 0 }, { width: 1200, height: 800 });
        expect(clipped).toEqual({ top: 0, bottom: 0, left: 0, right: 0 });
    });

    test("scrolls a sentence cut off at the bottom of an EPUB scrolled viewport cleanly into view", () => {
        const epubVp: Rect = { top: 58, bottom: 734, left: 72, right: 1128 };
        const chrome = clipChromeToViewport(epubVp, { top: 62, bottom: 130, left: 0, right: 0 }, { width: 1200, height: 800 });
        // safeTop = 62, safeBottom = 670, safeHeight = 608 -> padY = round(608 * 0.12) = 73, bandBottom = 597
        // Sentence starts on screen at 710 and is cut off past 734 down to 765.
        const res = computeScrollDelta({
            viewport: epubVp,
            target: { top: 710, bottom: 765, left: 80, right: 1000 },
            chrome,
            overflow: { x: false, y: true },
        });
        expect(res.dx).toBe(0);
        expect(res.padY).toBe(73);
        expect(res.dy).toBe(765 - 597);
        expect(710 - res.dy).toBeGreaterThanOrEqual(62 + res.padY);
        expect(765 - res.dy).toBeLessThanOrEqual(670 - res.padY);
    });
});

describe("rangeRectsInViewport", () => {
    test("offsets iframe-local range client rects into host-window coordinates", () => {
        const fakeRange = {
            startContainer: {
                ownerDocument: {
                    defaultView: {
                        frameElement: {
                            getBoundingClientRect: () => ({ top: -942, left: 72, bottom: 4058, right: 1128 }),
                        },
                    },
                },
            },
            getClientRects: () => [
                { top: 1600, bottom: 1624, left: 10, right: 900 },
                { top: 1628, bottom: 1652, left: 10, right: 420 },
            ],
            getBoundingClientRect: () => ({ top: 1600, bottom: 1652, left: 10, right: 900 }),
        } as unknown as Range;

        const rects = rangeRectsInViewport(fakeRange);
        expect(rects).toEqual([
            { top: 658, bottom: 682, left: 82, right: 972 },
            { top: 686, bottom: 710, left: 82, right: 492 },
        ]);
        expect(unionRect(rects)).toEqual({ top: 658, bottom: 710, left: 82, right: 972 });
    });

    test("falls back to getBoundingClientRect when getClientRects is empty", () => {
        const fakeRange = {
            startContainer: {
                ownerDocument: {
                    defaultView: {
                        frameElement: {
                            getBoundingClientRect: () => ({ top: 100, left: 50, bottom: 900, right: 850 }),
                        },
                    },
                },
            },
            getClientRects: () => [],
            getBoundingClientRect: () => ({ top: 20, bottom: 44, left: 0, right: 300 }),
        } as unknown as Range;

        expect(rangeRectsInViewport(fakeRange)).toEqual([{ top: 120, bottom: 144, left: 50, right: 350 }]);
    });
});
