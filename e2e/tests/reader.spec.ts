import { createRequire } from "node:module";
import { test, expect, type Page } from "@playwright/test";
import { EPUB_TITLE, uuidOf } from "./helpers";

// The reader's own copy: no package of its own for the tests.
const JSZip = createRequire(import.meta.url)("../../static/vendor/jszip@3.10.2/dist/jszip.min.js");

test("the EPUB reader opens a book and turns a page", async ({ page }) => {
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.goto(`/read?uuid=${encodeURIComponent(uuid)}&preview=1`);
  // epub.js draws the first chapter (here the cover page) in its iframe.
  await expect(page.frameLocator("iframe").first().locator("body > *").first()).toBeAttached({ timeout: 15_000 });
  const label = page.locator("#progress-label");
  await expect(label).not.toHaveText("—");
  const before = await label.innerText();
  const scrubBefore = await page.locator("#scrubber").inputValue();

  await page.locator("#next-btn").click();
  await expect
    .poll(async () => `${await label.innerText()}|${await page.locator("#scrubber").inputValue()}`)
    .not.toBe(`${before}|${scrubBefore}`);
});

/** An EPUB with one chapter per entry, each entry the text of the chapter's pages ("" is a blank page). */
async function makeEpub(chapters: string[][], direction = "ltr"): Promise<Buffer> {
  const zip = new JSZip();
  zip.file("mimetype", "application/epub+zip");
  zip.file(
    "META-INF/container.xml",
    `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="b.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
  );
  const items = chapters.map((_, i) => `<item id="c${i}" href="c${i}.xhtml" media-type="application/xhtml+xml"/>`).join("");
  const refs = chapters.map((_, i) => `<itemref idref="c${i}"/>`).join("");
  zip.file(
    "b.opf",
    `<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="i"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="i">x</dc:identifier><dc:title>Blanks</dc:title><dc:language>en</dc:language></metadata><manifest><item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>${items}</manifest><spine page-progression-direction="${direction}">${refs}</spine></package>`,
  );
  const page = (body: string): string =>
    `<?xml version="1.0"?><html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>x</title></head><body dir="${direction}">${body}</body></html>`;
  zip.file("nav.xhtml", page(`<nav epub:type="toc"><ol><li><a href="c0.xhtml">One</a></li></ol></nav>`));
  chapters.forEach((texts, i) =>
    zip.file(`c${i}.xhtml`, page(texts.map((t, n) => `<p${n ? ' style="break-before: column"' : ""}>${t || "&#160;"}</p>`).join(""))),
  );
  return zip.generateAsync({ type: "nodebuffer" });
}

/** Each blank-page note shown: where its middle is across the reader's box, and whether it offers Next page. */
const blankNotes = (page: Page): Promise<string[]> =>
  page.evaluate(() => {
    const box = document.getElementById("reader-container")!.getBoundingClientRect();
    return [...document.querySelectorAll<HTMLElement>(".r-blank:not([hidden])")].map((n) => {
      const r = n.getBoundingClientRect();
      const middle = Math.round(((r.left + r.width / 2 - box.left) / box.width) * 100);
      return `${middle}%${n.querySelector<HTMLElement>(".r-blank-btn")!.hidden ? "" : " next"}`;
    });
  });

/** Opens the reader on a made-up EPUB, served in place of a real book's file. */
async function openEpub(page: Page, epub: Buffer): Promise<void> {
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.route("**/download/*/epub", (r) => r.fulfill({ body: epub, contentType: "application/epub+zip" }));
  await page.goto(`/read?uuid=${encodeURIComponent(uuid)}&preview=1`);
}

/** The text on each page of the screen, left to right ("" where there's none). */
const pagesShown = (page: Page): Promise<string[]> =>
  page.evaluate(() => {
    const box = document.getElementById("reader-container")!.getBoundingClientRect();
    const spread = box.width > 800;
    const out = spread ? ["", ""] : [""];
    for (const f of document.querySelectorAll<HTMLIFrameElement>("#reader-container iframe")) {
      const at = f.getBoundingClientRect();
      if (!at.width) continue;
      for (const p of f.contentDocument!.querySelectorAll("p")) {
        const r = p.getBoundingClientRect();
        const x = at.left + r.left + r.width / 2 - box.left;
        if (x > 0 && x < box.width) out[spread && x > box.width / 2 ? 1 : 0] += p.textContent!.trim();
      }
    }
    return out;
  });
const WIDE = { width: 1400, height: 800 };
const NARROW = { width: 600, height: 800 };
const next = (page: Page) => page.locator("#next-btn").click();
const prev = (page: Page) => page.locator("#prev-btn").click();

test("a chapter starts on the page after the one before, forwards and back", async ({ page }, info) => {
  await page.setViewportSize(WIDE);
  await openEpub(page, await makeEpub([["A1", "A2", "A3"], ["B1", "B2"], ["C1"], ["D1", "D2", "D3"]]));
  const screens = [["A1", "A2"], ["A3", "B1"], ["B2", "C1"], ["D1", "D2"], ["D3", ""]];
  for (const [i, s] of screens.entries()) {
    if (i) await next(page);
    await expect.poll(() => pagesShown(page)).toEqual(s);
    if (i === 1) await page.screenshot({ path: info.outputPath("run-on.png") });
    // The page after the end of the book is meant to be empty.
    expect(await blankNotes(page)).toEqual([]);
  }
  await next(page); // nowhere to go
  await page.waitForTimeout(300);
  expect(await pagesShown(page)).toEqual(["D3", ""]);
  for (const s of [...screens].reverse().slice(1)) {
    await prev(page);
    await expect.poll(() => pagesShown(page)).toEqual(s);
  }
});

test("every page comes up once, turning fast", async ({ page }) => {
  await page.setViewportSize({ width: 1403, height: 800 }); // pages of half a px
  await openEpub(page, await makeEpub([["A1"], ["B1", "B2"], ["C1", "C2", "C3"], ["D1", "D2"], ["E1"], ["F1"]]));
  await expect.poll(() => pagesShown(page)).toEqual(["A1", "B1"]);
  for (let i = 0; i < 4; i++) await next(page);
  await expect.poll(() => pagesShown(page)).toEqual(["E1", "F1"]);
});

test("sections with nothing in them are passed over", async ({ page }) => {
  await openEpub(page, await makeEpub([[""], ["", ""], ["A1"], [""], ["B1", "B2"], [""]]));
  for (const [size, screens] of [
    [NARROW, [["A1"], ["B1"], ["B2"]]],
    [WIDE, [["A1", "B1"], ["B2", ""]]],
  ] as const) {
    await page.setViewportSize(size);
    await page.reload();
    for (const [i, s] of screens.entries()) {
      if (i) await next(page);
      await expect.poll(() => pagesShown(page)).toEqual(s);
      expect(await blankNotes(page)).toEqual([]);
    }
    for (const s of [...screens].reverse().slice(1)) {
      await prev(page);
      await expect.poll(() => pagesShown(page)).toEqual(s);
    }
    await prev(page); // only blank sections before it: stays
    await page.waitForTimeout(500);
    await expect.poll(() => pagesShown(page)).toEqual(screens[0]);
  }
});

test("a blank screen inside a chapter is turned past, a blank page of a spread says so", async ({ page }) => {
  await page.setViewportSize(NARROW);
  const epub = await makeEpub([["A1", "", "A3"]]);
  await openEpub(page, epub);
  await expect.poll(() => pagesShown(page)).toEqual(["A1"]);
  await next(page);
  await expect.poll(() => pagesShown(page)).toEqual(["A3"]);
  await prev(page);
  await expect.poll(() => pagesShown(page)).toEqual(["A1"]);
  await page.setViewportSize(WIDE);
  await expect.poll(() => blankNotes(page)).toEqual(["75% next"]);
});

test("a right-to-left book runs on from right to left", async ({ page }) => {
  await page.setViewportSize(WIDE);
  await openEpub(page, await makeEpub([["A1"], ["B1", "B2"], ["C1"]], "rtl"));
  const screens = [["B1", "A1"], ["C1", "B2"]];
  await expect.poll(() => pagesShown(page)).toEqual(screens[0]);
  await next(page);
  await expect.poll(() => pagesShown(page)).toEqual(screens[1]);
  await prev(page);
  await expect.poll(() => pagesShown(page)).toEqual(screens[0]);
});

test("the contents open a chapter on the left page, and a new window size keeps the place", async ({ page }) => {
  await page.setViewportSize(WIDE);
  await openEpub(page, await makeEpub([["A1"], ["B1", "B2"], ["C1", "C2"]]));
  await expect.poll(() => pagesShown(page)).toEqual(["A1", "B1"]);
  await next(page);
  await expect.poll(() => pagesShown(page)).toEqual(["B2", "C1"]);
  // The one contents entry is chapter A.
  await page.evaluate(() => document.querySelector<HTMLAnchorElement>("#toc-list a")!.click());
  await expect.poll(() => pagesShown(page)).toEqual(["A1", "B1"]);
  await next(page);
  await expect.poll(() => pagesShown(page)).toEqual(["B2", "C1"]);
  await page.waitForTimeout(300); // the turn is noted a frame or two later
  await page.setViewportSize({ width: 1500, height: 800 });
  await page.waitForTimeout(600);
  await expect.poll(async () => (await pagesShown(page)).join()).toContain("B2");
});

/** Presses a text size button n times, waiting out the relayout after each. */
async function resizeText(page: Page, button: "Larger text" | "Smaller text", n: number): Promise<void> {
  for (let i = 0; i < n; i++) {
    await page.locator(`button[aria-label="${button}"]`).evaluate((b: HTMLElement) => b.click());
    await page.waitForTimeout(400); // the relayout waits 150 ms for more presses
  }
}

/** Whether the first element matching selector in the chapter starts on the screen. */
const onScreen = (page: Page, selector: string): Promise<boolean> =>
  page.evaluate((selector) => {
    const box = document.getElementById("reader-container")!.getBoundingClientRect();
    const frame = document.querySelector<HTMLIFrameElement>(".epub-container iframe");
    const at = frame?.getBoundingClientRect();
    const r = frame?.contentDocument?.querySelector(selector)?.getClientRects()[0];
    if (!at || !r) return false;
    const [x, y] = [at.left + r.left + r.width / 2, at.top + r.top];
    return x > box.left && x < box.right && y >= box.top - 1 && y < box.bottom;
  }, selector);

const LONG = `<b>Start</b> ${"lorem ipsum dolor sit amet ".repeat(1500)}`;

for (const direction of ["ltr", "rtl"]) {
  test(`a chapter's first screen stays put as the text size changes (${direction})`, async ({ page }) => {
    await page.setViewportSize({ width: 1400, height: 800 });
    await openEpub(page, await makeEpub([[LONG]], direction));
    await expect.poll(() => onScreen(page, "b")).toBe(true);
    // Smaller text from the second screen leads back to the first ...
    await page.locator("#next-btn").click();
    await expect.poll(() => onScreen(page, "b")).toBe(false);
    await resizeText(page, "Smaller text", 4);
    expect(await onScreen(page, "b")).toBe(true);
    // ... which then stays, rather than going on to the word that led there.
    await resizeText(page, "Larger text", 6);
    expect(await onScreen(page, "b")).toBe(true);
  });
}

