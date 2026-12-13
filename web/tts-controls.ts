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

import { byId, el, maybeId } from "./dom.js";
import { bindSettingControls, getSettings, onSettingsChange, setSettings } from "./reader-settings.js";
import { browserSpeechAvailable, Narrator, type Chunk, type SpeakOptions } from "./tts.js";
import { isAIVoice, voiceRouter } from "./tts-ai.js";
import { setupMediaSession, type MediaInfo } from "./tts-media.js";

export interface ReadAloudSource<C extends Chunk> {
    /** The language to read in (a BCP 47 tag), or "". */
    lang(): string;
    /** Loads the chunks from the place on screen with narrator.load(). False: nothing to read. */
    startHere(narrator: Narrator<C>): Promise<boolean> | boolean;
    /** A chunk is about to be read: highlight it, bring it on screen. */
    onChunk(chunk: C): Promise<void> | void;
    /** The chunks ran out: load the next ones and resolve true, or false at the end. */
    onEnd(narrator: Narrator<C>): Promise<boolean>;
    /** Read aloud was closed: take the highlight away. */
    onClose(): void;
    /** The page is shown again after reading on hidden: bring it to the sentence being read. */
    onVisible(narrator: Narrator<C>): void;
    /** The book, for the lock screen. */
    mediaInfo(): MediaInfo;
    toast(msg: string): void;
    /** Reading aloud started (true) or stopped (the reading stats). */
    onPlaying?(playing: boolean): void;
}

/** Wires up the controls; null when the page has none or the browser can't speak. */
export function setupReadAloudControls<C extends Chunk>(source: ReadAloudSource<C>): Narrator<C> | null {
    if (!maybeId("tts-btn") || !maybeId("tts-bar")) return null;
    const button = byId("tts-btn");
    const bar = byId("tts-bar");
    if (!browserSpeechAvailable()) {
        button.hidden = true;
        return null;
    }
    const playBtn = byId("tts-play");
    const rateSel = byId("tts-rate") as HTMLSelectElement;
    const voiceSel = byId("tts-voice") as HTMLSelectElement;
    // The browser's voices, and the AI ones there are (tts-ai.ts), chosen by voice.
    const engine = voiceRouter(() => source.toast("The AI voice isn't answering: reading with the browser's voice for now."));
    const options = (): SpeakOptions => ({
        rate: Math.min(Math.max(getSettings().ttsRate, 0.5), 3),
        voice: getSettings().ttsVoice,
        lang: source.lang() || navigator.language,
        volume: Math.min(Math.max(getSettings().ttsVolume, 0), 200) / 100,
        evenLoudness: getSettings().ttsEvenLoudness,
    });
    /** In a tap: lets the voice's audio start later, out of it. */
    const prime = (): void => engine.prime?.(options());

    const media = setupMediaSession(() => source.mediaInfo(), {
        play: () => {
            prime();
            if (narrator.current) narrator.play();
            else void start().then((ok) => ok && narrator.play());
        },
        pause: () => narrator.pause(),
        skip: (dir) => narrator.skip(dir),
    });

    const narrator: Narrator<C> = new Narrator<C>(engine, {
        options,
        onChunk: (c) => source.onChunk(c),
        onEnd: () => source.onEnd(narrator),
        onState: (playing) => {
            source.onPlaying?.(playing);
            playBtn.setAttribute("aria-label", playing ? "Pause" : "Read aloud");
            playBtn.title = playing ? "Pause" : "Read aloud";
            playBtn.querySelector("use")?.setAttribute("href", playing ? "#i-pause" : "#i-play");
            void wakeLock(playing);
            if (!bar.hidden) media.state(playing);
        },
        onError: (err) => {
            console.error(err);
            source.toast("Reading aloud stopped: the voice failed.");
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

    async function start(): Promise<boolean> {
        if (await source.startHere(narrator)) return true;
        source.toast("There's no text to read here.");
        if (!narrator.playing) engine.hold?.(false, options()); // primed for nothing
        return false;
    }

    async function open(): Promise<void> {
        bar.hidden = false;
        button.setAttribute("aria-expanded", "true");
        void fillVoices();
        if (await start()) narrator.play();
    }

    function close(): void {
        narrator.pause();
        engine.hold?.(false, options());
        media.clear();
        source.onClose();
        bar.hidden = true;
        button.setAttribute("aria-expanded", "false");
    }

    button.addEventListener("click", () => {
        if (bar.hidden) {
            prime();
            void open();
        } else close();
    });
    byId("tts-close").addEventListener("click", close);
    playBtn.addEventListener("click", () => {
        if (narrator.playing) {
            narrator.pause();
            return;
        }
        prime();
        if (narrator.current) narrator.play();
        else void start().then((ok) => ok && narrator.play());
    });
    byId("tts-back").addEventListener("click", () => narrator.skip(-1));
    byId("tts-forward").addEventListener("click", () => narrator.skip(1));

    // ---- speed and voice ----

    rateSel.value = String(getSettings().ttsRate);
    if (rateSel.value === "") rateSel.value = "1";
    rateSel.addEventListener("change", () => {
        setSettings({ ttsRate: parseFloat(rateSel.value) || 1 });
        narrator.refresh();
    });
    voiceSel.addEventListener("change", () => {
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
        for (const el of aiOnly) el.hidden = !isAIVoice(voiceSel.value);
    };
    voiceSel.addEventListener("change", showAIOnly);
    // Heard from the sentence being read, read again; once the steps stop.
    let louder = 0;
    onSettingsChange((_, changed) => {
        if (!changed.includes("ttsVolume") && !changed.includes("ttsEvenLoudness")) return;
        clearTimeout(louder);
        louder = window.setTimeout(() => narrator.refresh(), 400);
    });

    let voicesFilled = false;
    async function fillVoices(): Promise<void> {
        if (voicesFilled) return;
        voicesFilled = true;
        const all = await engine.voices();
        const base = (source.lang() || navigator.language).toLowerCase().split(/[-_]/)[0];
        // Each AI engine's voices under its own heading, first (a Mac has
        // dozens of its own), then the browser's for the book's language
        // (all of them if there are none).
        const browser = all.filter((v) => !v.group);
        const mine = browser.filter((v) => v.lang.toLowerCase().split(/[-_]/)[0] === base);
        const list = mine.length ? mine : browser;
        const opts: HTMLElement[] = [new Option("Default voice", "")];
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
        voiceSel.value = [...list, ...all.filter((v) => v.group)].some((v) => v.id === saved) ? saved : "";
        showAIOnly();
    }

    // Leaving the page (the browser's voice can outlive it). Not when it's
    // hidden first: that's the screen locking or the app going to the
    // background, where reading goes on.
    addEventListener("pagehide", () => {
        if (document.visibilityState === "visible") narrator.pause();
    });
    return narrator;
}
