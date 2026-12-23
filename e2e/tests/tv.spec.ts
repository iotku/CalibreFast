// TV mode (web/tv.ts) by remote: only arrows, Enter (Select) and Escape
// (Back), at the size a TV shows a page (tvWidth, server/sw.go).
import { test, expect, type Page } from "@playwright/test";
import { EPUB_TITLE, uuidOf } from "./helpers";

test.use({ viewport: { width: 1280, height: 720 }, deviceScaleFactor: 1.5 });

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
  expect(await page.locator(".modal-content").evaluate((m) => [m.getBoundingClientRect().x, m.getBoundingClientRect().y, m.offsetWidth, m.offsetHeight])).toEqual([0, 0, 1280, 720]);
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
  await expect.poll(() => main.evaluate((m) => m.scrollHeight - m.clientHeight - m.scrollTop)).toBeLessThan(2);
  for (let i = 0; i < 40; i++) await page.keyboard.press("ArrowUp");
  await expect.poll(() => main.evaluate((m) => m.scrollTop)).toBeLessThan(2);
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
  // Menu puts them away and brings them back.
  await remote(page, "ContextMenu");
  await expect(page.locator("body.bars-hidden")).toHaveCount(1);
  expect(await at(page)).toBe("page");
  await remote(page, "ContextMenu");
  await expect(page.locator("body.bars-hidden")).toHaveCount(0);
  expect(await at(page)).toBe("#tts-btn");
  await remote(page, "ContextMenu");
  await expect(page.locator("body.bars-hidden")).toHaveCount(1);
  await page.keyboard.press("Enter");
  await expect(page.locator("body.bars-hidden")).toHaveCount(0);
  await expect(page.getByText("Press ☰ to hide the bars")).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(page.locator("body.bars-hidden")).toHaveCount(1);
  // Moving off either bar onto the page puts them away too.
  for (const [out, off] of [["ArrowUp", "ArrowDown"], ["ArrowDown", "ArrowUp"]]) {
    await page.keyboard.press(out!);
    await expect(page.locator("body.bars-hidden")).toHaveCount(0);
    await page.keyboard.press(off!);
    await expect(page.locator("body.bars-hidden")).toHaveCount(1);
    expect(await at(page)).toBe("page");
  }
  // Back leaves the book, bars or no bars.
  await page.keyboard.press("ArrowUp");
  await expect(page.locator("body.bars-hidden")).toHaveCount(0);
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
  await page.keyboard.press("ArrowRight");
  expect(await at(page)).not.toBe(top);
  expect(await page.evaluate(() => !!document.activeElement!.closest(".tb-nav"))).toBe(true);
  await page.screenshot({ path: info.outputPath("menu-dark.png") });
  await page.keyboard.press("ArrowDown");
  expect(await page.evaluate(() => !!document.activeElement!.closest(".tb-nav"))).toBe(false);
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

test("the reader's other buttons: pages and the contents", async ({ page }, info) => {
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.goto(`/read?uuid=${uuid}&preview=1`);
  await expect(page.locator("#toc-list a").first()).toBeAttached({ timeout: 15_000 });
  const place = page.locator("#progress-label");
  await expect(place).not.toHaveText("—");
  const start = (await place.textContent())!;
  await remote(page, "MediaFastForward");
  await expect(place).not.toHaveText(start);
  await remote(page, "MediaRewind");
  await expect(place).toHaveText(start);
  await expect(page.locator("body.bars-hidden")).toHaveCount(0); // as it opened
  await page.locator("#toc-btn").focus();
  await page.keyboard.press("Enter");
  await expect(page.locator(".r-sidebar.open")).toBeVisible();
  for (let i = 0; i < 4; i++) await page.keyboard.press("ArrowDown");
  expect(await page.evaluate(() => !!document.activeElement!.closest("#toc-list"))).toBe(true);
  await page.waitForTimeout(300);
  await page.screenshot({ path: info.outputPath("contents.png") });
  await page.keyboard.press("Escape");
  await expect(page.locator(".r-sidebar.open")).toHaveCount(0);
  expect(page.url()).toContain("/read"); // the panel, not the book
});

test("a TV's web view lays pages out 1280 wide, whatever it says its width is", async ({ browser, baseURL }, info) => {
  // As a phone's, it follows the page's viewport. A 1080p Fire TV says 960×540.
  const context = await browser.newContext({
    storageState: info.project.use.storageState ?? `${process.env.CF_E2E_RUN_DIR}/storage.json`,
    baseURL,
    viewport: { width: 960, height: 540 },
    deviceScaleFactor: 2,
    isMobile: true,
  });
  const page = await context.newPage();
  await page.addInitScript(() => localStorage.setItem("cf-tv", "1"));
  const uuid = await uuidOf(page, EPUB_TITLE);
  for (const path of ["/", "/books", `/read?uuid=${uuid}&preview=1`]) {
    await page.goto(path);
    expect(await page.evaluate(() => [innerWidth, innerHeight, document.documentElement.scrollWidth])).toEqual([1280, 720, 1280]);
  }
  await context.close();
});

