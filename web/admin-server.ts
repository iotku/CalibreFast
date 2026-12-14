// The admin's Server page (templates/admin-server.html): keep its uptime,
// API budgets, backups and storage current (GET /admin/server/live, Go: serverLive
// in server.go), and stop the server (POST /api/admin/server/stop, Go:
// serverStopHandler), then watch for it to come back when a service
// manager restarts it. Update (POST/GET /api/admin/server/update, Go:
// server_update.go) builds the latest version while the server runs, shows
// the build's output, and reloads once the new build answers.
import { api, byId, el, errorMessage, maybeId, safeUrl, statusLine } from "./dom.js";
import { prepare, prepareQuery, score } from "./fuzzy.js";
import { parseServerHtml } from "./trusted.js";
import { presetButtons, presetUrl, rememberPresetUrl } from "./tts-presets.js";
import type { SystemNotice } from "./types.js";

const say = statusLine("server-status");
const button = byId("server-stop", HTMLButtonElement);

/** How often to look for the server once it's stopping, and for how long. */
const POLL_MS = 2000;
const GIVE_UP_MS = 10 * 60_000;

/** How often to refresh the live sections (the server says; 5 s by default). */
const REFRESH_MS = Number(byId("server-page", HTMLElement).dataset["refreshMs"]) || 5000;

let stopping = false;
let refreshTimer: ReturnType<typeof setTimeout> | undefined;
let refreshing = false;

/**
 * Fetch the live sections and swap in each one that changed. A section
 * that's the same is left alone, so a disk warning (role="alert") isn't
 * announced again every few seconds.
 */
async function refresh(): Promise<void> {
    if (stopping || refreshing) return;
    refreshing = true;
    try {
        const res = await fetch("/admin/server/live", { cache: "no-store", credentials: "same-origin" });
        if (!res.ok) return; // signed out, or the server's going away: try again next time
        const fresh = parseServerHtml(await res.text());
        for (const next of fresh.querySelectorAll<HTMLElement>("[data-live][id]")) {
            const cur = document.getElementById(next.id);
            if (cur && cur.outerHTML !== next.outerHTML) cur.replaceWith(document.importNode(next, true));
        }
    } catch {
        /* not answering just now */
    } finally {
        refreshing = false;
        scheduleRefresh();
    }
}

/** Ask again in REFRESH_MS, only while the page is shown. */
function scheduleRefresh(): void {
    clearTimeout(refreshTimer);
    if (stopping || document.visibilityState === "hidden") return;
    refreshTimer = setTimeout(() => void refresh(), REFRESH_MS);
}

document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") void refresh();
    else clearTimeout(refreshTimer);
});
scheduleRefresh();

/** Whether the server answers this page (it's back, and still lets this admin in). */
async function answering(): Promise<boolean> {
    try {
        const res = await fetch(location.pathname, { method: "HEAD", cache: "no-store", credentials: "same-origin" });
        return res.ok;
    } catch {
        return false; // not listening
    }
}

/** Wait for the server to go away, then to come back, and reload. */
async function waitForRestart(): Promise<void> {
    const until = Date.now() + GIVE_UP_MS;
    let wentDown = false;
    while (Date.now() < until) {
        await new Promise((r) => setTimeout(r, POLL_MS));
        const up = await answering();
        if (!up) {
            if (!wentDown) say("Stopped. Waiting for it to start again…");
            wentDown = true;
        } else if (wentDown) {
            say("Back up.");
            location.reload();
            return;
        }
    }
    say("It hasn't come back. Check the service on the server (systemctl status, journalctl).", true);
}