test("a picture that starts the screen stays on it as the text grows", async ({ page }) => {
  await page.setViewportSize({ width: 600, height: 800 });
  const picture = `<svg xmlns="http://www.w3.org/2000/svg" style="display:block;width:200px;height:84vh"><rect width="200" height="900"/></svg>`;
  await openEpub(page, await makeEpub([["Before", `${picture}${LONG}`]]));
  await expect.poll(() => onScreen(page, "p")).toBe(true);
  await page.locator("#next-btn").click();
  await expect.poll(() => onScreen(page, "svg")).toBe(true);
  await resizeText(page, "Larger text", 10);
  expect(await onScreen(page, "b")).toBe(false); // the text after it went to the next screen
  expect(await onScreen(page, "svg")).toBe(true);
});

test("the scrolling layout stays at the top of a chapter as the text size changes", async ({ page }) => {
  await openEpub(page, await makeEpub([[LONG]]));
  await expect.poll(() => onScreen(page, "b")).toBe(true);
  await page.locator('[data-setting="flow"][data-value="scrolled"]').evaluate((b: HTMLElement) => b.click());
  await page.waitForTimeout(400);
  const scroller = page.locator(".epub-container");
  await scroller.evaluate((s) => (s.scrollTop = 0));
  await resizeText(page, "Larger text", 3);
  expect(await scroller.evaluate((s) => s.scrollTop)).toBe(0);
});

