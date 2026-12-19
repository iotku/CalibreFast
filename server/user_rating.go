package main

// Readers' own ratings: each user's 0–5 stars for a book, in half stars
// (1–10, as Calibre's ratings are: rating.go). Kept in user_ratings in the
// app database only: a reader's rating never changes metadata.db, the book
// file or anyone else's view. Set from the book popup (web/user.ts); for a
// book the user shares with Hardcover, sent there with its status
// (internal/hardcoversync/sync.go).

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

var errBadRating = errors.New("rating must be a whole number from 0 (none) to 10 (five stars)")

// userRating is userID's rating of a book (1–10), or 0 for none.
func userRating(userID int64, uuid string) int {
	var r int
	_ = appDB.QueryRow(`SELECT rating FROM user_ratings WHERE user_id = ? AND book_uuid = ?`, userID, uuid).Scan(&r)
	return r
}

// setUserRating applies a rating the user chose at `at` (unix ms), unless a
// later change is recorded (made elsewhere meanwhile: claimMarkChange). 0
// removes it. Whether it applied.
func setUserRating(userID int64, uuid string, rating int, at int64) (bool, error) {
	if rating < 0 || rating > 10 {
		return false, errBadRating
	}
	tx, err := appDB.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if ok, err := claimMarkChange(tx, userID, uuid, "rating", at); err != nil || !ok {
		return false, err
	}
	if rating == 0 {
		_, err = tx.Exec(`DELETE FROM user_ratings WHERE user_id = ? AND book_uuid = ?`, userID, uuid)
	} else {
		_, err = tx.Exec(`INSERT INTO user_ratings (user_id, book_uuid, rating, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (user_id, book_uuid) DO UPDATE SET rating = excluded.rating, updated_at = excluded.updated_at`,
			userID, uuid, rating, nowUnix())
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	hcSync.Touch(userID, uuid, 0) // a shared book's entry on Hardcover (only if shared)
	return true, nil
}

// setRatingHandler: PUT /api/me/books/{uuid}/rating {rating: 0–10, age_ms?}.
// Answers the rating as it stands, and whether this change applied (one
// made earlier offline doesn't undo a later one).
func setRatingHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	uuid, ok := requireBookOrMine(w, r)
	if !ok {
		return
	}
	var req struct {
		Rating *int   `json:"rating"`
		AgeMS  *int64 `json:"age_ms"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.Rating == nil {
		http.Error(w, "invalid JSON: want {\"rating\": 0–10}", http.StatusBadRequest)
		return
	}
	applied, err := setUserRating(u.ID, uuid, *req.Rating, changeTime(req.AgeMS))
	if err != nil {
		if errors.Is(err, errBadRating) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		slog.ErrorContext(r.Context(), "set rating", "err", logsafe.Text(err))
		http.Error(w, "could not save", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rating": userRating(u.ID, uuid), "applied": applied})
}
