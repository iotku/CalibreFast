package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// useTestDataDir points -datadir at a temporary folder, and says no server
// answers on -port.
func useTestDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	origDir, origAnswers := dataDir, serverAnswers
	dataDir = dir
	serverAnswers = func(string) bool { return false }
	t.Cleanup(func() { dataDir, serverAnswers = origDir, origAnswers })
	return dir
}

func renderBackups(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, "server-backups", serverPageData{Backups: backupData()}); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// Back up, check (ok), corrupt one (failed, shown, admins told), restore
// (data readable, the old file and key moved aside, nothing deleted).
func TestBackupCheckAndRestore(t *testing.T) {
	setupTestAppDB(t)
	useTestSecretKey(t)
	dir := useTestBackups(t)
	if _, err := createUser("alice", "longenough-pw", true); err != nil {
		t.Fatal(err)
	}
	if _, err := sealSecret("test", "x"); err != nil { // a key, so its copy is checked
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)

	good, err := makeBackup(backupApp, t0, false)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := readSidecar(good)
	if err != nil || sc.Check == nil || !sc.Check.OK || sc.Check.At.IsZero() || sc.Key == "" {
		t.Fatalf("check of a good backup: %+v %v", sc.Check, err)
	}

	// An older backup with no check recorded shows as not checked.
	old := "app-20251201-030000.db"
	if err := copyForRestore(filepath.Join(dir, good), filepath.Join(dir, old), 0o600); err != nil {
		t.Fatal(err)
	}
	page := renderBackups(t)
	if !strings.Contains(page, "OK") || !strings.Contains(page, "Not checked") {
		t.Errorf("page doesn't show ok and not checked:\n%s", page)
	}

	// A truncated backup fails, keeps its key in the sidecar, and admins
	// hear of it.
	bad, err := makeBackup(backupApp, t0.Add(time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, bad)
	info, _ := os.Stat(path)
	if err := os.Truncate(path, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	c := checkAndRecordBackup(bad, t0.Add(time.Hour))
	if c.OK || c.Error == "" {
		t.Fatalf("truncated backup checked %+v", c)
	}
	notifyBackupFailed(bad, c.Error)
	sc, _ = readSidecar(bad)
	if sc.Check == nil || sc.Check.OK || sc.Key == "" {
		t.Errorf("sidecar after a failed check: %+v", sc)
	}
	page = renderBackups(t)
	if !strings.Contains(page, "Failed") || !strings.Contains(page, "backup-check--failed") {
		t.Errorf("page doesn't show the failure:\n%s", page)
	}
	var n int
	if err := appDB.QueryRow(`SELECT COUNT(*) FROM user_notifications un JOIN notification_events e ON e.id = un.event_id WHERE e.kind = ? AND e.title = ?`, notifyBackupCheckFailed, bad).Scan(&n); err != nil || n != 1 {
		t.Errorf("admins notified %d times (%v)", n, err)
	}

	// An empty file is no database, whatever SQLite thinks.
	empty := filepath.Join(t.TempDir(), "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if quickCheckFile(empty) == nil {
		t.Error("an empty file passed")
	}

	// A missing key copy fails an app backup.
	keyCopy := keyBackupPath(sc.Key)
	keyData, _ := os.ReadFile(keyCopy)
	if err := os.Rename(keyCopy, keyCopy+".gone"); err != nil {
		t.Fatal(err)
	}
	if c := checkAndRecordBackup(good, t0); c.OK {
		t.Error("ok without its key copy")
	}
	if err := os.Rename(keyCopy+".gone", keyCopy); err != nil {
		t.Fatal(err)
	}
	checkAndRecordBackup(good, t0)

	// Restoring: refuses the failed one and unknown names.
	data := useTestDataDir(t)
	var out bytes.Buffer
	for _, name := range []string{bad, "app-20990101-000000.db", "../calibrefast.db", "list.db"} {
		if err := restoreBackup(name, t0, &out); err == nil {
			t.Errorf("restored %q", name)
		}
	}
	// … and while a server answers.
	serverAnswers = func(string) bool { return true }
	if err := restoreBackup(good, t0, &out); err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Errorf("restore with a server running: %v", err)
	}
	serverAnswers = func(string) bool { return false }

	// The current database and key, which the restore moves aside.
	live := filepath.Join(data, appDBFile)
	cur, err := openAppDB(data)
	if err != nil {
		t.Fatal(err)
	}
	// … not while it's open.
	if err := restoreBackup(good, t0, &out); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("restore with the database open: %v", err)
	}
	cur.Close()
	if err := os.WriteFile(secretKeyPath(), []byte("another key"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := t0.Add(48 * time.Hour)
	out.Reset()
	if err := restoreBackup(good, now, &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	t.Log(out.String())
	if mode(t, live) != 0o600 {
		t.Errorf("restored mode %v", mode(t, live))
	}
	if err := openBackup(t, live).QueryRow(`SELECT COUNT(*) FROM users WHERE username = 'alice'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("restored database: %d users named alice (%v)", n, err)
	}
	aside := restoreAsideName(live, now)
	if _, err := os.Stat(aside); err != nil {
		t.Errorf("the old database wasn't moved aside: %v", err)
	}
	if key, _ := os.ReadFile(secretKeyPath()); !bytes.Equal(key, keyData) {
		t.Error("the backup's key wasn't restored")
	}
	if old, _ := os.ReadFile(restoreAsideName(secretKeyPath(), now)); string(old) != "another key" {
		t.Errorf("the old key wasn't moved aside: %q", old)
	}
	if !strings.Contains(out.String(), "Moved "+live+" aside to "+aside) {
		t.Errorf("output doesn't say what moved:\n%s", out.String())
	}

	// The same second again: the aside name is taken, so nothing changes.
	if err := restoreBackup(good, now, &out); err == nil {
		t.Error("restored over an aside file")
	}

	// list: each with its check.
	out.Reset()
	if err := runRestoreBackup("list", &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{good + " ", bad + " ", old + " ", "failed", "not checked"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("list lacks %q:\n%s", want, out.String())
		}
	}
}

// Backups that keep failing don't push out the last good one.
func TestPruneKeepsLastGoodBackup(t *testing.T) {
	setupTestAppDB(t)
	useTestSecretKey(t)
	dir := useTestBackups(t)
	backupKeep = 100 // none pruned while they're made
	t0 := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	good, err := makeBackup(backupApp, t0, false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		name, err := makeBackup(backupApp, t0.Add(time.Duration(i)*time.Hour), false)
		if err != nil {
			t.Fatal(err)
		}
		// Recorded as failed, as if it had been damaged.
		sc, _ := readSidecar(name)
		sc.Check = &backupCheckResult{OK: false, Error: "damaged", At: t0}
		writeTestSidecar(t, name, sc)
	}
	backupKeep = 3
	pruneBackups(backupApp)
	if _, err := os.Stat(filepath.Join(dir, good)); err != nil {
		t.Error("the last good backup was pruned")
	}
	list, _ := listBackups()
	if len(list) != 4 {
		t.Errorf("%d kept, want 3 and the good one", len(list))
	}
}

func writeTestSidecar(t *testing.T, name string, sc backupSidecar) {
	t.Helper()
	data, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(sidecarPath(name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The library backup a virtual-library write makes is checked after the
// request has its answer.
func TestQuickBackupCheckedInBackground(t *testing.T) {
	setupTestAppDB(t)
	useTestSecretKey(t)
	useTestBackups(t)
	name, err := makeBackupQuick(backupApp, time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC), false)
	if err != nil {
		t.Fatal(err)
	}
	backupsChecking.Wait()
	if sc, _ := readSidecar(name); sc.Check == nil || !sc.Check.OK {
		t.Errorf("not checked: %+v", sc.Check)
	}
}

func TestFolderSizesWarn(t *testing.T) {
	dir := useTestBackups(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.db"), make([]byte, 3000), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := folderSizeViews(nil); v[0].Size != "" || v[0].Warn != "" {
		t.Errorf("before measuring: %+v", v)
	}
	origRecycle := recycleDir
	recycleDir = t.TempDir()
	t.Cleanup(func() { recycleDir = origRecycle })
	measureFolderSizes()
	folderSizes.Lock()
	sizes := folderSizes.bytes
	folderSizes.Unlock()
	if sizes[0] != 3000 {
		t.Errorf("backups measured %d", sizes[0])
	}
	if v := folderSizeViews(sizes); v[0].Warn != "" {
		t.Errorf("warned under the limit: %+v", v[0])
	}
	if v := folderSizeViews([]int64{21 << 30, 0}); v[0].Warn == "" || v[1].Warn != "" {
		t.Errorf("no warning past 20 GB: %+v", v)
	}
}

// A library backup goes back as metadata.db, keeping the mode Calibre gave it.
func TestRestoreLibraryBackup(t *testing.T) {
	dir := useTestBackups(t)
	useTestDataDir(t)
	lib := t.TempDir()
	origBase := baseDir
	baseDir = lib
	t.Cleanup(func() { baseDir = origBase })
	makeDB := func(path, value string, mode os.FileMode) {
		t.Helper()
		db, err := sql.Open("sqlite3", sqliteFileURI(path, ""))
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `CREATE TABLE books (title TEXT)`)
		mustExec(t, db, `INSERT INTO books VALUES (?)`, value)
		db.Close()
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "library-20260101-030000.db"
	makeDB(filepath.Join(dir, name), "from the backup", 0o600)
	live := filepath.Join(lib, "metadata.db")
	makeDB(live, "current", 0o644)
	now := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	if err := restoreBackup(name, now, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	var title string
	if err := openBackup(t, live).QueryRow(`SELECT title FROM books`).Scan(&title); err != nil || title != "from the backup" {
		t.Errorf("restored %q %v", title, err)
	}
	if err := openBackup(t, restoreAsideName(live, now)).QueryRow(`SELECT title FROM books`).Scan(&title); err != nil || title != "current" {
		t.Errorf("aside %q %v", title, err)
	}
	if mode(t, live) != 0o644 {
		t.Errorf("mode %v, want Calibre's 0644", mode(t, live))
	}
}

// damagedIndexDB makes an SQLite file at path whose index is missing a
// row, as a metadata.db's authors index was after two writers met on a
// network share: quick_check reports it, the table reads fine.
func damagedIndexDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`CREATE TABLE authors (id INTEGER PRIMARY KEY, name TEXT NOT NULL COLLATE NOCASE)`,
		`CREATE UNIQUE INDEX authors_name ON authors(name) WHERE name <> 'Ashton| Hugh'`,
		`INSERT INTO authors(name) VALUES ('Ashton| Hugh'), ('B'), ('C')`,
		`PRAGMA writable_schema = ON`,
		`UPDATE sqlite_master SET sql = 'CREATE UNIQUE INDEX authors_name ON authors(name)' WHERE name = 'authors_name'`,
		`PRAGMA writable_schema = OFF`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// A damaged library backup says whether the live metadata.db is damaged
// too, since every backup copies its fault until it is repaired.
func TestBackupCheckNamesLiveDamage(t *testing.T) {
	setupTestAppDB(t)
	dir := useTestBackups(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	origDB := calibreDB
	t.Cleanup(func() { calibreDB = origDB })
	live := func(path string) {
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		calibreDB = db
	}

	damaged := filepath.Join(t.TempDir(), "damaged.db")
	damagedIndexDB(t, damaged)
	if err := quickCheckFile(damaged); err == nil || !strings.Contains(err.Error(), "authors_name") {
		t.Fatalf("damaged index not found: %v", err)
	}

	// The live file is damaged, so its copy is: the error says so.
	name := "library-20260101-030000.db"
	if err := copyForRestore(damaged, filepath.Join(dir, name), 0o600); err != nil {
		t.Fatal(err)
	}
	live(damaged)
	c := checkAndRecordBackup(name, time.Now())
	if c.OK || !strings.Contains(c.Error, "live metadata.db is damaged too") || !strings.Contains(c.Error, "authors_name") {
		t.Errorf("live damage not named: %+v", c)
	}

	// The live file is fine: only the copy is damaged.
	good := filepath.Join(t.TempDir(), "good.db")
	gdb, err := sql.Open("sqlite3", good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gdb.Exec(`CREATE TABLE authors (id INTEGER PRIMARY KEY, name TEXT)`); err != nil {
		t.Fatal(err)
	}
	gdb.Close()
	live(good)
	c = checkAndRecordBackup(name, time.Now())
	if c.OK || !strings.Contains(c.Error, "only this copy is damaged") || !strings.Contains(c.Error, "authors_name") {
		t.Errorf("copy-only damage not named: %+v", c)
	}

	// Without a live connection (-restore-backup), the copy's error alone.
	calibreDB = nil
	if c = checkAndRecordBackup(name, time.Now()); c.OK || strings.Contains(c.Error, "live") {
		t.Errorf("checked a live database that isn't open: %+v", c)
	}
}
