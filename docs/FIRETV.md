# CalibreFast on a TV

TV mode makes the whole web app usable with a TV remote: arrows, Select, Back, Menu and the media buttons, no pointer. It's the same site, with the same pages; the web app decides what everything does.

The Fire TV app (`android/`) shows the site full screen, in TV mode. It isn't in a store: you build it and install it on your own TV, as below. TV mode can also be tried in any browser, in the page's console:

```js
localStorage.setItem("cf-tv", "1"); // then reload; removeItem("cf-tv") turns it off
```

Use a window of 1280×720, the size a TV shows a page at (`tvWidth` in `server/sw.go`; the app has to be from the same version or later to follow it).

## Installing the app

You need a Mac, Linux or Windows computer with JDK 17 to 27, Gradle 9.6 or later, and Google's Android command-line tools:

```bash
sdkmanager "platforms;android-36" "build-tools;36.0.0" "platform-tools"
```

On the TV, open Settings → My Fire TV → About, press the device's name 7 times, then turn on **ADB Debugging** in Developer Options. The TV's address is under About → Network. Then, from a checkout of `master`:

```bash
android/deploy.sh TV_ADDRESS
```

It builds the app, signs it, installs it and opens it. The first time, the TV asks whether to allow the computer: accept, and run it again. The app is then under Your Apps. Turn ADB Debugging off afterwards.

**To update the app**, run it again; it remembers the address (in `android/.tv-address`, which Git ignores), and the app keeps its sign-ins. That's only needed when something in `android/` changed: everything else comes from the server, so update that and reopen the app.

| | |
|---|---|
| `android/deploy.sh` | Install on the same TV as last time |
| `android/deploy.sh --debug` | Install the debug build, beside the release one |
| `android/deploy.sh --build-only` | Build and sign, install nothing |

The script looks for the Android tools in their usual folders; set `ANDROID_HOME` if yours are elsewhere. If the `gradle` on your `PATH` is too old, it uses a newer one that another project's Gradle wrapper downloaded, if there is one. It's a bash script: on Windows, run it in Git Bash or WSL, or take the steps by hand.

The app asks for your server's address once. Hold **Menu** to change it.

**Fire TVs with Vega OS** don't run Android apps, so not this one either.

### The signing key

A TV takes an update only when it's signed with the same key as the app it has. With another key, the app has to be removed first, which signs the TV out.

By default the script signs with this computer's Android debug key, `~/.android/debug.keystore`. **Back that file up**: another computer has a different one. Its password is publicly known, so it's fine for your own TV, but not for an app you give to others.

For that, make a key of your own, kept outside the repository and backed up:

```bash
keytool -genkeypair -keystore ~/calibrefast-tv.jks -alias calibrefast -keyalg RSA -keysize 4096 -validity 10000
```

