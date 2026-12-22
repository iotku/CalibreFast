/**
 * Read aloud, a sentence that runs over the end of the page: the page it
 * starts on stays until the voice gets to about the first word of the next
 * one, and turns then. The readers (reader-tts.ts, reader-pdf-tts.ts) say
 * where the sentence leaves the page and how to turn; this watches the voice.
 */

export interface PageFollowDeps<C> {
    /** How much of the sentence has been spoken, 0 to 1. null: not reading, or nothing should move now. */
    progress(): number | null;
    /** How far into the sentence (0 to 1) the page on screen ends, or null when the rest of it is on screen. */
    cut(chunk: C): number | null | Promise<number | null>;
    /** On to the page with the next words. False: it didn't move. */
    turn(chunk: C): Promise<boolean>;
    /** How often the voice is looked at (ms). */
    every?: number;
}

export interface PageFollow<C> {
    /** This sentence is about to be read, its start on screen. */
    watch(chunk: C): void;
    /**
     * The page on screen changed by other means. byReader: the reader turned
     * it, so words already spoken by now don't turn it again.
     */
    moved(byReader: boolean): void;
    /** Resolves once a turn under way has landed. */
    settled(): Promise<void>;
    stop(): void;
}

export function setupPageFollow<C>(deps: PageFollowDeps<C>): PageFollow<C> {
    let chunk: C | null = null;
    /** undefined: to be worked out. */
    let cut: number | null | undefined;
    let byReader = false;
    let turning: Promise<void> | null = null;
    let timer: ReturnType<typeof setInterval> | undefined;
    let busy = false;
    /** Changes with every watch, move and stop: what was worked out before one doesn't hold after it. */
    let gen = 0;

    async function look(): Promise<void> {
        if (busy || chunk === null || cut === null) return;
        const said = deps.progress();
        if (said === null) return;
        busy = true;
        const now = gen;
        const c = chunk;
        try {
            if (cut === undefined) {
                const found = await deps.cut(c);
                if (now !== gen) return;
                cut = byReader && found !== null && said >= found ? null : found;
                byReader = false;
            }
            if (cut === null || said < cut) return;
            let landed!: () => void;
            turning = new Promise((resolve) => (landed = resolve));
            try {
                const ok = await deps.turn(c);
                // The sentence may run over the next page too.
                if (now === gen) cut = ok ? undefined : null;
            } finally {
                turning = null;
                landed();
            }
        } catch {
            if (now === gen) cut = null; // the page went away: the next sentence brings its own
        } finally {
            busy = false;
        }
    }

    function stop(): void {
        gen++;
        chunk = null;
        clearInterval(timer);
        timer = undefined;
    }

    return {
        watch(c) {
            gen++;
            chunk = c;
            cut = undefined;
            byReader = false;
            timer ??= setInterval(() => void look(), deps.every ?? 100);
        },
        moved(reader) {
            if (chunk === null || turning) return;
            gen++;
            cut = undefined;
            byReader = reader;
        },
        settled: () => turning ?? Promise.resolve(),
        stop,
    };
}

/**
 * The words of a range, each with how far into it the word starts (0 to 1,
 * by letters: what the voice's place is measured in too).
 */
export function wordsOf(range: Range): { range: Range; at: number }[] {
    const doc = range.startContainer.ownerDocument;
    if (!doc) return [];
    const root = range.commonAncestorContainer;
    const nodes: Text[] = [];
    if (root.nodeType === Node.TEXT_NODE) nodes.push(root as Text);
    else {
        const walker = doc.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        for (let n = walker.nextNode(); n; n = walker.nextNode()) if (range.intersectsNode(n)) nodes.push(n as Text);
    }
    const found: { range: Range; before: number }[] = [];
    let letters = 0;
    for (const node of nodes) {
        const from = node === range.startContainer ? range.startOffset : 0;
        const to = node === range.endContainer ? range.endOffset : node.data.length;
        // Text without spaces (Chinese, Japanese) goes a character at a time.
        for (const m of node.data.slice(from, to).matchAll(/[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}]|[^\s\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}]+/gu)) {
            const word = doc.createRange();
            word.setStart(node, from + m.index);
            word.setEnd(node, from + m.index + m[0].length);
            found.push({ range: word, before: letters });
            letters += m[0].length;
        }
    }
    return found.map((w) => ({ range: w.range, at: w.before / Math.max(1, letters) }));
}
