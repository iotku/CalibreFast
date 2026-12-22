package main

import (
	"strings"
	"testing"
)

// A password's least length is in characters, its most in bytes (bcrypt's).
func TestPasswordLengthCountsCharacters(t *testing.T) {
	for pw, ok := range map[string]bool{
		"ééééé":                 false, // 10 bytes, 5 characters
		"éééééééééé":            true,
		"123456789":             false,
		"1234567890":            true,
		strings.Repeat("é", 37): false, // 74 bytes
	} {
		if _, err := hashPassword(pw); (err == nil) != ok {
			t.Errorf("%q: %v", pw, err)
		}
	}
}

// Restoring a deleted account with -create-user ends its export link, as
// restoring it on the web does.
func TestCreateUserRestoreDropsExportLinks(t *testing.T) {
	setupTestAppDB(t)
	t.Setenv("CF_PASSWORD", "longenough-pw")
	if err := runCreateUser("gone", false); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := appDB.QueryRow(`SELECT id FROM users WHERE username = 'gone'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`UPDATE users SET deleted_at = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := appDB.Exec(`INSERT INTO account_export_tokens (token_hash, user_id, expires_at) VALUES ('h', ?, 9999999999)`, id); err != nil {
		t.Fatal(err)
	}
	if err := runCreateUser("gone", false); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := appDB.QueryRow(`SELECT COUNT(*) FROM account_export_tokens`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d export links kept (%v)", n, err)
	}
}