test("a menu longer than the screen scrolls with the focus", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 480 }); // shorter than the menu, whoever is signed in
  await page.goto("/books");
  await expect.poll(() => at(page)).toMatch(/^book /);
  await page.locator(".tb-user-name").evaluate((n) => n.closest("button")!.focus());
  await page.keyboard.press("Enter");
  const list = page.locator(".tb-menu-list:not([hidden])").filter({ hasText: "Preferences" });
  await expect(list).toBeVisible();
  // Taller than its room, or this tests nothing.
  expect(await list.evaluate((l) => l.scrollHeight - l.clientHeight)).toBeGreaterThan(0);
  const inside = () =>
    list.evaluate((l) => {
      const a = document.activeElement!;
      const r = a.getBoundingClientRect();
      const box = l.getBoundingClientRect();
      return !l.contains(a) || (r.top >= box.top - 1 && r.bottom <= box.bottom + 1 && r.bottom <= innerHeight);
    });
  const last = await list.locator("a, button").last().textContent();
  let steps = 0;
  while ((await at(page)) !== last && steps++ < 40) {
    await page.keyboard.press("ArrowDown");
    expect(await inside()).toBe(true);
  }
  expect(await at(page)).toBe(last);
  expect(await page.evaluate(() => scrollY)).toBe(0);
  while (steps-- > 1) {
    await page.keyboard.press("ArrowUp");
    expect(await inside()).toBe(true);
  }
  expect(await list.evaluate((l) => l.scrollTop)).toBeLessThan(20);
});

