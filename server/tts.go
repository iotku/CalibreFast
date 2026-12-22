package main

// Read aloud with the server's AI voice: an engine the server's admin runs
// (or points to) that speaks the OpenAI-compatible speech API,
// POST {base}/audio/speech {model, voice, input, response_format} → audio.
// Kokoro-FastAPI, Orpheus-FastAPI, Chatterbox-TTS-Server, openedai-speech,
// LocalAI and others all do; see docs/TTS.md.
//
// The reader sends one sentence at a time to POST /api/tts and the server
// passes it on with the key the admin saved, so the key never reaches a
// browser. Only an admin sets the address, so the server only ever calls
// where the admin pointed it. The text is never logged: it's from a book
// someone is reading.
//
// A user's own engine (on their computer, say) is called by their browser
// directly and never involves this file: web/tts.ts.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

const (
	settingTTSURL       = "tts.url"
	settingTTSModel     = "tts.model"
	settingTTSVoices    = "tts.voices"
	settingTTSKey       = "tts.key" // sealed (secretbox.go)
	settingTTSRateLimit = "tts.rate_limit"

	ttsDefaultRateLimit = 240 // requests per minute per user
	ttsMinRateLimit     = 10
	ttsMaxRateLimit     = 2000

	ttsMaxInput    = 1000     // characters a request may carry (the reader sends sentences of ≤ 280)
	ttsMaxAudio    = 32 << 20 // bytes of audio passed on for one request
	ttsMaxVoices   = 200
	ttsVoiceMaxLen = 100
)

// ttsUsage tracks per-user sentence requests in a rolling 1-minute window,
// enforces the configurable rate limit, and feeds the live usage summary on
// /admin/server. Text is never stored or logged.
var ttsUsage = &ttsUsageTracker{
	hits:    map[string][]time.Time{},
	window:  time.Minute,
	nowFunc: time.Now,
}

type ttsUsageTracker struct {
	mu             sync.Mutex
	hits           map[string][]time.Time
	limitedLastMin []time.Time
	total          int64
	limited        int64
	window         time.Duration
	nowFunc        func() time.Time
}

type ttsUserUsage struct {
	Username string
	Count    int
}

type ttsUsageView struct {
	On             bool
	Limit          int
	LastMin        int
	ActiveUsers    int
	Total          int64
	Limited        int64
	LimitedLastMin int
	TopUsers       []ttsUserUsage
}

func (t *ttsUsageTracker) pruneLocked(now time.Time) {
	cut := now.Add(-t.window)
	for user, ts := range t.hits {
		kept := ts[:0]
		for _, at := range ts {
			if at.After(cut) {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(t.hits, user)
		} else {
			t.hits[user] = kept
		}
	}
	keptLim := t.limitedLastMin[:0]
	for _, at := range t.limitedLastMin {
		if at.After(cut) {
			keptLim = append(keptLim, at)
		}
	}
	t.limitedLastMin = keptLim
}

func (t *ttsUsageTracker) allow(username string, limit int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.nowFunc()
	t.pruneLocked(now)
	if len(t.hits[username]) >= limit {
		t.limited++
		t.limitedLastMin = append(t.limitedLastMin, now)
		return false
	}
	t.hits[username] = append(t.hits[username], now)
	t.total++
	return true
}

func (t *ttsUsageTracker) snapshot(c ttsConfig) ttsUsageView {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(t.nowFunc())
	view := ttsUsageView{
		On:             c.on(),
		Limit:          c.rateLimit(),
		ActiveUsers:    len(t.hits),
		Total:          t.total,
		Limited:        t.limited,
		LimitedLastMin: len(t.limitedLastMin),
	}
	users := make([]ttsUserUsage, 0, len(t.hits))
	for name, ts := range t.hits {
		view.LastMin += len(ts)
		users = append(users, ttsUserUsage{Username: name, Count: len(ts)})
	}
	sort.Slice(users, func(i, j int) bool {
		if users[i].Count != users[j].Count {
			return users[i].Count > users[j].Count
		}
		return users[i].Username < users[j].Username
	})
	if len(users) > 5 {
		users = users[:5]
	}
	view.TopUsers = users
	return view
}

func (t *ttsUsageTracker) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hits = map[string][]time.Time{}
	t.limitedLastMin = nil
	t.total = 0
	t.limited = 0
}

