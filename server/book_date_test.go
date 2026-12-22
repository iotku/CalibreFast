package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iotku/CalibreFast/pkg/opf"
)

// Calibre writes "no date" as the year 101; the book page leaves it out.
func TestBookPageHidesCalibresNoDate(t *testing.T) {
	db := setupRecycleLibrary(t)
	b := addOPFTestBook(t, db, "Alpha", []string{"Ann"}, nil, nil)
	for date, want := range map[string]bool{"0101-01-01T00:00:00+00:00": false, "1937-09-21T00:00:00+00:00": true} {
		meta := OPFMetadata{Title: "Alpha", Creators: []string{"Ann"}, Date: date}
		if err := opf.Write(&OPF{Metadata: meta}, filepath.Join(baseDir, b.path, "metadata.opf"), b.uuid); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		bookHandler(rec, httptest.NewRequest(http.MethodGet, "/book/get/"+b.uuid, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", date, rec.Code, rec.Body)
		}
		if got := strings.Contains(rec.Body.String(), "<dt>Published</dt>"); got != want {
			t.Errorf("%s: a published date shown = %v, want %v", date, got, want)
		}
	}
}
