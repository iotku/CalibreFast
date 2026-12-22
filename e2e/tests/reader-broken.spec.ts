import { test, expect, type Page } from "@playwright/test";
import { crc32 } from "node:zlib";
import { EPUB_TITLE, uuidOf } from "./helpers";

// Books with a damaged file in them still open: the reader is given an .epub
// made here in place of the library's.

/** A zip of the files, stored uncompressed. */
function zip(files: Record<string, string>): Buffer {
  const parts: Buffer[] = [];
  const directory: Buffer[] = [];
  let at = 0;
  for (const [path, text] of Object.entries(files)) {
    const name = Buffer.from(path);
    const data = Buffer.from(text);
    const common = Buffer.alloc(26); // from "version needed" to the extra field's length
    common.writeUInt16LE(20, 0);
    common.writeUInt32LE(crc32(data), 10);
    common.writeUInt32LE(data.length, 14);
    common.writeUInt32LE(data.length, 18);
    common.writeUInt16LE(name.length, 22);
    const local = Buffer.concat([Buffer.from("PK\x03\x04"), common, name, data]);
    const tail = Buffer.alloc(14);
    tail.writeUInt32LE(at, 10);
    directory.push(Buffer.concat([Buffer.from("PK\x01\x02\x14\x00", "latin1"), common, tail, name]));
    parts.push(local);
    at += local.length;
  }
  const cd = Buffer.concat(directory);
  const end = Buffer.alloc(22);
  end.write("PK\x05\x06", "latin1");
  end.writeUInt16LE(directory.length, 8);
  end.writeUInt16LE(directory.length, 10);
  end.writeUInt32LE(cd.length, 12);
  end.writeUInt32LE(at, 16);
  return Buffer.concat([...parts, cd, end]);
}

const XHTML = 'xmlns="http://www.w3.org/1999/xhtml"';

/** A two-chapter book; titlePage null leaves that file out, ncx false the contents. */
function epub(titlePage: string | null, ncx = true): Buffer {
  const files: Record<string, string> = {
    mimetype: "application/epub+zip",
    "META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
    "content.opf": `<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="id"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Broken</dc:title><dc:identifier id="id">x</dc:identifier><dc:language>en</dc:language></metadata><manifest><item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/><item id="title-page" href="title-page.xhtml" media-type="application/xhtml+xml"/><item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/></manifest><spine toc="ncx"><itemref idref="title-page"/><itemref idref="ch1"/></spine></package>`,
    "ch1.xhtml": `<html ${XHTML}><head><title>One</title></head><body><p>Chapter one text.</p></body></html>`,
  };
  if (ncx) {
    files["toc.ncx"] = `<?xml version="1.0"?><ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1"><navMap><navPoint id="a" playOrder="1"><navLabel><text>One</text></navLabel><content src="ch1.xhtml"/></navPoint></navMap></ncx>`;
  }
  if (titlePage !== null) files["title-page.xhtml"] = titlePage;
  return zip(files);
}

async function read(page: Page, body: Buffer) {
  await page.setViewportSize({ width: 600, height: 800 }); // one page to the screen
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.route("**/download/**", (route) => route.fulfill({ status: 200, contentType: "application/epub+zip", body }));
  await page.goto(`/read?uuid=${encodeURIComponent(uuid)}&preview=1`);
}

const chapter = (page: Page) => page.frameLocator("iframe").first().locator("body");

for (const [what, titlePage, shows] of [
  ["missing", null, "missing or damaged"],
  ["malformed", `<html ${XHTML}><head><title/></head><body><p>Fish & chips<br>by&nbsp;Me</p></body></html>`, "Fish & chips"],
  ["not closed", `<html ${XHTML}><head><title>T</title></head><body><p>Cut off`, "Cut off"],
  ["without a head", `<html ${XHTML}><body><p>No head here</p></body></html>`, "No head here"],
] as const) {
  test(`a book whose title page is ${what} opens and turns to the next chapter`, async ({ page }) => {
    await read(page, epub(titlePage));
    await expect(chapter(page)).toContainText(shows);
    await expect(chapter(page).locator("parsererror")).toHaveCount(0);
    await page.locator("#next-btn").click();
    await expect(page.frameLocator("iframe").last().locator("body")).toContainText("Chapter one text.");
    await expect(page.locator("iframe").last()).toBeInViewport({ ratio: 0.9 });
  });
}

