// Hardcover series (internal/hardcoverseries, hardcover_http.go): finding a series on
// Hardcover and linking it, fetching its list again, applying the review,
// checking an author's series together, and the queue of requests waiting
// for Hardcover's limits. Editors only. Everything Hardcover sends is
// untrusted: it is shown as text (el, textContent), and only links the
// server built and checked (https://hardcover.app/…) become hrefs.

import { showAnchoredNote } from "./anchored-note.js";
import { confirmDialog } from "./dialog.js";
import { api, el, errorMessage, maybeId, statusLine } from "./dom.js";
import type { BulkJob, HardcoverCandidate, HardcoverJob, HardcoverJobAnswer, HardcoverUsage } from "./types.js";

const say = statusLine("hc-status");

/** Goes to a page the server named on this site. */
function go(url: string | undefined): void {
    if (url && url.startsWith("/") && !url.startsWith("//")) location.assign(url);
    else location.reload();
}

/** A link to Hardcover, only when it is one. */
function hardcoverLink(url: string | undefined, text: string): Node {
    if (url && url.startsWith("https://hardcover.app/")) {
        return el("a", { href: url, target: "_blank", rel: "noopener noreferrer", className: "ph-sub" }, text);
    }
    return el("span", { className: "ph-sub" }, text);
}

function showUsage(u: HardcoverUsage | undefined): void {
    const p = maybeId("hc-usage");
    if (!p || !u) return;
    const parts: (Node | string)[] = [
        "Hardcover today: ",
        el("strong", {}, String(u.used)),
        ` of ${u.limit} requests · resets in ${u.resetsIn}`,
    ];
    if (u.paused) parts.push(" · ", el("span", { className: "hc-held" }, `paused until ${u.paused}`));
    p.replaceChildren(...parts);
}

const sleep = (ms: number): Promise<void> => new Promise((r) => setTimeout(r, ms));

/** Polls a job until it is done or failed; tells how it waits. */
async function follow(job: HardcoverJob, until?: string): Promise<HardcoverJob> {
    let delay = 1500;
    for (;;) {
        if (job.state === "done" || job.state === "failed") return job;
        if (job.state === "held") {
            say(`Hardcover's limit is used up for now: the request is queued and runs ${until ? `at ${until}` : "later"}. You can leave this page.`);
            delay = 30_000;
        } else {
            say(job.state === "running" ? "Asking Hardcover…" : "Waiting for earlier requests to Hardcover…");
        }
        await sleep(delay);
        const res = await api<{ jobs: HardcoverJob[]; usage: HardcoverUsage }>("GET", `/api/hardcover/jobs?ids=${job.id}`);
        showUsage(res.usage);
        const next = res.jobs[0];
        if (!next) throw new Error("the request was removed");
        if (next.state === "held" && next.notBefore) until = new Date(next.notBefore * 1000).toUTCString();
        job = next;
    }
}

/** Sends a series request and waits for its answer. */
async function request(kind: "candidates" | "link" | "refresh", body: object): Promise<HardcoverJob> {
    const res = await api<HardcoverJobAnswer>("POST", `/api/hardcover/${kind}`, body);
    showUsage(res.usage);
    const job = await follow(res.job, res.until);
    if (job.state === "failed") throw new Error(job.error || "the request failed");
    return job;
}

// ---------------------------------------------------------------------------
// A series' page
// ---------------------------------------------------------------------------

const page = maybeId("hc-page");
const series = page?.dataset["series"] ?? "";

/** A candidate's line: a box to tick, what it is, and a link to it. */
function candidateItem(c: HardcoverCandidate): HTMLLIElement {
    const box = el("input", { type: "checkbox", className: "hc-tick", checked: c.pick === true, value: String(c.id) });
    box.dataset["group"] = c.group;
    box.setAttribute("aria-label", `Link to ${c.name}${c.author ? ` (${c.author})` : ""}`);
    const details: (Node | string)[] = [el("span", { className: "ph-title" }, c.name)];
    if (c.author) details.push(el("span", { className: "ph-sub" }, c.author));
    details.push(el("span", { className: "ph-sub" }, `${c.booksCount} book${c.booksCount === 1 ? "" : "s"}`));
    if (c.hits) details.push(el("span", { className: "hc-badge" }, `${c.hits} of your books`));
    else if (c.evidence === "author") details.push(el("span", { className: "hc-badge" }, "same author"));
    else if (c.evidence === "title") details.push(el("span", { className: "hc-badge" }, "has your titles"));
    details.push(hardcoverLink(c.url, "View on Hardcover"));
    return el("li", { className: "hc-row" }, box, el("span", { className: "hc-body" }, ...details));
}

