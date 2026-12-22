package main

// Signing in a TV (or any device where typing a password is a chore) from a
// phone or computer that is signed in already:
//
//  1. The TV opens /pair, which shows an 8-letter code.
//  2. On the phone, /link asks for the code, shows which device asked, and
//     from where, and approves it.
//  3. The TV's page notices and signs in, as whoever approved.
//
// Security:
//   - The code alone never signs anyone in. The TV holds a 256-bit secret in
//     an HttpOnly cookie, and only that secret collects the session.
//   - Codes last 10 minutes and work once: approving, refusing and signing in
//     are each decided under one lock.
//   - Approving takes a signed-in person typing the code in. /link never
//     reads one from its address, so nobody can send a link that approves
//     their own device in one tap; the page shows the device and its address
//     and says to approve only a screen you're looking at.
//   - The session that approved must still exist when the TV signs in, so
//     signing out, changing the password or disabling the account in between
//     cancels it.
//   - Wrong codes are limited per user, new ones per address and in all.
//   - Opening a page (GET) approves nothing and signs nobody in. /pair makes
//     a code, as /auth/{provider}/start does its state: nothing anyone else
//     can use.
//   - Codes and secrets are only in memory (a restart ends them) and are
//     never logged.

import (
	"crypto/rand"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

const (
	pairCookie   = "cf_pair"
	pairLifetime = 10 * time.Minute
	pairCodeLen  = 8
	// Consonants only: no letters or digits that look alike, and no words.
	pairAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
	// maxPairings: codes waiting at once, for everyone together.
	maxPairings = 1000
)

// tvUserAgent is in the Fire TV app's user agent (web/tv.ts, tvScript).
const tvUserAgent = "CalibreFastTV/"

type pairState string

const (
	pairWaiting  pairState = "waiting"
	pairApproved pairState = "approved"
	pairDenied   pairState = "denied"
	pairExpired  pairState = "expired" // or never existed
)

// pairing is one device waiting to be signed in.
type pairing struct {
	Code    string
	Device  string // describeUserAgent
	IP      string
	Next    string
	Created time.Time
	State   pairState
	// Who approved it, and with which session (its hash).
	UserID   int64
	Approver string
}

// pairStore keeps the pairings, by their secret's hash.
type pairStore struct {
	mu      sync.Mutex
	pending map[string]*pairing
	now     func() time.Time
}

func newPairStore() *pairStore {
	return &pairStore{pending: map[string]*pairing{}, now: time.Now}
}

var (
	pairings = newPairStore()
	// pairNewLimiter: new codes, by address. pairCodeLimiter: wrong codes, by user.
	pairNewLimiter  = &limiter{hits: map[string][]time.Time{}, max: 20, window: 15 * time.Minute, nowFunc: time.Now}
	pairCodeLimiter = &limiter{hits: map[string][]time.Time{}, max: 10, window: 15 * time.Minute, nowFunc: time.Now}
)

func newPairCode() string {
	b := make([]byte, pairCodeLen)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(pairAlphabet))))
		if err != nil {
			panic(err) // crypto/rand never fails on supported platforms
		}
		b[i] = pairAlphabet[n.Int64()]
	}
	return string(b)
}

// cleanPairCode is a typed code without its dash, spaces or case.
func cleanPairCode(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r
		}
		return -1
	}, strings.ToUpper(s))
}

// sweepLocked drops the pairings whose time is up.
func (s *pairStore) sweepLocked() {
	cut := s.now().Add(-pairLifetime)
	for k, p := range s.pending {
		if !p.Created.After(cut) {
			delete(s.pending, k)
		}
	}
}

// add starts a pairing and returns its secret; false when too many wait.
func (s *pairStore) add(p pairing) (secret string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	if len(s.pending) >= maxPairings {
		return "", false
	}
	p.Created, p.State = s.now(), pairWaiting
	for p.Code == "" || s.byCodeLocked(p.Code) != nil {
		p.Code = newPairCode()
	}
	secret = randomToken(32)
	s.pending[hashToken(secret)] = &p
	return secret, true
}

