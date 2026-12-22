// Types for the third-party libraries in static/vendor/ (htmx, epub.js,
// pdf.js, DOMPurify). Only the parts CalibreFast uses are described — extend as needed.

// ---- htmx (global, loaded by <script> on library pages) --------------------
interface HtmxApi {
    /** source: the element the request is for (its hx-preload response is used). */
    /** fetch: answers the request instead of the network (it's copied onto the request's context). */
    ajax(
        method: string,
        url: string,
        options: { target: string; swap?: string; source?: Element; fetch?: () => Promise<Response> },
    ): Promise<void>;
    process(element: Element): void;
    /** init gets htmx's internal API once, when the extension is registered. */
    registerExtension(name: string, ext: { init?(api: HtmxInternalApi): void }): boolean;
}
interface HtmxInternalApi {
    /**
     * Replace what htmx parses responses with (createHTML), runs swapped
     * <script>s with (createScript), and compiles hx-on handlers with.
     */
    initSecurity(
        policy: { createHTML(html: string): unknown; createScript(script: string): unknown },
        functionCtor: unknown,
        asyncFunctionCtor: unknown,
    ): void;
}
declare const htmx: HtmxApi | undefined;

// ---- epub.js (global ePub, loaded by <script>) -----------------------------
declare namespace EpubJS {
    interface NavItem {
        label: string;
        href: string;
        subitems?: NavItem[];
    }
    interface Location {
        /** index: the spine item (chapter); displayed: the screen within it. */
        start: { cfi: string; index: number; percentage?: number; displayed?: { page: number; total: number } };
        end: { cfi: string; index?: number; displayed?: { page: number; total: number } };
        atStart?: boolean;
        atEnd?: boolean;
    }
    interface Section {
        href: string;
        /** Its place in the spine. */
        index: number;
        /** The chapter after or before it in reading order. */
        next(): Section | undefined;
        prev(): Section | undefined;
        /** Absolute path inside the book, e.g. "/OEBPS/Text/ch1.xhtml". */
        url: string;
        load(request: (url: string) => Promise<unknown>): Promise<Element>;
        /** The loaded chapter (while loaded). */
        document?: Document;
        /** The chapter's markup as it will be rendered (set while rendering). */
        output?: string;
        /** Matches in the loaded chapter's text. */
        find(query: string): { cfi: string; excerpt: string }[];
        /** The CFI of a range in the loaded chapter. */
        cfiFromRange(range: Range): string;
        unload(): void;
    }
    interface Spine {
        length?: number;
        hooks: { serialize: { register(fn: (output: string, section: Section) => Promise<void> | void): void } };
        get(target: number | string): Section | null;
    }
    interface View {
        document: Document;
        /** The view's box (holding the iframe) inside the manager's .epub-container. */
        element: HTMLElement;
        /** The highlights' SVG layer, once one is drawn; render() places them again from their text. */
        pane?: { render(): void };
        section: Section;
        /** The rendered chapter, once it is. */
        contents?: Contents;
        width(): number;
        /** Sizes the frame to its text. */
        expand(): void;
        show(): void;
        /** Where a CFI or #id is within the chapter's frame. */
        locationOf(target: string): { left: number; top: number };
    }
    interface Views {
        length: number;
        all(): View[];
        first(): View | undefined;
        last(): View | undefined;
        find(section: Section): View | undefined;
        remove(view: View): void;
        show(): void;
    }
    /** epub.js internal: the default view manager, which lays chapters out (reader-run.ts). */
    interface Manager {
        container: HTMLElement;
        views: Views;
        isPaginated: boolean;
        settings: { axis?: string; direction?: string };
        viewSettings: { forceEvenPages: boolean };
        layout: { name: string; delta: number; pageWidth: number };
        next(): Promise<void> | void;
        prev(): Promise<void> | void;
        display(section: Section, target?: string | number): Promise<void>;
        append(section: Section): Promise<unknown>;
        prepend(section: Section): Promise<unknown>;
        counter(size: { widthDelta: number; heightDelta: number }): void;
        clear(): void;
        moveTo(place: { left: number; top: number }, viewWidth?: number): void;
        scrollTo(x: number, y: number, silent: boolean): void;
        isVisible(view: View, before: number, after: number, box?: DOMRect): boolean;
        afterResized(view: View): void;
        updateAxis(axis: string): void;
        updateLayout(): void;
    }
    /** A rendered chapter (its iframe's document). */
    interface Contents {
        document: Document;
        window: Window;
        /** The chapter's place in the spine. */
        sectionIndex: number;
        /** The CFI of a range in this chapter. */
        cfiFromRange(range: Range): string;
        /** epub.js internal: measures the text again and, if it changed, resizes the view to fit. */
        resizeCheck(): void;
        /** epub.js internal: how wide the laid out text is, all its pages together. */
        textWidth(): number;
    }
    interface Rendition {
        display(target?: string): Promise<void>;
        /** Shows the screen holding a point of the chapter on screen (px within its frame); not for right-to-left books. */
        moveTo(at: { left: number; top: number }): void;
        next(): Promise<void>;
        prev(): Promise<void>;
        on(event: "relocated", cb: (location: Location) => void): void;
        on(event: "rendered", cb: (section: Section, view: View) => void): void;
        /** A chapter couldn't be shown. */
        on(event: "displayerror", cb: (err: unknown) => void): void;
        /** epub.js internal: the display() under way. */
        displaying?: { reject(err: unknown): void };
        on(event: "resized", cb: (size: { width: number; height: number }) => void): void;
        /** The DOM range of a CFI, when its chapter is on screen. */
        getRange(cfi: string): Range | undefined;
        /** Lays the chapter out again for the container's size, at the same place. */
        resize(): void;
        /** "paginated" or "scrolled-doc". */
        flow(flow: string): void;
        getContents(): Contents[];
        /** epub.js internal: divisor is columns per screen (2 in a spread); displayed pages count columns. delta: px from one screen to the next. */
        _layout?: { divisor?: number; delta?: number; spread(spread: string | undefined, minWidth: number): void };
        /** epub.js internal: minSpreadWidth is the narrowest screen (px) shown as two pages. */
        settings: { minSpreadWidth: number };
        /** epub.js internal: the queue next()/prev() run on. A task runs whole within one frame. */
        q: { enqueue<T>(task: () => T): Promise<Awaited<T>> };
        /** epub.js internal: the view manager behind next()/prev() (unqueued, no "relocated"). */
        manager?: Manager;
        /** epub.js internal: works out where the reader is and emits "relocated". */
        reportLocation(): Promise<void>;
        /** The chapters on screen: the manager's collection, or [] before there is one. */
        views(): Views | View[];
        hooks: { content: { register(fn: (contents: Contents) => void): void } };
        annotations: {
            highlight(cfi: string, data?: object, cb?: () => void, className?: string, styles?: Record<string, string>): void;
            remove(cfi: string, type: string): void;
        };
    }
    interface Book {
        ready: Promise<void>;
        /** The package is read, and the hooks epub.js adds itself are in place. */
        opened: Promise<unknown>;
        spine: Spine;
        navigation: { toc: NavItem[] };
        locations: {
            /** Milliseconds generate() waits after each chapter (epub.js: 100). */
            pause: number;
            generate(chars: number): Promise<string[]>;
            /** The generated locations, to store and load() later. */
            save(): string;
            load(locations: string): string[];
            percentageFromCfi(cfi: string): number;
            cfiFromPercentage(percentage: number): string;
            locationFromCfi(cfi: string): number;
            length(): number;
        };
        /** Print page numbers, when the book has a page list. */
        pageList?: { pages: string[]; lastPage: number; pageFromCfi(cfi: string): number };
        packaging?: { navPath?: string; ncxPath?: string; metadata?: { title?: string; creator?: string; language?: string; direction?: string; layout?: string } };
        renderTo(element: string | Element, options: { width: string; height: string; flow: string; minSpreadWidth?: number }): Rendition;
        coverUrl(): Promise<string | null>;
        load(path: string): Promise<unknown>;
        /** The URL of a file named in the package. */
        resolve(path: string): string;
        /** Only when opened from a whole .epub (ArrayBuffer). */
        archive: { createUrl(path: string, options?: { base64?: boolean }): Promise<string> };
    }
}
/**
 * Opening from an ArrayBuffer of the whole .epub needs the JSZip global. A
 * URL with requestMethod reads every file through that function instead.
 */
