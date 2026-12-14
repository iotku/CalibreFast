// The book upload page (templates/upload.html, server/upload.go).
//
// Files are grouped by filename stem (keeping multiple formats of one book
// together) and sent in batches under the server's chunk size, with chunked
// upload sessions for oversized single files or multi-format books so uploads
// never hit reverse-proxy body limits (e.g. Cloudflare's 100 MB cap).

import { buildCoverPicker } from "./cover-picker.js";
import {
    parseUploadChunkBytes,
    planUploadBatches,
    uploadFiles,
    type UploadProgress,
} from "./chunked-upload.js";
import { byId, el, errorMessage } from "./dom.js";

interface DuplicateBook {
    uuid: string;
    title: string;
    authors?: string[];
    same_file?: boolean;
}

interface DuplicateCheck {
    books: DuplicateBook[];
}

interface PlaceholderChoiceRow {
    uuid: string;
    title: string;
    authors?: string;
    series?: string;
    index?: string;
    why: string;
}

interface UploadResult {
    title: string;
    authors?: string[];
    formats?: string[];
    uuid?: string;
    error?: string;
    files?: string[];
    duplicate?: DuplicateCheck;
    seriesFromPlaceholder?: string;
    placeholders?: PlaceholderChoiceRow[];
}

const ALLOWED_EXTS = new Set([".epub", ".pdf", ".mobi", ".azw3", ".djvu"]);
const KNOWN_FORMATS = new Set(["epub", "pdf", "mobi", "azw3", "djvu"]);

const mainEl = document.querySelector("main");
const chunkBytes = parseUploadChunkBytes(mainEl?.dataset["uploadChunkBytes"]);

const dropZone = byId("drop-zone");
const fileInput = byId("file-input", HTMLInputElement);
const staging = byId("staging");
const fileList = byId("file-list");
const fileCount = byId("file-count");
const btnUpload = byId("btn-upload", HTMLButtonElement);
const btnClear = byId("btn-clear", HTMLButtonElement);
const uploadStatus = byId("upload-status");
const progressWrap = byId("progress-wrap");
const progressBar = byId("progress-bar");
const results = byId("results");
const resultsList = byId("results-list");
const uploadAgain = byId("upload-again");
const uploadAgainLink = byId("upload-again-link");

let stagedFiles: File[] = [];
let uploading = false;

dropZone.addEventListener("dragover", (e) => {
    e.preventDefault();
    if (!uploading) dropZone.classList.add("drag-over");
});
dropZone.addEventListener("dragleave", () => dropZone.classList.remove("drag-over"));
dropZone.addEventListener("drop", (e) => {
    e.preventDefault();
    dropZone.classList.remove("drag-over");
    if (uploading || !e.dataTransfer?.files) return;
    addFiles(Array.from(e.dataTransfer.files));
});
fileInput.addEventListener("change", () => {
    if (!uploading && fileInput.files) {
        addFiles(Array.from(fileInput.files));
    }
    fileInput.value = "";
});

btnClear.addEventListener("click", () => {
    if (uploading) return;
    stagedFiles = [];
    renderFileList();
});

uploadAgainLink.addEventListener("click", () => {
    if (uploading) return;
    stagedFiles = [];
    renderFileList();
    resultsList.replaceChildren();
    results.classList.remove("visible");
    uploadAgain.classList.remove("visible");
    uploadStatus.textContent = "";
    progressWrap.classList.remove("visible");
    progressBar.style.width = "0%";
});

function addFiles(incoming: File[]): void {
    for (const f of incoming) {
        const dot = f.name.lastIndexOf(".");
        const ext = dot >= 0 ? f.name.slice(dot).toLowerCase() : "";
        if (!ALLOWED_EXTS.has(ext)) continue;
        const dup = stagedFiles.some((s) => s.name === f.name && s.size === f.size);
        if (!dup) stagedFiles.push(f);
    }
    renderFileList();
}