button.addEventListener("click", async () => {
    const restarts = button.dataset["restarts"] === "true";
    const ask = restarts
        ? "Stop the server? Requests in progress finish first; systemd should start it again."
        : "Stop the server? Nothing will start it again: it stays down until someone starts it on the server.";
    if (!confirm(ask)) return;
    button.disabled = true;
    stopping = true;
    clearTimeout(refreshTimer);
    try {
        const res = await api<{ stopping: boolean; restarts: boolean }>("POST", "/api/admin/server/stop");
        if (res.restarts) {
            say("Stopping…");
            await waitForRestart();
        } else {
            say("Stopping. The server will stay down until it's started again.");
        }
    } catch (err) {
        button.disabled = false;
        stopping = false;
        scheduleRefresh();
        say(errorMessage(err), true);
    }
});

// Update (server_update.go): the server builds while it keeps running, then
// restarts onto the build if it's new. The page follows the build's output,
// and reloads once a different process (the new build) answers.
type UpdateStatus = {
    running: boolean;
    done: boolean;
    ok: boolean;
    restarting: boolean;
    message: string;
    output: string[] | null;
    by: string;
    started: string;
};

const updateButton = maybeId("server-update", HTMLButtonElement);
const updateOutput = maybeId("update-output", HTMLPreElement);
const sayUpdate = updateButton ? statusLine("update-status") : () => {};
const UPDATE_POLL_MS = 1000;

/** Show the build's output, following its end unless the admin scrolled up. */
function showOutput(lines: string[] | null): void {
    if (!updateOutput || !lines?.length) return;
    const atEnd = updateOutput.scrollHeight - updateOutput.scrollTop - updateOutput.clientHeight < 24;
    updateOutput.hidden = false;
    updateOutput.textContent = lines.join("\n");
    if (atEnd) updateOutput.scrollTop = updateOutput.scrollHeight;
}

/**
 * Follow an update until it's done; when it restarts the server, until a
 * different process answers (the new build), then reload.
 */
async function followUpdate(first: UpdateStatus): Promise<void> {
    if (!updateButton) return;
    const process = first.started;
    const until = Date.now() + GIVE_UP_MS;
    updateButton.disabled = true;
    let st = first;
    let wentAway = false;
    for (;;) {
        showOutput(st.output);
        if (st.started !== process) {
            sayUpdate("Updated. Reloading…");
            location.reload();
            return;
        }
        if (st.restarting || wentAway) {
            stopping = true; // the live sections would only fail meanwhile
            clearTimeout(refreshTimer);
            sayUpdate(st.restarting ? st.message : "Restarting…");
        } else if (st.done) {
            sayUpdate(st.message, !st.ok);
            updateButton.disabled = false;
            return;
        } else {
            sayUpdate(st.by ? `Building (started by ${st.by})…` : "Building…");
        }
        if (Date.now() > until) {
            sayUpdate("It hasn't come back. Check the service on the server (systemctl status, journalctl).", true);
            return;
        }
        await new Promise((r) => setTimeout(r, UPDATE_POLL_MS));
        try {
            st = await api<UpdateStatus>("GET", "/api/admin/server/update");
        } catch (err) {
            // fetch's TypeError: not answering, as while it restarts (the
            // last status before that may not have said so yet). Any other
            // answer after that is a server that doesn't know this update:
            // the new build (an older one, rolled back to, may lack the
            // endpoint).
            if (err instanceof TypeError) wentAway = true;
            else if (wentAway || st.restarting) {
                location.reload();
                return;
            }
        }
    }
}

if (updateButton) {
    updateButton.addEventListener("click", async () => {
        if (!confirm("Build the latest version and restart onto it? The server keeps running while it builds.")) return;
        updateButton.disabled = true;
        try {
            await followUpdate(await api<UpdateStatus>("POST", "/api/admin/server/update"));
        } catch (err) {
            updateButton.disabled = false;
            sayUpdate(errorMessage(err), true);
        }
    });
    // An update already running (another admin, or this page reloaded): follow it.
    api<UpdateStatus>("GET", "/api/admin/server/update")
        .then((st) => (st.running || st.restarting ? followUpdate(st) : undefined))
        .catch(() => {});
}

