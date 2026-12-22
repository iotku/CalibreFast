import { test, expect, type Page } from "@playwright/test";
import { EPUB_TITLE, openGrid, uuidOf } from "./helpers";

// Keyboard and screen reader paths (DESIGN.md, Accelerators and finding
// things: "Everything works with Tab, Enter, Space, Esc and the arrows").
// What a screen reader would say is checked through the accessibility tree
// (role locators) and the live regions' text (web/announce.ts).

const STATUS_URL = /\/api\/me\/books\/[^/]+\/status$/;
const FAVORITE_URL = /\/api\/me\/books\/[^/]+\/favorite$/;

/** The polite live region in the open book popup. */
const politeRegion = (page: Page) => page.locator('#book-modal [data-announce="polite"]');

/** Focus a card's cover link and open its popup with Enter; returns its uuid and title. */
async function openByKeyboard(page: Page, nth: number): Promise<{ uuid: string; title: string }> {
    const card = page.locator(".book[data-uuid]").nth(nth);
    const uuid = (await card.getAttribute("data-uuid"))!;
    const title = (await card.locator(".book-info h2").innerText()).trim();
    await card.locator(".book-link").focus();
    await page.keyboard.press("Enter");
    await expect(page.locator("#book-modal.open #modal-body .book-user-controls")).toBeVisible();
    return { uuid, title };
}

test("the book popup is a named modal dialog that holds the keyboard", async ({ page }) => {
    await openGrid(page);
    const { uuid, title } = await openByKeyboard(page, 1);

    const dialog = page.getByRole("dialog", { name: title });
    await expect(dialog).toBeVisible();
    await expect(dialog).toHaveAttribute("aria-modal", "true");
    // Focus moved in: the close button, by its name.
    await expect(dialog.getByRole("button", { name: "Close", exact: true })).toBeFocused();

    // Tab goes round inside it, both ways.
    const inside = () => page.evaluate(() => !!document.activeElement && document.getElementById("book-modal")!.contains(document.activeElement));
    for (let i = 0; i < 40; i++) {
        await page.keyboard.press("Tab");
        expect(await inside(), `Tab ${i + 1} left the popup`).toBe(true);
    }
    await page.locator("#modal-close").focus();
    await page.keyboard.press("Shift+Tab");
    expect(await inside(), "Shift+Tab from the first control left the popup").toBe(true);
    await expect(page.locator("#modal-close")).not.toBeFocused();

    // Escape closes it, and the card that opened it has focus again.
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await expect(page.locator(`.book[data-uuid="${uuid}"] .book-link`)).toBeFocused();
});

test("closing returns focus to the card shown, even one the grid drew anew", async ({ page }) => {
    await openGrid(page);
    await openByKeyboard(page, 0);
    // → steps to the next book; the popup is named for it once it's in.
    const next = page.locator(".book[data-uuid]").nth(1);
    const nextUuid = (await next.getAttribute("data-uuid"))!;
    const nextTitle = (await next.locator(".book-info h2").innerText()).trim();
    await page.keyboard.press("ArrowRight");
    await expect(page).toHaveURL(new RegExp(`#book/${nextUuid}$`));
    await expect(page.getByRole("dialog", { name: nextTitle })).toBeVisible();

    // The virtual grid recycles cards: replace that one with a new element.
    await page.evaluate((id) => {
        const card = document.querySelector(`.book[data-uuid="${id}"]`)!;
        card.replaceWith(card.cloneNode(true));
    }, nextUuid);

    await page.keyboard.press("Escape");
    await expect(page.locator("#book-modal")).not.toHaveClass(/\bopen\b/);
    await expect(page.locator(`.book[data-uuid="${nextUuid}"] .book-link`)).toBeFocused();
});

test("marks changed in the popup are announced, and a refusal too", async ({ page }) => {
    await openGrid(page);
    await openByKeyboard(page, 5);
    const star = page.locator("#modal-body .btn-favorite");
    const was = (await star.getAttribute("aria-pressed")) === "true";

    // Favorite, from the keyboard: announced at once, put back after.
    const sent = page.waitForResponse(FAVORITE_URL);
    await star.focus();
    await page.keyboard.press("Enter");
    await expect(politeRegion(page)).toHaveText(was ? "Removed from favorites" : "Added to favorites");
    await expect(star).toHaveAttribute("aria-pressed", String(!was));
    expect((await sent).ok()).toBeTruthy();
    const back = page.waitForResponse(FAVORITE_URL);
    await page.keyboard.press("Enter");
    await expect(politeRegion(page)).toHaveText(was ? "Added to favorites" : "Removed from favorites");
    expect((await back).ok()).toBeTruthy();

    // A status the server refuses: the change is heard, then why it went back.
    const select = page.locator("#modal-body select.book-status");
    await expect(select).toHaveValue("");
    await page.route(STATUS_URL, (route) =>
        route.fulfill({ status: 409, contentType: "application/json", body: JSON.stringify({ error: "refused by the e2e test" }) }),
    );
    const refused = page.waitForResponse(STATUS_URL);
    await select.selectOption("paused");
    await refused;
    await expect(politeRegion(page)).toHaveText(/Couldn.t set this book to Paused: refused by the e2e test/);
    await expect(select).toHaveValue("");
    await page.unroute(STATUS_URL);
});