test("justified text is hyphenated unless that's turned off; headings and code never are", async ({ page }, info) => {
  await page.setViewportSize({ width: 420, height: 800 });
  const words = "Extraordinarily complicated international communications notwithstanding, understanding characteristically requires considerable concentration. ".repeat(4);
  await openEpub(
    page,
    await makeEpub([[`Start</p><h2>Incomprehensibilities internationalization</h2><p id="t" style="text-align: justify">${words}<code>internationalization</code>`]]),
  );
  const text = page.frameLocator("iframe").first().locator("#t");
  await expect(text).toBeVisible({ timeout: 15_000 });

  /** How many words are split across two lines. */
  const split = (): Promise<number> =>
    text.evaluate((p) => {
      const node = p.firstChild as Text;
      return [...node.data.matchAll(/\S+/g)].filter((m) => {
        const r = p.ownerDocument.createRange();
        r.setStart(node, m.index);
        r.setEnd(node, m.index + m[0].length);
        return new Set([...r.getClientRects()].map((b) => Math.round(b.top))).size > 1;
      }).length;
    });
  const hyphens = (selector: string): Promise<string> =>
    page.frameLocator("iframe").first().locator(selector).evaluate((e) => getComputedStyle(e).hyphens);

  await expect.poll(split).toBeGreaterThan(0);
  expect(await hyphens("h2")).toBe("manual");
  expect(await hyphens("#t code")).toBe("manual");
  await page.screenshot({ path: info.outputPath("hyphenated.png") });

  await page.evaluate(() => localStorage.setItem("cf-reader-settings", JSON.stringify({ hyphens: false })));
  await page.reload();
  await expect(text).toBeVisible({ timeout: 15_000 });
  await expect.poll(split).toBe(0);
  await page.screenshot({ path: info.outputPath("not-hyphenated.png") });
});

