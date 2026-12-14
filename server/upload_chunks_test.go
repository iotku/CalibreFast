package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// setupChunkedUploadMux builds a ServeMux with the chunked upload routes and
// the three book upload endpoints, all behind requireEditor.
func setupChunkedUploadMux(t *testing.T) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	withMux(mux, func() {
		registerBookEditRoutes()
		registerAddFormatRoutes()
		registerPlaceholderRoutes()
	})
	t.Cleanup(func() {
		uploadSessions.mu.Lock()
		for id, s := range uploadSessions.m {
			_ = os.RemoveAll(s.dir)
			delete(uploadSessions.m, id)
		}
		uploadSessions.mu.Unlock()
	})
	return mux
}

func runChunkedUploadSession(
	t *testing.T,
	mux *http.ServeMux,
	who *User,
	files []struct {
		name string
		data []byte
	},
) (sessionID string, spoolDir string) {
	t.Helper()
	type fileSpec struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	specs := make([]fileSpec, len(files))
	for i, f := range files {
		specs[i] = fileSpec{Name: f.name, Size: int64(len(f.data))}
	}
	body, _ := json.Marshal(map[string]any{"files": specs})
	req := asUser(httptest.NewRequest("POST", "/api/uploads", bytes.NewReader(body)), who)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/uploads: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID         string `json:"id"`
		ChunkBytes int64  `json:"chunkBytes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.ChunkBytes <= 0 {
		t.Fatalf("unexpected create response: %+v", created)
	}

	uploadSessions.mu.Lock()
	if sess := uploadSessions.m[created.ID]; sess != nil {
		spoolDir = sess.dir
	}
	uploadSessions.mu.Unlock()

	for idx, f := range files {
		for offset := int64(0); offset < int64(len(f.data)); {
			end := min(offset+created.ChunkBytes, int64(len(f.data)))
			chunk := f.data[offset:end]
			u := fmt.Sprintf("/api/uploads/%s/files/%d?offset=%d", created.ID, idx, offset)
			creq := asUser(httptest.NewRequest("PUT", u, bytes.NewReader(chunk)), who)
			crec := httptest.NewRecorder()
			mux.ServeHTTP(crec, creq)
			if crec.Code != http.StatusOK {
				t.Fatalf("PUT %s: %d %s", u, crec.Code, crec.Body.String())
			}
			var resp struct {
				Received int64 `json:"received"`
				Complete bool  `json:"complete"`
			}
			if err := json.Unmarshal(crec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Received != end || resp.Complete != (end == int64(len(f.data))) {
				t.Fatalf("PUT %s: got %+v, want received=%d complete=%v", u, resp, end, end == int64(len(f.data)))
			}
			offset = end
		}
	}
	return created.ID, spoolDir
}

func TestChunkedBookUploadAndPairing(t *testing.T) {
	db := setupRecycleLibrary(t)
	origAllow := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = origAllow })

	origChunk := uploadChunkBytesOverride
	uploadChunkBytesOverride = 256 // force multiple chunks per file
	t.Cleanup(func() { uploadChunkBytesOverride = origChunk })

	admin, err := createUser("chunk-admin", "correct horse battery", true)
	if err != nil {
		t.Fatal(err)
	}
	mux := setupChunkedUploadMux(t)

	epubData := titledEPUB(t, "Chunked Odyssey", "Ada Lovelace", "multi-chunk test")
	pdfData := bytes.Repeat([]byte("%PDF-1.4 chunked content\n"), 40) // > 256 bytes

	if len(epubData) <= 256 || len(pdfData) <= 256 {
		t.Fatalf("test fixtures too small to span chunks: epub=%d pdf=%d", len(epubData), len(pdfData))
	}

	// Upload paired EPUB + PDF in one chunked session; both should become one book.
	sessID, spoolDir := runChunkedUploadSession(t, mux, admin, []struct {
		name string
		data []byte
	}{
		{"Chunked Odyssey.epub", epubData},
		{"Chunked Odyssey.pdf", pdfData},
	})

	commitBody, _ := json.Marshal(map[string]any{"uploadId": sessID})
	req := asUser(httptest.NewRequest("POST", "/upload", bytes.NewReader(commitBody)), admin)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /upload commit: %d %s", rec.Code, rec.Body.String())
	}

	var results []UploadResult
	if err := json.Unmarshal(rec.Body.Bytes(), &results); err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1 paired book: %+v", len(results), results)
	}
	r := results[0]
	if r.UUID == "" || r.Error != "" || r.Duplicate != nil {
		t.Fatalf("unexpected upload result: %+v", r)
	}
	t.Cleanup(func() { uuidPathIndex.Delete(r.UUID); bookMetadataCache.Delete(r.UUID) })

	if r.Title != "Chunked Odyssey" {
		t.Errorf("title = %q, want Chunked Odyssey", r.Title)
	}
	slices.Sort(r.Formats)
	if !slices.Equal(r.Formats, []string{"epub", "pdf"}) {
		t.Errorf("formats = %v, want [epub pdf]", r.Formats)
	}

	// Spool directory must be removed after commit.
	if _, err := os.Stat(spoolDir); !os.IsNotExist(err) {
		t.Errorf("spool dir %s still exists after commit", spoolDir)
	}

	// Verify both files were stored byte-for-byte in the library.
	var bookPath string
	if err := db.QueryRow(`SELECT path FROM books WHERE uuid = ?`, r.UUID).Scan(&bookPath); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(baseDir, bookPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var gotEPUB, gotPDF []byte
	for _, e := range entries {
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".epub":
			gotEPUB, _ = os.ReadFile(filepath.Join(dir, e.Name()))
		case ".pdf":
			gotPDF, _ = os.ReadFile(filepath.Join(dir, e.Name()))
		}
	}
	if !bytes.Equal(gotEPUB, epubData) {
		t.Errorf("stored EPUB differs (got %d bytes, want %d)", len(gotEPUB), len(epubData))
	}
	if !bytes.Equal(gotPDF, pdfData) {
		t.Errorf("stored PDF differs (got %d bytes, want %d)", len(gotPDF), len(pdfData))
	}

	// Duplicate detection + override via chunked commit.
	edition := titledEPUB(t, "Chunked Odyssey", "Ada Lovelace", "second edition")
	sessID2, _ := runChunkedUploadSession(t, mux, admin, []struct {
		name string
		data []byte
	}{{"Chunked Odyssey 2.epub", edition}})
	commit2, _ := json.Marshal(map[string]any{"uploadId": sessID2})
	req2 := asUser(httptest.NewRequest("POST", "/upload", bytes.NewReader(commit2)), admin)
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("duplicate commit: %d %s", rec2.Code, rec2.Body.String())
	}
	var dupRes []UploadResult
	_ = json.Unmarshal(rec2.Body.Bytes(), &dupRes)
	if len(dupRes) != 1 || dupRes[0].Duplicate == nil || dupRes[0].UUID != "" {
		t.Fatalf("expected duplicate warning, got %+v", dupRes)
	}

	sessID3, _ := runChunkedUploadSession(t, mux, admin, []struct {
		name string
		data []byte
	}{{"Chunked Odyssey 2.epub", edition}})
	commit3, _ := json.Marshal(map[string]any{"uploadId": sessID3, "override": true})
	req3 := asUser(httptest.NewRequest("POST", "/upload", bytes.NewReader(commit3)), admin)
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("override commit: %d %s", rec3.Code, rec3.Body.String())
	}
	var ovRes []UploadResult
	_ = json.Unmarshal(rec3.Body.Bytes(), &ovRes)
	if len(ovRes) != 1 || ovRes[0].UUID == "" {
		t.Fatalf("expected override add, got %+v", ovRes)
	}
	t.Cleanup(func() { uuidPathIndex.Delete(ovRes[0].UUID); bookMetadataCache.Delete(ovRes[0].UUID) })
}

func TestChunkedAddFormatAndPlaceholderFiles(t *testing.T) {
	db := setupRecycleLibrary(t)
	origAllow := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = origAllow })

	origChunk := uploadChunkBytesOverride
	uploadChunkBytesOverride = 256
	t.Cleanup(func() { uploadChunkBytesOverride = origChunk })

	origImports := imports
	inbox, err := openInbox(filepath.Join(t.TempDir(), "imports"))
	if err != nil {
		t.Fatal(err)
	}
	imports = inbox
	t.Cleanup(func() { imports = origImports })

	admin, err := createUser("chunk-admin2", "correct horse battery", true)
	if err != nil {
		t.Fatal(err)
	}
	mux := setupChunkedUploadMux(t)

	// 1. Add a chunked PDF format to an existing book.
	book := addOPFTestBook(t, db, "Existing Book", []string{"Ann"}, nil, nil)
	pdfData := bytes.Repeat([]byte("%PDF-1.4 extra format\n"), 30)
	sessID, spoolDir := runChunkedUploadSession(t, mux, admin, []struct {
		name string
		data []byte
	}{{"Existing Book.pdf", pdfData}})

	commitBody, _ := json.Marshal(map[string]any{"uploadId": sessID})
	req := asUser(httptest.NewRequest("POST", "/book/add-format/"+book.uuid, bytes.NewReader(commitBody)), admin)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /book/add-format commit: %d %s", rec.Code, rec.Body.String())
	}
	var addOut struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &addOut); err != nil {
		t.Fatal(err)
	}
	if addOut.ID == "" || !strings.HasPrefix(addOut.URL, "/book/add-format/"+book.uuid+"/") {
		t.Fatalf("unexpected add-format response: %+v", addOut)
	}
	if _, err := os.Stat(spoolDir); !os.IsNotExist(err) {
		t.Errorf("add-format spool dir %s not cleaned up", spoolDir)
	}
	stagedPath := filepath.Join(imports.itemDir(addOut.ID), "Existing Book.pdf")
	gotPDF, err := os.ReadFile(stagedPath)
	if err != nil || !bytes.Equal(gotPDF, pdfData) {
		t.Fatalf("staged add-format PDF mismatch: err=%v len=%d want=%d", err, len(gotPDF), len(pdfData))
	}

	// 2. Upload chunked EPUB files for a placeholder.
	ph := &placeholder{Meta: OPFMetadata{Title: "Missing Book", Creators: []string{"Someone"}}}
	if err := savePlaceholder(ph, admin); err != nil {
		t.Fatal(err)
	}
	epubData := titledEPUB(t, "Missing Book", "Someone", "placeholder chunked")
	sessID2, spoolDir2 := runChunkedUploadSession(t, mux, admin, []struct {
		name string
		data []byte
	}{{"Missing Book.epub", epubData}})

	commitPH, _ := json.Marshal(map[string]any{"uploadId": sessID2})
	reqPH := asUser(httptest.NewRequest("POST", "/api/placeholders/"+ph.UUID+"/files", bytes.NewReader(commitPH)), admin)
	reqPH.Header.Set("Content-Type", "application/json")
	recPH := httptest.NewRecorder()
	mux.ServeHTTP(recPH, reqPH)
	if recPH.Code != http.StatusOK {
		t.Fatalf("POST /api/placeholders/{uuid}/files commit: %d %s", recPH.Code, recPH.Body.String())
	}
	var phOut struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(recPH.Body.Bytes(), &phOut); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(phOut.URL, "/import/") {
		t.Fatalf("unexpected placeholder files response: %+v", phOut)
	}
	if _, err := os.Stat(spoolDir2); !os.IsNotExist(err) {
		t.Errorf("placeholder spool dir %s not cleaned up", spoolDir2)
	}
}

func TestChunkedUploadSecurityAndErrors(t *testing.T) {
	setupTestAppDB(t)
	origAllow := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = origAllow })

	origChunk := uploadChunkBytesOverride
	uploadChunkBytesOverride = 100
	t.Cleanup(func() { uploadChunkBytesOverride = origChunk })

	alice, err := createUser("alice-ed", "correct horse battery", true)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := createUser("bob-ed", "correct horse battery", true)
	if err != nil {
		t.Fatal(err)
	}
	mux := setupChunkedUploadMux(t)

	// Invalid extension and empty size rejected.
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"bad ext", `{"files":[{"name":"virus.exe","size":10}]}`, http.StatusBadRequest},
		{"empty file", `{"files":[{"name":"empty.epub","size":0}]}`, http.StatusBadRequest},
		{"nul byte", `{"files":[{"name":"bad\u0000.epub","size":10}]}`, http.StatusBadRequest},
		{"too large", fmt.Sprintf(`{"files":[{"name":"huge.pdf","size":%d}]}`, maxBookUploadBytes+1), http.StatusRequestEntityTooLarge},
	} {
		req := asUser(httptest.NewRequest("POST", "/api/uploads", strings.NewReader(tc.body)), alice)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}

	// Create valid session for Alice (200 bytes across 2 chunks of 100).
	req := asUser(httptest.NewRequest("POST", "/api/uploads", strings.NewReader(`{"files":[{"name":"../subdir/Test.pdf","size":200}]}`)), alice)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var sess struct {
		ID    string `json:"id"`
		Files []struct {
			Name string `json:"name"`
		} `json:"files"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)
	if len(sess.Files) != 1 || sess.Files[0].Name != "Test.pdf" {
		t.Fatalf("filename not sanitized to basename: %+v", sess.Files)
	}

	// Cross-user isolation: Bob cannot PUT, commit, or DELETE Alice's session.
	putBob := asUser(httptest.NewRequest("PUT", "/api/uploads/"+sess.ID+"/files/0?offset=0", bytes.NewReader(make([]byte, 100))), bob)
	recBob := httptest.NewRecorder()
	mux.ServeHTTP(recBob, putBob)
	if recBob.Code != http.StatusNotFound {
		t.Errorf("Bob PUT Alice's session: got %d, want 404", recBob.Code)
	}
	delBob := asUser(httptest.NewRequest("DELETE", "/api/uploads/"+sess.ID, nil), bob)
	recDelBob := httptest.NewRecorder()
	mux.ServeHTTP(recDelBob, delBob)
	if recDelBob.Code != http.StatusNotFound {
		t.Errorf("Bob DELETE Alice's session: got %d, want 404", recDelBob.Code)
	}

	// Oversized chunk (> 100 bytes) gets 413 and rolls back so offset stays 0.
	bigPut := asUser(httptest.NewRequest("PUT", "/api/uploads/"+sess.ID+"/files/0?offset=0", bytes.NewReader(bytes.Repeat([]byte("a"), 150))), alice)
	recBig := httptest.NewRecorder()
	mux.ServeHTTP(recBig, bigPut)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized chunk: got %d, want 413", recBig.Code)
	}

	// Wrong offset gets 409 with received=0.
	badOff := asUser(httptest.NewRequest("PUT", "/api/uploads/"+sess.ID+"/files/0?offset=50", bytes.NewReader(make([]byte, 50))), alice)
	recBadOff := httptest.NewRecorder()
	mux.ServeHTTP(recBadOff, badOff)
	if recBadOff.Code != http.StatusConflict {
		t.Errorf("offset mismatch: got %d, want 409", recBadOff.Code)
	}

	// Upload first chunk cleanly after prior oversized chunk rollback.
	chunk1 := asUser(httptest.NewRequest("PUT", "/api/uploads/"+sess.ID+"/files/0?offset=0", bytes.NewReader(bytes.Repeat([]byte("b"), 100))), alice)
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, chunk1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first chunk after rollback: %d %s", rec1.Code, rec1.Body.String())
	}

	// Premature commit (100 of 200 bytes received) returns 400 and preserves session.
	earlyCommit := asUser(httptest.NewRequest("POST", "/upload", strings.NewReader(`{"uploadId":"`+sess.ID+`"}`)), alice)
	earlyCommit.Header.Set("Content-Type", "application/json")
	recEarly := httptest.NewRecorder()
	mux.ServeHTTP(recEarly, earlyCommit)
	if recEarly.Code != http.StatusBadRequest {
		t.Errorf("premature commit: got %d, want 400", recEarly.Code)
	}

	// Alice deletes her session and spool dir is cleaned up.
	uploadSessions.mu.Lock()
	spoolDir := uploadSessions.m[sess.ID].dir
	uploadSessions.mu.Unlock()
	delAlice := asUser(httptest.NewRequest("DELETE", "/api/uploads/"+sess.ID, nil), alice)
	recDel := httptest.NewRecorder()
	mux.ServeHTTP(recDel, delAlice)
	if recDel.Code != http.StatusNoContent {
		t.Errorf("DELETE own session: got %d, want 204", recDel.Code)
	}
	if _, err := os.Stat(spoolDir); !os.IsNotExist(err) {
		t.Errorf("spool dir still exists after DELETE")
	}

	// Pruner removes expired sessions and their spool dirs.
	req2 := asUser(httptest.NewRequest("POST", "/api/uploads", strings.NewReader(`{"files":[{"name":"Stale.epub","size":100}]}`)), alice)
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	var stale struct{ ID string }
	_ = json.Unmarshal(rec2.Body.Bytes(), &stale)
	uploadSessions.mu.Lock()
	staleDir := uploadSessions.m[stale.ID].dir
	uploadSessions.mu.Unlock()

	pruneUploadSessionsBefore(time.Now().Add(time.Second))
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("expired spool dir %s was not pruned", staleDir)
	}
}
