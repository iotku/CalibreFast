import { test, expect, type Browser, type BrowserContextOptions, type Page } from "@playwright/test";
import { layoutShift, openGrid, openPopup, watchLayoutShift } from "../tests/helpers";

const RUNS = Number(process.env.CF_BUDGET_RUNS ?? 5);

// The network's round trip and speed are added by Chrome, the CPU slowed
// down by it: a phone on mobile data, roughly.
const PROFILES = {
  desktop: { viewport: { width: 1280, height: 800 }, latency: 0, kbps: 0, cpu: 1 },
  "slow network": { viewport: { width: 1280, height: 800 }, latency: 400, kbps: 1600, cpu: 1 },
  phone: { viewport: { width: 390, height: 844 }, latency: 150, kbps: 9000, cpu: 4 },
} as const;
type Profile = keyof typeof PROFILES;

async function visitor(browser: Browser, name: Profile, options: BrowserContextOptions) {
  const p = PROFILES[name];
  const context = await browser.newContext({ ...options, viewport: p.viewport, hasTouch: name === "phone", serviceWorkers: "block" });
  const page = await context.newPage();
  page.setDefaultTimeout(15_000);
  const cdp = await context.newCDPSession(page);
  await cdp.send("Network.enable");
  if (p.latency) {
    const bytes = (p.kbps * 1000) / 8;
    await cdp.send("Network.emulateNetworkConditions", { offline: false, latency: p.latency, downloadThroughput: bytes, uploadThroughput: bytes / 2 });
  }
  if (p.cpu > 1) await cdp.send("Emulation.setCPUThrottlingRate", { rate: p.cpu });
  return { context, page, cdp };
}

/**
 * Milliseconds from the input event to the first frame drawn after `shown`
 * is true in the page (checked every frame).
 */
async function respond(page: Page, event: string, act: () => Promise<unknown>, shown: string): Promise<number> {
  await page.evaluate(
    ([event, shown]) => {
      const w = window as unknown as { __took?: Promise<number> };
      const test = new Function(`return (${shown})`) as () => boolean;
      if (test()) throw new Error(`already so: ${shown}`);
      w.__took = new Promise((done, fail) => {
        setTimeout(() => fail(new Error(`not within 15 s of ${event}: ${shown}`)), 15_000);
        addEventListener(
          event!,
          (e) => {
            const check = () => {
              if (!test()) return void requestAnimationFrame(check);
              requestAnimationFrame(() => done(performance.now() - e.timeStamp));
            };
            check();
          },
          { capture: true, once: true },
        );
      });
    },
    [event, shown],
  );
  await act();
  return page.evaluate(() => (window as unknown as { __took: Promise<number> }).__took);
}

const median = (v: number[]): number => [...v].sort((a, b) => a - b)[Math.floor(v.length / 2)]!;
const table = (head: string[], rows: string[][]): void =>
  console.log(["", head, head.map((_, i) => (i ? "---:" : "---")), ...rows].map((r) => (r === "" ? "" : `| ${(r as string[]).join(" | ")} |`)).join("\n"));

const POPUP = "#book-modal.open #modal-body";

