// Chunked and batched book uploads (server/upload_chunks.go).
//
// Reverse proxies like Cloudflare cap any single HTTP request body (100 MB on
// Cloudflare's free and Pro plans). This module keeps every book upload under
// the server's configured chunk size (-upload-chunk-mb, default 20 MB):
//   - Multi-file uploads on /upload are grouped by filename stem (so
//     "Book.epub" + "Book.pdf" stay together) and packed into small batches.
//   - Any single file or multi-format group larger than a direct request uses
//     a chunked upload session (POST /api/uploads -> PUT chunks -> JSON commit).

import { isServerDownStatus } from "./server-status.js";

export const DEFAULT_UPLOAD_CHUNK_BYTES = 20_000_000;

const MULTIPART_HEADROOM_BYTES = 1_000_000;
const CHUNK_RETRY_LIMIT = 2;

export interface UploadBatch {
    files: File[];
    totalBytes: number;
    chunked: boolean;
}

export interface UploadProgress {
    loaded: number;
    total: number;
    phase: "uploading" | "processing";
    part?: number;
    parts?: number;
    fileName?: string;
}

export interface SendResult {
    status: number;
    statusText: string;
    text: string;
}

export interface UploadTransport {
    fetch: typeof fetch;
    sendBody: (
        method: string,
        url: string,
        body: Blob | FormData,
        onProgress: (loaded: number, total: number) => void,
    ) => Promise<SendResult>;
    sleep: (ms: number) => Promise<void>;
}

export class UploadHttpError extends Error {
    readonly status: number;
    readonly body: Record<string, unknown>;

    constructor(message: string, status: number, body: Record<string, unknown> = {}) {
        super(message);
        this.name = "UploadHttpError";
        this.status = status;
        this.body = body;
    }
}

/** Parses data-upload-chunk-bytes from a template attribute. */
export function parseUploadChunkBytes(raw?: string | null): number {
    if (!raw) return DEFAULT_UPLOAD_CHUNK_BYTES;
    const n = Number(raw);
    if (!Number.isFinite(n) || n < 1024) return DEFAULT_UPLOAD_CHUNK_BYTES;
    return Math.floor(n);
}

/** Largest total file bytes sent as a single multipart POST before chunking. */
export function directUploadLimit(chunkBytes: number): number {
    return Math.max(Math.floor(chunkBytes * 0.8), chunkBytes - MULTIPART_HEADROOM_BYTES);
}

/** Matches server/upload.go's groupStagedByStem stem calculation. */
export function fileStem(name: string): string {
    const dot = name.lastIndexOf(".");
    const stem = dot >= 0 ? name.slice(0, dot) : name;
    return stem.trim().toLowerCase();
}

/**
 * Groups files by filename stem (keeping formats of the same book together)
 * and packs small groups into direct batches under directUploadLimit, while
 * giving any oversized file or group its own chunked batch.
 */
export function planUploadBatches(files: readonly File[], chunkBytes: number): UploadBatch[] {
    const groups: { files: File[]; bytes: number }[] = [];
    const byStem = new Map<string, number>();
    for (const f of files) {
        const stem = fileStem(f.name);
        const existing = byStem.get(stem);
        if (existing !== undefined) {
            groups[existing]!.files.push(f);
            groups[existing]!.bytes += f.size;
        } else {
            byStem.set(stem, groups.length);
            groups.push({ files: [f], bytes: f.size });
        }
    }

    const limit = directUploadLimit(chunkBytes);
    const batches: UploadBatch[] = [];
    let current: UploadBatch | null = null;

    for (const g of groups) {
        if (g.bytes > limit) {
            if (current) {
                batches.push(current);
                current = null;
            }
            batches.push({ files: g.files, totalBytes: g.bytes, chunked: true });
            continue;
        }
        if (current && current.totalBytes + g.bytes <= limit) {
            current.files.push(...g.files);
            current.totalBytes += g.bytes;
        } else {
            if (current) batches.push(current);
            current = { files: [...g.files], totalBytes: g.bytes, chunked: false };
        }
    }
    if (current) batches.push(current);
    return batches;
}

