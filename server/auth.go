package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/iotku/CalibreFast/internal/hardcoversync"
	"github.com/iotku/CalibreFast/pkg/logsafe"
	"golang.org/x/crypto/bcrypt"
)

// ---------------------------------------------------------------------------
// Configuration (set from flags in main)
// ---------------------------------------------------------------------------

var (
	dataDir            string // -datadir: where calibrefast.db lives
	publicCatalog      bool   // -public: anonymous visitors may browse the catalog
	publicRead         bool   // -public-read: anonymous visitors may also read/download (implies -public)
	allowRegistrations bool   // -allow-registrations: anyone may create an account from the web
	publicURL          string // -public-url: external base URL (OAuth redirects, Secure cookies)
	// passwordsDisabled: -disable-passwords. Nobody signs in with a password
	// (stored hashes are kept, so turning it off again restores them): only
	// GitHub/Google, or a one-time link from an admin. Accounts can't be
	// made or changed to have one while it's on.
	passwordsDisabled bool
)

const (
	sessionCookie        = "cf_session"
	sessionLifetime      = 30 * 24 * time.Hour
	sessionTouchInterval = 5 * 60 // seconds between last_seen_at updates per session
	maxUserAgentLen      = 256
	minPasswordLen       = 10
)

// bcryptCost is a var only so tests can lower it (bcrypt_test.go): at 12,
// hashing a password for each test's users was 90% of the test run.
var bcryptCost = 12

// ---------------------------------------------------------------------------
// Users
// ---------------------------------------------------------------------------

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	IsAdmin  bool   `json:"is_admin"`
	// IsEditor: may edit the library (when the server allows writes), but
	// only in ways an admin can undo (editlog.go): no users, no settings,
	// nothing destroyed for good. An admin can do all an editor can.
	IsEditor bool `json:"is_editor"`
	Disabled bool `json:"disabled"`
	HasPass  bool `json:"has_password"`
	// DeletedAt: when the user deleted their own account (unix seconds; 0:
	// not deleted). Until it's purged (account_delete.go) it can't be used,
	// but an admin can restore it with everything in it.
	DeletedAt int64 `json:"deleted_at,omitempty"`
	// OnTV: signed in on a TV, where anyone in the room holds the remote.
	// Whatever the account may do elsewhere, IsAdmin and IsEditor are false
	// (userFromSession), and refuseOnTV's routes are closed.
	OnTV bool `json:"-"`
}

// PasswordSignIn: whether the user can sign in with a password here: they
// have one and the server hasn't turned passwords off.
func (u *User) PasswordSignIn() bool { return u.HasPass && !passwordsDisabled }

// signInAtRisk: the user has no lasting way to sign in. Without a password
// that works here or a linked GitHub/Google account, only an admin's
// one-time link gets them in, and once their session ends they're out.
// False where no provider is set up (there's nothing to link).
func signInAtRisk(u *User) bool {
	if u.PasswordSignIn() || len(oauthProviders) == 0 {
		return false
	}
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM identities WHERE user_id = ?`, u.ID).Scan(&n)
	return n == 0
}

// Locked: the account can't be used: disabled by an admin, or deleted and
// waiting to be purged.
func (u *User) Locked() bool { return u.Disabled || u.DeletedAt != 0 }

var (
	errBadCredentials = errors.New("invalid username or password")
	errPasswordsOff   = errors.New("passwords are turned off on this server: sign in with GitHub or Google, or with a sign-in link from an admin")
	errUsernameTaken  = errors.New("that username is taken")
	errWeakPassword   = fmt.Errorf("password must be at least %d characters", minPasswordLen)
	errBadUsername    = errors.New("username must be 3–32 letters, digits, '.', '_' or '-'")
	usernameRe        = regexp.MustCompile(`^[A-Za-z0-9._-]{3,32}$`)
)

// dummyHash is compared against when a username doesn't exist, so a failed
// login takes the same time either way (no username enumeration by timing).
// Computed lazily so tests can lower bcryptCost in init() first.
var (
	dummyHashOnce sync.Once
	dummyHash     []byte
)

func getDummyHash() []byte {
	dummyHashOnce.Do(func() {
		dummyHash, _ = bcrypt.GenerateFromPassword([]byte("calibrefast-timing-dummy"), bcryptCost)
	})
	return dummyHash
}

func hashPassword(pw string) (string, error) {
	if utf8.RuneCountInString(pw) < minPasswordLen {
		return "", errWeakPassword
	}
	if len(pw) > 72 { // bcrypt only uses the first 72 bytes; refuse rather than silently truncate
		return "", errors.New("password must be at most 72 bytes")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcryptCost)
	return string(h), err
}

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var hash sql.NullString
	var deleted sql.NullInt64
	if err := row.Scan(&u.ID, &u.Username, &hash, &u.IsAdmin, &u.IsEditor, &u.Disabled, &deleted); err != nil {
		return nil, err
	}
	u.DeletedAt = deleted.Int64
	u.HasPass = hash.Valid && hash.String != ""
	return &u, nil
}

const userCols = `id, username, password_hash, is_admin, is_editor, disabled, deleted_at`

func getUserByID(id int64) (*User, error) {
	return scanUser(appDB.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func listUsers() ([]User, error) {
	rows, err := appDB.Query(`SELECT ` + userCols + ` FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// createUser makes a password account. password may be "" for OAuth-only.
func createUser(username, password string, admin bool) (*User, error) {
	username = strings.TrimSpace(username)
	if !usernameRe.MatchString(username) {
		return nil, errBadUsername
	}
	var hash any
	if password != "" {
		h, err := hashPassword(password)
		if err != nil {
			return nil, err
		}
		hash = h
	}
	res, err := appDB.Exec(`INSERT INTO users (username, password_hash, is_admin, created_at) VALUES (?, ?, ?, ?)`,
		username, hash, admin, nowUnix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errUsernameTaken
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return getUserByID(id)
}

func setPassword(userID int64, password string) error {
	h, err := hashPassword(password)
	if err != nil {
		return err
	}
	_, err = appDB.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, h, userID)
	return err
}

// authenticate checks a username/password. Same error (and similar timing)
// for unknown users, wrong passwords, OAuth-only, disabled and deleted
// accounts.
func authenticate(username, password string) (*User, error) {
	var u User
	var hash sql.NullString
	var deleted sql.NullInt64
	err := appDB.QueryRow(`SELECT `+userCols+` FROM users WHERE username = ?`, strings.TrimSpace(username)).
		Scan(&u.ID, &u.Username, &hash, &u.IsAdmin, &u.IsEditor, &u.Disabled, &deleted)
	if err != nil || !hash.Valid || hash.String == "" || passwordsDisabled {
		_ = bcrypt.CompareHashAndPassword(getDummyHash(), []byte(password))
		return nil, errBadCredentials
	}
	u.DeletedAt = deleted.Int64
	if bcrypt.CompareHashAndPassword([]byte(hash.String), []byte(password)) != nil || u.Locked() {
		return nil, errBadCredentials
	}
	u.HasPass = true
	return &u, nil
}

// adminCount is used to stop the last admin demoting/deleting themselves.
func adminCount() int {
	var n int
	_ = appDB.QueryRow(`SELECT COUNT(*) FROM users WHERE is_admin = 1 AND disabled = 0 AND deleted_at IS NULL`).Scan(&n)
	return n
}

// ---------------------------------------------------------------------------
// Sessions
// ---------------------------------------------------------------------------

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// secureCookies: Secure flag when served over HTTPS (directly or per -public-url).
func secureCookies(r *http.Request) bool {
	return r.TLS != nil || strings.HasPrefix(strings.ToLower(publicURL), "https://")
}

func trimUserAgent(ua string) string {
	ua = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, ua))
	if len(ua) > maxUserAgentLen {
		ua = ua[:maxUserAgentLen]
	}
	return ua
}

