package main

// Signing in to the OPDS catalog (opds.go).
//
// Reading apps send a username and password with HTTP Basic auth on every
// request. The password is the user's sync key, the same one KOReader's
// Progress sync uses (kosync_server.go), never the account password, so:
//   - a device never holds the account's password;
//   - replacing or revoking the key on Account → Device sync cuts off
//     both Progress sync and the catalog at once;
//   - the key only ever works here and under /kosync: no other route reads
//     Basic credentials, and they never make a session, so the key can't
//     reach editing, uploads, accounts or admin. The catalog only reads.
//
// A browser that is signed in uses its session instead, and with
// -public-read anyone may browse and download, as on the web.

import (
	"net/http"
	"strings"

	"github.com/iotku/CalibreFast/pkg/kosync"
)

const opdsBadCredentials = "Wrong username or sync key. Use your CalibreFast username, and the sync key from Account → Device sync as the password."

// requireOPDS lets in a signed-in browser, a device with the username and
// sync key, or anyone with -public-read; others are asked for credentials.
func requireOPDS(h func(http.ResponseWriter, *http.Request, *User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if u := currentUser(r); u != nil {
			h(w, r, u)
			return
		}
		if name, key, ok := r.BasicAuth(); ok {
			addr := clientIP(r)
			if kosyncGuesses.Blocked(addr) {
				logSignInBlocked(r, "device-ip:"+addr, name)
				http.Error(w, "Too many failed sign-ins. Try again in a few minutes.", http.StatusTooManyRequests)
				return
			}
			name = strings.TrimSpace(name)
			authKey := kosync.MD5Hex(strings.TrimSpace(key)) // as KOReader's Progress sync sends it
			u := syncKeyUser(name, authKey)
			if u == nil {
				kosyncGuesses.Fail(addr, strings.ToLower(name)+"\x00"+kosync.KeyHash(authKey))
				logDeviceSignInFailed(r, name, authKey)
				opdsChallenge(w)
				return
			}
			h(w, r, u)
			return
		}
		if publicRead {
			h(w, r, nil)
			return
		}
		opdsChallenge(w)
	}
}

func opdsChallenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="CalibreFast", charset="UTF-8"`)
	http.Error(w, opdsBadCredentials, http.StatusUnauthorized)
}

// isOPDSPath: the catalog signs devices in itself (requireOPDS), so the
// session check lets it through.
func isOPDSPath(p string) bool { return p == "/opds" || strings.HasPrefix(p, "/opds/") }