func (s *pairStore) byCodeLocked(code string) *pairing {
	for _, p := range s.pending {
		if p.Code == code {
			return p
		}
	}
	return nil
}

// get is a copy of the pairing with this secret.
func (s *pairStore) get(secret string) (pairing, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	p := s.pending[hashToken(secret)]
	if secret == "" || p == nil {
		return pairing{State: pairExpired}, false
	}
	return *p, true
}

// waiting is a copy of the pairing with this code, if nobody has answered it.
func (s *pairStore) waiting(code string) (pairing, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	p := s.byCodeLocked(code)
	if p == nil || p.State != pairWaiting {
		return pairing{}, false
	}
	return *p, true
}

// answer approves or refuses the pairing with this code, once.
func (s *pairStore) answer(code string, approve bool, userID int64, session string) (pairing, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	p := s.byCodeLocked(code)
	if p == nil || p.State != pairWaiting {
		return pairing{}, false
	}
	p.State = pairDenied
	if approve {
		p.State, p.UserID, p.Approver = pairApproved, userID, session
	}
	return *p, true
}

// take removes and returns an approved pairing (single use).
func (s *pairStore) take(secret string) (pairing, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	key := hashToken(secret)
	p := s.pending[key]
	if secret == "" || p == nil || p.State != pairApproved {
		return pairing{}, false
	}
	delete(s.pending, key)
	return *p, true
}

// ---------------------------------------------------------------------------
// The TV: /pair
// ---------------------------------------------------------------------------

// PairPageData is pair.html (the TV) and pair-approve.html (/link).
type PairPageData struct {
	Error string
	// The TV's page.
	Code    string // in two halves, "BCDF-GHJK"
	Address string // where to type it
	State   pairState
	Next    string
	// /link.
	Title    string
	Username string
	Device   string
	IP       string
	YourIP   string
	Done     pairState // approved or denied: said, nothing more to do
}

func renderPairPage(w http.ResponseWriter, name string, data PairPageData, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.WriteHeader(status)
	logErr(templates.ExecuteTemplate(w, name, data), "render "+name)
}

func pairSecret(r *http.Request) string {
	c, err := r.Cookie(pairCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

func setPairCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: pairCookie, Value: value, Path: "/pair", MaxAge: maxAge,
		HttpOnly: true, Secure: secureCookies(r), SameSite: http.SameSiteStrictMode})
}

func dashed(code string) string {
	if len(code) != pairCodeLen {
		return code
	}
	return code[:pairCodeLen/2] + "-" + code[pairCodeLen/2:]
}

// pairPage: GET /pair[?next=/path] shows this device's code, making one if it
// has none. ?ended=denied or expired says so, with a link to a new code.
func pairPage(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	if currentUser(r) != nil {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	data := PairPageData{Next: next}
	if ended := pairState(r.URL.Query().Get("ended")); ended == pairDenied || ended == pairExpired {
		data.State = ended
		setPairCookie(w, r, "", -1)
		renderPairPage(w, "pair.html", data, http.StatusOK)
		return
	}
	p, ok := pairings.get(pairSecret(r))
	if !ok || p.State == pairDenied {
		if !pairNewLimiter.allow(clientIP(r)) {
			data.Error = "Too many codes. Try again in a few minutes."
			renderPairPage(w, "pair.html", data, http.StatusTooManyRequests)
			return
		}
		secret, added := pairings.add(pairing{Device: describeUserAgent(r.UserAgent()), IP: clientIP(r), Next: next})
		if !added {
			data.Error = "Too many devices are signing in. Try again in a few minutes."
			renderPairPage(w, "pair.html", data, http.StatusServiceUnavailable)
			return
		}
		setPairCookie(w, r, secret, int(pairLifetime.Seconds()))
		p, _ = pairings.get(secret)
	}
	data.Code, data.State, data.Next = dashed(p.Code), p.State, p.Next
	data.Address = strings.TrimPrefix(baseURL(r), "https://") + "/link"
	renderPairPage(w, "pair.html", data, http.StatusOK)
}

// pairStatusHandler: GET /pair/status, whether this device's code was
// answered. It changes nothing.
func pairStatusHandler(w http.ResponseWriter, r *http.Request) {
	p, _ := pairings.get(pairSecret(r))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"state": p.State})
}

