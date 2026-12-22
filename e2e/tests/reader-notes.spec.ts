import { createRequire } from "node:module";
import { test, expect, type Page } from "@playwright/test";
import { isItsNote, leadingMarker, markerOf, refKind, type RefFacts, type TargetFacts } from "../../web/footnote-ref";
import { worthZooming } from "../../web/zoom-marks";
import { EPUB_TITLE, heldSpeech, uuidOf } from "./helpers";

// Footnote popovers, the way back after a link, and the zoom viewer, on books made here.

const JSZip = createRequire(import.meta.url)("../../static/vendor/jszip@3.10.2/dist/jszip.min.js");
const ONE_PAGE = { width: 600, height: 800 };

/** An EPUB of these chapters (each a body's markup), with other files beside them. */
async function makeEpub(chapters: string[], files: Record<string, string> = {}): Promise<Buffer> {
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
    `<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="i"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="i">x</dc:identifier><dc:title>Notes</dc:title><dc:language>en</dc:language></metadata><manifest><item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>${items}</manifest><spine>${refs}</spine></package>`,
  );
  const page = (body: string): string =>
    `<?xml version="1.0"?><html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>x</title><style>aside { display: none }</style></head><body>${body}</body></html>`;
  zip.file("nav.xhtml", page(`<nav epub:type="toc"><ol><li><a href="c0.xhtml">One</a></li></ol></nav>`));
  chapters.forEach((body, i) => zip.file(`c${i}.xhtml`, page(body)));
  for (const [name, text] of Object.entries(files)) zip.file(name, text);
  return zip.generateAsync({ type: "nodebuffer" });
}

async function openEpub(page: Page, epub: Buffer, query = "&preview=1"): Promise<void> {
  const uuid = await uuidOf(page, EPUB_TITLE);
  // Outside a preview the reader saves its place: not here, where the book isn't the library's.
  await page.route("**/api/me/**", (r) => (r.request().method() === "GET" ? r.continue() : r.abort()));
  // And it starts at the beginning, wherever a test before this one left the real book.
  await page.route("**/api/me/progress/**", (r) => (r.request().method() === "GET" ? r.fulfill({ status: 204 }) : r.abort()));
  await page.route("**/download/*/epub", (r) => r.fulfill({ body: epub, contentType: "application/epub+zip" }));
  await page.goto(`/read?uuid=${encodeURIComponent(uuid)}${query}`);
  await expect(page.frameLocator("iframe").first().locator("body > *").first()).toBeAttached({ timeout: 15_000 });
  await expect(page.locator("#progress-label")).toContainText(/\d/); // settled: pages counted
}

/** The numbered paragraphs (#p1…) with any of their text on screen, over all chapters. */
const onScreen = (page: Page): Promise<string[]> =>
  page.evaluate(() => {
    const box = document.getElementById("reader-container")!.getBoundingClientRect();
    const out: string[] = [];
    for (const f of document.querySelectorAll<HTMLIFrameElement>("#reader-container iframe")) {
      const at = f.getBoundingClientRect();
      for (const p of f.contentDocument!.querySelectorAll("[id]")) {
        const seen = [...p.getClientRects()].some((r) => {
          const x = at.left + r.left + r.width / 2;
          const y = at.top + r.top + r.height / 2;
          return r.width > 0 && x > box.left && x < box.right && y > box.top && y < box.bottom;
        });
        if (seen) out.push(p.id);
      }
    }
    return out;
  });
const link = (page: Page, id: string) => page.locator("iframe").first().contentFrame().locator(`#${id}`);
const note = (page: Page) => page.getByRole("dialog", { name: /^Note/ });
const goBack = (page: Page) => page.getByRole("button", { name: "Go back", exact: true });

const words = "The quick brown fox jumps over the lazy dog while everybody considers something else entirely. ";
const para = (n: number, extra = ""): string => `<p id="p${n}">${n}: ${extra}${words.repeat(4)}</p>`;
const paras = (from: number, to: number): string => Array.from({ length: to - from + 1 }, (_, i) => para(from + i)).join("");

