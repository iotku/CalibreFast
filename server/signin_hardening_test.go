package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// freshSignInLimits: empty limiters for the test, the old ones back after it.
func freshSignInLimits(t *testing.T) {
	t.Helper()
	login, confirm, once := loginLimiter, confirmLimiter, signInLogOnce
	fresh := func(l *limiter) *limiter {
		return &limiter{hits: map[string][]time.Time{}, max: l.max, window: l.window, nowFunc: time.Now}
	}
	loginLimiter, confirmLimiter, signInLogOnce = fresh(login), fresh(confirm), fresh(once)
	t.Cleanup(func() { loginLimiter, confirmLimiter, signInLogOnce = login, confirm, once })
}

func freshCSPLog(t *testing.T) {
	t.Helper()
	old := cspSeen
	cspSeen = &cspLog{now: time.Now}
	t.Cleanup(func() { cspSeen = old })
}

func postForm(h http.HandlerFunc, u *User, ip, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = ip + ":1234"
	if u != nil {
		req = asUser(req, u)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// A link stops working when its maker is no longer an admin who can sign in,
// and doesn't come back when they are one again.
func TestLinksEndWithTheirMakersAdmin(t *testing.T) {
	for name, c := range map[string]struct {
		lose, regain func(t *testing.T, mux http.Handler, boss, maker *User)
	}{
		"demoted": {
			patchUser(`{"is_admin":false}`), patchUser(`{"is_admin":true}`),
		},
		"disabled": {
			patchUser(`{"disabled":true}`), patchUser(`{"disabled":false}`),
		},
		"deleted their account": {
			func(t *testing.T, _ http.Handler, _, maker *User) {
				if _, _, err := markAccountDeleted(maker.ID); err != nil {
					t.Fatal(err)
				}
			},
			func(t *testing.T, _ http.Handler, _, maker *User) {
				mustExec(t, appDB, `UPDATE users SET deleted_at = NULL WHERE id = ?`, maker.ID)
			},
		},
		"purged": {
			func(t *testing.T, _ http.Handler, _, maker *User) {
				if err := purgeUser(maker); err != nil {
					t.Fatal(err)
				}
			}, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			setupTestAppDB(t)
			boss, _ := createUser("boss", "longenough-pw", true)
			maker, _ := createUser("maker", "longenough-pw", true)
			_, mux := linksApp(t)
			mux.HandleFunc("PATCH /api/admin/users/{id}", requireAdminUser(adminUpdateUser))
			invite := newLink(t, mux, maker, `{"kind":"invite","is_admin":true,"expires":"7d"}`)[3:]
			signIn := newLink(t, mux, maker, `{"kind":"login","user_id":`+itoa(boss.ID)+`}`)[3:]
			others := newLink(t, mux, boss, `{"kind":"invite"}`)[3:]

			dead := func(when string) {
				t.Helper()
				for _, token := range []string{invite, signIn} {
					if _, err := lookupLink(token); err == nil {
						t.Errorf("%s: the link is still shown as valid", when)
					}
					if claimLink(token) {
						t.Errorf("%s: the link could be used", when)
					}
				}
			}
			c.lose(t, mux, boss, maker)
			dead("after")
			if c.regain != nil {
				c.regain(t, mux, boss, maker)
				dead("made an admin again")
			}
			if _, err := lookupLink(others); err != nil {
				t.Error("another admin's link stopped working")
			}
		})
	}
}

func patchUser(body string) func(*testing.T, http.Handler, *User, *User) {
	return func(t *testing.T, mux http.Handler, boss, maker *User) {
		t.Helper()
		if rec := call(t, mux, boss, "PATCH", "/api/admin/users/"+itoa(maker.ID), body); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

// linkUsable alone refuses a link, however the maker stopped being an admin.
func TestLinkRefusedWithoutBeingDropped(t *testing.T) {
	setupTestAppDB(t)
	maker, _ := createUser("maker", "longenough-pw", true)
	_, mux := linksApp(t)
	token := newLink(t, mux, maker, `{"kind":"invite"}`)[3:]
	mustExec(t, appDB, `UPDATE users SET is_admin = 0 WHERE id = ?`, maker.ID)
	if _, err := lookupLink(token); err == nil || claimLink(token) {
		t.Error("a link by someone who isn't an admin works")
	}
}

// Confirming the current password is limited, over changing the password and
// deleting the account together, and not by failed sign-ins from elsewhere.
func TestCurrentPasswordGuessesAreLimited(t *testing.T) {
	setupTestAppDB(t)
	freshSignInLimits(t)
	logs := captureLog(t)
	u, _ := createUser("carol", "longenough-pw", false)
	for i := 0; i < 15; i++ {
		postForm(loginHandler, nil, fmt.Sprintf("198.51.100.%d", i), "/login", url.Values{"username": {"carol"}, "password": {"nope"}})
	}
	change := func(current string) int {
		return postForm(accountHandler, u, "192.0.2.1", "/account", url.Values{"current": {current}, "password": {"another-long-pw"}, "password2": {"another-long-pw"}}).Code
	}
	for i := 0; i < confirmLimiter.max-1; i++ {
		if c := change("guess"); c != http.StatusBadRequest {
			t.Fatalf("guess %d: %d", i, c)
		}
	}
	del := url.Values{"current": {"guess"}, "confirm_username": {"carol"}}
	if c := postForm(deleteOwnAccountHandler, u, "192.0.2.1", "/account/delete", del).Code; c != http.StatusBadRequest {
		t.Fatalf("delete with a wrong password: %d", c)
	}
	if c := change("longenough-pw"); c != http.StatusTooManyRequests {
		t.Errorf("past the limit: %d", c)
	}
	if _, err := authenticate("carol", "longenough-pw"); err != nil {
		t.Error("the password was changed past the limit")
	}
	if n := strings.Count(logs.String(), "wrong current password"); n != confirmLimiter.max {
		t.Errorf("%d wrong passwords logged, want %d", n, confirmLimiter.max)
	}
}

func TestFailedSignInsAreLogged(t *testing.T) {
	setupTestAppDB(t)
	freshSignInLimits(t)
	logs := captureLog(t)
	_, _ = createUser("Carol", "longenough-pw", false)
	login := func(ip, name, pw string) int {
		return postForm(loginHandler, nil, ip, "/login", url.Values{"username": {name}, "password": {pw}}).Code
	}
	login("192.0.2.1", "carol", "wrong-secret")
	login("192.0.2.1", "typed-my-password", "x")
	out := logs.String()
	if strings.Count(out, "sign-in failed") != 2 || !strings.Contains(out, "Carol") || !strings.Contains(out, "192.0.2.1") {
		t.Errorf("log:\n%s", out)
	}
	for _, secret := range []string{"wrong-secret", "typed-my-password"} {
		if strings.Contains(out, secret) {
			t.Errorf("%q is in the log:\n%s", secret, out)
		}
	}

	// A space around the name isn't a fresh count, and refusals past the
	// limit are one line however many there are.
	logs.Reset()
	refused := 0
	for i := 0; i < 30; i++ {
		if login(fmt.Sprintf("198.51.100.%d", i), "carol"+strings.Repeat(" ", i), "x") == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused != 21 { // one of the 10 was used above
		t.Errorf("%d refused, want 21", refused)
	}
	if n := strings.Count(logs.String(), "too many sign-in attempts"); n != 1 {
		t.Errorf("refusals logged %d times, want 1", n)
	}
}

// A device retrying a stale key is one line, and the key isn't in it.
func TestFailedDeviceSignInsAreLogged(t *testing.T) {
	setupTestAppDB(t)
	freshSignInLimits(t)
	logs := captureLog(t)
	_, _ = createUser("carol", "longenough-pw", false)
	kosyncH := kosyncAuth(func(http.ResponseWriter, *http.Request, *User) { t.Error("let in") })
	opdsH := requireOPDS(func(http.ResponseWriter, *http.Request, *User) { t.Error("let in") })
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest("GET", "/kosync/users/auth", nil)
		req.RemoteAddr = "203.0.113.7:1"
		req.Header.Set("x-auth-user", "carol")
		req.Header.Set("x-auth-key", "stale-kosync-key")
		kosyncH(httptest.NewRecorder(), req)
		req = httptest.NewRequest("GET", "/opds", nil)
		req.RemoteAddr = "203.0.113.7:1"
		req.SetBasicAuth("carol", "stale-opds-key")
		opdsH(httptest.NewRecorder(), req)
	}
	out := logs.String()
	if n := strings.Count(out, "sign-in failed"); n != 2 {
		t.Errorf("logged %d times, want 2 (one per key):\n%s", n, out)
	}
	if strings.Contains(out, "stale-") {
		t.Errorf("a key is in the log:\n%s", out)
	}
}

// One user's reports can't keep another's out of the log, and the counts
// start again after the window.
func TestCSPReportShares(t *testing.T) {
	now := time.Now()
	l := &cspLog{now: func() time.Time { return now }}
	count := func(user int64, n int) (logged int) {
		for i := 0; i < n; i++ {
			if ok, _ := l.add(user, fmt.Sprint(user, "-", i)); ok {
				logged++
			}
		}
		return logged
	}
	if n := count(1, 1000); n != cspReportMaxUser {
		t.Errorf("one user: %d logged, want %d", n, cspReportMaxUser)
	}
	if n := count(2, 1); n != 1 {
		t.Error("another user's report wasn't logged")
	}
	total := cspReportMaxUser + 1
	for u := int64(3); u < 30; u++ {
		total += count(u, 1000)
	}
	if total != cspReportMaxSeen {
		t.Errorf("%d logged in all, want %d", total, cspReportMaxSeen)
	}
	now = now.Add(cspReportWindow)
	if n := count(1, 1); n != 1 {
		t.Error("still quiet after the window")
	}
}
