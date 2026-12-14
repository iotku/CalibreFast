# Features in detail

Reference for how CalibreFast behaves, for people and AI tools working on the code. The [README](../README.md) has the short version.

## Browsing

- **The front page (`/`) is Discover.** Each row's icon, before its title, opens its own page (the book for Reading, the bookmark for Saved, shelves for `/shelves`, the clock for `/books`, the shuffle arrows for `/shuffle`). By default, from the top:
  - **The heading:** *Good evening, name* (by the time of day), held under the top bar like other pages' names, with a line of your reading stats on its right (today's pages against your daily goal, the streak, books finished this year), linking to `/me/stats`.
  - **The reading desk**, always first: the book you read last, large, over its own cover blurred, with how far along it is, where and when you last read it (*Last read on Kobo Libra 2, 2 hours ago*; *in the web reader* for the browser), **Resume** and **Details**. Every other book you're reading is a small card in the **Also reading** row under it, to scroll through; on a wide screen as many as fit whole go inside it on its right instead, and the rest stay in that row, then titled **More you're reading**. The row's **See all N** opens `/me/reading`. With nothing being read, the first of Up next takes its place, with **Start reading**. Signed out, the books read **on this device**, and beside the desk a line on what an account is for, with Sign in, and Create an account when registration is open.
  - **Up next** (signed in), beside the desk: every book in the order you'll read them, the list scrolling inside its column (as tall as the spread; under it on a narrow screen, about five tall). First the next book of each series you finished a book of (most recently finished series first; its ✕ takes it off for good), then your Saved books in the order of `/me/saved` (oldest saved first unless you arranged it: Saved is a queue of what to read next, and its order decides which books are downloaded ahead of time: with **Download On deck and Saved books ahead of time** set to 5 on `/preferences`, the first 5; the default is 3. A change shows up in what's downloaded by the next library page: at once for a change made on that page, and otherwise within 30 seconds). Titles and authors show in full; a cover or title opens the book. **Arrange** (or **Edit**) drags the saved ones into a new order, which `/me/saved` keeps; the rest of Saved stays in its order after them. The bookmark by its heading opens `/me/saved`. (This was the On deck / Saved for later row; a layout that turned that off turns this off.)
  - **Finish what you started** (signed in): paused books, and books you're reading but haven't opened for 30 days (they leave the desk for here, so it stays about now). A quieter row: small cards under a small heading.
  - **New from what you follow** (signed in): the newest books added by your favorite (starred) authors, in your favorite series and with your favorite tags, the same things you get notifications about, without those you finished or dropped. Each cover says why it's there: **Favorite series**, else **Favorite author**, else **Favorite tag**. (A tag's notifications are only about books added in the last week: tagging older books, one or a thousand, tells no one.) Following nothing, the row says how to star one. By default it comes after Finish what you started, above Because you read and Recommended. (This was New from authors you follow, which left series out.)
  - **Because you read _book_** (signed in): one row of suggestions sharing a tag with a book you finished, picked at random, a new one each day (so the row doesn't change on every visit); a finished book with fewer than four is passed over. With nothing finished, there's no row. Its title opens that book.
  - **Books not in the library yet** (placeholders, marked **Not in library**) can be Saved too, from their page or popup: they sit in Saved as their placeholder card. When the real book is added, everyone who saved it gets a notification: the top bar's bell shows a count while any are unseen (the bell turns into the sync icon while a book downloads and for a few seconds after, count and all, with a green check when the downloads went through or a red "!" when one failed), and its menu shows, under whether reading and offline books are synced, the latest five not dismissed and a link to all of them at `/me/notifications`. Opening the menu marks them seen. The book also takes the placeholder's place in Saved (unless they already gave it a status), and if they finished the book before it in the series it's On deck.
  - **Pinned rows:** shelves and tags you pinned, plus the shelves an admin **featured**, in one list. The row's **✕** takes it off your page (a featured shelf stays off even if it's featured again later; a pinned tag's filled pin does the same). A shelf featured or pinned later goes beside the other pinned rows. Pin a shelf from `/shelves` or its page, a tag from its page or the pin before a "More in" row's title. Signed out (on a `-public` server), the featured shelves.
  - **Recommended for you** (signed in): the next book in a series you're reading or finished first, then books sharing the tags of what you read, finished, starred and saved (rare shared tags count most), with a boost for authors you read. Each says why on its cover: *Next after Dune Messiah*, *Like Dune*, *Something different* (hidden while the title shows on hover). Called **More for you** when Because rows are shown, and has none of their books. Different on each visit. Books you've marked are never suggested.
  - **More in _tag_** ×3: your strongest tags first (signed in), then tags picked at random, bigger ones more likely. Tags on more than a quarter of the library (Fiction, Ebook) and tags with fewer than 3 books don't get rows; admins can include or exclude tags and change the cutoff at `/admin/discover` (**Home page tags** in the admin menu). Books you've finished or dropped are left out, and a tag you pinned isn't repeated here. A row's **✕** means that tag never gets a "More in" row on your page again (the row takes another tag); **Edit** lists them, to bring one back.
  - **Shuffle:** about 12 books from the server's random order. Each load, and each click of **Shuffle**, shows the next 12, so the same books don't come back until the whole library has gone by; the order is new after each server restart. **Previous** goes back through the last 20 sets shown, also after a reload. Pointing at (or tabbing to) **Shuffle** fetches the covers of the next two sets ahead of time, so they appear at once. Books you've finished or dropped are skipped (signed out: books read to the end on this device). The row's icon opens `/shuffle`, the whole order on the grid.
  - **Recently added:** the 12 newest. **See all** opens `/books`, newest first.
  - **More shelves** (signed in): up to 12 global shelves and shelves other readers shared that aren't on your page (and that you didn't take off it), most recently changed first, each a card with its first covers. **All shelves** opens `/shelves`.
  - Signed in with nothing in a row, the row stays and says how to fill it.
  - **Edit** (the pen in the top bar) arranges the page: every row shrinks to its title, to drag into place (the whole row is the handle; on a touch screen press and hold a moment first, so a swipe still scrolls). Several rows can be moved at once: select them (a tap or click selects or unselects one, **Shift** + click selects a run) and drag any of them; the rest come along, in their order, and a row dragged that wasn't selected joins them. Several stay selected after a move; a single row is unselected once it has moved. While rows are selected, the library's selection bar at the bottom of the screen says how many and has **Clear** and **Move to start / end** for them all. Each row has a switch to turn it off: every section but the reading desk, including Up next, the reading stats, Recommended and the "More in" rows, which can be little use in a small library. Pinned rows are moved the same way. Kept with your account, or in the browser when signed out. From the keyboard: focus a row, **Enter** selects it, **Space** picks it up, the arrow keys move it, **Space** puts it down and **Escape** puts it back (each step is announced to screen readers). Escape during a drag puts the row back where it was; otherwise the check mark (or Escape) is Done.
  - Rows scroll sideways (with the mouse too: see **Drag and flick** below); a book opens in the same popup as the grid.
- **Reading done signed out comes along when you sign in.** After signing in (or creating an account) on a device where you read signed out, a strip under the top bar offers to add that reading to your account: **Review**, **Not now** (asked again next visit; **Reading on this device** stays in the user menu) or **These aren't mine** (never offered to that account again, for shared devices; the reading stays for whoever it belongs to).
  - **Review** (`/account/import`) lists each book with its place, highlights and bookmarks. Nothing in the account is lost: highlights and bookmarks from both are kept, and the same passage highlighted on both sides keeps the account's highlight with this device's note added. Where the place differs, both are shown (with the device, e.g. a Kobo) and the newer is chosen; picking the other makes it the newest everywhere, KOReader included. Books the account already has, or no longer in the library, are cleared without asking.
  - **Add to my account** adds the ticked books and clears them from the device; **Discard** clears them without adding. Adding again changes nothing.
  - **From the reader:** signed out, the reader's top bar has **Sign in**. Signing in (or creating an account) from there comes straight back to the book, which then adds its place, bookmarks and highlights to the account and says so in the reader's bar; only if the account's place in it differs does it go to the review for that book first, then back.
