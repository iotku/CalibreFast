import { beforeEach, describe, expect, test } from "bun:test";
import {
    bookPdfFilter,
    isLightPixels,
    pdfFilterLabel,
    resolvePdfFilter,
    saveBookPdfFilter,
    togglePdfFilter,
    type PdfFilterChoice,
} from "../web/pdf-filter.ts";

function installStorage(): Map<string, string> {
    const store = new Map<string, string>();
    (globalThis as unknown as { localStorage: Storage }).localStorage = {
        get length() {
            return store.size;
        },
        clear() {
            store.clear();
        },
        getItem(k: string) {
            return store.get(k) ?? null;
        },
        key(i: number) {
            return [...store.keys()][i] ?? null;
        },
        removeItem(k: string) {
            store.delete(k);
        },
        setItem(k: string, v: string) {
            store.set(k, v);
        },
    };
    return store;
}

function solidPixels(count: number, r: number, g: number, b: number): Uint8ClampedArray {
    const out = new Uint8ClampedArray(count * 4);
    for (let i = 0; i < out.length; i += 4) {
        out[i] = r;
        out[i + 1] = g;
        out[i + 2] = b;
        out[i + 3] = 255;
    }
    return out;
}

describe("resolvePdfFilter", () => {
    test("passes through explicit filter settings regardless of theme", () => {
        expect(resolvePdfFilter("off", "dark", true)).toBe("off");
        expect(resolvePdfFilter("sepia", "black", true)).toBe("sepia");
        expect(resolvePdfFilter("dark", "light", false)).toBe("dark");
        expect(resolvePdfFilter("black", "light", false)).toBe("black");
    });

    test("resolves auto against reader theme and system dark preference", () => {
        expect(resolvePdfFilter("auto", "light", true)).toBe("off");
        expect(resolvePdfFilter("auto", "sepia", false)).toBe("sepia");
        expect(resolvePdfFilter("auto", "dark", false)).toBe("dark");
        expect(resolvePdfFilter("auto", "black", false)).toBe("black");
        expect(resolvePdfFilter("auto", "auto", false)).toBe("off");
        expect(resolvePdfFilter("auto", "auto", true)).toBe("dark");
    });
});

describe("togglePdfFilter & pdfFilterLabel", () => {
    test("toggles between off and last active filter", () => {
        expect(togglePdfFilter("off", "dark")).toBe("dark");
        expect(togglePdfFilter("off", "sepia")).toBe("sepia");
        expect(togglePdfFilter("dark", "dark")).toBe("off");
        expect(togglePdfFilter("auto", "auto")).toBe("off");
    });

    test("formats labels for direct and auto modes", () => {
        expect(pdfFilterLabel("off", "off")).toBe("Original");
        expect(pdfFilterLabel("sepia", "sepia")).toBe("Sepia");
        expect(pdfFilterLabel("dark", "dark")).toBe("Dark");
        expect(pdfFilterLabel("black", "black")).toBe("Black");
        expect(pdfFilterLabel("auto", "dark")).toBe("Auto (Dark)");
        expect(pdfFilterLabel("auto", "off")).toBe("Auto (Original)");
    });
});

describe("isLightPixels", () => {
    test("returns false for empty pixel buffer", () => {
        expect(isLightPixels(new Uint8ClampedArray(0))).toBe(false);
    });

    test("identifies white and off-white paper as light", () => {
        expect(isLightPixels(solidPixels(64, 255, 255, 255))).toBe(true);
        expect(isLightPixels(solidPixels(64, 240, 234, 214))).toBe(true); // warm/cream scan
    });

    test("identifies white page with 30% dark text/diagram as light", () => {
        const px = solidPixels(100, 255, 255, 255);
        for (let i = 0; i < 30 * 4; i += 4) {
            px[i] = 20;
            px[i + 1] = 20;
            px[i + 2] = 20;
        }
        expect(isLightPixels(px)).toBe(true);
    });

    test("identifies dark-mode PDF and dark covers as not light", () => {
        expect(isLightPixels(solidPixels(64, 30, 30, 32))).toBe(false);
        const darkWithWhiteText = solidPixels(100, 25, 25, 28);
        for (let i = 0; i < 20 * 4; i += 4) {
            darkWithWhiteText[i] = 230;
            darkWithWhiteText[i + 1] = 230;
            darkWithWhiteText[i + 2] = 230;
        }
        expect(isLightPixels(darkWithWhiteText)).toBe(false);
    });
});

describe("per-book storage (bookPdfFilter / saveBookPdfFilter)", () => {
    let store: Map<string, string>;

    beforeEach(() => {
        store = installStorage();
    });

    test("falls back to global preference when a book has no saved override", () => {
        const fallback: PdfFilterChoice = { filter: "dark", lightOnly: true };
        expect(bookPdfFilter("book-a", fallback)).toEqual(fallback);
    });

    test("persists per-book choices independently of other books", () => {
        const fallback: PdfFilterChoice = { filter: "off", lightOnly: false };
        saveBookPdfFilter("book-a", { filter: "dark", lightOnly: true });
        expect(bookPdfFilter("book-a", fallback)).toEqual({ filter: "dark", lightOnly: true });
        expect(bookPdfFilter("book-b", fallback)).toEqual(fallback);
    });

    test("ignores malformed or invalid stored entries", () => {
        store.set("cf-pdf-filter", "{not valid json");
        expect(bookPdfFilter("book-a", { filter: "off", lightOnly: false })).toEqual({ filter: "off", lightOnly: false });

        store.set("cf-pdf-filter", JSON.stringify({ "book-a": { filter: "neon", lightOnly: true } }));
        expect(bookPdfFilter("book-a", { filter: "sepia", lightOnly: false })).toEqual({ filter: "sepia", lightOnly: false });
    });
});
