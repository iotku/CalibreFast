package main

// Chunked book uploads: lets browsers send large book files (or multi-format
// books) in pieces smaller than a reverse proxy's body limit (Cloudflare's
// free plan caps a single request at 100 MB), then hand the assembled files
// to /upload, /book/add-format/{uuid}, or /api/placeholders/{uuid}/files.
//
// Protocol (all behind requireEditor):
//   POST   /api/uploads                     create a session for one or more files
//   PUT    /api/uploads/{id}/files/{index}  append the next chunk at ?offset=<bytes>
//   DELETE /api/uploads/{id}                abort a session and delete its temp files
//
// Once every file has received all declared bytes, the client commits the
// session with a small JSON POST ({ "uploadId": "<id>", ... }) to the target
// endpoint. Direct multipart uploads to those endpoints continue to work
// unchanged for small batches and non-browser clients.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

const (
	// maxBookUploadBytes caps the total size of one book upload request or
	// chunked upload session (2 GiB).
	maxBookUploadBytes int64 = 2 << 30

	maxUploadSessionFiles    = 64
	maxUploadSessionsPerUser = 8
	maxUploadSessionsGlobal  = 32
	uploadSessionTTL         = time.Hour
	uploadSpoolSubdir        = ".book-uploads"
)

// uploadChunkMB is -upload-chunk-mb: the maximum chunk size in MB (1,000,000
// bytes) that chunked book uploads send per HTTP request. Default 20 MB stays
// well under Cloudflare's 100 MB free-plan limit and common reverse-proxy caps.
var uploadChunkMB = 20

// uploadChunkBytesOverride lets tests exercise multi-chunk uploads with small
// buffers without allocating megabytes. 0 uses uploadChunkMB * 1_000_000.
var uploadChunkBytesOverride int64

func uploadChunkBytes() int64 {
	if uploadChunkBytesOverride > 0 {
		return uploadChunkBytesOverride
	}
	mb := uploadChunkMB
	if mb < 1 {
		mb = 1
	} else if mb > 95 {
		mb = 95
	}
	return int64(mb) * 1_000_000
}

// stagedBookFile is one uploaded book file already written to disk, ready to
// be handed to /upload, /book/add-format/{uuid}, or /api/placeholders/{uuid}/files.
type stagedBookFile struct {
	Name string // sanitized original filename (e.g. "Dune.pdf")
	Ext  string // lowercase format without dot (e.g. "pdf")
	Size int64
	Path string
}

var (
	errUploadNotFound   = errors.New("upload session not found or expired")
	errUploadIncomplete = errors.New("upload is not complete yet")
)

type uploadSession struct {
	mu      sync.Mutex
	id      string
	userID  int64
	dir     string
	files   []*uploadSessionFile
	touched time.Time
	closed  bool
}

type uploadSessionFile struct {
	name     string
	ext      string
	path     string
	size     int64
	received int64
	writing  bool
}

var uploadSessions = struct {
	mu sync.Mutex
	m  map[string]*uploadSession
}{m: map[string]*uploadSession{}}

func uploadSpoolDir() string {
	if dataDir != "" {
		return filepath.Join(dataDir, uploadSpoolSubdir)
	}
	return filepath.Join(os.TempDir(), "calibrefast-book-uploads")
}

// removeUploadSpools deletes leftover chunked upload directories from a prior
// run. Called at startup before serving requests.
func removeUploadSpools() {
	if dataDir == "" {
		return
	}
	dir := filepath.Join(dataDir, uploadSpoolSubdir)
	if err := os.RemoveAll(dir); err != nil {
		slog.Error("uploads: removing leftover upload spools", "err", logsafe.Text(err))
	}
}

// pruneUploadSessions removes abandoned chunked upload sessions whose last
// activity is older than uploadSessionTTL.
func pruneUploadSessions() {
	pruneUploadSessionsBefore(time.Now().Add(-uploadSessionTTL))
}

func pruneUploadSessionsBefore(cutoff time.Time) {
	var removeDirs []string
	uploadSessions.mu.Lock()
	for id, sess := range uploadSessions.m {
		if !sess.mu.TryLock() {
			continue
		}
		if !sess.closed && !sess.anyWritingLocked() && sess.touched.Before(cutoff) {
			sess.closed = true
			delete(uploadSessions.m, id)
			removeDirs = append(removeDirs, sess.dir)
		}
		sess.mu.Unlock()
	}
	uploadSessions.mu.Unlock()
	for _, dir := range removeDirs {
		if err := os.RemoveAll(dir); err != nil {
			slog.Error("uploads: couldn't remove expired spool", "dir", logsafe.Text(dir), "err", logsafe.Text(err))
		}
	}
}

func (s *uploadSession) anyWritingLocked() bool {
	for _, f := range s.files {
		if f.writing {
			return true
		}
	}
	return false
}

func uploadSessionOwner(r *http.Request) int64 {
	if u := currentUser(r); u != nil {
		return u.ID
	}
	return 0
}

