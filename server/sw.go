package main

// The service worker (web/sw.ts), the offline page it shows, and the web
// app manifest. Together they make CalibreFast an app that can be installed
// ("Install app" / "Add to Home screen" in Chrome on Android) and that reads
// EPUBs and PDFs kept in the browser with no server; see web/book-cache.ts and
// web/offline.ts.

import (
	"encoding/json"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// readerVendor are the libraries the readers load (templates/reader.html,
// web/vendor.ts for pdf.js), kept by the service worker with our own scripts.
// The files pdf.js fetches only when a PDF needs them (fonts, decoders) are
// kept as they're fetched instead (web/sw.ts).
var readerVendor = []string{
	"/static/vendor/jszip@3.10.2/dist/jszip.min.js",
	"/static/vendor/epubjs@0.3.93/dist/epub.min.js",
	"/static/vendor/pdfjs-dist@5.7.284/build/pdf.min.mjs",
	"/static/vendor/pdfjs-dist@5.7.284/build/pdf.worker.min.mjs",
}

var workerScript = sync.OnceValues(func() ([]byte, error) {
	file, ok := assetNames["sw.js"]
	if !ok {
		return nil, errNoWorker
	}
	body := assetFiles["/"+distDir+"/"+file]
	if body == nil {
		return nil, errNoWorker
	}
	// The scripts and styles to keep: this build's, plus the reader's libraries.
	var keep []string
	for name, f := range assetNames {
		// Not TV mode's: a TV keeps it once it has fetched it (web/sw.ts).
		if name != "sw.js" && name != "tv.js" && !strings.HasSuffix(f, ".map") {
			keep = append(keep, "/"+distDir+"/"+f)
		}
	}
	for _, v := range readerVendor {
		if assetFiles[v] != nil {
			keep = append(keep, v)
		}
	}
	sort.Strings(keep)
	plain, err := body.plain()
	if err != nil {
		return nil, err
	}
	list, err := json.Marshal(keep)
	if err != nil {
		return nil, err
	}
	// The list goes in front, so the worker changes with every build (and
	// browsers install the new one).
	return append([]byte("self.CF_ASSETS="+string(list)+";\n"), plain...), nil
})

type workerError string

func (e workerError) Error() string { return string(e) }

const errNoWorker = workerError("sw.js isn't built; run `go generate ./...` in the repository root")

// serveWorker: GET /sw.js. Revalidated every time (browsers check it for
// updates), and allowed to control the whole site.
func serveWorker(w http.ResponseWriter, r *http.Request) {
	body, err := workerScript()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Service-Worker-Allowed", "/")
	_, _ = w.Write(body)
}

// offlineHandler: GET /offline, the page the service worker shows when the
// server can't be reached. It's the same for everyone (the list of kept
// books is filled in by the browser). On a private server it, like /sw.js,
// needs a session: the worker is only registered by signed-in pages, and
// fetches both (with the cookie) when it installs.
func offlineHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	logErr(templates.ExecuteTemplate(w, "offline.html", PageData{Title: SiteTitle}), "render offline page")
}

// iconDir holds the app's icons (static/icons/, loaded like static/vendor).
// They're public: the sign-in page shows no icon, but the browser may fetch
// them without a session. Their names carry a version, as they're cached
// for good: draw a new one under a new name.
const iconDir = "static/icons"

var appIcons = []struct{ Src, Sizes string }{
	{"/static/icons/icon-192-v1.png", "192x192"},
	{"/static/icons/icon-512-v1.png", "512x512"},
}

// themeColor: the top bar's colour, for the browser's own bars and the
// installed app's title bar; backgroundColor: the page's, for its splash screen.
const (
	themeColor      = "#141414"
	backgroundColor = "#111111"
)

