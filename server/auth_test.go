package main

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPasswordAuth(t *testing.T) {
	setupTestAppDB(t)
	if _, err := createUser("al", "longenough-pw", false); err != errBadUsername {
		t.Errorf("short username: got %v", err)
	}
	if _, err := createUser("alice", "short", false); err != errWeakPassword {
		t.Errorf("weak password: got %v", err)
	}
	u, err := createUser("alice", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createUser("ALICE", "longenough-pw", false); err != errUsernameTaken {
		t.Errorf("case-insensitive duplicate: got %v", err)
	}
	if got, err := authenticate("Alice", "longenough-pw"); err != nil || got.ID != u.ID {
		t.Errorf("valid login: %v %v", got, err)
	}
	for _, c := range [][2]string{{"alice", "wrong-password"}, {"nobody", "longenough-pw"}} {
		if _, err := authenticate(c[0], c[1]); err != errBadCredentials {
			t.Errorf("%v: got %v", c, err)
		}
	}
	// Disabled accounts can't sign in.
	_, _ = appDB.Exec(`UPDATE users SET disabled = 1 WHERE id = ?`, u.ID)
	if _, err := authenticate("alice", "longenough-pw"); err != errBadCredentials {
		t.Errorf("disabled: got %v", err)
	}
}

func TestSessionsAndLoginFlow(t *testing.T) {
	setupTestAppDB(t)
	if _, err := createUser("bob", "longenough-pw", false); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/login", loginHandler)
	mux.HandleFunc("POST /logout", logoutHandler)
	mux.HandleFunc("GET /api/me", meHandler)
	srv := httptest.NewServer(withAuth(mux))
	defer srv.Close()

	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	login := func(pw, next string) *http.Response {
		resp, err := client.PostForm(srv.URL+"/login", url.Values{"username": {"bob"}, "password": {pw}, "next": {next}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}

	if resp := login("nope-nope-nope", "/"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad password: %d", resp.StatusCode)
	}
	resp := login("longenough-pw", "//evil.example/x")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("login: %d → %q (open redirect must be refused)", resp.StatusCode, resp.Header.Get("Location"))
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie missing or not HttpOnly/Lax: %+v", cookie)
	}
	// Only a hash of the token is stored.
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash = ?`, cookie.Value).Scan(&n)
	if n != 0 {
		t.Fatal("raw session token stored in the database")
	}

	me := func() int {
		req, _ := http.NewRequest("GET", srv.URL+"/api/me", nil)
		req.AddCookie(cookie)
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if me() != http.StatusOK {
		t.Fatal("session not recognised")
	}
	req, _ := http.NewRequest("POST", srv.URL+"/logout", nil)
	req.AddCookie(cookie)
	if r, err := client.Do(req); err == nil {
		r.Body.Close()
	}
	if me() != http.StatusUnauthorized {
		t.Fatal("session still valid after logout")
	}
}

func TestLibraryPrivateByDefault(t *testing.T) {
	setupTestAppDB(t)
	orig := publicCatalog
	defer func() { publicCatalog = orig }()

	h := withAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	check := func(cases map[string]int) {
		t.Helper()
		for p, want := range cases {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
			if rec.Code != want {
				t.Errorf("public=%v %s: got %d, want %d", publicCatalog, p, rec.Code, want)
			}
		}
	}

	authCSS, err := assetURL("auth.css")
	if err != nil {
		t.Fatal(err)
	}
	styleCSS, _ := assetURL("style.css")
	publicCatalog = false // the default
	check(map[string]int{
		"/": http.StatusUnauthorized, "/pages/page1.json": http.StatusUnauthorized,
		"/cover-thumb/some-uuid": http.StatusUnauthorized, "/book/get/some-uuid": http.StatusUnauthorized,
		"/api/tags": http.StatusUnauthorized, "/shelves": http.StatusUnauthorized,
		"/shuffle": http.StatusUnauthorized, "/pages/shuffle/page1.json": http.StatusUnauthorized,
		"/books": http.StatusUnauthorized, "/latest": http.StatusUnauthorized, "/?page=2": http.StatusUnauthorized,
		"/api/books?uuids=x": http.StatusUnauthorized, "/pages/discover/featured.json": http.StatusUnauthorized,
		"/api/me/pins": http.StatusUnauthorized, "/api/tag-strip?tag=x": http.StatusUnauthorized,
		"/login": 200, "/about/privacy": 200, "/about/terms": 200, "/register": 200, "/auth/github/start": 200, "/api/me": 200, "/l/some-token": 200,
		authCSS: 200, styleCSS: http.StatusUnauthorized, authCSS + ".map": http.StatusUnauthorized,
		"/static/vendor/epubjs@0.3.93/dist/epub.min.js": http.StatusUnauthorized,
		"/sw.js": http.StatusUnauthorized, "/offline": http.StatusUnauthorized,
	})
	// Browsers are sent to the sign-in page instead.
	req := httptest.NewRequest("GET", "/tag/x?page=2", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login?next=") {
		t.Errorf("html redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	publicCatalog = true // -public
	check(map[string]int{"/": 200, "/cover-thumb/some-uuid": 200, "/shelves": 200, styleCSS: 200, "/sw.js": 200, "/offline": 200})
}

func TestLoginRateLimit(t *testing.T) {
	now := time.Unix(1000, 0)
	l := &limiter{hits: map[string][]time.Time{}, max: 3, window: time.Minute, nowFunc: func() time.Time { return now }}
	for i := 0; i < 3; i++ {
		if !l.allow("k") {
			t.Fatalf("attempt %d refused", i)
		}
	}
	if l.allow("k") {
		t.Fatal("4th attempt allowed")
	}
	now = now.Add(61 * time.Second)
	if !l.allow("k") {
		t.Fatal("not allowed after the window")
	}
}

func TestLastAdminProtected(t *testing.T) {
	setupTestAppDB(t)
	a, _ := createUser("onlyadmin", "longenough-pw", true)
	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/admin/users/{id}", adminUpdateUser)
	mux.HandleFunc("DELETE /api/admin/users/{id}", adminDeleteUser)
	do := func(method, body string) int {
		req := httptest.NewRequest(method, "/api/admin/users/"+itoa(a.ID), strings.NewReader(body))
		req = req.WithContext(withUserCtx(req, a))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := do("PATCH", `{"is_admin":false}`); c != http.StatusConflict {
		t.Errorf("demote last admin: %d", c)
	}
	if c := do("DELETE", ""); c != http.StatusConflict {
		t.Errorf("delete last admin: %d", c)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"/tag/x":              "/tag/x",
		"/search?q=a%20b#top": "/search?q=a%20b#top",
		"/author/A%2FB":       "/author/A%2FB",
		"//evil.com":          "/",
		"///evil.com":         "/",
		"https://evil.com":    "/",
		"HTTPS://evil.com":    "/",
		"javascript:alert(1)": "/",
		"/\\evil.com":         "/",
		"\\\\evil.com":        "/",
		"/\t/evil.com":        "/",
		"/\n/evil.com":        "/",
		"/%2F/evil.com":       "/",
		"evil.com":            "/",
		"//user@evil.com/x":   "/",
		"":                    "/",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func newJar() http.CookieJar {
	j, _ := cookiejar.New(nil)
	return j
}

func TestCoverStamp(t *testing.T) {
	for in, want := range map[string]string{
		"2026-11-09T00:29:47.324232Z":      "20261109002947", // as the Go sqlite driver returns it
		"2026-11-09 00:29:47.324232+00:00": "20261109002947", // as Calibre stores it
		"2026-11-09 02:29:47+02:00":        "20261109002947",
		"2026-11-09 00:29:47":              "20261109002947",
	} {
		if got := coverStamp(in); got != want {
			t.Errorf("coverStamp(%q) = %q, want %q", in, got, want)
		}
	}
}

// The sign-in page is only a sign-in form: no site name, no links into the
// library, no nav or search, no app scripts.
func TestLoginPageRevealsNothing(t *testing.T) {
	setupTestAppDB(t)
	origTitle := SiteTitle
	SiteTitle = "Secret Stacks"
	defer func() { SiteTitle = origTitle }()

	rec := httptest.NewRecorder()
	loginHandler(rec, httptest.NewRequest("GET", "/login", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `action="/login"`) {
		t.Fatalf("no sign-in form: %d\n%s", rec.Code, body)
	}
	for _, leak := range []string{"Secret Stacks", "CalibreFast", `href="/"`, "/authors", "/search", "<script", "tb-nav", "user-nav"} {
		if strings.Contains(body, leak) {
			t.Errorf("sign-in page contains %q", leak)
		}
	}
	// Nor the app's stylesheet, which names every feature: only its own.
	if want, _ := assetURL("auth.css"); !strings.Contains(body, want) {
		t.Errorf("sign-in page doesn't link %s", want)
	}
	if full, _ := assetURL("style.css"); strings.Contains(body, full) {
		t.Errorf("sign-in page links the app stylesheet %s", full)
	}
}

// auth.css styles the signed-out pages and nothing else: every class it
// names, or a file it imports names, is one login.html, link.html,
// about.html or the pairing pages use, so it can't grow a description of the rest of the app.
// The exceptions are the generic classes of the shared base, button and
// input files it imports (web/css/), which say nothing about the app.
func TestAuthCSSOnlyNamesAuthPageClasses(t *testing.T) {
	atRoot(t)
	generic := map[string]bool{
		"btn": true, "btn-back": true, "btn-standard": true, "btn-primary": true, "btn-danger": true, "btn-link": true, "btn-action": true,
		"dialog--danger": true,
		"clearable": true, "clear-x": true, "input-search": true, "input-page": true,
		"keep-gutter": true, "no-scroll": true, "meta-link": true,
	}
	importRe := regexp.MustCompile(`@import\s+"([^"]+)"\s*;`)
	var read func(path string) []byte
	read = func(path string) []byte {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out := importRe.ReplaceAllFunc(b, func([]byte) []byte { return nil })
		for _, m := range importRe.FindAllSubmatch(b, -1) {
			out = append(out, read(filepath.Join(filepath.Dir(path), string(m[1])))...)
		}
		return out
	}
	css := read("web/auth.css")
	var pages []byte
	for _, name := range []string{"login.html", "link.html", "about.html", "pair.html", "pair-approve.html"} {
		b, err := os.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, b...)
	}
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAll(css, nil)
	for _, m := range regexp.MustCompile(`\.([a-zA-Z][\w-]*)`).FindAllSubmatch(css, -1) {
		if c := string(m[1]); !generic[c] && !regexp.MustCompile(`class="[^"]*\b`+regexp.QuoteMeta(c)+`\b`).Match(pages) {
			t.Errorf("auth.css names .%s, which none of the signed-out pages use", c)
		}
	}
}

