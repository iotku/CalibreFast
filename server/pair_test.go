package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// pairApp serves signing in with a code, with empty limits and codes.
func pairApp(t *testing.T) *httptest.Server {
	t.Helper()
	setupTestAppDB(t)
	freshSignInLimits(t)
	store, byAddr, byUser := pairings, pairNewLimiter, pairCodeLimiter
	pairings = newPairStore()
	pairNewLimiter = &limiter{hits: map[string][]time.Time{}, max: byAddr.max, window: byAddr.window, nowFunc: time.Now}
	pairCodeLimiter = &limiter{hits: map[string][]time.Time{}, max: byUser.max, window: byUser.window, nowFunc: time.Now}
	t.Cleanup(func() { pairings, pairNewLimiter, pairCodeLimiter = store, byAddr, byUser })
	mux := http.NewServeMux()
	mux.HandleFunc("GET /pair", pairPage)
	mux.HandleFunc("GET /pair/status", pairStatusHandler)
	mux.HandleFunc("POST /pair/finish", pairFinishHandler)
	mux.HandleFunc("/link", requireUser(pairLinkHandler))
	mux.HandleFunc("/login", loginHandler)
	mux.HandleFunc("POST /logout", logoutHandler)
	mux.HandleFunc("GET /api/me", meHandler)
	srv := httptest.NewServer(csrfProtect(withAuth(mux)))
	t.Cleanup(srv.Close)
	return srv
}

func fetchPage(t *testing.T, c *http.Client, method, u string, form url.Values) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, u, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var pairCodeRe = regexp.MustCompile(`id="pair-code">([A-Z]{4}-[A-Z]{4})<`)

func tvCode(t *testing.T, tv *http.Client, base, query string) string {
	t.Helper()
	resp, body := fetchPage(t, tv, "GET", base+"/pair"+query, nil)
	m := pairCodeRe.FindStringSubmatch(body)
	if resp.StatusCode != http.StatusOK || m == nil {
		t.Fatalf("no code: %d\n%s", resp.StatusCode, body)
	}
	return m[1]
}

func pairStatus(t *testing.T, tv *http.Client, base string) string {
	t.Helper()
	_, body := fetchPage(t, tv, "GET", base+"/pair/status", nil)
	return strings.TrimSpace(body)
}

// signedIn is a browser signed in as a new user.
func signedIn(t *testing.T, base, name string) *http.Client {
	t.Helper()
	if _, err := createUser(name, "longenough-pw", false); err != nil {
		t.Fatal(err)
	}
	c := browser()
	if resp, _ := fetchPage(t, c, "POST", base+"/login", url.Values{"username": {name}, "password": {"longenough-pw"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign in: %d", resp.StatusCode)
	}
	return c
}

func answerCode(t *testing.T, c *http.Client, base, code, answer string) (int, string) {
	t.Helper()
	resp, body := fetchPage(t, c, "POST", base+"/link", url.Values{"code": {code}, "answer": {answer}})
	return resp.StatusCode, body
}

func finish(t *testing.T, tv *http.Client, base string) string {
	t.Helper()
	resp, _ := fetchPage(t, tv, "POST", base+"/pair/finish", url.Values{})
	return resp.Header.Get("Location")
}

func TestPairSignsInTheTV(t *testing.T) {
	srv := pairApp(t)
	phone, tv := signedIn(t, srv.URL, "sam"), browser()

	code := tvCode(t, tv, srv.URL, "?next=%2Fbooks")
	if again := tvCode(t, tv, srv.URL, ""); again != code {
		t.Errorf("a reload changed the code: %s, then %s", code, again)
	}
	if s := pairStatus(t, tv, srv.URL); s != `{"state":"waiting"}` {
		t.Errorf("status: %s", s)
	}
	if loc := finish(t, tv, srv.URL); loc != "/pair?ended=expired" || whoAmI(t, tv, srv.URL) != "" {
		t.Fatalf("signed in before it was approved: %q", loc)
	}

	// Looking the code up (typed small, with spaces) shows the device and approves nothing.
	status, body := answerCode(t, phone, srv.URL, " "+strings.ToLower(strings.Replace(code, "-", " ", 1)), "")
	if status != http.StatusOK || !strings.Contains(body, code) || !strings.Contains(body, "127.0.0.1") {
		t.Fatalf("look up: %d\n%s", status, body)
	}
	if s := pairStatus(t, tv, srv.URL); s != `{"state":"waiting"}` {
		t.Errorf("looking it up changed it: %s", s)
	}
	if status, _ := answerCode(t, phone, srv.URL, code, "approve"); status != http.StatusOK {
		t.Fatalf("approve: %d", status)
	}
	if s := pairStatus(t, tv, srv.URL); s != `{"state":"approved"}` {
		t.Errorf("status: %s", s)
	}

	// The code without the TV's cookie is worth nothing.
	other := browser()
	if finish(t, other, srv.URL); whoAmI(t, other, srv.URL) != "" {
		t.Fatal("signed in without the secret")
	}
	if loc := finish(t, tv, srv.URL); loc != "/books" || whoAmI(t, tv, srv.URL) != "sam" {
		t.Fatalf("finish: %q as %q", loc, whoAmI(t, tv, srv.URL))
	}
	// Once only.
	if status, _ := answerCode(t, phone, srv.URL, code, "approve"); status != http.StatusNotFound {
		t.Errorf("the code still works: %d", status)
	}
}

// One approval makes one session, however many requests ask at once.
func TestPairClaimedOnce(t *testing.T) {
	srv := pairApp(t)
	phone, tv := signedIn(t, srv.URL, "sam"), browser()
	answerCode(t, phone, srv.URL, tvCode(t, tv, srv.URL, ""), "approve")
	u, _ := url.Parse(srv.URL + "/pair")
	cookies := tv.Jar.Cookies(u)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			req, _ := http.NewRequest("POST", srv.URL+"/pair/finish", nil)
			for _, c := range cookies {
				req.AddCookie(c)
			}
			if resp, err := browser().Do(req); err == nil {
				resp.Body.Close()
			}
		})
	}
	wg.Wait()
	var n int
	if err := appDB.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 2 { // the phone's, and one
		t.Errorf("%d sessions, %v", n, err)
	}
}

