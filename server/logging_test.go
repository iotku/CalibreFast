package main

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// useTestLogger makes the server's handler, writing to a buffer, the
// default for the test (setupLogging, as main does), and puts the test
// default back afterwards.
func useTestLogger(t *testing.T, json bool) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	setupLogging(&buf, json)
	t.Cleanup(func() {
		slog.SetDefault(old) // the log package's own handler: doesn't redirect log
		log.SetOutput(os.Stderr)
		log.SetFlags(log.LstdFlags)
	})
	return &buf
}

var requestIDRe = regexp.MustCompile(`^[a-z2-7]{8}$`)

// Each request gets its own id, in the X-Request-Id header and on every
// line its handler logs with its context; an id the client sends isn't
// used.
func TestRequestIDMiddleware(t *testing.T) {
	logs := useTestLogger(t, false)
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "handler step", "path", r.URL.Path)
		slog.Info("no context") // not request-scoped: no id
		w.WriteHeader(http.StatusNoContent)
	}))
	ids := map[string]bool{}
	for range 3 {
		req := httptest.NewRequest(http.MethodGet, "/books", nil)
		req.Header.Set(requestIDHeader, "forged id\nlevel=ERROR")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		id := rec.Header().Get(requestIDHeader)
		if !requestIDRe.MatchString(id) {
			t.Fatalf("X-Request-Id %q", id)
		}
		ids[id] = true
		if !strings.Contains(logs.String(), `msg="handler step" path=/books request_id=`+id+"\n") {
			t.Errorf("no line with request_id=%s:\n%s", id, logs)
		}
	}
	if len(ids) != 3 {
		t.Errorf("ids repeat: %v", ids)
	}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(line, "no context") && strings.Contains(line, "request_id") {
			t.Errorf("a line without the request's context has an id: %s", line)
		}
	}
	if strings.Contains(logs.String(), "forged") {
		t.Errorf("the client's id was used:\n%s", logs)
	}
	if requestID(nil) != "" || requestID(httptest.NewRequest(http.MethodGet, "/", nil).Context()) != "" {
		t.Error("an id outside withRequestID")
	}
}

// The handlers between withRequestID and the mux (as serveLibraryHTTP
// chains them) see the id too.
func TestRequestIDThroughServerTiming(t *testing.T) {
	logs := useTestLogger(t, false)
	var seen string
	h := withRequestID(serverTiming(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = requestID(r.Context())
		slog.WarnContext(r.Context(), "inside")
	})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if seen == "" || seen != rec.Header().Get(requestIDHeader) {
		t.Fatalf("handler saw %q, header %q", seen, rec.Header().Get(requestIDHeader))
	}
	if !strings.Contains(logs.String(), "level=WARN msg=inside request_id="+seen) {
		t.Errorf("log:\n%s", logs)
	}
}

// -log-json: one JSON object per line, with the request id, durations and
// values that hold newlines kept on their line; the log package's lines go
// the same way.
func TestLogJSON(t *testing.T) {
	logs := useTestLogger(t, true)
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "catalog: read", "books", 3, "elapsed", 1500*time.Millisecond, "title", "Evil\nmsg=forged")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	log.Printf("old-style %d", 7)

	// Only these two lines (something left running by another test may
	// log meanwhile).
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(l, `"catalog: read"`) || strings.Contains(l, "old-style") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("%d lines, want 2:\n%s", len(lines), logs)
	}
	var first struct {
		Level, Msg, Title string
		RequestID         string  `json:"request_id"`
		Books             int     `json:"books"`
		Elapsed           float64 `json:"elapsed"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, lines[0])
	}
	if first.Level != "INFO" || first.Msg != "catalog: read" || first.Books != 3 || first.Title != "Evil\nmsg=forged" ||
		first.RequestID != rec.Header().Get(requestIDHeader) || time.Duration(first.Elapsed) != 1500*time.Millisecond {
		t.Errorf("first line %+v\n%s", first, lines[0])
	}
	var second map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil || second["msg"] != "old-style 7" {
		t.Errorf("log.Printf line %v: %s", err, lines[1])
	}
}

// Text, the default: key=value, values with spaces or newlines quoted.
func TestLogText(t *testing.T) {
	logs := useTestLogger(t, false)
	slog.Info("backup: made", "name", "app-1.db", "elapsed", 1234*time.Millisecond, "title", "two\nlines")
	got := logs.String()
	if !strings.Contains(got, `level=INFO msg="backup: made" name=app-1.db elapsed=1.234s title="two\nlines"`+"\n") {
		t.Errorf("log:\n%s", got)
	}
}
