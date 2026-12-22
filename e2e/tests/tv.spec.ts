// TV mode (web/tv.ts) by remote: only arrows, Enter (Select) and Escape
// (Back), at the size a 1080p Fire TV gives a page.
import { test, expect, type Page } from "@playwright/test";
import { EPUB_TITLE, uuidOf } from "./helpers";

test.use({ viewport: { width: 960, height: 540 }, deviceScaleFactor: 2 });

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("cf-tv", "1"));
});

/** The focused control: its card's book, or its name. */
const at = (page: Page): Promise<string> =>
  page.evaluate(() => {
    const a = document.activeElement as HTMLElement | null;
    if (!a || a === document.body) return "page";
    const card = a.closest<HTMLElement>(".book");
    return card ? `book ${card.dataset["uuid"] ?? card.dataset["seriesKey"] ?? card.dataset["placeholder"]}` : (a.id && `#${a.id}`) || a.getAttribute("aria-label") || a.textContent!.trim();
  });

const focusInView = (page: Page): Promise<boolean> =>
  page.evaluate(() => {
    const r = document.activeElement!.getBoundingClientRect();
    return r.top >= 0 && r.bottom <= innerHeight + 1 && r.left >= 0 && r.right <= innerWidth + 1;
  });

test("a page outside TV mode doesn't load it", async ({ browser, baseURL }, info) => {
  const context = await browser.newContext({ storageState: info.project.use.storageState ?? `${process.env.CF_E2E_RUN_DIR}/storage.json`, baseURL });
  const page = await context.newPage();
  const asked: string[] = [];
  page.on("request", (r) => asked.push(r.url()));
  await page.goto("/books");
  await expect(page.locator(".book .book-link").first()).toBeVisible();
  expect(asked.filter((u) => /\/tv-[^/]*\.js/.test(u))).toEqual([]);
  expect(await page.locator("html[data-tv]").count()).toBe(0);
  await context.close();
});

test("home: a book, its popup, the reader, and back to the same card", async ({ page }, info) => {
  await page.goto("/");
  await expect.poll(() => at(page)).toMatch(/^book /); // something has the focus from the start
  await page.screenshot({ path: info.outputPath("home.png") });
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("ArrowDown");
  for (let i = 0; i < 8 && !(await at(page)).startsWith("book "); i++) await page.keyboard.press("ArrowDown");
  const card = await at(page);
  expect(card).toMatch(/^book /);
  await expect.poll(() => focusInView(page)).toBe(true);
  await page.screenshot({ path: info.outputPath("home-down.png") });

  await page.keyboard.press("Enter");
  await expect(page.locator("#book-modal.open #modal-body .book-user-controls")).toBeVisible();
  // Read has the focus; sideways moves in the popup rather than changing the book.
  await expect.poll(() => at(page)).toMatch(/^Read/);
  const hash = await page.evaluate(() => location.hash);
  await page.screenshot({ path: info.outputPath("popup.png") });
  await page.keyboard.press("ArrowLeft");
  await page.keyboard.press("ArrowRight");
  expect(await page.evaluate(() => location.hash)).toBe(hash);
  expect(await page.evaluate(() => document.querySelector("#book-modal")!.contains(document.activeElement))).toBe(true);

  // Arrows pass over the stars; only after Select do they rate.
  const stars = page.locator("#modal-body [role=slider]").first();
  const rated = await stars.getAttribute("aria-valuenow");
  for (const key of ["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"]) {
    await stars.focus();
    await page.keyboard.press(key);
    expect(await stars.getAttribute("aria-valuenow")).toBe(rated);
  }
  await stars.focus();
  await page.keyboard.press("Enter");
  await page.keyboard.press("ArrowRight");
  expect(await stars.getAttribute("aria-valuenow")).not.toBe(rated);
  await page.keyboard.press("ArrowLeft");
  await page.keyboard.press("Escape"); // done with the stars, not the popup
  await expect(page.locator("#book-modal.open")).toHaveCount(1);

  // Down reads on through a long description, and Up comes back.
  const main = page.locator("#modal-body .book-page-main");
  await main.evaluate((m) => m.append(Object.assign(document.createElement("div"), { style: "height: 2000px" })));
  for (let i = 0; i < 25; i++) await page.keyboard.press("ArrowDown");
  expect(await main.evaluate((m) => m.scrollHeight - m.clientHeight - m.scrollTop)).toBeLessThan(2);
  for (let i = 0; i < 40; i++) await page.keyboard.press("ArrowUp");
  expect(await main.evaluate((m) => m.scrollTop)).toBeLessThan(2);
  expect(await page.evaluate(() => document.querySelector("#book-modal")!.contains(document.activeElement))).toBe(true);

  await page.keyboard.press("Escape");
  await expect(page.locator("#book-modal.open")).toHaveCount(0);
  await expect.poll(() => at(page)).toBe(card);
});

test("the grid: down the rows, up to the bar, and back to the card after a page away", async ({ page }, info) => {
  await page.goto("/books");
  await expect.poll(() => at(page)).toMatch(/^book /);
  for (let i = 0; i < 3; i++) {
    const before = await at(page);
    await page.keyboard.press("ArrowDown");
    await expect.poll(() => at(page)).not.toBe(before);
    expect(await at(page)).toMatch(/^book /);
  }
  await expect.poll(() => focusInView(page)).toBe(true);
  const card = await at(page);
  await page.screenshot({ path: info.outputPath("grid.png") });
  await page.evaluate(() => location.assign("/tags"));
  await page.waitForURL("**/tags");
  await page.keyboard.press("Escape");
  await page.waitForURL("**/books*");
  await expect.poll(() => at(page)).toBe(card);
  for (let i = 0; i < 12; i++) await page.keyboard.press("ArrowUp");
  expect(await page.evaluate(() => !!document.activeElement!.closest(".site-bar, .page-head"))).toBe(true);
  await page.screenshot({ path: info.outputPath("grid-top.png") });
});