func TestPairRefused(t *testing.T) {
	srv := pairApp(t)
	phone, tv := signedIn(t, srv.URL, "sam"), browser()
	code := tvCode(t, tv, srv.URL, "")
	answerCode(t, phone, srv.URL, code, "deny")
	if s := pairStatus(t, tv, srv.URL); s != `{"state":"denied"}` {
		t.Errorf("status: %s", s)
	}
	if status, _ := answerCode(t, phone, srv.URL, code, "approve"); status != http.StatusNotFound {
		t.Errorf("approved after refusing: %d", status)
	}
	if finish(t, tv, srv.URL); whoAmI(t, tv, srv.URL) != "" {
		t.Fatal("signed in after a refusal")
	}
	if tvCode(t, tv, srv.URL, "") == code {
		t.Error("a refused code came back")
	}
}

func TestPairExpires(t *testing.T) {
	srv := pairApp(t)
	phone, tv := signedIn(t, srv.URL, "sam"), browser()
	now := time.Now()
	pairings.now = func() time.Time { return now }
	code := tvCode(t, tv, srv.URL, "")
	now = now.Add(pairLifetime)
	if status, _ := answerCode(t, phone, srv.URL, code, "approve"); status != http.StatusNotFound {
		t.Errorf("an old code was approved: %d", status)
	}
	// Approved in time, collected too late.
	code = tvCode(t, tv, srv.URL, "")
	answerCode(t, phone, srv.URL, code, "approve")
	now = now.Add(pairLifetime)
	if s := pairStatus(t, tv, srv.URL); s != `{"state":"expired"}` {
		t.Errorf("status: %s", s)
	}
	if finish(t, tv, srv.URL); whoAmI(t, tv, srv.URL) != "" {
		t.Fatal("signed in with an old approval")
	}
}

