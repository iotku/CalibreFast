import { beforeEach, describe, expect, test } from "bun:test";

/**
 * Favorite, status and rating changes the server refuses for good
 * (pending-marks.ts sendMark, through send-pending.ts): put back to what the
 * server still has, with the page told why; a 5xx keeps them for a retry;
 * a newer change made while the refused one was out isn't undone.
 *
 * No browser: localStorage, window and document are shimmed, and fetch
 * answers as the test says.
 */

class MemoryStorage {
    getItem(k: string): string | null {
        return Object.hasOwn(this, k) ? (this as unknown as Record<string, string>)[k]! : null;
    }
    setItem(k: string, v: string): void {
        (this as unknown as Record<string, string>)[k] = String(v);
    }
    removeItem(k: string): void {
        delete (this as unknown as Record<string, string>)[k];
    }
    clear(): void {
        for (const k of Object.keys(this)) this.removeItem(k);
    }
}

const storage = new MemoryStorage();
const g = globalThis as unknown as Record<string, unknown>;
g["localStorage"] = storage;
g["window"] = new EventTarget();
const doc = new EventTarget() as EventTarget & { visibilityState: string };
doc.visibilityState = "visible";
g["document"] = doc;

type Answer = { status: number; body?: unknown; text?: string };
let answer: (url: string, body: Record<string, unknown>) => Answer | Promise<Answer> = () => ({ status: 200, body: {} });
const requests: { url: string; body: Record<string, unknown> }[] = [];
g["fetch"] = async (url: string, init: RequestInit): Promise<Response> => {
    const body = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
    requests.push({ url, body });
    const a = await answer(url, body);
    const text = a.text ?? JSON.stringify(a.body ?? {});
    return new Response(text, { status: a.status, headers: { "content-type": "application/json" } });
};

const { MARK_REFUSED, noteMark, pendingMark, refusalMessage, refusalReason } = await import("../web/pending-marks.ts");
const { sendPending } = await import("../web/send-pending.ts");
type MarkRefusal = import("../web/pending-marks.ts").MarkRefusal;
type BookChange = import("../web/reading.ts").BookChange;

const USER = "reader";
const BOOK = "book-1";

let told: BookChange[] = [];
let refused: MarkRefusal[] = [];
document.addEventListener("cf:status", (e) => told.push((e as CustomEvent<BookChange>).detail));
document.addEventListener(MARK_REFUSED, (e) => refused.push((e as CustomEvent<MarkRefusal>).detail));

beforeEach(() => {
    storage.clear();
    requests.length = 0;
    told = [];
    refused = [];
    answer = () => ({ status: 200, body: {} });
});

describe("a change the server refuses for good", () => {
    for (const status of [400, 404, 409]) {
        test(`status ${status}: dropped, put back to what the server had, and said why`, async () => {
            answer = () => ({ status, text: "this book isn't in the library yet: it can only be saved" });
            noteMark(USER, BOOK, { status: "finished" }, { status: "" });
            await sendPending(USER);

            expect(requests.map((r) => r.url)).toEqual([`/api/me/books/${BOOK}/status`]);
            expect(pendingMark(USER, BOOK)).toBeNull();
            expect(told).toEqual([{ uuid: BOOK, status: "" }]);
            expect(refused).toHaveLength(1);
            const r = refused[0]!;
            expect(r).toMatchObject({ uuid: BOOK, field: "status", value: "finished", was: "", status });
            const words = refusalMessage(r, "this book");
            expect(words).toStartWith("Couldn't set this book to Finished: ");
            expect(words).toEndWith("It's back to Not reading.");
            if (status === 404) expect(words).toContain("no longer in the library");
            else expect(words).toContain("it can only be saved");
        });
    }

    test("favorite and rating are put back too, and other fields still go", async () => {
        answer = (url) => (url.endsWith("/favorite") ? { status: 409, body: { error: "not allowed" } } : { status: 200, body: { status: "wanted" } });
        noteMark(USER, BOOK, { favorite: true }, { favorite: false });
        noteMark(USER, BOOK, { status: "wanted" }, { status: "" });
        await sendPending(USER);

        expect(requests.map((r) => r.url.split("/").pop())).toEqual(["favorite", "status"]);
        expect(pendingMark(USER, BOOK)).toBeNull();
        expect(told).toEqual([
            { uuid: BOOK, favorite: false },
            { uuid: BOOK, status: "wanted" },
        ]);
        expect(refused.map((r) => [r.field, r.was, r.reason])).toEqual([["favorite", false, "not allowed"]]);
        expect(refusalMessage(refused[0]!, "this book")).toBe("Couldn't add this book to favorites: not allowed.");

        refused = [];
        told = [];
        answer = () => ({ status: 400, text: "rating must be 0-10" });
        noteMark(USER, BOOK, { rating: 7 }, { rating: 4 });
        await sendPending(USER);
        expect(told).toEqual([{ uuid: BOOK, rating: 4 }]);
        expect(refusalMessage(refused[0]!, "this book")).toBe("Couldn't save your rating of this book: rating must be 0-10.");
        expect(pendingMark(USER, BOOK)).toBeNull();
    });

    test("what was shown is the server's before the first change waiting, not an unsent one", async () => {
        answer = () => ({ status: 500, text: "could not save" });
        noteMark(USER, BOOK, { status: "wanted" }, { status: "paused" });
        await sendPending(USER);
        noteMark(USER, BOOK, { status: "finished" }, { status: "wanted" }); // "wanted" never reached the server
        answer = () => ({ status: 409, text: "no" });
        await sendPending(USER);
        expect(told).toEqual([{ uuid: BOOK, status: "paused" }]);
    });

    test("a record from before `was` was kept: dropped and said, nothing to put back", async () => {
        answer = () => ({ status: 404, text: "no such book" });
        noteMark(USER, BOOK, { favorite: true });
        await sendPending(USER);
        expect(pendingMark(USER, BOOK)).toBeNull();
        expect(told).toEqual([]);
        expect(refused).toHaveLength(1);
        expect(refused[0]!.was).toBeUndefined();
    });
});