- **The book popup catches up when you come back to it** (Back from the reader, or another tab was in front): its reading status, progress note and shelves are loaded again.
- **All books** (`/books`, in the top bar) is every book, newest added first, on the grid. Its heading is the sort select (Recently added, Title A–Z, …). Old links to `/latest` and `/?page=N` go there.
  - **List view columns:** the cover, title and author always show. **Columns** (the button in the cover column's head) picks others to always show: series, rating, added, published (year), publisher, tags, language, formats. If they don't fit, the page scrolls sideways; the heading's top row stays put. Series, rating, added and formats also show unpinned when there's room, and drop out in that order's reverse as the list narrows. The choice is kept in this browser. Tap a sortable column's head to sort by it, and again to sort the other way (Z–A, oldest first, lowest rated, …; `?rev=1`); books missing that value stay at the end either way. The heading names the reversed order too ("Title Z–A").
- **The whole library is one continuous grid.** The scrollbar reflects the full library from the start, and you can drag straight to any point. Only the rows near the screen are in the page; the rest are drawn as empty cards, so even a scroll faster than the page can keep up shows the grid's shape, never a blank.
- **Drag and flick with the mouse,** as on a touch screen, on the grid and the home page: press and drag to scroll. On a home page row, dragging sideways moves the row and dragging up or down moves the page. Let go while still and they stay exactly there; let go while moving and they carry on and slow to a stop. Past the top or bottom (or a row's ends) the books follow a little further and spring back. A press stops a flick where it is. This works with the system's reduced-motion setting on too, as phones do; only the spring back is instant then.
  - **Unsteady hands: hold Shift to click.** A click that moves more than a few pixels becomes a drag and doesn't open the book. **Shift-click** a cover to open it however much the pointer moves.
  - The wheel, keyboard and scrollbar work as before; touch screens and pens use the browser's own scrolling.
- **Sort** (the **Sort by** menu above the grid) on Latest, every author, publisher, tag, series and language page, and search: recently added, title, author (by sort name, "Tolkien, J. R. R."), series (in reading order; books in none after), published (newest first; unknown dates last), rating (highest first; unrated last), and for search **Best match**. Each kind of page starts in its own order (Latest: recently added; a series: reading order; others: title; search: best match). The order is in the URL (`?sort=title`), so links and reloads keep it, and this browser remembers the last one chosen for each kind of page. Shelves and your lists keep the order you arranged.
- **60 books per page**, everywhere: Latest, Shuffle, filtered views and search. A page is how the books are fetched and what the page box counts, not a block in the grid: books flow on from one page to the next with no gaps, at any number of columns.
- **Navigation:**
  - a page number box with prev/next in the top bar; going to page N puts the row with its first book at the top
  - Home/End move one page at a time
  - a floating `page / total` badge appears while dragging the scrollbar
  - the page at the top of the screen is kept in the URL (`?page=N`), so links work; reload and back/forward return to the exact row, even after the window has changed width
  - resizing keeps the same book at the top
- **Covers:**
  - load nearest-first in the scroll direction, with a limited number in flight so they don't crowd out page requests
  - requests for covers scrolled past are cancelled
  - books without a cover get a generated placeholder
- **Fast scrolling.** Book data is fetched further ahead the faster you scroll, so it's there before the screen is. Only when pages go by faster than they can be fetched (a scrollbar drag) does it wait until scrolling settles. Covers wait whenever you're moving faster than about 4 screens a second.

## Book details

- **Popup.** Clicking a book opens a details popup (full-screen on phones) with a shareable `#book/<uuid>` URL. There's also a permalink page at `/book/get/<uuid>`. Details are preloaded on hover. The ← and → keys, the arrow buttons (beside the popup; on phones, tall ones either side of the cover) and swiping sideways step to the book before or after it in its grid or row (the grid scrolls along, and the books either side are fetched ahead). A book that takes longer than 100 ms shows a throbber; a quicker one shows with no loading state. The first 10 tags and 5 authors show, with "+N more" for the rest. The space for the Favorite and Save buttons, the progress note and Shelves is held while they load, so nothing moves when they arrive.
- **Actions.** Read and download buttons sit under the cover, for every format on disk (EPUB, PDF, MOBI, AZW3, DJVU).
- **Rating.** Calibre's rating shows as stars (halves too) above the series line, when the book has one. Editors set it in the metadata editor or, for several books, the bulk editor.
- **Links.** Authors, publisher, tags and languages link to their filtered views. A book in a series says so (*Book 2 in Dune*), linking to the series.
- **Language names.** Codes are shown by name, covering about 120 languages and all their common 2/3-letter codes. Examples: `eng`/`en` → English, `pt-BR` → Portuguese (BR). A group name, if you've set one, takes precedence. Books with several languages show all of them.
- **Descriptions** are rendered as HTML and cleaned with the same rules as the editor (see [Description editor](#description-editor)).
- **Admin** (admins, `-allow-writes`): a panel, closed until clicked, under the shelves on wide screens and at the bottom on narrow ones. It holds **Edit metadata**, **Remove from library…**, and **Files**: the book's formats, each with **×** to remove it, and **Add a file…** ([A book's files](#a-books-files)).

## Authors, publishers, tags and languages

- **Overview pages** (`/authors`, `/publishers`, `/tags`, `/languages`, `/series`) show a cloud of every value with more than one book, in five text sizes by rank (the top 1%, 5%, 15%, 40% and the rest), so the long tail stays readable. **Most books**, **A–Z** (authors by surname, with a letter bar to jump by) or **Shuffle** orders it; the browser remembers the choice. Hovering an entry, or reaching it with Tab, previews a few of its covers. **Discover**, above the cloud on longer lists, shows a dozen values at random, single-book ones too; **Show others** draws another dozen. Their search box finds every value, single-book ones too, and is fuzzy: besides names that start with or contain what you type, it tolerates typos (`shakspeare`, `hemmingway`), takes words in any order (`doyle conan`) and matches initials (`gkc` → G. K. Chesterton), ignoring case and accents.
- **Filtered views** (`/author/…`, `/publisher/…`, `/tag/…`, `/lang/…`, `/series/…`) use the same grid as the main library. A series lists its books in series order.

### Groups

Groups combine values that mean the same thing without editing any books. For example, `en`, `eng` and `en-US` grouped as "English".

- **Same books from every name.** Every member, and the group name itself, opens the same combined list: `/lang/en`, `/lang/eng` and `/lang/English` all match. Matching ignores case, like Calibre.
- **One entry on overview pages.** A group shows once, and a book carrying several members is counted once.
- **Exclusive membership.** A value belongs to at most one group; adding it to another moves it.
- **Unique names.** Two groups can't share a name.
- **Removing a group.** Removing every member, or leaving one member with no new name, removes the group.
- **Editing.** Groups are edited on any filtered page with **Group…** (needs an admin and `-allow-writes`).
  - Changes are staged locally; nothing is saved until **Save grouping**.
  - Suggestions only offer values that exist in the library.
- **Storage.** Groups live in `<library>/calibrefast-groups.json`.
  - Writes are atomic (a temp file, then a rename).
  - The previous version is kept as `.bak`.
  - If the file can't be read, grouping goes read-only rather than overwriting it.

## Authors

Authors are shown by name everywhere ("Alan A. A. Donovan & Brian W. Kernighan"): the grids, the book popup and the editor. The "Last, First" form is only used for sorting.

- **Several authors** are written `A & B`, as Calibre does: the editor's field, and an uploaded file's creators, split on `&` only. Names are kept as written, and repeats are dropped.
- **Split** (under the authors field) is offered when the authors look written another way, and rewrites them only when clicked; **current** undoes it. Nothing is split by itself, since the guess can be wrong.
  - `;` separates authors: `Hailu, Gebreyesus; Negash, Ghirmai; Chrisman, Laura` → `Gebreyesus Hailu & Ghirmai Negash & Laura Chrisman`.
  - Without `;` or `&`, commas separate authors only if every part is a full name (`Alan Donovan, Brian Kernighan`). Otherwise the comma is inside one name (`Donovan, Alan`).
  - `Last, First` becomes `First Last` (**First name first**). Suffixes (`King, Jr.`) and names with two commas are left alone.

## Search

`/search?q=…` lists matching books on the same grid as the library, answered from memory (it never reads `metadata.db`).

- **Every word must match**, in any of title, author, series, tag, publisher or ISBN: `tolkien hobbit` finds The Hobbit. A word matches the start of a word (`tolk` → Tolkien); words of four letters or more also match inside one. Case, accents and punctuation don't count (`emile` → Émile).
- **`"quotes"`** keep words together; **`-word`** leaves out books that match.
- **One field:** `author:`, `title:`, `series:`, `tag:`, `publisher:`, `lang:` (`fra`, `fr` or `french`), `format:` (`epub`) `isbn:` (a whole ISBN-10 or -13, with or without dashes, or part of one) and `rating:` (`rating:4` is 4 stars or more, `rating:=4.5` exactly 4½, `rating:0` unrated). A bare ISBN works too.
- **Order:** title matches first, then author, series, tag and publisher; a whole name beats its start, which beats a word's start. Equal books are listed series by series, in reading order.
- **Matching authors, series and tags** (those that match every word) are linked above the results, most books first, so `discworld` offers the series page. Each kind shows its first 20; **N more** shows the rest (up to 200, then a count of those left out) and **Show fewer** hides them again.

## Metadata editor

`/book/edit/<uuid>` (needs an admin and `-allow-writes`) writes both `metadata.db` and the book's `metadata.opf`.

**Series:** the series name and the book's number in it (2, 2.5), in this editor, the import queue and merging. Each source offers its value (the library's, the files' Calibre or EPUB 3 series), and names already in the library are suggested. Saving gives the book exactly that series, or none when the name is empty (its number then goes back to 1, as in Calibre). "Next in series" on the home page goes by these.

**Preview Book** in the editor's top bar (and on a book waiting in the import queue) opens the book's EPUB, or else its PDF, in a new tab to look things up (the copyright page, an ISBN, the series). It's a **preview**: your place, bookmarks, highlights and reading status aren't saved or changed, no copy is kept for offline reading, and Back closes the tab (or split view, or window) rather than going back to the editor. In-book jumps in a preview add no history, since browsers only let a page close a tab with a single history entry.

### Nothing is lost by accident

- **Identifiers**
  - Values are kept even with no type (`opf:scheme`).
  - Their `id` attributes (`uuid_id`, `calibre_id`, …) are preserved.
  - `uuid_id`, which `package@unique-identifier` points at, always goes on the identifier holding the book's uuid from `metadata.db`, never on an ISBN or another typed identifier. If no identifier holds that uuid, a Calibre-style `<dc:identifier opf:scheme="uuid" id="uuid_id">` is added first, so Calibre can rebuild its database from the file. Only a second `uuid_id` (as left by older versions on an ISBN) loses its id; values never change.
  - `calibre` and `uuid` identifiers (Calibre's book id and uuid, also in its exports) and an EPUB's `urn:uuid:` package id aren't shown in the editor. Saving keeps the book's own in `metadata.opf` and `metadata.db` as they are.
  - Values containing commas or colons survive, because identifiers are sent as structured data rather than a string.
- **Removing things**
  - A removed identifier, tag or language is crossed out with **Undo** and moved to the end of its list until you apply. For tags and languages that's only the book's own: one added since (typed, or from a pill) just goes, so trying several sources' pills doesn't pile up crossed-out tags.
  - Switching a field to another source crosses out values the new source doesn't have, rather than dropping them.
- **Languages.** A book can have several, kept in order (the first is primary). They're stored as multiple `<dc:language>` entries and ordered links in `metadata.db`.
- **Dates.** A stored date the date picker can't show is kept unless you pick a new one; the page shows a note about it.
- **Leaving the page with unapplied changes** triggers the browser's "Leave site?" prompt.
  - **Leave:** goes without saving.
  - **Cancel:** shows what would be lost and offers to apply it.
  - Half-typed text in the tags or languages box counts as unsaved.

### Editing tools

- **Source buttons** under each field switch its value between:
  - **current:** the existing metadata
  - each **uploaded format:** metadata read from the file
  - **edited:** your own changes. Clicking it also lists that field's changes inline.
- **Compare changes** lists every changed field before and after.
- **Tags and languages are edited as chips:**
  - Type in the box above the chips, then press Enter or **Add**. Commas separate several values; typing a comma doesn't add anything on its own.
  - A field never holds the same value twice (ignoring case): adding one that's already there, or a source or lookup offering it again, keeps the field's spelling. The server drops repeats too when saving.
  - Click anywhere on a chip, except its ×, to edit it in place.
  - The source pills are above the box, so they stay put however many chips there are.
  - **Split ;** breaks tags that were glued together with semicolons. **Split all** does every such tag at once.
- **Autocomplete** for authors, publisher, tags and languages offers only values in your library; languages match by name too.
  - Nothing is preselected, so Enter adds exactly what you typed.
  - ↑/↓ highlight a suggestion; Enter, Tab or a click takes it.
- **Cover dialog:** clicking the cover (it's usually right already) opens every cover the book could have, large enough to compare quality, each with its size in pixels and bytes. A picture is saved as it is when it's a JPEG up to 2560px wide and 5 MB (no re-compression); anything else is converted to JPEG once, scaled down to 2560px wide if wider.
  - **Choices:** the current cover and the first 5 pages of the book's PDF and EPUB, loaded when the dialog opens. Also **Upload image…**, and **Look up cover online**: with an ISBN in the lookup box (the book's own, or one found in its files), it asks Open Library for that ISBN's cover, and it also shows the cover from a kept lookup.
  - **Comparing:** the current cover starts shown large. Click another to see the two side by side (a third replaces the older one; clicking one again hides it). An upload or an online cover is shown next to the current one. **Actual pixels** shows them pixel for pixel.
  - **Use this cover** saves it right away, without **Apply Changes**. **Revert** brings back the previous one.
- **Apply Changes** saves and opens the book page. It's off until you change a field (what the editor fills in or tidies when it loads doesn't count), and off again if you undo your changes.

### Finding ISBNs and looking books up

Both only offer choices. Nothing is saved until **Apply Changes**.

- **ISBNs in the book's files** are listed under Identifiers. For a book without an ISBN they're looked for when the editor opens; otherwise **Find ISBNs in files** looks. **↻ Refresh**, next to the list, looks again.
  - **EPUB:** the package's identifiers, then the text of the first 5 and last 3 chapters, where copyright pages are. An EPUB 3 `dc:source` ISBN is the print edition.
  - **MOBI/AZW3:** the ISBN in the file's EXTH header.
  - **PDF:** the XMP metadata, then the text of the first 5 and last 3 pages, read in the browser with pdf.js. Only those pages are downloaded.
  - **Checked:** ISBN-10 and ISBN-13 check digits, so phone numbers and typos are skipped. A 10-digit number needs "ISBN" shortly before it. Every ISBN is shown as ISBN-13, once.
  - **Ranked:** copyright pages list the print editions too, so ISBNs labelled ebook/e-book/EPUB/PDF/digital come first. Next are those from the files' metadata, then other ISBNs in the text, then those labelled hardcover, paperback, print or audio.
  - **Use** puts one in the ISBN field. If the book had a different ISBN, it's crossed out with **Undo**. ISBNs tried in between aren't kept, and a value is only ever crossed out once.
  - **An unlabeled identifier that's an ISBN** (one with no scheme, a common mix-up) moves into the ISBN field when that's empty and the value is one of the ISBNs found in the files. The search says so, and it's saved like any change.
- **The lookup bar** at the top of the editor searches Open Library two ways:
  - **Search ISBN** searches by the ISBN in the bar's box: that one edition, the likeliest match. The box shows the form's ISBN and follows it; when the book has none, type it there. A valid ISBN (checked before anything is sent) also goes into the ISBN field, crossing out a different one with **Undo**.
  - **Search title & author** searches by the form's title and first author: up to 5 books, best first.
  - **The likely match is ticked for you:** the only one a search finds, or, in a title search, the books with an edition of the form's ISBN (the server compares the ISBN with Open Library's edition lists; it isn't sent). Untick it if it's the wrong book.
  - The ISBN field's search button, and each ISBN found in the files, search by that ISBN.
  - **Matches** are listed with their authors, year, publisher, language and identifiers. **Tick** the right ones: each becomes a source under every field (**Open Library**, **Open Library 2**, …), so their values can be compared and picked one by one. Matches with the same value for a field share one pill there (**Open Library +2**; hover for which). Unticking one takes it away again. Ticked matches stay at the top of the list through a new search.
  - **Compare** shows one match against the current metadata. **Pick fields in the form** ticks it; **Accept all and apply** takes every value it has (never the cover), saves, and opens the book page.
  - **Try Google Books** asks Google for the same book, as one more match to tick. It's offered only when the server has a Google Books API key (`CF_GOOGLE_BOOKS_KEY`), and not with `-no-google-books`.
  - **Try Hardcover** asks Hardcover the same way. It often has the series and its number, genres and a cover. It's offered only when the server has a Hardcover API token (`CF_HARDCOVER_TOKEN`), and not with `-no-hardcover`.
  - A match's identifier pill adds identifiers (ISBN, `olid`, `google`, `hardcover`) without crossing anything out.
  - Open Library's cover, when it has one, is fetched only when you click **Look up cover online** in the cover dialog.
  - **Only on a click:** nothing is sent when the editor opens, on upload, or when an ISBN is found, and each click asks one site at a time. Answers are cached, each site has rate and daily limits, and `-no-lookups` turns lookups off.

### Description editor

- **Two tabs:** an editable formatted **Preview** and the raw **HTML**.
- **Pasting** (e.g. from a shop listing) is cleaned with the same rules the book page uses to display descriptions (bluemonday's `UGCPolicy`):
  - **Kept:** headings, paragraphs, bold/italic/underline, lists, links, tables and images.
  - **Removed:** inline styles, classes, scripts, event handlers and `javascript:` links.
  - Bold and italic done with CSS (`font-weight`, `font-style`) are converted to `<strong>`/`<em>` first, so that formatting survives.
- **HTML tab** edits stay as typed until you click **Clean HTML**.
- **Clear** removes inline formatting, links, lists and headings from the selection.
- Deleting all the text leaves an empty description, not the `<br>` browsers leave behind.

## Uploading

`/upload` (needs an admin and `-allow-writes`):
- Files with the same name and different formats (`Book.epub` + `Book.pdf`) become one book with both formats.
- Multi-file uploads are grouped by book and sent in batches, and large files (on `/upload`, adding formats to a book, and adding files to a placeholder) are split into chunks of at most `-upload-chunk-mb` MB (default `20`), staying under reverse-proxy body limits such as Cloudflare's 100 MB cap.
- Metadata is read from EPUB and PDF files. Afterwards the editor lets you pick each field's value from each format. `metadata.opf` gets the book's uuid as `<dc:identifier opf:scheme="uuid" id="uuid_id">`; the file's own identifiers (an EPUB's `urn:uuid:`, its ISBN) are kept with their ids.

## Duplicates

Uploads and the import queue check the library before adding a book:
- **Same title and authors** (case and spacing aside): a likely duplicate. It isn't added; **Upload anyway** (upload page) or **Add anyway** (import review) adds it.
- **Same title only:** a duplicate only if the library book holds a file identical to one being added (SHA-256). Otherwise it's a different book, added as usual.
- **An identical file** is never added again, override or not.
- The import queue marks books that look already in the library, so you can discard them without opening them. The review page and the library's metadata editor say so at the top, linking the matching books. On review, the check is run again with your edited title and authors when you add the book.

## Merging books

The same book added twice (its EPUB once, its PDF another time, or two copies with different metadata) can be made one book, with every format (`-allow-writes`, admins).

- **Choosing the books:** **Select** in the library's top bar, tick them, **Merge N…** in the bar; or in the bulk editor, tick them and **Merge…**, or **Merge N** on a group of look-alikes. Up to 20 at a time.
- **The merge page** is the metadata editor for the merged book. Each book has a letter (A, B, C…):
  - **The record to keep:** its uuid and link stay, so readers' places and shelves do too. The first book chosen, unless you pick another (the page reloads with its metadata as **current**).
  - **Metadata:** pills under each field are **current** (the kept book's metadata), **B**, **C**… (the others'), and **A epub**, **B pdf**… (what each book's files say). Pick each field as in the editor; the ISBN tools and online lookup work too.
  - **Cover:** any of the books' covers.
  - **Files to keep:** every format any of them has. Where two books have the same format, pick whose file (the kept book's by default; sizes shown). The files are compared (SHA-256): **identical files** when it makes no difference which is kept; otherwise **files differ**, with **Download** on each distinct file (a file identical to an earlier book's says `= A` instead). Hovering a size shows it in bytes.
  - **How they differ:** tags next to each file that differs from the one chosen say how, in a few words: **Same text as A**, **Calibre bookmarks** in red (Calibre's viewer saved its bookmarks inside it; no other reader uses them, so where two EPUBs differ only by that, the page starts with the one without them chosen), **Different cover**, **Different styles**, **Different markup**, **Different title**, **120 fewer words than A**, **Repacked** (only the zip around the same files differs); for a PDF, its page count against A's and a different title or author. The chosen file's tags say what it has more of (**120 more words than B**, or **Calibre bookmarks** when it's chosen anyway). Hover a tag for more, or the Compare link for the whole of it in a sentence. **Compare with A** (EPUB and PDF) opens both files side by side in a new tab:
    - **EPUB:** each file's exact size and SHA-256; the cover each declares inside it; the package metadata fields that differ; the files inside that differ (text, cover, images, styles, fonts, package files, Calibre's `calibre_bookmarks.txt`), or all of them; and the text of the two, word by word, with what's only in one or the other marked in each place it differs. Spacing, paragraph and chapter breaks, ligatures, curly quotes and soft hyphens don't count as differences, so the same book split into chapters differently reads as the same text.
    - **PDF:** both are read in the browser: the page count and document info side by side, the text of every page compared the same way (running headers and page numbers left out), and the first page and each page whose text differs drawn side by side.
- **Merge N books** does it:
  - the chosen files and cover are copied into the kept book's folder; a file of its own that one replaces goes to the Recycling Bin batch as a file of its own (restorable, see [A book's files](#a-books-files)), and its old cover becomes the cover to revert to;
  - the other books go to the Recycling Bin whole, as one batch marked **Merged** that names the kept book. Restoring one brings it back as a separate book; the merged book keeps the files it took;
  - readers' favorites, reading status, places and shelves for the other books are copied to the kept book (the newest status and place win, per format);
  - readers' bookmarks and highlights are tied to the exact file they were made in, so per format they follow only from books whose file is byte for byte the one kept. A book whose file in that format differs (another edition, another scan) keeps its readers' places but not their bookmarks and highlights, which would land in the wrong places. The page says, under each format, whose won't carry over for the file chosen. The kept book's own bookmarks and highlights in a file that's replaced go to the bin with that file. The originals stay with the old books for a restore;
  - the metadata is saved as the editor saves it;
  - links to the merged-away books (their page or popup, the readers, downloads) lead to the kept book from then on, through later merges too. Restoring one from the bin makes its links its own again.
- Afterwards the merged book opens.

## Bulk metadata editor

`/library/edit` (**Bulk edit** in the user menu; admins, `-allow-writes`): every book as a row of a table, to find duplicates and fix metadata across many books.

- **Columns:** title, authors, series, publisher, published, languages, tags, formats, added. Click a heading to sort; click again to reverse.
- **Formats** are the files `metadata.db` lists. A book it lists none for shows the book files in its folder instead (as its page and downloads find them), dashed: Calibre itself doesn't show those. `folder` in the Formats box finds such books. Merging takes their files too, and gives them `metadata.db` rows.
  - While there are any, the toolbar says how many, with **Show** and **Add to metadata.db**. That adds a row for each format whose file is the only one of its kind in the book's folder, named as the file is, so Calibre lists it too. Only the database is modified, and only on a server started with `-allow-writes`. A format with several files in the folder is left alone and named in the result.
- **Filtering** happens in the browser, as you type:
  - the search box matches every column (each word somewhere); the ✕ in it, and in each column's box, clears it;
  - each column's box filters that column: `word` contains it (any case or accent; in tags, languages and formats, any one of them does), `=Fiction` is exactly that, a lone `=` is empty, `!word` doesn't contain it (`!=`: not empty), `sci|fant` either, `<2000` and `>=2010-06` compare dates. The tick box beside each column's name shows only books with nothing in that column, or the default a book gets when nothing was known (title or author `Unknown`, language `und`). Tags, languages, formats, publisher and series boxes suggest the library's values with how many books have each;
  - clicking a tag, language or format in a row filters by it;
  - **Duplicates** shows only books that look like another, grouped: **Similar title** (case, accents, punctuation, a leading "The/A/An" and anything in brackets aside), **Similar title & authors**, or **Same ISBN**. Each group has a **Merge N** link (middle-click or Ctrl/⌘-click opens it in a new tab; the table reloads its rows when you come back to it) on its first row and a **Not Dupe** button on its second (the Edit, Merge and Not Dupe buttons are in the first column, before the tick box and the title, so they're reachable without scrolling sideways);
  - **Not Dupe** marks the group's books as different books: the group no longer shows in any duplicates view. If another look-alike joins it later (a new upload), it shows again. **Duplicates → Marked not duplicates** lists every marked group, with **Unmark** to put it back. Markings are kept in CalibreFast's own database, not the library;
  - **Only selected** shows the ticked books. The filters, sort and duplicates mode are kept in the address, so Back returns to the same view.
- **Many tags or languages:** a cell shows what fits (the first one cut short only if it alone is too wide) and a **+N** button for the rest, which opens them all over the rows below; click a chip there to filter by it, ✎ to edit. Escape or a click elsewhere closes it.
- **Selecting:** tick rows (Shift-click ticks a range), or the heading's box for every book shown. **Edit in table** in the library's selection bar opens the table with those books ticked.
- **Editing one book in place:** double-click its title, authors, publisher, date, tags or languages (clicking a tag or language chip filters instead, so those cells have a ✎ button before the chips). Enter or leaving the box saves; Escape cancels.
- **Editing the selected books** (**Edit…**):
  - **Tags** and **Languages:** the ones the selected books have, with how many have each. Click to remove from all of them; **Add** adds to all; **Replace all with** sets them. Removing `en` removes `eng` too.
  - **Authors**, **Publisher**, **Published:** set for every book (an empty publisher or date clears it).
  - Each book's `metadata.opf` is changed and saved as the metadata editor saves it, with the rest of it as it was. A book the change makes no difference to isn't written. The result says how many changed.
- **Remove…** removes the selected books (the usual confirmation and Recycling Bin).

## Watch folder and import queue

Start the server with `-watch-dir /path/to/folder` (and `-allow-writes`). Books put in that folder are **not** added to the library: they wait for an admin's review.

- **What is taken:** EPUB, PDF, MOBI, AZW3 and DjVu files, in the folder and its subfolders.
  - The operating system tells CalibreFast when something there changes, so an idle folder costs nothing and a new book shows up within seconds. Where it can't (some network and container mounts, or too many folders for the system's limit), the folder is checked every 30 seconds instead; the log and the queue page say so.
  - Some mounts (NFS, SMB, some container bind mounts) accept being watched but never report anything, so books put there aren't noticed. Start the server with `-watch-dir-force-polling` to check such a folder every 30 seconds regardless.
  - A file is taken once it has been unchanged for 5 seconds, so a copy in progress is left alone.
  - Files in one folder with the same name and different formats (`Book.epub` + `Book.pdf`) are one book.
  - Hidden files and folders (`.name`), symbolic links and empty files are ignored. Other files are left where they are.
- **Taken files are moved** out of the watch folder into the queue (in `-datadir`, or `-import-dir`), so the folder shows what is still to come. With `-import-dir` on the library's drive (beside the library, not in it), adding a book moves its files there instead of copying them, which matters for large files on slow disks.
- **The queue** (`/import`, **Review imports** in the user menu, and an inbox icon with a count in the top bar while books wait) lists each book with its cover and files. It updates by itself.
- **Covers are taken from the files** when a book arrives: the cover its EPUB declares, else its PDF's first page when that page is a single picture (a scan, or a cover image). Books already waiting get one when the server starts.
- **Reviewing a book** uses the metadata editor, on the waiting book:
  - **current** is what the files say (the best of each format, as on upload); each file's own values are pills under the fields. A file that says nothing gets its file name as the title.
  - **ISBNs** are looked for in the files right away, and the lookup bar fetches metadata from Open Library (or Google Books, with an API key) to compare and pick from, as in the editor. **Accept all** fills the form; it doesn't add the book.
  - **The cover:** click it for the cover dialog (pages of the PDF and EPUB, an upload, Open Library's cover). A book that already has a cover isn't opened in the browser until you click it. One with no cover yet (an EPUB without a declared cover, a PDF whose first page is text) gets its EPUB's first pictures or its PDF's first page, drawn in the browser, until you choose another.
  - **Add to library** adds the book with the form's values, the chosen cover and all its files, then opens the next book in the queue (or the added book, after the last one).
  - **Discard** deletes the book's files from the queue, after a confirmation. They are not put back in the watch folder.
- **Edit in Table** (`/import/edit`, editors and admins) shows the waiting books in the bulk editor's table: fix titles, authors (split them, or first name first), series, publisher, dates, tags and languages for many books at once, with the same cell menus, double-click editing, Edit… dialog, Split tags and Undo. Edits change the metadata each book will be added with, by **Mass Import** or as its review page starts; what each file says stays on offer on the review page. A **Library** column says whether a book looks already in the library (`new`, `in library`, `same file`), checked again after each edit. Merging and removing are the library's only; **Review** opens a book's review page.
- **Nothing reaches `metadata.db` or the library folder before Add to library.** Leaving the page keeps the book waiting; the review form's edits aren't saved until then (the cover is, and so are edits made in the table).
- Waiting books survive a restart, and can still be reviewed when the server runs without `-watch-dir`.

## Library repairs

`/admin/repairs` (**Library repairs** in the user menu; admins, `-allow-writes`): fixes for `metadata.db` that a library shouldn't need, for books added by older versions of CalibreFast or changed outside Calibre. Nothing runs by itself, at startup or otherwise: **Check the library** looks at every book's files (slow on a big library), lists what each repair would change (both are always listed, with "Nothing to repair." when there's nothing), and each has its own Repair button. Only the database is modified; no file is renamed, moved or removed.

- **File names Calibre can't find**: a format whose `data.name` isn't its file's name. The repair points it at the one file in the book's folder with that format's extension; a format with no such file, or several, is left alone.
- **Books with files metadata.db doesn't list**: a book with no formats in `metadata.db` whose folder holds book files. The repair adds a row for each format with exactly one file. The bulk editor shows and repairs these too.

## A book's files

A book has one file per format (EPUB, PDF, MOBI, AZW3, DJVU), as in Calibre. On its page or popup, admins on a server with `-allow-writes` see its **Files**:

- **Add a file…** takes one or more files, one per format. A file byte for byte the same as the book's own in its format is left out (there's nothing to add). The rest open the merge page, with the book and the new files side by side:
  - **Add files, keep metadata** at the top adds them as they are, with the book's metadata: usually all that's needed. Below it, the usual merge editor: pills under each field are **current** (the book's) and **New epub**, **New pdf**… (what the new files say); the new files' cover can be picked; and where the book already has a file in a format, **Files to keep** chooses between **current** and **New** (the new one by default). Replacing a file sends the old one to the Recycling Bin; readers keep their places in it, but their bookmarks and highlights in it go to the bin with it.
  - **Books they may belong to:** the new files are checked against the rest of the library as an upload is: same title (and authors), same ISBN, then file hashes. A book holding an identical file is shown with **Merge it into this book** (the merge page, keeping this book), and the files can't be added here as well. Other look-alikes are listed to check.
  - **Discard new files** deletes them instead. Until added or discarded they wait in the import queue (`/import`, marked **New file for “…”**), so an upload left half-done isn't lost.
- **×** on a format moves that file to the Recycling Bin, with readers' places, bookmarks and highlights in it; the book keeps its other files. The result offers **Undo**. On the book's only file, **×** warns that removing it removes the whole book, and asks as **Remove from library…** does.
- **In the Recycling Bin** a removed or replaced file is listed under its book with **Restore EPUB** (etc.), which puts the file and its readers' data back, as long as the book is in the library and has no file in that format now (remove that one first).

## Removing books and the Recycling Bin

Admins on a server with `-allow-writes` can remove books from the library. Nothing is deleted: removed books go to the Recycling Bin, and only the server's owner can empty it.

- **Removing one book:** **Remove from library…** in the **Admin** panel, on the book's page or popup.
- **Removing several:** **Select** in the top bar of the library, a filtered view or search results (or, on a touch screen, a long press on a book, which selects it too), then tap the books (a tick shows on each, and the choice survives scrolling) and **Remove N from library…** in the bar at the bottom. **Clear**, Escape or unticking the last book leaves selection. Books on the Discover page can be selected the same way (Ctrl+click or a long press), from any of its rows, for Add to shelf, Update covers and Remove; Merge and Edit in table are left to the library. The same bar offers **Merge N…** ([Merging books](#merging-books)) and **Edit in table** ([Bulk metadata editor](#bulk-metadata-editor)); the bulk editor can remove books too.
- **Hard to do by accident:** the confirmation lists every book, explains what happens, and its button only works once `delete` is typed. Enter cancels until then.
- **Undo:** the confirmation's result offers **Undo**, which puts everything straight back.
- **What a removal does:** it's one batch in the bin (`-recycle-bin`, by default `<datadir>/recycle-bin/<batch>/`), made before anything changes:
  - `metadata.db`: a copy of the library's database just before the removal;
  - `books/<id>/`: each book's folder, moved there whole (files, `metadata.opf`, cover);
  - `batch.json`: when, by whom, and each book's title, authors and place in the library;
  - `reader-data.json`: every reader's bookmarks, highlights and notes, reading positions, reading status, favorites and shelf entries for those books.

  Then the books' rows go from `metadata.db` (with the authors, publishers, series and tags no other book has, as Calibre does), and their folders (and author folders left empty) from the library. If any step fails, nothing is removed. Readers' data stays in CalibreFast's database too (removing a book doesn't touch it), so it's there again when the book comes back; a restore also adds back from `reader-data.json` any of it that's gone since, without overwriting anything newer. The bin page shows how much each book has.
- **Restoring** (`/recycle-bin`, **Recycling Bin** in the user menu): every batch, newest first, with **Restore** per book and **Restore all**. A book comes back with its id, uuid and folder, its rows copied from the batch's `metadata.db`. Authors, tags and so on are matched by name, and added back if the library no longer has them. Whatever else changed in the library since is kept. A book whose folder is back in the library already, or whose files were emptied from the bin, isn't restored.
- **Emptying** is only possible on the server, so a stolen admin session can't remove the backups too: `CalibreFast -datadir … -empty-recycle-bin 30d` deletes batches removed more than 30 days ago (`0`: all), or delete batch folders by hand.
- **Rolling the whole library back** by hand (e.g. after many removals): stop the server, copy a batch's `metadata.db` over the library's, and move each `books/<id>/` folder back to its `path` from `batch.json`. Changes made after that batch are lost, so restoring from the page is usually better.

## Accounts, favorites, progress and shelves

- **Accounts:** password, or GitHub/Google sign-in. Admins manage users at `/admin/users`. See [SECURITY.md](SECURITY.md) for who can do what.
- **Editors** (the **Editor** box on `/admin/users`) edit the library as admins do (upload, metadata, covers, merging, files, removing books, the import queue, placeholders) but can't manage users or the server's settings (groups, featured entries, home page tags, library repairs).
- **Activity** (`/admin/activity`, admins): every change made to the library from the web, newest first, by whom, filtered by user. **Undo** puts back what one change replaced; with a user chosen, **Undo all of this user's changes since…** undoes theirs from a moment on, newest first. A change someone else has changed again since is left alone and listed as such. Undoing removes nothing for good either: books it takes out go to the Recycling Bin, and the undo is listed and can be undone. A merge's undo brings back the merged-away books and the files the merge replaced (the files it copied into the kept book stay there).
- **Server** (`/admin/server`, admins only; editors and users get a 404): the version running and since when, API budgets, storage, **Backups** (the app database daily and `metadata.db` weekly when it changed, the newest 7 of each: list, **Back up now**, **Download**; see [DEPLOY.md](DEPLOY.md#backups-and-restoring)), and **Stop server**. It stops cleanly (requests in progress get 30 seconds to finish, the databases close). Under the systemd unit in `deploy/systemd/`, the server is pulled, rebuilt and started again, and the page reloads when it's back; otherwise it stays stopped. See [DEPLOY.md](DEPLOY.md).
- **One-time links** (`/l/<token>`), created on `/admin/users`:
  - a **sign-in link** for an existing user
  - an **invite** to create an account, optionally as an admin, even with registration closed

  They work once, expire after 1 hour / 1 day / 7 days, can be revoked, and aren't used up by chat link previews.
- **Favorites and status:** the book popup has ★ Favorite above the cover and, at its right, Save (the cover's bookmark, for touch screens too) with a menu of every status (not reading / saved / reading / paused / finished / dropped). Saved is stored as `wanted`. Paused is a book set aside to come back to; Dropped, one stopped for good (Hardcover's Paused and Did Not Finish). Lists are at `/me/favorites`, `/me/saved` (the old `/me/wanted` redirects there), `/me/reading`, `/me/paused`, `/me/finished` and `/me/dropped`.
  - **Arrange the books:** Favorites, Saved and Finished have **Edit** (the pen) beside the list's name in the page heading: every cover shows at once, in a grid, to drag into place as on the home page (the heading says **Editing** and has an ⓘ with how it works, there while you scroll; above the covers, "Changes are saved as you go") (press and hold on a touch screen; the keyboard works the same way), Select several covers to move them at once, as on the home page (tap or click them; Shift + click for a run), then drag any of them; the selection bar has **Clear**, **Move to start / end** (and, on a shelf, **Remove from shelf**) for the whole selection. On Favorites, Edit also arranges your favorite authors, series and tags, publishers and languages above the books, each section on its own (the carousels are laid out whole while editing); a favorite added since goes first in its section. Every move is saved; the check mark shows the grid in the new order. Until you arrange a list, Favorites and Finished are newest first and Saved is oldest first; afterwards a book added since comes first on Favorites and Finished and last on Saved, and a book that changes status loses its place (Reading is always most recently read first).
  - **Favorites not in this library:** a favorite author, series, tag, publisher or language this library doesn't have (brought by an account import from a server that had it) still shows on `/me/favorites`, in its place, marked **Not in this library**: no link, and a ✕ to take it off. Edit arranges it with the rest. Once the library has it, it shows as any other. Recommendations, Discover's "New from what you follow" and the ★ on other pages pass it by.
  - Turning a page in a reader marks a book as reading; reaching ≥ 97% marks it finished. Starting a book you saved takes it off Saved, and reading a paused one resumes it (the same read, in reading stats). A dropped book stays Dropped however much of it is read: only you take it off. Dropping records no finish.
  - **On the covers** (with a mouse): hovering a book in the grid shows ☆ Favorite in the top left, and in the top right a button that depends on the book's status: not reading, a bookmark that adds it to (or removes it from) Saved; reading, ▶ to open the reader in the format you last read; paused, a pause mark; finished, a check mark; dropped, a ✕. Each status also has its own ring around the cover: dashed for saved, solid for reading and finished, double for paused, dotted for dropped. On touch screens use the popup's Save button and menu.
  - In the grid, books you're reading have a ring and a bar along the bottom showing how far along you are.
  - The popup shows where you are and when it was saved, e.g. "Page 5 of 25 · synced 2 minutes ago from Kobo Clara" (EPUBs show a percentage). The newest position wins, from the web readers or a KOReader device.
  - Automatic changes only move forward and never override a status you set yourself.
- **Readers** (EPUB, PDF and comics) share their controls:
  - **Bars.** A top bar (back, title and chapter, bookmark, contents, settings) and a bottom bar (previous/next, a scrubber, the position). A tap or click in the middle of the page hides and shows them; turning a page from the page hides them. Escape does the same, and Tab brings them back for the keyboard. While they're hidden the position stays in small print at the bottom.
  - **Turning pages:** tap or click the left or right third, swipe (EPUB), the wheel, ←/→, PageUp/PageDown, Space/Shift+Space. Right-to-left EPUBs turn the other way.
  - **Themes:** light, sepia, dark and black, or the system's light/dark setting (the default). Dark themes recolour an EPUB's text and backgrounds and leave its images alone. PDF pages keep their own colours in every theme: recolouring them would spoil photos and scans.
  - **Sidebar:** Contents (the current chapter is marked), Bookmarks, and for EPUBs Search.
  - **Settings are per device** (a phone and a desktop want different sizes).
- **EPUB settings:** font (the book's own, serif, sans-serif, monospace: fonts already on the device, nothing is downloaded), size, line spacing, margins, alignment, hyphenation, and pages or continuous scrolling within a chapter.
- **EPUB search** (the magnifier, or Ctrl/⌘+F) goes through the book a chapter at a time and lists matches with their chapter and page. Choosing one goes there and highlights it; Back returns.
- **PDF reader:**
  - **Sharp at any zoom,** on any screen: pages are drawn at the screen's own resolution and drawn again whenever the zoom changes.
  - **Zoom:** pinch (it zooms around your fingers), double-tap or double-click to zoom in on a spot and again to fit, Ctrl/⌘+wheel or a trackpad pinch, `+`/`-`/`0`, and Fit page, Fit width and 100% in the settings. Zoom goes from half the fitted size to 1000%. The fit is remembered; zooming by hand lasts until you leave the book.
  - **Moving a zoomed page:** drag with a finger, scroll, or drag with the mouse anywhere that isn't text.
  - **Turning pages:** as above, plus swipe. While a page is zoomed wider than the window, swipes and taps move and don't turn. A taller page (Fit width) scrolls with the wheel, Space and PageDown, and turns at its end. Home/End go to the first and last page.
  - **Magnifier** (mouse only; the button in the top bar, or `M`): a lens follows the pointer and shows what's under it, drawn from the PDF at 2.5× (the wheel changes that, from 1.5× to 8×), so a scan's small print is readable without zooming the page. Esc or `M` turns it off.
  - **Text** can be selected and copied. **Links** work: web links open in a new tab, links within the document go there and Back returns.
  - **Two pages side by side:** on when the reader opens in a window wider than tall, off in a taller one, and following the window as it turns until you tick or untick it yourself (which then holds for that visit, in either shape). **First page on its own** (on by default) keeps a cover from pushing every later pair off by one. **Right to left (manga)** puts the first page of a pair on the right and reverses what "forward" means for taps, swipes, the arrow keys, the bottom bar's buttons and the scrubber; it applies to single pages too.
  - **Contents** marks the current chapter; scanned and CJK PDFs get the fonts and character maps they need from the server.
- **Comic reader** (CBZ and CBR; **Read CBZ** on a book's page):
  - **Zoom, moving a zoomed page, turning pages, two pages side by side and the magnifier** work as in the PDF reader. 100% is one pixel of the picture to one of the screen.
  - **Manga mode:** **Right to left (manga), for this book** in the settings reads it right to left, as the PDF reader's does, and is remembered for that book on this device. Until you choose, a comic opens right to left when its `ComicInfo.xml` says so or it has a tag starting with "Manga".
  - **Double-page spreads** (a picture wider than tall) show on their own, with two pages side by side too.
  - **Contents** lists the comic's folders of pages (chapters), when it has more than one.
  - **Your place and bookmarks** are saved as in the other readers. A comic's place isn't synced with KOReader, and reading a comic isn't sent to Hardcover (its reading status here still follows it). CBR files are repacked by the server for reading, once; the library's file isn't changed. Comics aren't kept for reading offline.
- **Highlights and notes** (EPUB, and PDFs that have text):
  - Select text and a small toolbar offers six colours, **Note** (highlights and opens the note editor) and **Copy**.
  - Tap or click a highlight to change its colour, edit its note or delete it.
  - The sidebar's **Notes** tab lists them in book order, with chapter and page; choosing one goes there, and Back returns.
  - They stay on the same words whatever the font size, layout or zoom.
  - Kept in the browser and, when signed in, synced: an edit or delete on one device reaches the others, and the newest change wins. Not signed in, they stay on that device.
  - Scanned PDFs have no text to select, so they can't be highlighted yet.
  - **KOReader:** **Notes → KOReader** exports them as the annotations file KOReader imports, and imports the one KOReader exports ([KOREADER.md](KOREADER.md#highlights-and-notes)). Neither direction deletes anything.
- **EPUB reader opens quickly, then keeps the book:** it reads only what the first page needs, then fetches the rest of the book in the background. Page numbers and search work once the whole book has arrived.
  - **Offline reading:** the book is kept in the browser, so reopening it needs no download. On HTTPS (or localhost), a kept book also opens with no connection to the server.
  - **On this device:** under a book's Read and Download buttons, a **Keep offline** split button says whether its EPUB is kept in this browser (and how big it is, in the line under it). The button keeps it for good (**Kept offline**) or goes back to keeping it while reading; its menu chooses:
    - **Keep while reading** (the default): kept once opened, dropped after a week unopened, or when its status goes back to not started.
    - **Keep on this device:** downloaded right away and never dropped for age or status.
    - **Never keep on this device:** removes a kept copy, and the reader keeps none, nor is it downloaded ahead of time. **Remove** on a book in `/preferences`' **Storage on this device** sets this too (you likely removed it for a reason: its size, or not reading it offline); set it back here to have the book kept again. **Remove all books from this device** only clears what's kept.

    The setting is per user and per device. Kept books get a small download badge in the cover's top-right corner, on the library's cards and the home page's rows.
  - **With no connection**, any other page shows the **Reading** page as last seen online. Under **Reading**, then **On deck / Saved for later** (the books Discover's row shows, or all those downloaded ahead of time if more), the books kept on this device show their covers and open in the reader. The rest of each list fold away under **N more not on this device**; opened, they're dimmed placeholders, and clicking one shows its popup, which checks for the server (every few seconds, with a throbber) and, once it answers, loads the page asked for with that book's popup open. Books kept here on neither list come under **Also on this device**. The same page shows when a proxy in front of the server says it's down (502–504, as while it restarts). The page checks for the server every 15 seconds (and on **Try again**), and once it answers, loads the full page that was asked for.
  - **A page already open when the connection goes** stays as it is. Books kept on this device still open in their popup, with their details and cover thumbnail (kept with the book, refreshed whenever it's opened online). Any other book's popup says it can't be loaded, checks for the server (every few seconds, with a throbber) and opens the book once it answers, and offers **Switch to offline mode**, which shows the offline Reading page until the server is back and then returns to the page, the book open.
  - **Favorite and reading status work with a slow or missing connection.** If the server's controls in a book's popup haven't arrived within a moment, they're shown as this device last knew them (shelves wait for the server). A favorite or status change, there or on a cover, shows at once and is sent as soon as the server can be reached, from any page; it's never undone for want of a connection. Several changes to the same thing before it's sent go as one (the last). The newest change wins, wherever it was made: a change made on a device while offline doesn't undo a later one made on another device before it synced (unfavorite offline, then unfavorite and favorite again elsewhere: it stays a favorite), and the device then shows the later one.
  - **Installing:** CalibreFast is a web app that can be installed. Chrome on Android offers **Install app** (or **Add to Home screen**), and desktop Chrome offers an install button in the address bar. It then opens on its own, without the browser's bars, on the library, or with no connection on the Reading page above. This needs HTTPS (or localhost) and a signed-in session, as the manifest names the library.
  - A kept book is removed when it hasn't been opened for a week, when it's set back to **Not reading**, or when you sign out.
- **Reading position and bookmarks:** kept in the browser and, when signed in, synced to the server, so another device can resume.
  - The newest position wins.
  - Changes made offline are pushed when the connection returns.
- **Hardcover:** each user can link their own Hardcover account on **Device and Hardcover sync** (`/me/sync`, in the account menu). They choose **Link Hardcover**, enter the code it shows at hardcover.app/link, and approve CalibreFast; the page updates by itself. Linking shares nothing: they turn on **Sync to Hardcover** on each book they want tracked there (or choose to share every book, from then on, and turn **Sync to Hardcover** off on any they want left out). For a shared book, Saved, Reading, Paused, Finished and Dropped become Want to Read, Currently Reading, Paused, Read and Did Not Finish on Hardcover; how far along they are (as pages) and the dates they started and finished go too only if they tick those. Nothing about a book they haven't shared is sent, not even to look it up. It only sends: nothing on Hardcover is deleted or copied back. Each shared book's page says how it stands: sent (as which Hardcover book), waiting, being retried and why, or not found. When Hardcover couldn't find a book (by ISBN or a `hardcover` identifier) or found the wrong one, **Find on Hardcover** (or **Wrong book? Choose another…** in its menu) searches Hardcover by title or a pasted hardcover.app link, and **This one** sends it as that book. Any user can do this: it's their own match, for their own sync, and leaves the library's metadata alone. A placeholder (a book not in the library yet) can be synced too: Saved, it goes to Want to Read. The first user to find it on Hardcover (by its ISBN, or choosing it from the search, which opens by itself when it isn't found) sets its Hardcover book for everyone; after that only an editor can change it, from the same search or the placeholder editor's **Hardcover** field. When the book arrives in the library, its sync carries over. The sync page lists the books shared (or, sharing every book, those left out), and those that need attention. **Unlink** signs CalibreFast out of Hardcover and forgets the choices.
- **KOReader progress sync:** KOReader devices can use CalibreFast as their Progress sync server (`<server>/kosync`), signing in with a sync key from **Account → Device sync**. See [KOREADER.md](KOREADER.md).
- **OPDS catalog:** reading apps (KOReader, Moon+ Reader, Thorium, …) browse, search and download the library at `<server>/opds`, signing in with the same sync key. Books downloaded this way are matched by Progress sync at once. See [OPDS.md](OPDS.md).
  - Positions move between devices and the web readers, newest first. EPUB positions land on the same chapter, and usually the same paragraph.
  - Reading on a device marks a library book as reading or finished.
  - Books outside the library still sync between devices.
- **Bookshelves** (`/shelves`):
  - Each shelf is a card with its first four covers, its count and description, in three sections: **Your shelves**, **Global shelves** and **Shared by readers**. With more than 8 shelves, **Find a shelf** filters them by name and description.
  - Personal shelves are private to their owner, unless the owner ticks **Share with everyone** (in **Edit…**): then everyone who can browse sees it, read-only, with the owner's username, and can pin it. Unsharing it (or the owner's account being disabled or deleted) makes it private again and takes it off other people's home pages.
  - **Helping with a shelf:** the owner of a shared shelf invites other users by username, under **People who help** in its **Edit…**. An invited user gets a notification and answers under **Invitations** at the top of `/shelves`: **Accept**, **Decline**, or **Decline and block** (no more invites from that user; **Blocked from inviting you** at the bottom of `/shelves` undoes it). A member adds, removes and arranges the shelf's books (from the book popup, a selection in a grid, and the shelf's Edit), and finds it under **Shelves you help with**, with **Leave**; the name, description, sharing, members and deleting stay the owner's, who can withdraw an invite or remove a member. Unsharing withdraws unanswered invites; members keep their access. Limits: 20 invites a day per user, 50 unanswered at once, 25 members and invites per shelf.
  - **Shelf invites** (admins, in the user menu: `/admin/shelf-invites`): every invite and what came of it (sent, refused and why, accepted, declined, blocked, unblocked, withdrawn, removed, left), with a summary of senders over the last 30 days. Senders someone blocked, often refused, or mostly turned down are flagged. Kept for a year, also after the accounts or shelves are deleted. Disable an account that sends unwanted invites on **Manage users**.
  - Global shelves are visible to everyone and edited by admins and editors.
  - **Readers' shelves** (admins and editors, on `/shelves`): other users' own shelves, read-only, to pick ones to make global. A shelf marked **Private** (Edit…) is left out for editors and can't be made global by anyone but its owner; admins still see it. Private and shared are one or the other.
  - **Make global** (a shelf's page): an admin or editor makes one of their own shelves global, and an admin any reader's that isn't private. It keeps its link, books and order; its former owner keeps editing it and its helpers keep editing its books, and both are notified and asked to keep it tidy. Its sharing and pending invites go.
  - A global shelf's **People who edit it** (Edit shelf, admins and editors): remove the reader it was made from or any helper, and add helpers by username (they're notified). Helpers can leave.
  - Books are added from the book popup's Shelves section, or several at once: a Ctrl+click or long press on a book in any grid, then **Add to shelf…** in the bar at the bottom, which lists your shelves (and global ones, for admins) and can make a new one. Up to 500 books at a time.
  - **Edit…** (on `/shelves`) and **Edit shelf** (in a shelf page's top bar) rename a shelf, change its description, share it, or delete it. A shelf's description shows under its name on its page.
  - **Pin to home** (on `/shelves` and a shelf's page) puts a shelf on your home page. Admins **Feature** global shelves for everyone's home page and set their order in the Featured list at the top of `/shelves`. You order your own shelves on `/shelves` with **Arrange**: drag the cards about, or use their ⋯ menu or the keyboard.
  - **Sort by** on a shelf's page: **Shelf order** (as arranged; the default), **Recently added to shelf**, title, author, series, published or rating. A whole series on a shelf goes after the books in the other orders. This browser remembers the choice per shelf.
  - **Arrange a shelf's books:** a shelf you can edit (your own; global ones for admins) has the same **Edit** in its page heading as the lists above, in **Shelf order**. The selection bar there also has **Remove from shelf**, for the selected books (or whole series). Its home page row follows the same order. Until arranged a shelf is oldest first; a book added since goes last.

## Moving an account to another server

A user can take everything they keep in their account from one CalibreFast server to another: **Export** on the old one, **Import Account Data** (Account → **Import / Export account data**, `/account/move`) on the new one. The new server's library may be a copy of the old one's (the same book uuids) or a different library.

- **Export** (Account → **Export your data**, `GET /account/export`): favorites, reading statuses, places in books, bookmarks, highlights and notes, reading stats (time and pages read per day, when books were started and finished), the user's own shelves (with their order, descriptions, Private and pins), favorite authors, series, tags, publishers and languages, tag and series pins, hidden "More in" tags, the Discover layout, the time zone and Preferences. Positions and dates go as they are, so every list keeps its order. Each book carries what another server needs to find it: title, authors, ISBNs, series and number, Hardcover ids, and the KOReader fingerprints of its files. What's left out is in [SECURITY.md](SECURITY.md#moving-accounts).
  - **In parts.** Cloudflare's free plan refuses an upload over 100 MB, and other proxies have limits of their own. So an export comes in parts of at most 50 MB (not a user choice; `?part_mb=`, 1 to 95, still works). An account that fits in one part downloads as `calibrefast-account-<date>.json`; a bigger one as a `.zip` of `calibrefast-account-<date>-part-01-of-03.json` and so on. Downloads have no such limit, only uploads.
  - **Each part stands on its own:** its own header, the user's shelves, and a share of the books (the account-wide settings are in part 1). Parts can be imported alone, in any order, on separate visits. A book is never split between parts, unless its rows alone are bigger than one part; then its highlights, reading activity and the like are spread over the next parts, and import adds them up.
  - One export at a time per user, and at most 6 an hour.
- **Import** (`/account/move`): choose the `.json` parts (several at once). A `.zip` is unzipped in the browser (JSZip), and the page sends each part as a request of its own, so each stays under the proxy's limit. A confirmation (one checkbox) comes before anything is imported; afterwards the user lands on the home page. The page shows this server's limits and how much of them the user has used.
  - **Preview** first, writing nothing. Each book is matched against this library, the first that fits winning:
    1. the same uuid (also a book merged into another since): **exact**;
    2. the same uuid as a placeholder here;
    3. the same file (a KOReader fingerprint this server knows): **exact**;
    4. an ISBN that only one book here has (placeholders' ISBNs count);
    5. the same title by one of the same authors, as placeholders are matched (case, punctuation and a subtitle on one side aside); more than one such book is **ambiguous**;
    6. nothing: the book becomes one of the user's own placeholders (below).

    A book the old server itself no longer knew (gone from its library and recycling bin, and not named in its activity log) is exported as **unknown**: only the first two steps apply to it, and otherwise its reading time and finished dates come over under its old id, counting in reading stats but not listed as a book, as on the old server. The preview counts these in one line. (Imports made before this turned each one into an "Unknown book" placeholder; those are removed on upgrade, their stats kept.)

    It counts the books in each group and shows each match that isn't exact beside the book it found. Title matches start ticked; unticking one keeps it as a placeholder of the user's own. An ambiguous book lists the candidates to choose from. It also says how many preferences, favorites and shelves would be added, whether it's the same library, and which parts of an export are still missing ("part 2 of 3 missing").
  - **Apply** adds and never deletes. Favorites are joined; a status or a place in a book goes in only if it's newer than the one here; highlights and bookmarks are added, skipping those already here; reading stats are never counted twice: a day's reading on one browser keeps the most pages and time of the two, never their sum, and never less than it had; shelves are matched by name among the user's own, or made, and take at most 10,000 books; a preference is set only where the user has none here. A book matched any way but exactly keeps its percentage but not its place, which in another file would open on the wrong page. Applying the same part again changes nothing, and a part that failed can be sent again alone.
  - **In batches:** a part is written about 200 books at a time, so the server keeps answering everyone else meanwhile. A part that fails partway may be partly stored; sending it again completes it, at no extra allowance. One import or preview runs at a time on the whole server, counted from when its upload has finished, so a slow connection doesn't hold up anyone else; the page waits its turn.
  - **Order:** into an empty list (the usual move), every list sorts as it did on the old server. Into one with books already, the imported books go after them, in their old order, the same for every part of one export. (A list whose books were never arranged by hand, sorted by date, is first given the places it shows, so the imported books follow it in Favorites, Saved, Finished and on shelves alike.)
  - **Limits**, set by the server ([DEPLOY.md](DEPLOY.md#moving-accounts-between-servers)): the largest part one request may send (95 MB by default); how much one user's imports may store in all (250 MB by default; only what was actually written counts, so importing the same file again costs nothing, and deleting what was imported doesn't give it back; an admin can reset it on the user's page); and how many placeholders of their own a user may have (20,000). One import or preview at a time per user, at most 30 imports and 30 previews an hour. A part that could pass what's left of the allowance is refused before anything is written; its preview says so, still showing which books were found. Books, rows or shelves past a cap (books per part, rows per book, shelves, books on a shelf, text too long) are refused and listed with the reason in the preview; the rest of the part is imported.
- **Books this library doesn't have** (a user's own placeholders): a book the import couldn't match keeps the user's data under its old uuid, with its title, authors, ISBNs and series.
  - **Private:** only its owner sees it (and admins, below). It's in their lists (Saved, Reading, Finished, Favorites, their own shelves, Discover's rows, reading stats) as a card like a placeholder's, marked **Not in this library**, opening `/me/missing/<uuid>`; anyone else gets a 404 there. Its owner can change its status and favorite, and put it on their own shelves. It isn't sent to Hardcover.
  - **In Saved** they go after the books in the library, in their own order, as placeholders do. Elsewhere they keep their place.
  - **Hidden on their own:** **Preferences → Show my books from another server that this library doesn't have** (on by default). Hiding placeholders covers only the library's, not these: a book the user wanted matters more than one the server merely lacks.
  - **Filled by themselves** when the library gets the book (added, edited to have its ISBN, or merged): the same uuid, else the same ISBN, else the same title by one of the same authors, and only when exactly one of the user's placeholders matches and no other library book does. The user's data moves to the book, which takes the placeholder's place in their lists (its place in the book kept as a percentage), and a notification says so.
  - **Filled by hand:** `/me/unmatched` (linked from Preferences) lists them; search for a library book or a placeholder and **Use this book**. A placeholder's page has the same.
  - **Delete** removes it and all the user's data about it, after a confirmation.
  - **Admins** see them too, on `/missing` → **Users**: the same book across users grouped (by ISBN, else title and a shared author), with who has it and their status, progress, and how many highlights and bookmarks; a group's page shows their data in full. **Use a library book** fills every user's in the group with it; **Make a placeholder** makes one placeholder for the library (in the main `/missing` list for editors), so the users' data follows it when the book arrives. Both are in the edit log, and every user affected is notified. Admins can't delete a user's placeholder or its data; only its owner can. Editors don't see the section.
- **Deleting an account** (Account → **Delete account**): the account is signed out everywhere and kept, locked, for the server's grace period (`-account-delete-grace`, 7 days by default), during which an admin can restore it with everything in it; then it's deleted for good. The Delete section says how long, and offers **Export my data first**. After deleting, a page shows a link that exports the account's data until it's deleted for good, in the same 50 MB parts. It's shown only once, and anyone who has it can download the data. With a grace period of 0, the account and its data are deleted at once: no restore, no link, so exporting first is the only chance. An admin's Delete on `/admin/users` is immediate, as before.
