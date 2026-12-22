package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// resetHealth clears what health.go keeps, for a test, and after it.
func resetHealth(t *testing.T) {
	t.Helper()
	clear := func() {
		thumbTimes.Lock()
		thumbTimes.d, thumbTimes.n, thumbTimes.next, thumbTimes.total = [thumbTimesKept]time.Duration{}, 0, 0, 0
		thumbTimes.Unlock()
		lastCatalogRead.Lock()
		lastCatalogRead.r = catalogRead{}
		lastCatalogRead.Unlock()
		setLibraryWatchState("", false)
	}
	clear()
	t.Cleanup(clear)
}

func TestPercentile(t *testing.T) {
	var ds []time.Duration
	for i := 1; i <= 100; i++ {
		ds = append(ds, time.Duration(i)*time.Millisecond)
	}
	if p := percentile(ds, 50); p != 50*time.Millisecond {
		t.Errorf("p50 %v", p)
	}
	if p := percentile(ds, 95); p != 95*time.Millisecond {
		t.Errorf("p95 %v", p)
	}
	if p := percentile(ds[:1], 95); p != time.Millisecond {
		t.Errorf("p95 of one %v", p)
	}
}

// The ring keeps the latest thumbTimesKept thumbnail times.
func TestThumbTimesRing(t *testing.T) {
	resetHealth(t)
	for range thumbTimesKept {
		noteThumbMade(time.Second) // pushed out by the ones below
	}
	for i := 1; i <= thumbTimesKept; i++ {
		noteThumbMade(time.Duration(i) * time.Millisecond)
	}
	p50, p95, n, total := thumbPercentiles()
	if n != thumbTimesKept || total != 2*thumbTimesKept || p50 != 128*time.Millisecond || p95 != 244*time.Millisecond {
		t.Errorf("p50 %v, p95 %v, n %d, total %d", p50, p95, n, total)
	}
}

// GET /api/admin/health is admins' only, and says what the Health card
// says.
func TestHealthHandler(t *testing.T) {
	resetHealth(t)
	h := requireAdminUser(healthHandler)
	for _, u := range []*User{nil, {ID: 2, Username: "reader"}, {ID: 3, Username: "ed", IsEditor: true}} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/admin/health", nil)
		if u != nil {
			req = asUser(req, u)
		}
		h(rec, req)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "goroutines") {
			t.Errorf("%v: status %d, want 404", u, rec.Code)
		}
	}

	noteCatalogRead(catalogFullRead, time.Now().Add(-1500*time.Millisecond))
	for _, ms := range []int{10, 20, 30, 40, 100} {
		noteThumbMade(time.Duration(ms) * time.Millisecond)
	}
	setLibraryWatchState("Watching metadata.db for changes by other programs", false)

	rec := httptest.NewRecorder()
	h(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/admin/health", nil), &User{ID: 1, Username: "boss", IsAdmin: true}))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("admin: status %d, %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, rec.Body)
	}
	if got["catalog_read_how"] != catalogFullRead || got["catalog_read_took_ms"].(float64) < 1500 || got["catalog_read_at"] == "" {
		t.Errorf("catalog: %v", got)
	}
	if got["thumb_p50_ms"] != 30.0 || got["thumb_p95_ms"] != 100.0 || got["thumb_timed"] != 5.0 || got["thumbs_made"] != 5.0 {
		t.Errorf("thumbnails: %v", got)
	}
	if got["thumb_backlog_max"] != float64(backlogSize) {
		t.Errorf("backlog: %v", got)
	}
	if got["library_watch"] != "Watching metadata.db for changes by other programs" || got["library_watch_warn"] != false {
		t.Errorf("watch: %v", got)
	}
	if got["goroutines"].(float64) < 1 || got["memory_in_use_bytes"].(float64) <= 0 || got["uptime_seconds"] == nil {
		t.Errorf("runtime: %v", got)
	}
}

// The Health card is one of the page's live sections, with the backups'
// newest and its check, and what needs an admin marked.
func TestHealthCard(t *testing.T) {
	resetHealth(t)
	noteCatalogRead(catalogFromSnapshot, time.Now())
	noteThumbMade(12 * time.Millisecond)
	setLibraryWatchState("Stopped: the system stopped reporting changes to metadata.db", true)

	now := time.Now()
	backups := backupView{On: true, List: []backupInfo{
		{Name: "app-1.db", Kind: backupApp, At: now.Add(-48 * time.Hour), Check: &backupCheckResult{OK: true}},
		{Name: "library-2.db", Kind: backupLibrary, At: now.Add(-time.Hour), Check: &backupCheckResult{OK: false, Error: "database disk image is malformed"}},
	}}
	d := serverData()
	d.Backups, d.Health = backups, healthData(now, backups)
	var b strings.Builder
	if err := templates.ExecuteTemplate(&b, "server-live", d); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	for _, want := range []string{`id="server-health" data-live`, "Catalog", "from the snapshot", "made in 12ms typically",
		"none waiting", "Last backup", "backup-check--failed", "database disk image is malformed",
		`<strong class="server-health-warn">Stopped:`, "Memory", "Goroutines"} {
		if !strings.Contains(body, want) {
			t.Errorf("card lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "backup-check--ok") || !strings.Contains(body, backups.List[1].When()) {
		t.Errorf("not the newest backup:\n%s", body)
	}

	// Backups off: no row.
	d.Health = healthData(now, backupView{})
	b.Reset()
	if err := templates.ExecuteTemplate(&b, "server-health", d); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "Last backup") {
		t.Errorf("backups off, but a row:\n%s", b.String())
	}
}

// The Health card counts the books there are, not those removed since the
// last whole read.
func TestHealthCountsOnlyPresentBooks(t *testing.T) {
	old := libraryCatalog.Load()
	t.Cleanup(func() { libraryCatalog.Store(old) })
	libraryCatalog.Store(&catalog{books: []catalogBook{{}, {Removed: true}, {}}})
	rec := httptest.NewRecorder()
	healthHandler(rec, httptest.NewRequest(http.MethodGet, "/api/admin/health", nil))
	if !strings.Contains(rec.Body.String(), `"catalog_books":2`) {
		t.Errorf("%s", rec.Body)
	}
}