function renderFileList(): void {
    fileList.replaceChildren();
    fileCount.textContent = String(stagedFiles.length);
    btnUpload.disabled = uploading || stagedFiles.length === 0;
    btnClear.disabled = uploading;
    fileInput.disabled = uploading;

    if (stagedFiles.length === 0) {
        staging.classList.remove("visible");
        return;
    }
    staging.classList.add("visible");

    for (let i = 0; i < stagedFiles.length; i++) {
        const f = stagedFiles[i]!;
        const dot = f.name.lastIndexOf(".");
        const ext = dot >= 0 ? f.name.slice(dot + 1).toLowerCase() : "";
        const extSpan = el("span", { className: `file-ext ext-${KNOWN_FORMATS.has(ext) ? ext : "other"}` }, ext);
        const nameSpan = el("span", { className: "file-name", title: f.name }, f.name);
        const sizeSpan = el("span", { className: "file-size" }, fmtSize(f.size));
        const removeBtn = el(
            "button",
            {
                type: "button",
                className: "file-remove",
                title: "Remove",
                disabled: uploading,
            },
            "×",
        );
        removeBtn.addEventListener("click", () => {
            if (uploading) return;
            stagedFiles.splice(i, 1);
            renderFileList();
        });
        fileList.append(el("li", { className: "file-item" }, extSpan, nameSpan, sizeSpan, removeBtn));
    }
}

btnUpload.addEventListener("click", () => {
    if (uploading || stagedFiles.length === 0) return;
    void doUpload();
});

function formatBatchStatus(
    p: UploadProgress,
    batchIdx: number,
    batchCount: number,
    overallPct: number,
): string {
    const batchPrefix = batchCount > 1 ? `batch ${batchIdx + 1} of ${batchCount}` : "";
    if (p.phase === "processing") {
        return batchPrefix ? `Processing ${batchPrefix}…` : "Processing…";
    }
    if (p.parts && p.parts > 1 && p.part) {
        if (batchPrefix) {
            return `Uploading ${batchPrefix} (part ${p.part} of ${p.parts}, ${overallPct}%)…`;
        }
        return `Uploading part ${p.part} of ${p.parts} (${overallPct}%)…`;
    }
    if (batchPrefix) {
        return `Uploading ${batchPrefix} (${overallPct}%)…`;
    }
    return overallPct > 0 ? `Uploading (${overallPct}%)…` : "Uploading…";
}

async function doUpload(): Promise<void> {
    uploading = true;
    renderFileList();
    uploadStatus.textContent = "Uploading…";
    progressWrap.classList.add("visible");
    progressBar.style.width = "2%";

    const batches = planUploadBatches(stagedFiles, chunkBytes);
    const totalBytes = batches.reduce((sum, b) => sum + b.totalBytes, 0);
    let completedBytes = 0;

    try {
        for (let bi = 0; bi < batches.length; bi++) {
            const batch = batches[bi]!;
            const batchFiles = batch.files.slice();
            const data = await uploadFiles<UploadResult[]>({
                url: "/upload",
                fieldName: "books",
                files: batchFiles,
                chunkBytes,
                forceChunked: batch.chunked,
                onProgress: (p) => {
                    const loaded = completedBytes + Math.min(batch.totalBytes, p.loaded);
                    const ratio = totalBytes > 0 ? Math.min(1, loaded / totalBytes) : 1;
                    const pct = Math.round(ratio * 100);
                    progressBar.style.width = `${Math.max(2, pct)}%`;
                    uploadStatus.textContent = formatBatchStatus(p, bi, batches.length, pct);
                },
            });
            completedBytes += batch.totalBytes;
            renderResults(data, batchFiles);
            const done = new Set(batchFiles);
            stagedFiles = stagedFiles.filter((f) => !done.has(f));
            renderFileList();
        }
        progressBar.style.width = "100%";
        uploadStatus.textContent = "";
    } catch (err) {
        uploadStatus.textContent = "Error: " + errorMessage(err);
    } finally {
        uploading = false;
        renderFileList();
    }
}

function renderResults(items: UploadResult[], sent: File[]): void {
    results.classList.add("visible");
    uploadAgain.classList.add("visible");
    for (const item of items) {
        resultsList.appendChild(renderItem(item, sent));
    }
}

