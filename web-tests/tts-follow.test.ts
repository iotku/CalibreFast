import { describe, expect, test } from "bun:test";
import { setupPageFollow } from "../web/tts-follow.ts";

const wait = (ms: number): Promise<void> => new Promise((r) => setTimeout(r, ms));

/** A sentence over pages that end at these places in it, and a voice the test moves. */
function sentence(ends: number[]) {
    const s = {
        said: 0 as number | null,
        page: 0,
        turns: 0,
        lands: async (): Promise<boolean> => true,
    };
    const follow = setupPageFollow<string>({
        every: 1,
        progress: () => s.said,
        cut: () => ends[s.page] ?? null,
        turn: async () => {
            s.turns++;
            const ok = await s.lands();
            if (ok) s.page++;
            return ok;
        },
    });
    return { s, follow };
}

describe("setupPageFollow", () => {
    test("turns when the voice gets to the end of each page, not before", async () => {
        const { s, follow } = sentence([0.4, 0.8]);
        follow.watch("a");
        s.said = 0.39;
        await wait(15);
        expect(s.page).toBe(0);
        s.said = 0.4;
        await wait(15);
        expect(s.page).toBe(1);
        s.said = 0.9;
        await wait(15);
        expect(s.page).toBe(2);
        s.said = 1;
        await wait(15);
        expect(s.turns).toBe(2);
        follow.stop();
    });

    test("doesn't move while paused, or after stop", async () => {
        const { s, follow } = sentence([0.4]);
        follow.watch("a");
        s.said = null;
        await wait(15);
        expect(s.turns).toBe(0);
        follow.stop();
        s.said = 1;
        await wait(15);
        expect(s.turns).toBe(0);
    });

    test("a reader who turns back past words already spoken isn't turned on again", async () => {
        const { s, follow } = sentence([0.4]);
        follow.watch("a");
        s.said = 0.5;
        await wait(15);
        expect(s.page).toBe(1);
        s.page = 0;
        follow.moved(true);
        await wait(15);
        expect(s.turns).toBe(1);
        // Laid out again, though: the page goes to the voice.
        follow.moved(false);
        await wait(15);
        expect(s.turns).toBe(2);
        follow.stop();
    });

    test("settled() waits for a turn under way, and one that fails isn't tried again", async () => {
        const { s, follow } = sentence([0.4]);
        let land!: (ok: boolean) => void;
        s.lands = () => new Promise((r) => (land = r));
        follow.watch("a");
        s.said = 0.5;
        await wait(15);
        let settled = false;
        void follow.settled().then(() => (settled = true));
        await wait(5);
        expect(settled).toBe(false);
        land(false);
        await wait(15);
        expect(settled).toBe(true);
        expect(s.turns).toBe(1);
        follow.stop();
    });
});