function defaultSendBody(
    method: string,
    url: string,
    body: Blob | FormData,
    onProgress: (loaded: number, total: number) => void,
): Promise<SendResult> {
    return new Promise((resolve, reject) => {
        const xhr = new XMLHttpRequest();
        xhr.open(method, url);
        xhr.upload.addEventListener("progress", (e) => {
            if (e.lengthComputable) onProgress(e.loaded, e.total);
        });
        xhr.addEventListener("load", () => {
            resolve({
                status: xhr.status,
                statusText: xhr.statusText,
                text: xhr.responseText,
            });
        });
        xhr.addEventListener("error", () => reject(new UploadHttpError("Network error while uploading", 0)));
        xhr.addEventListener("abort", () => reject(new UploadHttpError("Upload cancelled", 0)));
        xhr.send(body);
    });
}

function parseErrorBody(status: number, statusText: string, text: string): UploadHttpError {
    const trimmed = text.trim();
    let parsed: Record<string, unknown> = {};
    if (trimmed.startsWith("{")) {
        try {
            parsed = JSON.parse(trimmed) as Record<string, unknown>;
        } catch {
            // plain text fallback below
        }
    }
    if (status === 413) {
        const msg =
            typeof parsed["error"] === "string" && parsed["error"]
                ? parsed["error"]
                : "Upload was rejected as too large by the server or proxy. Lower -upload-chunk-mb if your proxy has a smaller limit.";
        return new UploadHttpError(msg, status, parsed);
    }
    const msg =
        (typeof parsed["error"] === "string" && parsed["error"]) ||
        trimmed ||
        `HTTP ${status}${statusText ? `: ${statusText}` : ""}`;
    return new UploadHttpError(msg, status, parsed);
}

function isRetryableStatus(status: number): boolean {
    return status === 0 || status === 408 || isServerDownStatus(status);
}

export interface UploadFilesOptions {
    url: string;
    fieldName: string;
    files: readonly File[];
    chunkBytes?: number;
    /** Extra fields sent as FormData strings (true -> "1") or JSON commit properties. */
    fields?: Record<string, string | boolean>;
    /** Force chunked session even when total bytes fit in one direct POST. */
    forceChunked?: boolean;
    onProgress?: (p: UploadProgress) => void;
    transport?: Partial<UploadTransport>;
}

/**
 * Uploads files to a book upload endpoint (/upload, /book/add-format/{uuid},
 * /api/placeholders/{uuid}/files), using a direct multipart POST when small
 * and a chunked upload session when larger than directUploadLimit.
 */
export async function uploadFiles<T>(opts: UploadFilesOptions): Promise<T> {
    const chunkBytes = opts.chunkBytes ?? DEFAULT_UPLOAD_CHUNK_BYTES;
    const totalBytes = opts.files.reduce((sum, f) => sum + f.size, 0);
    const useChunked = opts.forceChunked || totalBytes > directUploadLimit(chunkBytes);
    if (!useChunked) {
        return uploadDirect<T>(opts, totalBytes);
    }
    return uploadChunked<T>(opts, totalBytes);
}

async function uploadDirect<T>(opts: UploadFilesOptions, totalBytes: number): Promise<T> {
    const sendBody = opts.transport?.sendBody ?? defaultSendBody;
    const fd = new FormData();
    for (const f of opts.files) {
        fd.append(opts.fieldName, f, f.name);
    }
    if (opts.fields) {
        for (const [k, v] of Object.entries(opts.fields)) {
            if (typeof v === "boolean") {
                if (v) fd.append(k, "1");
            } else if (v !== "") {
                fd.append(k, v);
            }
        }
    }
    const res = await sendBody("POST", opts.url, fd, (loaded, total) => {
        const clamped = total > 0 ? Math.min(totalBytes, Math.round((loaded / total) * totalBytes)) : loaded;
        opts.onProgress?.({ loaded: clamped, total: totalBytes, phase: "uploading" });
    });
    opts.onProgress?.({ loaded: totalBytes, total: totalBytes, phase: "processing" });
    if (res.status < 200 || res.status >= 300) {
        throw parseErrorBody(res.status, res.statusText, res.text);
    }
    return JSON.parse(res.text) as T;
}

interface CreateSessionResponse {
    id: string;
    chunkBytes: number;
}