/** A heading for several Hardcover series of one name, with a box ticking them all. */
function groupItem(name: string, members: HardcoverCandidate[]): HTMLLIElement {
    const all = el("input", { type: "checkbox", className: "hc-tick", checked: members.every((c) => c.pick === true) });
    all.setAttribute("aria-label", `Tick all ${members.length} named ${name}`);
    all.addEventListener("change", () => {
        for (const b of document.querySelectorAll<HTMLInputElement>("#hc-candidates input[data-group]")) {
            if (b.dataset["group"] === members[0]?.group) b.checked = all.checked;
        }
    });
    const hits = members.reduce((n, c) => n + (c.hits ?? 0), 0);
    const body: (Node | string)[] = [
        el("strong", {}, name),
        el("span", { className: "ph-sub" }, `${members.length} series of this name on Hardcover (one per author)`),
    ];
    if (hits) body.push(el("span", { className: "hc-badge" }, `${hits} of your books`));
    return el("li", { className: "hc-row hc-group" }, all, el("span", { className: "hc-body" }, ...body));
}

function showCandidates(cands: HardcoverCandidate[]): void {
    const list = maybeId("hc-candidates");
    const row = maybeId("hc-link-row");
    if (!list) return;
    const items: HTMLLIElement[] = [];
    const groups = new Map<string, HardcoverCandidate[]>();
    for (const c of cands) groups.set(c.group, [...(groups.get(c.group) ?? []), c]);
    for (const members of groups.values()) {
        const first = members[0];
        if (!first) continue;
        if (members.length > 1) items.push(groupItem(first.name, members));
        for (const c of members) {
            const li = candidateItem(c);
            if (members.length > 1) li.classList.add("hc-member");
            items.push(li);
        }
    }
    list.replaceChildren(...items);
    list.hidden = cands.length === 0;
    if (row) row.hidden = cands.length === 0;
    const picked = cands.filter((c) => c.pick).length;
    say(
        !cands.length
            ? "Hardcover has no series like this one."
            : picked > 1
              ? `Hardcover splits this series into ${picked} parts; they're ticked. Check them, then link.`
              : picked
                ? "The likeliest is ticked. Check it, then link."
                : "Tick the Hardcover series this is, then link.",
    );
}

maybeId("hc-link", HTMLButtonElement)?.addEventListener("click", (e) => {
    const btn = e.currentTarget as HTMLButtonElement;
    const ids = [...document.querySelectorAll<HTMLInputElement>("#hc-candidates input[data-group]:checked")].map((b) => Number(b.value));
    if (!ids.length) {
        say("Tick at least one.", true);
        return;
    }
    btn.disabled = true;
    request("link", { series, hcIds: ids })
        .then((job) => go(job.result?.review))
        .catch((err: unknown) => {
            say(errorMessage(err), true);
            btn.disabled = false;
        });
});

maybeId("hc-find", HTMLButtonElement)?.addEventListener("click", (e) => {
    const btn = e.currentTarget as HTMLButtonElement;
    btn.disabled = true;
    request("candidates", { series })
        .then((job) => showCandidates(job.result?.candidates ?? []))
        .catch((err: unknown) => say(errorMessage(err), true))
        .finally(() => (btn.disabled = false));
});

maybeId("hc-refresh", HTMLButtonElement)?.addEventListener("click", (e) => {
    const btn = e.currentTarget as HTMLButtonElement;
    btn.disabled = true;
    request("refresh", { series })
        .then(() => location.reload())
        .catch((err: unknown) => {
            say(errorMessage(err), true);
            btn.disabled = false;
        });
});