test("in the app: the remote's buttons by message, and the server's voice without choosing it", async ({ page }, info) => {
  // The app's web view (android/shell): no voices of its own, and cfShell.
  await page.addInitScript(() => {
    delete (window as { speechSynthesis?: unknown }).speechSynthesis;
    const listeners: ((e: { data: string }) => void)[] = [];
    const w = window as unknown as Record<string, unknown>;
    w["toApp"] = [];
    w["fromApp"] = (m: unknown) => listeners.forEach((fn) => fn({ data: JSON.stringify(m) }));
    w["cfShell"] = {
      postMessage: (m: string) => (w["toApp"] as unknown[]).push(JSON.parse(m)),
      addEventListener: (_: string, fn: (e: { data: string }) => void) => listeners.push(fn),
    };
  });
  const sent = (type: string) =>
    page.evaluate((t) => (window as unknown as { toApp: { type: string; state?: string }[] }).toApp.filter((m) => m.type === t), type);
  const fromApp = (m: unknown) => page.evaluate((x) => (window as unknown as { fromApp(m: unknown): void }).fromApp(x), m);
  let id = 0;
  const button = (name: string) => fromApp({ type: "button", button: name, id: ++id });

  // A server's voice: three seconds of silence for each sentence.
  const samples = 8000 * 3;
  const wav = Buffer.alloc(44 + samples * 2);
  wav.write("RIFF", 0);
  wav.writeUInt32LE(36 + samples * 2, 4);
  wav.write("WAVEfmt ", 8);
  wav.writeUInt32LE(16, 16);
  wav.writeUInt16LE(1, 20);
  wav.writeUInt16LE(1, 22);
  wav.writeUInt32LE(8000, 24);
  wav.writeUInt32LE(16000, 28);
  wav.writeUInt16LE(2, 32);
  wav.writeUInt16LE(16, 34);
  wav.write("data", 36);
  wav.writeUInt32LE(samples * 2, 40);
  let spoken = 0;
  await page.route("**/api/tts/voices", (r) => r.fulfill({ json: { on: true, ok: true, voices: ["af_heart", "bf_emma"] } }));
  await page.route("**/api/tts", (r) => (spoken++, r.fulfill({ contentType: "audio/wav", body: wav })));

  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.goto("/books");
  await page.evaluate((u) => location.assign(`/read?uuid=${u}`), uuid);
  await expect(page.locator("#progress-label")).not.toHaveText("—", { timeout: 15_000 });
  await expect.poll(async () => (await sent("ready")).length).toBe(1);
  await page.keyboard.press("ArrowRight");
  const hidden = page.locator("body.bars-hidden");
  await expect(hidden).toHaveCount(1);

  await button("play");
  await expect.poll(async () => (await sent("media")).at(-1)?.state).toBe("playing");
  await expect.poll(() => spoken).toBeGreaterThan(0);
  const voice = page.locator("#tts-voice");
  await expect(voice).toHaveValue("server:af_heart");
  await expect(voice.locator("option")).toHaveText(["af_heart", "bf_emma"]);

  await button("menu");
  await expect(hidden).toHaveCount(0);
  await expect(voice).toBeVisible();
  await page.waitForTimeout(300);
  await page.screenshot({ path: info.outputPath("app-reading.png") });
  // The contents, over read aloud's controls: every entry can be seen when it has the focus.
  await page.locator("#toc-btn").focus();
  await page.keyboard.press("Enter");
  await expect(page.locator(".r-sidebar.open")).toBeVisible();
  await page.waitForTimeout(300);
  await page.screenshot({ path: info.outputPath("app-contents.png") });
  const last = await page.locator("#toc-list a").last().textContent();
  for (let i = 0; i < 40; i++) {
    const [name, seen] = await page.evaluate(() => {
      const a = document.activeElement!;
      const r = a.getBoundingClientRect();
      const on = [r.top + 2, r.bottom - 2].map((y) => document.elementFromPoint((r.left + r.right) / 2, y));
      return [a.textContent, on.every((o) => !!o && a.contains(o))] as const;
    });
    expect(seen, name ?? "").toBe(true);
    if (name === last) break;
    await page.keyboard.press("ArrowDown");
  }
  expect(await page.evaluate(() => document.activeElement!.textContent)).toBe(last);
  await button("back"); // the contents, and the bars with it
  await expect(page.locator(".r-sidebar.open")).toHaveCount(0);
  await expect(hidden).toHaveCount(1);

  // With the bars away: a sentence at a time, and Play/Pause pauses and goes on.
  // The highlight on it, in the book's frame.
  const sentence = () =>
    page.evaluate(() => {
      const frames = [...document.querySelectorAll("iframe")].map((f) => f.contentWindow as (Window & typeof globalThis) | null);
      return frames.flatMap((w) => [...(w?.CSS.highlights.get("cf-tts") ?? [])].map(String)).join(" ");
    });
  await expect.poll(sentence).not.toBe("");
  const first = await sentence();
  await button("forward");
  await expect.poll(sentence).not.toBe(first);
  await button("rewind");
  await expect.poll(sentence).toBe(first);
  await button("play");
  await expect.poll(async () => (await sent("media")).at(-1)?.state).toBe("paused");
  await button("play");
  await expect.poll(async () => (await sent("media")).at(-1)?.state).toBe("playing");
  await expect(hidden).toHaveCount(1);

  await fromApp({ type: "media", command: "pause", seconds: 0 });
  await expect.poll(async () => (await sent("media")).at(-1)?.state).toBe("paused");

  await button("menu");
  await expect(hidden).toHaveCount(0);
  await button("back"); // the book, though the bars are up
  await page.waitForURL("**/books*");
});

test("home starts on Resume, and the title's ring isn't clipped", async ({ page }, info) => {
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.goto(`/read?uuid=${uuid}`);
  const place = page.locator("#progress-label");
  await expect(place).not.toHaveText("—", { timeout: 15_000 });
  const start = (await place.textContent())!;
  await remote(page, "MediaFastForward"); // a page read, so it's a book being read
  await expect(place).not.toHaveText(start);
  await page.waitForTimeout(1500); // saved

  await page.goto("/");
  await expect(page.locator(".spread-go")).toBeFocused();
  await page.waitForTimeout(2500); // past the start, and what loads late
  await expect(page.locator(".spread-go")).toBeFocused();
  await page.screenshot({ path: info.outputPath("home-resume.png") });

  // The title clips its link's own ring, so it has one itself.
  await page.locator(".spread-title-link").focus();
  await expect(page.locator(".spread-title")).toHaveCSS("outline-style", "solid");
  await expect(page.locator(".spread-title-link")).toHaveCSS("outline-style", "none");
  await page.screenshot({ path: info.outputPath("home-title.png") });
});