// Backups (backup.go): "Back up now" starts one in the background; the live
// Backups list shows it running, then done.
const sayBackup = statusLine("backup-status");
for (const btn of document.querySelectorAll<HTMLButtonElement>("button[data-backup]")) {
    btn.addEventListener("click", async () => {
        const kind = btn.dataset["backup"] ?? "";
        btn.disabled = true;
        try {
            await api("POST", `/api/admin/backups?kind=${encodeURIComponent(kind)}`);
            sayBackup("Backing up… it appears in the list when it's done.");
            void refresh();
        } catch (err) {
            sayBackup(errorMessage(err), true);
        } finally {
            btn.disabled = false;
        }
    });
}

// Notices to everyone (system_notices.go): the ones in force, each with End
// now, and a form to post one. Times are the admin's own (datetime-local),
// sent as unix ms. Everything is shown with textContent: a notice's text is
// only an admin's, but it goes to every page.
const noticeList = maybeId("notice-list");
const noticeForm = maybeId("notice-form", HTMLFormElement);
if (noticeList && noticeForm) {
    const none = byId("notice-none");
    const sayNotice = statusLine("notice-status");
    const when = (ms: number): string => new Date(ms).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

    const loadNotices = async (): Promise<void> => {
        const { notices } = await api<{ notices: SystemNotice[] }>("GET", "/api/admin/system-notices");
        noticeList.replaceChildren(
            ...notices.map((n) => {
                const end = el("button", { type: "button", className: "btn-standard", textContent: "End now" });
                end.addEventListener("click", async () => {
                    end.disabled = true;
                    try {
                        await api("DELETE", `/api/admin/system-notices/${encodeURIComponent(String(n.id))}`);
                        sayNotice("Ended. It goes from everyone's next page.");
                        await loadNotices();
                    } catch (err) {
                        end.disabled = false;
                        sayNotice(errorMessage(err), true);
                    }
                });
                const body = el("div", { className: "server-notice-body" }, el("span", { textContent: n.text }));
                if (n.link_href) body.append(el("a", { href: safeUrl(n.link_href), textContent: n.link_label || "More", target: "_blank", rel: "noopener noreferrer" }));
                body.append(el("span", { className: "server-notice-meta", textContent: `Ends ${when(n.expires_at)}${n.created_by ? ` · posted by ${n.created_by}` : ""}` }));
                return el("li", { className: "server-notice" }, body, end);
            }),
        );
        noticeList.hidden = !notices.length;
        none.hidden = notices.length > 0;
    };

    /** A datetime-local value for ms (the admin's own time zone). */
    const localInput = (ms: number): string => {
        const d = new Date(ms - new Date(ms).getTimezoneOffset() * 60_000);
        return d.toISOString().slice(0, 16);
    };
    const expires = noticeForm.elements.namedItem("expires");
    const resetEnd = (): void => {
        if (!(expires instanceof HTMLInputElement)) return;
        expires.min = localInput(Date.now());
        expires.value = localInput(Date.now() + 24 * 3600_000); // a day, to start with
    };
    resetEnd();

    noticeForm.addEventListener("submit", async (e) => {
        e.preventDefault();
        const data = new FormData(noticeForm);
        const field = (name: string): string => String(data.get(name) ?? "");
        const end = new Date(field("expires")).getTime();
        if (!Number.isFinite(end)) {
            sayNotice("Choose when it ends.", true);
            return;
        }
        const submit = noticeForm.querySelector<HTMLButtonElement>("button[type=submit]");
        if (submit) submit.disabled = true;
        try {
            await api("POST", "/api/admin/system-notices", {
                text: field("text"),
                link_href: field("link_href"),
                link_label: field("link_label"),
                expires_at: end,
            });
            noticeForm.reset();
            resetEnd();
            sayNotice("Posted. Everyone sees it from their next page.");
            await loadNotices();
        } catch (err) {
            sayNotice(errorMessage(err), true);
        } finally {
            if (submit) submit.disabled = false;
        }
    });

    loadNotices().catch((err: unknown) => sayNotice(errorMessage(err), true));
}