async function uploadChunked<T>(opts: UploadFilesOptions, totalBytes: number): Promise<T> {
    const fetchFn = opts.transport?.fetch ?? fetch;
    const sendBody = opts.transport?.sendBody ?? defaultSendBody;
    const sleepFn = opts.transport?.sleep ?? ((ms: number) => new Promise<void>((r) => setTimeout(r, ms)));

    const startRes = await fetchFn("/api/uploads", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
            files: opts.files.map((f) => ({ name: f.name, size: f.size })),
        }),
    });
    const startText = await startRes.text();
    if (!startRes.ok) {
        throw parseErrorBody(startRes.status, startRes.statusText, startText);
    }
    const session = JSON.parse(startText) as CreateSessionResponse;
    const serverChunk = session.chunkBytes > 0 ? session.chunkBytes : (opts.chunkBytes ?? DEFAULT_UPLOAD_CHUNK_BYTES);
    const sessionId = session.id;

    let committed = false;
    try {
        const totalParts = opts.files.reduce((sum, f) => sum + Math.max(1, Math.ceil(f.size / serverChunk)), 0);
        let partNum = 0;
        let uploadedBytes = 0;

        for (let i = 0; i < opts.files.length; i++) {
            const file = opts.files[i]!;
            let offset = 0;
            while (offset < file.size) {
                partNum++;
                const end = Math.min(offset + serverChunk, file.size);
                const chunkLen = end - offset;
                const chunk = file.slice(offset, end);
                const chunkUrl = `/api/uploads/${encodeURIComponent(sessionId)}/files/${i}?offset=${offset}`;

                for (let attempt = 0; ; attempt++) {
                    try {
                        const res = await sendBody("PUT", chunkUrl, chunk, (loaded) => {
                            const clamped = Math.min(chunkLen, loaded);
                            opts.onProgress?.({
                                loaded: uploadedBytes + clamped,
                                total: totalBytes,
                                phase: "uploading",
                                part: partNum,
                                parts: totalParts,
                                fileName: file.name,
                            });
                        });
                        if (res.status >= 200 && res.status < 300) {
                            break;
                        }
                        const err = parseErrorBody(res.status, res.statusText, res.text);
                        // If a prior attempt landed on the server before its response
                        // dropped, the server reports received === end; accept and advance.
                        if (res.status === 409 && err.body["received"] === end) {
                            break;
                        }
                        if (isRetryableStatus(res.status) && attempt < CHUNK_RETRY_LIMIT) {
                            await sleepFn(1000 * (attempt + 1));
                            continue;
                        }
                        throw err;
                    } catch (err) {
                        const status = err instanceof UploadHttpError ? err.status : 0;
                        if (isRetryableStatus(status) && attempt < CHUNK_RETRY_LIMIT) {
                            await sleepFn(1000 * (attempt + 1));
                            continue;
                        }
                        throw err;
                    }
                }
                uploadedBytes += chunkLen;
                offset = end;
                opts.onProgress?.({
                    loaded: uploadedBytes,
                    total: totalBytes,
                    phase: "uploading",
                    part: partNum,
                    parts: totalParts,
                    fileName: file.name,
                });
            }
        }

        opts.onProgress?.({
            loaded: totalBytes,
            total: totalBytes,
            phase: "processing",
            part: totalParts,
            parts: totalParts,
        });

        committed = true;
        const commitBody: Record<string, unknown> = { uploadId: sessionId };
        if (opts.fields) {
            for (const [k, v] of Object.entries(opts.fields)) {
                commitBody[k] = v;
            }
        }
        const commitRes = await fetchFn(opts.url, {
            method: "POST",
            credentials: "same-origin",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(commitBody),
        });
        const commitText = await commitRes.text();
        if (!commitRes.ok) {
            throw parseErrorBody(commitRes.status, commitRes.statusText, commitText);
        }
        return JSON.parse(commitText) as T;
    } catch (err) {
        if (!committed) {
            // Best-effort cleanup of the incomplete staging directory on the server.
            void fetchFn(`/api/uploads/${encodeURIComponent(sessionId)}`, {
                method: "DELETE",
                credentials: "same-origin",
            }).catch(() => {});
        }
        throw err;
    }
}
