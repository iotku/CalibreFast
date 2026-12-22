# How CalibreFast should feel

Rules for anyone changing the interface, agents above all. [SECURITY.md](SECURITY.md) says what UI code must never do; this says what it should feel like: **fast, few clicks, motion that explains and never waits.** The CSS mechanics (tokens, shared components, breakpoints) are in CLAUDE.md; this is the why and the budgets.

## Who it's for

The person who knows the app and uses it every day comes first: dense pages, quick paths, accelerators, bulk actions. Everyone else (a family member who only reads) still has to be able to do everything, through visible controls with plain labels. Accelerators sit on top of the visible path; they never replace it.

## When goals conflict

In this order:

1. **Safety**: SECURITY.md, and never losing someone's data or reading by surprise.
2. **Perceived speed**: the screen answers at once.
3. **Fewer clicks**: no step that doesn't need to be there.
4. **Looks**: polish, consistency, motion.

So a faster flow beats a prettier one, and a one-click action beats a tidier screen, but neither may risk data.

## Speed

These are budgets, not wishes. A change that misses one says so in its PR.

- **Every click and key press shows a response within 100 ms**: a pressed state, the change itself, or (only for something slower) a throbber. Never show a spinner before 100 ms: a quick answer that flashes a spinner first feels slower than one that doesn't. The book popup is the model (`LOADING_DELAY_MS` in `web/modal.ts`).
- **Optimistic by default.** Marking a book (star, Saved, status, shelves, reordering) changes the screen first and tells the server after. If the server refuses, put the screen back and say why, in words. Star, Saved and status are also queued, so they survive going offline, and shown by the sync icon (`noteMark` in `web/pending-marks.ts`, `sendNoted` in `web/user.ts`); a shelf change is put back if the server can't be reached; follow that pattern rather than awaiting the request before painting.
- **Nothing jumps.** Reserve the space before the content arrives: fixed cover aspect ratios, skeleton cards (the grid draws empty cards for rows it hasn't fetched), set heights for strips that load late. Content loading in must not push what the user is looking at.
- **Fetch on intent.** When the next step is likely, start it: hover and focus preload the book popup, pointing at **Shuffle** fetches the next sets' covers, ←/→ fetch the neighbours. Cancel what scrolls away, and keep a limit on requests in flight so covers never starve the page's own data. The server may be on a sleeping HDD behind HTTP/1.1 (see [notes/Performance.md](notes/Performance.md)): spend requests where they count.
- **Weight.** No new library in `static/vendor/`, and no shared bundle between entries, without asking first. One script per page, no import waterfalls (ARCHITECTURE.md, Frontend). Ask before adding a request to every page load.
- **Don't make the server wait for the screen, or the screen for the server.** Render what's known now (from the page, the cache, local state), fill the rest in when it comes.

## Motion

Motion is for explaining a change (where a thing came from, where it went, what replaced what), never for decoration, and it never holds anything up.

- **The result is usable on the first frame.** A click on a moving thing works; input is never locked until an animation ends; nothing waits for `transitionend` before doing its job.
- **Animate `transform` and `opacity`.** They run on the compositor and stay smooth while the page works. Don't animate `width`, `height`, `top`/`left` or `margin` (a progress bar's width is the exception). Avoid `transition: all`.
- **Durations come from the tokens** in `web/css/scales.css`; `TestMotionUsesTokens` fails on a raw one:

  | Token | Value | For |
  |---|---|---|
  | `--duration-fast` / `--transition-fast` | 120 ms | hover, press, fades, anything leaving |
  | `--duration-normal` / `--transition-normal` | 200 ms | something arriving or moving into place |
  | `--duration-slow` | 400 ms | a loaded image or answer replacing its placeholder |
  | `--duration-pulse` | 1.2 s | one cycle of a looping busy indicator |
  | `--duration-linger` | 2.2 s | a flash that draws the eye, then fades by itself |
  | `--duration-wait` | 100 ms | the delay before a stand-in or throbber shows |
  | `--duration-recoil` | 260 ms | a dragged row springing back (kept in step with `RECOIL_MS`) |
  | `--ease-out` | | things settling into place |

  Exits are faster than entrances: what leaves uses fast. Nothing the user waits on (a popup opening, a page appearing) takes longer than normal. If none fits, add a token with a comment saying what it's for, not a raw value.
- **Reduced motion** (`prefers-reduced-motion: reduce`): no sliding, scaling, rotating or springing; short opacity fades may stay. Direct manipulation (dragging, flicking a row) is the user's own movement and stays as it is. Every stylesheet that moves things has a reduced-motion block; `TestReducedMotionCovered` checks.
- **JavaScript that times itself to CSS** (a `setTimeout` waiting out a transition) names the token in a comment, and the token names it back.

## Clicks

- **Frequent actions are one click from the book**, wherever the book is: its card, its popup, its row. Read, download, star, Saved, status, add to a shelf. Never send someone to another page to do one of these.
- **Inline before a popover, a popover before a dialog, a dialog before a new page.** Use `.popover` for menus and pickers; a `<dialog>` is for a decision that needs the user's full attention.
- **Remember choices.** The last shelf, format, sort, view or column set is the next default (kept in the browser or on the account as the feature already does).
- **Undo, not "Are you sure?"**, for a single item: act at once, then offer **Undo** (tags in `web/library-edit.ts`, **Not interested** in `web/discover.ts`). Ask first, with `.dialog .dialog--danger`, only when the action touches many books at once, other people's data (a shared shelf, another user, a book or format leaving the library, which also offers Undo), or anything Undo can't bring back (emptying the Recycling Bin, deleting an account).
- **Bulk where it repeats.** If people do something to one book at a time again and again, give it to a selection (the bulk editor, removing selected books from a shelf).