describe("a change the server couldn't take now", () => {
    test("5xx: kept, nothing put back, and sent again next time", async () => {
        answer = () => ({ status: 500, text: "could not save" });
        noteMark(USER, BOOK, { status: "finished" }, { status: "" });
        await sendPending(USER);
        expect(pendingMark(USER, BOOK)?.status).toBe("finished");
        expect(told).toEqual([]);
        expect(refused).toEqual([]);

        answer = () => ({ status: 200, body: { status: "finished" } });
        await sendPending(USER);
        expect(requests).toHaveLength(2);
        expect(pendingMark(USER, BOOK)).toBeNull();
        expect(told).toEqual([{ uuid: BOOK, status: "finished" }]);
    });
});

describe("a newer change made while the refused one was out", () => {
    test("isn't rolled back over; it's sent next, and put back to the server's own if refused in turn", async () => {
        let release!: () => void;
        const held = new Promise<void>((r) => (release = r));
        answer = async () => {
            await held;
            return { status: 409, text: "no" };
        };
        noteMark(USER, BOOK, { status: "finished" }, { status: "" });
        const first = sendPending(USER);
        expect(requests[0]?.body["status"]).toBe("finished"); // already on its way
        // The user picks another status while "finished" is on its way.
        noteMark(USER, BOOK, { status: "paused" }, { status: "finished" });
        release();
        await first;

        expect(pendingMark(USER, BOOK)?.status).toBe("paused");
        expect(told).toEqual([]); // nothing painted back over "paused"
        expect(refused).toEqual([]);

        // The next run sends the change made meanwhile.
        answer = () => ({ status: 409, text: "no" });
        await sendPending(USER);
        expect(pendingMark(USER, BOOK)).toBeNull();
        expect(told).toEqual([{ uuid: BOOK, status: "" }]); // the server's, not the unsent "finished"
        expect(refused.map((r) => r.value)).toEqual(["paused"]);
    });

    test("a change taken while a newer one waits: that one's put back to what the server took", async () => {
        let release!: () => void;
        const held = new Promise<void>((r) => (release = r));
        answer = async () => {
            await held;
            return { status: 200, body: { status: "finished" } };
        };
        noteMark(USER, BOOK, { status: "finished" }, { status: "" });
        const first = sendPending(USER);
        noteMark(USER, BOOK, { status: "paused" }, { status: "finished" });
        release();
        await first;
        expect(pendingMark(USER, BOOK)?.was?.status).toBe("finished");

        told = [];
        answer = () => ({ status: 400, text: "bad status" });
        await sendPending(USER);
        expect(told).toEqual([{ uuid: BOOK, status: "finished" }]);
    });
});

describe("refusalReason", () => {
    test("plain text and JSON errors; nothing for HTML, bare codes or long answers", () => {
        const err = (m: string): Error => new Error(m);
        expect(refusalReason(err("this book isn't in the library yet: it can only be saved"))).toBe("this book isn't in the library yet: it can only be saved");
        expect(refusalReason(err('{"error":"refused by the test."}'))).toBe("refused by the test");
        expect(refusalReason(err("<html><body>409</body></html>"))).toBe("");
        expect(refusalReason(err("HTTP 409"))).toBe("");
        expect(refusalReason(err("x".repeat(200)))).toBe("");
        expect(refusalReason("nope")).toBe("");
    });
});
