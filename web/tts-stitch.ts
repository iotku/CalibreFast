/**
 * An AI voice's sentences put together as one clip, with pauses we set
 * (tts-ai.ts). Engines differ in the silence they leave around a clip and
 * in the pause they make at a full stop inside one, and few let it be set
 * (Kokoro-FastAPI's [pause:…] tag is read out loud by the others). So each
 * sentence is fetched on its own, its silence trimmed, and the sentences
 * joined with a fixed pause, the same with any engine.
 */

/** Decoded at 48 kHz, like the rest of what read aloud plays (tts.ts). */
const RATE = 48000;
/** Between two sentences, and after the last (before the next chunk). */
export const SENTENCE_PAUSE_S = 0.35;
/** Quieter than this (about -40 dB) is silence. */
const QUIET = 0.01;
/** Kept around the sound, so a soft start or end isn't cut off. */
const MARGIN_S = 0.03;

let ctx: OfflineAudioContext | null = null;

/** The clip as mono samples. Rejects where the browser can't decode it. */
async function decode(blob: Blob): Promise<Float32Array> {
    ctx ??= new OfflineAudioContext(1, 1, RATE);
    const buf = await ctx.decodeAudioData(await blob.arrayBuffer());
    const out = new Float32Array(buf.length);
    for (let c = 0; c < buf.numberOfChannels; c++) {
        const ch = buf.getChannelData(c);
        for (let i = 0; i < out.length; i++) out[i] += ch[i] / buf.numberOfChannels;
    }
    return out;
}

/** Without the silence at either end. */
export function trimSilence(s: Float32Array, rate = RATE): Float32Array {
    let a = 0;
    while (a < s.length && Math.abs(s[a]) < QUIET) a++;
    let b = s.length;
    while (b > a && Math.abs(s[b - 1]) < QUIET) b--;
    if (a >= b) return s.subarray(0, 0);
    const m = Math.round(MARGIN_S * rate);
    return s.subarray(Math.max(0, a - m), Math.min(s.length, b + m));
}

/** 16-bit mono WAV. */
export function wav(parts: Float32Array[], pause: number, rate = RATE): Blob {
    const gap = Math.round(pause * rate);
    const samples = parts.reduce((n, p) => n + p.length + gap, 0);
    const b = new DataView(new ArrayBuffer(44 + samples * 2));
    const s = (o: number, t: string): void => [...t].forEach((c, i) => b.setUint8(o + i, c.charCodeAt(0)));
    s(0, "RIFF");
    b.setUint32(4, 36 + samples * 2, true);
    s(8, "WAVEfmt ");
    b.setUint32(16, 16, true);
    b.setUint16(20, 1, true); // PCM
    b.setUint16(22, 1, true); // mono
    b.setUint32(24, rate, true);
    b.setUint32(28, rate * 2, true);
    b.setUint16(32, 2, true);
    b.setUint16(34, 16, true);
    s(36, "data");
    b.setUint32(40, samples * 2, true);
    let o = 44;
    for (const p of parts) {
        for (let i = 0; i < p.length; i++, o += 2) {
            const v = Math.max(-1, Math.min(1, p[i]));
            b.setInt16(o, v < 0 ? v * 0x8000 : v * 0x7fff, true);
        }
        o += gap * 2; // zeros: the pause after it
    }
    return new Blob([b.buffer], { type: "audio/wav" });
}

/**
 * The sentences' clips as one, each trimmed and followed by the pause. Null
 * where the browser can't decode them (no Web Audio): play them as they come.
 */
export async function stitch(clips: Blob[]): Promise<Blob | null> {
    if (typeof OfflineAudioContext !== "function") return null;
    try {
        const parts = (await Promise.all(clips.map(decode))).map((p) => trimSilence(p)).filter((p) => p.length);
        return parts.length ? wav(parts, SENTENCE_PAUSE_S) : null;
    } catch {
        return null;
    }
}