## Accelerators and finding things

- **Shortcuts are welcome when there's also a visible path.** Hover buttons on covers, swipes, Shift-click, drag-to-arrange: fine, as long as the same action has a visible control that works on a touch screen. Nothing is hover-only or gesture-only.
- **Keyboard.** Everything works with Tab, Enter, Space, Esc and the arrows; focus is visible and lands somewhere sensible when a popup opens or closes. Single-key shortcuts only where they're natural (← and → in the popup, Home/End on the grid); never take a key while focus is in a text field.
- **Screen readers.** Every control has a name (an icon-only button an `aria-label`, a field a label), and a popup is a named modal dialog that takes focus and gives it back (the book popup, `web/modal.ts`). A change that doesn't move focus (an optimistic mark, its rollback, a row moved) is said once through the shared polite live region, `announce()` in `web/announce.ts`. Only a form or a progress line with a status text of its own on the page has its own `aria-live`. Say little: a reader announces a new chapter, not every page.
- **Touch.** The goal is at least `--touch-target` (44 px) for every target; where bars fall short today is in [GOALS.md](GOALS.md). A press-and-hold or swipe must not steal a normal scroll.

## Layout and density

- **Covers carry the page.** Chrome is thin and quiet: muted text, subtle borders, the accent kept for what's actionable or current.
- **One layout width.** Every page's layout (the filter rail, the content and the side panels together) is at most `--layout-max` (2200px), centred past that, so a page's edges are the same on every page. Fixed pieces at the sides (the rail, the Manage panel, the book pane) sit at `--gutter`, not the window's edge; content is inset by `--page-inset`. Covers come in three standard widths (`--cover-sm`, `--cover-md`, `--cover-lg` in `scales.css`: 120/160/200px up to a 1600px window, growing with the window to about 156/208/260px at 2560px, Medium capped at 224px): grids are about Medium (starting `--cover-stretch` under it and stretching to fill a line), and Discover's rows use a section's size exactly. A wider window mostly shows more covers, and only a little bigger ones, so their detail holds up on a large screen; 120px is about the least that keeps a card's title readable. Prose (descriptions, bios) keeps a readable line, at most ~75ch.
- **A sticky head starts where it sticks.** Scrolling moves the page, never the head first: nothing between the top bar and a sticky head that has to scroll away before it holds.
- **Dense by default**, on every screen size; the phone layout earns room by stacking and going full screen (the book popup at 768 px), not by adding whitespace.
- **Sizes come from the scales** in `web/css/scales.css`: spacing, type, radius, stacking, line height. A screen built from the same few steps looks deliberate; a 0.78rem next to a 0.8rem looks like a mistake. Pick the nearest step.
- **Reuse before inventing.** The shared components and breakpoints are listed in CLAUDE.md (CSS). A new look for an existing kind of thing needs a reason.
- **Both themes.** Colors only from the semantic tokens, so the light theme follows for free.

## Settings

A preference on `/preferences` is fine when it serves how someone actually uses the app; power users like the choice. Every setting still ships with the default most people want, so nobody has to visit the page for things to work well.

## Words

- Buttons are short verbs: **Save**, **Remove**, **Undo**, **Add to shelf**.
- An error says what happened and what to do next, without codes or jargon.
- An empty state says how to fill it ("Save a book to see it here").
- No exclamation marks except greetings. Write as FEATURES.md does: plain, specific, brief.

## Checklist for a UI change

State each in the PR (✓, ✗ with why, or n/a):

- [ ] Every click and key responds within 100 ms; no spinner before 100 ms.
- [ ] State changes are optimistic, with rollback and a message on failure.
- [ ] No layout shift while loading.
- [ ] Likely next steps are prefetched; scrolled-past requests are cancelled.
- [ ] Motion uses `transform`/`opacity` and the duration tokens; input never waits for it.
- [ ] Reduced motion handled (movement off, fades may stay).
- [ ] Frequent actions are one click from the book; nothing needs a page load.
- [ ] Every shortcut has a visible, touch-friendly path; keyboard path works.
- [ ] Keyboard and screen reader: the change can be done with the keyboard alone (focus visible, lands somewhere sensible, comes back when a popup closes), its controls have names, and a change that doesn't move focus is announced (`web/announce.ts`).
- [ ] Undo for single items; `.dialog--danger` only for batches, others' data or the unrecoverable.
- [ ] Colors only from semantic tokens (checked in the light theme).
- [ ] Copy follows the Words rules.
- [ ] No new vendored library or per-page request without asking.
- [ ] `go generate ./...` and `go test -tags sqlite_fts5 ./...` pass.

## Where it's done well

- **Popup loading and prefetch:** `web/modal.ts` (hover preload, 100 ms throbber, neighbours on ←/→).
- **Dialog focus and announcements:** `web/modal.ts` (focus in, Tab kept inside, back to the card by id), `web/announce.ts`; keyboard tests in `e2e/tests/a11y.spec.ts`.
- **Optimistic marks:** `web/pending-marks.ts` (`noteMark`), `web/user.ts` (`sendNoted`).
- **Undo instead of confirm:** `web/library-edit.ts` (tags), `web/discover.ts` (Not interested).
- **Never a blank grid:** the virtual grid's skeleton rows and nearest-first covers (FEATURES.md, Browsing).
- **Direct manipulation:** `web/drag-scroll.ts` (flick, recoil, Shift-click for unsteady hands), `web/reorder.ts`.
- **Prefetch on intent:** the Shuffle row in `web/discover.ts`.
