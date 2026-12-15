/**
 * Per-book PDF color filters (web/reader-pdf.ts, web/pdf-view.ts, web/pdf-loupe.ts):
 *   - each book keeps its own choice in localStorage (cf-pdf-filter), falling back
 *     to the account's default from /preferences (off by default);
 *   - "auto" follows the reader's active theme (including system dark mode);
 *   - "Only on light pages" samples each rendered base canvas (downscaled to 32×32)
 *     so dark covers, photos and already-dark PDFs stay untouched.
 */

import { PDF_FILTER_PREFS, type PdfFilterPref } from "./prefs.js";
import type { ReaderSettings } from "./reader-settings.js";

export type { PdfFilterPref };
export type EffectivePdfFilter = "off" | "sepia" | "dark" | "black";
export type ActivePdfFilter = Exclude<PdfFilterPref, "off">;

export interface PdfFilterChoice {
    filter: PdfFilterPref;
    lightOnly: boolean;
}

const STORAGE_KEY = "cf-pdf-filter";
const MAX_BOOKS = 1000;

/** Rec. 709 relative luminance threshold (0..1) above which a pixel counts as light paper. */
const LIGHT_LUMINANCE = 0.78;
/** Fraction of sampled pixels that must be light for the page to count as mostly white. */
const LIGHT_FRACTION = 0.5;
const SAMPLE_SIZE = 32;

function isValidFilter(v: unknown): v is PdfFilterPref {
    return typeof v === "string" && (PDF_FILTER_PREFS as readonly string[]).includes(v);
}

function readAll(): Record<string, PdfFilterChoice> {
    try {
        const raw = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? "{}") as unknown;
        if (!raw || typeof raw !== "object" || Array.isArray(raw)) return {};
        const out: Record<string, PdfFilterChoice> = {};
        for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
            if (!v || typeof v !== "object") continue;
            const rec = v as Record<string, unknown>;
            if (isValidFilter(rec["filter"])) {
                out[k] = { filter: rec["filter"], lightOnly: rec["lightOnly"] === true };
            }
        }
        return out;
    } catch {
        return {};
    }
}

/** This book's saved filter, or fallback (from /preferences) when none was chosen for it. */
export function bookPdfFilter(uuid: string, fallback: PdfFilterChoice): PdfFilterChoice {
    return readAll()[uuid] ?? fallback;
}

/** Persists this book's filter choice on this device (LRU-bounded to MAX_BOOKS). */
export function saveBookPdfFilter(uuid: string, choice: PdfFilterChoice): void {
    const all = readAll();
    delete all[uuid];
    all[uuid] = { filter: choice.filter, lightOnly: choice.lightOnly };
    const keys = Object.keys(all);
    for (const k of keys.slice(0, Math.max(0, keys.length - MAX_BOOKS))) delete all[k];
    try {
        localStorage.setItem(STORAGE_KEY, JSON.stringify(all));
    } catch {
        /* storage full or blocked: this visit only */
    }
}

/** Resolves "auto" against the active reader theme and OS dark preference. */
export function resolvePdfFilter(
    filter: PdfFilterPref,
    theme: ReaderSettings["theme"],
    systemDark: boolean,
): EffectivePdfFilter {
    if (filter !== "auto") return filter;
    if (theme === "sepia") return "sepia";
    if (theme === "dark") return "dark";
    if (theme === "black") return "black";
    if (theme === "auto" && systemDark) return "dark";
    return "off";
}

/** Human-readable label for toasts. */
export function pdfFilterLabel(filter: PdfFilterPref, effective: EffectivePdfFilter): string {
    const names: Record<EffectivePdfFilter, string> = {
        off: "Original",
        sepia: "Sepia",
        dark: "Dark",
        black: "Black",
    };
    return filter === "auto" ? `Auto (${names[effective]})` : names[effective];
}

/** Keyboard toggle ("I"): switches to "off" if active, or restores lastActive if "off". */
export function togglePdfFilter(current: PdfFilterPref, lastActive: ActivePdfFilter): PdfFilterPref {
    return current === "off" ? lastActive : "off";
}

/** Pure luminance check on RGBA pixel bytes (used by isLightCanvas and unit tests). */
export function isLightPixels(rgba: Uint8ClampedArray): boolean {
    const pixels = rgba.length >>> 2;
    if (pixels === 0) return false;
    let light = 0;
    for (let i = 0; i < rgba.length; i += 4) {
        const lum = (0.2126 * rgba[i]! + 0.7152 * rgba[i + 1]! + 0.0722 * rgba[i + 2]!) / 255;
        if (lum >= LIGHT_LUMINANCE) light++;
    }
    return light / pixels >= LIGHT_FRACTION;
}

let sampleCtx: CanvasRenderingContext2D | null | undefined;

/** Downscales a rendered PDF canvas to 32×32 and checks whether it is mostly light/white. */
export function isLightCanvas(source: HTMLCanvasElement): boolean {
    if (sampleCtx === undefined) {
        const c = document.createElement("canvas");
        c.width = SAMPLE_SIZE;
        c.height = SAMPLE_SIZE;
        sampleCtx = c.getContext("2d", { willReadFrequently: true });
    }
    if (!sampleCtx) return true;
    sampleCtx.drawImage(source, 0, 0, SAMPLE_SIZE, SAMPLE_SIZE);
    return isLightPixels(sampleCtx.getImageData(0, 0, SAMPLE_SIZE, SAMPLE_SIZE).data);
}