test("a cover's title shows only on the selected card, and the other books being read are as big as any", async ({ browser, baseURL }, info) => {
  // As the TV's web view: no hover, like a phone.
  const context = await browser.newContext({
    storageState: info.project.use.storageState ?? `${process.env.CF_E2E_RUN_DIR}/storage.json`,
    baseURL,
    viewport: { width: 960, height: 540 },
    deviceScaleFactor: 2,
    isMobile: true,
    hasTouch: true,
  });
  const page = await context.newPage();
  await page.addInitScript(() => localStorage.setItem("cf-tv", "1"));

  await page.goto("/books");
  await expect.poll(() => at(page)).toMatch(/^book /);
  expect(await page.evaluate(() => matchMedia("(hover: none)").matches)).toBe(true);
  /** The books whose title shows, of those with a cover. */
  const titled = () =>
    page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>(".book:has(.book-cover.loaded)")]
        .filter((b) => getComputedStyle(b.querySelector(".book-info")!).opacity !== "0")
        .map((b) => `book ${b.dataset["uuid"] ?? b.dataset["seriesKey"]}`),
    );
  await expect.poll(async () => JSON.stringify(await titled())).toBe(JSON.stringify([await at(page)]));
  await page.keyboard.press("ArrowRight");
  await expect.poll(async () => JSON.stringify(await titled())).toBe(JSON.stringify([await at(page)]));
  await page.screenshot({ path: info.outputPath("grid-selected.png") });

  // Ten books being read.
  const books = await page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>(".book[data-uuid]")]
      .filter((b) => b.querySelector("img.loaded"))
      .slice(0, 10)
      .map((b) => ({ uuid: b.dataset["uuid"]!, name: b.querySelector(".book-link")!.getAttribute("aria-label") ?? "", authors: "Someone", cover: b.querySelector("img")!.getAttribute("src") })),
  );
  expect(books.length).toBe(10);
  await page.route("**/api/me/home", async (r) => {
    const res = await r.fetch();
    const home = (await res.json()) as Record<string, unknown>;
    await r.fulfill({
      response: res,
      json: {
        ...home,
        reading: books.map((b) => ({ ...b, title: b.name, has_cover: true })),
        reading_count: books.length,
        progress: Object.fromEntries(books.map((b, i) => [b.uuid, { percent: 0.9 - i * 0.08, at: Date.now() - i * 60_000, format: "EPUB" }])),
      },
    });
  });
  await page.goto("/");
  const others = page.locator(".spread-also .book");
  await expect(others).toHaveCount(9);
  await page.waitForTimeout(1500);
  await page.screenshot({ path: info.outputPath("home-reading.png") });
  for (const w of await others.evaluateAll((all) => all.map((b) => b.getBoundingClientRect().width))) expect(w).toBeGreaterThanOrEqual(159);
  await context.close();
});

test("the greeting shows the whole name, and the quote beside it gives way", async ({ page }, info) => {
  await page.goto("/");
  const hello = page.locator("#greeting-hello");
  await expect(hello).toContainText(",");
  await expect(page.locator("#greeting-quote")).toBeVisible();
  // A quote longer than the row, whichever is today's.
  await page.locator("#greeting-quote q").evaluate((q) => (q.textContent = "A long line about books. ".repeat(20)));
  // To a fraction of a pixel, which is all it takes (scrollWidth is rounded).
  const cut = (id: string) =>
    page.locator(id).evaluate((e) => {
      const text = document.createRange();
      text.selectNodeContents(e);
      return text.getBoundingClientRect().width > e.getBoundingClientRect().width + 0.02;
    });
  expect(await cut("#greeting-hello")).toBe(false);
  expect(await cut("#greeting-quote")).toBe(true);
  await page.screenshot({ path: info.outputPath("greeting.png") });
  // A name too long for the row is cut short, inside it.
  await hello.evaluate((h) => (h.textContent = "Good afternoon, " + "x".repeat(200)));
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(1280);
  expect(await cut("#greeting-hello")).toBe(true);
});

test("the Authors page: every link is reached, and passing over one asks the server nothing", async ({ page }) => {
  const asked: string[] = [];
  page.on("request", (r) => r.url().includes("/api/authors") && asked.push(r.url())); // the search box's list
  page.on("request", (r) => r.url().includes("api=1") && asked.push(r.url()));
  await page.goto("/authors");
  // Many more authors than the test library has, in lines of differing size.
  await page.locator("#aggregate-grid").evaluate((grid) => {
    const some = [...grid.querySelectorAll("a")];
    for (let i = 0; i < 1500; i++) {
      const a = some[i % some.length]!.cloneNode(true) as HTMLElement;
      a.className = `agg-item agg-t${1 + ((i * 7) % 5)}`;
      grid.append(a, " ");
    }
    grid.querySelectorAll("a").forEach((a, i) => (a.id = `n${i}`));
    grid.querySelector<HTMLElement>("#n300")!.focus();
  });
  const box = () =>
    page.evaluate(() => {
      const r = document.activeElement!.getBoundingClientRect();
      return { n: Number(document.activeElement!.id.slice(1)), top: r.top, bottom: r.bottom, y: r.top + scrollY, height: innerHeight };
    });
  // Right goes along the line one by one, and stops at its end.
  let last = await box();
  for (let i = 0; i < 30; i++) {
    await page.keyboard.press("ArrowRight");
    const now = await box();
    if (now.n === last.n) break;
    expect(now.n).toBe(last.n + 1);
    last = now;
  }
  // Down and up go a line at a time, and stay on screen.
  for (const [key, sign] of [["ArrowDown", 1], ["ArrowUp", -1]] as const) {
    for (let i = 0; i < 25; i++) {
      await page.keyboard.press(key);
      const now = await box();
      expect((now.y - last.y) * sign).toBeGreaterThan(5);
      expect((now.y - last.y) * sign).toBeLessThan(90);
      expect(now.top).toBeGreaterThan(100); // clear of the bars
      expect(now.bottom).toBeLessThanOrEqual(now.height);
      last = now;
    }
  }
  expect(asked).toEqual([]);
  // Resting on one shows its books.
  await expect(page.locator("#agg-preview")).toBeVisible();
  expect(asked).toHaveLength(1);
});

