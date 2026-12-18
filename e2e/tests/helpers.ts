import { expect, type Page } from "@playwright/test";

/** A Study in Scarlet: an EPUB in TestData/Library. */
export const EPUB_TITLE = "A Study in Scarlet";

/** All books, with its first cards drawn. */
export async function openGrid(page: Page): Promise<void> {
  await page.goto("/books");
  await expect(page.locator(".book .book-link").first()).toBeVisible();
}

/** Open a card's popup and wait for its controls. Returns the book's uuid. */
export async function openPopup(page: Page, nth = 0): Promise<string> {
  const card = page.locator(".book[data-uuid]").nth(nth);
  const uuid = (await card.getAttribute("data-uuid"))!;
  await card.locator(".book-link").click();
  await expect(page.locator("#book-modal.open #modal-body .book-user-controls")).toBeVisible();
  return uuid;
}

/** The uuid of the first book whose title is title (the server's search). */
export async function uuidOf(page: Page, title: string): Promise<string> {
  const r = await page.request.get(`/api/search/suggest?q=${encodeURIComponent(title)}`);
  expect(r.ok()).toBeTruthy();
  const j = await r.json();
  const books: { uuid: string; title: string }[] = Array.isArray(j) ? j : (j.books ?? j.results ?? []);
  const b = books.find((x) => x.title === title);
  if (!b) throw new Error(`no book titled ${title} in ${JSON.stringify(j).slice(0, 300)}`);
  return b.uuid;
}

/**
 * Collect layout-shift entries from the page's start (call before goto).
 * Shifts right after input are excluded, as CLS does.
 */
export async function watchLayoutShift(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const w = window as unknown as { __cls: { value: number; sources: string[] } };
    w.__cls = { value: 0, sources: [] };
    new PerformanceObserver((list) => {
      for (const e of list.getEntries() as unknown as { value: number; hadRecentInput: boolean; sources?: { node?: Node }[] }[]) {
        if (e.hadRecentInput) continue;
        w.__cls.value += e.value;
        for (const s of e.sources ?? []) {
          const n = s.node as Element | undefined;
          w.__cls.sources.push(`${e.value.toFixed(4)} ${n?.nodeName ?? "?"}.${(n as Element | undefined)?.className ?? ""}`);
        }
      }
    }).observe({ type: "layout-shift", buffered: true });
  });
}

export async function layoutShift(page: Page): Promise<{ value: number; sources: string[] }> {
  return page.evaluate(() => (window as unknown as { __cls: { value: number; sources: string[] } }).__cls);
}