The script uses it when `CF_ANDROID_KEYSTORE` (the file's full path) and `CF_ANDROID_KEYSTORE_PASSWORD` are set.

### Debug and release

The release build needs an `https://` server. The debug build also opens plain `http://` addresses, and lets a computer connected with adb look into its pages. The two install side by side, each with its own sign-ins.

### By hand

What the script does, with `ANDROID_HOME` set to the Android tools' folder:

```bash
cd android && gradle :tv:assembleRelease
```

```bash
$ANDROID_HOME/build-tools/36.0.0/apksigner sign --ks ~/.android/debug.keystore --ks-pass pass:android --out tv/build/calibrefast-tv.apk tv/build/outputs/apk/release/tv-release-unsigned.apk
```

```bash
adb connect TV_ADDRESS:5555
```

```bash
adb -s TV_ADDRESS:5555 install -r tv/build/calibrefast-tv.apk
```

With a key of your own set, Gradle signs the app itself: skip the second step, and install `tv/build/outputs/apk/release/tv-release.apk`.

## The remote

| Button (key) | Library | Book popup | Reader | While reading aloud |
|---|---|---|---|---|
| Arrows | Move | Move, or scroll the description | ← → turn the page, ↑ ↓ show the bars and move into them | The same |
| Select (Enter) | Open | Press | Show or hide the bars | The same |
| Back (Escape) | Close a menu, then go back | Close | Close a panel, else the book | The same |
| Menu, ☰ (Context menu) | To the top bar's links | | Show or hide the bars | The same |
| Play/Pause | | Read | Read aloud | Play or pause |
| Rewind, Fast Forward | A screen of books | The book before or after | The page before or after | The sentence before or after |

↑ and ↓ go one line at a time and pass none over, wherever along it the controls are. They keep to the column they started in, so a line with a single button at its far side doesn't change where the next one is entered. What stands beside something else (the filters, Up next, the two halves of the book popup) is a column of its own: ← and → go into it and out of it, and ↑ and ↓ stay in it.

In a book, the bars go away with Menu, with Select on the page, or by moving off them onto the page (↓ from the top bar, ↑ from the bottom one).

To rate a book, press Select on the stars, then ← →, then Select again. Without that, arrows only pass over them.

The home page starts on Resume, when a book is being read. Coming back to a page starts on the book it was left from.

In the app, Back on the home page leaves it, and Home stops reading aloud. The screen stays on while reading aloud, and for 10 minutes after the last button in a book.

## Alexa

While a book is read aloud, the app has a media session with the permission Alexa needs to control it: pause, resume, next, previous (a sentence), and "rewind 30 seconds", counted as about 5 seconds a sentence. Amazon doesn't say whether Alexa controls apps that aren't from its store, and **it hasn't been tried by voice yet**. The remote's buttons do the same.

The remote's microphone button never reaches an app, so there's no searching the library by voice.

## Signing in

The sign-in page has **Sign in with a code from another device**: open the address it shows on a phone or computer where you're signed in, type the code and approve. The Fire TV app goes straight there. See [SECURITY.md](SECURITY.md#signing-in-with-a-code-tvs).

## Who's reading?

Each person on the TV has a login of their own, so their own place in every book, shelves, voice and reading settings. **Who's reading?** is at the top of the account menu, and the app starts there once there's a second person or a PIN; with one person and no PIN it opens the library directly. It also asks again when you come back after 5 minutes away.

- **Add person** shows a sign-in code. That person approves it on their own phone or computer. They're on the list from then on.
- **PINs and people** adds, changes or removes a PIN of four digits, and removes a person from the TV. A person's own PIN is asked first.
- **Forgot it**, on the PIN's screen, signs that person out of the TV. Signing in again with a code removes the PIN.
- After 5 wrong PINs the app waits 30 seconds, then twice as long each time, up to 15 minutes.

The app can't follow the Fire TV's own profiles: Amazon keeps those to itself and its partners. On a TV whose web view can't keep logins apart there's no Add person, but PINs work.

## Admins and editors

On a TV everyone is a reader, whatever their account may do elsewhere: whoever picks up the remote can't manage users, edit the library or stop the server. The server decides this, not the page. Changing how an account signs in, deleting it, its sync keys and signing in another device also need a phone or computer. See [SECURITY.md](SECURITY.md#signing-in-with-a-code-tvs).

## What's different

- Bigger text, a strong focus ring, and margins for TVs that cut off the picture's edges. Books open at 140% text size until you change it (kept per device, as everywhere).
- Uploads, downloads, editing, selecting and the list view aren't shown. The server also refuses them there ([above](#admins-and-editors)), except in a browser with TV mode turned on by hand.

## Requirements

A browser engine as new as Chrome 114. On a Fire TV with ADB debugging on, `adb shell dumpsys webviewupdate` shows its version.

A TV's web view has no voices of its own, so reading aloud there needs an AI voice on the server ([TTS.md](TTS.md)). It's used, and shown in the voice menu, without having to be chosen.

## Speed

A TV's processor is many times slower than a phone's, and what costs a computer nothing drops frames there. Measured 2026-12-22 on a Fire TV (Android 11, web view 150), from a press to the new selection, and frames a second of the page's scripts:

| | Before | After |
|---|---:|---:|
| Home, down | 36 ms | 37 ms |
| Home, along a row | 80 ms, 55 frames | 33 ms, 60 |
| All books, down | 174 ms, 39 frames | 36 ms, 57 |
| All books, ↓ held | 1,145 ms, 7 frames | 27 ms, 51 |

What to keep to:

- **No `:focus`, `:hover` or `:active` inside `:has()`**, and no `body:has(…) .something-inside`. The browser then checks every book on the page at each press, or for each card drawn. `TestNoPageWideHas` fails on both.
- **Don't change a variable or a class on a large element while scrolling:** all that's in it is styled again at each frame.
- **Read positions before changing the page, not in between** (`holding`, `web/app-htmx.ts`).
- **The page slides, and isn't scrolled frame by frame** (`web/tv-glide.ts`): it's at its new place at once, and what's in it slides there apart from the page's scripts, so drawing books doesn't hold it up. Don't use `behavior: "smooth"`: aimed anew on the way, it steps back. What has something fixed or sticky inside the page's content (the Authors page) jumps instead, as does everything with reduced motion set.
- **Held ↑ and ↓ go one line of books per 100 ms** (`LINE_EVERY`, `web/tv.ts`), about what a TV can draw. The remote sends some 20 presses a second. All taken, they ran to the last line drawn and stood there for half a second, every 60 books. The pages of books are fetched two ahead for the same reason (`FETCH_AHEAD`, `web/app-htmx.ts`).
- **Test a held button with the remote itself, or without `repeat` set:** the remote's presses aren't marked as repeats. What tells is that no `keyup` comes between them.
- **Look at the screen, not only at the page:** its scripts saw none of those steps back. `adb shell screenrecord` shows them, and `adb shell dumpsys gfxinfo <app> framestats` the frames missed.

## How it works

`appHead` (`server/sw.go`) puts a small script in every page's head: with the app's user agent (`CalibreFastTV/`) or `cf-tv` set, it marks `<html data-tv>` before the first paint and loads `web/tv.ts`. No other device fetches it. The styles are in `web/css/components/tv.css`, and at the end of `web/reader.css`.

`web/tv.ts` presses the page's own controls and doesn't do their work itself. Which control an arrow leads to comes from where the controls are and which parts of the page they share (`web/tv-focus.ts`, tested in `web-tests/tv-focus.test.ts`): the focus goes on within the innermost part that has more that way, then to the next part. So a new page's sections and columns should be elements of their own; `e2e/tests/tv.spec.ts` uses the site by remote only. A new page works by remote if its controls are real links, buttons and fields.

The app is a web view and little else: the page still decides what every button does. `web/shell.ts` lists the messages between the two; `android/shell` has the app's side (`Shell.kt`), the media session and the address, and `android/tv` the screens and buttons. Each person has a web view profile, with its own cookies and storage (`Shell.kt`); the list of people and their PINs is in the app (`People.kt`, `WhosReading.kt`). The page asks for "Who's reading?" from version 1.1 of the app on, going by its user agent. The app goes back itself if the page is still loading, or if it's stuck and hasn't taken Back after 4 seconds.

**What the app allows:** only pages from your server's own address; links and forms to any other site aren't opened. A certificate that isn't trusted is never accepted. Only the page itself is listened to, not frames in it, and a book's chapters have no scripts anyway (see "Book content is untrusted" in [SECURITY.md](SECURITY.md)). The app has no access to files, and its data isn't backed up to a cloud.

`gradle :shell:testDebugUnitTest` tests how addresses are read, and the people and PINs. CI (`.github/workflows/android.yml`) builds the app when `android/` changes.
