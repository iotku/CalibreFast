# Read aloud with an AI voice

The EPUB and PDF readers can read aloud (the speaker button in the top bar). By default they use the browser's own voices. They can also use a self-hosted AI voice, which usually sounds far more natural:

- **The server's voice**, set up by an admin in **Server → Read-aloud voice**. Everyone signed in can choose it. The server passes each sentence on to the engine, so the engine only has to be reachable from the server.
- **Your own voice**, set up by each user in **Preferences → My read-aloud voice**, such as an engine running on your own computer. It's saved in that browser only, and the browser calls the engine directly.

A browser with no voices of its own, such as the Fire TV app ([FIRETV.md](FIRETV.md)), reads with an AI voice even when none was chosen: yours if you set one up, else the server's.

Both appear under their own headings in the reader's voice menu, above the browser's voices. If an AI voice stops answering, the browser's voice reads on and the AI voice is tried again a minute later. The server gives up on an engine it can't connect to within 5 seconds, and remembers that it's down, so a server voice that's off is passed over at once. While the browser's voice stands in, the reader asks the server after each sentence whether the engine is back, and returns to it as soon as it is. (An engine that accepts the connection and then takes a long time is waited for, up to 90 seconds, since a slow machine can need that.)

With the server's voice, each user may ask for 240 sentences a minute (an admin can change that, 10 to 2000), and one request holds at most 1,000 characters. The read-aloud bar has a sleep timer: 5 to 60 minutes, or the end of the chapter.

## Engines

Any engine with the OpenAI-compatible speech API works: `POST {address}/audio/speech` with `{"model", "voice", "input", "response_format": "mp3"}`, answering with the audio. CalibreFast also asks `GET {address}/audio/voices` for the list of voices, when you haven't listed them yourself.

| Engine | Notes |
| --- | --- |
| [Kokoro-FastAPI](https://github.com/remsky/Kokoro-FastAPI) | **Recommended.** Small (82M parameters), fast even on a CPU, natural, many voices; lists its voices. `docker run -p 8880:8880 ghcr.io/remsky/kokoro-fastapi-cpu` (or `-gpu`). Address `http://HOST:8880/v1`, model `kokoro`. |
| [mlx-audio](https://github.com/Blaizzy/mlx-audio) | Kokoro and others on Apple Silicon (Mac). `mlx_audio.server --host 0.0.0.0 --port 8000`. Address `http://HOST:8000/v1`, model `mlx-community/Kokoro-82M-bf16` (or `-8bit`, `-4bit`). Needs `ffmpeg` installed for MP3 (`brew install ffmpeg`). The first sentence waits while it loads the model. |
| [Orpheus-FastAPI](https://github.com/Lex-au/Orpheus-FastAPI) | Very expressive; needs a GPU. |
| [Chatterbox-TTS-Server](https://github.com/devnen/Chatterbox-TTS-Server) | Expressive, voice cloning; GPU recommended. |
| [openedai-speech](https://github.com/matatonic/openedai-speech) | Piper (fast, CPU) and XTTS voices. |
| [LocalAI](https://localai.io/) | Runs many TTS models (Piper, Kokoro, …) behind one API. |

The address is the API's base, the part before `/audio/speech`: usually ending in `/v1`. The model is whatever the engine expects (`tts-1` when blank, which most engines accept). An API key, if set, is sent as `Authorization: Bearer …`.

## Sentences that run over the page

The page shown is the one the sentence starts on, and it turns when the voice gets to about the first word of the next page. An AI voice's place in the sentence comes from how much of its audio has played. The browser's own voices say which word they're at; for those that don't, it's estimated from how fast the voice has been reading. Pressing Play on a page that begins in the middle of a sentence therefore goes back a page to where that sentence starts, in EPUBs (PDFs start at the first sentence that begins on the page). Turning the page yourself is left alone.

## With the screen locked

On a phone, reading aloud goes on with the screen locked or the app in the background, through chapters and pages. The lock screen (and the system's media controls) shows the book with play/pause and previous/next sentence. When you come back, the page turns to the sentence being read. To keep the page running, the reader plays silence (at 48 kHz, so the voice isn't mixed down to phone quality) the whole time it reads, under the voice, so the system treats it like any audio app (Chrome on Android keeps a hidden page running only for audio at least five seconds long, which a single sentence usually isn't). Some phones stop the browser's own voice with the screen locked anyway; an AI voice keeps going because it is ordinary audio.

The reader sends one sentence at a time (up to about 280 characters) and fetches the next two while one plays, so an engine that takes a second or two per sentence still reads without gaps. Short sentences side by side are read as one piece: each is still asked for on its own, then the reader trims the silence the engine leaves around it and joins them with a pause of its own (0.35 s), so the pauses are the same with every engine. Speed is set in the reader and applied when playing, so it works with every engine.

Volume (10–200%) and "Normalize volume" are on the read-aloud bar, saved on each device, and shown only with an AI voice chosen. Normalizing is on unless turned off. Both are applied to the AI voices' audio in the browser, after it's decoded, so they work with every engine and on iOS (which ignores a web page's volume setting). Normalizing measures each sentence's loudness while there's speech and brings it to about −20 dBFS (by at most +18 or −12 dB), so voices, engines and sentences that come out louder or quieter than the rest don't; peaks above that are rounded off rather than clipped. The browser's own voices get neither (browsers mostly ignore a page's volume for them, Edge's online voices and iOS included).

## The server's voice

The engine only needs to be reachable from the CalibreFast server, such as on `127.0.0.1` or the same Docker network. Readers never see its address or key. Use **Try it** on the Server page to check it.

## Your own voice

Your browser calls the engine itself, so:

- **It must allow this site (CORS).** Kokoro-FastAPI allows any site by default. For others, look for a CORS or "allowed origins" setting and add the address you open CalibreFast at, or put the engine behind a proxy that adds `Access-Control-Allow-Origin`, `Access-Control-Allow-Headers: authorization, content-type` and answers `OPTIONS`.
- **HTTPS pages can't call plain `http://` addresses**, except `localhost` and `127.0.0.1`. If you open CalibreFast over HTTPS and the engine is on another machine, give the engine HTTPS too (a reverse proxy).
- **Chrome may ask** to let the site reach devices on your local network the first time; allow it.

**Try it** in Preferences says which of these it ran into, as far as the browser lets it tell.