test("a big cloud: off-screen lines are skipped, and it looks and orders as it did", async ({ page }) => {
  // A big library's page: its first entries, then the rest as the server sends them.
  await page.route(/\/authors(\?part=rest)?$/, async (route) => {
    const res = await route.fetch({ url: route.request().url().replace("?part=rest", "") });
    const html = await res.text();
    const start = html.indexOf('id="aggregate-grid"');
    const open = html.indexOf(">", start) + 1;
    const close = html.indexOf("</div>", open);
    const some = html.slice(open, close).match(/<a [\s\S]*?<\/a>/g)!;
    const entries = (n: number) => Array.from({ length: n }, (_, i) => some[i % some.length]!.replace(/agg-t\d/, `agg-t${1 + ((i * 7) % 5)}`)).join("\n");
    if (route.request().url().includes("part=rest")) return route.fulfill({ contentType: "text/html", body: entries(1200) });
    // The test library is too small to be offered an order.
    const head = html.slice(0, start).replace(/(<div id="agg-order"[^>]*) hidden>/, '$1><button type="button" class="agg-pill" data-order="count">Most books</button><button type="button" class="agg-pill" data-order="az">A–Z</button>');
    return route.fulfill({ response: res, body: `${head}id="aggregate-grid" class="agg-cloud" data-rest="">${entries(300)}${html.slice(close)}` });
  });
  /** Where each link is, from the cloud's top, with nothing skipped. */
  const places = () =>
    page.evaluate(() => {
      const grid = document.querySelector("#aggregate-grid")!;
      grid.querySelectorAll<HTMLElement>(".agg-lines").forEach((g) => (g.style.contentVisibility = "visible"));
      const top = grid.getBoundingClientRect().top;
      const all = [...grid.querySelectorAll("a")].map((a) => [a.textContent, Math.round(a.getBoundingClientRect().left), Math.round(a.getBoundingClientRect().top - top)].join());
      grid.querySelectorAll<HTMLElement>(".agg-lines").forEach((g) => (g.style.contentVisibility = ""));
      return all;
    });
  const groups = page.locator("#aggregate-grid > .agg-lines");
  const plain = () =>
    page.evaluate(() => {
      const grid = document.querySelector("#aggregate-grid")!;
      grid.replaceChildren(...[...grid.children].flatMap((g) => (g.classList.contains("agg-lines") ? [...g.children] : [g])));
    });

  await page.goto("/authors");
  // The rest goes in piece by piece; the focus stays where it is meanwhile.
  await page.locator("#aggregate-grid a").nth(3).focus();
  await expect(page.locator(".agg-lines a")).toHaveCount(1500);
  expect(await groups.count()).toBeGreaterThan(5);
  expect(await page.locator("#aggregate-grid a").nth(3).evaluate((a) => a === document.activeElement)).toBe(true);
  const height = await page.locator("#aggregate-grid").evaluate((g) => g.getBoundingClientRect().height);
  const grouped = await places();
  expect(grouped).toHaveLength(1500);
  await plain();
  expect(grouped).toEqual(await places());
  expect(Math.abs((await page.locator("#aggregate-grid").evaluate((g) => g.getBoundingClientRect().height)) - height)).toBeLessThan(2);

  // A–Z puts the letters in, and the bar still jumps to one far down.
  await page.locator('#agg-order [data-order="az"]').click();
  await expect(page.locator(".agg-lines a")).toHaveCount(1500);
  // Searching while it goes in: it waits, and is as it would have been.
  const az = await places();
  await page.locator('#agg-order [data-order="az"]').click();
  await page.locator("#agg-search").fill("e");
  await expect(page.locator("#agg-browse")).toBeHidden();
  await page.locator("#agg-search").fill("");
  await expect(page.locator(".agg-lines a")).toHaveCount(1500);
  expect(await places()).toEqual(az);
  const letter = page.locator("#agg-letters a").last();
  await letter.click();
  await expect(letter).toHaveAttribute("aria-current", "true");
  await expect(page.locator(".agg-letter").last()).toBeInViewport();
});