// ttsHTTP never follows a redirect (the engine has no reason to send one),
// and gives the engine time to speak a long sentence on a slow CPU.
var ttsHTTP = &http.Client{
	Timeout:       90 * time.Second,
	Transport:     ttsTransport(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type ttsConfig struct {
	URL       string   // the API's base, e.g. http://127.0.0.1:8880/v1
	Model     string   // e.g. "kokoro"; "tts-1" when blank
	Voices    []string // empty: ask the engine (GET {base}/audio/voices)
	Key       string   // sent as a bearer token, if set
	RateLimit int      // requests per minute per user; 0 -> ttsDefaultRateLimit
}

func (c ttsConfig) on() bool { return c.URL != "" }

func (c ttsConfig) rateLimit() int {
	if c.RateLimit >= ttsMinRateLimit && c.RateLimit <= ttsMaxRateLimit {
		return c.RateLimit
	}
	return ttsDefaultRateLimit
}

var ttsCache struct {
	sync.Mutex
	cfg    *ttsConfig
	voices []string // asked of the engine
	asked  time.Time
}

func loadTTSConfig() ttsConfig {
	ttsCache.Lock()
	defer ttsCache.Unlock()
	if ttsCache.cfg != nil {
		return *ttsCache.cfg
	}
	var c ttsConfig
	if appDB != nil {
		rows, err := appDB.Query(`SELECT key, value FROM settings WHERE key IN (?, ?, ?, ?, ?)`,
			settingTTSURL, settingTTSModel, settingTTSVoices, settingTTSKey, settingTTSRateLimit)
		if err == nil {
			for rows.Next() {
				var k, v string
				if rows.Scan(&k, &v) != nil {
					continue
				}
				switch k {
				case settingTTSURL:
					c.URL = v
				case settingTTSModel:
					c.Model = v
				case settingTTSVoices:
					c.Voices = splitVoices(v)
				case settingTTSRateLimit:
					if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= ttsMinRateLimit && n <= ttsMaxRateLimit {
						c.RateLimit = n
					}
				case settingTTSKey:
					if key, err := openSecret(settingTTSKey, v); err == nil {
						c.Key = key
					} else {
						slog.Warn("read aloud: the engine's saved key can't be read (secrets.key replaced?); set it again")
					}
				}
			}
			if err := rows.Err(); err != nil {
				slog.Error("read aloud: reading the settings", "err", logsafe.Text(err))
			}
			_ = rows.Close()
		}
	}
	ttsCache.cfg = &c
	return c
}

// splitVoices: a list of voice names, one per line or comma-separated.
func splitVoices(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] || len(v) > ttsVoiceMaxLen || len(out) >= ttsMaxVoices {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// checkTTSURL: an http(s) URL with a host, no credentials, query or fragment.
func checkTTSURL(s string) (string, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the address must be an http:// or https:// URL, such as http://127.0.0.1:8880/v1")
	}
	return s, nil
}

func ttsModel(c ttsConfig) string {
	if c.Model == "" {
		return "tts-1"
	}
	return c.Model
}

// kokoroLang: the language a Kokoro voice speaks, from its name ("bf_emma":
// "b", British English), for engines that don't work it out themselves
// (mlx-audio reads every voice as American English unless told). "" for
// any other voice; engines that don't know lang_code ignore it.
func kokoroLang(voice string) string {
	if len(voice) > 3 && strings.ContainsRune("abefhijpz", rune(voice[0])) && (voice[1] == 'f' || voice[1] == 'm') && voice[2] == '_' {
		return voice[:1]
	}
	return ""
}

// ---- admin --------------------------------------------------------------------

// GET /api/admin/tts: the settings, without the key (only whether there is
// one). It never waits on the engine, so the page fills at once even when the
// engine is down: GET /api/admin/tts/engine asks it.
func ttsSettingsHandler(w http.ResponseWriter, r *http.Request) {
	c := loadTTSConfig()
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"url":        c.URL,
		"model":      c.Model,
		"voices":     stringsOrEmpty(c.Voices),
		"has_key":    c.Key != "",
		"rate_limit": c.rateLimit(),
	})
}

