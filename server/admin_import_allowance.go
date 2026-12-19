package main

// An admin resetting a user's account-import allowance: what their imports
// stored counts against -account-import-max-mb for good
// (account_import_usage, appdb.go migration 63; the user's own deletes
// don't give it back), so only an admin can give it back, from the admin
// user page. The reset is in the edit log.

import (
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// logKindAccount: an admin changed something of a user's account (target:
// the user's id). Not undone from the log.
const logKindAccount = "account"

// importAllowanceUsed: the bytes each user's imports stored, for those
// with any.
func importAllowanceUsed() (map[int64]int64, error) {
	rows, err := appDB.Query(`SELECT user_id, bytes FROM account_import_usage WHERE bytes > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var uid, n int64
		if err := rows.Scan(&uid, &n); err != nil {
			return nil, err
		}
		out[uid] = n
	}
	return out, rows.Err()
}

// POST /api/admin/users/{id}/import-allowance/reset (requireAdminUser):
// the user's imports so far no longer count against their allowance.
func adminImportAllowanceResetHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	u, err := getUserByID(id)
	if err != nil || u == nil {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	var before int64
	if err := appDB.QueryRow(`SELECT bytes FROM account_import_usage WHERE user_id = ?`, id).Scan(&before); err != nil && !errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "could not read it", http.StatusInternalServerError)
		return
	}
	if _, err := appDB.Exec(`UPDATE account_import_usage SET bytes = 0 WHERE user_id = ?`, id); err != nil {
		http.Error(w, "could not reset it", http.StatusInternalServerError)
		return
	}
	by := currentUser(r)
	logEdit(by, "reset import allowance", logKindAccount, strconv.FormatInt(id, 10), u.Username,
		map[string]int64{"bytes": before}, map[string]int64{"bytes": 0})
	slog.InfoContext(r.Context(), "admin reset a user's import allowance", "admin", logsafe.Text(by.Username), "user", logsafe.Text(u.Username), "bytes_used", before)
	writeJSON(w, http.StatusOK, map[string]int64{"bytes": 0, "was": before})
}