for (const name of Object.keys(PROFILES) as Profile[]) {
  test(`actions, ${name}`, async ({ browser, contextOptions, storageState, baseURL }) => {
    const { context, page } = await visitor(browser, name, { ...contextOptions, storageState, baseURL });
    const took = new Map<string, number[]>();
    const measure = async (what: string, event: string, act: () => Promise<unknown>, shown: string) => {
      took.set(what, [...(took.get(what) ?? []), await respond(page, event, act, shown)]);
    };
    const press = (selector: string) => () => page.locator(selector).first().evaluate((e: HTMLElement) => e.scrollIntoView({ block: "nearest" })).then(() => page.locator(selector).first().click());

    for (let i = 0; i < RUNS; i++) {
      await openGrid(page);
      await page.waitForTimeout(500);
      // The pointer goes straight to a card it hasn't been near.
      await measure("Open a book's popup: something shows", "click", press(`.book[data-uuid] >> nth=${i} >> .book-link`), `!!document.querySelector("#book-modal.open")`);
      await expect(page.locator(`${POPUP} .book-user-controls`)).toBeVisible();
      await measure("Star a book", "click", press(`${POPUP} .btn-favorite`), `document.querySelector("${POPUP} .btn-favorite").classList.contains("is-favorite")`);
      await press(`${POPUP} .btn-favorite`)();
      await measure("Save a book", "click", press(`${POPUP} .btn-want`), `document.querySelector("${POPUP} select.book-status").value === "wanted"`);
      await press(`${POPUP} .btn-want`)();
      await measure("Change its status", "change", () => page.locator(`${POPUP} select.book-status`).selectOption("reading"), `document.querySelector("${POPUP} .btn-want").textContent.trim() === "Reading"`);
      await page.locator(`${POPUP} select.book-status`).selectOption("");
      await measure("Open the shelf picker", "click", press(`${POPUP} .book-shelves-edit`), `document.querySelector("${POPUP} .book-shelves-list").matches(":popover-open")`);
      await page.keyboard.press("Escape");
      await page.keyboard.press("Escape");
      await openGrid(page);
      await page.waitForTimeout(500);
      // (Phones have no page buttons: they scroll.)
      if (name !== "phone") await measure("Go to the next page", "click", press("#next-page"), `document.querySelector("#page-input").value === "2"`);
      await openGrid(page);
      await page.waitForTimeout(500);
      const open = await page.locator("#filter-rail-toggle").getAttribute("aria-expanded"); // open already on a wide screen
      await measure("Show or hide the filters", "click", press("#filter-rail-toggle"), `document.querySelector("#filter-rail-toggle").getAttribute("aria-expanded") !== "${open}"`);
    }
    await context.close();
    table([`Actions, ${name}`, "median", "slowest"], [...took].map(([what, v]) => [what, `${Math.round(median(v))} ms`, `${Math.round(Math.max(...v))} ms`]));
  });
}

test("pages", async ({ browser, contextOptions, storageState, baseURL }) => {
  const rows: string[][] = [];
  const first = await browser.newContext({ ...contextOptions, storageState, baseURL });
  const finder = await first.newPage();
  await openGrid(finder);
  const uuid = await openPopup(finder);
  await first.close();
  const pages: Record<string, string> = {
    Discover: "/",
    "All books": "/books",
    "A book's page": `/book/get/${uuid}`,
    Authors: "/authors",
    Shelves: "/shelves",
    Saved: "/me/saved",
  };
  for (const [title, url] of Object.entries(pages)) {
    for (const name of ["desktop", "phone"] as const) {
      // A new context: nothing cached.
      const { context, page, cdp } = await visitor(browser, name, { ...contextOptions, storageState, baseURL });
      const kinds = new Map<string, string>();
      const sum = { requests: 0, covers: 0, code: 0, data: 0, pictures: 0 };
      cdp.on("Network.responseReceived", (e) => kinds.set(e.requestId, e.type));
      cdp.on("Network.loadingFinished", (e) => {
        const kind = kinds.get(e.requestId);
        if (!kind) return;
        if (kind === "Image") {
          sum.covers++;
          sum.pictures += e.encodedDataLength;
          return;
        }
        sum.requests++;
        if (kind === "Script" || kind === "Stylesheet") sum.code += e.encodedDataLength;
        else sum.data += e.encodedDataLength;
      });
      await watchLayoutShift(page);
      await page.addInitScript(() => {
        const w = window as unknown as { __lcp: number };
        new PerformanceObserver((l) => (w.__lcp = l.getEntries().at(-1)!.startTime)).observe({ type: "largest-contentful-paint", buffered: true });
      });
      await page.goto(url, { waitUntil: "load" });
      await page.waitForTimeout(2500);
      const { fcp, lcp } = await page.evaluate(() => ({
        fcp: performance.getEntriesByName("first-contentful-paint")[0]?.startTime ?? 0,
        lcp: (window as unknown as { __lcp?: number }).__lcp ?? 0,
      }));
      const shift = await layoutShift(page);
      const kb = (n: number) => `${Math.round(n / 1024)} KB`;
      rows.push([`${title}, ${name}`, String(sum.requests), kb(sum.code), kb(sum.data), `${sum.covers}, ${kb(sum.pictures)}`, `${Math.round(fcp)} ms`, `${Math.round(lcp)} ms`, shift.value.toFixed(3)]);
      if (shift.value > 0.01) console.log(title, name, shift.sources.join("; "));
      await context.close();
    }
  }
  table(["First visit", "requests", "scripts and styles", "pages and data", "pictures", "first paint", "largest paint", "layout shift"], rows);
});
