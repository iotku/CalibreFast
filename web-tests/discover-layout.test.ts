import { describe, expect, test } from "bun:test";
import {
    cleanLayout,
    DEFAULT_ORDER,
    effectiveSectionStyle,
    isBeside,
    isUpNextUndocked,
    mergeOrder,
    normalizeOrder,
    updateSectionStyle,
} from "../web/discover-layout.ts";

describe("discover-layout", () => {
    test("mergeOrder places New from what you follow above Finish what you started when saved that way", () => {
        const fixed = DEFAULT_ORDER.filter((id) => id !== "pins");
        const saved = ["k:followed", "k:unfinished", "k:because", "k:recommended", "k:shuffle", "k:latest", "k:shelves", "k:tags"];
        const merged = mergeOrder(saved, fixed, []);
        expect(merged.indexOf("k:followed")).toBe(0);
        expect(merged.indexOf("k:unfinished")).toBe(1);
    });

    test("normalizeOrder removes duplicate IDs case-insensitively and invalid entries", () => {
        // Regression test: drag-and-drop ghost element used to cause duplicate IDs -> 400 Bad Request
        expect(normalizeOrder(["k:followed", "k:unfinished", "k:followed", "t:Sci-Fi", "t:sci-fi", "", "bad"])).toEqual([
            "k:followed",
            "k:unfinished",
            "t:Sci-Fi",
        ]);
    });

    test("cleanLayout validates and normalizes order, hidden, and per-section styles", () => {
        const cleaned = cleanLayout({
            order: ["k:followed", "k:FOLLOWED", "s:7", "invalid"],
            hidden: ["tags", "tags", "reading", "unfinished"],
            sections: {
                "k:followed": { size: "large", layout: "grid" },
                "k:FOLLOWED": { size: "compact" },
                "s:7": { size: "huge", layout: "masonry" },
                "t:Fantasy": { size: "compact" },
                "r:Dune": { beside: true },
                "s:8": { beside: "yes" },
                bad: { size: "large" },
            },
        });
        expect(cleaned).toEqual({
            order: ["k:followed", "s:7"],
            hidden: ["tags", "unfinished"],
            sections: {
                "k:followed": { size: "large", layout: "grid" },
                "t:Fantasy": { size: "compact" },
                "r:Dune": { beside: true },
            },
        });
    });

    test("updateSectionStyle keeps beside apart from size and layout, and prunes it when off", () => {
        let l = cleanLayout({ order: ["k:followed", "k:latest"], hidden: [] });
        l = updateSectionStyle(l, "k:latest", { beside: true });
        expect(isBeside(l, "k:latest")).toBe(true);
        l = updateSectionStyle(l, "k:latest", { size: "large" });
        expect(l.sections?.["k:latest"]).toEqual({ size: "large", beside: true });
        l = updateSectionStyle(l, "k:latest", { size: "normal", beside: false });
        expect(l.sections?.["k:latest"]).toBeUndefined();
        expect(isBeside(l, "k:latest")).toBe(false);
    });

    test("effectiveSectionStyle defaults k:unfinished to compact strip and others to normal strip", () => {
        const empty = cleanLayout(null);
        expect(effectiveSectionStyle(empty, "k:unfinished")).toEqual({ size: "compact", layout: "strip" });
        expect(effectiveSectionStyle(empty, "k:followed")).toEqual({ size: "normal", layout: "strip" });
    });

    test("updateSectionStyle sets independent per-section sizes and layouts and prunes defaults", () => {
        let l = cleanLayout({ order: ["k:followed", "k:unfinished"], hidden: [] });
        l = updateSectionStyle(l, "k:followed", { size: "large" });
        l = updateSectionStyle(l, "k:followed", { layout: "grid" });
        l = updateSectionStyle(l, "k:unfinished", { size: "normal" });
        expect(effectiveSectionStyle(l, "k:followed")).toEqual({ size: "large", layout: "grid" });
        expect(effectiveSectionStyle(l, "k:unfinished")).toEqual({ size: "normal", layout: "strip" });

        // Setting back to defaults prunes the entry
        l = updateSectionStyle(l, "k:followed", { size: "normal", layout: "strip" });
        expect(l.sections?.["k:followed"]).toBeUndefined();
        expect(l.sections?.["k:unfinished"]).toEqual({ size: "normal" });
    });

    test("Up next docking state uses explicit k:wanted layout and keeps legacy layouts docked", () => {
        // Legacy layout with k:wanted in order stays docked unless layout is explicitly strip/grid
        const legacy = cleanLayout({ order: ["k:wanted", "k:followed"], hidden: [] });
        expect(isUpNextUndocked(legacy)).toBe(false);

        const undocked = updateSectionStyle(legacy, "k:wanted", { layout: "strip" });
        expect(isUpNextUndocked(undocked)).toBe(true);
        expect(undocked.sections?.["k:wanted"]).toEqual({ layout: "strip" });

        const gridUpNext = updateSectionStyle(undocked, "k:wanted", { size: "large", layout: "grid" });
        expect(isUpNextUndocked(gridUpNext)).toBe(true);
        expect(effectiveSectionStyle(gridUpNext, "k:wanted")).toEqual({ size: "large", layout: "grid" });

        const redocked = updateSectionStyle(gridUpNext, "k:wanted", { layout: "" });
        expect(isUpNextUndocked(redocked)).toBe(false);
    });
});
