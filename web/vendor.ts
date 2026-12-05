// Third-party libraries that scripts load themselves, from static/vendor/
// (templates link the others there directly). Paths name the version, so
// upgrading one means a new directory and updating its paths; TestVendor
// checks they all exist.

import { scriptUrl } from "./trusted.js";

export const JSZIP_URL = "/static/vendor/jszip@3.10.2/dist/jszip.min.js";
export const EPUBJS_URL = "/static/vendor/epubjs@0.3.93/dist/epub.min.js";
const PDFJS_URL = "/static/vendor/pdfjs-dist@5.7.284/build/pdf.min.mjs";
const PDFJS_WORKER_URL = "/static/vendor/pdfjs-dist@5.7.284/build/pdf.worker.min.mjs";
// What pdf.js fetches when a document needs it, a file at a time:
//   wasm/            decoders for JPEG 2000 and JBIG2 images (common in scans), and
//                    qcms for ICC colour profiles (without it, their colours are approximated)
//   cmaps/           character maps for CJK fonts that don't embed their own
//   standard_fonts/  the 14 standard fonts (Helvetica, Times, …), which PDFs may use without embedding
//   iccs/            a CMYK colour profile
const PDFJS_DATA = {
    wasmUrl: "/static/vendor/pdfjs-dist@5.7.284/wasm/",
    cMapUrl: "/static/vendor/pdfjs-dist@5.7.284/cmaps/",
    cMapPacked: true,
    standardFontDataUrl: "/static/vendor/pdfjs-dist@5.7.284/standard_fonts/",
    iccUrl: "/static/vendor/pdfjs-dist@5.7.284/iccs/",
};

let pdfjs: Promise<PdfJS.Lib> | undefined;

/** pdf.js itself, loaded on first use. */
export function loadPdfJs(): Promise<PdfJS.Lib> {
    pdfjs ??= (import(PDFJS_URL) as Promise<PdfJS.Lib>).then((lib) => {
        // Our own Worker, so its URL goes through the script-URL policy
        // (Trusted Types); pdf.js would otherwise make one from workerSrc.
        lib.GlobalWorkerOptions.workerPort = new Worker(scriptUrl(PDFJS_WORKER_URL), { type: "module" });
        return lib;
    });
    return pdfjs;
}

/**
 * Opens a PDF with pdf.js, from its URL or from the whole file in memory (a
 * copy kept in this browser; pdf.js takes the buffer over). To read only a
 * few pages of a large file, pass { disableAutoFetch: true, disableStream: true }.
 */
export async function openPdf(
    from: string | Uint8Array,
    options: PdfJS.LoadOptions = {},
    onProgress?: (loaded: number, total: number) => void,
): Promise<PdfJS.Document> {
    const lib = await loadPdfJs();
    const src = typeof from === "string" ? { url: from } : { data: from };
    const task = lib.getDocument({ ...options, ...src, ...PDFJS_DATA });
    if (onProgress) task.onProgress = (p) => onProgress(p.loaded, p.total);
    return task.promise;
}

/** The first read of a PDF opened by range requests, and the size pdf.js asks for after. */
const PDF_CHUNK = 65536;

/** A PDF's first PDF_CHUNK bytes, its size, and its Last-Modified; whole: the server sent all of it. */
async function pdfHead(url: string): Promise<{ head: Uint8Array; total: number; lastModified: string; whole: boolean }> {
    const res = await rangeFetch(url, 0, PDF_CHUNK);
    const head = new Uint8Array(await res.arrayBuffer());
    const total = Number(/\/(\d+)\s*$/.exec(res.headers.get("Content-Range") ?? "")?.[1]);
    const whole = res.status !== 206 || !Number.isSafeInteger(total) || head.length >= total;
    return { head, total: whole ? head.length : total, lastModified: res.headers.get("last-modified") ?? "", whole };
}

/** GET url's bytes begin to end (exclusive; to the end of the file when omitted). */
async function rangeFetch(url: string, begin: number, end?: number, ifRange?: string): Promise<Response> {
    const headers: Record<string, string> = { Range: `bytes=${begin}-${end === undefined ? "" : end - 1}` };
    if (ifRange) headers["If-Range"] = ifRange;
    const res = await fetch(url, { headers, cache: "no-store" });
    if (!res.ok) throw new Error(`${url}: ${res.status} ${res.statusText}`);
    return res;
}

