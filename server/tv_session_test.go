package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const tvUA = "Mozilla/5.0 (Linux; Android 11; wv) AppleWebKit/537.36 Chrome/150.0.0.0 Safari/537.36 CalibreFastTV/1.1"

// An admin's TV is a reader's: anyone in the room holds the remote. It's the
// server that says so, not the page, and the session stays a TV's even if a
// request doesn't name the app.
func TestTVSessionHasNoAdminPowers(t *testing.T) {
	setupTestAppDB(t)
	freshSignInLimits(t)
	orig := allowWrites
	allowWrites = true
	t.Cleanup(func() { allowWrites = orig })
	mux := http.NewServeMux()
	withMux(mux, func() {
		http.HandleFunc("/", indexHandler)
		registerAuthRoutes()
		registerLibraryRepairRoutes()
		registerBulkEditRoutes()
		registerImportRoutes()
		registerRecycleRoutes()
	})
	srv := httptest.NewServer(csrfProtect(withAuth(mux)))
	t.Cleanup(srv.Close)
	boss, err := createUser("boss", "longenough-pw", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`UPDATE users SET is_editor = 1 WHERE id = ?`, boss.ID); err != nil {
		t.Fatal(err)
	}

	do := func(cookie *http.Cookie, ua, accept, method, path string, form url.Values) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", accept)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	signIn := func(ua string) *http.Cookie {
		t.Helper()
		resp := do(nil, ua, "text/html", "POST", "/login", url.Values{"username": {"boss"}, "password": {"longenough-pw"}})
		for _, c := range resp.Cookies() {
			if c.Name == sessionCookie {
				return c
			}
		}
		t.Fatalf("not signed in: %d", resp.StatusCode)
		return nil
	}
	const desktop = "Mozilla/5.0 (Macintosh) Firefox/140.0"
	tv, computer := signIn(tvUA), signIn(desktop)

	adminOnly := []string{"/admin/users", "/api/admin/links", "/library/edit", "/recycle-bin", "/import", "/admin/repairs"}
	for _, p := range adminOnly {
		if code := do(computer, desktop, "*/*", "GET", p, nil).StatusCode; code == http.StatusNotFound {
			t.Errorf("GET %s on a computer: 404, so this test proves nothing", p)
		}
		for name, c := range map[string]struct {
			cookie *http.Cookie
			ua     string
		}{"the TV": {tv, tvUA}, "the TV's session elsewhere": {tv, desktop}, "a computer's session in the app": {computer, tvUA}} {
			if code := do(c.cookie, c.ua, "*/*", "GET", p, nil).StatusCode; code != http.StatusNotFound {
				t.Errorf("GET %s from %s: %d, want 404", p, name, code)
			}
		}
	}

	refused := []struct{ method, path string }{
		{"POST", "/account"}, {"POST", "/account/delete"}, {"POST", "/account/sessions/revoke"},
		{"POST", "/account/sync-key"}, {"POST", "/account/hardcover"}, {"POST", "/api/me/account-import"},
		{"POST", "/auth/github/unlink"}, {"GET", "/auth/github/start"}, {"GET", "/me/sync"}, {"GET", "/link"}, {"POST", "/link"},
	}
	form := url.Values{"confirm_username": {"boss"}, "current": {"longenough-pw"}, "password": {"another-long-pw"}, "password2": {"another-long-pw"}, "scope": {"others"}}
	for _, rt := range refused {
		if code := do(tv, tvUA, "*/*", rt.method, rt.path, form).StatusCode; code != http.StatusForbidden {
			t.Errorf("%s %s from the TV: %d, want 403", rt.method, rt.path, code)
		}
		if loc := do(tv, tvUA, "text/html", rt.method, rt.path, form).Header.Get("Location"); !strings.HasPrefix(loc, "/account?error=") {
			t.Errorf("%s %s from the TV leads to %q", rt.method, rt.path, loc)
		}
	}
	if u, err := authenticate("boss", "longenough-pw"); err != nil || !u.IsAdmin || u.Locked() {
		t.Errorf("the account changed: %+v, %v", u, err)
	}
	if code := do(computer, desktop, "*/*", "GET", "/admin/users", nil).StatusCode; code != http.StatusOK {
		t.Errorf("the computer lost its session or its powers: %d", code)
	}
	if code := do(tv, tvUA, "text/html", "GET", "/account", nil).StatusCode; code != http.StatusOK {
		t.Errorf("the TV's own account page: %d", code)
	}
}