// POST /api/admin/tts/engine {"url", "model"}: whether the engine at that
// address answers, and the voices it offers, for the admin page's connection
// light and voice list. Without url, the saved engine. The saved key goes
// along only to the saved address, so trying a new address before saving it
// never hands the key to it. A POST, not a GET, so that csrfProtect stops
// another site from making the server call an address of its choosing
// through an admin's browser (code scanning alert 116, go/request-forgery):
// auth cookies are SameSite=Lax, which a cross-site link still carries.
func ttsEngineHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL   *string `json:"url"`
		Model string  `json:"model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	saved := loadTTSConfig()
	c, isSaved := saved, true
	if req.URL != nil {
		base, err := checkTTSURL(*req.URL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		model := strings.TrimSpace(req.Model)
		if len(model) > 100 {
			http.Error(w, "the model name is too long", http.StatusBadRequest)
			return
		}
		c = ttsConfig{URL: base, Model: model}
		if base == saved.URL {
			c.Key = saved.Key
		}
		isSaved = base == saved.URL && model == saved.Model
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if !c.on() {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "voices": []string{}, "error": ""})
		return
	}
	var voices []string
	var err error
	if isSaved {
		c = saved
		voices, err = engineVoices(r.Context(), c, true)
	} else {
		voices, err = askEngineVoices(r.Context(), c) // not the saved engine: not cached
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": err == nil, "voices": stringsOrEmpty(voices), "error": msg})
}

// DELETE /api/admin/tts/key: forget the engine's saved key.
func ttsKeyDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if _, err := appDB.Exec(`DELETE FROM settings WHERE key = ?`, settingTTSKey); err != nil {
		http.Error(w, "could not remove the key", http.StatusInternalServerError)
		return
	}
	resetTTSConfig()
	w.WriteHeader(http.StatusNoContent)
}

// resetTTSConfig: read the settings again, and ask the engine afresh.
func resetTTSConfig() {
	ttsCache.Lock()
	ttsCache.cfg, ttsCache.voices, ttsCache.asked = nil, nil, time.Time{}
	ttsCache.Unlock()
}

// PUT /api/admin/tts {"url", "model", "voices", "key"?}. A blank url turns
// the server's voice off. key is left as it was when absent or blank
// (DELETE /api/admin/tts/key removes it).
func ttsSettingsPutHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL       string  `json:"url"`
		Model     string  `json:"model"`
		Voices    string  `json:"voices"`
		Key       *string `json:"key"`
		RateLimit *int    `json:"rate_limit"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid settings", http.StatusBadRequest)
		return
	}
	base, err := checkTTSURL(req.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	model := strings.TrimSpace(req.Model)
	if len(model) > 100 {
		http.Error(w, "the model name is too long", http.StatusBadRequest)
		return
	}
	set := map[string]string{
		settingTTSURL:    base,
		settingTTSModel:  model,
		settingTTSVoices: strings.Join(splitVoices(req.Voices), "\n"),
	}
	if req.RateLimit != nil {
		if *req.RateLimit < ttsMinRateLimit || *req.RateLimit > ttsMaxRateLimit {
			http.Error(w, fmt.Sprintf("the rate limit must be between %d and %d requests per minute", ttsMinRateLimit, ttsMaxRateLimit), http.StatusBadRequest)
			return
		}
		set[settingTTSRateLimit] = strconv.Itoa(*req.RateLimit)
	}
	if req.Key != nil && strings.TrimSpace(*req.Key) != "" {
		key := strings.TrimSpace(*req.Key)
		if len(key) > 4096 {
			http.Error(w, "the key is too long", http.StatusBadRequest)
			return
		}
		sealed, err := sealSecret(settingTTSKey, key)
		if err != nil {
			slog.ErrorContext(r.Context(), "read aloud: sealing the engine's key", "err", logsafe.Text(err))
			http.Error(w, "could not save the key", http.StatusInternalServerError)
			return
		}
		set[settingTTSKey] = sealed
	}
	tx, err := appDB.Begin()
	if err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback() }()
	for k, v := range set {
		if _, err := tx.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	resetTTSConfig()
	w.WriteHeader(http.StatusNoContent)
}

