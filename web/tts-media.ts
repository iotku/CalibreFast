/**
 * Read aloud on the lock screen and in the system's media controls (the
 * Media Session API): the book's title, author and cover, with play/pause
 * and the previous or next sentence. They show while audio plays, which the
 * narrator's engine keeps up while reading (see tts.ts).
 *
 * In the Fire TV app, whose web view has no Media Session, the app has one and
 * passes on what Alexa is told (shell.ts).
 *
 * Title and author are the book's metadata, so hostile: they go in as plain
 * strings (MediaMetadata never parses them). The cover is a path we build.
 */
import { inShell, onShell, tellShell } from "./shell.js";

export interface MediaInfo {
    title: string;
    author: string;
    /** A same-origin path to the cover, or "" for none. */
    cover: string;
}

export interface MediaControls {
    play(): void;
    pause(): void;
    skip(dir: 1 | -1, sentences?: number): void;
}

export interface MediaSessionHandle {
    /** Playing or paused: shows the book and the state. */
    state(playing: boolean): void;
    /** Read aloud was closed: takes the book off the lock screen. */
    clear(): void;
}

/** About how long a sentence takes to say: "rewind 30 seconds" goes back this many into 30. */
const SENTENCE_SECONDS = 5;

function shellSession(info: () => MediaInfo, controls: MediaControls): MediaSessionHandle {
    let open = false;
    onShell("media", ({ command, seconds }) => {
        if (!open) return;
        if (command === "play") controls.play();
        else if (command === "pause") controls.pause();
        else if (command === "next") controls.skip(1);
        else if (command === "previous") controls.skip(-1);
        else if (command === "seek" && typeof seconds === "number" && seconds) {
            controls.skip(seconds > 0 ? 1 : -1, Math.max(1, Math.round(Math.abs(seconds) / SENTENCE_SECONDS)));
        }
    });
    return {
        state(playing) {
            open = true;
            const { title, author } = info();
            tellShell({ type: "media", state: playing ? "playing" : "paused", title: title || document.title, author });
        },
        clear() {
            open = false;
            tellShell({ type: "media", state: "none" });
        },
    };
}

export function setupMediaSession(info: () => MediaInfo, controls: MediaControls): MediaSessionHandle {
    if (inShell()) return shellSession(info, controls);
    if (!("mediaSession" in navigator) || typeof MediaMetadata !== "function") return { state() {}, clear() {} };
    const ms = navigator.mediaSession;
    const handlers: [MediaSessionAction, MediaSessionActionHandler | null][] = [
        ["play", () => controls.play()],
        ["pause", () => controls.pause()],
        ["stop", () => controls.pause()],
        ["previoustrack", () => controls.skip(-1)],
        ["nexttrack", () => controls.skip(1)],
        // Some lock screens show only these: a sentence back or on, too.
        ["seekbackward", () => controls.skip(-1)],
        ["seekforward", () => controls.skip(1)],
    ];
    let set = false;
    const setHandlers = (on: boolean): void => {
        if (set === on) return;
        set = on;
        for (const [action, fn] of handlers) {
            try {
                ms.setActionHandler(action, on ? fn : null);
            } catch {
                // not an action this browser knows
            }
        }
    };

    return {
        state(playing) {
            setHandlers(true);
            const { title, author, cover } = info();
            const now = ms.metadata;
            if (!now || now.title !== title || now.artist !== author) {
                ms.metadata = new MediaMetadata({
                    title: title || document.title,
                    artist: author,
                    artwork: cover ? [{ src: cover }] : [],
                });
            }
            ms.playbackState = playing ? "playing" : "paused";
        },
        clear() {
            setHandlers(false);
            ms.metadata = null;
            ms.playbackState = "none";
        },
    };
}

/** The cover's path for a library book, or "" (a book in the import queue has none yet). */
export function coverPath(uuid: string): string {
    return new URLSearchParams(location.search).has("import") ? "" : `/cover-thumb/${encodeURIComponent(uuid)}`;
}
