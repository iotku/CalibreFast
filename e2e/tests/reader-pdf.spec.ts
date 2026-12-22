import { test, expect, type Page } from "@playwright/test";
import { uuidOf } from "./helpers";

// The PDF reader on PDFs made here, served in place of a real book's file.

/** Any book will do: the file is replaced, and the page itself doesn't need the format. */
const TITLE = "A Study in Scarlet";

interface MadePdf {
  /** Each page's lines of text, 60 points apart from the top; null: a page missing from the file. */
  pages: (string[] | null)[];
  /** Contents: a title, its page (from 1) and how far down that page it points. */
  outline?: { title: string; page: number; top: number }[];
  lang?: string;
  /** Pages of another size than W × H. */
  sizes?: Record<number, [number, number]>;
  /** Links over a page's first line, to the top of another page. */
  links?: { from: number; to: number }[];
}

const W = 612;
const H = 792;

function makePdf({ pages, outline = [], lang, sizes = {}, links = [] }: MadePdf): Buffer {
  const objects = new Map<number, string>();
  const pageId = (n: number) => 10 + n * 2; // its contents are the next id
  const outlineId = (i: number) => 1000 + i;
  const annots = (page: number): string => {
    const own = links.filter((l) => l.from === page);
    const rect = `[72 ${H - 78} 300 ${H - 58}]`;
    return own.length ? `/Annots [${own.map((l) => `<< /Type /Annot /Subtype /Link /Rect ${rect} /Dest [${pageId(l.to)} 0 R /XYZ 0 ${H} 0] >>`).join(" ")}]` : "";
  };
  objects.set(1, `<< /Type /Catalog /Pages 2 0 R ${lang ? `/Lang (${lang})` : ""} ${outline.length ? "/Outlines 4 0 R" : ""} >>`);
  objects.set(2, `<< /Type /Pages /Count ${pages.length} /Kids [${pages.map((p, i) => `${p ? pageId(i + 1) : pageId(i + 1) + 1} 0 R`).join(" ")}] >>`);
  objects.set(3, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>");
  pages.forEach((lines, i) => {
    const id = pageId(i + 1);
    if (!lines) {
      // In a branch of its own, so the pages after it are still found.
      objects.set(id + 1, `<< /Type /Pages /Parent 2 0 R /Count 1 /Kids [${id} 0 R] >>`);
      return;
    }
    const [w, h] = sizes[i + 1] ?? [W, H];
    const text = lines.map((l, n) => `BT /F1 14 Tf 72 ${h - 72 - n * 60} Td (${l}) Tj ET`).join("\n");
    objects.set(id, `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 ${w} ${h}] /Resources << /Font << /F1 3 0 R >> >> /Contents ${id + 1} 0 R ${annots(i + 1)} >>`);
    objects.set(id + 1, `<< /Length ${text.length} >>\nstream\n${text}\nendstream`);
  });
  if (outline.length) {
    objects.set(4, `<< /Type /Outlines /First ${outlineId(0)} 0 R /Last ${outlineId(outline.length - 1)} 0 R /Count ${outline.length} >>`);
    outline.forEach((o, i) => {
      const next = i + 1 < outline.length ? `/Next ${outlineId(i + 1)} 0 R` : "";
      const prev = i ? `/Prev ${outlineId(i - 1)} 0 R` : "";
      objects.set(outlineId(i), `<< /Title (${o.title}) /Parent 4 0 R ${next} ${prev} /Dest [${pageId(o.page)} 0 R /XYZ 0 ${H - o.top} 0] >>`);
    });
  }
  let out = "%PDF-1.7\n";
  let xref = "";
  for (const [id, body] of [...objects].sort((a, b) => a[0] - b[0])) {
    xref += `${id} 1\n${String(out.length).padStart(10, "0")} 00000 n \n`;
    out += `${id} 0 obj\n${body}\nendobj\n`;
  }
  const at = out.length;
  out += `xref\n0 1\n0000000000 65535 f \n${xref}trailer\n<< /Size 2000 /Root 1 0 R >>\nstartxref\n${at}\n%%EOF\n`;
  return Buffer.from(out, "latin1");
}

async function openPdf(page: Page, pdf: MadePdf): Promise<void> {
  const uuid = await uuidOf(page, TITLE);
  await page.route("**/download/*/pdf", (r) => r.fulfill({ body: makePdf(pdf), contentType: "application/pdf" }));
  // Each test starts at page 1, wherever the one before left the book.
  await page.route("**/api/me/progress/**", (r) => (r.request().method() === "GET" ? r.fulfill({ status: 204 }) : r.fulfill({ json: {} })));
  await page.goto(`/read-pdf?uuid=${encodeURIComponent(uuid)}`);
  await expect(position(page)).toContainText(/^Pages? 1/);
}

const position = (page: Page) => page.locator("#progress-label");
const chapterTitle = (page: Page) => page.locator("#chapter-title");
const scrollTop = (page: Page) => page.evaluate(() => document.getElementById("pdf-container")!.scrollTop);
const lines = (name: string, n = 10): string[] => Array.from({ length: n }, (_, i) => `${name} line ${i + 1} is here.`);

/**
 * The browser's voices, silent: each sentence is noted in window.__spoken and
 * takes a moment, or with window.__hold until __finish(). __sayTo: how far
 * into it the voice is, 0 to 1.
 */
async function fakeSpeech(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const w = window as unknown as { __spoken: { text: string; lang: string }[]; __hold?: boolean; __finish?: () => void; __sayTo?: (part: number) => void };
    w.__spoken = [];
    class Utterance extends EventTarget {
      lang = "";
      rate = 1;
      volume = 1;
      voice = null;
      onend: ((e: Event) => void) | null = null;
      onerror: ((e: unknown) => void) | null = null;
      onstart: ((e: Event) => void) | null = null;
      constructor(public text: string) {
        super();
      }
    }
    let timer = 0;
    let now: Utterance | null = null;
    const voices = [{ name: "Test", lang: "en-US", voiceURI: "test", localService: true, default: true }];
    const synth = Object.assign(new EventTarget(), {
      speaking: false,
      pending: false,
      paused: false,
      getVoices: () => voices,
      pause() {},
      resume() {},
      speak(u: Utterance) {
        now = u;
        w.__spoken.push({ text: u.text, lang: u.lang });
        w.__sayTo = (part) => u.onboundary?.({ name: "word", charIndex: Math.floor(u.text.length * part) });
        if (w.__hold) {
          w.__finish = () => {
            now = null;
            u.onend?.(new Event("end"));
          };
          return;
        }
        timer = window.setTimeout(() => {
          now = null;
          u.onend?.(new Event("end"));
          u.dispatchEvent(new Event("end"));
        }, 60);
      },
      cancel() {
        clearTimeout(timer);
        const u = now;
        now = null;
        u?.onerror?.({ error: "canceled" });
      },
    });
    Object.defineProperty(window, "speechSynthesis", { value: synth });
    Object.defineProperty(window, "SpeechSynthesisUtterance", { value: Utterance });
  });
}
const spoken = (page: Page) => page.evaluate(() => (window as unknown as { __spoken: { text: string; lang: string }[] }).__spoken);

