package main

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/iotku/CalibreFast/internal/hardcoversync"
	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// Users can delete their own accounts. A deleted account isn't removed at
// once: for accountDeleteGrace (-account-delete-grace) it stays, unusable
// (User.Locked), so an admin can restore it with everything in it, should
// it have been a mistake or someone else using a stolen sign-in. Its owner
// gets a link to export their data meanwhile (account_export.go), shown
// once. After that it's purged: deleted with all its reading data, as an
// admin's Delete does at once. With a grace of 0 it's purged at once.

var accountDeleteGrace = 7 * 24 * time.Hour

// accountPurgeEvery: how often deleted accounts past the window are looked for.
const accountPurgeEvery = time.Hour

// purgeAt: when a deleted account is purged.
func purgeAt(deletedAt int64) time.Time {
	return time.Unix(deletedAt, 0).Add(accountDeleteGrace)
}

// deleteOwnAccountHandler: POST /account/delete. The user confirms with
// their password (if they have one) and by typing their username.
func deleteOwnAccountHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	fail := func(msg string, status int) {
		data := AuthPageData{User: u, Identities: identitiesFor(u.ID), Error: msg}
		fillSyncKeyData(&data, r)
		renderAuthPage(w, "account.html", data, status)
	}
	if !strings.EqualFold(strings.TrimSpace(r.FormValue("confirm_username")), u.Username) {
		fail("To delete your account, type your username exactly.", http.StatusBadRequest)
		return
	}
	if u.PasswordSignIn() {
		if !loginLimiter.allow("user:" + strings.ToLower(u.Username)) {
			fail("Too many attempts. Try again in a few minutes.", http.StatusTooManyRequests)
			return
		}
		if _, err := authenticate(u.Username, r.FormValue("current")); err != nil {
			fail("Your password is wrong.", http.StatusBadRequest)
			return
		}
	}
	if u.IsAdmin && adminCount() <= 1 {
		fail("You're the only admin: make someone else an admin before deleting your account.", http.StatusConflict)
		return
	}
	if accountDeleteGrace <= 0 {
		// Nothing kept: no restore, no export link.
		if err := purgeUser(u); err != nil {
			slog.ErrorContext(r.Context(), "delete account", "err", logsafe.Text(err))
			fail("Your account couldn't be deleted. Try again.", http.StatusInternalServerError)
			return
		}
		slog.InfoContext(r.Context(), "user deleted their account; it's purged", "user", logsafe.Text(u.Username))
		endSession(w, r)
		http.Redirect(w, r, "/login?error="+url.QueryEscape("Your account and everything in it are deleted."), http.StatusSeeOther)
		return
	}
	at, token, err := markAccountDeleted(u.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "delete account", "err", logsafe.Text(err))
		fail("Your account couldn't be deleted. Try again.", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(r.Context(), "user deleted their account; it's purged later", "user", logsafe.Text(u.Username), "purge_at", logsafe.Text(purgeAt(at).Format(time.RFC3339)))
	endSession(w, r)
	// The export link is shown here, once, and never logged.
	data := AuthPageData{DeletePurgeDay: purgeAt(at).Format("2 Jan 2006")}
	if token != "" {
		data.ExportLink = "/account/export/t/" + token
	}
	renderAuthPage(w, "account-deleted.html", data, http.StatusOK)
}

// markAccountDeleted starts the restore window and signs the account out
// everywhere: sessions end, one-time sign-in links are dropped and in-progress
// Hardcover sign-ins stop. Sync keys, reading data and a linked Hardcover
// account are kept for a restore, but nothing uses them meanwhile (Locked,
// and hcSyncStep skips deleted users). token: the key of a link to export
// the account until it's purged ("" with exports off); only its hash is kept.
func markAccountDeleted(id int64) (at int64, token string, err error) {
	now := nowUnix()
	tx, err := appDB.Begin()
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE users SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL`, now, id); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, id); err != nil {
		return 0, "", err
	}
	if _, err := tx.Exec(`DELETE FROM login_links WHERE user_id = ? AND used_at IS NULL`, id); err != nil {
		return 0, "", err
	}
	if accountMove.Export {
		token = randomToken(32)
		if _, err := tx.Exec(`INSERT INTO account_export_tokens (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
			hashToken(token), id, purgeAt(now).Unix()); err != nil {
			return 0, "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, "", err
	}
	hcSync.CancelLink(id)
	return now, token, nil
}