/** An AI voice that answers at once, three seconds a sentence, and as the server's limit does past 60 requests. */
async function withVoice(page: Page): Promise<() => number> {
  const samples = 8000 * 3;
  const wav = Buffer.alloc(44 + samples * 2);
  wav.write("RIFF", 0);
  wav.writeUInt32LE(36 + samples * 2, 4);
  wav.write("WAVEfmt ", 8);
  wav.writeUInt32LE(16, 16);
  wav.writeUInt16LE(1, 20);
  wav.writeUInt16LE(1, 22);
  wav.writeUInt32LE(8000, 24);
  wav.writeUInt32LE(16000, 28);
  wav.writeUInt16LE(2, 32);
  wav.writeUInt16LE(16, 34);
  wav.write("data", 36);
  wav.writeUInt32LE(samples * 2, 40);
  // As the server's limit does: so many a minute, cancelled ones too.
  let asked = 0;
  await page.route("**/api/tts/voices", (r) => r.fulfill({ json: { on: true, ok: true, voices: ["af_heart"] } }));
  await page.route("**/api/tts", (r) => (++asked > 60 ? r.fulfill({ status: 429, body: "too many requests; try again in a minute" }) : r.fulfill({ contentType: "audio/wav", body: wav })));
  await page.addInitScript(() => localStorage.setItem("tts-voice", "server:af_heart"));
  // A TV's web view has no voices of its own.
  await page.addInitScript(() => delete (window as unknown as Record<string, unknown>)["speechSynthesis"]);
  return () => asked;
}

test("read aloud: holding Fast Forward moves on without asking for each sentence, and the voice goes on after", async ({ page }) => {
  const asked = await withVoice(page);
  await page.goto(`/read?uuid=${await uuidOf(page, EPUB_TITLE)}`);
  await expect(page.locator("#progress-label")).not.toHaveText("—", { timeout: 15_000 });
  for (let i = 0; i < 4; i++) await page.keyboard.press("ArrowRight");
  await page.evaluate(() => dispatchEvent(new KeyboardEvent("keydown", { key: "MediaPlayPause", cancelable: true })));
  const play = page.locator("#tts-play");
  await expect(play).toHaveAttribute("aria-label", "Pause");
  await expect.poll(asked).toBeGreaterThan(0);
  // Held for three seconds.
  await page.evaluate(async () => {
    for (let i = 0; i < 60; i++) {
      dispatchEvent(new KeyboardEvent("keydown", { key: "MediaFastForward", cancelable: true, repeat: i > 0 }));
      await new Promise((go) => setTimeout(go, 50));
    }
  });
  const held = asked();
  expect(held).toBeLessThan(30);
  await expect.poll(asked).toBeGreaterThan(held);
  await page.waitForTimeout(2500);
  await expect(play).toHaveAttribute("aria-label", "Pause");
  await page.evaluate(() => dispatchEvent(new KeyboardEvent("keydown", { key: "MediaPlayPause", cancelable: true })));
  await expect(play).toHaveAttribute("aria-label", "Read aloud");
});

test("read aloud: Play pressed between two chapters starts once the next is drawn", async ({ page }) => {
  await withVoice(page);
  await page.goto(`/read?uuid=${await uuidOf(page, EPUB_TITLE)}`);
  await expect(page.locator("#progress-label")).not.toHaveText("—", { timeout: 15_000 });
  // The moment the chapter before is gone, and the next one's frame is still empty.
  await page.evaluate(() => {
    const seen = new MutationObserver(() => {
      const drawn = [...document.querySelectorAll("iframe")].some((f) => f.contentDocument?.body?.childElementCount);
      if (drawn) return;
      seen.disconnect();
      document.documentElement.dataset["pressed"] = "";
      dispatchEvent(new KeyboardEvent("keydown", { key: "MediaPlayPause", cancelable: true }));
    });
    seen.observe(document.body, { subtree: true, childList: true });
  });
  // Far from here (it opens where it was left), so not drawn ahead.
  await expect(page.locator("#toc-list a").nth(8)).toBeAttached();
  await page.evaluate(() => {
    const at = Number(/(\d+)%/.exec(document.querySelector("#progress-label")!.textContent!)?.[1]);
    document.querySelectorAll<HTMLAnchorElement>("#toc-list a")[at > 20 ? 3 : 8]!.click();
  });
  await expect(page.locator("html[data-pressed]")).toHaveCount(1);
  await expect(page.locator("#tts-play")).toHaveAttribute("aria-label", "Pause");
});