func currentSessionHash(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return ""
	}
	return hashToken(c.Value)
}

func startSession(w http.ResponseWriter, r *http.Request, userID int64) error {
	token := randomToken(32)
	now := time.Now()
	nowSec := now.Unix()
	if _, err := appDB.Exec(`INSERT INTO sessions (token_hash, user_id, created_at, expires_at, user_agent, last_seen_at) VALUES (?, ?, ?, ?, ?, ?)`,
		hashToken(token), userID, nowSec, now.Add(sessionLifetime).Unix(), trimUserAgent(r.UserAgent()), nowSec); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  now.Add(sessionLifetime),
		HttpOnly: true,
		Secure:   secureCookies(r),
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

func endSession(w http.ResponseWriter, r *http.Request) {
	if hash := currentSessionHash(r); hash != "" {
		_, _ = appDB.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hash)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: secureCookies(r), SameSite: http.SameSiteLaxMode})
}

func userFromSession(r *http.Request) *User {
	if appDB == nil {
		return nil
	}
	hash := currentSessionHash(r)
	if hash == "" {
		return nil
	}
	now := nowUnix()
	var u User
	var passHash sql.NullString
	var deleted sql.NullInt64
	var lastSeen int64
	var signedInWith string
	err := appDB.QueryRow(`
		SELECT u.id, u.username, u.password_hash, u.is_admin, u.is_editor, u.disabled, u.deleted_at, s.last_seen_at, s.user_agent
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`, hash, now).
		Scan(&u.ID, &u.Username, &passHash, &u.IsAdmin, &u.IsEditor, &u.Disabled, &deleted, &lastSeen, &signedInWith)
	if err != nil {
		return nil
	}
	u.DeletedAt = deleted.Int64
	u.HasPass = passHash.Valid && passHash.String != ""
	if u.Locked() {
		return nil
	}
	// The session counts as well as the request: a TV's stays a TV's.
	if onTVApp(r) || strings.Contains(signedInWith, tvUserAgent) {
		u.OnTV, u.IsAdmin, u.IsEditor = true, false, false
	}
	if now-lastSeen >= sessionTouchInterval {
		ua := trimUserAgent(r.UserAgent())
		_, _ = appDB.Exec(`UPDATE sessions SET last_seen_at = ?, user_agent = CASE WHEN user_agent = '' THEN ? ELSE user_agent END WHERE token_hash = ?`,
			now, ua, hash)
	}
	return &u
}

// SessionInfo describes one active sign-in shown on /account.
type SessionInfo struct {
	ID         int64
	Device     string
	Created    string
	LastActive string
	Current    bool
}