declare function ePub(
    source: string | ArrayBuffer,
    options?: {
        requestMethod?: (url: string, type?: string | null) => Promise<unknown>;
        replacements?: "none" | "blobUrl" | "base64";
    },
): EpubJS.Book;
interface Window {
    ePub?: typeof ePub;
}

// ---- pdf.js (ES module imported by web/vendor.ts) --------------------------
declare namespace PdfJS {
    interface Viewport {
        /** Device pixels at this viewport's scale. */
        width: number;
        height: number;
        /** [x1, y1, x2, y2] in PDF units to viewport pixels (corners in no particular order). */
        convertToViewportRectangle(rect: number[]): number[];
    }
    interface RenderTask {
        /** Rejects with a RenderingCancelledException after cancel(). */
        promise: Promise<void>;
        cancel(): void;
    }
    interface Page {
        getViewport(options: { scale: number }): Viewport;
        render(options: {
            canvasContext: CanvasRenderingContext2D;
            viewport: Viewport;
            /** Applied after the viewport's own: used to draw one region of the page. */
            transform?: number[];
        }): RenderTask;
        getTextContent(): Promise<{ items: (TextItem | { type: string })[] }>;
        streamTextContent(): ReadableStream;
        getAnnotations(): Promise<Annotation[]>;
        /** Frees what drawing it left in memory (its images above all); it can be drawn again. */
        cleanup(): boolean;
    }
    interface TextItem {
        str: string;
        /** The text's line ends after this item. */
        hasEOL: boolean;
        /** [a, b, c, d, e, f]: the text's matrix in PDF units; (e, f) is the start of its baseline. */
        transform: number[];
        /** Its advance in PDF units. */
        width: number;
    }
    /** A destination inside the document: a name, or [page reference, …]. */
    type Dest = string | unknown[] | null;
    interface Annotation {
        subtype: string;
        /** [x1, y1, x2, y2] in PDF units. */
        rect: number[];
        /** Links: an http(s)/mailto URL pdf.js has checked, */
        url?: string;
        /** or a place in the document. */
        dest?: Dest;
    }
    interface OutlineItem {
        title: string;
        dest: Dest;
        items?: OutlineItem[];
    }
    interface Document {
        numPages: number;
        getPage(n: number): Promise<Page>;
        getOutline(): Promise<OutlineItem[] | null>;
        getDestination(id: string): Promise<unknown[] | null>;
        getPageIndex(ref: unknown): Promise<number>;
        /** metadata: the XMP packet, when there is one. */
        getMetadata(): Promise<{ info?: { Title?: unknown; Author?: unknown; /** The document's /Lang. */ Language?: unknown; [key: string]: unknown }; metadata: { getRaw(): string } | null }>;
        /** Stops loading and frees the worker's copy. */
        destroy(): Promise<void>;
        /** Resolves once the whole file has arrived (pdf.js fetches the rest in the background). */
        getDownloadInfo(): Promise<{ length: number }>;
        /** The whole file, once it has all arrived. */
        getData(): Promise<Uint8Array>;
    }
    /** pdf.js asks for bytes [begin, end) with requestDataRange; they're handed over with onDataRange. */
    interface RangeTransport {
        requestDataRange(begin: number, end: number): void;
        onDataRange(begin: number, chunk: Uint8Array): void;
        /** The file's next bytes, after initialData and those before (streaming the rest). */
        onDataProgressiveRead(chunk: Uint8Array): void;
        /** All of the file has been given. */
        onDataProgressiveDone(): void;
    }
    interface LoadOptions {
        /** Fetch only what's asked for, not the rest in the background. */
        disableAutoFetch?: boolean;
        disableStream?: boolean;
    }
    /** Selectable text over a page: spans placed in % of the container, sized by --total-scale-factor. */
    interface TextLayer {
        render(): Promise<void>;
        cancel(): void;
    }
    interface Lib {
        GlobalWorkerOptions: { workerSrc: string; workerPort: Worker | null };
        getDocument(
            src: LoadOptions & {
                /** Where to read it from (in ranges, while the rest streams in), or… */
                url?: string;
                /** …the whole file, already in memory (pdf.js takes it over), or… */
                data?: Uint8Array;
                /** …parts of it, as pdf.js asks for them (openPdfRanges). */
                range?: RangeTransport;
                rangeChunkSize?: number;
                wasmUrl?: string;
                cMapUrl?: string;
                cMapPacked?: boolean;
                standardFontDataUrl?: string;
                iccUrl?: string;
            },
        ): {
            promise: Promise<Document>;
            /** Called as the file arrives: bytes so far, and in all (0 when unknown). */
            onProgress?: (p: { loaded: number; total: number }) => void;
            /** Stops loading: the promise rejects. */
            destroy(): Promise<void>;
        };
        /** A PDF of length bytes whose start (initialData) is known; the rest is asked for. */
        PDFDataRangeTransport: new (length: number, initialData: Uint8Array | null) => RangeTransport;
        TextLayer: new (options: { textContentSource: ReadableStream; container: HTMLElement; viewport: Viewport }) => TextLayer;
    }
}

// ---- DOMPurify (global, loaded by <script> on the metadata editor) ---------
declare namespace DOMPurifyTypes {
    interface Config {
        ALLOWED_TAGS?: string[];
        ALLOWED_ATTR?: string[];
        ADD_FORBID_CONTENTS?: string[];
        RETURN_DOM_FRAGMENT?: boolean;
        /** Its parsing goes through this policy (web/trusted.ts) instead of its own "dompurify". */
        TRUSTED_TYPES_POLICY?: { createHTML(html: string): unknown; createScriptURL(url: string): unknown };
    }
    interface AttrHookData {
        attrName: string;
        attrValue: string;
        keepAttr: boolean;
    }
    interface Purifier {
        sanitize(dirty: string, cfg: Config & { RETURN_DOM_FRAGMENT: true }): DocumentFragment;
        addHook(hook: "uponSanitizeElement", fn: (node: Node) => void): void;
        addHook(hook: "uponSanitizeAttribute", fn: (node: Element, data: AttrHookData) => void): void;
    }
}
declare const DOMPurify: DOMPurifyTypes.Purifier;
