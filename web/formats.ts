/**
 * The formats the web readers open. EPUB and PDF are read as they are;
 * Kindle formats (AZW3, AZW, MOBI) are converted to EPUB by the server
 * (/book/as-epub/<uuid>/<format>, convert_read.go) and read in the EPUB
 * reader, with their places saved under their own format. Comics (CBZ,
 * CBR) are read in the comic reader (/read-comic, reader-comic.ts).
 */

export type ConvertedFormat = "azw3" | "azw" | "mobi";
export type ComicFormat = "cbz" | "cbr";
export type BookFormat = "epub" | "pdf" | ConvertedFormat | ComicFormat;

/** In the order one is picked for a book with several (as convertedFormats in Go). */
export const CONVERTED_FORMATS: readonly ConvertedFormat[] = ["azw3", "azw", "mobi"];

export function isConvertedFormat(f: string | null | undefined): f is ConvertedFormat {
    return (CONVERTED_FORMATS as readonly string[]).includes(f ?? "");
}

/** In the order one is picked for a book with several (as comicFormats in Go). */
export const COMIC_FORMATS: readonly ComicFormat[] = ["cbz", "cbr"];

export function isComicFormat(f: string | null | undefined): f is ComicFormat {
    return (COMIC_FORMATS as readonly string[]).includes(f ?? "");
}

/** The reader for a book in a format (as readerLink in Go). */
export function readerUrl(uuid: string, format: BookFormat): string {
    const id = encodeURIComponent(uuid);
    if (format === "pdf") return `/read-pdf?uuid=${id}`;
    if (isConvertedFormat(format)) return `/read?uuid=${id}&format=${format}`;
    if (isComicFormat(format)) return `/read-comic?uuid=${id}&format=${format}`;
    return `/read?uuid=${id}`;
}

/** The format a reader's address opens ("/read?uuid=…&format=azw3"), or null. */
export function readerFormat(url: string): BookFormat | null {
    let u: URL;
    try {
        u = new URL(url, location.origin);
    } catch {
        return null;
    }
    if (u.pathname === "/read-pdf") return "pdf";
    const f = u.searchParams.get("format");
    if (u.pathname === "/read-comic") return isComicFormat(f) ? f : null;
    if (u.pathname !== "/read") return null;
    return isConvertedFormat(f) ? f : "epub";
}

/** Every format a reader opens, in the order one is picked (as readerFormats in Go). */
export const READER_FORMATS: readonly BookFormat[] = ["epub", "pdf", ...CONVERTED_FORMATS, ...COMIC_FORMATS];

/** The reader formats as a regular expression's alternatives ("epub|pdf|…"), for names of kept records. */
export const FORMATS_PATTERN = READER_FORMATS.join("|");

/**
 * A book's reader in preview mode (nothing saved, reader-preview.ts), as
 * previewReadLink in Go: EPUB when it has one, else PDF, else a Kindle
 * format, else null. A book in the import queue (`importQueue`, id is its
 * waiting id) isn't read in the comic reader.
 */
export function previewUrl(id: string, formats: readonly string[], importQueue = false): string | null {
    const have = new Set(formats.map((f) => f.toLowerCase()));
    const param = `${importQueue ? "import" : "uuid"}=${encodeURIComponent(id)}`;
    for (const f of READER_FORMATS) {
        if (!have.has(f)) continue;
        if (f === "pdf") return `/read-pdf?${param}&preview=1`;
        if (f === "epub") return `/read?${param}&preview=1`;
        if (isComicFormat(f)) {
            if (importQueue) continue;
            return `/read-comic?${param}&format=${f}&preview=1`;
        }
        return `/read?${param}&format=${f}&preview=1`;
    }
    return null;
}
