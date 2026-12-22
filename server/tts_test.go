package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func resetTTSCache(t *testing.T) {
	t.Helper()
	clear := func() {
		ttsCache.Lock()
		ttsCache.cfg, ttsCache.voices, ttsCache.asked = nil, nil, time.Time{}
		ttsCache.Unlock()
		ttsUsage.reset()
		ttsHealth.Lock()
		ttsHealth.down = ""
		ttsHealth.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func TestTTSProxy(t *testing.T) {
	setupTestAppDB(t)
	useTestSecretKey(t)
	resetTTSCache(t)
	admin, err := createUser("admin1", "correct horse battery", true)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := createUser("reader1", "correct horse battery", false)
	if err != nil {
		t.Fatal(err)
	}

	// A stand-in engine: Kokoro-FastAPI's shape.
	var got struct {
		auth  string
		body  map[string]any
		calls int
	}
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.auth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/audio/voices":
			if r.URL.Query().Get("model") == "" { // mlx-audio needs it
				http.Error(w, "model query parameter is required", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"voices":["af_bella",{"id":"bm_george"},"af_bella"]}`)
		case "/v1/audio/speech":
			got.calls++
			got.body = nil
			_ = json.NewDecoder(r.Body).Decode(&got.body)
			if got.body["input"] == "fail" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"error":"nope"}`)
				return
			}
			if got.body["input"] == "empty" {
				w.Header().Set("Content-Type", "audio/mpeg")
				return
			}
			if got.body["input"] == "octet" {
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = io.WriteString(w, "ID3 raw mp3")
				return
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = io.WriteString(w, "ID3 fake mp3")
		default:
			http.NotFound(w, r)
		}
	}))
	defer engine.Close()

	call := func(u *User, h http.HandlerFunc, method, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/x", strings.NewReader(body))
		if u != nil {
			req = asUser(req, u)
		}
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec
	}
	put := func(u *User, body string) *httptest.ResponseRecorder {
		return call(u, requireAdminUser(ttsSettingsPutHandler), http.MethodPut, body)
	}
	speak := func(u *User, body string) *httptest.ResponseRecorder {
		return call(u, requireUser(ttsSpeakHandler), http.MethodPost, body)
	}

	// Off until an admin sets it up.
	if rec := speak(reader, `{"input":"Hello."}`); rec.Code != http.StatusNotFound {
		t.Errorf("speak with no engine: %d", rec.Code)
	}
	if rec := put(reader, `{"url":"`+engine.URL+`/v1"}`); rec.Code != http.StatusNotFound {
		t.Errorf("non-admin settings: %d", rec.Code)
	}
	for _, bad := range []string{"ftp://x/v1", "javascript:alert(1)", "http://user:pw@host/v1", "http://host/v1?x=1", "/v1"} {
		if rec := put(admin, `{"url":"`+bad+`"}`); rec.Code != http.StatusBadRequest {
			t.Errorf("url %q: %d", bad, rec.Code)
		}
	}
	if rec := put(admin, `{"url":"`+engine.URL+`/v1/","model":"kokoro","key":"sk-secret"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}

	// The key is stored sealed and never shown again.
	var stored string
	if err := appDB.QueryRow(`SELECT value FROM settings WHERE key = ?`, settingTTSKey).Scan(&stored); err != nil || strings.Contains(stored, "sk-secret") {
		t.Errorf("stored key %q, %v", stored, err)
	}
	rec := call(admin, requireAdminUser(ttsSettingsHandler), http.MethodGet, "")
	if strings.Contains(rec.Body.String(), "sk-secret") || !strings.Contains(rec.Body.String(), `"has_key":true`) {
		t.Errorf("settings: %s", rec.Body)
	}

	// Voices: asked of the engine when the admin listed none.
	rec = call(reader, requireUser(ttsVoicesHandler), http.MethodGet, "")
	if !strings.Contains(rec.Body.String(), `"voices":["af_bella","bm_george"]`) || got.auth != "Bearer sk-secret" {
		t.Errorf("voices: %s (auth %q)", rec.Body, got.auth)
	}

	// Speaking passes the sentence on with the model, the key and mp3.
	rec = speak(reader, `{"input":"  It was a dark night. ","voice":"af_bella"}`)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/mpeg" || rec.Body.String() != "ID3 fake mp3" {
		t.Fatalf("speak: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if got.body["input"] != "It was a dark night." || got.body["model"] != "kokoro" || got.body["voice"] != "af_bella" || got.body["response_format"] != "mp3" {
		t.Errorf("engine got %v", got.body)
	}
	if got.auth != "Bearer sk-secret" {
		t.Errorf("engine auth %q", got.auth)
	}

	// Not audio back, or 0-byte audio: a failure, not passed on.
	if rec := speak(reader, `{"input":"fail"}`); rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "nope") {
		t.Errorf("non-audio answer: %d %s", rec.Code, rec.Body)
	}
	if rec := speak(reader, `{"input":"empty"}`); rec.Code != http.StatusBadGateway {
		t.Errorf("empty audio answer: %d %s", rec.Code, rec.Body)
	}
	// application/octet-stream audio is accepted and served as audio/mpeg.
	if rec := speak(reader, `{"input":"octet"}`); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/mpeg" || rec.Body.String() != "ID3 raw mp3" {
		t.Errorf("octet-stream audio: %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	calls := got.calls
	for _, bad := range []string{`{"input":""}`, `{"input":"` + strings.Repeat("a", ttsMaxInput+1) + `"}`, `not json`} {
		if rec := speak(reader, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("bad request %.30q: %d", bad, rec.Code)
		}
	}
	if got.calls != calls {
		t.Error("a bad request reached the engine")
	}
	if rec := speak(nil, `{"input":"Hello."}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous speak: %d", rec.Code)
	}

	// A list of voices from the admin is the only choice.
	if rec := put(admin, `{"url":"`+engine.URL+`/v1","voices":"bm_george, af_sky\naf_sky"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("save voices: %d", rec.Code)
	}
	if rec := speak(reader, `{"input":"Hi.","voice":"af_bella"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unlisted voice: %d", rec.Code)
	}
	if rec := speak(reader, `{"input":"Hi."}`); rec.Code != http.StatusOK || got.body["voice"] != "bm_george" {
		t.Errorf("default voice: %d %v", rec.Code, got.body["voice"])
	}
	// The key was kept (none sent), and goes when cleared.
	if got.auth != "Bearer sk-secret" {
		t.Errorf("key after a save without one: %q", got.auth)
	}
	if rec := call(reader, requireAdminUser(ttsKeyDeleteHandler), http.MethodDelete, ""); rec.Code != http.StatusNotFound {
		t.Errorf("non-admin key removal: %d", rec.Code)
	}
	if rec := call(admin, requireAdminUser(ttsKeyDeleteHandler), http.MethodDelete, ""); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	if rec := call(admin, requireAdminUser(ttsSettingsHandler), http.MethodGet, ""); !strings.Contains(rec.Body.String(), `"has_key":false`) {
		t.Errorf("settings after removing the key: %s", rec.Body)
	}
	speak(reader, `{"input":"Hi."}`)
	if got.auth != "" {
		t.Errorf("key after clearing: %q", got.auth)
	}

	// Saved again with no voices listed: the engine is asked again (not a
	// stale "already asked"), and a sentence without a voice gets its first.
	if rec := put(admin, `{"url":"`+engine.URL+`/v1","voices":""}`); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	if rec := call(reader, requireUser(ttsVoicesHandler), http.MethodGet, ""); !strings.Contains(rec.Body.String(), `"voices":["af_bella","bm_george"]`) {
		t.Errorf("voices after saving with none listed: %s", rec.Body)
	}
	if rec := speak(reader, `{"input":"Hi."}`); rec.Code != http.StatusOK || got.body["voice"] != "af_bella" {
		t.Errorf("default voice from the engine: %d %v", rec.Code, got.body["voice"])
	}
	rec = call(admin, requireAdminUser(ttsEngineHandler), http.MethodPost, "")
	if !strings.Contains(rec.Body.String(), `"ok":true`) || !strings.Contains(rec.Body.String(), `"voices":["af_bella","bm_george"]`) {
		t.Errorf("the saved engine's voices: %s", rec.Body)
	}

	// Trying an address before saving it: the saved key doesn't go along.
	if rec := put(admin, `{"url":"`+engine.URL+`/v1","key":"sk-secret"}`); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	other := strings.Replace(engine.URL, "127.0.0.1", "localhost", 1) + "/v1"
	rec = call(admin, requireAdminUser(ttsEngineHandler), http.MethodPost, "")
	if got.auth != "Bearer sk-secret" {
		t.Errorf("saved engine asked without its key: %q", got.auth)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/admin/tts/engine", strings.NewReader(`{"url":"http://127.0.0.1:1/v1"}`))
	rec = httptest.NewRecorder()
	requireAdminUser(ttsEngineHandler)(rec, asUser(req, admin))
	if !strings.Contains(rec.Body.String(), `"ok":false`) || !strings.Contains(rec.Body.String(), "didn't answer") {
		t.Errorf("an engine that isn't there: %s", rec.Body)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/admin/tts/engine", strings.NewReader(`{"url":"`+other+`","model":"kokoro"}`))
	rec = httptest.NewRecorder()
	requireAdminUser(ttsEngineHandler)(rec, asUser(req, admin))
	if !strings.Contains(rec.Body.String(), `"ok":true`) || got.auth != "" {
		t.Errorf("another address: %s (auth %q)", rec.Body, got.auth)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/admin/tts/engine", strings.NewReader(`{"url":"javascript:alert(1)"}`))
	rec = httptest.NewRecorder()
	requireAdminUser(ttsEngineHandler)(rec, asUser(req, admin))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a bad address to try: %d", rec.Code)
	}

	// Blank address: off.
	put(admin, `{"url":""}`)
	if rec := call(reader, requireUser(ttsVoicesHandler), http.MethodGet, ""); !strings.Contains(rec.Body.String(), `"on":false`) || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("voices when off: %s", rec.Body)
	}

	// Rate limit setting validation, live enforcement, and usage snapshot.
	if rec := put(admin, `{"url":"`+engine.URL+`/v1","rate_limit":5}`); rec.Code != http.StatusBadRequest {
		t.Errorf("rate limit below min: %d", rec.Code)
	}
	if rec := put(admin, `{"url":"`+engine.URL+`/v1","rate_limit":5000}`); rec.Code != http.StatusBadRequest {
		t.Errorf("rate limit above max: %d", rec.Code)
	}
	if rec := put(admin, `{"url":"`+engine.URL+`/v1","rate_limit":10}`); rec.Code != http.StatusNoContent {
		t.Fatalf("save rate limit: %d %s", rec.Code, rec.Body)
	}
	if rec := call(admin, requireAdminUser(ttsSettingsHandler), http.MethodGet, ""); !strings.Contains(rec.Body.String(), `"rate_limit":10`) {
		t.Errorf("settings rate_limit: %s", rec.Body)
	}
	ttsUsage.reset()
	for i := 0; i < 10; i++ {
		if rec := speak(reader, `{"input":"Hello."}`); rec.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i+1, rec.Code)
		}
	}
	if rec := speak(reader, `{"input":"One too many."}`); rec.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429 at limit, got %d", rec.Code)
	}
	snap := ttsUsage.snapshot(loadTTSConfig())
	if !snap.On || snap.Limit != 10 || snap.LastMin != 10 || snap.ActiveUsers != 1 || snap.Limited != 1 || snap.LimitedLastMin != 1 {
		t.Errorf("unexpected usage snapshot: %+v", snap)
	}
	if len(snap.TopUsers) != 1 || snap.TopUsers[0].Username != reader.Username || snap.TopUsers[0].Count != 10 {
		t.Errorf("unexpected top users: %+v", snap.TopUsers)
	}

	// Unreachable engine reports ok:false in /api/tts/voices so readers retry later.
	if rec := put(admin, `{"url":"http://127.0.0.1:1/v1","voices":""}`); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	if rec := call(reader, requireUser(ttsVoicesHandler), http.MethodGet, ""); !strings.Contains(rec.Body.String(), `"on":true`) || !strings.Contains(rec.Body.String(), `"ok":false`) {
		t.Errorf("unreachable engine voices: %s", rec.Body)
	}
}