// What ends the approver's session, or locks their account, also ends an
// approval nobody has collected.
func TestPairEndsWithTheApproversSession(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, base string, phone *http.Client){
		"signed out": func(t *testing.T, base string, phone *http.Client) {
			fetchPage(t, phone, "POST", base+"/logout", url.Values{})
		},
		"disabled": func(t *testing.T, _ string, _ *http.Client) {
			if _, err := appDB.Exec(`UPDATE users SET disabled = 1`); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := pairApp(t)
			phone, tv := signedIn(t, srv.URL, "sam"), browser()
			answerCode(t, phone, srv.URL, tvCode(t, tv, srv.URL, ""), "approve")
			end(t, srv.URL, phone)
			finish(t, tv, srv.URL)
			var n int
			_ = appDB.QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_agent LIKE 'Go-http%'`).Scan(&n)
			if name == "disabled" {
				n-- // the phone's row
			}
			if n != 0 {
				t.Errorf("%d new sessions", n)
			}
		})
	}
}

func TestPairNeedsSigningInAndPost(t *testing.T) {
	srv := pairApp(t)
	phone, tv := signedIn(t, srv.URL, "sam"), browser()
	code := tvCode(t, tv, srv.URL, "")
	if status, _ := answerCode(t, browser(), srv.URL, code, "approve"); status != http.StatusUnauthorized {
		t.Errorf("approved signed out: %d", status)
	}
	// An address can neither approve a code nor fill one in.
	_, body := fetchPage(t, phone, "GET", srv.URL+"/link?code="+code+"&answer=approve", nil)
	if strings.Contains(body, code) {
		t.Error("/link takes a code from its address")
	}
	// Nor can a form post with the answer in its address.
	fetchPage(t, phone, "POST", srv.URL+"/link?code="+code+"&answer=approve", url.Values{})
	if s := pairStatus(t, tv, srv.URL); s != `{"state":"waiting"}` {
		t.Errorf("status: %s", s)
	}
	if resp, _ := fetchPage(t, tv, "GET", srv.URL+"/pair/finish", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /pair/finish: %d", resp.StatusCode)
	}
	// Another site's form.
	req, _ := http.NewRequest("POST", srv.URL+"/link", strings.NewReader(url.Values{"code": {code}, "answer": {"approve"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := phone.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site approval: %d", resp.StatusCode)
	}
}

func TestPairLimits(t *testing.T) {
	srv := pairApp(t)
	phone, tv := signedIn(t, srv.URL, "sam"), browser()
	code := tvCode(t, tv, srv.URL, "")
	for i := range pairCodeLimiter.max {
		if status, _ := answerCode(t, phone, srv.URL, "BBBB-BBBB", "approve"); status != http.StatusNotFound {
			t.Fatalf("wrong code %d: %d", i, status)
		}
	}
	if status, _ := answerCode(t, phone, srv.URL, code, "approve"); status != http.StatusTooManyRequests {
		t.Errorf("after too many wrong codes: %d", status)
	}
	for range pairNewLimiter.max - 1 { // the TV's was the first
		tvCode(t, browser(), srv.URL, "")
	}
	if resp, _ := fetchPage(t, browser(), "GET", srv.URL+"/pair", nil); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("one code too many: %d", resp.StatusCode)
	}

	s := newPairStore()
	for range maxPairings {
		if _, ok := s.add(pairing{}); !ok {
			t.Fatal("refused early")
		}
	}
	if _, ok := s.add(pairing{}); ok {
		t.Error("no limit on the codes waiting")
	}
}

// The TV's page is a signed-out one: it says nothing about the app, and its
// cookie can't be read by scripts or sent from other sites.
func TestPairPageRevealsNothing(t *testing.T) {
	srv := pairApp(t)
	orig := SiteTitle
	SiteTitle = "Secret Stacks"
	t.Cleanup(func() { SiteTitle = orig })
	resp, body := fetchPage(t, browser(), "GET", srv.URL+"/pair?next=%2F%2Fevil.example", nil)
	for _, leak := range []string{"Secret Stacks", "CalibreFast", "evil.example", "/authors", "/search", "style-", "<script src"} {
		if strings.Contains(body, leak) {
			t.Errorf("the page contains %q", leak)
		}
	}
	c := resp.Cookies()
	if len(c) != 1 || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode || c[0].Path != "/pair" || len(c[0].Value) < 43 {
		t.Errorf("cookie: %+v", c)
	}
	if strings.Contains(body, c[0].Value) {
		t.Error("the page shows its secret")
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control: %q", cc)
	}
	for _, p := range []string{"/pair", "/pair/status", "/pair/finish"} {
		if !isPublicPath(p) {
			t.Errorf("%s needs signing in", p)
		}
	}
	if isPublicPath("/link") || isPublicPath("/pair/x") {
		t.Error("more is public than pairing needs")
	}
}

// The Fire TV app goes to a code first; its password form is still there.
func TestPairFirstOnTheTVApp(t *testing.T) {
	setupTestAppDB(t)
	get := func(path, ua string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("User-Agent", ua)
		rec := httptest.NewRecorder()
		loginHandler(rec, req)
		return rec
	}
	const tv = "Mozilla/5.0 (Linux; Android 11; AFTX) AppleWebKit/537.36 Chrome/150.0 Mobile Safari/537.36 CalibreFastTV/1"
	if rec := get("/login?next=%2Fbooks", tv); rec.Header().Get("Location") != "/pair?next=%2Fbooks" {
		t.Errorf("TV: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get("/login?form=1", tv); rec.Code != http.StatusOK {
		t.Errorf("TV, password form: %d", rec.Code)
	}
	if rec := get("/login", "Mozilla/5.0 Firefox/140.0"); rec.Code != http.StatusOK {
		t.Errorf("browser: %d", rec.Code)
	}
	if d := describeUserAgent(tv); d != "CalibreFast on Fire TV" {
		t.Errorf("device: %q", d)
	}
}