test.beforeEach(async ({ page }) => {
  await page.setViewportSize({ width: 700, height: 900 }); // one page at a time
});

const BOOK: MadePdf = {
  pages: [lines("Cover", 2), lines("Alpha"), lines("Beta"), lines("Gamma"), lines("Delta"), lines("Epsilon")],
  outline: [
    { title: "One", page: 2, top: 50 },
    { title: "Two", page: 4, top: 350 }, // in the middle of the page
  ],
};

test("the chapter's name says how far through it is, and bookmarks are named after it", async ({ page }) => {
  await openPdf(page, BOOK);
  await page.locator("#next-btn").click();
  await expect(chapterTitle(page)).toHaveText("One · 1 of 2");
  await page.locator("#next-btn").click();
  await expect(chapterTitle(page)).toHaveText("One · 2 of 2");
  await page.locator("#bookmark-btn").click();
  await expect(page.locator("#bookmark-list")).toContainText("One — p. 3");
});

test("contents go to the place on the page, and Back returns to where the reader was", async ({ page }) => {
  await openPdf(page, BOOK);
  await page.locator("#settings-btn").click();
  await page.locator('[data-setting="pdfZoom"][data-value="width"]').click();
  await page.setViewportSize({ width: 700, height: 400 }); // much shorter than a page
  // Two pages come on by themselves in a wide window: wait for that, then turn them off.
  await expect(page.locator('[data-setting="pdfDual"]')).toBeChecked();
  await page.locator('[data-setting="pdfDual"]').setChecked(false);
  await page.locator("#toc-btn").click();
  await page.locator("#pdf-container").evaluate((c) => (c.scrollTop = 150));
  await page.locator("#toc-list a", { hasText: "Two" }).click();
  await expect(position(page)).toContainText(/^Pages? 4/);
  // 350 points down, less the top bar and a margin.
  await expect.poll(() => scrollTop(page)).toBeGreaterThan(200);
  const box = (await page.locator('.pdf-page[data-page="4"]').boundingBox())!;
  const y = box.y + (350 / H) * box.height;
  expect(y).toBeGreaterThan(0);
  expect(y).toBeLessThan(200);
  await page.goBack();
  await expect(position(page)).toContainText(/^Pages? 1/);
  await expect.poll(async () => Math.abs((await scrollTop(page)) - 150)).toBeLessThan(3);
});