test("in the app: the account menu leads to Who's reading?, and has nothing of an admin's", async ({ page, browser, baseURL }, info) => {
  const menu = async (p: Page): Promise<string[]> => {
    await p.goto("/books");
    await p.locator(".tb-user-btn").click();
    return p.locator(".tb-menu-list:not([hidden]) > *").allTextContents();
  };
  // The tests' account is an admin: with the app's user agent, the server says it isn't.
  expect(await menu(page)).toEqual(expect.arrayContaining(["Manage users"]));
  const context = await browser.newContext({
    storageState: info.project.use.storageState ?? `${process.env.CF_E2E_RUN_DIR}/storage.json`,
    baseURL,
    viewport: { width: 1280, height: 720 },
    userAgent: "Mozilla/5.0 (Linux; Android 11; wv) AppleWebKit/537.36 Chrome/150.0.0.0 Safari/537.36 CalibreFastTV/1.1",
  });
  const tv = await context.newPage();
  await tv.addInitScript(() => {
    const w = window as unknown as { cfShell: object; told: { type: string }[] };
    w.told = [];
    w.cfShell = { postMessage: (m: string) => w.told.push(JSON.parse(m) as { type: string }), addEventListener: () => {} };
  });
  await tv.goto("/books");
  await expect.poll(() => tv.evaluate(() => (window as unknown as { told: { type: string; name?: string }[] }).told.find((m) => m.type === "me")?.name)).toBeTruthy();
  const items = await menu(tv);
  expect(items[0]).toBe("Who's reading?");
  for (const gone of ["Manage users", "Server", "Upload books", "Bulk edit", "Device and Hardcover sync"]) expect(items).not.toContain(gone);
  await tv.getByRole("button", { name: "Who's reading?" }).click();
  expect(await tv.evaluate(() => (window as unknown as { told: { type: string }[] }).told.some((m) => m.type === "people"))).toBe(true);
  await context.close();
});

test("up and down pass over no line, and side panels are entered sideways", async ({ page }) => {
  const press = async (...keys: string[]) => {
    for (const k of keys) await page.keyboard.press(`Arrow${k}`);
  };
  const inside = (selector: string) => page.evaluate((s) => !!document.activeElement!.closest(s), selector);

  // Preferences, from the bar's far end: every setting in the page, though none is under it.
  await page.goto("/preferences");
  await page.locator(".tb-user-btn").focus();
  const missed = await page.evaluate(async () => {
    const stops = () =>
      [...document.querySelectorAll<HTMLElement>("main :is(a[href], button, input, select, textarea, summary)")].filter(
        (e) => e.getClientRects().length && !(e as HTMLButtonElement).disabled && e.tabIndex >= 0 && getComputedStyle(e).visibility !== "hidden",
      );
    const seen = new Set<HTMLElement>();
    for (let i = 0, same = 0; i < 150 && same < 8; i++) {
      const was = document.activeElement as HTMLElement;
      was.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
      seen.add(document.activeElement as HTMLElement);
      same = was === document.activeElement ? same + 1 : 0;
    }
    const at = (e: HTMLElement) => e.getBoundingClientRect();
    return stops()
      .filter((e) => ![...seen].some((s) => at(s).top < at(e).bottom && at(s).bottom > at(e).top))
      .map((e) => e.id || e.textContent!.trim());
  });
  expect(missed).toEqual([]);

  // The filters beside the grid: left into them, up and down stay there, right goes back.
  await page.goto("/books");
  await page.locator("#books .book-link").first().focus();
  await press("Left");
  expect(await inside(".filter-rail")).toBe(true);
  await press("Down", "Down", "Down");
  expect(await inside(".filter-rail")).toBe(true);
  await press("Right");
  expect(await at(page)).toMatch(/^book /);

  // Held down, the focus stays in the grid while its lines are drawn, in the same column.
  await page.locator("#books .book-link").nth(2).focus();
  const left = await page.evaluate(() => document.activeElement!.getBoundingClientRect().left);
  for (let i = 0; i < 12; i++) await page.keyboard.press("ArrowDown", { delay: 0 });
  expect(await at(page)).toMatch(/^book /);
  expect(await page.evaluate(() => document.activeElement!.getBoundingClientRect().left)).toBeCloseTo(left, 0);
  expect(await page.evaluate(() => scrollY)).toBeGreaterThan(1500);

  // The popup: from Read to the book's links beside it, though none is level with it.
  await page.keyboard.press("Enter");
  await expect.poll(() => at(page)).toMatch(/^Read/);
  await press("Right");
  expect(await inside(".book-page-main")).toBe(true);
  await press("Left");
  expect(await inside(".book-page-side")).toBe(true);
});

