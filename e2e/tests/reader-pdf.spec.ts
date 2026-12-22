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
}

const W = 612;
const H = 792;

function makePdf({ pages, outline = [], lang }: MadePdf): Buffer {
  const objects = new Map<number, string>();
  const pageId = (n: number) => 10 + n * 2; // its contents are the next id
  const outlineId = (i: number) => 1000 + i;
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
    const text = lines.map((l, n) => `BT /F1 14 Tf 72 ${H - 72 - n * 60} Td (${l}) Tj ET`).join("\n");
    objects.set(id, `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 ${W} ${H}] /Resources << /Font << /F1 3 0 R >> >> /Contents ${id + 1} 0 R >>`);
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

/** The browser's voices, silent: each sentence is noted in window.__spoken and takes a moment. */
async function fakeSpeech(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const w = window as unknown as { __spoken: { text: string; lang: string }[] };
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