maybeId("hc-unlink")?.addEventListener("click", async () => {
    const ok = await confirmDialog({
        title: "Unlink this series from Hardcover?",
        body: "Placeholders made from it stay.",
        confirmLabel: "Unlink",
        danger: true,
    });
    if (!ok) return;
    api("DELETE", `/api/hardcover/link?series=${encodeURIComponent(series)}`)
        .then(() => location.reload())
        .catch((err: unknown) => say(errorMessage(err), true));
});

const review = maybeId("hc-review", HTMLFormElement);
const sayApply = statusLine("hc-apply-status");

function ticked(): HTMLInputElement[] {
    return review ? [...review.querySelectorAll<HTMLInputElement>("input.hc-tick:checked")] : [];
}

const idOf = (box: HTMLInputElement): number => Number(box.dataset["hc"] ?? "0");

// A row's own button (Not a match, Not in this series, Restore…) reloads
// the page; the ticks the editor changed but hasn't applied are kept
// across it.
const ticksKey = `hc-ticks:${series}`;
const boxKey = (b: HTMLInputElement): string => `${b.dataset["kind"] ?? ""}|${b.dataset["hc"] ?? ""}|${b.dataset["uuid"] ?? ""}`;

function reloadKeepingTicks(): void {
    if (review) {
        const boxes: Record<string, boolean> = {};
        for (const b of review.querySelectorAll<HTMLInputElement>("input.hc-tick")) boxes[boxKey(b)] = b.checked;
        try {
            sessionStorage.setItem(ticksKey, JSON.stringify({ at: Date.now(), boxes }));
        } catch {
            // No storage: the ticks start over.
        }
    }
    location.reload();
}

if (review) {
    try {
        const saved = sessionStorage.getItem(ticksKey);
        sessionStorage.removeItem(ticksKey);
        const { at, boxes } = saved ? (JSON.parse(saved) as { at: number; boxes: Record<string, boolean> }) : { at: 0, boxes: {} };
        if (Date.now() - at < 60_000) {
            for (const b of review.querySelectorAll<HTMLInputElement>("input.hc-tick")) {
                if (b.disabled) continue;
                const was = boxes[boxKey(b)];
                if (typeof was === "boolean") b.checked = was;
            }
        }
    } catch {
        // Nothing kept.
    }
}

// ---------------------------------------------------------------------------
// Live progress for metadata writes queued by "Apply ticked"
// ---------------------------------------------------------------------------

type TrackedBulkState = "queued" | "running" | "done" | "failed" | "unknown";

interface BulkJobRef {
    id: number;
    uuid: string;
}

interface TrackedBulkJob {
    id: number;
    uuid: string;
    state: TrackedBulkState;
    error?: string;
}

const bulkTracked = new Map<number, TrackedBulkJob>();
let bulkPolling = false;
let bulkHadImmediateErrors = false;

function findBulkRow(jobId: number, uuid: string): HTMLLIElement | null {
    if (!review) return null;
    for (const li of review.querySelectorAll<HTMLLIElement>("li.hc-row[data-bulk-job]")) {
        if (Number(li.dataset["bulkJob"]) === jobId) return li;
    }
    if (!uuid) return null;
    for (const box of review.querySelectorAll<HTMLInputElement>('input.hc-tick[data-kind="tag"]')) {
        if (box.dataset["uuid"] === uuid) return box.closest<HTMLLIElement>("li.hc-row");
    }
    return null;
}