test("one page or two, the reader keeps their place on the page", async ({ page }) => {
  await openPdf(page, { pages: BOOK.pages });
  await page.locator("#next-btn").click();
  await expect(position(page)).toHaveText("Page 2 of 6");
  await page.locator("#settings-btn").click();
  await page.locator('[data-setting="pdfZoom"][data-value="width"]').click();
  await page.setViewportSize({ width: 700, height: 300 });
  await expect(position(page)).toHaveText("Pages 2–3 of 6"); // wide now: two
  await page.locator('[data-setting="pdfDual"]').setChecked(false);
  await expect(position(page)).toHaveText("Page 2 of 6");
  const down = () =>
    page.evaluate(() => {
      const r = document.querySelector('.pdf-page[data-page="2"]')!.getBoundingClientRect();
      return -r.top / r.height;
    });
  await page.locator("#pdf-container").evaluate((c) => (c.scrollTop = 250));
  const before = await down();
  expect(before).toBeGreaterThan(0.1);
  await page.locator('[data-setting="pdfDual"]').setChecked(true);
  await expect(position(page)).toHaveText("Pages 2–3 of 6");
  await expect.poll(async () => Math.abs((await down()) - before)).toBeLessThan(0.01);
});

test("every notch of the wheel turns a page", async ({ page }) => {
  await openPdf(page, BOOK);
  await page.mouse.move(350, 400);
  for (let i = 0; i < 4; i++) {
    await page.mouse.wheel(0, 120);
    await page.waitForTimeout(70);
  }
  await expect(position(page)).toHaveText("Page 5 of 6");
});

test("a page that can't be read says so, and the next one still opens", async ({ page }) => {
  await openPdf(page, { pages: [lines("First"), null, lines("Third")] });
  await page.locator("#next-btn").click();
  await expect(page.locator(".page-broken")).toContainText("Page 2 couldn't be shown");
  await page.locator("#next-btn").click();
  await expect(position(page)).toHaveText("Page 3 of 3");
  await expect(page.locator(".textLayer")).toContainText("Third line 1");
});

test("the sleep timer stops at the end of the chapter, not of the page", async ({ page }) => {
  await fakeSpeech(page);
  await openPdf(page, BOOK);
  await page.locator("#next-btn").click();
  await expect(chapterTitle(page)).toHaveText("One · 1 of 2");
  await page.locator("#tts-btn").click();
  await page.locator("#tts-sleep").selectOption("chapter");
  await expect(page.locator("#reader-toast")).toHaveText("Paused at end of chapter.", { timeout: 15_000 });
  const text = (await spoken(page)).map((s) => s.text).join(" ");
  expect(text).toContain("Beta line 10"); // on through page 3,
  expect(text).toContain("Gamma line 4"); // and what's left of the chapter on page 4,
  expect(text).not.toContain("Gamma line 6"); // up to where Two starts
  // Play goes on with the next chapter.
  await page.locator("#tts-play").click();
  await expect.poll(async () => (await spoken(page)).map((s) => s.text).join(" ")).toContain("Delta line 1");
});

