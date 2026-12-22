package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// Trusted Types.
//
// require-trusted-types-for 'script' makes the browser refuse a plain string
// at every DOM sink that turns text into markup or code (innerHTML,
// outerHTML, insertAdjacentHTML, iframe srcdoc, DOMParser, document.write,
// script src, new Worker(url), service worker registration, eval,
// Function, …). That stops the whole class of client-side XSS where data
// from a book, its metadata or a user ends up parsed as HTML or run as code,
// even where an escape was forgotten.
//
// Only values made by a named policy pass, and the trusted-types directive
// lists the only names allowed (web/trusted.ts makes them; each is for one
// narrow job). 'allow-duplicates' because bundles don't share modules: two
// scripts on one page each make their own "cf-server-html".
//
// Violations are refused and reported to /api/csp-report, which logs each
// distinct one once. -trusted-types-report-only sends the policy as
// Content-Security-Policy-Report-Only instead: reported but not refused, for
// when something breaks and a fix isn't out yet. See docs/SECURITY.md.
const cspReportPath = "/api/csp-report"

// trustedTypesPolicyNames: every name web/trusted.ts passes to createPolicy
// (TestTrustedTypesPolicyNames checks they match).
var trustedTypesPolicyNames = []string{"cf-server-html", "cf-inert-parse", "cf-dompurify", "cf-script-url", "cf-htmx", "default"}

// baselineCSP is always enforced, even when -trusted-types-report-only moves
// Trusted Types into report-only mode. Same-origin framing stays allowed for
// the metadata editor's book preview iframe; cross-origin framing is blocked.
//
// The *-src directives keep a book from loading anything from another site: a
// chapter (its iframe inherits this policy) or a description can name a
// picture, stylesheet, font, sound or frame anywhere, which would tell that
// site who opened the book and when. Our own pages load everything from here,
// or from blob: and data: URLs they made.
const baselineCSP = "frame-ancestors 'self'; base-uri 'self'; object-src 'none'; " +
	"img-src 'self' blob: data:; media-src 'self' blob: data:; font-src 'self' blob: data:; " +
	"style-src 'self' blob: data: 'unsafe-inline'; frame-src 'self' blob:"

var trustedTypesPolicy = "require-trusted-types-for 'script'; trusted-types " +
	strings.Join(trustedTypesPolicyNames, " ") + " 'allow-duplicates'; report-uri " + cspReportPath

// trustedTypesReportOnly: -trusted-types-report-only.
var trustedTypesReportOnly bool

// securityHeaders adds baseline hardening headers and the Trusted Types policy
// to every response. Individual handlers may replace a header with a stricter
// one (e.g. Referrer-Policy: no-referrer on /l/{token}, sandbox CSP on SVGs).
func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("X-Frame-Options", "SAMEORIGIN")
		hd.Set("Referrer-Policy", "same-origin")
		if trustedTypesReportOnly {
			hd.Set("Content-Security-Policy", baselineCSP)
			hd.Set("Content-Security-Policy-Report-Only", trustedTypesPolicy)
		} else {
			// Two policies, both enforced: only Trusted Types violations are
			// reported, so a book full of outside pictures can't use up the
			// log's distinct reports.
			hd.Set("Content-Security-Policy", trustedTypesPolicy)
			hd.Add("Content-Security-Policy", baselineCSP)
		}
		h.ServeHTTP(w, r)
	})
}

const (
	cspReportMaxBody = 16 << 10       // a report is well under 2 KB
	cspReportMaxUser = 50             // distinct violations logged per user and window
	cspReportMaxSeen = 500            // and for everyone together
	cspReportWindow  = 24 * time.Hour // then the counts start again
	cspReportMaxAttr = 300            // bytes of a value from the report in the log
)

// cspLog remembers which violations were logged in the current window. Each
// user has a share of their own, so one can't keep the others' from the log.
type cspLog struct {
	mu     sync.Mutex
	start  time.Time
	keys   map[string]bool
	byUser map[int64]int
	now    func() time.Time
}