function setRowBulkState(row: HTMLLIElement | null, jobId: number, state: TrackedBulkState, error?: string): void {
    if (!row) return;
    row.dataset["bulkJob"] = String(jobId);
    row.dataset["bulkState"] = state;
    const box = row.querySelector<HTMLInputElement>("input.hc-tick");
    if (box) {
        box.checked = false;
        box.disabled = true;
    }
    const body = row.querySelector<HTMLElement>(".hc-body");
    if (!body) return;
    let badge = body.querySelector<HTMLSpanElement>(".hc-bulk-badge");
    if (!badge) {
        badge = el("span", { className: "hc-badge hc-bulk-badge" });
        body.append(badge);
    }
    switch (state) {
        case "running":
            badge.className = "hc-badge hc-bulk-badge hc-bulk-running";
            badge.textContent = "Writing…";
            break;
        case "queued":
            badge.className = "hc-badge hc-bulk-badge hc-bulk-queued";
            badge.textContent = "Queued";
            break;
        case "done":
            badge.className = "hc-badge hc-bulk-badge hc-bulk-done";
            badge.textContent = "Saved";
            break;
        case "unknown":
            badge.className = "hc-badge hc-bulk-badge hc-bulk-done";
            badge.textContent = "Done";
            break;
        case "failed":
            badge.className = "hc-badge hc-bulk-badge hc-bulk-failed";
            badge.textContent = error ? `Failed: ${error}` : "Failed";
            break;
    }
}

function renderBulkProgress(waitingTotal?: number): void {
    const total = bulkTracked.size;
    if (!total) return;
    let done = 0;
    let failed = 0;
    let running = 0;
    for (const j of bulkTracked.values()) {
        if (j.state === "done" || j.state === "failed" || j.state === "unknown") done++;
        if (j.state === "failed") failed++;
        if (j.state === "running") running++;
    }
    const books = `${total} book${total === 1 ? "" : "s"}`;
    let text: string;
    if (done < total) {
        const remaining = total - done;
        if (running === 0 && waitingTotal !== undefined && waitingTotal > remaining) {
            text = `Waiting in the edit queue: ${done} of ${books} done… You can leave this page; edits finish in the background.`;
        } else {
            text = `Writing metadata to the library: ${done} of ${books} done… You can leave this page; edits finish in the background.`;
        }
    } else if (failed > 0) {
        text = `Metadata written for ${total - failed} of ${books}. ${failed} failed (see the row notes or the bulk editor).`;
    } else {
        text = `Metadata written for ${books}.`;
    }
    const updatePanel = (panelId: string, textId: string, barId: string): void => {
        const panel = maybeId(panelId);
        if (!panel || panel.hidden) return;
        const p = maybeId(textId);
        const bar = maybeId(barId, HTMLProgressElement);
        if (p) p.textContent = text;
        if (bar) {
            bar.max = Math.max(1, total);
            bar.value = done;
        }
    };
    updatePanel("hc-bulk-progress", "hc-bulk-progress-text", "hc-bulk-progress-bar");
    updatePanel("hc-apply-progress", "hc-apply-progress-text", "hc-apply-progress-bar");
}

function trackBulkJobs(refs: BulkJobRef[], showApplyPanel: boolean): void {
    for (const ref of refs) {
        if (!(ref.id > 0) || bulkTracked.has(ref.id)) continue;
        const row = findBulkRow(ref.id, ref.uuid);
        const initial: TrackedBulkState = row?.dataset["bulkState"] === "running" ? "running" : "queued";
        bulkTracked.set(ref.id, { id: ref.id, uuid: ref.uuid, state: initial });
        setRowBulkState(row, ref.id, initial);
    }
    if (showApplyPanel) {
        const panel = maybeId("hc-apply-progress");
        if (panel) panel.hidden = false;
    }
    renderBulkProgress();
    void pollBulkJobs();
}

