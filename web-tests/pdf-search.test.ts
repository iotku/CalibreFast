import { describe, expect, test } from "bun:test";
import { searchPageItems } from "../web/pdf-search.ts";
import type { PdfTextItem } from "../web/pdf-text.ts";

function item(str: string, x: number, top: number, w: number, h = 12, eol = false): PdfTextItem {
    return { str, x, top, w, h, eol };
}

describe("searchPageItems", () => {
    test("finds case-insensitive matches across separate text items with merged line rects", () => {
        const items: PdfTextItem[] = [
            item("The quick", 50, 100, 60),
            item("brown fox", 116, 100, 60),
            item("jumps over", 182, 100, 70, 12, true),
            item("the lazy dog.", 50, 118, 80, 12, true),
        ];

        const hits = searchPageItems(items, 3, "QUICK BROWN");
        expect(hits.length).toBe(1);
        expect(hits[0].page).toBe(3);
        expect(hits[0].excerpt.slice(hits[0].matchStart, hits[0].matchStart + hits[0].matchLen)).toBe("quick brown");
        // Both items sit on the same line -> merged into a single highlight rect.
        expect(hits[0].rects.length).toBe(1);
        const [x0, y0, x1, y1] = hits[0].rects[0];
        expect(y0).toBe(100);
        expect(y1).toBe(112);
        // Starts around "quick" (4/9 into "The quick") and ends around "brown" (5/9 into "brown fox").
        expect(x0).toBeGreaterThan(70);
        expect(x1).toBeLessThan(160);
    });

    test("matches ligatures (NFKC) and hyphenated line breaks", () => {
        const items: PdfTextItem[] = [
            item("A ﬁne exam-", 50, 100, 70, 12, true),
            item("ple of typography.", 50, 118, 110, 12, true),
        ];

        const lig = searchPageItems(items, 1, "fine");
        expect(lig.length).toBe(1);
        expect(lig[0].excerpt.slice(lig[0].matchStart, lig[0].matchStart + lig[0].matchLen)).toBe("fine");
        expect(lig[0].rects.length).toBe(1);

        const hyph = searchPageItems(items, 1, "example");
        expect(hyph.length).toBe(1);
        expect(hyph[0].excerpt.slice(hyph[0].matchStart, hyph[0].matchStart + hyph[0].matchLen)).toBe("example");
        // Spans two lines -> two separate line rects.
        expect(hyph[0].rects.length).toBe(2);
        expect(hyph[0].rects[0][1]).toBe(100);
        expect(hyph[0].rects[1][1]).toBe(118);
    });

    test("trims long excerpts with ellipses and honors maxHits", () => {
        const lead = "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda ";
        const tail = " mu nu xi omicron pi rho sigma tau upsilon phi chi psi omega";
        const items: PdfTextItem[] = [
            item(`${lead}target${tail} target again`, 20, 40, 400, 12, true),
        ];

        const all = searchPageItems(items, 7, "target");
        expect(all.length).toBe(2);
        expect(all[0].excerpt.startsWith("…")).toBe(true);
        expect(all[0].excerpt.endsWith("…")).toBe(true);
        expect(all[0].excerpt.slice(all[0].matchStart, all[0].matchStart + all[0].matchLen)).toBe("target");

        const capped = searchPageItems(items, 7, "target", 1);
        expect(capped.length).toBe(1);
    });

    test("returns empty for blank queries or empty pages", () => {
        const items = [item("Hello world", 10, 10, 80, 12, true)];
        expect(searchPageItems(items, 1, "   ")).toEqual([]);
        expect(searchPageItems([], 1, "hello")).toEqual([]);
        expect(searchPageItems(items, 1, "missing")).toEqual([]);
    });
});
