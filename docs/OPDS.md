# The OPDS catalog

Reading apps can browse CalibreFast's library, search it and download books over [OPDS](https://opds.io/), at `https://<your server>/opds`. KOReader has an OPDS browser built in. Moon+ Reader, Thorium, Panels, KyBook and others work too.

OPDS only browses and downloads; it has no way to sync reading positions. With KOReader, use it together with [Progress sync](KOREADER.md): a book downloaded from the catalog is the library's own file, so Progress sync recognises it from the first page you turn, and your place follows you between the device and the web readers.

## Signing in

Use your CalibreFast **username** and your **sync key** as the password, the same key KOReader's Progress sync uses. Create one on **Account → Device sync**, where the catalog's address is shown too.

- **What the key allows:** syncing your reading positions, and browsing and downloading the books you can read on the web. Nothing else.
  - It can't sign in to CalibreFast.
  - It can't change anything in the library.
  - It can't reach accounts or any admin page.
  - The catalog only reads.
- **Replace** or **Revoke** the key on the same page if a device is lost or the key may have leaked. Every device using it is cut off, from both Progress sync and the catalog, at once.
- Apps send the username and key with every request, so **use HTTPS** anywhere but your home network (see [HTTPS](KOREADER.md#https)).
- With `-public-read`, anyone can browse and download without signing in, as on the web. `-public` alone still asks for the key.

## KOReader

1. In the file browser, open **Search** (the magnifying glass in the top menu) → **OPDS catalog**, then **+** to add one:
   - **Catalog name:** anything, e.g. CalibreFast
   - **Catalog URL:** the address from Account → Device sync, e.g. `https://books.example.com/opds`
   - **Username** and **Password:** your username and sync key
2. Browse or search, choose a book, and download a format. EPUB is best: its positions are shared with the web reader.
3. If you haven't yet, set up [Progress sync](KOREADER.md#set-it-up) with the same username and key.

Leave Progress sync's **Document matching method** on **Binary** (the default): it fingerprints the file's contents, and the download is byte-for-byte the library's file. **Filename** works too if KOReader keeps the server's file name for the download. Some versions name downloads after the title instead, so Binary is the safer choice for books from the catalog.

## What's in it

- **Recently added:** the whole library, newest first.
- **Continue reading:** the books you're partway through, here or on a device, last read first, without those you marked finished or dropped. Only when signed in.
- **Shelves:** your shelves, shelves you help with, and global ones. Not other readers' shared shelves.
- **Authors** and **Series**, A–Z; a series lists its books in order.
- **Search:** the same search as the web, including `author:`, `tag:`, `series:` and the rest.

Books that aren't in the library yet (placeholders) are left out. Each book has its cover, description, tags, series and every format the library holds. Feeds show 50 books a page (100 authors or series), with links to the next page.