// ---- readers ------------------------------------------------------------------

// GET /api/tts/voices: {"on": bool, "voices": [...], "ok": bool}. The admin's
// list, or what the engine says it has (Kokoro-FastAPI and others answer GET
// {base}/audio/voices), asked at most every ten minutes. "ok" is false when
// the engine couldn't be reached to list voices, so readers know to retry later.
func ttsVoicesHandler(w http.ResponseWriter, r *http.Request) {
	c := loadTTSConfig()
	w.Header().Set("Cache-Control", "private, no-store")
	if !c.on() {
		writeJSON(w, http.StatusOK, map[string]any{"on": false, "voices": []string{}, "ok": true})
		return
	}
	voices := c.Voices
	ok := true
	if len(voices) == 0 {
		var err error
		voices, err = engineVoices(r.Context(), c, false)
		ok = err == nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"on": true, "voices": stringsOrEmpty(voices), "ok": ok})
}

// engineVoices asks the engine for its voices. A list it gave is kept for ten
// minutes (fresh: ask anyway); a failure isn't kept, so it's asked again next time.
func engineVoices(ctx context.Context, c ttsConfig, fresh bool) ([]string, error) {
	ttsCache.Lock()
	if !fresh && len(ttsCache.voices) > 0 && time.Since(ttsCache.asked) < 10*time.Minute {
		v := ttsCache.voices
		ttsCache.Unlock()
		return v, nil
	}
	ttsCache.Unlock()

	voices, err := askEngineVoices(ctx, c)
	if err != nil {
		return nil, err
	}
	ttsCache.Lock()
	ttsCache.voices, ttsCache.asked = voices, time.Now()
	ttsCache.Unlock()
	return voices, nil
}

// askEngineVoices: GET {base}/audio/voices, uncached.
func askEngineVoices(ctx context.Context, c ttsConfig) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+"/audio/voices?model="+url.QueryEscape(ttsModel(c)), nil)
	if err != nil {
		return nil, err
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	res, err := ttsHTTP.Do(req)
	if err != nil {
		slog.ErrorContext(ctx, "read aloud: asking the engine for its voices", "err", logsafeErr(err))
		return nil, errors.New("the engine didn't answer")
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the engine doesn't list its voices (%d at %s/audio/voices)%s", res.StatusCode, c.URL, engineSays(body))
	}
	voices := parseEngineVoices(bytes.NewReader(body))
	if len(voices) == 0 {
		// mlx-audio answers 200 with no voices and an error when it can't
		// load the model (a model name that isn't a Hugging Face repo).
		return nil, fmt.Errorf("the engine listed no voices for the model %q%s", ttsModel(c), engineSays(body))
	}
	return voices, nil
}

