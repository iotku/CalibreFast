/**
 * Read aloud on the lock screen and in the system's media controls (the
 * Media Session API): the book's title, author and cover, with play/pause
 * and the previous or next sentence. They show while audio plays, which the
 * narrator's engine keeps up while reading (see tts.ts).
 *
 * Title and author are the book's metadata, so hostile: they go in as plain
 * strings (MediaMetadata never parses them). The cover is a path we build.
 */

export interface MediaInfo {
    title: string;
    author: string;
    /** A same-origin path to the cover, or "" for none. */
    cover: string;
}

export interface MediaControls {
    play(): void;
    pause(): void;
    skip(dir: 1 | -1): void;
}

export interface MediaSessionHandle {
    /** Playing or paused: shows the book and the state. */
    state(playing: boolean): void;
    /** Read aloud was closed: takes the book off the lock screen. */
    clear(): void;
}

export function setupMediaSession(info: () => MediaInfo, controls: MediaControls): MediaSessionHandle {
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