// describeUserAgent turns a raw User-Agent header into a short, readable label
// like "Safari on iPhone" or "Firefox on Linux".
func describeUserAgent(ua string) string {
	s := strings.TrimSpace(ua)
	if s == "" {
		return "Unknown device"
	}
	if strings.Contains(s, tvUserAgent) {
		return "CalibreFast on Fire TV"
	}
	browser := ""
	switch {
	case strings.Contains(s, "Silk/"):
		browser = "Silk"
	case strings.Contains(s, "Edg/") || strings.Contains(s, "EdgiOS/") || strings.Contains(s, "EdgA/") || strings.Contains(s, "Edge/"):
		browser = "Edge"
	case strings.Contains(s, "OPR/") || strings.Contains(s, "Opera"):
		browser = "Opera"
	case strings.Contains(s, "Vivaldi/"):
		browser = "Vivaldi"
	case strings.Contains(s, "Firefox/") || strings.Contains(s, "FxiOS/"):
		browser = "Firefox"
	case strings.Contains(s, "Chrome/") || strings.Contains(s, "CriOS/") || strings.Contains(s, "Chromium/"):
		browser = "Chrome"
	case strings.Contains(s, "Safari/"):
		browser = "Safari"
	}
	osName := ""
	switch {
	case strings.Contains(s, "iPhone"):
		osName = "iPhone"
	case strings.Contains(s, "iPad"):
		osName = "iPad"
	case strings.Contains(s, "Android"):
		osName = "Android"
	case strings.Contains(s, "CrOS"):
		osName = "ChromeOS"
	case strings.Contains(s, "Macintosh") || strings.Contains(s, "Mac OS X"):
		osName = "macOS"
	case strings.Contains(s, "Windows"):
		osName = "Windows"
	case strings.Contains(s, "Linux"):
		osName = "Linux"
	}
	switch {
	case browser != "" && osName != "":
		return browser + " on " + osName
	case browser != "":
		return browser
	case osName != "":
		return "Browser on " + osName
	default:
		return "Browser"
	}
}

func formatSessionActivity(lastSeen, now int64) string {
	if lastSeen <= 0 {
		return ""
	}
	diff := now - lastSeen
	if diff < 120 {
		return "Active now"
	}
	if diff < 3600 {
		return fmt.Sprintf("Active %d min ago", diff/60)
	}
	if diff < 24*3600 {
		h := diff / 3600
		if h == 1 {
			return "Active 1 hour ago"
		}
		return fmt.Sprintf("Active %d hours ago", h)
	}
	if diff < 48*3600 {
		return "Active yesterday"
	}
	if diff < 14*24*3600 {
		return fmt.Sprintf("Active %d days ago", diff/(24*3600))
	}
	return "Active " + time.Unix(lastSeen, 0).Format("2 Jan 2006")
}

func sessionsFor(userID int64, currentHash string) []SessionInfo {
	if appDB == nil {
		return nil
	}
	now := nowUnix()
	rows, err := appDB.Query(`
		SELECT rowid, token_hash, created_at, last_seen_at, user_agent
		FROM sessions
		WHERE user_id = ? AND expires_at > ?
		ORDER BY (token_hash = ?) DESC, CASE WHEN last_seen_at > 0 THEN last_seen_at ELSE created_at END DESC, created_at DESC`,
		userID, now, currentHash)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []SessionInfo
	for rows.Next() {
		var id, createdAt, lastSeen int64
		var tokenHash, ua string
		if err := rows.Scan(&id, &tokenHash, &createdAt, &lastSeen, &ua); err != nil {
			continue
		}
		current := currentHash != "" && tokenHash == currentHash
		seen := lastSeen
		if current && seen < now {
			seen = now
		}
		out = append(out, SessionInfo{
			ID:         id,
			Device:     describeUserAgent(ua),
			Created:    time.Unix(createdAt, 0).Format("2 Jan 2006"),
			LastActive: formatSessionActivity(seen, now),
			Current:    current,
		})
	}
	return out
}

func pruneSessions() {
	if appDB == nil {
		return
	}
	_, _ = appDB.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, nowUnix())
}

// sessionPruneInterval is how often expired sessions are cleared while running.
const sessionPruneInterval = time.Hour

// startSessionPruner periodically drops expired sessions until ctx is cancelled,
// returning a channel closed once the goroutine exits (so shutdown waits before
// closing appDB).
func startSessionPruner(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(sessionPruneInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pruneSessions()
				pruneUploadSessions()
			}
		}
	}()
	return done
}

// ---------------------------------------------------------------------------
// Request context
// ---------------------------------------------------------------------------

type ctxKey int

const userKey ctxKey = 0

// currentUser is the signed-in user for this request, or nil.
func currentUser(r *http.Request) *User {
	u, _ := r.Context().Value(userKey).(*User)
	return u
}

func isAdmin(r *http.Request) bool {
	u := currentUser(r)
	return u != nil && u.IsAdmin
}

// isEditor: the user may edit the library's books (an editor or an admin).
func isEditor(u *User) bool { return u != nil && (u.IsAdmin || u.IsEditor) }

// userRole: the most u may do, as a word: "admin", "editor" or "reader".
func userRole(u *User) string {
	switch {
	case u.IsAdmin:
		return "admin"
	case u.IsEditor:
		return "editor"
	}
	return "reader"
}