// engineSays: ": " and the error message in an engine's JSON answer
// ({"error": "..."}, {"error": {"message": "..."}} or {"detail": "..."}),
// cut short, for the admin; "" when there's none.
func engineSays(body []byte) string {
	var e struct {
		Error  json.RawMessage `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	for _, raw := range []json.RawMessage{e.Error, e.Detail} {
		var s string
		var o struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &s) != nil && json.Unmarshal(raw, &o) == nil {
			s = o.Message
		}
		if s = strings.TrimSpace(s); s != "" {
			return ": " + truncateRunes(s, 200)
		}
	}
	return ""
}

// parseEngineVoices reads {"voices": [...]}, where each voice is a name or
// an object with an id or name (engines differ), or {"data": [...]} of the
// same, or a bare list.
func parseEngineVoices(r io.Reader) []string {
	var raw json.RawMessage
	if json.NewDecoder(r).Decode(&raw) != nil {
		return nil
	}
	var wrapped struct {
		Voices []json.RawMessage `json:"voices"`
		Data   []json.RawMessage `json:"data"` // mlx-audio: {"data": [{"id", "name"}]}
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &wrapped) == nil && (wrapped.Voices != nil || wrapped.Data != nil) {
		list = append(wrapped.Voices, wrapped.Data...)
	} else if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	var names []string
	for _, v := range list {
		var s string
		if json.Unmarshal(v, &s) != nil {
			var o struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			if json.Unmarshal(v, &o) != nil {
				continue
			}
			s = o.ID
			if s == "" {
				s = o.Name
			}
		}
		names = append(names, s)
	}
	return splitVoices(strings.Join(names, "\n"))
}

// POST /api/tts {"input", "voice"}: the audio for one sentence.
func ttsSpeakHandler(w http.ResponseWriter, r *http.Request) {
	c := loadTTSConfig()
	if !c.on() {
		http.Error(w, "the server has no voice set up", http.StatusNotFound)
		return
	}
	if !ttsEngineUp(c) {
		http.Error(w, "the voice can't be reached", http.StatusServiceUnavailable)
		return
	}
	u := currentUser(r)
	if !ttsUsage.allow(u.Username, c.rateLimit()) {
		http.Error(w, "too many requests; try again in a minute", http.StatusTooManyRequests)
		return
	}
	var req struct {
		Input string `json:"input"`
		Voice string `json:"voice"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	input := strings.TrimSpace(req.Input)
	if input == "" || !utf8.ValidString(input) || utf8.RuneCountInString(input) > ttsMaxInput {
		http.Error(w, fmt.Sprintf("the text must be 1 to %d characters", ttsMaxInput), http.StatusBadRequest)
		return
	}
	voice := req.Voice
	if len(c.Voices) > 0 && voice != "" && !slices.Contains(c.Voices, voice) {
		http.Error(w, "no such voice", http.StatusBadRequest)
		return
	}
	if len(voice) > ttsVoiceMaxLen {
		http.Error(w, "no such voice", http.StatusBadRequest)
		return
	}
	if voice == "" {
		// The first listed (the admin's, else the engine's): an engine may require one.
		if len(c.Voices) > 0 {
			voice = c.Voices[0]
		} else if vs, _ := engineVoices(r.Context(), c, false); len(vs) > 0 {
			voice = vs[0]
		}
	}
	speech := map[string]any{
		"model":           ttsModel(c),
		"voice":           voice,
		"input":           input,
		"response_format": "mp3",
	}
	if lang := kokoroLang(voice); lang != "" {
		speech["lang_code"] = lang
	}
	body, _ := json.Marshal(speech)
	out, err := http.NewRequestWithContext(r.Context(), http.MethodPost, c.URL+"/audio/speech", strings.NewReader(string(body)))
	if err != nil {
		http.Error(w, "the voice is set up wrong", http.StatusBadGateway)
		return
	}
	out.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		out.Header.Set("Authorization", "Bearer "+c.Key)
	}
	res, err := ttsHTTP.Do(out)
	if err != nil {
		if r.Context().Err() == nil {
			slog.ErrorContext(r.Context(), "read aloud: the engine didn't answer", "err", logsafeErr(err))
			setTTSDown(c.URL, true)
		}
		http.Error(w, "the voice didn't answer", http.StatusServiceUnavailable)
		return
	}
	defer res.Body.Close()
	setTTSDown(c.URL, ttsGatewayDown(res.StatusCode))
	if ttsGatewayDown(res.StatusCode) {
		http.Error(w, "the voice can't be reached", http.StatusServiceUnavailable)
		return
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != http.StatusOK || (!strings.HasPrefix(ct, "audio/") && ct != "application/octet-stream") {
		slog.InfoContext(r.Context(), "read aloud: the engine answered with an error", "status_code", res.StatusCode, "content_type", logsafe.Text(ct)) // not its message: it may quote the text
		http.Error(w, "the voice failed", http.StatusBadGateway)
		return
	}
	// Peek at least one byte before committing 200 OK so an empty body fails cleanly.
	var first [1]byte
	n, err := io.ReadFull(res.Body, first[:])
	if n == 0 || (err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF)) {
		slog.InfoContext(r.Context(), "read aloud: the engine returned empty audio")
		http.Error(w, "the voice failed", http.StatusBadGateway)
		return
	}
	if ct == "application/octet-stream" {
		ct = "audio/mpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(first[:n])
	_, _ = io.Copy(w, io.LimitReader(res.Body, ttsMaxAudio-int64(n)))
}

// logsafeErr drops the URL from a client error (it may hold the engine's
// address, which is fine, but never the text: that's in the body, not here).
func logsafeErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
