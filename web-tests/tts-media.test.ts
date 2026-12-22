// Read aloud's media controls in the Fire TV app: the app has the media
// session, and passes messages (web/shell.ts).
import { afterEach, expect, test } from "bun:test";
import { setupMediaSession } from "../web/tts-media.ts";

const g = globalThis as Record<string, unknown>;
const saved = { window: g["window"], document: g["document"] };
afterEach(() => Object.assign(g, saved));

function inApp() {
    const sent: unknown[] = [];
    let hear: (e: { data: unknown }) => void = () => {};
    g["window"] = {
        cfShell: {
            postMessage: (m: string) => sent.push(JSON.parse(m)),
            addEventListener: (_: string, fn: typeof hear) => (hear = fn),
        },
    };
    g["document"] = { title: "A page" };
    const did: string[] = [];
    const media = setupMediaSession(() => ({ title: 'A "Book"', author: "Ashton, Hugh", cover: "/cover-thumb/x" }), {
        play: () => did.push("play"),
        pause: () => did.push("pause"),
        skip: (dir, n = 1) => did.push(`skip ${dir * n}`),
    });
    return { sent, did, media, hear: (m: unknown) => hear({ data: typeof m === "string" ? m : JSON.stringify(m) }) };
}

test("the app is told what is read, and when it stops", () => {
    const { sent, media } = inApp();
    media.state(true);
    media.state(false);
    media.clear();
    const book = { type: "media", title: 'A "Book"', author: "Ashton, Hugh" };
    expect(sent).toEqual([{ ...book, state: "playing" }, { ...book, state: "paused" }, { type: "media", state: "none" }]);
});

test("Alexa's commands reach read aloud, seconds as sentences", () => {
    const { did, media, hear } = inApp();
    media.state(true);
    for (const command of ["pause", "play", "next", "previous"]) hear({ type: "media", command, seconds: 0 });
    hear({ type: "media", command: "seek", seconds: -30 });
    hear({ type: "media", command: "seek", seconds: 1 });
    expect(did).toEqual(["pause", "play", "skip 1", "skip -1", "skip -6", "skip 1"]);
});

test("nothing is done when read aloud is closed, or for a message that makes no sense", () => {
    const { did, media, hear } = inApp();
    hear({ type: "media", command: "play" });
    media.state(true);
    for (const m of ["not json", "null", { type: "media" }, { type: "media", command: "seek", seconds: "9" }, { type: "button", command: "play" }]) hear(m);
    media.clear();
    hear({ type: "media", command: "play" });
    expect(did).toEqual([]);
});