// themeScript sets <html data-theme> before the first paint, so a light
// page doesn't flash dark: this device's choice ("cf-theme" in
// localStorage, set on /preferences), or the system's. It follows the
// system and other tabs as they change, and sets the browser bar's colour
// once the styles are in. web/theme-pref.ts does the same for the
// Preferences page's choice; keep the two in step.
const themeScript = `
    <script>(function(){var d=document.documentElement,q=matchMedia("(prefers-color-scheme: light)"),a=function(){var p=null;try{p=localStorage.getItem("cf-theme")}catch(x){}d.setAttribute("data-theme",p==="light"||p==="dark"?p:q.matches?"light":"dark");var m=document.querySelector('meta[name="theme-color"]'),b=getComputedStyle(d).getPropertyValue("--bg-primary").trim();if(m&&b)m.setAttribute("content",b)};a();q.addEventListener("change",a);addEventListener("storage",function(e){if(e.key==="cf-theme"||e.key===null)a()});document.addEventListener("DOMContentLoaded",a)})()</script>`

// tvWidth is how many CSS pixels wide a page is on a TV. Its web view would
// say 960, which makes everything too big for the few feet it's seen from.
// The app must allow it (useWideViewPort, android/shell Shell.kt).
const tvWidth = "1280"

// tvScript turns on TV mode (web/tv.ts): <html data-tv> before the first
// paint, for the styles, and the script, which no other device loads. It's
// for the Fire TV app (android/), known by its user agent, or a browser with
// localStorage "cf-tv" = "1". Decided in the browser, so pages stay the same
// for everyone. It also lays the page out tvWidth wide, once the page's own
// viewport tag, further on in the <head>, is there; a desktop browser
// ignores that, so test there in a window of 1280×720.
func tvScript() string {
	src, err := assetURL("tv.js")
	if err != nil {
		return ""
	}
	return `
    <script>(function(){var t=navigator.userAgent.indexOf("` + tvUserAgent + `")>=0;try{t=t||localStorage.getItem("cf-tv")==="1"}catch(x){}if(t){document.documentElement.setAttribute("data-tv","");var o=new MutationObserver(function(){var v=document.querySelector("meta[name=viewport]");if(v){o.disconnect();v.setAttribute("content","width=` + tvWidth + `")}});o.observe(document.documentElement,{childList:true,subtree:true});import("` + src + `")}})()</script>`
}

// appHead is the template function appHead: what every signed-in page's
// <head> has for the installed app. The manifest needs a session on a
// private library (it names the library), so it's fetched with the cookie.
// {{ appHead "reader" }} leaves out the theme colour: the readers set their
// own, from the reading theme (web/reader-chrome.ts).
func appHead(page ...string) template.HTML {
	theme := `
    <meta name="theme-color" content="` + themeColor + `">`
	if len(page) > 0 && page[0] == "reader" {
		theme = ""
	}
	if theme != "" {
		theme += themeScript
	}
	return template.HTML(`<link rel="manifest" href="/manifest.webmanifest" crossorigin="use-credentials">` + theme + tvScript() + `
    <link rel="icon" type="image/png" sizes="32x32" href="/static/icons/icon-32-v1.png">
    <link rel="apple-touch-icon" href="/static/icons/icon-180-v1.png">`)
}

// manifestHandler: GET /manifest.webmanifest. The app opens on the library;
// offline, that's the offline page (web/sw.ts), with the books kept here.
func manifestHandler(w http.ResponseWriter, r *http.Request) {
	type icon struct {
		Src     string `json:"src"`
		Sizes   string `json:"sizes"`
		Type    string `json:"type"`
		Purpose string `json:"purpose"`
	}
	var icons []icon
	for _, i := range appIcons {
		// The icons fill their square (no transparent corners), with the
		// book inside the middle 80%: fine as is and when masked to a shape.
		icons = append(icons, icon{i.Src, i.Sizes, "image/png", "any"}, icon{i.Src, i.Sizes, "image/png", "maskable"})
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	logErr(json.NewEncoder(w).Encode(map[string]any{
		"id":               "/",
		"name":             SiteTitle,
		"short_name":       SiteTitle,
		"start_url":        "/",
		"scope":            "/",
		"display":          "standalone",
		"background_color": backgroundColor,
		"theme_color":      themeColor,
		"icons":            icons,
	}), "write manifest")
}