async function pollBulkJobs(): Promise<void> {
    if (bulkPolling) return;
    bulkPolling = true;
    try {
        for (;;) {
            const open = [...bulkTracked.values()]
                .filter((j) => j.state === "queued" || j.state === "running")
                .map((j) => j.id);
            if (!open.length) break;
            try {
                const batch = open.slice(0, 200);
                const data = await api<{ jobs: Record<string, BulkJob>; waiting: number }>(
                    "GET",
                    `/api/library/bulk/jobs?ids=${batch.join(",")}`,
                );
                for (const id of batch) {
                    const tracked = bulkTracked.get(id);
                    if (!tracked) continue;
                    const job = data.jobs[String(id)];
                    let next: TrackedBulkState;
                    let errMsg: string | undefined;
                    if (!job || job.state === "unknown") {
                        next = "unknown";
                    } else if (job.state === "queued" || job.state === "running") {
                        next = job.state;
                    } else {
                        const fail = job.result?.failed?.[0];
                        if (fail) {
                            next = "failed";
                            errMsg = fail.error;
                        } else {
                            next = "done";
                        }
                    }
                    if (tracked.state !== next || tracked.error !== errMsg) {
                        tracked.state = next;
                        tracked.error = errMsg;
                        setRowBulkState(findBulkRow(id, tracked.uuid), id, next, errMsg);
                    }
                }
                renderBulkProgress(data.waiting);
                const stillOpen = [...bulkTracked.values()].some((j) => j.state === "queued" || j.state === "running");
                if (!stillOpen) break;
                await sleep(700);
            } catch {
                await sleep(3000);
            }
        }
    } finally {
        bulkPolling = false;
    }
    renderBulkProgress(0);
    const anyFailed = [...bulkTracked.values()].some((j) => j.state === "failed");
    if (!anyFailed && !bulkHadImmediateErrors) {
        setTimeout(() => reloadKeepingTicks(), 800);
    }
}

// Resume live progress if the page loaded while metadata edits for this series
// are already running in the bulk edit queue.
const initialBulkProgress = maybeId("hc-bulk-progress");
if (initialBulkProgress) {
    const rowUUIDByJob = new Map<number, string>();
    if (review) {
        for (const li of review.querySelectorAll<HTMLLIElement>("li.hc-row[data-bulk-job]")) {
            const id = Number(li.dataset["bulkJob"] ?? "0");
            const uuid = li.querySelector<HTMLInputElement>("input.hc-tick")?.dataset["uuid"] ?? "";
            if (id > 0) rowUUIDByJob.set(id, uuid);
        }
    }
    const refs: BulkJobRef[] = (initialBulkProgress.dataset["bulkJobs"] ?? "")
        .split(",")
        .map((s) => Number(s.trim()))
        .filter((id) => id > 0)
        .map((id) => ({ id, uuid: rowUUIDByJob.get(id) ?? "" }));
    if (refs.length) trackBulkJobs(refs, false);
}

review?.addEventListener("submit", (e) => {
    e.preventDefault();
    const boxes = ticked();
    if (!boxes.length) {
        sayApply("Nothing is ticked.", true);
        return;
    }
    const submitBtn = review.querySelector<HTMLButtonElement>('button[type="submit"]');
    const placeholderBoxes = boxes.filter((b) => b.dataset["kind"] === "placeholder");
    const body = {
        series,
        placeholders: placeholderBoxes.map(idOf),
        tag: boxes
            .filter((b) => b.dataset["kind"] === "tag")
            .map((b) => ({ uuid: b.dataset["uuid"] ?? "", hcBookId: idOf(b) })),
        dismiss: [] as number[],
    };
    if (submitBtn) submitBtn.disabled = true;
    sayApply("Applying…");
    api<{ placeholders: number; tagged: number; bulkJobs?: BulkJobRef[]; errors?: string[] }>("POST", "/api/hardcover/apply", body)
        .then((res) => {
            if (res.bulkJobs?.length) {
                if (res.placeholders > 0 && !res.errors?.length) {
                    for (const box of placeholderBoxes) {
                        box.checked = false;
                        box.disabled = true;
                        const rowBody = box.closest("li.hc-row")?.querySelector<HTMLElement>(".hc-body");
                        if (rowBody && !rowBody.querySelector(".hc-bulk-badge")) {
                            rowBody.append(el("span", { className: "hc-badge hc-bulk-badge hc-bulk-done" }, "Placeholder added"));
                        }
                    }
                }
                if (res.errors?.length) {
                    bulkHadImmediateErrors = true;
                    const done = `${res.placeholders} placeholder${res.placeholders === 1 ? "" : "s"} made, ${res.tagged} book${res.tagged === 1 ? "" : "s"} queued for tagging.`;
                    sayApply(`${done} Not done: ${res.errors.join("; ")}`, true);
                } else if (res.placeholders > 0) {
                    sayApply(`${res.placeholders} placeholder${res.placeholders === 1 ? "" : "s"} made.`);
                } else {
                    const statusEl = maybeId("hc-apply-status");
                    if (statusEl) statusEl.hidden = true;
                }
                trackBulkJobs(res.bulkJobs, true);
                return;
            }
            const done = `${res.placeholders} placeholder${res.placeholders === 1 ? "" : "s"} made, ${res.tagged} book${res.tagged === 1 ? "" : "s"} queued for tagging.`;
            if (res.errors?.length) sayApply(`${done} Not done: ${res.errors.join("; ")}`, true);
            else {
                sayApply(done);
                setTimeout(() => location.reload(), 1200);
            }
        })
        .catch((err: unknown) => sayApply(errorMessage(err), true))
        .finally(() => {
            if (submitBtn) submitBtn.disabled = false;
        });
});

