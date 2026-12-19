package main

// The server's log: log/slog, as text (key=value) by default or as one JSON
// object per line with -log-json, on standard error.
//
// Every request gets a short id (withRequestID), sent back as X-Request-Id
// and added as request_id to every line logged with the request's context
// (slog.InfoContext(r.Context(), …)), so one slow request can be followed
// through the log: its "slow request" line, and whatever its handler logged
// on the way.
//
// slog.SetDefault also sends the standard log package's lines (log.Printf,
// still used in a few places) through the same handler, as their whole text
// in msg.
//
// Values from requests, books and the database go in as attributes, never
// into msg: both handlers quote or escape them, so a newline in a title
// can't start a line that looks like one of ours. Never log a secret
// (passwords, session tokens, sync keys, one-time links, OAuth codes):
// TestNoSecretsInLogCalls fails on a log call with such a key or value.

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// logAsJSON is -log-json: one JSON object per line instead of key=value text.
var logAsJSON bool

// newLogHandler is the server's handler, writing to w: JSON or text, adding
// the request id from a line's context.
func newLogHandler(w io.Writer, json bool) slog.Handler {
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	var h slog.Handler
	if json {
		h = slog.NewJSONHandler(w, opts)
	} else {
		h = slog.NewTextHandler(w, opts)
	}
	return requestIDHandler{h}
}

// setupLogging makes the server's handler the default for slog and for the
// log package.
func setupLogging(w io.Writer, json bool) {
	slog.SetDefault(slog.New(newLogHandler(w, json)))
}

// fatal logs msg as an error and exits 1, as log.Fatal did.
func fatal(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}

// requestIDKey is the context key of a request's id.
type requestIDKey struct{}

// requestID is the id withRequestID gave the request ctx belongs to, or "".
func requestID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// requestIDHeader is the response header that carries a request's id.
const requestIDHeader = "X-Request-Id"

// requestIDEncoding: lower case, no padding, so an id is a plain word.
var requestIDEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// newRequestID is a short random id: 8 characters, 40 bits, enough to tell
// apart the requests in a day's log.
func newRequestID() string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return requestIDEncoding.EncodeToString(b[:])
}

// withRequestID gives each request an id: in its context, for log lines,
// and in the X-Request-Id response header. An id sent by the client isn't
// used: it could be anything, and it would let one request pose as another
// in the log.
func withRequestID(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		w.Header().Set(requestIDHeader, id)
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
	})
}

// requestIDHandler adds request_id to the lines logged with a request's
// context.
type requestIDHandler struct{ slog.Handler }

func (h requestIDHandler) Handle(ctx context.Context, rec slog.Record) error {
	if id := requestID(ctx); id != "" {
		rec.AddAttrs(slog.String("request_id", logsafe.Text(id)))
	}
	return h.Handler.Handle(ctx, rec)
}

func (h requestIDHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return requestIDHandler{h.Handler.WithAttrs(attrs)}
}

func (h requestIDHandler) WithGroup(name string) slog.Handler {
	return requestIDHandler{h.Handler.WithGroup(name)}
}
