/**
 * The place read aloud to while the page doesn't follow (the screen locked,
 * the app in the background): the reader saves its position when the page
 * moves, and with the page hidden it doesn't, so it's saved from here.
 *
 * A phone may drop the page meanwhile, most often once reading stops (an
 * alarm or a call takes the audio, and a page in the background that plays
 * nothing may be discarded), and open it again from its history entry. So
 * each sentence goes in the history entry at once (that's where a reload
 * goes back to) and into the saved position every so often, and at once when
 * reading stops or the page is left: never back to where reading began.
 */

export interface ReadAloudPlace<P> {
    /** A sentence at p is being read, off screen. */
    heard(p: P): void;
    /** Saves the last place heard now, if it isn't yet (reading stopped, the page is left). */
    flush(): void;
}

/** remember: into the history entry (cheap, every sentence). save: the saved position (at most every `every` ms). */
export function readAloudPlace<P>(remember: (p: P) => void, save: (p: P) => void, every = 15_000): ReadAloudPlace<P> {
    let unsaved: { p: P } | null = null;
    let savedAt = 0;
    const flush = (): void => {
        if (!unsaved) return;
        const { p } = unsaved;
        unsaved = null;
        savedAt = Date.now();
        save(p);
    };
    addEventListener("pagehide", flush);
    // A page in the background may be frozen, and then dropped without a pagehide.
    document.addEventListener("freeze", flush);
    return {
        heard(p) {
            remember(p);
            unsaved = { p };
            if (Date.now() - savedAt >= every) flush();
        },
        flush,
    };
}
