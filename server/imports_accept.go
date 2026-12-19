package main

// Mass import (/import, admins only): every waiting book is added with the
// metadata its files offered, unreviewed. The admin fixes what's wrong
// later. Covers: the page has already given each book without one its
// EPUB's cover or its PDF's first page (web/imports.ts), finding the next
// books' covers while the server adds one, and the server tries the files
// itself unless its cover worker already has (import_covers.go: reading a
// large PDF again would only find nothing again).
//
// Nothing is forced: a book the library may already have (an identical
// file, or the same title and authors), new files for a library book
// (reviewed against it), or one that fails to add stays in the queue with
// the reason, for a review.

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/iotku/CalibreFast/pkg/opf"
)

// importAcceptHandler is POST /import/{id}/accept: one book of a mass
// import, which the page sends one at a time to show its progress. The
// library's pages aren't rewritten for each (hundreds may follow): the
// page asks for that every so often, and at the end (importAcceptDoneHandler).
// Nor is the in-memory catalog: copying it for every book, with what follows
// a change, took time from the next add. reason says why it's still waiting
// ("" once added).
func importAcceptHandler(w http.ResponseWriter, r *http.Request) {
	it := importFromRequest(w, r)
	if it == nil {
		return
	}
	var t acceptTiming
	uuid, reason := acceptImportTimed(it, currentUser(r), &t)
	// The slow-request line says where the time went.
	for _, s := range []struct {
		name string
		d    time.Duration
	}{{"cover", t.Cover}, {"dup", t.Approve.Dup}, {"journal", t.Approve.Add.Journal}, {"files", t.Approve.Add.Files},
		{"database", t.Approve.Add.Database}, {"metadata", t.Approve.Add.Meta}, {"finish", t.Approve.Add.Finish}, {"editlog", t.EditLog}} {
		noteStage(r, s.name, s.d)
	}
	if uuid != "" {
		scheduleAcceptRefresh(uuid)
		slog.InfoContext(r.Context(), "imports: mass-imported", "title", logsafe.Text(it.Merged.Title), "username", logsafe.Text(currentUser(r).Username))
	}
	writeJSON(w, http.StatusOK, map[string]string{"uuid": uuid, "reason": reason})
}

// importAcceptDoneHandler is POST /api/imports/accept-done: the books
// mass-imported so far show on the library's pages.
func importAcceptDoneHandler(w http.ResponseWriter, r *http.Request) {
	acceptRefreshNow()
	w.WriteHeader(http.StatusNoContent)
}

// acceptRefreshDelay: the library's pages are rewritten this long after
// the last mass-imported book, unless the page asked first. A page closed
// part way through a run never asks.
var acceptRefreshDelay = 10 * time.Second

var acceptRefresh struct {
	sync.Mutex
	timer *time.Timer
	added []string // books added since the catalog was last told
}

// scheduleAcceptRefresh notes a book added and (re)starts the wait for the
// rewrite: a run keeps putting it off, the page's own requests rewrite
// them meanwhile.
func scheduleAcceptRefresh(uuid string) {
	acceptRefresh.Lock()
	defer acceptRefresh.Unlock()
	acceptRefresh.added = append(acceptRefresh.added, uuid)
	if acceptRefresh.timer != nil {
		acceptRefresh.timer.Stop()
	}
	acceptRefresh.timer = time.AfterFunc(acceptRefreshDelay, acceptRefreshNow)
}

// acceptRefreshNow puts the books added so far in the catalog and rewrites
// the library's pages for them.
func acceptRefreshNow() {
	acceptRefresh.Lock()
	if acceptRefresh.timer != nil {
		acceptRefresh.timer.Stop()
		acceptRefresh.timer = nil
	}
	added := acceptRefresh.added
	acceptRefresh.added = nil
	acceptRefresh.Unlock()
	catalogChanged(added...)
	refreshLibraryPages() // applies the catalog's queued changes first
	refreshAllCaches()
}

// acceptTiming is how long a mass import's add took, step by step.
type acceptTiming struct {
	Cover   time.Duration // looking in its files for a cover
	Approve approveTiming
	EditLog time.Duration
}

// acceptImport adds one waiting book as its files describe it. reason says
// why it wasn't ("" and no uuid: someone else took it meanwhile).
func acceptImport(it *pendingImport, by *User) (uuid, reason string) {
	return acceptImportTimed(it, by, &acceptTiming{})
}

func acceptImportTimed(it *pendingImport, by *User, t *acceptTiming) (uuid, reason string) {
	if it.Into != "" {
		return "", "new files for a library book: review them against it"
	}
	meta := it.Merged.OPFMetadata
	if _, _, err := opf.CleanSeries(meta.Series, meta.SeriesIndex); err != nil {
		return "", err.Error()
	}
	start := time.Now()
	imports.coverFromFiles(it) // the page found none either (or it would be there)
	t.Cover = time.Since(start)
	uuid, err := imports.approveTimed(it.ID, meta, false, placeholdersAsk, by, &t.Approve)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ""
	}
	if dup, ok := errors.AsType[*duplicateError](err); ok {
		return "", dup.Error()
	}
	if many, ok := errors.AsType[*tooManyPlaceholdersError](err); ok {
		return "", fmt.Sprintf("it matches %d placeholders: review it to say which it replaces", len(many.Matches))
	}
	if err != nil {
		slog.Error("imports: mass import", "title", logsafe.Text(it.Merged.Title), "err", logsafe.Text(err))
		return "", "couldn't add it: " + strings.TrimSpace(err.Error())
	}
	start = time.Now()
	logBookEdit(by, "import", uuid, nil)
	t.EditLog = time.Since(start)
	return uuid, ""
}