test("a PDF without contents doesn't offer the end of the chapter", async ({ page }) => {
  await fakeSpeech(page);
  await openPdf(page, { pages: BOOK.pages });
  await page.locator("#tts-btn").click();
  await expect(page.locator('#tts-sleep option[value="chapter"]')).toBeDisabled();
});

test("Space pauses reading aloud without turning the page", async ({ page }) => {
  await fakeSpeech(page);
  await openPdf(page, { pages: BOOK.pages.map((_, i) => lines(`Page${i}`, 12)) });
  await page.locator("#tts-btn").click();
  const play = page.locator("#tts-play");
  await expect(play).toHaveAttribute("aria-label", "Pause");
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  await page.keyboard.press("Space");
  await expect(play).toHaveAttribute("aria-label", "Read aloud");
  await page.waitForTimeout(300);
  await expect(position(page)).toHaveText("Page 1 of 6");
});

test("reading aloud uses the PDF's language when the library has none", async ({ page }) => {
  await fakeSpeech(page);
  await page.route("**/read-pdf?*", async (r) => {
    const res = await r.fetch();
    await r.fulfill({ response: res, body: (await res.text()).replace(/ data-lang="[^"]*"/, "") });
  });
  await openPdf(page, { ...BOOK, lang: "fr-FR" });
  await page.locator("#tts-btn").click();
  await expect.poll(async () => (await spoken(page))[0]?.lang).toBe("fr-FR");
});

test("reading aloud uses the library's language for the book", async ({ page }) => {
  await fakeSpeech(page);
  await openPdf(page, { ...BOOK, lang: "fr-FR" });
  const lang = await page.locator("body").getAttribute("data-lang");
  test.skip(!lang, "the test book has no language");
  await page.locator("#tts-btn").click();
  await expect.poll(async () => (await spoken(page))[0]?.lang).toBe(await page.evaluate((l) => Intl.getCanonicalLocales(l!)[0], lang));
});

/** A sentence over the end of page 1, and a voice held in it. */
const ACROSS: MadePdf = {
  pages: [
    ["The first sentence is here.", "This sentence begins on the first page and it goes"],
    ["on over the second page until it ends right there.", "The third sentence is here."],
    ["The fourth sentence is here."],
  ],
};
const hold = (page: Page) => page.addInitScript(() => ((window as unknown as { __hold: boolean }).__hold = true));
const finish = (page: Page) => page.evaluate(() => (window as unknown as { __finish: () => void }).__finish());
const sayTo = (page: Page, part: number) => page.evaluate((p) => (window as unknown as { __sayTo: (n: number) => void }).__sayTo(p), part);
const lastSaid = async (page: Page) => (await spoken(page)).at(-1)?.text ?? "";

test("a sentence that runs onto the next page turns it when the voice gets there", async ({ page }) => {
  await fakeSpeech(page);
  await hold(page);
  await openPdf(page, ACROSS);
  await page.locator("#tts-btn").click();
  await expect.poll(() => lastSaid(page)).toContain("first sentence");
  await finish(page);
  await expect.poll(() => lastSaid(page)).toMatch(/This sentence begins.*right there/);
  await sayTo(page, 0.4);
  await page.waitForTimeout(400);
  await expect(position(page)).toHaveText("Page 1 of 3");
  await sayTo(page, 0.6);
  await expect(position(page)).toHaveText("Page 2 of 3");
  await expect(page.locator(".pdf-tts div").first()).toBeInViewport();
  // Back to the sentence before, on page 1, and on again.
  await page.locator("#tts-back").click();
  await expect.poll(() => lastSaid(page)).toContain("first sentence");
  await expect(position(page)).toHaveText("Page 1 of 3");
  await finish(page);
  await expect.poll(() => lastSaid(page)).toContain("This sentence begins");
  await sayTo(page, 0.6);
  await expect(position(page)).toHaveText("Page 2 of 3");
  // The rest of page 2 is read, not passed over.
  await finish(page);
  await expect.poll(() => lastSaid(page)).toContain("third sentence");
  await expect(position(page)).toHaveText("Page 2 of 3");
  await finish(page);
  await expect.poll(() => lastSaid(page)).toContain("fourth sentence");
  await expect(position(page)).toHaveText("Page 3 of 3");
});

// ---- the scrolling layout ----------------------------------------------------

const MANY: MadePdf = {
  pages: Array.from({ length: 300 }, (_, i) => lines(`Page${i + 1}`)),
  outline: [
    { title: "Start", page: 2, top: 50 },
    { title: "Middle", page: 150, top: 350 },
  ],
};

/** Opens a PDF in the scrolling layout, chosen on an earlier visit. */
async function openScrolling(page: Page, pdf: MadePdf): Promise<void> {
  await page.addInitScript(() => {
    if (!localStorage.getItem("cf-reader-settings")) localStorage.setItem("cf-reader-settings", JSON.stringify({ pdfFlow: "scrolled", pdfZoom: "width" }));
  });
  await openPdf(page, pdf);
}
const scrollBy = (page: Page, by: number) => page.locator("#pdf-container").evaluate((c, y) => c.scrollBy({ top: y, behavior: "instant" }), by);
/** The pages with a picture, by number. */
const drawnPages = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>(".pdf-strip .pdf-page")].filter((p) => (p.querySelector("canvas")?.width ?? 300) !== 300).map((p) => Number(p.dataset.page)).sort((a, b) => a - b),
  );