/** Opens the PDF at url of total bytes, starting with head: pdf.js asks for the rest a range at a time. */
async function openRanged(
    url: string,
    head: Uint8Array,
    total: number,
    options: PdfJS.LoadOptions,
): Promise<{ pdf: PdfJS.Document; transport: PdfJS.RangeTransport }> {
    const lib = await loadPdfJs();
    const transport = new lib.PDFDataRangeTransport(total, head);
    const task = lib.getDocument({ ...options, range: transport, rangeChunkSize: PDF_CHUNK, ...PDFJS_DATA });
    transport.requestDataRange = (begin, end) => {
        rangeFetch(url, begin, end)
            .then(async (res) => {
                if (res.status !== 206) throw new Error(`${url}: no range requests`);
                transport.onDataRange(begin, new Uint8Array(await res.arrayBuffer()));
            })
            // pdf.js would wait for it for ever: the document fails instead.
            .catch((err: unknown) => {
                console.warn("PDF range:", err);
                void task.destroy();
            });
    };
    return { pdf: await task.promise, transport };
}

/**
 * Opens a PDF at url reading only the parts pdf.js asks for, one range
 * request each: a few pages of a large file cost those pages' bytes. pdf.js
 * on its own starts with a request for the whole file and cancels it once
 * it sees ranges work, by which time much of the file may have arrived.
 * Here the first request is a range too, and its answer gives the file's
 * size. A server that ignores ranges sends the whole file, which is then
 * read from memory.
 */
export async function openPdfRanges(url: string, options: PdfJS.LoadOptions = {}): Promise<PdfJS.Document> {
    const { head, total, whole } = await pdfHead(url);
    if (whole) return openPdf(head, options);
    return (await openRanged(url, head, total, options)).pdf;
}

/** A PDF opened by openPdfStreaming: readable now, whole once rest() is done. */
export interface StreamedPdf {
    pdf: PdfJS.Document;
    /** The file's size in bytes. */
    size: number;
    /**
     * Downloads the rest of the file in one request, handing it to pdf.js as
     * it arrives (so it needn't ask for those parts again), and resolves to
     * the whole file and its Last-Modified. Rejects if the file changed
     * since it was opened; pages are still read by range then.
     */
    rest(onProgress?: (loaded: number, total: number) => void): Promise<{ bytes: Uint8Array; lastModified: string }>;
}

/**
 * Opens a PDF at url for reading at once: the pages shown first are read by
 * range request (as openPdfRanges), and the whole file comes after with
 * rest(), for keeping it.
 */
export async function openPdfStreaming(url: string): Promise<StreamedPdf> {
    const { head, total, lastModified, whole } = await pdfHead(url);
    const kept = head.slice(); // pdf.js takes over the buffers it's given
    if (whole) {
        const pdf = await openPdf(head);
        return { pdf, size: total, rest: () => Promise.resolve({ bytes: kept, lastModified }) };
    }
    // Streaming on (the default): pdf.js waits for the rest from rest() instead of asking for it.
    const { pdf, transport } = await openRanged(url, head, total, {});
    let started: ReturnType<StreamedPdf["rest"]> | null = null;
    async function rest(onProgress?: (loaded: number, total: number) => void): ReturnType<StreamedPdf["rest"]> {
        // If-Range: a changed file comes whole (200), and isn't mixed with the parts read.
        const res = await rangeFetch(url, kept.length, undefined, lastModified);
        if (res.status !== 206 || !res.body) {
            void res.body?.cancel();
            throw new Error(`${url}: changed since it was opened, or not readable in parts`);
        }
        const parts: Uint8Array[] = [kept];
        let loaded = kept.length;
        const reader = res.body.getReader();
        for (;;) {
            const { done, value } = await reader.read();
            if (done) break;
            parts.push(value);
            transport.onDataProgressiveRead(value.slice()); // pdf.js may hand its buffer to the worker
            loaded += value.length;
            onProgress?.(loaded, total);
        }
        if (loaded !== total) throw new Error(`${url}: ${loaded} of ${total} bytes`);
        transport.onDataProgressiveDone();
        return { bytes: new Uint8Array(await new Blob(parts as BlobPart[]).arrayBuffer()), lastModified };
    }
    return { pdf, size: total, rest: (onProgress) => (started ??= rest(onProgress)) };
}