maybeId("hc-dismiss")?.addEventListener("click", () => {
    const ids = ticked().map(idOf).filter((n) => n > 0);
    if (!ids.length) {
        sayApply("Tick the suggestions to dismiss.", true);
        return;
    }
    api("POST", "/api/hardcover/apply", { series, placeholders: [], tag: [], dismiss: ids })
        .then(() => location.reload())
        .catch((err: unknown) => sayApply(errorMessage(err), true));
});

maybeId("hc-undismiss")?.addEventListener("click", () => {
    api("POST", "/api/hardcover/undismiss", { series, ids: [] })
        .then(() => location.reload())
        .catch((err: unknown) => sayApply(errorMessage(err), true));
});

// "Not a match": the library book isn't this one; a placeholder is made: the library book isn't this one.
review?.addEventListener("click", (e) => {
    const btn = (e.target as Element).closest<HTMLButtonElement>("button[data-notmatch]");
    if (!btn) return;
    const hcBookId = Number(btn.dataset["notmatch"] ?? "0");
    const uuid = btn.dataset["uuid"] ?? "";
    if (!(hcBookId > 0) || !uuid) return;
    btn.disabled = true;
    api<{ placeholder?: string; error?: string }>("POST", "/api/hardcover/notmatch", { series, uuid, hcBookId })
        .then((res) => {
            if (res.error) {
                sayApply(`Not matched again, but no placeholder was made: ${res.error}`, true);
                setTimeout(() => reloadKeepingTicks(), 2500);
            } else reloadKeepingTicks();
        })
        .catch((err: unknown) => {
            sayApply(errorMessage(err), true);
            btn.disabled = false;
        });
});

// A dismissed "Not a match": "Restore match".
review?.addEventListener("click", (e) => {
    const btn = (e.target as Element).closest<HTMLButtonElement>("button[data-unrefuse]");
    if (!btn) return;
    const hcBookId = Number(btn.dataset["unrefuse"] ?? "0");
    const uuid = btn.dataset["uuid"] ?? "";
    if (!(hcBookId > 0) || !uuid) return;
    btn.disabled = true;
    api("POST", "/api/hardcover/undismiss", { series, ids: [], notMatch: [{ uuid, hcBookId }] })
        .then(() => reloadKeepingTicks())
        .catch((err: unknown) => {
            sayApply(errorMessage(err), true);
            btn.disabled = false;
        });
});

// One row's "Not in this series" / "Dismiss", or a dismissed row's "Restore".
review?.addEventListener("click", (e) => {
    const btn = (e.target as Element).closest<HTMLButtonElement>("button[data-dismiss], button[data-restore]");
    if (!btn) return;
    const dismiss = btn.dataset["dismiss"];
    const id = Number(dismiss ?? btn.dataset["restore"] ?? "0");
    if (!(id > 0)) return;
    btn.disabled = true;
    const done =
        dismiss !== undefined
            ? api("POST", "/api/hardcover/apply", { series, placeholders: [], tag: [], dismiss: [id] })
            : api("POST", "/api/hardcover/undismiss", { series, ids: [id] });
    done.then(() => reloadKeepingTicks()).catch((err: unknown) => {
        sayApply(errorMessage(err), true);
        btn.disabled = false;
    });
});

