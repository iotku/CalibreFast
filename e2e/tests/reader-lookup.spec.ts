import { test, expect, type Page } from "@playwright/test";
import { EPUB_TITLE, uuidOf } from "./helpers";

/** Selects the first word of at least five letters in the chapter on screen, and gives it back. */
async function selectWord(page: Page): Promise<string> {
  let word = "";
  await expect
    .poll(async () => {
      word = await page.evaluate(() => {
        const box = document.getElementById("reader-container")!.getBoundingClientRect();
        for (const f of document.querySelectorAll<HTMLIFrameElement>("#reader-container iframe")) {
          const doc = f.contentDocument!;
          const at = f.getBoundingClientRect();
          const walk = doc.createTreeWalker(doc.body, NodeFilter.SHOW_TEXT);
          for (let n = walk.nextNode(); n; n = walk.nextNode()) {
            const m = /[A-Za-z]{5,}/.exec(n.textContent ?? "");
            if (!m) continue;
            const range = doc.createRange();
            range.setStart(n, m.index);
            range.setEnd(n, m.index + m[0].length);
            const r = range.getBoundingClientRect();
            if (!r.width || at.left + r.left < box.left || at.left + r.right > box.right) continue;
            const sel = f.contentWindow!.getSelection()!;
            sel.removeAllRanges();
            sel.addRange(range);
            return m[0];
          }
        }
        return "";
      });
      if (!word) await page.locator("#next-btn").click();
      return word;
    }, { timeout: 20_000, intervals: [700] })
    .not.toBe("");
  return word;
}

for (const size of [{ width: 1200, height: 800 }, { width: 360, height: 740 }]) {
  test(`Look up offers sites for the words selected, and the book's own search (${size.width}px)`, async ({ page }) => {
    await page.setViewportSize(size);
    const outside: string[] = [];
    page.on("request", (r) => {
      if (/^https:/.test(r.url())) outside.push(r.url());
    });
    const uuid = await uuidOf(page, EPUB_TITLE);
    // Leaves the book as it was for the other tests: no place, no status.
    await page.route("**/api/me/progress/**", (r) => (r.request().method() === "GET" ? r.fulfill({ status: 204 }) : r.fulfill({ json: {} })));
    await page.goto(`/read?uuid=${encodeURIComponent(uuid)}`);
    await expect(page.locator("#progress-label")).not.toHaveText("—", { timeout: 15_000 });
    const word = await selectWord(page);

    const button = page.getByRole("button", { name: "Look up" });
    await button.click();
    await expect(button).toHaveAttribute("aria-expanded", "true");
    await expect(page.locator("#annot-delete")).toBeHidden(); // nothing highlighted yet
    const dictionary = page.getByRole("link", { name: "Dictionary" });
    await expect(dictionary).toHaveAttribute("href", `https://en.wiktionary.org/w/index.php?title=Special:Search&search=${word}`);
    await expect(dictionary).toHaveAttribute("rel", "noopener noreferrer");
    await page.waitForTimeout(600); // the selection is looked at again: the links stay
    await expect(dictionary).toBeVisible();
    const bar = (await page.locator("#annot-bar").boundingBox())!;
    expect(bar.x).toBeGreaterThanOrEqual(0);
    expect(bar.x + bar.width).toBeLessThanOrEqual(size.width);
    expect(bar.y).toBeGreaterThanOrEqual(0);
    expect(bar.y + bar.height).toBeLessThanOrEqual(size.height);
    await page.screenshot({ path: test.info().outputPath("lookup.png") });
    expect(outside).toEqual([]);

    await page.getByRole("button", { name: "In this book", exact: true }).click();
    await expect(page.locator("#search-input")).toHaveValue(word);
    await expect(page.locator("#search-results li").first()).toBeVisible({ timeout: 15_000 });
    await expect(page.locator("#annot-bar")).toBeHidden();
  });
}
