/**
 * Keeps the screen on in the readers (the Screen Wake Lock API): the whole
 * time a book is read aloud, and otherwise until nothing has been touched and
 * no page turned for a while, so a phone left on a table still goes to sleep.
 * "Keep screen on" in the settings sheet turns it off (reader-settings.ts).
 *
 * The browser drops the lock by itself whenever the page is hidden, and may
 * refuse it or take it back (battery saver). So nothing here remembers having
 * asked: sync() compares what is held with what is wanted, and runs again at
 * every sign of life, sentences read aloud included.
 */

import { getSettings, onSettingsChange } from "./reader-settings.js";

/** How long the screen stays on after the last touch, key or page turn. */
export const IDLE_MS = 10 * 60_000;

let speaking = false;
let activeUntil = 0;
let idleTimer: ReturnType<typeof setTimeout> | undefined;

let lock: WakeLockSentinel | null = null;
let syncing = false;
let again = false;

/** Browsers offer it only over https (and localhost); some not at all. */
function supported(): boolean {
    return "wakeLock" in navigator;
}

function wanted(): boolean {
    return getSettings().keepAwake && document.visibilityState === "visible" && (speaking || Date.now() < activeUntil);
}

/** One request or release at a time; what changes meanwhile is looked at after it. */
async function sync(): Promise<void> {
    if (!supported()) return;
    if (syncing) {
        again = true;
        return;
    }
    syncing = true;
    do {
        again = false;
        try {
            if (wanted() && !lock) {
                const got = await navigator.wakeLock.request("screen");
                if (!got.released) {
                    lock = got;
                    got.addEventListener("release", () => {
                        if (lock === got) lock = null;
                    });
                }
                if (!wanted()) again = true;
            } else if (!wanted() && lock) {
                const had = lock;
                lock = null;
                await had.release();
            }
        } catch {
            /* refused (battery saver, page just hidden): the next sign of life asks again */
        }
    } while (again);
    syncing = false;
}

/** Someone is here: a touch, a key, a page turned by hand. */
function active(): void {
    activeUntil = Date.now() + IDLE_MS;
    clearTimeout(idleTimer);
    idleTimer = setTimeout(() => void sync(), IDLE_MS + 50);
    void sync();
}

/** The place in the book changed. While reading aloud that's the voice's doing, not a sign of someone there. */
export function pageTurned(): void {
    if (!speaking) active();
}

/** Reading aloud started, went on to another sentence (true) or stopped (false). */
export function readingAloud(on: boolean): void {
    speaking = on;
    void sync();
}

/** Starts keeping the screen on for the reader that just opened. */
export function setupKeepAwake(): void {
    if (!supported()) {
        document.getElementById("keep-awake-group")?.remove(); // a switch that does nothing
        return;
    }
    for (const type of ["pointerdown", "keydown", "wheel"]) {
        document.addEventListener(type, active, { capture: true, passive: true });
    }
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible") active();
        else void sync();
    });
    onSettingsChange((_s, changed) => {
        if (changed.includes("keepAwake")) void sync();
    });
    active();
}
