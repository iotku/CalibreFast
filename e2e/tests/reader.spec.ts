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

test("each blank page of a spread says so, in the middle of that page", async ({ page }, info) => {
  await page.setViewportSize({ width: 1400, height: 800 });
  await openEpub(page, await makeEpub([["", ""], ["", "Right"], ["Left"], ["Left", "Right"]]));
  await expect.poll(() => blankNotes(page)).toEqual(["25% next", "75% next"]);
  await page.screenshot({ path: info.outputPath("both-blank.png") });

  // Next page turns the whole screen: not offered on the left with the right still to read.
  await page.locator(".r-blank-btn", { hasText: "Next page" }).first().click();
  await expect.poll(() => blankNotes(page)).toEqual(["25%"]);
  await page.locator("#next-btn").click();
  await expect.poll(() => blankNotes(page)).toEqual(["75% next"]);
  await page.locator("#next-btn").click();
  await expect.poll(() => blankNotes(page)).toEqual([]);
});

test("a blank page on its own says so in the middle of the screen", async ({ page }) => {
  await page.setViewportSize({ width: 600, height: 800 });
  await openEpub(page, await makeEpub([["", "Text"]]));
  await expect.poll(() => blankNotes(page)).toEqual(["50% next"]);
  await page.locator(".r-blank:not([hidden]) .r-blank-btn").first().click();
  await expect.poll(() => blankNotes(page)).toEqual([]);
});

test("in a right-to-left book the right page of a spread comes first", async ({ page }) => {
  await page.setViewportSize({ width: 1400, height: 800 });
  await openEpub(page, await makeEpub([["", "Second"], ["First"]], "rtl"));
  await expect.poll(() => blankNotes(page)).toEqual(["75%"]);
  await page.locator("#next-btn").click();
  await expect.poll(() => blankNotes(page)).toEqual(["25% next"]);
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