// canEditLibrary: editing books needs BOTH an editor's (or admin's)
// session and a server started with -allow-writes (kept as a server-wide
// kill switch).
func canEditLibrary(r *http.Request) bool {
	return allowWrites && isEditor(currentUser(r))
}

// canAdminLibrary: the library changes only admins make (groups, featured
// entries, repairs), on a server with -allow-writes.
func canAdminLibrary(r *http.Request) bool {
	return allowWrites && isAdmin(r)
}

// isPublicPath: reachable without signing in even when the library is
// private: sign-in and registration themselves (with a code too), sign-in/invitation links,
// the KOReader sync API (which checks its own credentials), a deleted
// account's export link (account_export.go), and the one stylesheet those
// pages use. Nothing else under /static/: the app's
// scripts and styles describe every feature, so they, the service worker
// (whose asset list names them all) and its offline page need a session.
func isPublicPath(p string) bool {
	return p == "/login" || p == "/about/privacy" || p == "/about/terms" || p == "/logout" || p == "/register" || p == "/api/me" ||
		p == "/robots.txt" || strings.HasPrefix(p, "/l/") || strings.HasPrefix(p, accountExportLinkPrefix) || isKosyncPath(p) || isOPDSPath(p) ||
		strings.HasPrefix(p, "/auth/") || isPublicAsset(p) ||
		p == "/pair" || p == "/pair/status" || p == "/pair/finish" || // signing in with a code (pair.go)
		strings.HasPrefix(p, "/"+iconDir+"/") // the app's icons (sw.go)
}

// isPublicAsset: the signed-out pages' stylesheet (web/auth.css), at this
// build's URL.
func isPublicAsset(p string) bool {
	u, err := assetURL("auth.css")
	return err == nil && p == u
}

// withAuth loads the session user into the request context and, with
// unless the server runs with -public, keeps anonymous visitors out of
// everything but sign-in: a private library doesn't expose its catalog,
// covers or book UUIDs.
func withAuth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		u := userFromSession(r)
		noteAuthTime(r, time.Since(start))
		if u != nil {
			r = r.WithContext(context.WithValue(r.Context(), userKey, u))
		}
		if !publicCatalog && u == nil && !isPublicPath(r.URL.Path) {
			if wantsHTML(r) {
				http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			} else {
				http.Error(w, "sign in required", http.StatusUnauthorized)
			}
			return
		}
		h.ServeHTTP(w, r)
	})
}

func wantsHTML(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html") &&
		r.Header.Get("HX-Request") == ""
}