// A request for this series already waiting (from before): follow it.
const waiting = page ? document.querySelector<HTMLElement>(".hc-job[data-job]") : null;
if (waiting && page) {
    const id = Number(waiting.dataset["job"]);
    api<{ jobs: HardcoverJob[] }>("GET", `/api/hardcover/jobs?ids=${id}`)
        .then(async (res) => {
            const job = res.jobs[0];
            if (!job) return;
            const end = await follow(job);
            if (end.state === "done" && end.kind !== "candidates") location.reload();
        })
        .catch((err: unknown) => say(errorMessage(err), true));
}

// ---------------------------------------------------------------------------
// An author's series
// ---------------------------------------------------------------------------

const authorPage = maybeId("hc-author");

function rowState(name: string, text: string): void {
    for (const li of document.querySelectorAll<HTMLElement>(".hc-series li[data-series]")) {
        if (li.dataset["series"] === name) {
            const s = li.querySelector<HTMLElement>("[data-state]");
            if (s) s.textContent = text;
        }
    }
}

function describe(j: HardcoverJob): string {
    switch (j.state) {
        case "queued":
            return "queued";
        case "running":
            return "asking Hardcover…";
        case "held":
            return j.notBefore ? `waiting for Hardcover's limit (${new Date(j.notBefore * 1000).toUTCString()})` : "waiting for Hardcover's limit";
        case "failed":
            return `failed: ${j.error ?? ""}`;
    }
    const r = j.result;
    if (r?.linked) return `linked to ${r.hcName ?? "?"} (${r.books ?? 0} books${r.parts && r.parts > 1 ? ` in ${r.parts} parts` : ""})`;
    if (r?.needsChoice) return "more than one match: choose on its review page";
    return "done";
}

maybeId("hc-batch", HTMLButtonElement)?.addEventListener("click", (e) => {
    const btn = e.currentTarget as HTMLButtonElement;
    const names = [...document.querySelectorAll<HTMLInputElement>(".hc-series input.hc-tick:checked")].map((b) => b.value);
    const max = Number(authorPage?.dataset["max"] ?? "25");
    if (!names.length) {
        say("Tick the series to check.", true);
        return;
    }
    if (names.length > max) {
        say(`At most ${max} series at once.`, true);
        return;
    }
    btn.disabled = true;
    api<{ ids: number[]; usage: HardcoverUsage }>("POST", "/api/hardcover/batch", {
        author: authorPage?.dataset["author"] ?? "",
        series: names,
    })
        .then(async (res) => {
            showUsage(res.usage);
            say(`${res.ids.length} series queued. You can leave this page: requests that hit Hardcover's limit run when it resets.`);
            let open = res.ids;
            while (open.length) {
                await sleep(2000);
                const st = await api<{ jobs: HardcoverJob[]; usage: HardcoverUsage }>("GET", `/api/hardcover/jobs?ids=${open.join(",")}`);
                showUsage(st.usage);
                for (const j of st.jobs) rowState(j.series, describe(j));
                open = st.jobs.filter((j) => j.state !== "done" && j.state !== "failed").map((j) => j.id);
                if (st.jobs.every((j) => j.state === "held")) await sleep(28_000);
            }
            say("All checked. Open a series' review to apply its suggestions.");
        })
        .catch((err: unknown) => say(errorMessage(err), true))
        .finally(() => (btn.disabled = false));
});

// ---------------------------------------------------------------------------
// Waiting requests (every Hardcover page, and /missing)
// ---------------------------------------------------------------------------

for (const b of document.querySelectorAll<HTMLButtonElement>("button.hc-cancel")) {
    b.addEventListener("click", () => {
        b.disabled = true;
        api("DELETE", `/api/hardcover/jobs/${encodeURIComponent(b.dataset["job"] ?? "")}`)
            .then(() => b.closest("li")?.remove())
            .catch((err: unknown) => {
                b.disabled = false;
                showAnchoredNote(errorMessage(err));
            });
    });
}