test("the reader: arrows turn pages, Select shows the bars, Back leaves", async ({ page }, info) => {
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.goto("/books");
  await expect.poll(() => at(page)).toMatch(/^book /);
  await page.evaluate((u) => location.assign(`/read?uuid=${u}`), uuid);
  await expect(page.frameLocator("iframe").first().locator("body > *").first()).toBeAttached({ timeout: 15_000 });
  const label = page.locator("#progress-label");
  await expect(label).not.toHaveText("—");
  const place = async (): Promise<string> => `${await label.textContent()}|${await page.locator("#chapter-title").textContent()}`;
  for (let i = 0; i < 4; i++) {
    const before = await place();
    await page.keyboard.press("ArrowRight");
    await expect.poll(place).not.toBe(before);
  }
  await expect(page.locator("body.bars-hidden")).toHaveCount(1);
  await page.screenshot({ path: info.outputPath("reader.png") });
  await page.keyboard.press("ArrowUp");
  await expect(page.locator("body.bars-hidden")).toHaveCount(0);
  expect(await at(page)).toBe("#tts-btn");
  await page.waitForTimeout(300);
  await page.screenshot({ path: info.outputPath("reader-bars.png") });
  // In the bar, sideways moves along it.
  const before = await place();
  await page.keyboard.press("ArrowRight");
  expect(await at(page)).not.toBe("#tts-btn");
  expect(await place()).toBe(before);
  await page.keyboard.press("Escape");
  await expect(page.locator("body.bars-hidden")).toHaveCount(1);
  expect(await at(page)).toBe("page");
  await page.keyboard.press("Enter");
  await expect(page.locator("body.bars-hidden")).toHaveCount(0);
  await page.keyboard.press("Enter");
  await expect(page.locator("body.bars-hidden")).toHaveCount(1);
  await page.keyboard.press("Escape");
  await page.waitForURL("**/books*");
});

/** A remote button no keyboard has, as the browser reports it. */
const remote = (page: Page, key: string): Promise<boolean> =>
  page.evaluate((k) => (document.activeElement ?? document.body).dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })), key);

test("the library's other buttons: Menu, Fast Forward, Play/Pause", async ({ page }, info) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/books");
  await expect.poll(() => at(page)).toMatch(/^book /);
  const first = await at(page);
  await remote(page, "ContextMenu");
  expect(await page.evaluate(() => !!document.activeElement!.closest(".tb-nav"))).toBe(true);
  const top = await at(page);
  await page.keyboard.press("ArrowDown");
  expect(await at(page)).not.toBe(top);
  expect(await page.evaluate(() => !!document.activeElement!.closest(".tb-nav"))).toBe(true);
  await page.screenshot({ path: info.outputPath("menu-dark.png") });
  await page.keyboard.press("Escape");
  await expect(page.locator(".site-bar.nav-open")).toHaveCount(0);
  expect(new URL(page.url()).pathname).toBe("/books");

  await page.keyboard.press("ArrowDown");
  await remote(page, "MediaFastForward");
  await expect.poll(() => at(page)).toMatch(/^book /);
  expect(await at(page)).not.toBe(first);
  expect(await focusInView(page)).toBe(true);

  await page.keyboard.press("Enter");
  await expect.poll(() => at(page)).toMatch(/^Read/);
  const hash = await page.evaluate(() => location.hash);
  await remote(page, "MediaFastForward");
  await expect.poll(() => page.evaluate(() => location.hash)).not.toBe(hash);
  await expect(page.locator("#modal-body .cover-link")).toBeVisible();
  await page.screenshot({ path: info.outputPath("popup-dark.png") });
  await remote(page, "MediaPlayPause");
  await page.waitForURL(/\/read/);
});

test("the reader's other buttons: chapters and the contents", async ({ page }, info) => {
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.goto(`/read?uuid=${uuid}&preview=1`);
  await expect(page.locator("#toc-list a").first()).toBeAttached({ timeout: 15_000 });
  const chapter = async (): Promise<string> => (await page.locator("#chapter-title").textContent())!.split(" · ")[0]!;
  await expect(page.locator("#progress-label")).not.toHaveText("—"); // the cover, which no chapter names
  const seen = [await chapter()];
  for (let i = 0; i < 3; i++) {
    await remote(page, "MediaFastForward");
    await page.waitForTimeout(400);
    seen.push(await chapter());
  }
  expect(new Set(seen).size).toBeGreaterThan(1);
  await remote(page, "ContextMenu");
  await expect(page.locator(".r-sidebar.open")).toBeVisible();
  for (let i = 0; i < 4; i++) await page.keyboard.press("ArrowDown");
  expect(await page.evaluate(() => !!document.activeElement!.closest("#toc-list"))).toBe(true);
  await page.waitForTimeout(300);
  await page.screenshot({ path: info.outputPath("contents.png") });
  await page.keyboard.press("Escape");
  await expect(page.locator(".r-sidebar.open")).toHaveCount(0);
});