// ---- the read-aloud voice (Go: tts.go) ---------------------------------------
//
// The saved settings (GET /api/admin/tts) come at once; whether the engine
// answers, and the voices it has, are asked separately (POST
// /api/admin/tts/engine), so an engine that's down never blanks the form.
// The light beside the address says how that went, and is asked again as
// the address or model changes. Voices are a checklist of what the engine
// offers (and any saved or typed in that it doesn't list), with a fuzzy
// filter; none ticked offers all of them.

const ttsForm = maybeId("tts-form", HTMLFormElement);
if (ttsForm) {
    const sayTTS = statusLine("tts-status");
    const input = (name: string): HTMLInputElement => ttsForm.elements.namedItem(name) as HTMLInputElement;
    const urlBox = input("url");
    const modelBox = input("model");
    const testBtn = byId("tts-test", HTMLButtonElement);
    const conn = byId("tts-conn");
    const connText = byId("tts-conn-text");
    const filterBox = byId("tts-voice-filter", HTMLInputElement);
    const list = byId("tts-voice-list", HTMLUListElement);
    const count = byId("tts-voice-count");
    const addBtn = byId("tts-voice-add", HTMLButtonElement);
    const noneBtn = byId("tts-voice-none", HTMLButtonElement);
    const note = byId("tts-voices-note");
    const keySaved = byId("tts-key-saved");
    const keyRemove = byId("tts-key-remove", HTMLButtonElement);

    interface TTSSettings {
        url: string;
        model: string;
        voices: string[];
        has_key: boolean;
        rate_limit?: number;
    }
    interface EngineAnswer {
        ok: boolean;
        voices: string[];
        error: string;
    }

    let saved: TTSSettings = { url: "", model: "", voices: [], has_key: false };
    let offered: string[] = []; // the engine's, from the last answer
    let chosen: string[] = []; // ticked, in order: the first is readers' default

    // ---- the connection light

    type ConnState = "off" | "checking" | "ok" | "error";
    const setConn = (state: ConnState, text: string): void => {
        conn.dataset["state"] = state;
        connText.textContent = text;
    };

    let probe: AbortController | null = null;
    let probeTimer: ReturnType<typeof setTimeout> | undefined;
    let checkingTimer: ReturnType<typeof setTimeout> | undefined;

    /** Ask the engine at the address in the form (the saved one's key goes only to it). */
    const check = async (): Promise<void> => {
        clearTimeout(probeTimer);
        clearTimeout(checkingTimer);
        probe?.abort();
        const url = urlBox.value.trim();
        if (!url) {
            probe = null;
            setConn("off", "No address: the server's voice is off.");
            offered = [];
            renderVoices();
            return;
        }
        const ctl = new AbortController();
        probe = ctl;
        // "Checking" only once it's taking a moment: a quick answer doesn't flash it.
        checkingTimer = setTimeout(() => setConn("checking", "Connecting…"), 100);
        try {
            const res = await fetch("/api/admin/tts/engine", {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ url, model: modelBox.value.trim() }),
                cache: "no-store",
                credentials: "same-origin",
                signal: ctl.signal,
            });
            if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
            const a = (await res.json()) as EngineAnswer;
            if (probe !== ctl) return;
            offered = a.voices;
            if (a.ok) setConn("ok", `Connected: the engine offers ${a.voices.length} voice${a.voices.length === 1 ? "" : "s"}.`);
            else setConn("error", `Couldn't connect: ${a.error}.`);
        } catch (err) {
            if (ctl.signal.aborted) return;
            offered = [];
            setConn("error", `Couldn't connect: ${errorMessage(err)}`);
        } finally {
            if (probe === ctl) {
                clearTimeout(checkingTimer);
                renderVoices();
            }
        }
    };
    /** Check again once typing pauses. */
    const checkSoon = (): void => {
        clearTimeout(probeTimer);
        probeTimer = setTimeout(() => void check(), 600);
    };
    urlBox.addEventListener("input", checkSoon);
    modelBox.addEventListener("input", checkSoon);

    // ---- the voices

    /** Every voice to list: the ticked ones first (in order), then the rest the engine offers. */
    const allVoices = (): string[] => [...chosen, ...offered.filter((v) => !chosen.includes(v))];

    const renderVoices = (): void => {
        const all = allVoices();
        const q = prepareQuery(filterBox.value);
        const shown = q.text
            ? all
                  .map((v) => ({ v, s: score(q, prepare(v)) }))
                  .filter((x) => x.s > 0)
                  .sort((a, b) => b.s - a.s)
                  .map((x) => x.v)
            : all;
        list.replaceChildren(
            ...shown.map((v) => {
                const box = el("input", { type: "checkbox", checked: chosen.includes(v) });
                box.dataset["voice"] = v;
                box.addEventListener("change", () => {
                    chosen = box.checked ? [...chosen, v] : chosen.filter((c) => c !== v);
                    renderVoices();
                    // The list was rebuilt: keep the keyboard where it was.
                    for (const b of list.querySelectorAll<HTMLInputElement>("input[type=checkbox]")) if (b.dataset["voice"] === v) b.focus();
                });
                const label = el("label", {}, box, el("span", { className: "tts-voice-name", textContent: v }));
                if (chosen[0] === v) label.append(" ", el("span", { className: "pill tts-voice-tag", textContent: "default" }));
                if (offered.length && !offered.includes(v)) label.append(" ", el("span", { className: "tts-voice-tag auth-muted", textContent: "not offered" }));
                return el("li", {}, label);
            }),
        );
        const typed = filterBox.value.trim();
        addBtn.hidden = !typed || all.includes(typed) || typed.length > 100;
        addBtn.textContent = `Add “${typed}”`;
        noneBtn.hidden = chosen.length === 0;
        count.textContent =
            (all.length ? `${chosen.length} of ${all.length} ticked` : "No voices to list yet") +
            (q.text ? ` · ${shown.length} match${shown.length === 1 ? "" : "es"}` : "");
        note.textContent = chosen.length
            ? "Readers get only the ticked voices; the one marked default is used when they haven't picked one."
            : "None ticked: readers get every voice the engine offers.";
    };

    filterBox.addEventListener("input", renderVoices);
    filterBox.addEventListener("keydown", (e) => {
        if (e.key !== "Enter") return;
        e.preventDefault(); // not a save
        if (!addBtn.hidden) addBtn.click();
        else {
            // One match: tick or untick it.
            const boxes = list.querySelectorAll<HTMLInputElement>("input[type=checkbox]");
            if (boxes.length === 1) boxes[0]?.click();
        }
    });
    addBtn.addEventListener("click", () => {
        const v = filterBox.value.trim();
        if (v && !chosen.includes(v)) chosen = [...chosen, v];
        filterBox.value = "";
        renderVoices();
        filterBox.focus();
    });
    noneBtn.addEventListener("click", () => {
        chosen = [];
        renderVoices();
    });

    // ---- the key

    const showKey = (has: boolean): void => {
        input("key").value = "";
        input("key").placeholder = has ? "Saved (type to replace)" : "";
        keySaved.hidden = !has;
    };

    /** Ask before removing the key: it can't be shown again, so Undo can't restore it. */
    const confirmRemoveKey = (): Promise<boolean> =>
        new Promise((resolve) => {
            const title = el("h2", { id: "tts-key-remove-title" }, "Remove the saved key?");
            const text = el(
                "p",
                {},
                "The server stops sending a key to the engine. If the engine needs one, read aloud stops working until a key is saved again, and this one can't be shown or brought back: you'd need it from wherever it came from.",
            );
            const cancel = el("button", { type: "button", className: "btn-action" }, "Cancel");
            const go = el("button", { type: "submit", className: "btn-action btn-danger" }, "Remove key");
            const form = el("form", { method: "dialog" }, title, text, el("div", { className: "dialog-actions" }, cancel, go));
            const dialog = el("dialog", { className: "dialog dialog--danger" }, form);
            dialog.setAttribute("aria-labelledby", "tts-key-remove-title");
            let yes = false;
            cancel.addEventListener("click", () => dialog.close());
            form.addEventListener("submit", () => (yes = true));
            dialog.addEventListener("close", () => {
                dialog.remove();
                resolve(yes);
            });
            document.body.append(dialog);
            dialog.showModal();
            cancel.focus(); // the safe answer is the default one
        });

    keyRemove.addEventListener("click", async () => {
        if (!(await confirmRemoveKey())) return;
        showKey(false); // paint first
        try {
            await api("DELETE", "/api/admin/tts/key");
            saved.has_key = false;
            sayTTS("Removed the saved key.");
            if (urlBox.value.trim() === saved.url) void check(); // the engine may want it
        } catch (err) {
            showKey(true);
            sayTTS(`Couldn't remove the key: ${errorMessage(err)}`, true);
        }
    });

    // ---- load and save

    const load = async (): Promise<void> => {
        saved = await api<TTSSettings>("GET", "/api/admin/tts");
        urlBox.value = saved.url;
        modelBox.value = saved.model;
        input("rate_limit").value = String(saved.rate_limit ?? 240);
        chosen = [...saved.voices];
        showKey(saved.has_key);
        testBtn.disabled = !saved.url;
        renderVoices();
        void check();
    };

    // One click: the engine's usual address (or where it was last saved) and model, saved at once.
    ttsForm.prepend(
        presetButtons((p) => {
            urlBox.value = presetUrl("server", p, "127.0.0.1");
            modelBox.value = p.model;
            chosen = []; // the other engine's voices may not be this one's
            ttsForm.requestSubmit();
        }),
    );

    ttsForm.addEventListener("submit", async (e) => {
        e.preventDefault();
        const key = input("key").value;
        const rateLimitRaw = input("rate_limit").value.trim();
        const rateLimit = rateLimitRaw ? Number.parseInt(rateLimitRaw, 10) : undefined;
        try {
            await api("PUT", "/api/admin/tts", {
                url: urlBox.value,
                model: modelBox.value,
                voices: chosen.join("\n"),
                ...(key ? { key } : {}),
                ...(rateLimit !== undefined && Number.isFinite(rateLimit) ? { rate_limit: rateLimit } : {}),
            });
            rememberPresetUrl("server", modelBox.value, urlBox.value);
            await load();
            sayTTS(urlBox.value ? "Saved. Readers offer it from their next page." : "Saved: the server's voice is off.");
        } catch (err) {
            sayTTS(errorMessage(err), true);
        }
    });

    let sample: HTMLAudioElement | null = null;
    testBtn.addEventListener("click", async () => {
        testBtn.disabled = true;
        sayTTS("Asking the engine…");
        try {
            const { voices } = await api<{ voices: string[] }>("GET", "/api/tts/voices");
            const res = await fetch("/api/tts", {
                method: "POST",
                credentials: "same-origin",
                headers: { "content-type": "application/json" },
                body: JSON.stringify({ input: "This is how books will sound when read aloud.", voice: voices[0] ?? "" }),
            });
            if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
            const url = URL.createObjectURL(await res.blob());
            sample?.pause();
            sample = new Audio(url);
            sample.addEventListener("ended", () => URL.revokeObjectURL(url), { once: true });
            await sample.play();
            sayTTS(voices.length ? `It works, with ${voices[0]}.` : "It works, but the engine didn't list its voices: add them above to offer a choice.");
        } catch (err) {
            sayTTS(errorMessage(err), true);
        } finally {
            testBtn.disabled = false;
        }
    });

    load().catch((err: unknown) => {
        setConn("error", "Couldn't load the saved settings.");
        sayTTS(errorMessage(err), true);
    });
}