test("two pages show only when each is wide enough for the text size", async ({ page }, info) => {
  const words = "The quick brown fox jumps over the lazy dog while everybody considers something else. ".repeat(60);
  const epub = await makeEpub([[`<span id="t">${words}</span>`, "Last"]]);
  const text = page.frameLocator("iframe").first().locator("#t");
  /** Pages on screen, and how wide the text on each is. */
  const pages = async (): Promise<{ count: number; width: number; centered: boolean }> => {
    const box = (await page.locator("#reader-container").boundingBox())!;
    const width = await text.evaluate((e) => e.parentElement!.getClientRects()[0]?.width ?? 0);
    const view = page.viewportSize()!.width;
    return { count: Math.floor(box.width / width), width, centered: Math.abs(box.x + box.width / 2 - view / 2) < 1 };
  };
  const at = async (width: number): Promise<{ count: number; width: number; centered: boolean }> => {
    await page.setViewportSize({ width, height: 800 });
    await page.waitForTimeout(600); // the relayout waits for the window to settle
    return pages();
  };

  await page.setViewportSize({ width: 1024, height: 800 });
  await openEpub(page, epub);
  await expect(text).toBeVisible({ timeout: 15_000 });
  await page.screenshot({ path: info.outputPath("one-page-1024.png") });
  for (const width of [390, 768, 930, 1024, 1200, 1280, 1920]) {
    const p = await at(width);
    expect(p, `at ${width}`).toMatchObject({ count: width < 1228 ? 1 : 2, centered: true });
    if (width >= 768) expect(p.width, `at ${width}`).toBeGreaterThanOrEqual(449);
    if (width < 1228) expect(p.width, `at ${width}`).toBeLessThanOrEqual(645);
  }

  // Larger text needs wider pages: back to one, and to two again.
  expect((await at(1280)).count).toBe(2);
  await page.locator("#next-btn").click();
  const place = page.locator("#progress-label");
  await page.locator("#settings-btn").click();
  await page.locator(".r-big-a").click();
  await page.locator(".r-big-a").click();
  await expect.poll(async () => (await pages()).count).toBe(1);
  await expect(place).not.toHaveText(/^p\. 1 /);
  await page.locator(".r-small-a").click();
  await page.locator(".r-small-a").click();
  await expect.poll(async () => (await pages()).count).toBe(2);
  await expect(place).not.toHaveText(/^p\. 1 /);

  // Scrolling has no pages: the text takes the window, and paged text is capped again after it.
  await page.setViewportSize({ width: 1024, height: 800 });
  await page.locator('[data-setting="flow"][data-value="scrolled"]').click();
  await expect.poll(async () => (await page.locator("#reader-container").boundingBox())!.width).toBeGreaterThan(850);
  await page.locator('[data-setting="flow"][data-value="paginated"]').click();
  await expect.poll(async () => Math.round((await pages()).width)).toBeLessThanOrEqual(645);
  expect((await pages()).count).toBe(1);
});