/** How far down a page the window's top is, as a fraction of the page. */
const downPage = (page: Page, n: number) =>
  page.evaluate((num) => {
    const r = document.querySelector(`.pdf-page[data-page="${num}"]`)?.getBoundingClientRect();
    return r ? -r.top / r.height : NaN;
  }, n);

test("scrolling: the page on screen follows, is saved once it stops, and opens there again", async ({ page }) => {
  await openScrolling(page, MANY);
  const saves: unknown[] = [];
  page.on("request", (r) => {
    if (r.url().includes("/api/me/progress/") && r.method() !== "GET") saves.push(r.postDataJSON());
  });
  const h = (await page.locator('.pdf-page[data-page="1"]').boundingBox())!.height;
  for (let i = 0; i < 30; i++) {
    await scrollBy(page, h / 10);
    await page.waitForTimeout(16);
  }
  await expect(position(page)).toHaveText("Page 4 of 300");
  await expect.poll(() => saves.length).toBe(1); // not one for each scroll event
  expect(JSON.stringify(saves[0])).toContain('"4"');
  await expect(chapterTitle(page)).toHaveText("Start · 3 of 148");
  await page.reload();
  await expect(position(page)).toHaveText("Page 4 of 300");
  await expect.poll(() => scrollTop(page)).toBeGreaterThan(2 * h);
});

test("scrolling: contents go to the place on the page, and Back returns", async ({ page }) => {
  await openScrolling(page, MANY);
  await scrollBy(page, 300);
  const before = await scrollTop(page);
  await page.locator("#toc-btn").click();
  await page.locator("#toc-list a", { hasText: "Middle" }).click();
  await expect(position(page)).toHaveText("Page 150 of 300");
  const box = (await page.locator('.pdf-page[data-page="150"]').boundingBox())!;
  const y = box.y + (350 / H) * box.height;
  expect(y).toBeGreaterThan(0);
  expect(y).toBeLessThan(200);
  await expect(page.locator('.pdf-page[data-page="150"] .textLayer')).toContainText("Page150 line 1");
  await page.goBack();
  await expect(position(page)).toHaveText("Page 1 of 300");
  await expect.poll(async () => Math.abs((await scrollTop(page)) - before)).toBeLessThan(3);
});