test("the page glides to the selection: never back, and a held arrow doesn't leave it behind", async ({ page }) => {
  await page.goto("/books");
  await page.locator("#books .book-link").first().focus();
  await page.waitForTimeout(700);
  const seen = await page.evaluate(async () => {
    const press = (key: string, repeat = false) =>
      document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, repeat }));
    // Where the grid is on the screen, however it got there: scrolled, or on its way.
    const grid = document.getElementById("books")!;
    const places: number[] = [];
    let furthest = 0;
    for (let i = 0; i < 150; i++) {
      // Two presses close together, then held faster than the page can follow.
      if (i === 0 || i === 10) press("ArrowDown");
      if (i > 60 && i < 130) press("ArrowDown", true);
      furthest = Math.max(furthest, document.activeElement!.getBoundingClientRect().top - innerHeight);
      await new Promise(requestAnimationFrame);
      places.push(-grid.getBoundingClientRect().top);
    }
    const steps = places.slice(1).map((y, i) => y - places[i]!);
    return {
      back: Math.min(...steps),
      moving: steps.filter((d) => d > 0.5).length,
      furthest,
      card: document.activeElement!.getBoundingClientRect().height,
      inGrid: grid.contains(document.activeElement),
      y: scrollY,
    };
  });
  expect(seen.back).toBeGreaterThan(-2);
  expect(seen.moving).toBeGreaterThan(40);
  expect(seen.furthest).toBeLessThan(seen.card); // at most the next line
  expect(seen.inGrid).toBe(true);
  expect(seen.y).toBeGreaterThan(900);

  // Without movement where that's asked for.
  await page.waitForTimeout(1200);
  await page.emulateMedia({ reducedMotion: "reduce" });
  const jump = await page.evaluate(async () => {
    const top = () => document.getElementById("books")!.getBoundingClientRect().top;
    const was = top();
    document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true }));
    const at = top();
    await new Promise((r) => setTimeout(r, 300));
    return { moved: at - was, after: top() - at };
  });
  expect(jump.moved).toBeGreaterThan(100);
  expect(Math.abs(jump.after)).toBeLessThan(2);
});

test("at the end of a row or the page, an arrow isn't left to the browser", async ({ page }) => {
  // Android's WebView moves the focus itself with a key the page doesn't take. Chrome doesn't, so: is it taken?
  await page.goto("/");
  await expect.poll(() => at(page)).not.toBe("page"); // a book, or Resume
  await page.evaluate(() => {
    const w = window as unknown as { left: string[] };
    w.left = [];
    addEventListener("keydown", (e) => setTimeout(() => e.defaultPrevented || w.left.push(e.key)), true);
  });
  const row = page.locator("#row-latest .book-link");
  await row.first().focus();
  const first = await at(page);
  for (let i = 0; i < 3; i++) await page.keyboard.press("ArrowLeft");
  expect(await at(page)).toBe(first);
  const top = page.locator(".site-bar a").first();
  await top.focus();
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("ArrowLeft");
  await expect(top).toBeFocused();
  await page.waitForTimeout(50);
  expect(await page.evaluate(() => (window as unknown as { left: string[] }).left)).toEqual([]);
});

test("All books: a held arrow goes at a pace the grid keeps up with, and the books come well ahead", async ({ page }) => {
  // A library of many pages, whose later ones are only asked for.
  const asked: number[] = [];
  await page.route("**/books", async (route) => {
    const res = await route.fetch();
    await route.fulfill({ response: res, body: (await res.text()).replace(/data-total-books="\d+"/, 'data-total-books="6000"') });
  });
  await page.route(/\/pages\/.*page\d+\.json/, async (route) => {
    const n = Number(/page(\d+)\.json/.exec(route.request().url())![1]);
    asked.push(n);
    if (n === 1) await route.continue();
    else await route.fulfill({ json: [] });
  });
  await page.goto("/books");
  await expect.poll(() => at(page)).toMatch(/^book /);
  await expect.poll(() => asked).toContain(3);

  // A Fire TV's remote doesn't mark a held key's presses as repeats: only no keyup comes between them.
  const lines = (presses: number, held: boolean) =>
    page.evaluate(
      ([presses, held]) => {
        const top = () => (document.activeElement!.closest(".book") as HTMLElement).offsetTop;
        const send = (type: string) => document.activeElement!.dispatchEvent(new KeyboardEvent(type, { key: "ArrowDown", bubbles: true, cancelable: true }));
        const seen = new Set([top()]);
        for (let i = 0; i < presses; i++) {
          send("keydown");
          if (!held) send("keyup");
          seen.add(top());
        }
        send("keyup");
        return seen.size - 1;
      },
      [presses, held] as const,
    );
  expect(await lines(3, true)).toBe(1);
  expect(await lines(3, false)).toBe(3); // pressed three times: none is lost
});
