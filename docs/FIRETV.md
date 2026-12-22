# CalibreFast on a TV

TV mode makes the whole web app usable with a TV remote: arrows, Select, Back, Menu and the media buttons, no pointer. It's the same site, with the same pages; the web app decides what everything does.

It's meant for a Fire TV app that shows the site full screen. **That app doesn't exist yet.** Until then, TV mode can be tried in any browser, in the page's console:

```js
localStorage.setItem("cf-tv", "1"); // then reload; removeItem("cf-tv") turns it off
```

A page 960×540 is what a 1080p Fire TV shows.

## The remote

| Button (key) | Library | Book popup | Reader | While reading aloud |
|---|---|---|---|---|
| Arrows | Move | Move, or scroll the description | ← → turn the page, ↑ ↓ show the bars and move into them | The same |
| Select (Enter) | Open | Press | Show or hide the bars | The same |
| Back (Escape) | Close a menu, then go back | Close | Close a panel, then the bars, then the book | The same |
| Menu (Context menu) | ☰ | | Contents | Contents |
| Play/Pause | | Read | Read aloud | Play or pause |
| Rewind, Fast Forward | A screen of books | The book before or after | The chapter before or after | The sentence before or after |

To rate a book, press Select on the stars, then ← →, then Select again. Without that, arrows only pass over them.

Coming back to a page starts on the book it was left from.

## Signing in

The sign-in page has **Sign in with a code from another device**: open the address it shows on a phone or computer where you're signed in, type the code and approve. The Fire TV app will go straight there. See [SECURITY.md](SECURITY.md#signing-in-with-a-code-tvs).

## What's different

- Bigger text, a strong focus ring, and margins for TVs that cut off the picture's edges. Books open at 140% text size until you change it (kept per device, as everywhere).
- Uploads, downloads, editing, selecting and the list view aren't shown. This only hides them: the server checks who may do what, as always.

## Requirements

A browser engine as new as Chrome 114. On a Fire TV with ADB debugging on, `adb shell dumpsys webviewupdate` shows its version.

A TV's web view has no voices of its own, so reading aloud there needs an AI voice on the server ([TTS.md](TTS.md)).

## How it works

`appHead` (`server/sw.go`) puts a small script in every page's head: with the app's user agent (`CalibreFastTV/`) or `cf-tv` set, it marks `<html data-tv>` before the first paint and loads `web/tv.ts`. No other device fetches it. The styles are in `web/css/components/tv.css`, and at the end of `web/reader.css`.

`web/tv.ts` presses the page's own controls and doesn't do their work itself. Which control an arrow leads to is plain geometry (`web/tv-focus.ts`, tested in `web-tests/tv-focus.test.ts`); `e2e/tests/tv.spec.ts` uses the site by remote only. A new page works by remote if its controls are real links, buttons and fields.

`web/shell.ts` is the page's side of the messages to and from the app.
