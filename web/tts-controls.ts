/**
 * Read aloud's controls, the same in both readers (templates/reader-parts.html,
 * "reader-tts"): the top bar's speaker button opens a bar with previous and
 * next sentence, play/pause, speed, voice, volume and normalizing it. The reader supplies what is
 * read (reader-tts.ts for EPUB, reader-pdf-tts.ts for PDF); this runs the
 * narrator, keeps the screen on while it reads, puts the book on the lock
 * screen (tts-media.ts), and saves speed and voice. Volume and normalizing
 * are reader settings (reader-settings.ts), bound to the bar's controls.
 *
 * With the screen locked or the app in the background, reading goes on
 * (the engine keeps audio playing, tts.ts) but the page isn't drawn: the
 * reader reads on without turning pages, and onVisible brings the page to
 * the sentence being read when it's back.
 */

import { byId, el, maybeId, modalOpen } from "./dom.js";
import { bindSettingControls, getSettings, onSettingsChange, setSettings } from "./reader-settings.js";
import { onServerBack } from "./server-watch.js";
import { browserSpeechAvailable, Narrator, type Chunk, type SpeakOptions, type SpeechEngine } from "./tts.js";
import { AudioNotAllowedError, isAIVoice, MY_ENGINE_KEY, voiceRouter } from "./tts-ai.js";
import { setupMediaSession, type MediaInfo } from "./tts-media.js";

export type StartHereResult = boolean | "loading";

export interface ReadAloudSource<C extends Chunk> {
    /** The language to read in (a BCP 47 tag), or "". */
    lang(): string;
    /** Loads the chunks from the place on screen with narrator.load(). False: nothing to read; "loading": book not ready yet. */
    startHere(narrator: Narrator<C>): Promise<StartHereResult> | StartHereResult;
    /** A chunk is about to be read: highlight it, bring it on screen. */
    onChunk(chunk: C): Promise<void> | void;
    /** The chunks ran out: load the next ones and resolve true, or false at the end. */
    onEnd(narrator: Narrator<C>): Promise<boolean>;
    /** Skipped backward past the first chunk: load the previous chapter/page at its last chunk. */
    onStart?(narrator: Narrator<C>): Promise<boolean>;
    /**
     * The number of the chapter a chunk is in (later ones are higher), where the
     * chunks loaded at once aren't a chapter (a PDF's pages): "End of chapter"
     * then stops at the first chunk of the next. Without it, it stops when the
     * chunks run out.
     */
    chapterOf?(chunk: C): Promise<number>;
    /** Only a part of the chapter is loaded (a footnote): its end isn't the chapter's. */
    excerpt?(): boolean;
    /** Read aloud was closed: take the highlight away. */
    onClose(): void;
    /** The page is shown again after reading on hidden: bring it to the sentence being read. */
    onVisible(narrator: Narrator<C>): void;
    /** The book, for the lock screen. */
    mediaInfo(): MediaInfo;
    toast(msg: string): void;
    /** Reading aloud started (true) or stopped (the reading stats). */
    onPlaying?(playing: boolean): void;
    /** Optional engine override (used by tests). */
    engine?: SpeechEngine;
}

export interface ReadAloudControls<C extends Chunk> {
    narrator: Narrator<C>;
    /** Open the read-aloud bar (if closed) and begin reading from a custom loader (e.g. a selection). */
    startFrom(load: (narrator: Narrator<C>) => Promise<StartHereResult> | StartHereResult): void;
    /** Handle TTS keyboard shortcuts (Space, [, ]) while the bar is open; returns true if consumed. */
    handleKey(e: KeyboardEvent): boolean;
    /** The reader went somewhere else in the book: "End of chapter" means the chapter there. */
    moved(): void;
}

/** Delay before showing the buffering pulse on Play (--duration-wait: 100ms in scales.css). */
const BUFFER_DELAY_MS = 100;
/** Play pressed before the page is drawn (between two chapters, a book just opened): how long it waits, and how often it looks. */
const LOAD_WAIT_MS = 10_000;
const LOAD_CHECK_MS = 50;