// pairFinishHandler: POST /pair/finish signs in an approved device.
func pairFinishHandler(w http.ResponseWriter, r *http.Request) {
	again := func() { http.Redirect(w, r, "/pair?ended=expired", http.StatusSeeOther) }
	p, ok := pairings.take(pairSecret(r))
	if !ok {
		again()
		return
	}
	setPairCookie(w, r, "", -1)
	// Signed out, or their password changed, since they approved it?
	var userID int64
	if err := appDB.QueryRow(`SELECT user_id FROM sessions WHERE token_hash = ? AND expires_at > ?`, p.Approver, nowUnix()).Scan(&userID); err != nil || userID != p.UserID {
		again()
		return
	}
	u, err := getUserByID(userID)
	if err != nil || u.Locked() {
		again()
		return
	}
	if err := startSession(w, r, u.ID); err != nil {
		slog.ErrorContext(r.Context(), "start session", "err", logsafe.Text(err))
		http.Error(w, "could not sign in", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "device signed in with a code", "user", logsafe.Text(u.Username), "device", logsafe.Text(p.Device), "ip", logsafe.Text(clientIP(r)))
	http.Redirect(w, r, p.Next, http.StatusSeeOther)
}

// ---------------------------------------------------------------------------
// The phone or computer: /link
// ---------------------------------------------------------------------------

// pairLinkHandler: GET /link asks for the code; POST shows the device it
// belongs to, and with answer=approve or deny, answers it.
func pairLinkHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	data := PairPageData{Title: SiteTitle, Username: u.Username, YourIP: clientIP(r)}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		renderPairPage(w, "pair-approve.html", data, http.StatusOK)
		return
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	key := itoa(u.ID)
	if pairCodeLimiter.full(key) {
		data.Error = "Too many wrong codes. Try again in a few minutes."
		renderPairPage(w, "pair-approve.html", data, http.StatusTooManyRequests)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	code, answer := cleanPairCode(r.PostFormValue("code")), r.PostFormValue("answer")
	var p pairing
	var ok bool
	switch answer {
	case "approve", "deny":
		p, ok = pairings.answer(code, answer == "approve", u.ID, currentSessionHash(r))
		data.Done = p.State
	default:
		p, ok = pairings.waiting(code)
		data.Code = dashed(p.Code)
	}
	if !ok {
		pairCodeLimiter.allow(key)
		data.Code, data.Done = "", ""
		data.Error = "No device is showing that code. Codes last 10 minutes: check the one on its screen now."
		renderPairPage(w, "pair-approve.html", data, http.StatusNotFound)
		return
	}
	data.Device, data.IP = p.Device, p.IP
	if data.Done != "" {
		slog.InfoContext(r.Context(), "sign-in code answered", "answer", logsafe.Text(string(data.Done)), "user", logsafe.Text(u.Username), "device", logsafe.Text(p.Device), "device_ip", logsafe.Text(p.IP), "ip", logsafe.Text(clientIP(r)))
	}
	renderPairPage(w, "pair-approve.html", data, http.StatusOK)
}

// onTVApp: the request comes from the Fire TV app, which signs in with a
// code unless its password form was asked for (?form=1).
func onTVApp(r *http.Request) bool { return strings.Contains(r.UserAgent(), tvUserAgent) }

func pairURL(next string) string { return "/pair?next=" + url.QueryEscape(next) }
