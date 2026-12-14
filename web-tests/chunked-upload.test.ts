import { describe, expect, test } from "bun:test";
import {
    DEFAULT_UPLOAD_CHUNK_BYTES,
    UploadHttpError,
    directUploadLimit,
    fileStem,
    parseUploadChunkBytes,
    planUploadBatches,
    uploadFiles,
    type SendResult,
    type UploadProgress,
    type UploadTransport,
} from "../web/chunked-upload.ts";

function fakeFile(name: string, size: number, fill = "x"): File {
    return new File([fill.repeat(size)], name, { type: "application/octet-stream" });
}

describe("chunked-upload helpers", () => {
    test("parseUploadChunkBytes falls back cleanly", () => {
        expect(parseUploadChunkBytes(undefined)).toBe(DEFAULT_UPLOAD_CHUNK_BYTES);
        expect(parseUploadChunkBytes("")).toBe(DEFAULT_UPLOAD_CHUNK_BYTES);
        expect(parseUploadChunkBytes("not-a-number")).toBe(DEFAULT_UPLOAD_CHUNK_BYTES);
        expect(parseUploadChunkBytes("500")).toBe(DEFAULT_UPLOAD_CHUNK_BYTES);
        expect(parseUploadChunkBytes("20000000")).toBe(20_000_000);
        expect(parseUploadChunkBytes("5000000")).toBe(5_000_000);
    });

    test("directUploadLimit reserves multipart headroom even at 1 MB", () => {
        expect(directUploadLimit(20_000_000)).toBe(19_000_000);
        expect(directUploadLimit(1_000_000)).toBe(800_000);
        expect(directUploadLimit(95_000_000)).toBe(94_000_000);
    });

    test("fileStem matches Go server grouping", () => {
        expect(fileStem("Dune.epub")).toBe("dune");
        expect(fileStem("  Dune .PDF")).toBe("dune");
        expect(fileStem("Dr. Strangelove.epub")).toBe("dr. strangelove");
        expect(fileStem("noext")).toBe("noext");
    });
});

describe("planUploadBatches", () => {
    const chunk = 10_000; // direct limit = 8_000

    test("keeps same-stem formats together in one batch", () => {
        const files = [
            fakeFile("Alpha.epub", 3000),
            fakeFile("Beta.epub", 4000),
            fakeFile("Alpha.pdf", 3500),
        ];
        const batches = planUploadBatches(files, chunk);
        // Alpha group = 6500 (epub + pdf), Beta group = 4000. Together 10500 > 8000 -> 2 batches.
        expect(batches).toHaveLength(2);
        expect(batches[0]!.chunked).toBe(false);
        expect(batches[0]!.files.map((f) => f.name)).toEqual(["Alpha.epub", "Alpha.pdf"]);
        expect(batches[1]!.chunked).toBe(false);
        expect(batches[1]!.files.map((f) => f.name)).toEqual(["Beta.epub"]);
    });

    test("packs multiple small books into one direct batch", () => {
        const files = [fakeFile("A.epub", 2000), fakeFile("B.epub", 2000), fakeFile("C.epub", 2000)];
        const batches = planUploadBatches(files, chunk);
        expect(batches).toHaveLength(1);
        expect(batches[0]!.chunked).toBe(false);
        expect(batches[0]!.totalBytes).toBe(6000);
    });

    test("splits oversized single file or oversized paired book into chunked batch", () => {
        const files = [
            fakeFile("Small1.epub", 2000),
            fakeFile("Huge.pdf", 25000),
            fakeFile("Paired.epub", 5000),
            fakeFile("Paired.pdf", 5000),
            fakeFile("Small2.epub", 2000),
        ];
        const batches = planUploadBatches(files, chunk);
        expect(batches).toHaveLength(4);
        expect(batches[0]).toMatchObject({ chunked: false, totalBytes: 2000 });
        expect(batches[1]).toMatchObject({ chunked: true, totalBytes: 25000 });
        expect(batches[2]).toMatchObject({ chunked: true, totalBytes: 10000 });
        expect(batches[2]!.files.map((f) => f.name)).toEqual(["Paired.epub", "Paired.pdf"]);
        expect(batches[3]).toMatchObject({ chunked: false, totalBytes: 2000 });
    });
});