test("a swipe brings in the next chapter beside this one", async ({ browser }) => {
  const context = await browser.newContext({ ...test.info().project.use, hasTouch: true, viewport: NARROW, deviceScaleFactor: 2.25 });
  const page = await context.newPage();
  await openEpub(page, await makeEpub([["A1"], [""], ["B1", "B2"]]));
  await expect.poll(() => pagesShown(page)).toEqual(["A1"]);
  await expect(page.locator("iframe")).toHaveCount(3); // laid out ahead
  const cdp = await context.newCDPSession(page);
  const touch = (type: string, x?: number) =>
    cdp.send("Input.dispatchTouchEvent", { type: type as "touchStart", touchPoints: x === undefined ? [] : [{ x, y: 400 }] });
  const swipe = async (from: number, to: number, midway?: () => Promise<void>) => {
    await touch("touchStart", from);
    for (let i = 1; i <= 10; i++) await touch("touchMove", from + ((to - from) * i) / 10);
    await midway?.();
    await touch("touchEnd");
  };
  await swipe(550, 150, async () => {
    // Both chapters are on screen while the finger is down.
    expect(await page.locator(".epub-view:visible").evaluateAll((vs) => vs.map((v) => v.getBoundingClientRect().left < innerWidth * 0.6))).toEqual([true, true]);
  });
  await expect.poll(() => pagesShown(page)).toEqual(["B1"]);
  await page.waitForTimeout(500);
  await swipe(550, 150);
  await expect.poll(() => pagesShown(page)).toEqual(["B2"]);
  await page.waitForTimeout(500);
  await swipe(550, 150); // the end: slides back
  await page.waitForTimeout(800);
  expect(await pagesShown(page)).toEqual(["B2"]);
  await swipe(150, 550);
  await expect.poll(() => pagesShown(page)).toEqual(["B1"]);
  await page.waitForTimeout(500);
  await swipe(150, 550);
  await expect.poll(() => pagesShown(page)).toEqual(["A1"]);
  await context.close();
});

async function heldSpeech(page: Page): Promise<void> {
  await page.addInitScript(() => {
    // A voice that "speaks" each sentence for as long as the test says.
    const said: string[] = [];
    const w = window as unknown as { said: string[]; finish: () => void; sayTo: (part: number) => void };
    w.said = said;
    const voice = { name: "Test", lang: "en-US", voiceURI: "test", localService: true, default: true };
    let now: SpeechSynthesisUtterance | null = null;
    w.finish = () => {
      const u = now;
      now = null;
      u?.onend?.(new Event("end") as SpeechSynthesisEvent);
    };
    // The voice is this far into the sentence (0 to 1).
    w.sayTo = (part) => now?.onboundary?.({ name: "word", charIndex: Math.floor(now.text.length * part) } as SpeechSynthesisEvent);
    const synth = Object.assign(new EventTarget(), {
      paused: false, pending: false, speaking: false,
      getVoices: () => [voice], pause() {}, resume() {}, cancel() { now = null; },
      speak(u: SpeechSynthesisUtterance) {
        now = u;
        said.push(u.text);
        setTimeout(() => u.onstart?.(new Event("start") as SpeechSynthesisEvent));
      },
    });
    Object.defineProperty(window, "speechSynthesis", { value: synth });
    Object.defineProperty(window, "SpeechSynthesisUtterance", { value: class extends EventTarget { constructor(public text: string) { super(); } } });
  });
}