test("scrolling: switching layouts keeps the place, and turns off what is for pairs of pages", async ({ page }) => {
  await openPdf(page, MANY);
  await page.locator("#next-btn").click();
  await page.locator("#next-btn").click();
  await expect(position(page)).toHaveText("Page 3 of 300");
  await page.locator("#settings-btn").click();
  await page.locator('[data-setting="pdfFlow"][data-value="scrolled"]').click();
  await expect(page.locator(".pdf-strip")).toBeVisible();
  await expect(position(page)).toHaveText("Page 3 of 300");
  await expect(page.locator('[data-setting="pdfZoom"][data-value="width"]')).toHaveAttribute("aria-pressed", "true");
  for (const s of ["pdfDual", "pdfCover", "pdfRtl"]) await expect(page.locator(`[data-setting="${s}"]`)).toBeDisabled();
  await expect.poll(() => downPage(page, 3)).toBeCloseTo(0, 2);
  // Fit page in the strip, then on to a place in the middle of a page.
  await page.locator('[data-setting="pdfZoom"][data-value="page"]').click();
  await expect.poll(async () => (await page.locator('.pdf-page[data-page="3"]').boundingBox())!.height).toBeLessThan(901);
  await page.locator('[data-setting="pdfZoom"][data-value="width"]').click();
  await scrollBy(page, 1100);
  await expect(position(page)).toHaveText("Page 4 of 300");
  await page.locator('[data-setting="pdfFlow"][data-value="paginated"]').click();
  await expect(page.locator(".pdf-spread .pdf-page")).toHaveCount(1);
  await expect(position(page)).toHaveText("Page 4 of 300");
  await expect(page.locator('[data-setting="pdfZoom"][data-value="page"]')).toHaveAttribute("aria-pressed", "true");
  await expect(page.locator('[data-setting="pdfDual"]')).toBeEnabled();
});

test("scrolling: only the pages near the window are drawn, and far ones are dropped", async ({ page }) => {
  await openScrolling(page, MANY);
  await expect.poll(() => drawnPages(page)).toEqual([1, 2]);
  await page.keyboard.press("End");
  await expect(position(page)).toHaveText("Page 300 of 300");
  await expect.poll(() => drawnPages(page)).toContain(300);
  expect(Math.min(...(await drawnPages(page)))).toBeGreaterThan(290);
  await expect(page.locator(".pdf-strip .pdf-page")).not.toHaveCount(0);
  expect(await page.locator(".pdf-strip .pdf-page").count()).toBeLessThan(8);
  // Thrown back over the whole book: the pages passed are left alone.
  await page.evaluate(() => {
    const w = window as unknown as { __seen: Set<string> };
    w.__seen = new Set();
    new MutationObserver(() => {
      for (const p of document.querySelectorAll<HTMLElement>(".pdf-strip .pdf-page[data-page]")) w.__seen.add(p.dataset.page!);
    }).observe(document.querySelector(".pdf-strip")!, { childList: true, subtree: true });
  });
  for (let i = 0; i < 60; i++) {
    await scrollBy(page, -4500);
    await page.waitForTimeout(16);
  }
  await expect.poll(async () => (await drawnPages(page)).length).toBeGreaterThan(1);
  expect(Math.max(...(await drawnPages(page)))).toBeLessThan(10);
  const seen = await page.evaluate(() => (window as unknown as { __seen: Set<string> }).__seen.size);
  expect(seen).toBeLessThan(30);
});