describe("uploadFiles", () => {
    test("uses direct multipart POST when files fit under directUploadLimit", async () => {
        const calls: { method: string; url: string; body: Blob | FormData }[] = [];
        const progress: UploadProgress[] = [];
        const transport: Partial<UploadTransport> = {
            sendBody: async (method, url, body, onProgress): Promise<SendResult> => {
                calls.push({ method, url, body });
                onProgress(50, 100);
                onProgress(100, 100);
                return { status: 200, statusText: "OK", text: JSON.stringify([{ uuid: "u1" }]) };
            },
        };

        const out = await uploadFiles<{ uuid: string }[]>({
            url: "/upload",
            fieldName: "books",
            files: [fakeFile("Tiny.epub", 100)],
            chunkBytes: 10_000,
            fields: { override: true, placeholders: "all" },
            onProgress: (p) => progress.push(p),
            transport,
        });

        expect(out).toEqual([{ uuid: "u1" }]);
        expect(calls).toHaveLength(1);
        expect(calls[0]!.method).toBe("POST");
        expect(calls[0]!.url).toBe("/upload");
        const fd = calls[0]!.body as FormData;
        expect(fd.get("override")).toBe("1");
        expect(fd.get("placeholders")).toBe("all");
        expect(progress.at(-1)?.phase).toBe("processing");
    });

    test("chunks large files, retries transient errors, recovers 409 already-received, and commits", async () => {
        const fetchCalls: { url: string; method: string; body?: string }[] = [];
        const putOffsets: string[] = [];
        let receivedBytes = "";
        let secondChunkAttempts = 0;
        let thirdChunkAttempts = 0;

        const transport: UploadTransport = {
            fetch: (async (input: RequestInfo | URL, init?: RequestInit) => {
                const url = String(input);
                const method = init?.method ?? "GET";
                const body = typeof init?.body === "string" ? init.body : undefined;
                fetchCalls.push({ url, method, body });
                if (url === "/api/uploads" && method === "POST") {
                    return new Response(JSON.stringify({ id: "sess123", chunkBytes: 4 }), { status: 201 });
                }
                if (url === "/upload" && method === "POST") {
                    return new Response(JSON.stringify([{ uuid: "book-big" }]), { status: 200 });
                }
                return new Response("not found", { status: 404 });
            }) as typeof fetch,
            sendBody: async (method, url, body, onProgress): Promise<SendResult> => {
                expect(method).toBe("PUT");
                const blob = body as Blob;
                const chunkText = await blob.text();
                putOffsets.push(url);
                onProgress(blob.size, blob.size);

                // Simulate transient 503 on second chunk's first attempt.
                if (url.endsWith("offset=4")) {
                    secondChunkAttempts++;
                    if (secondChunkAttempts === 1) {
                        return { status: 503, statusText: "Service Unavailable", text: "busy" };
                    }
                }
                // Simulate network drop after server saved third chunk -> retry gets 409 with received=10.
                if (url.endsWith("offset=8")) {
                    thirdChunkAttempts++;
                    if (thirdChunkAttempts === 1) {
                        receivedBytes += chunkText;
                        throw new UploadHttpError("Network error", 0);
                    }
                    return {
                        status: 409,
                        statusText: "Conflict",
                        text: JSON.stringify({ error: "chunk offset mismatch", received: 10 }),
                    };
                }
                receivedBytes += chunkText;
                return { status: 200, statusText: "OK", text: JSON.stringify({ received: receivedBytes.length, complete: false }) };
            },
            sleep: async () => {},
        };

        const file = new File(["0123456789"], "Big.pdf");
        const progress: UploadProgress[] = [];
        const res = await uploadFiles<{ uuid: string }[]>({
            url: "/upload",
            fieldName: "books",
            files: [file],
            chunkBytes: 4,
            fields: { override: true },
            onProgress: (p) => progress.push(p),
            transport,
        });

        expect(res).toEqual([{ uuid: "book-big" }]);
        expect(receivedBytes).toBe("0123456789");
        expect(secondChunkAttempts).toBe(2);
        expect(thirdChunkAttempts).toBe(2);
        expect(putOffsets).toEqual([
            "/api/uploads/sess123/files/0?offset=0",
            "/api/uploads/sess123/files/0?offset=4",
            "/api/uploads/sess123/files/0?offset=4",
            "/api/uploads/sess123/files/0?offset=8",
            "/api/uploads/sess123/files/0?offset=8",
        ]);
        expect(fetchCalls).toHaveLength(2);
        expect(JSON.parse(fetchCalls[1]!.body!)).toEqual({ uploadId: "sess123", override: true });
        expect(progress.some((p) => p.parts === 3 && p.part === 2)).toBe(true);
        expect(progress.at(-1)?.phase).toBe("processing");
    });

    test("deletes server session on fatal chunk error and explains 413 clearly", async () => {
        const deleted: string[] = [];
        const transport: UploadTransport = {
            fetch: (async (input: RequestInfo | URL, init?: RequestInit) => {
                const url = String(input);
                const method = init?.method ?? "GET";
                if (url === "/api/uploads" && method === "POST") {
                    return new Response(JSON.stringify({ id: "sess-abort", chunkBytes: 4 }), { status: 201 });
                }
                if (method === "DELETE") {
                    deleted.push(url);
                    return new Response(null, { status: 204 });
                }
                return new Response("", { status: 500 });
            }) as typeof fetch,
            sendBody: async (): Promise<SendResult> => ({
                status: 413,
                statusText: "Payload Too Large",
                text: "<html>413 Request Entity Too Large</html>",
            }),
            sleep: async () => {},
        };

        let caught: unknown;
        try {
            await uploadFiles({
                url: "/book/add-format/abc",
                fieldName: "files",
                files: [new File(["0123456789"], "Big.pdf")],
                chunkBytes: 4,
                transport,
            });
        } catch (err) {
            caught = err;
        }

        expect(caught).toBeInstanceOf(UploadHttpError);
        expect((caught as UploadHttpError).status).toBe(413);
        expect((caught as UploadHttpError).message).toContain("-upload-chunk-mb");
        expect(deleted).toEqual(["/api/uploads/sess-abort"]);
    });
});
