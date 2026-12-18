import { test, expect } from "@playwright/test";
import { layoutShift, openGrid, openPopup, watchLayoutShift } from "./helpers";

test("grid loads, a popup opens and closes, focus returns to its card", async ({ page }) => {
  await openGrid(page);
  expect(await page.locator(".book[data-uuid]").count()).toBeGreaterThan(10);

  // Open from the keyboard, as a keyboard user would.
  const card = page.locator(".book[data-uuid]").nth(2);
  const uuid = await card.getAttribute("data-uuid");
  const link = card.locator(".book-link");
  await link.focus();
  await page.keyboard.press("Enter");
  await expect(page.locator("#book-modal")).toHaveClass(/\bopen\b/);
  await expect(page).toHaveURL(new RegExp(`#book/${uuid}$`));
  await expect(page.locator("#modal-body h1").first()).toHaveText(await card.locator(".book-info h2").innerText(), { useInnerText: true });

  await page.keyboard.press("Escape");
  await expect(page.locator("#book-modal")).not.toHaveClass(/\bopen\b/);
  await expect(page).not.toHaveURL(/#book\//);
  // Focus is back on (or still on) the card that opened it, not lost to <body>.
  await expect(link).toBeFocused();

  // The ✕ button closes it too.
  await openPopup(page, 0);
  await page.locator("#modal-close").click();
  await expect(page.locator("#book-modal")).not.toHaveClass(/\bopen\b/);
});

test("layout shift on the grid and the popup stays small", async ({ page }) => {
  // Good CLS is under 0.1 (web.dev); DESIGN.md asks for none ("Nothing jumps").
  const LIMIT = 0.1;
  await watchLayoutShift(page);
  await openGrid(page);
  expect(await page.evaluate(() => PerformanceObserver.supportedEntryTypes.includes("layout-shift"))).toBe(true);
  // Let the covers and late strips arrive.
  await page.waitForLoadState("networkidle");
  const grid = await layoutShift(page);
  test.info().annotations.push({ type: "CLS grid", description: grid.value.toFixed(4) });
  expect(grid.value, `grid CLS; shifts: ${grid.sources.join(", ")}`).toBeLessThan(LIMIT);

  // The popup from a link (no click, so no shift is excused as following input).
  const uuid = await page.locator(".book[data-uuid]").first().getAttribute("data-uuid");
  await page.goto(`/books#book/${uuid}`);
  await expect(page.locator("#book-modal.open #modal-body .book-user-controls")).toBeVisible();
  await page.waitForLoadState("networkidle");
  await page.waitForTimeout(500); // the cover's full-size image swaps in
  const popup = await layoutShift(page);
  test.info().annotations.push({ type: "CLS popup", description: popup.value.toFixed(4) });
  expect(popup.value, `popup CLS; shifts: ${popup.sources.join(", ")}`).toBeLessThan(LIMIT);
});

test.describe("narrow screen", () => {
  // A phone: overlay scrollbars, touch, the mobile layout viewport.
  test.use({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });

  test("the popup goes full screen", async ({ page }) => {
    await openGrid(page);
    await page.locator(".book[data-uuid]").first().locator(".book-link").tap();
    await expect(page.locator("#book-modal.open #modal-body .book-user-controls")).toBeVisible();
    const vp = await page.evaluate(() => ({ w: document.documentElement.clientWidth, h: window.innerHeight }));
    const box = (await page.locator("#book-modal .modal-content").boundingBox())!;
    expect(box.x).toBeLessThanOrEqual(1);
    expect(box.y).toBeLessThanOrEqual(1);
    expect(box.width).toBeGreaterThanOrEqual(vp.w - 1);
    expect(box.height).toBeGreaterThanOrEqual(vp.h - 1);
  });
});