const BOOK = [
  paras(1, 8) +
    `<p id="refs">Said so<a id="r1" epub:type="noteref" href="#n1">1</a>, plainly<sup><a id="r2" href="c2.xhtml#n2">2</a></sup>, hidden<a id="r3" epub:type="noteref" href="#n3">3</a>; see <a id="cross" href="c1.xhtml#p31">chapter two</a> and <a id="num" href="c1.xhtml#p31">31</a>.</p>` +
    paras(9, 12) +
    `<p id="n1"><a href="#r1">1</a>. The <em>first</em> note.</p><aside id="n3" epub:type="footnote"><p>3 A note only for popovers.</p></aside>`,
  paras(21, 40),
  `<h2>Notes</h2><p class="fn"><a id="n0"></a><a href="c0.xhtml#p1">1</a> Another.</p><p class="fn"><a id="n2"></a><a href="c0.xhtml#r2">2</a> The second note, <a href="c1.xhtml#p31">with a link</a>.</p><p>It goes on.</p><p class="fn"><a id="n4"></a><a href="c0.xhtml#p2">3</a> The next one.</p>` +
    paras(50, 60),
];

/** Turns pages until the paragraph with the references is on screen. */
async function toRefs(page: Page): Promise<void> {
  for (let i = 0; i < 20 && !(await onScreen(page)).includes("cross"); i++) {
    await page.locator("#next-btn").click();
    await page.waitForTimeout(150);
  }
  expect(await onScreen(page)).toContain("cross");
}

for (const [how, query] of [["a preview", "&preview=1"], ["with history", ""]] as const) {
  test(`a note opens by its marker; Go to note, then Go back, returns to the same page (${how})`, async ({ page }) => {
    await page.setViewportSize(ONE_PAGE);
    await openEpub(page, await makeEpub(BOOK), query);
    await toRefs(page);
    const before = await onScreen(page);

    await link(page, "r1").click();
    await expect(note(page)).toHaveAccessibleName("Note 1");
    await expect(note(page).locator(".r-note-text")).toHaveText("The first note.");
    await expect(note(page).locator("em")).toHaveText("first");
    expect(await onScreen(page)).toEqual(before);
    // A tap beside it closes it, and does nothing else.
    await page.mouse.click(580, 400);
    await expect(note(page)).toBeHidden();
    await page.waitForTimeout(300);
    expect(await onScreen(page)).toEqual(before);

    // In another file, by its looks alone, with the paragraph it goes on with.
    await link(page, "r2").click();
    await expect(note(page).locator(".r-note-text p")).toHaveText(["The second note, with a link.", "It goes on."]);
    await note(page).getByRole("button", { name: "Go to note" }).click();
    await expect(note(page)).toBeHidden();
    await expect.poll(() => onScreen(page)).toContain("p50");
    await expect(goBack(page)).toBeVisible();
    await goBack(page).click();
    await expect.poll(() => onScreen(page)).toEqual(before);
    await expect(goBack(page)).toBeHidden();
    if (!query) expect(await page.evaluate(() => (history.state as { depth: number }).depth)).toBe(0);

    // One the book hides has nowhere to go to.
    await link(page, "r3").click();
    await expect(note(page).locator(".r-note-text")).toHaveText("A note only for popovers.");
    await expect(note(page).getByRole("button", { name: "Go to note" })).toBeHidden();
    await page.keyboard.press("Escape");
    await expect(note(page)).toBeHidden();
    await expect(page.locator("body")).not.toHaveClass(/bars-hidden/); // Escape was the note's
  });
}

