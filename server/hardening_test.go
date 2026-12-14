package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLimiterSweepsExpiredKeys(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	l := &limiter{
		hits:    map[string][]time.Time{},
		max:     5,
		window:  15 * time.Minute,
		nowFunc: func() time.Time { return now },
	}
	for i := 0; i < 50; i++ {
		if !l.allow("ip:198.51.100." + itoa(int64(i))) {
			t.Fatalf("unexpected deny on key %d", i)
		}
	}
	if len(l.hits) != 50 {
		t.Fatalf("len(hits) = %d, want 50", len(l.hits))
	}
	now = now.Add(16 * time.Minute)
	if !l.allow("ip:fresh") {
		t.Fatal("fresh key denied")
	}
	if len(l.hits) != 1 {
		t.Fatalf("stale keys not swept: len(hits) = %d, want 1", len(l.hits))
	}
}

func TestSQLiteURIEscapingAndBusyTimeout(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data #1?foo%20bar")
	db, err := openAppDB(dir)
	if err != nil {
		t.Fatalf("openAppDB(%q): %v", dir, err)
	}
	defer db.Close()

	if _, err := os.Stat(filepath.Join(dir, appDBFile)); err != nil {
		t.Fatalf("expected DB inside special-char dir: %v", err)
	}

	dsn := calibreDSN(filepath.Join(dir, "metadata.db"), false)
	if !strings.Contains(dsn, "_busy_timeout=5000") {
		t.Errorf("calibreDSN missing _busy_timeout: %q", dsn)
	}
	if strings.Contains(dsn, "#1?") {
		t.Errorf("calibreDSN did not escape URI special chars: %q", dsn)
	}
}

func TestJSONBodyLimitsRejected(t *testing.T) {
	setupTestAppDB(t)
	admin, err := createUser("limitadmin", "correct horse battery", true)
	if err != nil {
		t.Fatal(err)
	}
	huge := `{"username":"` + strings.Repeat("a", 32<<10) + `"}`
	req := asUser(httptest.NewRequest(http.MethodPost, "/api/admin/users", strings.NewReader(huge)), admin)
	rec := httptest.NewRecorder()
	requireAdminUser(adminCreateUser)(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized adminCreateUser payload: got %d, want 400", rec.Code)
	}
}

// TestNoUnboundedJSONBodyDecodes ensures every HTTP handler decoding JSON from
// r.Body wraps it in http.MaxBytesReader so oversized requests can't exhaust RAM.
func TestNoUnboundedJSONBodyDecodes(t *testing.T) {
	atRoot(t)
	files, err := filepath.Glob("server/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "json.NewDecoder(r.Body)") {
				t.Errorf("%s:%d: unbounded json.NewDecoder(r.Body); wrap with http.MaxBytesReader:\n\t%s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