/** Wires up the controls; null when the page has none. */
export function setupReadAloudControls<C extends Chunk>(source: ReadAloudSource<C>): ReadAloudControls<C> | null {
    if (!maybeId("tts-btn") || !maybeId("tts-bar")) return null;
    const button = byId("tts-btn");
    const bar = byId("tts-bar");
    const playBtn = byId("tts-play");
    const rateSel = byId("tts-rate") as HTMLSelectElement;
    const voiceSel = byId("tts-voice") as HTMLSelectElement;
    const sleepSel = maybeId("tts-sleep") as HTMLSelectElement | null;
    // The browser's voices (when supported), and any AI voices (tts-ai.ts), chosen by voice.
    const engine =
        source.engine ??
        voiceRouter(() =>
            source.toast(
                browserSpeechAvailable()
                    ? "The AI voice isn't answering: reading with the browser's voice for now."
                    : "The AI voice isn't answering.",
            ),
        );
    const options = (): SpeakOptions => ({
        rate: Math.min(Math.max(getSettings().ttsRate, 0.5), 3),
        // With no voices of the browser's, the menu shows the one there is (fillVoices).
        voice: getSettings().ttsVoice || (browserSpeechAvailable() ? "" : voiceSel.value),
        lang: source.lang() || navigator.language,
        volume: Math.min(Math.max(getSettings().ttsVolume, 0), 200) / 100,
        evenLoudness: getSettings().ttsNormalize,
    });
    /** In a tap: lets the voice's audio start later, out of it. */
    const prime = (): void => engine.prime?.(options());

    // Monotonic token incremented on open/close/play so a stale async start() never starts playback on a closed bar.
    let barGen = 0;

    // ---- buffering indicator (>100 ms delay per DESIGN.md) ----
    let bufferTimer = 0;
    function setBuffering(on: boolean): void {
        window.clearTimeout(bufferTimer);
        bufferTimer = 0;
        if (!on) {
            playBtn.classList?.remove("is-buffering");
            playBtn.removeAttribute?.("aria-busy");
            playBtn.title = narrator.playing ? "Pause" : "Read aloud";
            return;
        }
        bufferTimer = window.setTimeout(() => {
            bufferTimer = 0;
            if (!narrator.playing) return;
            playBtn.classList?.add("is-buffering");
            playBtn.setAttribute("aria-busy", "true");
            playBtn.title = "Loading voice…";
        }, BUFFER_DELAY_MS);
    }

    // ---- sleep timer (minutes countdown while playing, or end of chapter) ----
    let sleepMode: "" | "timed" | "chapter" = "";
    let sleepRemainingMs = 0;
    let sleepStartedAt = 0;
    let sleepTimeout = 0;
    let pausedAtChapterEnd = false;
    /** With source.chapterOf: the chapter "End of chapter" is to stop after; null until a chunk of it is read. */
    let sleepChapter: number | null = null;

    /** Whether c is where "End of chapter" stops: the first chunk of a later chapter than the one before. */
    async function startsNextChapter(c: C): Promise<boolean> {
        if (sleepMode !== "chapter" || !source.chapterOf || !narrator.playing) return false;
        const chapter = await source.chapterOf(c);
        // Skipped, paused or the timer changed meanwhile: not this chunk's to decide.
        if (sleepMode !== "chapter" || !narrator.playing || narrator.current !== c) return false;
        const before = sleepChapter;
        sleepChapter = chapter;
        return before !== null && chapter > before;
    }

    function pauseSleepClock(): void {
        if (!sleepTimeout) return;
        window.clearTimeout(sleepTimeout);
        sleepTimeout = 0;
        if (sleepStartedAt) {
            sleepRemainingMs = Math.max(0, sleepRemainingMs - (Date.now() - sleepStartedAt));
            sleepStartedAt = 0;
        }
    }

    function clearSleep(): void {
        pauseSleepClock();
        sleepMode = "";
        sleepRemainingMs = 0;
        sleepChapter = null;
        if (sleepSel) {
            sleepSel.value = "";
            sleepSel.title = "Sleep timer";
        }
    }

    function armSleepClock(): void {
        if (sleepMode !== "timed" || !narrator.playing) return;
        pauseSleepClock();
        if (sleepRemainingMs <= 0) {
            clearSleep();
            narrator.pause();
            source.toast("Sleep timer finished.");
            return;
        }
        sleepStartedAt = Date.now();
        if (sleepSel) {
            const mins = Math.max(1, Math.ceil(sleepRemainingMs / 60_000));
            sleepSel.title = `Sleep timer: ${mins} min left`;
        }
        sleepTimeout = window.setTimeout(() => {
            sleepTimeout = 0;
            sleepStartedAt = 0;
            clearSleep();
            narrator.pause();
            source.toast("Sleep timer finished.");
        }, sleepRemainingMs);
    }

    sleepSel?.addEventListener("change", () => {
        const val = sleepSel.value;
        pauseSleepClock();
        if (!val) {
            clearSleep();
            return;
        }
        if (val === "chapter") {
            sleepMode = "chapter";
            sleepRemainingMs = 0;
            sleepChapter = null;
            const now = narrator.current;
            if (now && source.chapterOf) void source.chapterOf(now).then((n) => (sleepChapter ??= n));
            sleepSel.title = "Sleep timer: end of chapter";
            source.toast("Will stop at the end of this chapter.");
            return;
        }
        const mins = Number.parseInt(val, 10);
        if (!Number.isFinite(mins) || mins <= 0) {
            clearSleep();
            return;
        }
        sleepMode = "timed";
        sleepRemainingMs = mins * 60_000;
        source.toast(`Sleep timer set for ${mins} min.`);
        if (narrator.playing) armSleepClock();
    });

    const media = setupMediaSession(() => source.mediaInfo(), {
        play: resumePlay,
        pause: () => narrator.pause(),
        skip: (dir, sentences) => narrator.skip(dir, sentences),
    });

    const narrator: Narrator<C> = new Narrator<C>(engine, {
        options,
        onChunk: async (c) => {
            pausedAtChapterEnd = false;
            if (await startsNextChapter(c)) {
                clearSleep();
                narrator.pause(); // Play goes on from here
                source.toast("Paused at end of chapter.");
                return;
            }
            return source.onChunk(c);
        },
        onEnd: async () => {
            if (sleepMode === "chapter" && !source.chapterOf && !source.excerpt?.()) {
                clearSleep();
                pausedAtChapterEnd = true;
                source.toast("Paused at end of chapter.");
                return false;
            }
            pausedAtChapterEnd = false;
            return source.onEnd(narrator);
        },
        onStart: source.onStart
            ? () => {
                  pausedAtChapterEnd = false;
                  return source.onStart!(narrator);
              }
            : undefined,
        onBuffering: setBuffering,
        onState: (playing) => {
            source.onPlaying?.(playing);
            playBtn.setAttribute("aria-label", playing ? "Pause" : "Read aloud");
            if (!playBtn.classList?.contains("is-buffering")) playBtn.title = playing ? "Pause" : "Read aloud";
            playBtn.querySelector("use")?.setAttribute("href", playing ? "#i-pause" : "#i-play");
            if (playing) armSleepClock();
            else pauseSleepClock();
            void wakeLock(playing);
            if (!bar.hidden) media.state(playing);
        },
        onError: (err) => {
            setBuffering(false);
            if (err instanceof AudioNotAllowedError) {
                source.toast(err.message);
                return;
            }
            console.error(err);
            source.toast(
                !browserSpeechAvailable() && err instanceof Error
                    ? `Reading aloud stopped: ${err.message}`
                    : "Reading aloud stopped: the voice failed.",
            );
        },
    });

    // ---- keeping the screen on while reading (else the phone sleeps and speech stops) ----

    let lock: { release(): Promise<void> } | null = null;
    async function wakeLock(on: boolean): Promise<void> {
        const wl = (navigator as Navigator & { wakeLock?: { request(type: "screen"): Promise<{ release(): Promise<void> }> } }).wakeLock;
        try {
            if (on && !lock && wl) lock = await wl.request("screen");
            else if (!on && lock) {
                await lock.release();
                lock = null;
            }
        } catch {
            lock = null; // not allowed (battery saver, hidden page): read anyway
        }
    }
    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState !== "visible" || bar.hidden) return;
        if (narrator.playing) void wakeLock(true);
        source.onVisible(narrator);
    });

    // ---- open, close, play ----

    /** Loads what to read, waiting for the page if it isn't drawn yet. False if there's nothing, or gen is over (closed, or pressed again). */
    async function start(gen: number, loader: (n: Narrator<C>) => Promise<StartHereResult> | StartHereResult = source.startHere): Promise<boolean> {
        const began = performance.now();
        let said = false;
        let res = await loader(narrator);
        while (res === "loading" && performance.now() - began < LOAD_WAIT_MS) {
            await new Promise((go) => setTimeout(go, LOAD_CHECK_MS));
            if (gen !== barGen || bar.hidden) return false;
            res = await loader(narrator);
            if (res === "loading" && !said && performance.now() - began >= BUFFER_DELAY_MS) {
                said = true;
                source.toast("Loading the book…");
            }
        }
        if (gen !== barGen || bar.hidden) return false;
        if (res === true) return true;
        source.toast(res === "loading" ? "The book is still loading. Try again in a moment." : "There's no text to read here.");
        if (!narrator.playing) engine.hold?.(false, options()); // primed for nothing
        return false;
    }

    async function open(loader: (n: Narrator<C>) => Promise<StartHereResult> | StartHereResult = source.startHere): Promise<void> {
        const gen = ++barGen;
        pausedAtChapterEnd = false;
        sleepChapter = null;
        bar.hidden = false;
        button.setAttribute("aria-expanded", "true");
        showAIOnly();
        engine.clearFailures?.();
        void fillVoices();
        if (await start(gen, loader)) narrator.play();
    }

    function startFrom(loader: (n: Narrator<C>) => Promise<StartHereResult> | StartHereResult): void {
        engine.clearFailures?.();
        prime();
        void open(loader);
    }

    function close(): void {
        barGen++;
        pausedAtChapterEnd = false;
        clearSleep();
        setBuffering(false);
        narrator.pause();
        engine.hold?.(false, options());
        media.clear();
        source.onClose();
        bar.hidden = true;
        button.setAttribute("aria-expanded", "false");
    }

    function resumePlay(): void {
        engine.clearFailures?.();
        prime();
        if (narrator.current || pausedAtChapterEnd) {
            pausedAtChapterEnd = false;
            narrator.play();
        } else {
            const gen = ++barGen;
            void start(gen).then((ok) => {
                if (ok) narrator.play();
            });
        }
    }

    function togglePlay(): void {
        if (narrator.playing) {
            narrator.pause();
            return;
        }
        resumePlay();
    }

    button.addEventListener("click", () => {
        if (bar.hidden) {
            engine.clearFailures?.();
            prime();
            void open();
        } else close();
    });
    byId("tts-close").addEventListener("click", close);
    playBtn.addEventListener("click", togglePlay);
    byId("tts-back").addEventListener("click", () => narrator.skip(-1));
    byId("tts-forward").addEventListener("click", () => narrator.skip(1));

    // ---- speed and voice ----

    rateSel.value = String(getSettings().ttsRate);
    if (rateSel.value === "") rateSel.value = "1";
    rateSel.addEventListener("change", () => {
        const rate = parseFloat(rateSel.value) || 1;
        setSettings({ ttsRate: rate });
        narrator.setRate(rate);
    });
    voiceSel.addEventListener("change", () => {
        engine.clearFailures?.();
        setSettings({ ttsVoice: voiceSel.value });
        if (narrator.playing) prime(); // the new voice's engine takes the audio, in this tap
        narrator.refresh();
    });

    // Volume and normalizing (reader settings) are done to the AI voices'
    // audio only (browsers mostly ignore a volume for their own), so they're
    // offered only with one of them chosen.
    bindSettingControls(bar);
    const aiOnly = [...bar.querySelectorAll<HTMLElement>(".r-tts-ai")];
    const showAIOnly = (): void => {
        // Fall back to the saved voice before fillVoices() finishes populating voiceSel.
        const activeVoice = voiceSel.value || getSettings().ttsVoice;
        for (const el of aiOnly) el.hidden = browserSpeechAvailable() && !isAIVoice(activeVoice);
    };
    voiceSel.addEventListener("change", showAIOnly);
    // Heard from the sentence being read, read again; once the steps stop.
    let louder = 0;
    onSettingsChange((_, changed) => {
        if (!changed.includes("ttsVolume") && !changed.includes("ttsNormalize")) return;
        clearTimeout(louder);
        louder = window.setTimeout(() => narrator.refresh(), 400);
    });

    let voicesComplete = false;
    let fillingVoices: Promise<void> | null = null;
    async function fillVoices(force = false): Promise<void> {
        if (!force && voicesComplete) return;
        if (fillingVoices) return fillingVoices;
        fillingVoices = (async () => {
            const res = engine.voicesResult
                ? await engine.voicesResult()
                : { voices: await engine.voices(), complete: true };
            voicesComplete = res.complete;
            const all = res.voices;
            const base = (source.lang() || navigator.language).toLowerCase().split(/[-_]/)[0];
            // Each AI engine's voices under its own heading, first (a Mac has
            // dozens of its own), then the browser's for the book's language
            // (all of them if there are none).
            const browser = all.filter((v) => !v.group);
            const mine = browser.filter((v) => v.lang.toLowerCase().split(/[-_]/)[0] === base);
            const list = mine.length ? mine : browser;
            // A browser without voices (a TV's web view) has no default one:
            // the menu starts on the user's own AI voice, else the server's.
            const ai = all.filter((v) => v.group);
            const only = browserSpeechAvailable() ? undefined : (ai.find((v) => v.id.startsWith("mine:")) ?? ai[0]);
            const opts: HTMLElement[] = only ? [] : [new Option("Default voice", "")];
            const groups = new Map<string, HTMLOptGroupElement>();
            for (const v of all) {
                if (!v.group) continue;
                let g = groups.get(v.group);
                if (!g) {
                    g = el("optgroup", { label: v.group });
                    groups.set(v.group, g);
                    opts.push(g);
                }
                g.append(new Option(v.label, v.id));
            }
            if (list.length) {
                const own = list.map((v) => new Option(`${v.label} (${v.lang})`, v.id));
                // Under a heading of their own when there are AI ones above.
                if (groups.size) opts.push(el("optgroup", { label: "This browser's voices" }, ...own));
                else opts.push(...own);
            }
            voiceSel.replaceChildren(...opts);
            const saved = getSettings().ttsVoice;
            voiceSel.value = [...list, ...ai].some((v) => v.id === saved) ? saved : (only?.id ?? "");
            showAIOnly();
        })().finally(() => {
            fillingVoices = null;
        });
        return fillingVoices;
    }

    // Re-fetch voices and clear backoffs when the server comes back after an update/restart,
    // when the user edits "My read-aloud voice" in another tab, or when an unlisted voice is rejected.
    onServerBack(() => {
        engine.clearFailures?.();
        voicesComplete = false;
        if (!bar.hidden) void fillVoices(true);
    });
    window.addEventListener("storage", (e) => {
        if (e.key !== MY_ENGINE_KEY && e.key !== null) return;
        engine.clearFailures?.();
        voicesComplete = false;
        if (!bar.hidden) void fillVoices(true);
    });
    engine.onVoicesChanged = () => {
        voicesComplete = false;
        void fillVoices(true);
    };

    // Keyboard shortcuts while the read-aloud bar is open: Space toggles play/pause,
    // [ and ] step backward/forward a sentence. Never steals keys from inputs or modals.
    function handleKey(e: KeyboardEvent): boolean {
        if (bar.hidden || modalOpen() || e.ctrlKey || e.metaKey || e.altKey) return false;
        const t = e.target as Element | null;
        if (t?.closest?.("input, textarea, select, button, [contenteditable='true'], .r-sidebar, .r-sheet")) return false;
        if (e.key === " ") {
            e.preventDefault();
            e.stopImmediatePropagation?.();
            togglePlay();
            return true;
        }
        if (e.key === "[") {
            e.preventDefault();
            e.stopImmediatePropagation?.();
            narrator.skip(-1);
            return true;
        }
        if (e.key === "]") {
            e.preventDefault();
            e.stopImmediatePropagation?.();
            narrator.skip(1);
            return true;
        }
        return false;
    }
    window.addEventListener("keydown", (e) => {
        handleKey(e);
    }, true);

    // Leaving the page (the browser's voice can outlive it). Not when it's
    // hidden first: that's the screen locking or the app going to the
    // background, where reading goes on.
    addEventListener("pagehide", () => {
        if (document.visibilityState === "visible") narrator.pause();
    });
    return { narrator, startFrom, handleKey, moved: () => (sleepChapter = null) };
}