function formatRetryButtonText(p: UploadProgress): string {
    if (p.phase === "processing") return "Processing…";
    const pct = p.total > 0 ? Math.round((p.loaded / p.total) * 100) : 0;
    if (p.parts && p.parts > 1 && p.part) {
        return `Uploading part ${p.part}/${p.parts} (${pct}%)…`;
    }
    return pct > 0 ? `Uploading (${pct}%)…` : "Uploading…";
}

function renderDuplicate(item: UploadResult, sent: File[]): HTMLElement {
    const dup = item.duplicate!;
    const sameFile = dup.books.some((b) => b.same_file);
    const matches = dup.books.map((b) => {
        const by = (b.authors ?? []).join(" & ");
        const link = el("a", { href: `/book/get/${encodeURIComponent(b.uuid)}`, target: "_blank" }, b.title);
        return el(
            "li",
            {},
            link,
            by ? " — " + by : "",
            " ",
            el("span", { className: "result-dup-why" }, b.same_file ? "identical file" : "same title & authors"),
        );
    });
    const body = el(
        "div",
        { className: "result-body" },
        el("div", { className: "result-title" }, item.title || "Untitled"),
        el("div", { className: "result-meta" }, (item.authors ?? []).join(", ")),
        el(
            "div",
            { className: "result-dup" },
            sameFile
                ? "Not added: the library already has this file."
                : "Not added: possibly already in the library.",
        ),
        el("ul", { className: "result-dup-list" }, ...matches),
    );
    const div = el(
        "div",
        { className: "result-item duplicate" + (sameFile ? " same-file" : "") },
        el("span", { className: "result-status-icon" }, "!"),
        body,
        el("span", {}),
    );
    const files = (item.files ?? [])
        .map((name) => sent.find((f) => f.name === name))
        .filter((f): f is File => f !== undefined);
    if (!sameFile && files.length) {
        const errLine = el("div", { className: "result-error", hidden: true });
        const btn = el("button", { type: "button", className: "result-override" }, "Upload anyway");
        btn.addEventListener("click", async () => {
            btn.disabled = true;
            btn.textContent = "Uploading…";
            errLine.hidden = true;
            try {
                const data = await uploadFiles<UploadResult[]>({
                    url: "/upload",
                    fieldName: "books",
                    files,
                    chunkBytes,
                    fields: { override: true },
                    onProgress: (p) => {
                        btn.textContent = formatRetryButtonText(p);
                    },
                });
                const next = data.map((r) => renderItem(r, files));
                div.replaceWith(...next);
            } catch (err) {
                btn.disabled = false;
                btn.textContent = "Upload anyway";
                errLine.textContent = "Upload failed: " + errorMessage(err);
                errLine.hidden = false;
            }
        });
        body.append(btn, errLine);
    }
    return div;
}