// cleanUploadFilename normalizes an uploaded filename to a safe basename and
// verifies it has a supported book extension.
func cleanUploadFilename(raw string) (name, format string, ok bool) {
	if strings.ContainsRune(raw, 0) {
		return "", "", false
	}
	base := filepath.Base(strings.ReplaceAll(raw, `\`, "/"))
	if base == "" || base == "." || base == ".." {
		return "", "", false
	}
	ext := strings.ToLower(filepath.Ext(base))
	if !hasBookExt(ext) {
		return "", "", false
	}
	format = strings.TrimPrefix(ext, ".")
	if strings.HasPrefix(base, ".") {
		base = "book." + format
	}
	return filepath.Base(base), format, true
}

func newUploadSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// isJSONRequest reports whether r carries a JSON body (used by book upload
// endpoints to distinguish chunked-session commits from multipart forms).
func isJSONRequest(r *http.Request) bool {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	return ct == "application/json" || strings.HasPrefix(ct, "application/json;")
}

// POST /api/uploads
func uploadSessionCreateHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Files []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"files"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid upload request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Files) == 0 {
		http.Error(w, "no files specified", http.StatusBadRequest)
		return
	}
	if len(req.Files) > maxUploadSessionFiles {
		http.Error(w, fmt.Sprintf("too many files in one upload session (max %d)", maxUploadSessionFiles), http.StatusBadRequest)
		return
	}

	type validatedFile struct {
		name   string
		format string
		size   int64
	}
	validated := make([]validatedFile, 0, len(req.Files))
	var totalSize int64
	for _, f := range req.Files {
		name, format, ok := cleanUploadFilename(f.Name)
		if !ok {
			http.Error(w, fmt.Sprintf("%s isn't a book file this library takes (EPUB, PDF, MOBI, AZW3, DJVU)", filepath.Base(f.Name)), http.StatusBadRequest)
			return
		}
		if f.Size <= 0 {
			http.Error(w, fmt.Sprintf("%s is empty", name), http.StatusBadRequest)
			return
		}
		if f.Size > maxBookUploadBytes || totalSize > maxBookUploadBytes-f.Size {
			http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
			return
		}
		totalSize += f.Size
		validated = append(validated, validatedFile{name: name, format: format, size: f.Size})
	}

	owner := uploadSessionOwner(r)
	pruneUploadSessions()

	uploadSessions.mu.Lock()
	userCount := 0
	for _, s := range uploadSessions.m {
		if s.userID == owner {
			userCount++
		}
	}
	if userCount >= maxUploadSessionsPerUser || len(uploadSessions.m) >= maxUploadSessionsGlobal {
		uploadSessions.mu.Unlock()
		http.Error(w, "too many uploads in progress; wait for one to finish and try again", http.StatusTooManyRequests)
		return
	}
	id, err := newUploadSessionID()
	if err != nil {
		uploadSessions.mu.Unlock()
		http.Error(w, "couldn't start upload session", http.StatusInternalServerError)
		return
	}
	dir := filepath.Join(uploadSpoolDir(), id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		uploadSessions.mu.Unlock()
		slog.ErrorContext(r.Context(), "uploads: couldn't create spool dir", "dir", logsafe.Text(dir), "err", logsafe.Text(err))
		http.Error(w, "couldn't prepare upload storage", http.StatusInternalServerError)
		return
	}

	sess := &uploadSession{
		id:      id,
		userID:  owner,
		dir:     dir,
		files:   make([]*uploadSessionFile, 0, len(validated)),
		touched: time.Now(),
	}
	type respFile struct {
		Index int    `json:"index"`
		Name  string `json:"name"`
		Size  int64  `json:"size"`
	}
	respFiles := make([]respFile, 0, len(validated))
	for i, vf := range validated {
		sub := filepath.Join(dir, strconv.Itoa(i))
		if err := os.Mkdir(sub, 0o700); err != nil {
			uploadSessions.mu.Unlock()
			_ = os.RemoveAll(dir)
			http.Error(w, "couldn't prepare upload storage", http.StatusInternalServerError)
			return
		}
		safeName := filepath.Base(vf.name)
		sess.files = append(sess.files, &uploadSessionFile{
			name: safeName,
			ext:  vf.format,
			path: filepath.Join(sub, safeName),
			size: vf.size,
		})
		respFiles = append(respFiles, respFile{Index: i, Name: safeName, Size: vf.size})
	}
	uploadSessions.m[id] = sess
	uploadSessions.mu.Unlock()

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         id,
		"chunkBytes": uploadChunkBytes(),
		"files":      respFiles,
	})
}

// PUT /api/uploads/{id}/files/{index}?offset=<bytes>
func uploadSessionChunkHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	idx, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || idx < 0 {
		http.Error(w, "invalid file index", http.StatusBadRequest)
		return
	}
	offsetStr := r.URL.Query().Get("offset")
	offset, err := strconv.ParseInt(offsetStr, 10, 64)
	if err != nil || offset < 0 {
		http.Error(w, "invalid chunk offset", http.StatusBadRequest)
		return
	}

	owner := uploadSessionOwner(r)
	uploadSessions.mu.Lock()
	sess := uploadSessions.m[id]
	uploadSessions.mu.Unlock()
	if sess == nil || sess.userID != owner {
		http.Error(w, errUploadNotFound.Error(), http.StatusNotFound)
		return
	}

	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		http.Error(w, errUploadNotFound.Error(), http.StatusNotFound)
		return
	}
	if idx >= len(sess.files) {
		sess.mu.Unlock()
		http.Error(w, "invalid file index", http.StatusBadRequest)
		return
	}
	f := sess.files[idx]
	if f.writing {
		sess.mu.Unlock()
		http.Error(w, "a chunk for this file is already uploading", http.StatusConflict)
		return
	}
	if offset != f.received {
		got := f.received
		sess.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    "chunk offset mismatch",
			"received": got,
		})
		return
	}
	remaining := f.size - f.received
	if remaining <= 0 {
		got := f.received
		sess.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    "file already complete",
			"received": got,
		})
		return
	}
	limit := min(uploadChunkBytes(), remaining)
	filePath := f.path
	f.writing = true
	sess.touched = time.Now()
	sess.mu.Unlock()

	n, copyErr := writeChunkToFile(w, r, filePath, offset, limit)

	sess.mu.Lock()
	f.writing = false
	sess.touched = time.Now()
	if sess.closed {
		dir := sess.dir
		sess.mu.Unlock()
		_ = os.RemoveAll(dir)
		http.Error(w, errUploadNotFound.Error(), http.StatusNotFound)
		return
	}
	if copyErr != nil {
		// Roll back any partial bytes written during this chunk so the client
		// can cleanly retry from offset.
		_ = os.Truncate(filePath, offset)
		sess.mu.Unlock()
		var maxErr *http.MaxBytesError
		if errors.As(copyErr, &maxErr) {
			http.Error(w, "chunk exceeds the server's chunk limit", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "chunk upload failed: "+copyErr.Error(), http.StatusBadRequest)
		return
	}
	if n == 0 {
		sess.mu.Unlock()
		http.Error(w, "empty chunk", http.StatusBadRequest)
		return
	}
	f.received += n
	received := f.received
	complete := f.received == f.size
	sess.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"received": received,
		"complete": complete,
	})
}

func writeChunkToFile(w http.ResponseWriter, r *http.Request, path string, offset, limit int64) (int64, error) {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return 0, err
	}
	if err := out.Truncate(offset); err != nil {
		out.Close()
		return 0, err
	}
	if _, err := out.Seek(offset, io.SeekStart); err != nil {
		out.Close()
		return 0, err
	}
	n, copyErr := io.Copy(out, http.MaxBytesReader(w, r.Body, limit))
	closeErr := out.Close()
	if copyErr != nil {
		return n, copyErr
	}
	return n, closeErr
}

// DELETE /api/uploads/{id}
func uploadSessionDeleteHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	owner := uploadSessionOwner(r)

	uploadSessions.mu.Lock()
	sess := uploadSessions.m[id]
	if sess == nil || sess.userID != owner {
		uploadSessions.mu.Unlock()
		http.Error(w, errUploadNotFound.Error(), http.StatusNotFound)
		return
	}
	delete(uploadSessions.m, id)
	uploadSessions.mu.Unlock()

	sess.mu.Lock()
	sess.closed = true
	writing := sess.anyWritingLocked()
	dir := sess.dir
	sess.mu.Unlock()

	if !writing {
		_ = os.RemoveAll(dir)
	}
	w.WriteHeader(http.StatusNoContent)
}

// takeUploadSession claims a completed upload session for owner and returns
// its assembled files along with a cleanup func that removes the session dir.
func takeUploadSession(id string, owner int64) ([]stagedBookFile, func(), error) {
	if id == "" {
		return nil, nil, errUploadNotFound
	}
	uploadSessions.mu.Lock()
	sess := uploadSessions.m[id]
	if sess == nil || sess.userID != owner {
		uploadSessions.mu.Unlock()
		return nil, nil, errUploadNotFound
	}
	sess.mu.Lock()
	if sess.closed {
		sess.mu.Unlock()
		uploadSessions.mu.Unlock()
		return nil, nil, errUploadNotFound
	}
	for _, f := range sess.files {
		if f.writing || f.received != f.size {
			sess.mu.Unlock()
			uploadSessions.mu.Unlock()
			return nil, nil, errUploadIncomplete
		}
	}
	sess.closed = true
	delete(uploadSessions.m, id)
	staged := make([]stagedBookFile, len(sess.files))
	for i, f := range sess.files {
		staged[i] = stagedBookFile{
			Name: f.name,
			Ext:  f.ext,
			Size: f.size,
			Path: f.path,
		}
	}
	dir := sess.dir
	sess.mu.Unlock()
	uploadSessions.mu.Unlock()

	return staged, func() { _ = os.RemoveAll(dir) }, nil
}

// writeUploadSessionError writes an HTTP error for takeUploadSession failures.
func writeUploadSessionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errUploadNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, errUploadIncomplete):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