// adminRestoreUser: POST /api/admin/users/{id}/restore. The account comes
// back as it was; its owner signs in again as before.
func adminRestoreUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	res, err := appDB.Exec(`UPDATE users SET deleted_at = NULL WHERE id = ? AND deleted_at IS NOT NULL`, id)
	if err != nil {
		http.Error(w, "restore failed", http.StatusInternalServerError)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "no deleted account with that id (it may have been purged)", http.StatusNotFound)
		return
	}
	// The deletion's export link ends: its owner signs in again instead.
	logErr(execErr(appDB.Exec(`DELETE FROM account_export_tokens WHERE user_id = ?`, id)), "restore: drop export links")
	u, _ := getUserByID(id)
	if u != nil {
		slog.InfoContext(r.Context(), "admin restored the deleted account", "admin", logsafe.Text(currentUser(r).Username), "username", logsafe.Text(u.Username))
	}
	hcSync.Wake() // anything they read before deleting it can be sent again
	writeJSON(w, http.StatusOK, u)
}

// deletedAccount is a row of the admin page's "Deleted accounts".
type deletedAccount struct {
	User
	Deleted string
	Purge   string
}

func deletedAccountView(u User) deletedAccount {
	return deletedAccount{User: u, Deleted: formatDay(u.DeletedAt), Purge: formatDay(purgeAt(u.DeletedAt).Unix())}
}

// purgeUser deletes an account and everything in it (the tables reference
// users ON DELETE CASCADE), ending its Hardcover sign-in there first.
func purgeUser(u *User) error {
	if revoke, err := hcSync.Unlink(u.ID); err != nil || revoke == hardcoversync.RevokeFailed {
		slog.Error("deleting user: their Hardcover sign-in couldn't be revoked (it's deleted here)", "user", logsafe.Text(u.Username), "err", logsafe.Text(err))
	}
	_, err := appDB.Exec(`DELETE FROM users WHERE id = ?`, u.ID)
	return err
}

// purgeDeletedAccounts deletes the accounts deleted more than
// accountDeleteGrace before now.
func purgeDeletedAccounts(now time.Time) {
	rows, err := appDB.Query(`SELECT `+userCols+` FROM users WHERE deleted_at IS NOT NULL AND deleted_at <= ?`,
		now.Add(-accountDeleteGrace).Unix())
	if err != nil {
		slog.Error("purge deleted accounts", "err", logsafe.Text(err))
		return
	}
	var due []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			slog.Error("purge deleted accounts", "err", logsafe.Text(err))
			break
		}
		due = append(due, u)
	}
	rows.Close()
	for _, u := range due {
		if err := purgeUser(u); err != nil {
			slog.Error("purge deleted account", "username", logsafe.Text(u.Username), "err", logsafe.Text(err))
			continue
		}
		slog.Info("purged account deleted by its owner", "username", logsafe.Text(u.Username), "deleted_on", logsafe.Text(formatDay(u.DeletedAt)))
	}
}

// startAccountPurge purges due accounts now and then every accountPurgeEvery.
// The same ticker prunes notifications daily (notifications.go).
func startAccountPurge() {
	purgeDeletedAccounts(time.Now())
	maybeSweepNotifications(time.Now())
	go func() {
		for range time.Tick(accountPurgeEvery) {
			purgeDeletedAccounts(time.Now())
			maybeSweepNotifications(time.Now())
		}
	}()
}