function renderPlaceholders(item: UploadResult, sent: File[]): HTMLElement {
    const phs = item.placeholders ?? [];
    const rows = phs.map((p) => {
        const link = el("a", { href: `/missing/${encodeURIComponent(p.uuid)}`, target: "_blank" }, p.title);
        const where = p.series ? ` — ${p.series}${p.index ? " #" + p.index : ""}` : "";
        return el(
            "li",
            {},
            link,
            p.authors ? " — " + p.authors : "",
            where,
            " ",
            el("span", { className: "result-dup-why" }, p.why),
        );
    });
    const body = el(
        "div",
        { className: "result-body" },
        el("div", { className: "result-title" }, item.title || "Untitled"),
        el("div", { className: "result-meta" }, (item.authors ?? []).join(", ")),
        el(
            "div",
            { className: "result-dup" },
            `Not added yet: it matches ${phs.length} placeholders. Adding it replaces the ones you choose.`,
        ),
        el("ul", { className: "result-dup-list" }, ...rows),
    );
    const div = el(
        "div",
        { className: "result-item duplicate" },
        el("span", { className: "result-status-icon" }, "?"),
        body,
        el("span", {}),
    );
    const files = (item.files ?? [])
        .map((name) => sent.find((f) => f.name === name))
        .filter((f): f is File => f !== undefined);
    if (!files.length) return div;

    const errLine = el("div", { className: "result-error", hidden: true });
    const buttons: HTMLButtonElement[] = [];
    const choice = (label: string, value: string): HTMLButtonElement => {
        const btn = el("button", { type: "button", className: "result-override" }, label);
        btn.addEventListener("click", async () => {
            for (const b of buttons) b.disabled = true;
            btn.textContent = "Uploading…";
            errLine.hidden = true;
            try {
                const data = await uploadFiles<UploadResult[]>({
                    url: "/upload",
                    fieldName: "books",
                    files,
                    chunkBytes,
                    fields: { placeholders: value, override: true },
                    onProgress: (p) => {
                        btn.textContent = formatRetryButtonText(p);
                    },
                });
                div.replaceWith(...data.map((r) => renderItem(r, files)));
            } catch (err) {
                for (const b of buttons) b.disabled = false;
                btn.textContent = label;
                errLine.textContent = "Upload failed: " + errorMessage(err);
                errLine.hidden = false;
            }
        });
        buttons.push(btn);
        return btn;
    };
    body.append(
        choice(`Add, replacing all ${phs.length}`, "all"),
        " ",
        choice("Add, replacing none", "none"),
        errLine,
    );
    return div;
}

function renderItem(item: UploadResult, sent: File[]): HTMLElement {
    if (item.duplicate) return renderDuplicate(item, sent);
    if (item.placeholders && item.placeholders.length) return renderPlaceholders(item, sent);
    if (item.error) {
        return el(
            "div",
            { className: "result-item error" },
            el("span", { className: "result-status-icon" }, "✕"),
            el("div", { className: "result-body" }, el("div", { className: "result-error" }, item.error)),
            el("span", {}),
        );
    }
    const fmtBadges = (item.formats ?? []).map((f) =>
        el("span", { className: `file-ext ext-${KNOWN_FORMATS.has(f) ? f : "other"}` }, f),
    );
    const id = item.uuid ? encodeURIComponent(item.uuid) : "";
    const thumbImg = el("img", { className: "result-cover-thumb result-thumb-hidden" });
    if (id) thumbImg.src = `/cover-thumb/${id}`;
    const body = el(
        "div",
        { className: "result-body" },
        el("div", { className: "result-title" }, item.title || "Untitled"),
        el("div", { className: "result-meta" }, (item.authors ?? []).join(", ")),
        item.seriesFromPlaceholder
            ? el("div", { className: "result-meta" }, `${item.seriesFromPlaceholder}, from its placeholder`)
            : "",
        el("div", { className: "result-formats" }, ...fmtBadges),
    );
    let view: HTMLElement = el("span", {});
    if (id) {
        const edit = el(
            "a",
            {
                className: "result-link",
                href: `/book/edit/${id}`,
                title: "Edit its metadata (each file's, and its placeholder's, are offered)",
            },
            "Edit",
        );
        const show = el("a", { className: "result-link", href: `/book/get/${id}` }, "View →");
        view = el("span", { className: "result-links" }, edit, show);
    }
    const div = el(
        "div",
        { className: "result-item success" },
        el("div", { className: "result-item-container" }, el("span", { className: "result-status-icon" }, "✓"), thumbImg),
        body,
        view,
    );

    if (item.uuid && item.formats && item.formats.length > 0) {
        const picker = buildCoverPicker(
            item.uuid,
            item.formats,
            (uuid) => {
                thumbImg.classList.remove("result-thumb-hidden");
                thumbImg.src = `/cover-thumb/${encodeURIComponent(uuid)}?t=${Date.now()}`;
            },
            { autoSelectDefault: true },
        );
        body.appendChild(picker);
    }
    return div;
}

function fmtSize(bytes: number): string {
    if (bytes < 1024) return bytes + " B";
    if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(0) + " KB";
    return (bytes / (1024 * 1024)).toFixed(1) + " MB";
}
