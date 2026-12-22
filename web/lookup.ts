/**
 * "Look up" in the highlight toolbar (web/annotation-ui.ts): links that take
 * the selected words to a dictionary, an encyclopedia, a translator or a web
 * search. They are ordinary links, opened in a new tab: nothing is sent
 * anywhere until the reader follows one, and this server never sees it.
 *
 * The text is the book's, so it only ever goes through encodeURIComponent
 * into a query value of an address written here.
 */

export interface LookupLink {
    label: string;
    /** Where the words go, for the link's title. */
    site: string;
    url: string;
}

/** A dictionary has words and short phrases, not sentences. */
const DICTIONARY_WORDS = 3;
const TOPIC_WORDS = 12;
const SEARCH_CHARS = 200;
const TRANSLATE_CHARS = 1500;

/** The selection as plain words: no soft hyphens or zero-width characters, one space between words. */
export const plainText = (text: string): string =>
    text
        .replace(/[\u00ad\u200b\u2060\ufeff]/g, "")
        .replace(/\s+/g, " ")
        .trim();

/** Without the punctuation and quotes around it, which a selection often takes along. */
export const bareWords = (text: string): string => plainText(text).replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{M}\p{N}]+$/gu, "");

/** At most max characters, cut between words where there is one to cut at, and never inside a character. */
function cut(text: string, max: number): string {
    const chars = Array.from(text);
    if (chars.length <= max) return text;
    const head = chars.slice(0, max).join("");
    const space = head.lastIndexOf(" ");
    return space > 0 ? head.slice(0, space) : head;
}

/** The language part of a browser language ("en-GB" gives "en"); English for anything odd. */
export const languageCode = (tag: string): string => /^([a-z]{2,3})(-|$)/i.exec(tag)?.[1]?.toLowerCase() ?? "en";

/** What a selection can be looked up in, for a reader whose browser is in this language. */
export function lookupLinks(text: string, browserLanguage: string): LookupLink[] {
    const all = plainText(text);
    const words = bareWords(text);
    if (!words) return [];
    const lang = languageCode(browserLanguage);
    const count = words.split(" ").length;
    const q = encodeURIComponent;
    const links: LookupLink[] = [];
    if (count <= DICTIONARY_WORDS) {
        links.push({ label: "Dictionary", site: "Wiktionary", url: `https://${lang}.wiktionary.org/w/index.php?title=Special:Search&search=${q(words)}` });
    }
    if (count <= TOPIC_WORDS) {
        links.push({ label: "Wikipedia", site: "Wikipedia", url: `https://${lang}.wikipedia.org/w/index.php?title=Special:Search&search=${q(words)}` });
    }
    links.push(
        { label: "Translate", site: "Google Translate", url: `https://translate.google.com/?sl=auto&tl=${lang}&op=translate&text=${q(cut(all, TRANSLATE_CHARS))}` },
        { label: "Web search", site: "DuckDuckGo", url: `https://duckduckgo.com/?q=${q(cut(all, SEARCH_CHARS))}` },
    );
    return links;
}