var cspSeen = &cspLog{now: time.Now}

// add reports whether to log the violation key that userID sent, and whether
// it's the last one logged for them, or for anyone, in this window.
func (l *cspLog) add(userID int64, key string) (log, last bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := l.now(); l.keys == nil || now.Sub(l.start) >= cspReportWindow {
		l.start, l.keys, l.byUser = now, map[string]bool{}, map[int64]int{}
	}
	if l.keys[key] || l.byUser[userID] >= cspReportMaxUser || len(l.keys) >= cspReportMaxSeen {
		return false, false
	}
	l.keys[key] = true
	l.byUser[userID]++
	return true, l.byUser[userID] == cspReportMaxUser || len(l.keys) == cspReportMaxSeen
}

// cspReport is the report-uri body: {"csp-report": {...}}.
type cspReport struct {
	Report struct {
		DocumentURI string `json:"document-uri"`
		Directive   string `json:"effective-directive"`
		Violated    string `json:"violated-directive"`
		SourceFile  string `json:"source-file"`
		Line        int    `json:"line-number"`
		Column      int    `json:"column-number"`
		Sample      string `json:"script-sample"`
		Disposition string `json:"disposition"` // "enforce" (refused) or "report"
	} `json:"csp-report"`
}

// cspReportHandler logs each distinct violation once (by sink, source file
// and position), so a page reloaded a hundred times is one line. Signed-in
// users only, and capped in size, per user and in all, so it can't be used to fill the log.
func cspReportHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, cspReportMaxBody+1))
	if err != nil || len(body) > cspReportMaxBody {
		http.Error(w, "bad report", http.StatusBadRequest)
		return
	}
	var rep cspReport
	if json.Unmarshal(body, &rep) != nil {
		http.Error(w, "bad report", http.StatusBadRequest)
		return
	}
	v := rep.Report
	directive := v.Directive
	if directive == "" {
		directive = v.Violated
	}
	// The sample starts with the sink ("Element innerHTML|<div…"): keep that
	// part in the key, not the data, which differs on every call.
	sink, data, _ := strings.Cut(v.Sample, "|")
	place := v.SourceFile + ":" + strconv.Itoa(v.Line) + ":" + strconv.Itoa(v.Column)
	if pathOnly(v.SourceFile) == pathOnly(v.DocumentURI) {
		// An inline script: the same one sits on a different line of
		// every page, so it's known by what it writes instead.
		place = "inline " + truncate(data, 40)
	}
	key := directive + " " + sink + " " + place

	var userID int64
	var username string
	if u := currentUser(r); u != nil {
		userID, username = u.ID, u.Username
	}
	if logIt, last := cspSeen.add(userID, key); logIt {
		what := "refused"
		if v.Disposition == "report" {
			what = "report-only"
		}
		attr := func(s string) string { return logsafe.Text(truncate(s, cspReportMaxAttr)) }
		slog.InfoContext(r.Context(), "csp "+what, "directive", attr(directive), "sample", logsafe.Text(truncate(v.Sample, 120)), "source_file", attr(v.SourceFile), "line", logsafe.Text(v.Line), "column", logsafe.Text(v.Column), "page", attr(pathOnly(v.DocumentURI)))
		if last {
			slog.InfoContext(r.Context(), "csp: limit of distinct reports reached; not logging more from this user, or anyone at the total, until the window ends", "user", logsafe.Text(username), "per_user", cspReportMaxUser, "total", cspReportMaxSeen, "window", cspReportWindow)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// pathOnly: a page's path without its query (which can hold search terms).
func pathOnly(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
		if j := strings.IndexByte(u, '/'); j >= 0 {
			u = u[j:]
		} else {
			u = "/"
		}
	}
	p, _, _ := strings.Cut(u, "?")
	return p
}
