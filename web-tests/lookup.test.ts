import { describe, expect, test } from "bun:test";
import { bareWords, languageCode, lookupLinks, plainText } from "../web/lookup.ts";

const labels = (text: string): string[] => lookupLinks(text, "en-US").map((l) => l.label);

describe("look up", () => {
    test("a word goes everywhere, a sentence not to the dictionary, a passage only to translate and search", () => {
        expect(labels("gibbous")).toEqual(["Dictionary", "Wikipedia", "Translate", "Web search"]);
        expect(labels("the moon was gibbous that night")).toEqual(["Wikipedia", "Translate", "Web search"]);
        expect(labels("word ".repeat(40))).toEqual(["Translate", "Web search"]);
    });

    test("nothing to look up", () => {
        expect(labels("  … “ ”  ")).toEqual([]);
        expect(labels("")).toEqual([]);
    });

    test("the words as printed: no soft hyphens, line breaks or quotes around them", () => {
        expect(plainText(" extra\u00adordi\u00adnary\n  men ")).toBe("extraordinary men");
        expect(bareWords("“Don’t!”")).toBe("Don’t");
        expect(bareWords("(año),")).toBe("año");
        expect(bareWords("नमस्ते।")).toBe("नमस्ते");
    });

    test("the text can't leave its query value or change the site", () => {
        for (const l of lookupLinks('a&b=c#d/"<x>', "en")) {
            const u = new URL(l.url);
            expect(u.protocol).toBe("https:");
            expect(u.hash).toBe("");
            expect(u.searchParams.has("b")).toBe(false);
            expect([...u.searchParams.values()].some((v) => v.startsWith("a&b=c#d"))).toBe(true);
        }
    });

    test("the browser's language picks the edition, and only a language can", () => {
        expect(languageCode("pt-BR")).toBe("pt");
        expect(languageCode("evil.example/")).toBe("en");
        expect(languageCode("")).toBe("en");
        expect(new URL(lookupLinks("Haus", "de-AT")[0]!.url).host).toBe("de.wiktionary.org");
    });

    test("a long passage is cut between words, never inside a character", () => {
        const search = lookupLinks("abcde ".repeat(100), "en").at(-1)!;
        const sent = new URL(search.url).searchParams.get("q")!;
        expect(sent.length).toBeLessThanOrEqual(200);
        expect(sent.endsWith("abcde")).toBe(true);
        expect(() => lookupLinks("𠮷".repeat(3000), "ja")).not.toThrow();
    });
});