test("scrolling: pages of other sizes don't move what's on screen", async ({ page }) => {
  const sizes = Object.fromEntries(Array.from({ length: 40 }, (_, i) => [i + 1, i % 3 ? [W, H] : i % 2 ? [W, 400] : [1224, 792]])) as Record<number, [number, number]>;
  await openScrolling(page, { pages: MANY.pages.slice(0, 40), sizes });
  await page.locator("#scrubber").evaluate((s: HTMLInputElement) => {
    s.value = "500";
    s.dispatchEvent(new Event("input", { bubbles: true }));
    s.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await expect(position(page)).toContainText("Page 2");
  // Up a little at a time: each step moves the page on screen by just that much.
  for (let i = 0; i < 40; i++) {
    const moved = await page.evaluate(async () => {
      const c = document.getElementById("pdf-container")!;
      const el = document.elementFromPoint(350, 450)!.closest<HTMLElement>(".pdf-page");
      const before = el?.getBoundingClientRect().top ?? 0;
      c.scrollBy({ top: -150, behavior: "instant" });
      await new Promise((r) => setTimeout(r, 120));
      return el?.isConnected && el.dataset.page ? el.getBoundingClientRect().top - before : 150;
    });
    expect(Math.abs(moved - 150)).toBeLessThan(2);
  }
  // No page is wider than the window.
  expect(await page.evaluate(() => { const c = document.getElementById("pdf-container")!; return c.scrollWidth - c.clientWidth; })).toBe(0);
});

test("scrolling: the wheel, keys and taps scroll and never turn", async ({ page }) => {
  await openScrolling(page, MANY);
  const bars = () => page.evaluate(() => !document.body.classList.contains("bars-hidden"));
  expect(await bars()).toBe(true);
  await page.mouse.move(350, 400);
  await page.mouse.wheel(0, 120);
  await expect.poll(() => scrollTop(page)).toBe(120);
  await expect.poll(bars).toBe(false);
  for (const x of [40, 660]) {
    const was = await bars();
    await page.mouse.click(x, 450);
    await expect.poll(bars).toBe(!was);
  }
  expect(await scrollTop(page)).toBe(120);
  await page.keyboard.press("Space");
  await expect.poll(() => scrollTop(page)).toBe(120 + 810);
  await page.keyboard.press("ArrowDown");
  await expect.poll(() => scrollTop(page)).toBe(120 + 870);
  await page.keyboard.press("Shift+Space");
  await expect.poll(() => scrollTop(page)).toBe(120 + 60);
  await page.keyboard.press("ArrowRight");
  await expect.poll(() => downPage(page, 2)).toBeCloseTo(0, 2);
  await page.keyboard.press("ArrowRight");
  await expect(position(page)).toHaveText("Page 3 of 300");
  await page.keyboard.press("ArrowLeft");
  await expect(position(page)).toHaveText("Page 2 of 300");
  await expect.poll(() => downPage(page, 2)).toBeCloseTo(0, 2);
});

test("scrolling: zooming keeps the point under the pointer", async ({ page }) => {
  await openScrolling(page, MANY);
  await scrollBy(page, 5000);
  await expect(position(page)).toHaveText("Page 6 of 300");
  await expect(page.locator('.pdf-page[data-page="7"] .textLayer')).toContainText("line 1");
  const under = () =>
    page.evaluate(() => {
      const el = document.elementFromPoint(200, 600)!.closest<HTMLElement>(".pdf-page")!;
      const r = el.getBoundingClientRect();
      return { page: el.dataset.page, x: (200 - r.left) / r.width, y: (600 - r.top) / r.height, w: r.width };
    });
  const before = await under();
  await page.mouse.move(200, 600);
  await page.keyboard.down("Control");
  for (let i = 0; i < 8; i++) await page.mouse.wheel(0, -50);
  await page.keyboard.up("Control");
  await expect.poll(async () => (await under()).w).toBeGreaterThan(before.w * 3);
  const after = await under();
  expect(after.page).toBe(before.page);
  expect(after.x).toBeCloseTo(before.x, 2);
  expect(after.y).toBeCloseTo(before.y, 2);
  // Sharp once it stops: the part on screen is drawn over the stretched page.
  await expect(page.locator(`.pdf-page[data-page="${before.page}"] .pdf-detail`)).toHaveCount(1);
  await page.keyboard.press("0");
  await expect.poll(async () => (await under()).w).toBeCloseTo(before.w, 0);
});

test("scrolling: a search match is gone to and highlighted, and highlights are drawn on every page near", async ({ page }) => {
  await openScrolling(page, { pages: MANY.pages.slice(0, 60) });
  await page.locator("#search-btn").click();
  await page.locator("#search-input").fill("Page42 line 9");
  await page.keyboard.press("Enter");
  await page.locator("#search-results a").first().click();
  await expect(position(page)).toContainText(/Page 4[23]/);
  const mark = page.locator('.pdf-page[data-page="42"] .pdf-search-hit div').first();
  await expect(mark).toBeInViewport();
  await page.keyboard.press("Escape");
  // Off to the end and back: the page is made again, with the highlight.
  await page.locator("body").evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  const at = await scrollTop(page);
  await scrollBy(page, 9000);
  await expect(page.locator('.pdf-page[data-page="42"]')).toHaveCount(0);
  await page.locator("#pdf-container").evaluate((c, y) => (c.scrollTop = y), at);
  await expect(mark).toBeInViewport();
});

test("scrolling: a selection can be highlighted, and tapped again", async ({ page }) => {
  await openScrolling(page, { pages: MANY.pages.slice(0, 20) });
  await scrollBy(page, 2000);
  await expect(position(page)).toHaveText("Page 3 of 20");
  const line = page.locator('.pdf-page[data-page="3"] .textLayer span', { hasText: "line 6" });
  await line.dblclick({ position: { x: 12, y: 8 } }); // on a word
  await page.locator("#annot-tools .hl-color").first().click();
  const mark = page.locator('.pdf-page[data-page="3"] .pdf-marks div');
  await expect(mark).toHaveCount(1);
  await page.waitForTimeout(400); // not a double click, and past the redraw once it's saved
  const box = (await mark.boundingBox())!;
  await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
  await page.locator("#annot-delete").click();
  await expect(mark).toHaveCount(0);
});

test("scrolling: reading aloud scrolls on from page to page", async ({ page }) => {
  await fakeSpeech(page);
  await openScrolling(page, { pages: MANY.pages.slice(0, 20) });
  await scrollBy(page, 420);
  await page.waitForTimeout(300);
  await page.locator("#tts-btn").click();
  await expect.poll(async () => (await spoken(page)).length).toBeGreaterThan(0);
  expect((await spoken(page))[0]!.text).toMatch(/Page1 line [67]/); // the first on screen, not the page's
  await expect(position(page)).toHaveText("Page 3 of 20", { timeout: 15_000 });
  await expect(page.locator(".pdf-tts div").first()).toBeInViewport();
  await page.locator("#tts-play").click();
  const said = (await spoken(page)).map((s) => s.text);
  expect(new Set(said).size).toBe(said.length); // each sentence once
  // (Line 1 looks like a running header, the same on every page.)
  for (let i = 2; i <= 10; i++) expect(said.join(" ")).toContain(`Page2 line ${i} is`);
});

test("scrolling: a link inside the document goes to its page, and Back returns", async ({ page }) => {
  await openScrolling(page, { ...MANY, links: [{ from: 1, to: 30 }] });
  await page.locator('.pdf-page[data-page="1"] .pdf-links a').click();
  await expect(position(page)).toHaveText("Page 30 of 300");
  await page.goBack();
  await expect(position(page)).toHaveText("Page 1 of 300");
});

for (const flow of ["pages", "scrolling"]) {
  test(`${flow}: Look up offers the selected word, and searches the book for it`, async ({ page }) => {
    await (flow === "pages" ? openPdf : openScrolling)(page, { pages: MANY.pages.slice(0, 20) });
    const line = page.locator('.pdf-page[data-page="1"] .textLayer span').first();
    await line.dblclick({ position: { x: 12, y: 8 } }); // on a word
    const word = await page.evaluate(() => getSelection()!.toString().trim());
    expect(word).not.toBe("");
    await page.getByRole("button", { name: "Look up" }).click();
    const dictionary = page.getByRole("link", { name: "Dictionary" });
    await page.waitForTimeout(500); // the selection is offered again after a press: the links stay
    await expect(dictionary).toHaveAttribute("href", new RegExp(`search=${word}$`));
    await page.getByRole("button", { name: "In this book", exact: true }).click();
    await expect(page.locator("#search-input")).toHaveValue(word);
    await expect(page.locator("#search-results li").first()).toBeVisible();
  });
}

test("scrolling: a sentence that runs onto the next page is scrolled to as the voice gets there", async ({ page }) => {
  await fakeSpeech(page);
  await hold(page);
  await openScrolling(page, ACROSS);
  await page.locator("#tts-btn").click();
  await expect.poll(() => lastSaid(page)).toContain("first sentence");
  await finish(page);
  await expect.poll(() => lastSaid(page)).toContain("This sentence begins");
  const tail = page.locator('.pdf-page[data-page="2"] .pdf-tts div').first();
  await sayTo(page, 0.4);
  await page.waitForTimeout(500);
  await expect(tail).not.toBeInViewport();
  await sayTo(page, 0.6);
  await expect(tail).toBeInViewport();
});