test("read aloud goes on to the chapter beside this one without turning the page", async ({ page }) => {
  await heldSpeech(page);
  await page.setViewportSize(WIDE);
  await openEpub(page, await makeEpub([["Alpha one."], ["Bravo one.", "Bravo two."], ["Charlie one."]]));
  await expect.poll(() => pagesShown(page)).toEqual(["Alpha one.", "Bravo one."]);
  await page.waitForTimeout(1000); // the opening relayout: the page follows the voice again after it
  await page.evaluate(() => document.getElementById("tts-btn")!.click());
  const said = () => page.evaluate(() => (window as unknown as { said: string[] }).said);
  const finish = () => page.evaluate(() => (window as unknown as { finish: () => void }).finish());
  await expect.poll(said).toEqual(["Alpha one."]);
  await finish();
  await expect.poll(said).toEqual(["Alpha one.", "Bravo one."]);
  expect(await pagesShown(page)).toEqual(["Alpha one.", "Bravo one."]);
  await finish();
  await expect.poll(said).toEqual(["Alpha one.", "Bravo one.", "Bravo two."]);
  await expect.poll(() => pagesShown(page)).toEqual(["Bravo two.", "Charlie one."]);
  await finish();
  await expect.poll(said).toEqual(["Alpha one.", "Bravo one.", "Bravo two.", "Charlie one."]);
  expect(await pagesShown(page)).toEqual(["Bravo two.", "Charlie one."]);
});

test("a sentence that runs over the page is shown from its start, and the page turns with the voice", async ({ page }) => {
  await heldSpeech(page);
  await page.setViewportSize({ width: 600, height: 800 });
  // One long sentence after another, so that some run over a page's end.
  const long = (n: number) => `S${n} ${Array.from({ length: 24 }, (_, i) => `word${n}x${i}`).join(" ")}.`;
  await openEpub(page, await makeEpub([[Array.from({ length: 40 }, (_, i) => long(i)).join(" ")]]));
  await page.waitForTimeout(1000); // the opening relayout
  await page.evaluate(() => document.getElementById("tts-btn")!.click());
  const said = () => page.evaluate(() => (window as unknown as { said: string[] }).said);
  const finish = () => page.evaluate(() => (window as unknown as { finish: () => void }).finish());
  const sayTo = (part: number) => page.evaluate((p) => (window as unknown as { sayTo: (n: number) => void }).sayTo(p), part);
  /** Which words of a sentence are on the page: the first and last, and how many. */
  const seen = (n: number) =>
    page.evaluate((n) => {
      const box = document.getElementById("reader-container")!.getBoundingClientRect();
      const on: number[] = [];
      for (const f of document.querySelectorAll<HTMLIFrameElement>("#reader-container iframe")) {
        const doc = f.contentDocument!;
        const left = f.getBoundingClientRect().left;
        const walk = doc.createTreeWalker(doc.body, NodeFilter.SHOW_TEXT);
        for (let t = walk.nextNode() as Text | null; t; t = walk.nextNode() as Text | null)
          for (const m of t.data.matchAll(new RegExp(`word${n}x(\\d+)`, "g"))) {
            const r = doc.createRange();
            r.setStart(t, m.index);
            r.setEnd(t, m.index + m[0].length);
            const b = r.getClientRects()[0]!;
            const x = left + b.left + b.width / 2;
            if (x > box.left && x < box.right) on.push(Number(m[1]));
          }
      }
      return { first: on[0] ?? -1, last: on.at(-1) ?? -1 };
    }, n);

  let across = 0;
  for (let n = 0; n < 40 && across < 2; n++) {
    await expect.poll(async () => (await said()).length).toBe(n + 1);
    const at = await seen(n);
    expect(at.first).toBe(0); // from its start
    if (at.last < 23) {
      across++;
      await sayTo(Math.max(0, (at.last - 3) / 24));
      await page.waitForTimeout(400);
      expect(await seen(n)).toEqual(at); // not yet
      await sayTo(Math.min(1, (at.last + 3) / 24));
      await expect.poll(async () => (await seen(n)).last).toBe(23);
      expect((await seen(n)).first).toBe(at.last + 1); // one page, no more
      if (across === 1) {
        // Previous, then next: back to where each starts.
        await page.locator("#tts-back").evaluate((b: HTMLElement) => b.click());
        await expect.poll(async () => (await seen(n - 1)).first).toBe(0);
        await page.locator("#tts-forward").evaluate((b: HTMLElement) => b.click());
        await expect.poll(async () => (await seen(n)).first).toBe(0);
        await page.evaluate((k) => (window as unknown as { said: string[] }).said.splice(k), n + 1);
      }
    }
    await finish();
  }
  expect(across).toBe(2);
});