func TestParseEngineVoices(t *testing.T) {
	for in, want := range map[string]string{
		`{"voices":["a","b"]}`:               "a,b",
		`["a",{"name":"b"},{"id":"c"},5]`:    "a,b,c",
		`{"voices":[{"id":"x","name":"X"}]}`: "x",
		`{"other":1}`:                        "",
		`not json`:                           "",
		`{"object":"list","model":"mlx-community/Kokoro-82M-bf16","data":[{"id":"af_heart","name":"af_heart"},{"id":"bm_george","name":"bm_george"}]}`: "af_heart,bm_george",
	} {
		if got := strings.Join(parseEngineVoices(strings.NewReader(in)), ","); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestEngineSays(t *testing.T) {
	for in, want := range map[string]string{
		`{"object":"list","data":[],"error":"Repository Not Found"}`: ": Repository Not Found",
		`{"error":{"message":"bad model"}}`:                          ": bad model",
		`{"detail":"Not Found"}`:                                     ": Not Found",
		`{"detail":[{"msg":"field required"}]}`:                      "",
		`not json`:                                                   "",
	} {
		if got := engineSays([]byte(in)); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestKokoroLang(t *testing.T) {
	for voice, want := range map[string]string{"af_heart": "a", "bm_george": "b", "jf_alpha": "j", "zm_yunxi": "z", "alloy": "", "af": "", "xf_x": "", "": ""} {
		if got := kokoroLang(voice); got != want {
			t.Errorf("%q: %q, want %q", voice, got, want)
		}
	}
}

// An engine that's off is given up on at once, remembered, and found again.
func TestTTSEngineDown(t *testing.T) {
	setupTestAppDB(t)
	resetTTSCache(t)

	status := http.StatusBadGateway // a proxy with no engine behind it
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	defer engine.Close()
	c := ttsConfig{URL: engine.URL}

	if !ttsEngineUp(c) {
		t.Fatal("an engine not yet tried counts as up")
	}
	setTTSDown(c.URL, true)
	status = http.StatusNotFound // any answer of its own will do
	if ttsEngineUp(c) {
		t.Fatal("asked again within ttsProbeEvery")
	}
	stale := func() {
		ttsHealth.Lock()
		ttsHealth.checked = time.Time{}
		ttsHealth.Unlock()
	}
	stale()
	if !ttsEngineUp(c) {
		t.Fatal("the engine answers again, but still counts as down")
	}
	status = http.StatusBadGateway
	setTTSDown(c.URL, true)
	stale()
	if ttsEngineUp(c) {
		t.Fatal("a gateway's 502 counts as up")
	}
	if !ttsEngineUp(ttsConfig{URL: "http://elsewhere.invalid"}) {
		t.Fatal("another address is taken to be down too")
	}
}