// requireUser: any signed-in user (personal data in the app DB).
func requireUser(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if currentUser(r) == nil {
			if wantsHTML(r) {
				http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				return
			}
			http.Error(w, "sign in required", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// refuseOnTV closes a route to someone signed in on a TV (User.OnTV): what
// changes how an account is signed in to or deletes it, and approving another
// device, which would get the powers the TV doesn't have.
func refuseOnTV(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if u := currentUser(r); u != nil && u.OnTV {
			const msg = "That can't be done on a TV. Use a phone or computer."
			if strings.Contains(r.Header.Get("Accept"), "text/html") {
				http.Redirect(w, r, "/account?error="+url.QueryEscape(msg), http.StatusSeeOther)
				return
			}
			http.Error(w, msg, http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

// requireReader guards book contents (readers, downloads, EPUB/PDF files):
// sign-in required unless the server runs in public read-only mode
// (-public-read). The catalog (covers, metadata, search) stays browsable.
func requireReader(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !publicRead && currentUser(r) == nil {
			if wantsHTML(r) {
				http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				return
			}
			http.Error(w, "sign in to read or download books", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// requireAdminUser: signed-in admin (user management, sign-in links).
// Anyone else gets the same 404 as an unknown path, so the admin routes
// don't show up to someone probing the server.
func requireAdminUser(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isAdmin(r) {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
}

// requireEditor guards the book-editing routes an editor may use: adding,
// editing, merging and removing books and placeholders, all of it logged
// and undoable (editlog.go). Like requireWrites (admins only), anyone else
// gets the same 404 as an unknown path, and nobody gets through without
// -allow-writes.
func requireEditor(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isEditor(currentUser(r)) {
			http.NotFound(w, r)
			return
		}
		if !allowWrites {
			http.Error(w, readOnlyMessage, http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

// ---------------------------------------------------------------------------
// Login rate limiting (per client IP and per username)
// ---------------------------------------------------------------------------

type limiter struct {
	mu        sync.Mutex
	hits      map[string][]time.Time
	max       int
	window    time.Duration
	nowFunc   func() time.Time
	lastSweep time.Time
}

var loginLimiter = &limiter{hits: map[string][]time.Time{}, max: 10, window: 15 * time.Minute, nowFunc: time.Now}

// sweepLocked drops expired entries across all keys at most once per window so
// long-running servers don't retain keys from past scans indefinitely.
func (l *limiter) sweepLocked(now time.Time) {
	if !l.lastSweep.IsZero() && now.Sub(l.lastSweep) < l.window {
		return
	}
	l.lastSweep = now
	cut := now.Add(-l.window)
	for k, ts := range l.hits {
		kept := ts[:0]
		for _, t := range ts {
			if t.After(cut) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(l.hits, k)
		} else {
			l.hits[k] = kept
		}
	}
}

// full reports whether key has used up its attempts, without recording one.
func (l *limiter) full(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.nowFunc()
	l.sweepLocked(now)
	cut := now.Add(-l.window)
	n := 0
	for _, t := range l.hits[key] {
		if t.After(cut) {
			n++
		}
	}
	return n >= l.max
}

// allow records an attempt for key and reports whether it's within the limit.
func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.nowFunc()
	l.sweepLocked(now)
	cut := now.Add(-l.window)
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}

// confirmLimiter counts the tries at confirming one's own password (to change
// it or delete the account), by user ID, so a borrowed session can't guess
// it. Apart from loginLimiter, which anyone who knows the username can use up.
var confirmLimiter = &limiter{hits: map[string][]time.Time{}, max: 10, window: 15 * time.Minute, nowFunc: time.Now}

// confirmPassword checks the form's current password against u's. status 0:
// it's right; otherwise the response's status and message.
func confirmPassword(r *http.Request, u *User) (status int, msg string) {
	if !confirmLimiter.allow(strconv.FormatInt(u.ID, 10)) {
		logSignInBlocked(r, "confirm:"+strconv.FormatInt(u.ID, 10), u.Username)
		return http.StatusTooManyRequests, "Too many attempts. Try again in a few minutes."
	}
	if _, err := authenticate(u.Username, r.FormValue("current")); err != nil {
		slog.WarnContext(r.Context(), "wrong current password", "user", logsafe.Text(u.Username), "ip", logsafe.Text(clientIP(r)))
		return http.StatusBadRequest, "Current password is wrong."
	}
	return 0, ""
}

// ---------------------------------------------------------------------------
// Logging failed sign-ins
// ---------------------------------------------------------------------------

// signInLogOnce lets each line that could repeat without end through once per
// window: the limiters end the failures, not the requests.
var signInLogOnce = &limiter{hits: map[string][]time.Time{}, max: 1, window: 15 * time.Minute, nowFunc: time.Now}

// knownUsername is the account's name if there is one called name, else "".
// Only such names are logged: people type their password in the wrong box.
func knownUsername(name string) string {
	var known string
	_ = appDB.QueryRow(`SELECT username FROM users WHERE username = ?`, strings.TrimSpace(name)).Scan(&known)
	return known
}

// logSignInFailed logs a refused sign-in, with user "" for a name no account
// has. via: "password" or "sync key".
func logSignInFailed(r *http.Request, via, name string) {
	slog.WarnContext(r.Context(), "sign-in failed", "via", via, "user", logsafe.Text(knownUsername(name)), "ip", logsafe.Text(clientIP(r)))
}

// logSignInBlocked logs, once per window for each limit reached, that
// attempts are being refused unchecked. limit: the limiter's key.
func logSignInBlocked(r *http.Request, limit, name string) {
	if signInLogOnce.allow("blocked " + limit) {
		slog.WarnContext(r.Context(), "too many sign-in attempts; refusing more for now", "user", logsafe.Text(knownUsername(name)), "ip", logsafe.Text(clientIP(r)))
	}
}

// ---------------------------------------------------------------------------
// Handlers: sign in / out / register / account
// ---------------------------------------------------------------------------

type AuthPageData struct {
	Title            string
	Error            string
	Notice           string
	Next             string
	Username         string
	User             *User
	Providers        []string // enabled OAuth providers
	Registration     bool
	Signup           bool // login.html: creating an account first, signing in under it
	PasswordsOff     bool // -disable-passwords
	AtRisk           bool // account.html: no lasting way to sign in (signInAtRisk)
	Identities       []Identity
	Sessions         []SessionInfo
	HasOtherSessions bool
	SyncURL          string       // KOReader's custom sync server address (kosync_server.go)
	OPDSURL          string       // the OPDS catalog's address (opds.go)
	SyncKey          *syncKeyInfo // nil: no sync key
	NewSyncKey       string       // shown once, right after it is generated
	SyncNotice       string
	Hardcover        *hardcoversync.AccountView // reading sync to Hardcover (internal/hardcoversync/link.go); nil: off on this server
	// Deleting the account (account_delete.go): when it would be purged if
	// deleted now, and whether the user is the only admin (who can't).
	// DeleteGraceDays: -account-delete-grace in days (0: deleted at once);
	// ExportOn: -account-export.
	DeletePurgeDay  string
	DeleteGraceDays int
	ExportOn        bool
	LastAdmin       bool
	// ExportLink: account-deleted.html's link to export the deleted
	// account, shown once (its token is never logged).
	ExportLink string
}

// safeNext returns next if it is a path on this site, otherwise "/". It is
// used for every post-sign-in redirect (?next=), so it must never send the
// browser to another host. Rejected:
//   - absolute URLs and scheme-relative ones ("https://x", "//x", "javascript:")
//   - backslashes and control characters: browsers treat "\" as "/" and drop
//     tabs/newlines, so "/\x" or "/\t/x" would become "//x"
//   - anything that doesn't start with a single "/"
func safeNext(next string) string {
	if strings.ContainsRune(next, '\\') || strings.IndexFunc(next, unicode.IsControl) >= 0 {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil {
		return "/"
	}
	if u.Scheme == "" && u.User == nil && u.Hostname() == "" &&
		strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(u.Path, "//") && !strings.HasPrefix(next, "//") {
		return (&url.URL{Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery, Fragment: u.Fragment}).String()
	}
	return "/"
}

func renderAuthPage(w http.ResponseWriter, name string, data AuthPageData, status int) {
	data.Title = SiteTitle
	data.Providers = enabledProviders()
	data.Registration = allowRegistrations
	data.Signup = data.Signup && allowRegistrations && !passwordsDisabled
	data.PasswordsOff = passwordsDisabled
	if data.User != nil {
		data.AtRisk = signInAtRisk(data.User)
		data.DeletePurgeDay = time.Now().Add(accountDeleteGrace).Format("2 Jan 2006")
		data.LastAdmin = data.User.IsAdmin && adminCount() <= 1
	}
	data.DeleteGraceDays = int((accountDeleteGrace + 24*time.Hour - 1) / (24 * time.Hour))
	data.ExportOn = accountMove.Export
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	logErr(templates.ExecuteTemplate(w, name, data), "render "+name)
}

func loginHandler(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.FormValue("next"))
	if r.Method == http.MethodGet {
		if currentUser(r) != nil {
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		}
		q := r.URL.Query()
		if onTVApp(r) && !q.Has("form") && !q.Has("error") {
			http.Redirect(w, r, pairURL(next), http.StatusSeeOther)
			return
		}
		renderAuthPage(w, "login.html", AuthPageData{Next: next, Error: r.URL.Query().Get("error"), Signup: r.URL.Query().Get("signup") == "1"}, http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	username := r.FormValue("username")
	data := AuthPageData{Next: next, Username: username}
	if passwordsDisabled {
		data.Error = errPasswordsOff.Error()
		renderAuthPage(w, "login.html", data, http.StatusForbidden)
		return
	}
	for _, limit := range []string{"ip:" + clientIP(r), "user:" + strings.ToLower(strings.TrimSpace(username))} {
		if !loginLimiter.allow(limit) {
			logSignInBlocked(r, limit, username)
			data.Error = "Too many sign-in attempts. Try again in a few minutes."
			renderAuthPage(w, "login.html", data, http.StatusTooManyRequests)
			return
		}
	}
	u, err := authenticate(username, r.FormValue("password"))
	if err != nil {
		logSignInFailed(r, "password", username)
		data.Error = "Invalid username or password."
		renderAuthPage(w, "login.html", data, http.StatusUnauthorized)
		return
	}
	if err := startSession(w, r, u.ID); err != nil {
		slog.ErrorContext(r.Context(), "start session", "err", logsafe.Text(err))
		http.Error(w, "could not sign in", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func registerHandler(w http.ResponseWriter, r *http.Request) {
	if !allowRegistrations || passwordsDisabled {
		http.Error(w, "registration is closed; ask an admin for an account", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	next := safeNext(r.FormValue("next"))
	data := AuthPageData{Username: r.FormValue("username"), Next: next, Signup: true}
	if !loginLimiter.allow("ip:" + clientIP(r)) {
		data.Error = "Too many attempts. Try again in a few minutes."
		renderAuthPage(w, "login.html", data, http.StatusTooManyRequests)
		return
	}
	if r.FormValue("password") != r.FormValue("password2") {
		data.Error = "Passwords don't match."
		renderAuthPage(w, "login.html", data, http.StatusBadRequest)
		return
	}
	u, err := createUser(r.FormValue("username"), r.FormValue("password"), false)
	if err != nil {
		data.Error = err.Error()
		renderAuthPage(w, "login.html", data, http.StatusBadRequest)
		return
	}
	if err := startSession(w, r, u.ID); err != nil {
		http.Error(w, "could not sign in", http.StatusInternalServerError)
		return
	}
	markNewAccount(w, r)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func logoutHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	endSession(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func accountHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	curHash := currentSessionHash(r)
	sessions := sessionsFor(u.ID, curHash)
	hasOthers := false
	for _, s := range sessions {
		if !s.Current {
			hasOthers = true
			break
		}
	}
	data := AuthPageData{
		User:             u,
		Identities:       identitiesFor(u.ID),
		Sessions:         sessions,
		HasOtherSessions: hasOthers,
		Notice:           r.URL.Query().Get("notice"),
		Error:            r.URL.Query().Get("error"),
	}
	if r.Method == http.MethodPost {
		if passwordsDisabled {
			data.Error = errPasswordsOff.Error()
			renderAuthPage(w, "account.html", data, http.StatusForbidden)
			return
		}
		// change password (current password required if one is set)
		if u.HasPass {
			if status, msg := confirmPassword(r, u); status != 0 {
				data.Error = msg
				renderAuthPage(w, "account.html", data, status)
				return
			}
		}
		if r.FormValue("password") != r.FormValue("password2") {
			data.Error = "New passwords don't match."
			renderAuthPage(w, "account.html", data, http.StatusBadRequest)
			return
		}
		if err := setPassword(u.ID, r.FormValue("password")); err != nil {
			data.Error = err.Error()
			renderAuthPage(w, "account.html", data, http.StatusBadRequest)
			return
		}
		// Sign out other devices; keep this one.
		if curHash != "" {
			_, _ = appDB.Exec(`DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, u.ID, curHash)
		}
		http.Redirect(w, r, "/account?notice="+url.QueryEscape("Password changed. Other devices were signed out."), http.StatusSeeOther)
		return
	}
	renderAuthPage(w, "account.html", data, http.StatusOK)
}

func revokeSessionHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	curHash := currentSessionHash(r)
	if r.FormValue("scope") == "others" {
		if curHash != "" {
			_, _ = appDB.Exec(`DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?`, u.ID, curHash)
		}
		http.Redirect(w, r, "/account?notice="+url.QueryEscape("Signed out of all other devices."), http.StatusSeeOther)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("id")), 10, 64)
	if err != nil || id <= 0 {
		http.Redirect(w, r, "/account?error="+url.QueryEscape("Couldn't find that session."), http.StatusSeeOther)
		return
	}
	var targetHash string
	if err := appDB.QueryRow(`SELECT token_hash FROM sessions WHERE rowid = ? AND user_id = ?`, id, u.ID).Scan(&targetHash); err != nil {
		http.Redirect(w, r, "/account?notice="+url.QueryEscape("That session was already signed out."), http.StatusSeeOther)
		return
	}
	_, _ = appDB.Exec(`DELETE FROM sessions WHERE rowid = ? AND user_id = ?`, id, u.ID)
	if curHash != "" && targetHash == curHash {
		endSession(w, r)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/account?notice="+url.QueryEscape("Device signed out."), http.StatusSeeOther)
}

// meHandler: GET /api/me — who am I (used by the nav and the readers).
// ?reading=1 adds the user's reading marks (as GET /api/me/reading), which
// the library grids want first thing: one round trip instead of two. With
// &have=<tag> (the tag of the marks the browser has, listtag.go), unchanged
// marks aren't sent again: reading_same says so. reading_tag is their tag.
func meHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	u := currentUser(r)
	if u == nil {
		// guest_reading: whether anyone signed out can read here (-public-read).
		// Where they can't, a reader that gets this has lost its session (it
		// came from the offline copy), and keeps what's read under the user
		// last signed in rather than as a guest's (reading-sync.ts).
		anon := map[string]any{"user": nil, "registration": allowRegistrations, "guest_reading": publicRead}
		// The admins' announcements, for visitors who see the bar (system_notices.go).
		if publicCatalog {
			if ns, _ := activeSystemNotices(time.Now(), false); len(ns) > 0 {
				anon["system_notices"] = ns
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(anon)
		return
	}
	me := map[string]any{"user": u, "can_edit_library": canEditLibrary(r), "can_admin_library": canAdminLibrary(r)}
	// The admins' announcements: banners above the bar (system_notices.go).
	if ns, err := activeSystemNotices(time.Now(), false); err == nil && len(ns) > 0 {
		me["system_notices"] = ns
	}
	// No lasting way to sign in: the bar says so until they link one.
	if signInAtRisk(u) {
		me["sign_in_at_risk"] = true
	}
	// Books from the watch folder waiting for review (imports.go).
	if n := imports.count(); canEditLibrary(r) && (n > 0 || watching()) {
		me["pending_imports"] = n
	}
	// Readers' reports, suggestions and requests waiting (contributions.go).
	if isEditor(u) {
		me["pending_reviews"] = pendingReviews()
	}
	prefs, err := userPrefsFor(u)
	if err != nil {
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	me["prefs"] = prefs
	// When the user's favorite authors etc. last changed: the browser's
	// kept list (web/favorites.ts) is asked for again when this differs.
	me["favs"] = favsChanged(u)
	// Unseen notifications: the bar's bell (notifications.go).
	if n := unseenNotifications(u.ID); n > 0 {
		me["notifications"] = n
	}
	// Hardcover sync, for the sync menu's line: only for users with a link
	// (working or broken), never a token.
	if hc := hcSync.Indicator(u.ID); hc != nil {
		me["hardcover"] = hc
	}
	if r.URL.Query().Get("reading") != "" {
		m, _, err := userReading(u)
		if err != nil {
			http.Error(w, "query failed", http.StatusInternalServerError)
			return
		}
		_, tag, err := marshalTagged(m)
		if err != nil {
			http.Error(w, "could not encode", http.StatusInternalServerError)
			return
		}
		me["reading_tag"] = tag
		if r.URL.Query().Get("have") == tag {
			me["reading_same"] = true
		} else {
			me["reading"] = m
		}
	}
	_ = json.NewEncoder(w).Encode(me)
}

// ---------------------------------------------------------------------------
// Admin: user management API
// ---------------------------------------------------------------------------

func adminUsersPage(w http.ResponseWriter, r *http.Request) {
	users, err := listUsers()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var active []User
	var deleted []deletedAccount
	for _, u := range users {
		if u.DeletedAt == 0 {
			active = append(active, u)
		} else {
			deleted = append(deleted, deletedAccountView(u))
		}
	}
	// What each user's account imports stored (admin_import_allowance.go).
	imported := map[int64]string{}
	if used, err := importAllowanceUsed(); err != nil {
		slog.ErrorContext(r.Context(), "admin users: import allowance", "err", logsafe.Text(err))
	} else {
		for id, n := range used {
			imported[id] = humanSize(n)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "admin-users.html", map[string]any{
		"Title": SiteTitle, "Users": active, "Deleted": deleted, "Me": currentUser(r), "PasswordsOff": passwordsDisabled,
		"Imported": imported,
	}), "render admin-users")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func adminCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Admin    bool   `json:"is_admin"`
		Editor   bool   `json:"is_editor"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if passwordsDisabled {
		req.Password = "" // an account for GitHub/Google or a sign-in link
	}
	u, err := createUser(req.Username, req.Password, req.Admin)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.Editor {
		_, _ = appDB.Exec(`UPDATE users SET is_editor = 1 WHERE id = ?`, u.ID)
		u.IsEditor = true
	}
	slog.InfoContext(r.Context(), "admin created user", "admin", logsafe.Text(currentUser(r).Username), "user", logsafe.Text(u.Username), "is_admin", u.IsAdmin, "is_editor", u.IsEditor)
	writeJSON(w, http.StatusCreated, u)
}

func adminUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Admin    *bool   `json:"is_admin"`
		Editor   *bool   `json:"is_editor"`
		Disabled *bool   `json:"disabled"`
		Password *string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	target, err := getUserByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	removingAdmin := target.IsAdmin && !target.Locked() &&
		((req.Admin != nil && !*req.Admin) || (req.Disabled != nil && *req.Disabled))
	if removingAdmin && adminCount() <= 1 {
		http.Error(w, "can't remove the last admin", http.StatusConflict)
		return
	}
	if req.Admin != nil {
		_, _ = appDB.Exec(`UPDATE users SET is_admin = ? WHERE id = ?`, *req.Admin, id)
	}
	if (req.Admin != nil && !*req.Admin) || (req.Disabled != nil && *req.Disabled) {
		logErr(dropLinksBy(appDB, id), "drop links made by "+logsafe.Text(target.Username))
	}
	if req.Editor != nil {
		_, _ = appDB.Exec(`UPDATE users SET is_editor = ? WHERE id = ?`, *req.Editor, id)
	}
	if req.Disabled != nil {
		_, _ = appDB.Exec(`UPDATE users SET disabled = ? WHERE id = ?`, *req.Disabled, id)
		if *req.Disabled {
			_, _ = appDB.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
		}
	}
	if req.Password != nil {
		if passwordsDisabled {
			http.Error(w, errPasswordsOff.Error(), http.StatusBadRequest)
			return
		}
		if err := setPassword(id, *req.Password); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = appDB.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
	}
	slog.InfoContext(r.Context(), "admin updated user", "admin", logsafe.Text(currentUser(r).Username), "user", logsafe.Text(target.Username))
	u, _ := getUserByID(id)
	writeJSON(w, http.StatusOK, u)
}

func adminDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	target, err := getUserByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if target.IsAdmin && !target.Locked() && adminCount() <= 1 {
		http.Error(w, "can't delete the last admin", http.StatusConflict)
		return
	}
	if err := purgeUser(target); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "admin deleted user", "admin", logsafe.Text(currentUser(r).Username), "user", logsafe.Text(target.Username))
	w.WriteHeader(http.StatusNoContent)
}

func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	var id int64
	if _, err := fmt.Sscan(r.PathValue(name), &id); err != nil || id <= 0 {
		http.Error(w, "bad id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

// ---------------------------------------------------------------------------
// CLI: -create-user NAME [-admin]   (password from $CF_PASSWORD or stdin)
// ---------------------------------------------------------------------------

func runCreateUser(name string, admin bool) error {
	pw := os.Getenv("CF_PASSWORD")
	if pw == "" {
		fmt.Fprintf(os.Stderr, "Password for %s (min %d chars): ", name, minPasswordLen)
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return err
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	var id int64
	err := appDB.QueryRow(`SELECT id FROM users WHERE username = ?`, name).Scan(&id)
	switch {
	case err == nil: // existing user: reset password (and promote if -admin)
		if err := setPassword(id, pw); err != nil {
			return err
		}
		if admin {
			_, _ = appDB.Exec(`UPDATE users SET is_admin = 1 WHERE id = ?`, id)
		}
		// A deleted account not yet purged is restored: this is the way
		// back in for an admin who deleted their own.
		if res, _ := appDB.Exec(`UPDATE users SET deleted_at = NULL WHERE id = ? AND deleted_at IS NOT NULL`, id); res != nil {
			if n, _ := res.RowsAffected(); n > 0 {
				// The deletion's export link ends, as when an admin restores it.
				logErr(execErr(appDB.Exec(`DELETE FROM account_export_tokens WHERE user_id = ?`, id)), "restore: drop export links")
				fmt.Fprintf(os.Stderr, "Restored deleted account %s.\n", name)
			}
		}
		_, _ = appDB.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
		fmt.Fprintf(os.Stderr, "Updated user %s (password reset%s).\n", name, map[bool]string{true: ", admin", false: ""}[admin])
	case errors.Is(err, sql.ErrNoRows):
		if _, err := createUser(name, pw, admin); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Created %s %s.\n", map[bool]string{true: "admin", false: "user"}[admin], name)
	default:
		return err
	}
	return nil
}

func withUserCtx(r *http.Request, u *User) context.Context {
	return context.WithValue(r.Context(), userKey, u)
}

func itoa(n int64) string { return fmt.Sprint(n) }