// Creating an account goes on to where the visitor was headed (the reader's
// Sign in, via /account/import), as signing in does; never off the site.
func TestRegisterFollowsNext(t *testing.T) {
	setupTestAppDB(t)
	orig := allowRegistrations
	allowRegistrations = true
	t.Cleanup(func() { allowRegistrations = orig })
	for i, c := range []struct{ next, want string }{
		{"/account/import?book=b1&next=%2Fread%3Fuuid%3Db1", "/account/import?book=b1&next=%2Fread%3Fuuid%3Db1"},
		{"//evil.example/x", "/"},
		{"https://evil.example/", "/"},
	} {
		form := url.Values{"username": {"newuser" + string(rune('a'+i))}, "password": {"a long enough password"}, "password2": {"a long enough password"}, "next": {c.next}}
		req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		registerHandler(rec, req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != c.want {
			t.Errorf("next %q: %d %q, want %q", c.next, rec.Code, rec.Header().Get("Location"), c.want)
		}
	}
}

// The home page's Create an account (/login?signup=1) puts that form first
// and focuses it, as a failed attempt to create one does; plain /login, or
// signup with registration closed, leads with Sign in.
func TestLoginSignupFirst(t *testing.T) {
	setupTestAppDB(t)
	orig := allowRegistrations
	t.Cleanup(func() { allowRegistrations = orig })
	signupFirst := func(body string) bool {
		reg, login := strings.Index(body, `action="/register"`), strings.Index(body, `action="/login"`)
		return reg >= 0 && reg < login && regexp.MustCompile(`(?s)action="/register".*?autofocus`).MatchString(body[:login])
	}
	get := func(target string) string {
		rec := httptest.NewRecorder()
		loginHandler(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Body.String()
	}
	allowRegistrations = true
	if !signupFirst(get("/login?signup=1")) {
		t.Error("/login?signup=1: sign up isn't first and focused")
	}
	if signupFirst(get("/login")) {
		t.Error("/login: sign up first")
	}
	form := url.Values{"username": {"x"}, "password": {"a long enough password"}, "password2": {"another password"}}
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	registerHandler(rec, req)
	if rec.Code != http.StatusBadRequest || !signupFirst(rec.Body.String()) {
		t.Errorf("failed sign up: %d, sign up not first", rec.Code)
	}
	allowRegistrations = false
	if body := get("/login?signup=1"); strings.Contains(body, `action="/register"`) {
		t.Error("registration closed: sign up form shown")
	}
}

// /api/me?reading=1 carries the reading marks /api/me/reading would send
// (the library grids' first look); plain /api/me doesn't.
func TestMeWithReading(t *testing.T) {
	setupTestAppDB(t)
	u, err := createUser("reader", "a long enough password", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := setStatus(u.ID, "book-1", "wanted", "manual"); err != nil {
		t.Fatal(err)
	}
	get := func(target string) map[string]json.RawMessage {
		t.Helper()
		rec := httptest.NewRecorder()
		meHandler(rec, asUser(httptest.NewRequest(http.MethodGet, target, nil), u))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", target, rec.Code, rec.Body)
		}
		var me map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
			t.Fatal(err)
		}
		return me
	}
	if _, ok := get("/api/me")["reading"]; ok {
		t.Error("plain /api/me sent the marks")
	}
	var marks readingMarks
	if err := json.Unmarshal(get("/api/me?reading=1")["reading"], &marks); err != nil {
		t.Fatal(err)
	}
	if marks.User != "reader" || len(marks.Wanted) != 1 || marks.Wanted[0] != "book-1" {
		t.Errorf("marks = %+v", marks)
	}
	rec := httptest.NewRecorder()
	readingHandler(rec, asUser(httptest.NewRequest(http.MethodGet, "/api/me/reading", nil), u))
	var alone readingMarks
	_ = json.Unmarshal(rec.Body.Bytes(), &alone)
	if a, b := mustJSON(t, marks), mustJSON(t, alone); a != b {
		t.Errorf("?reading=1 marks %s differ from /api/me/reading's %s", a, b)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Signed out, /api/me says whether guests may read here: where they can't, a
// reader that gets the 401 keeps what's read under the user last signed in
// (reading-sync.ts) instead of as a guest's.
func TestMeSaysGuestReading(t *testing.T) {
	defer func(v bool) { publicRead = v }(publicRead)
	for _, open := range []bool{false, true} {
		publicRead = open
		rec := httptest.NewRecorder()
		meHandler(rec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusUnauthorized || body["guest_reading"] != open {
			t.Fatalf("public-read %v: %d %v", open, rec.Code, body)
		}
	}
}

// The privacy notice and terms are public (GitHub and Google review them),
// and like the sign-in page say nothing of the library.
func TestAboutPagesPublicAndGeneric(t *testing.T) {
	setupTestAppDB(t)
	origTitle := SiteTitle
	SiteTitle = "Secret Stacks"
	defer func() { SiteTitle = origTitle }()
	for path, h := range map[string]http.HandlerFunc{
		"/about/privacy": aboutHandler("privacy", "Privacy notice"),
		"/about/terms":   aboutHandler("terms", "Terms of use"),
	} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("GET", path, nil))
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !isPublicPath(path) {
			t.Fatalf("%s: %d, public %v", path, rec.Code, isPublicPath(path))
		}
		for _, leak := range []string{"Secret Stacks", "CalibreFast", `href="/"`, "<script", "tb-nav"} {
			if strings.Contains(body, leak) {
				t.Errorf("%s contains %q", path, leak)
			}
		}
	}
}

func TestDescribeUserAgent(t *testing.T) {
	cases := []struct {
		ua   string
		want string
	}{
		{"", "Unknown device"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1", "Safari on iPhone"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36", "Chrome on macOS"},
		{"Mozilla/5.0 (X11; Linux x86_64; rv:125.0) Gecko/20100101 Firefox/125.0", "Firefox on Linux"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36 Edg/124.0.0.0", "Edge on Windows"},
		{"CustomClient/1.0", "Browser"},
	}
	for _, tc := range cases {
		if got := describeUserAgent(tc.ua); got != tc.want {
			t.Errorf("describeUserAgent(%q) = %q, want %q", tc.ua, got, tc.want)
		}
	}
}

func TestActiveSessionsManagement(t *testing.T) {
	setupTestAppDB(t)
	alice, err := createUser("alice", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := createUser("bob", "longenough-pw", false)
	if err != nil {
		t.Fatal(err)
	}

	makeSession := func(u *User, ua string) *http.Cookie {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		req.Header.Set("User-Agent", ua)
		if err := startSession(rec, req, u.ID); err != nil {
			t.Fatal(err)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookie {
				return c
			}
		}
		t.Fatal("missing session cookie")
		return nil
	}

	cMac := makeSession(alice, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/124.0 Safari/537.36")
	cPhone := makeSession(alice, "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) Version/17.0 Safari/604.1")
	cLinux := makeSession(alice, "Mozilla/5.0 (X11; Linux x86_64) Firefox/125.0")
	cBob := makeSession(bob, "Mozilla/5.0 (Windows NT 10.0) Edg/124.0")

	// Backdate cPhone's last_seen_at so userFromSession refreshes it when visited.
	oldTime := nowUnix() - sessionTouchInterval - 60
	if _, err := appDB.Exec(`UPDATE sessions SET last_seen_at = ? WHERE token_hash = ?`, oldTime, hashToken(cPhone.Value)); err != nil {
		t.Fatal(err)
	}
	phoneReq := httptest.NewRequest(http.MethodGet, "/account", nil)
	phoneReq.AddCookie(cPhone)
	if got := userFromSession(phoneReq); got == nil || got.ID != alice.ID {
		t.Fatalf("userFromSession(cPhone) = %+v", got)
	}
	var refreshed int64
	if err := appDB.QueryRow(`SELECT last_seen_at FROM sessions WHERE token_hash = ?`, hashToken(cPhone.Value)).Scan(&refreshed); err != nil {
		t.Fatal(err)
	}
	if refreshed <= oldTime {
		t.Errorf("last_seen_at not refreshed: got %d, old %d", refreshed, oldTime)
	}

	// Render /account as cMac: lists all 3 of alice's sessions, current first, never exposes token_hash.
	req := asUser(httptest.NewRequest(http.MethodGet, "/account", nil), alice)
	req.AddCookie(cMac)
	rec := httptest.NewRecorder()
	accountHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /account status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Active sessions", "Chrome on macOS", "Safari on iPhone", "Firefox on Linux", "This device", "Sign out other devices"} {
		if !strings.Contains(body, want) {
			t.Errorf("/account missing %q", want)
		}
	}
	if strings.Contains(body, hashToken(cMac.Value)) || strings.Contains(body, hashToken(cPhone.Value)) {
		t.Error("/account leaked session token hash")
	}

	// Find rowid of cPhone and cBob.
	var phoneID, bobID int64
	_ = appDB.QueryRow(`SELECT rowid FROM sessions WHERE token_hash = ?`, hashToken(cPhone.Value)).Scan(&phoneID)
	_ = appDB.QueryRow(`SELECT rowid FROM sessions WHERE token_hash = ?`, hashToken(cBob.Value)).Scan(&bobID)

	// Alice cannot revoke Bob's session.
	form := url.Values{"id": {strconv.FormatInt(bobID, 10)}}
	revBob := asUser(httptest.NewRequest(http.MethodPost, "/account/sessions/revoke", strings.NewReader(form.Encode())), alice)
	revBob.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	revBob.AddCookie(cMac)
	rec = httptest.NewRecorder()
	revokeSessionHandler(rec, revBob)
	bobCheck := httptest.NewRequest(http.MethodGet, "/account", nil)
	bobCheck.AddCookie(cBob)
	if userFromSession(bobCheck) == nil {
		t.Fatal("alice revoked bob's session")
	}

	// Alice revokes cPhone only: cPhone invalidated, cMac & cLinux remain valid.
	form = url.Values{"id": {strconv.FormatInt(phoneID, 10)}}
	revPhone := asUser(httptest.NewRequest(http.MethodPost, "/account/sessions/revoke", strings.NewReader(form.Encode())), alice)
	revPhone.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	revPhone.AddCookie(cMac)
	rec = httptest.NewRecorder()
	revokeSessionHandler(rec, revPhone)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("revoke single status = %d, want 303", rec.Code)
	}
	if userFromSession(phoneReq) != nil {
		t.Error("revoked cPhone session still valid")
	}
	linuxCheck := httptest.NewRequest(http.MethodGet, "/account", nil)
	linuxCheck.AddCookie(cLinux)
	if userFromSession(linuxCheck) == nil {
		t.Error("unrelated cLinux session was invalidated")
	}

	// Alice signs out all other devices: cLinux invalidated, cMac remains valid.
	form = url.Values{"scope": {"others"}}
	revOthers := asUser(httptest.NewRequest(http.MethodPost, "/account/sessions/revoke", strings.NewReader(form.Encode())), alice)
	revOthers.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	revOthers.AddCookie(cMac)
	rec = httptest.NewRecorder()
	revokeSessionHandler(rec, revOthers)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("revoke others status = %d, want 303", rec.Code)
	}
	if userFromSession(linuxCheck) != nil {
		t.Error("cLinux still valid after scope=others")
	}
	macCheck := httptest.NewRequest(http.MethodGet, "/account", nil)
	macCheck.AddCookie(cMac)
	if userFromSession(macCheck) == nil {
		t.Error("current cMac session invalidated by scope=others")
	}
}