test("a cross reference jumps, and Go back leaves once the reader has read on", async ({ page }) => {
  await page.setViewportSize(ONE_PAGE);
  await openEpub(page, await makeEpub(BOOK), "");
  await toRefs(page);
  const before = await onScreen(page);
  for (const id of ["cross", "num"]) {
    await link(page, id).click();
    await expect.poll(() => onScreen(page)).toContain("p31");
    await expect(note(page)).toBeHidden();
    await expect(goBack(page)).toBeVisible();
    await page.goBack(); // the browser's own
    await expect.poll(() => onScreen(page)).toEqual(before);
    await expect(goBack(page)).toBeHidden();
  }
  await link(page, "cross").click();
  await expect.poll(() => onScreen(page)).toContain("p31");
  for (let i = 0; i < 3; i++) {
    await expect(goBack(page)).toBeVisible();
    const at = await page.locator("#progress-label").innerText();
    await page.locator("#next-btn").click();
    await expect(page.locator("#progress-label")).not.toHaveText(at);
  }
  await expect(goBack(page)).toBeHidden();
});

test("notes work from the keyboard, and the arrows still turn the page", async ({ page }) => {
  await page.setViewportSize(ONE_PAGE);
  await openEpub(page, await makeEpub(BOOK));
  await toRefs(page);
  await link(page, "r1").focus();
  await page.keyboard.press("Enter");
  await expect(note(page)).toBeVisible();
  await expect(note(page).locator(".r-note-text")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(note(page)).toBeHidden();
  await expect(link(page, "r1")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(note(page)).toBeVisible();
  const before = await onScreen(page);
  await page.keyboard.press("ArrowRight");
  await expect(note(page)).toBeHidden();
  await expect.poll(() => onScreen(page)).not.toEqual(before);
});

test("two pages to a screen: Go back shows the same two, in a chapter that started on the right one", async ({ page }) => {
  await page.setViewportSize({ width: 1400, height: 800 });
  await openEpub(page, await makeEpub([para(80), ...BOOK.map((c) => c.replaceAll("c2.xhtml", "c3.xhtml").replaceAll("c1.xhtml", "c2.xhtml"))]));
  await expect.poll(() => onScreen(page)).toContain("p1");
  await toRefs(page);
  const before = await onScreen(page);
  await page.locator("iframe").nth(1).contentFrame().locator("#cross").click();
  await expect.poll(() => onScreen(page)).toContain("p31");
  await goBack(page).click();
  await expect.poll(() => onScreen(page)).toEqual(before);
  await page.locator("#prev-btn").click();
  await expect.poll(() => onScreen(page)).toEqual(expect.arrayContaining(["p80", "p1"]));
});

test("scrolling: Go back returns to the same scroll offset", async ({ page }) => {
  await page.addInitScript(() => localStorage.setItem("cf-reader-settings", JSON.stringify({ flow: "scrolled" })));
  await page.setViewportSize(ONE_PAGE);
  await openEpub(page, await makeEpub(BOOK));
  const top = () => page.locator(".epub-container").evaluate((e) => e.scrollTop);
  await link(page, "r1").scrollIntoViewIfNeeded();
  await page.waitForTimeout(400);
  const before = await top();
  expect(before).toBeGreaterThan(100);
  await link(page, "cross").click();
  await expect.poll(() => onScreen(page)).toContain("p31");
  await goBack(page).click();
  await expect.poll(top).toBe(before);
});

for (const [how, query, flow] of [["a preview", "&preview=1", "paginated"], ["with history", "", "paginated"], ["scrolling", "&preview=1", "scrolled"]] as const) {
  test(`read aloud: Go to note reads only the note, and Go back carries on where it was (${how})`, async ({ page }) => {
    await heldSpeech(page);
    if (flow === "scrolled") await page.addInitScript(() => localStorage.setItem("cf-reader-settings", JSON.stringify({ flow: "scrolled" })));
    await page.setViewportSize(ONE_PAGE);
    const text = (n: number) => `<p id="p${n}">Before ${n} comes first here, said at some length. The middle of ${n} is the second sentence of it. After ${n} comes the last of the three.</p>`;
    const many = (a: number, b: number) => Array.from({ length: b - a + 1 }, (_, i) => text(a + i)).join("");
    await openEpub(
      page,
      await makeEpub([
        `<p id="p1">The opening sentence is a long enough one to stand alone here.</p><p id="p2">This one has a note<a id="r1" epub:type="noteref" href="c1.xhtml#n1">1</a> in it and is long enough too.</p>` + many(3, 30),
        many(41, 60) + `<aside id="n1" style="display: block" epub:type="footnote"><p>The note itself is this one sentence, and it is long enough.</p></aside><p id="p99">The paragraph after the note is not to be read out loud at all.</p>`,
      ]),
      query,
    );
    await page.waitForTimeout(1000); // the opening relayout
    const said = () => page.evaluate(() => (window as unknown as { said: string[] }).said);
    const last = async () => (await said()).at(-1) ?? "";
    const finish = () => page.evaluate(() => (window as unknown as { finish: () => void }).finish());
    const play = page.locator("#tts-play");
    const toNote = async () => {
      await link(page, "r1").click();
      await note(page).getByRole("button", { name: "Go to note" }).click();
    };
    await page.locator("#tts-btn").evaluate((b: HTMLElement) => b.click());
    await expect.poll(last).toContain("opening sentence");
    await finish();
    await expect.poll(last).toContain("has a note"); // the second on the page, not its top

    // Back once the note has been read: it had stopped, and goes on.
    await toNote();
    await expect.poll(last).toContain("The note itself");
    await expect.poll(() => onScreen(page)).toContain("n1");
    await finish();
    await expect(play).toHaveAttribute("aria-label", "Read aloud");
    await page.waitForTimeout(300);
    expect(await last()).toContain("The note itself");
    await goBack(page).click();
    await expect.poll(last).toContain("has a note");
    await expect.poll(() => onScreen(page)).toContain("p2");
    await expect(play).toHaveAttribute("aria-label", "Pause");

    // Back in the middle of the note.
    await toNote();
    await expect.poll(last).toContain("The note itself");
    await goBack(page).click();
    await expect.poll(last).toContain("has a note");
    await expect.poll(() => onScreen(page)).toContain("p2");
    await finish();
    await expect.poll(last).toContain("Before 3"); // and on through the chapter

    // Paused by hand at the note: back, but still paused.
    await toNote();
    await expect.poll(last).toContain("The note itself");
    await play.evaluate((b: HTMLElement) => b.click());
    const count = (await said()).length;
    await goBack(page).click();
    await expect.poll(() => onScreen(page)).toContain("p2");
    await page.waitForTimeout(500);
    expect((await said()).length).toBe(count);
    await play.evaluate((b: HTMLElement) => b.click());
    await expect.poll(last).toContain("Before 3");

    // Closed at the note: only the page goes back.
    await toNote();
    await expect.poll(last).toContain("The note itself");
    await page.locator("#tts-close").evaluate((b: HTMLElement) => b.click());
    const closed = (await said()).length;
    await goBack(page).click();
    await expect.poll(() => onScreen(page)).toContain("p2");
    await page.waitForTimeout(500);
    expect((await said()).length).toBe(closed);
  });
}

test("a hostile note is only text", async ({ page }) => {
  await page.setViewportSize(ONE_PAGE);
  const asked: string[] = [];
  await page.route("http://elsewhere.test/**", (r) => (asked.push(r.request().url()), r.abort()));
  await page.addInitScript(() => ((window as unknown as { pwned: number }).pwned = 0));
  await openEpub(
    page,
    await makeEpub([
      `<p id="p1">Text<a id="r1" epub:type="noteref" href="#n1">1</a></p><div id="n1" epub:type="footnote" onclick="parent.pwned=1"><p style="position:fixed" class="r-note-go">Safe <b id="x">words</b><img src="x" onerror="parent.pwned=1" alt="&lt;img src=x onerror=pwned=1&gt;"/><img src="http://elsewhere.test/a.png"/><script>parent.pwned=1; top.pwned=1</script><svg xmlns="http://www.w3.org/2000/svg" onload="parent.pwned=1"><text>drawn</text></svg><a href="javascript:pwned=1">press</a> &lt;script&gt;pwned=1&lt;/script&gt;</p></div>`,
    ]),
  );
  await link(page, "r1").click();
  const text = note(page).locator(".r-note-text");
  await expect(text).toHaveText("Safe words<img src=x onerror=pwned=1>press <script>pwned=1</script>");
  await expect(text.locator("img, script, svg, [style], [onclick], [id], a")).toHaveCount(0);
  await expect(text.locator("p")).toHaveCount(1);
  await expect(text.locator("p")).not.toHaveClass(/./);
  await text.getByRole("button", { name: "press" }).click(); // goes nowhere
  await page.waitForTimeout(300);
  expect(await page.evaluate(() => (window as unknown as { pwned: number }).pwned)).toBe(0);
  expect(page.url()).toContain("/read?");
  expect(asked).toEqual([]);
});

// ---- zoom ------------------------------------------------------------------

const svg = (w: number, h: number): string => `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}"><rect width="100%" height="100%" fill="teal"/><circle cx="50" cy="50" r="40" fill="gold"/></svg>`;
const FILES = { "big.svg": svg(1600, 1200), "small.svg": svg(24, 24) };
const PICTURES = [
  `<p id="p1">Before<img id="icon" src="small.svg" alt=""/></p><p><img id="big" src="big.svg" alt="A map" style="width: 400px"/></p><p><a href="c1.xhtml"><img id="linked" src="big.svg" alt="Linked" style="width: 300px"/></a></p>`,
  `<p id="p2">Two</p><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="300" height="225" viewBox="0 0 1600 1200"><image id="plate" width="1600" height="1200" xlink:href="big.svg"/></svg><pre id="code">${"const wide = 1; ".repeat(20)}\nsecond</pre>`,
];
const viewer = (page: Page) => page.locator("#zoom-viewer");
const zoomLabel = async (page: Page): Promise<number> => parseInt(await page.locator("#zoom-viewer-zoom").innerText(), 10);

test("pictures open in the viewer, from the button, a tap and the keyboard", async ({ page }, info) => {
  await page.setViewportSize(ONE_PAGE);
  await openEpub(page, await makeEpub(PICTURES, FILES));
  const button = page.getByRole("button", { name: "Zoom picture: A map" });
  await expect(button).toBeVisible();
  await expect(page.getByRole("button", { name: /^Zoom picture/ }).and(page.locator('[tabindex="0"]'))).toHaveCount(2); // not the icon
  // On the picture's corner, touch-sized, and nothing added to the chapter.
  const [b, pic] = [(await button.boundingBox())!, (await link(page, "big").boundingBox())!];
  expect(b.width).toBeGreaterThanOrEqual(40);
  expect(b.height).toBeGreaterThanOrEqual(40);
  expect(Math.abs(b.x + b.width - (pic.x + pic.width))).toBeLessThan(2);
  expect(Math.abs(b.y - pic.y)).toBeLessThan(2);
  await expect(page.locator("iframe").first().contentFrame().locator("button")).toHaveCount(0);
  await page.screenshot({ path: info.outputPath("buttons.png") });

  await button.click();
  await expect(viewer(page)).toHaveAccessibleName("Picture");
  const shown = page.locator("#zoom-viewer-picture");
  await expect(shown).toBeVisible();
  expect(await shown.getAttribute("src")).toMatch(/^blob:/);
  // All of it, then closer, then all of it again.
  const box = (await shown.boundingBox())!;
  expect(box.width).toBeCloseTo(600, 0);
  const fit = await zoomLabel(page);
  await page.getByRole("button", { name: "Zoom in" }).click();
  expect(await zoomLabel(page)).toBeGreaterThan(fit);
  for (let i = 0; i < 15; i++) await page.keyboard.press("+");
  expect(await zoomLabel(page)).toBe(600);
  await page.keyboard.press("0");
  expect(await zoomLabel(page)).toBe(fit);
  await page.mouse.dblclick(150, 400);
  expect(await zoomLabel(page)).toBe(100);
  // The point that was under the pointer still is.
  const at = (await shown.boundingBox())!;
  expect(Math.abs((150 - at.x) / at.width - 150 / 600)).toBeLessThan(0.01);
  await page.screenshot({ path: info.outputPath("viewer.png") });
  await page.keyboard.press("Escape");
  await expect(viewer(page)).toBeHidden();
  await expect(button).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(shown).toBeVisible();
  await page.getByRole("button", { name: "Close" }).and(page.locator("#zoom-viewer-close")).click();

  await link(page, "big").click(); // the middle of the page
  await expect(viewer(page)).toBeVisible();
  await page.keyboard.press("Escape");
  // In a link, a tap follows it and the button zooms.
  await page.getByRole("button", { name: "Zoom picture: Linked" }).click();
  await expect(viewer(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await link(page, "linked").click();
  await expect.poll(() => onScreen(page)).toContain("p2");
  await expect(viewer(page)).toBeHidden();
});

for (const flow of ["paginated", "scrolled"]) {
  test(`an SVG plate and a clipped code block have a button (${flow})`, async ({ page }, info) => {
    await page.addInitScript((flow) => localStorage.setItem("cf-reader-settings", JSON.stringify({ flow, theme: "dark" })), flow);
    await page.setViewportSize(ONE_PAGE);
    await openEpub(page, await makeEpub([PICTURES[1]], FILES));
    await page.getByRole("button", { name: "Zoom picture" }).click();
    await expect(page.locator("#zoom-viewer-picture")).toBeVisible();
    await page.keyboard.press("Escape");
    const code = page.getByRole("button", { name: "Zoom code block" });
    await page.screenshot({ path: info.outputPath("page.png") });
    if (flow === "scrolled") return expect(code).toHaveCount(0); // it wraps
    await code.click();
    await expect(viewer(page)).toHaveAccessibleName("Code block");
    await expect(page.locator("#zoom-viewer-text")).toContainText("second");
    await page.keyboard.press("+");
    expect(await zoomLabel(page)).toBe(125);
    await page.keyboard.press("Escape");
    // Narrower text: the button goes when nothing is cut off any more.
    await page.setViewportSize({ width: 600, height: 700 });
    await expect(code).toBeVisible();
  });
}

test("by touch: a pinch zooms, a double tap toggles, and Go back is clear of the bars", async ({ browser }, info) => {
  const context = await browser.newContext({ ...info.project.use, hasTouch: true, isMobile: true, viewport: { width: 390, height: 780 } });
  const page = await context.newPage();
  await openEpub(page, await makeEpub([...PICTURES, ...BOOK.slice(1, 2)], FILES));
  await page.getByRole("button", { name: "Zoom picture: A map" }).tap();
  await expect(page.locator("#zoom-viewer-picture")).toBeVisible();
  const fit = await zoomLabel(page);
  const cdp = await context.newCDPSession(page);
  const touch = (type: string, ...xs: number[]) =>
    cdp.send("Input.dispatchTouchEvent", { type: type as "touchStart", touchPoints: xs.map((x, id) => ({ x, y: 400, id })) });
  await touch("touchStart", 150, 250);
  for (let i = 1; i <= 5; i++) await touch("touchMove", 150 - i * 10, 250 + i * 10);
  await touch("touchEnd");
  expect(await zoomLabel(page)).toBeGreaterThan(fit * 1.7);
  for (let i = 0; i < 2; i++) {
    await touch("touchStart", 200);
    await touch("touchEnd");
  }
  await expect.poll(() => zoomLabel(page)).toBe(fit);
  await page.locator("#zoom-viewer-close").tap();

  await link(page, "linked").tap();
  await expect(goBack(page)).toBeVisible();
  // Below the top bar, and in the same place whatever the bars do.
  const box = () => page.locator(".r-jump-back").evaluate((e) => e.getBoundingClientRect().top);
  const at = await box();
  expect(at).toBeGreaterThanOrEqual(await page.locator(".r-top").evaluate((e: HTMLElement) => e.offsetHeight));
  expect(at).toBeLessThan(150);
  await page.evaluate(() => (document.getElementById("tts-bar")!.hidden = false));
  for (let i = 0; i < 2; i++) {
    await page.evaluate(() => document.body.classList.toggle("bars-hidden"));
    for (let k = 0; k < 6; k++) {
      expect(await box()).toBe(at);
      await page.waitForTimeout(50);
    }
  }
  await page.screenshot({ path: info.outputPath("go-back.png") });
  await context.close();
});

// ---- deciding, without a browser ------------------------------------------

test("what counts as a note reference", () => {
  const ref = (text: string, more: Partial<RefFacts> = {}): RefFacts => ({ kinds: [], text, hasId: true, textBefore: true, inListing: false, ...more });
  expect(refKind(ref("anything", { kinds: ["noteref"] }))).toBe("note");
  expect(refKind(ref("*", { kinds: ["doc-noteref"], textBefore: false }))).toBe("note");
  for (const t of ["12", "[12]", "(3)", "*", "†", "‡", "a", " 7 ", "²"]) expect(refKind(ref(t)), t).toBe("maybe");
  for (const t of ["chapter 2", "ab", "12345", "see", "", "12, 14"]) expect(refKind(ref(t)), t).toBe("link");
  expect(refKind(ref("12", { textBefore: false }))).toBe("link"); // the note's own marker
  expect(refKind(ref("12", { inListing: true }))).toBe("link");
  expect(refKind(ref("12", { hasId: false }))).toBe("link");
  expect(refKind(ref("1", { kinds: ["backlink"] }))).toBe("link");

  expect(markerOf("[12]")).toEqual({ mark: "12", distinct: true });
  expect(markerOf("¹²")).toEqual({ mark: "12", distinct: true });
  expect(markerOf("12")).toEqual({ mark: "12", distinct: false });
  expect(leadingMarker("12. See")?.mark).toBe("12");
  expect(leadingMarker("1See")?.mark).toBe("1");
  expect(leadingMarker("† See")?.mark).toBe("†");
  expect(leadingMarker("The end")).toBeNull();

  const target = (more: Partial<TargetFacts> = {}): TargetFacts => ({ isNote: false, heading: false, atStart: true, linksBack: false, text: "Some text", ordinal: "", id: "x", ...more });
  const plain = { text: "12", raised: false };
  const raised = { text: "12", raised: true };
  expect(isItsNote(plain, target({ isNote: true }))).toBe(true);
  expect(isItsNote(plain, target({ linksBack: true }))).toBe(true);
  expect(isItsNote(plain, target({ text: "12. A page" }))).toBe(false); // an index's page number
  expect(isItsNote(raised, target({ text: "12. A note" }))).toBe(true);
  expect(isItsNote(raised, target({ text: "13. A note" }))).toBe(false);
  expect(isItsNote({ text: "[12]", raised: false }, target({ text: "[12] Smith" }))).toBe(true);
  expect(isItsNote(raised, target({ ordinal: "12" }))).toBe(true);
  expect(isItsNote(raised, target({ id: "fn12" }))).toBe(true);
  expect(isItsNote(raised, target({ id: "fnref12" }))).toBe(false);
  expect(isItsNote(raised, target({ linksBack: true, atStart: false }))).toBe(false); // back in the text
  expect(isItsNote(raised, target({ linksBack: true, heading: true }))).toBe(false);
});

test("which pictures are worth zooming", () => {
  expect(worthZooming(400, 300, 1600, 1200)).toBe(true);
  expect(worthZooming(400, 300, 0, 0)).toBe(true); // an SVG's <image>
  expect(worthZooming(60, 80, 600, 800)).toBe(false); // a drop cap
  expect(worthZooming(500, 40, 1000, 80)).toBe(false); // a rule
  expect(worthZooming(900, 100, 900, 100)).toBe(false);
  expect(worthZooming(300, 300, 24, 24)).toBe(false);
});
