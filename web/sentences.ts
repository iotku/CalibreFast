/**
 * Splitting text into what read aloud speaks at a time: sentences, with
 * long ones cut at punctuation and short ones side by side read together. Shared by the EPUB reader (reader-tts.ts)
 * and the PDF reader (reader-pdf-tts.ts), which map the offsets back to
 * the page to highlight them.
 */

/** A chunk this long is split further (some engines cut off long ones). */
const MAX_CHUNK = 280;

/** Where to split a too-long piece: after punctuation, else a space, before max. */
function splitPoint(text: string, max: number): number {
    const head = text.slice(0, max);
    const punct = Math.max(head.lastIndexOf(", "), head.lastIndexOf("; "), head.lastIndexOf(": "), head.lastIndexOf("— "));
    if (punct > max / 3) return punct + 1;
    const space = head.lastIndexOf(" ");
    return space > max / 3 ? space : max;
}

/**
 * Intl.Segmenter ends a sentence at any full stop before a capital, so
 * "Mr. Knightley" or "J. R. R. Tolkien" come out in pieces, each spoken
 * with a pause after it. A piece ending in a title, a short abbreviation
 * or an initial is joined to the next; so is one followed by a lowercase
 * letter ("e.g. this").
 */
const ABBREVIATION = /(?:^|[\s(“"‘'])(?:Mr|Mrs|Ms|Mx|Dr|St|Sr|Jr|Prof|Rev|Hon|Capt|Col|Gen|Lt|Sgt|Mt|No|Nos|Vol|vs|etc|e\.g|i\.e|cf|p|pp|ch|fig|Fig|eq|Eq|[\p{Lu}])\.\s*$/u;

function joinAbbreviations(text: string, pieces: [number, number][]): [number, number][] {
    const out: [number, number][] = [];
    for (const p of pieces) {
        const prev = out[out.length - 1];
        if (prev) {
            const before = text.slice(prev[0], prev[1]);
            const next = text.slice(p[0], p[1]).trimStart();
            if (ABBREVIATION.test(before) || /^\p{Ll}/u.test(next)) {
                prev[1] = p[1];
                continue;
            }
        }
        out.push([p[0], p[1]]);
    }
    return out;
}

const segmenters = new Map<string, Intl.Segmenter | null>();
function segmenterFor(lang: string): Intl.Segmenter | null {
    if (!segmenters.has(lang)) {
        let s: Intl.Segmenter | null = null;
        try {
            s = new Intl.Segmenter(lang || undefined, { granularity: "sentence" });
        } catch {
            // No Intl.Segmenter (old browsers), or a language tag it won't take.
            try {
                s = new Intl.Segmenter(undefined, { granularity: "sentence" });
            } catch {
                s = null;
            }
        }
        segmenters.set(lang, s);
    }
    return segmenters.get(lang) ?? null;
}

export const hasWords = (s: string): boolean => /[\p{L}\p{N}]/u.test(s);

/** The text as it should be spoken: no soft hyphens or zero-width characters, spaces collapsed. */
export const speakable = (s: string): string =>
    s
        .replace(/[­​-‍⁠﻿]/g, "")
        .replace(/\s+/g, " ")
        .trim();

/** [start, end) offsets of the text's chunks to read: sentences, short ones side by side together. */
export function sentenceSpans(text: string, lang: string): [number, number][] {
    return joinShort(text, singleSentences(text, lang));
}

/**
 * The sentences in a chunk read together: an AI voice speaks each on its
 * own and puts them together with a pause it sets (tts-ai.ts).
 */
export function sentencesIn(text: string, lang: string): string[] {
    return singleSentences(text, lang).map(([from, to]) => text.slice(from, to).trim());
}

/** [start, end) offsets of the text's sentences (pieces with no words left out). */
function singleSentences(text: string, lang: string): [number, number][] {
    if (!hasWords(text)) return [];
    const seg = segmenterFor(lang);
    const pieces: [number, number][] = seg ? joinAbbreviations(text, [...seg.segment(text)].map((s) => [s.index, s.index + s.segment.length])) : [[0, text.length]];
    const out: [number, number][] = [];
    const add = (from: number, to: number): void => {
        if (hasWords(text.slice(from, to))) out.push([from, to]);
    };
    for (const [from, to] of pieces) {
        let start = from;
        while (to - start > MAX_CHUNK) {
            const cut = start + splitPoint(text.slice(start, to), MAX_CHUNK);
            add(start, cut);
            start = cut;
        }
        add(start, to);
    }
    return out;
}

/** A chunk shorter than this takes the sentence after it along. */
const SHORT = 100;
/** ...as long as the two together are no longer than this. */
const JOINED_MAX = 200;

/**
 * Short sentences side by side ("Hello. I am here. Where are you?") read as
 * one chunk. Read alone, each is its own clip, with the engine's silence
 * around it and the switch between clips: long pauses between short ones.
 * An AI voice still speaks the sentences of a chunk one by one, but plays
 * them as one clip with pauses of its own (tts-ai.ts). Only within the text given
 * (a paragraph), so a pause is kept where the book has one.
 */
function joinShort(text: string, spans: [number, number][]): [number, number][] {
    const out: [number, number][] = [];
    const len = (from: number, to: number): number => text.slice(from, to).trim().length;
    for (const s of spans) {
        const prev = out[out.length - 1];
        if (prev && len(prev[0], prev[1]) < SHORT && len(prev[0], s[1]) <= JOINED_MAX) {
            prev[1] = s[1];
            continue;
        }
        out.push([s[0], s[1]]);
    }
    return out;
}
