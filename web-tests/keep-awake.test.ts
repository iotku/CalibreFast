import { afterEach, beforeEach, expect, setSystemTime, test } from "bun:test";

const g = globalThis as Record<string, unknown>;
const orig = { document: g.document, navigator: g.navigator, localStorage: g.localStorage };

class FakeLock {
    released = false;
    private fns: (() => void)[] = [];
    addEventListener(_t: string, fn: () => void): void {
        this.fns.push(fn);
    }
    async release(): Promise<void> {
        this.released = true;
        for (const fn of this.fns) fn();
    }
}

let locks: FakeLock[] = [];
let refuse = false;
let doc: { visibilityState: string; fire(type: string): void };
const held = (): number => locks.filter((l) => !l.released).length;
const settle = (): Promise<void> => new Promise((r) => setTimeout(r, 5));

let visit = 0;
let last: typeof import("../web/keep-awake.ts") | undefined;
/** Every visit starts long after the ones before, whose modules still listen to the settings, went idle. */
let clock = Date.now();
async function open(): Promise<typeof import("../web/keep-awake.ts")> {
    const mod = (await import(`../web/keep-awake.ts?visit=${++visit}`)) as typeof import("../web/keep-awake.ts");
    last = mod;
    setSystemTime((clock += 4 * mod.IDLE_MS));
    mod.setupKeepAwake();
    await settle();
    return mod;
}
/** As a browser does: a hidden page's lock is let go. */
async function show(visible: boolean): Promise<void> {
    doc.visibilityState = visible ? "visible" : "hidden";
    if (!visible) for (const l of locks) if (!l.released) await l.release();
    doc.fire("visibilitychange");
    await settle();
}

beforeEach(() => {
    locks = [];
    refuse = false;
    const fns = new Map<string, (() => void)[]>();
    doc = {
        visibilityState: "visible",
        fire: (t) => fns.get(t)?.forEach((fn) => fn()),
        addEventListener: (t: string, fn: () => void) => fns.set(t, [...(fns.get(t) ?? []), fn]),
    } as typeof doc;
    g.document = doc;
    g.localStorage = { getItem: () => null, setItem() {} };
    g.navigator = {
        wakeLock: {
            async request() {
                await Promise.resolve();
                if (refuse) throw new Error("NotAllowedError");
                const l = new FakeLock();
                locks.push(l);
                return l;
            },
        },
    };
});
afterEach(async () => {
    last?.readingAloud(false);
    await settle();
    setSystemTime();
    Object.assign(g, orig);
});

test("reading aloud takes the lock again after the app was in the background", async () => {
    const m = await open();
    m.readingAloud(true);
    await show(false);
    expect(held()).toBe(0);
    await show(true);
    expect(held()).toBe(1);
});

test("stopping and starting again at once leaves the screen kept on", async () => {
    const m = await open();
    setSystemTime(Date.now() + m.IDLE_MS + 1000);
    m.readingAloud(true);
    m.readingAloud(false);
    m.readingAloud(true);
    await settle();
    expect(held()).toBe(1);
    m.readingAloud(false);
    await settle();
    expect(held()).toBe(0);
});

test("refused or taken back: the next sentence asks again", async () => {
    refuse = true;
    const m = await open();
    m.readingAloud(true);
    await settle();
    expect(held()).toBe(0);
    refuse = false;
    m.readingAloud(true);
    await settle();
    expect(held()).toBe(1);
    await locks.at(-1)!.release();
    m.readingAloud(true);
    await settle();
    expect(held()).toBe(1);
});

test("the voice turning pages doesn't count as someone there", async () => {
    const m = await open();
    m.readingAloud(true);
    setSystemTime(Date.now() + m.IDLE_MS + 1000);
    m.pageTurned();
    await settle();
    expect(held()).toBe(1);
    m.readingAloud(false);
    await settle();
    expect(held()).toBe(0);
    m.pageTurned(); // by hand
    await settle();
    expect(held()).toBe(1);
});

test("the setting turns it off, reading aloud too", async () => {
    const m = await open();
    const { setSettings } = await import("../web/reader-settings.ts");
    m.readingAloud(true);
    await settle();
    setSettings({ keepAwake: false });
    await settle();
    expect(held()).toBe(0);
    setSettings({ keepAwake: true });
    await settle();
    expect(held()).toBe(1);
});
