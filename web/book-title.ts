// A title's parts, as the book page shows them: "Name: Subheading (2nd
// Edition)" is the name, the subheading under it, and the edition.
// The same as splitBookTitle in server/book.go: keep the two in sync.

/** A title's trailing "(2nd Edition)", "[Revised ed.]", …. */
const EDITION_SUFFIX = /\s*[(\[]\s*([^()\[\]]*\b(?:edition|ed\.)[^()\[\]]*?)\s*[)\]]\s*$/i;

/** The colon between a name and its subheading, followed by a space (so "10:04" or "Re:Zero" stay whole). */
const SUBTITLE_COLON = /:\s+/;

export interface TitleParts {
    name: string;
    subtitle: string;
    edition: string;
}

/** Splits "Name: Subheading (nth Edition)"; a title without them comes back whole as the name. */
export function splitBookTitle(title: string): TitleParts {
    let name = title.trim();
    let subtitle = "";
    let edition = "";
    const m = EDITION_SUFFIX.exec(name);
    if (m && m.index > 0) {
        edition = (m[1] ?? "").trim();
        name = name.slice(0, m.index).trim();
    }
    const c = SUBTITLE_COLON.exec(name);
    if (c) {
        const head = name.slice(0, c.index).trim();
        const tail = name.slice(c.index + c[0].length).trim();
        if (head && tail) {
            name = head;
            subtitle = tail;
        }
    }
    return { name, subtitle, edition };
}