test("a book whose title page is empty opens at the next chapter", async ({ page }) => {
  await read(page, epub(""));
  // The empty one is laid out before it, taking no room.
  await expect(page.locator(".epub-view:visible")).toHaveCount(1);
  await expect(page.frameLocator(".epub-view:visible iframe").locator("body")).toContainText("Chapter one text.");
});

test("a book without its contents file opens and gets page numbers", async ({ page }) => {
  await read(page, epub(`<html ${XHTML}><head><title>T</title></head><body><p>Title page</p></body></html>`, false));
  await expect(chapter(page)).toContainText("Title page");
  await expect(page.locator("#progress-label")).toContainText(/\d/);
});

test("a chapter the server doesn't send says the book couldn't be loaded", async ({ page }) => {
  const body = epub("<p/>");
  // The entry's local header: 30 bytes before its name.
  const chapterAt = body.indexOf("title-page.xhtml<p/>") - 30;
  const uuid = await uuidOf(page, EPUB_TITLE);
  await page.route("**/download/**", (route) => {
    const m = /^bytes=(\d*)-(\d*)$/.exec(route.request().headers()["range"] ?? "");
    if (!m || Number(m[1]) === chapterAt) return route.abort();
    const start = m[1] ? Number(m[1]) : Math.max(0, body.length - Number(m[2]));
    const end = m[1] ? Math.min(body.length, Number(m[2]) + 1) : body.length;
    return route.fulfill({
      status: 206,
      headers: { "Content-Range": `bytes ${start}-${end - 1}/${body.length}` },
      body: body.subarray(start, end),
    });
  });
  await page.goto(`/read?uuid=${encodeURIComponent(uuid)}&preview=1`);
  await expect(page.locator(".reader-message")).toContainText("Couldn't load this book");
});

for (const [how, whole] of [["in parts", false], ["whole, as in older browsers", true]] as const) {
  test(`a book opened ${how} can't load anything from another site, its own pictures still show`, async ({ page }) => {
    if (whole) await page.addInitScript(() => Reflect.deleteProperty(window, "DecompressionStream"));
    const asked: string[] = [];
    await page.route("http://elsewhere.test/**", (route) => {
      asked.push(route.request().url());
      return route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg'/>" });
    });
    const own = "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7";
    await read(
      page,
      epub(
        `<html ${XHTML}><head><title>T</title><link rel="stylesheet" href="http://elsewhere.test/a.css"/><link rel="preload" as="fetch" href="http://elsewhere.test/p"/><link rel="modulepreload" href="http://elsewhere.test/m.js"/><link rel="prefetch" href="http://elsewhere.test/n"/><script src="http://elsewhere.test/s.js"></script><!--><link rel="prefetch" href="http://elsewhere.test/c"/>--><style>@font-face { font-family: X; src: url(http://elsewhere.test/x.woff2); }</style></head>` +
          `<body><p style="font-family: X; background: url(http://elsewhere.test/bg.png)">Title words.</p><img id="own" src="${own}"/><img id="other" src="http://elsewhere.test/x.png"/><iframe src="http://elsewhere.test/f.html"></iframe></body></html>`,
      ),
    );
    const picture = (id: string) =>
      page.evaluate((id) => {
        const img = document.querySelector<HTMLIFrameElement>(".epub-container iframe")?.contentDocument?.querySelector<HTMLImageElement>(id);
        return img?.complete ? img.naturalWidth : -1;
      }, id);
    await expect.poll(() => picture("#own")).toBe(1);
    await expect.poll(() => picture("#other")).toBe(0);
    await page.waitForTimeout(500); // a prefetch is in no hurry
    expect(asked).toEqual([]);
  });
}