test("the arrow keys move between cards in the grid", async ({ page }) => {
    await openGrid(page);
    const cards = page.locator(".book[data-uuid]");
    await cards.nth(0).locator(".book-link").focus();
    await page.keyboard.press("ArrowRight");
    await expect(cards.nth(1).locator(".book-link")).toBeFocused();
    await page.keyboard.press("ArrowLeft");
    await expect(cards.nth(0).locator(".book-link")).toBeFocused();

    // ↓: the card under it, in the next line.
    const top0 = (await cards.nth(0).boundingBox())!;
    await page.keyboard.press("ArrowDown");
    const focused = page.locator(".book[data-uuid]:has(.book-link:focus)");
    await expect(focused).toHaveCount(1);
    const below = (await focused.boundingBox())!;
    expect(below.y).toBeGreaterThan(top0.y + top0.height / 2);
    expect(Math.abs(below.x - top0.x)).toBeLessThan(top0.width / 2);
    await page.keyboard.press("ArrowUp");
    await expect(cards.nth(0).locator(".book-link")).toBeFocused();
});

test("the reader's contents work from the keyboard, and a new chapter is announced", async ({ page }) => {
    const uuid = await uuidOf(page, EPUB_TITLE);
    await page.goto(`/read?uuid=${encodeURIComponent(uuid)}&preview=1`);
    await expect(page.frameLocator("iframe").first().locator("body > *").first()).toBeAttached({ timeout: 15_000 });
    const links = page.locator("#toc-list a");
    await expect(links.nth(3)).toBeAttached();

    // The contents button says what it opens, and focus goes in.
    const toc = page.getByRole("button", { name: "Contents and bookmarks" });
    await expect(toc).toHaveAttribute("aria-expanded", "false");
    await toc.focus();
    await page.keyboard.press("Enter");
    await expect(toc).toHaveAttribute("aria-expanded", "true");
    await expect(page.getByRole("tab", { name: "Contents" })).toHaveAttribute("aria-selected", "true");
    expect(await page.evaluate(() => document.getElementById("toc-sidebar")!.contains(document.activeElement))).toBe(true);

    // A chapter, chosen with Enter: the sidebar closes, and the bars go with
    // it (reader-chrome.ts barsAway), so the keyboard is on the page, where
    // the arrow keys turn pages.
    const chapter = links.nth(3);
    const name = (await chapter.innerText()).trim();
    await chapter.focus();
    await page.keyboard.press("Enter");
    await expect(toc).toHaveAttribute("aria-expanded", "false");
    await expect(page.locator("#toc-sidebar")).not.toHaveClass(/\bopen\b/);
    expect(await page.evaluate(() => document.getElementById("toc-sidebar")!.contains(document.activeElement))).toBe(false);
    const labels = (await links.allInnerTexts()).map((t) => t.trim());
    await expect(page.locator('body > [data-announce="polite"]')).not.toBeEmpty();
    const said = (await page.locator('body > [data-announce="polite"]').innerText()).trim();
    expect(labels, `announced "${said}", chose "${name}"`).toContain(said);

    // The page-turn keys still turn pages.
    const label = page.locator("#progress-label");
    const before = (await label.textContent())!; // innerText is empty once the bars are away
    await page.keyboard.press("ArrowRight");
    await expect(label).not.toHaveText(before);
});

test("the list view is one tab stop: a listbox the arrows move through, and back to it after the popup", async ({ page, context, baseURL }) => {
    await context.addCookies([{ name: "cf-view", value: "list", url: baseURL! }]);
    await page.goto("/books");
    const list = page.getByRole("listbox", { name: "Books" });
    await expect(list.getByRole("option").first()).toBeVisible();

    // A tab stop of its own; the arrows choose a row, which it points screen readers at.
    await list.focus();
    await page.keyboard.press("ArrowDown");
    const current = page.locator('#books [role="option"][aria-selected="true"]');
    await expect(current).toHaveCount(1);
    const id = await current.getAttribute("id");
    await expect(list).toHaveAttribute("aria-activedescendant", id!);

    // Enter opens the popup; Escape brings the keyboard back to the list.
    await page.keyboard.press("Enter");
    await expect(page.locator("#book-modal.open #modal-body .book-user-controls")).toBeVisible();
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await expect(list).toBeFocused();
    await context.clearCookies({ name: "cf-view" });
});
