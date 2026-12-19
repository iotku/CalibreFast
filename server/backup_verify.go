package main

// Checking backups, and putting one back (backup.go makes them).
//
// After each backup, finishBackupLocked runs checkAndRecordBackup: the copy
// is opened read-only (immutable: nothing is written beside it) for PRAGMA
// quick_check, and an app backup's secrets.key copy (named in its sidecar,
// in -datadir/secrets.key.d/) must be there and match. When the copy is
// damaged, the live database is checked too, and the error says which. The result, ok or
// the error, and when, goes in the sidecar's "check"; the Server page shows
// it, and a failure is logged and sent to every admin as a notification
// (backup_failed). It runs in the backup's goroutine, never on a request:
// the virtual-library write's copy (makeBackupQuick) is checked after the
// request has its answer.
//
// -restore-backup NAME puts a backup back while the server is stopped (it
// refuses if one answers on -port, or holds calibrefast.db open): the
// backup is checked again, the current file (and its -wal, -shm, -journal)
// is renamed aside to <file>.before-restore-<UTC time>, never deleted, and
// the backup is copied in its place. An app backup brings its secrets.key
// back too, the current one renamed aside the same way. -restore-backup
// list lists them with their checks.

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
	"github.com/mattn/go-sqlite3"
)

// backupCheckErrMax: how much of a failed check's error is kept and shown.
const backupCheckErrMax = 500

var registerBackupCheckOnce sync.Once

// backupCheckDriver opens a backup to check it. Calibre's PYNOCASE
// collation is there too, in case a library's schema names it: quick_check
// would fail on an unknown collation, which isn't damage.
func backupCheckDriver() string {
	registerBackupCheckOnce.Do(func() {
		sql.Register("sqlite3_backupcheck", &sqlite3.SQLiteDriver{
			ConnectHook: func(conn *sqlite3.SQLiteConn) error {
				return conn.RegisterCollation("PYNOCASE", func(a, b string) int {
					return strings.Compare(strings.ToLower(a), strings.ToLower(b))
				})
			},
		})
	})
	return "sqlite3_backupcheck"
}

// quickCheckFile opens the SQLite database at path read-only and runs
// PRAGMA quick_check. An empty file, or one with no tables, fails too:
// SQLite would take it for an empty database and call it ok.
func quickCheckFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if info.Size() == 0 {
		return errors.New("empty file")
	}
	db, err := sql.Open(backupCheckDriver(), sqliteFileURI(path, "mode=ro&immutable=1"))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table'`).Scan(&tables); err != nil {
		return err
	}
	if tables == 0 {
		return errors.New("no tables: not a whole database")
	}
	return quickCheckDB(db)
}

// quickCheckDB runs PRAGMA quick_check on db and returns its first few
// problems as the error.
func quickCheckDB(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA quick_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var problems []string
	n := 0
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		n++
		if s != "ok" && len(problems) < 5 {
			problems = append(problems, s)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n == 0 {
		return errors.New("quick_check gave no answer")
	}
	if len(problems) > 0 {
		return errors.New("quick_check: " + strings.Join(problems, "; "))
	}
	return nil
}

// keyFingerprint is the start of the SHA-256 a sidecar names a key by
// (backupSecretKey).
func keyFingerprint(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])[:16]
}

// checkKeyCopy: the secrets.key copy fingerprint fp names is there, and is
// that key.
func checkKeyCopy(fp string) error {
	if fp == "" {
		return nil // no key when it was made: nothing in it is sealed
	}
	data, err := os.ReadFile(keyBackupPath(fp))
	if err != nil {
		return fmt.Errorf("its secrets.key copy: %w", err)
	}
	if keyFingerprint(data) != fp {
		return fmt.Errorf("its secrets.key copy %s isn't the key it names", filepath.Base(keyBackupPath(fp)))
	}
	return nil
}

// checkBackup checks one backup, by its name from the listing.
func checkBackup(name string, sc backupSidecar) error {
	m := backupNameRe.FindStringSubmatch(name)
	if m == nil {
		return fmt.Errorf("not a backup name: %q", name)
	}
	if err := quickCheckFile(filepath.Join(backupRoot(), name)); err != nil {
		return &copyDamagedError{err}
	}
	if m[1] == backupApp {
		return checkKeyCopy(sc.Key)
	}
	return nil
}

// copyDamagedError: the backup's database itself failed its check (not
// its sidecar or key copy), so the live database is worth checking too.
type copyDamagedError struct{ err error }

func (e *copyDamagedError) Error() string { return e.err.Error() }
func (e *copyDamagedError) Unwrap() error { return e.err }

// withLiveCheck adds to a damaged backup's error whether the live database
// it was copied from is damaged too. VACUUM INTO copies index pages as they
// are, so a fault in the live file (an index missing a row, say) shows up
// in every backup until the live file is repaired, and making another
// backup won't help. Only while the server runs (the live connection is
// open); -restore-backup checks without it.
func withLiveCheck(name string, err error) error {
	m := backupNameRe.FindStringSubmatch(name)
	if m == nil {
		return err
	}
	db, file := calibreDB, "metadata.db"
	if m[1] == backupApp {
		db, file = appDB, "calibrefast.db"
	}
	if db == nil {
		return err
	}
	liveErr := quickCheckDB(db)
	var lc *copyDamagedError
	switch {
	case liveErr == nil:
		return fmt.Errorf("%w (the live %s passes quick_check: only this copy is damaged)", err, file)
	case errors.As(liveErr, &lc), strings.HasPrefix(liveErr.Error(), "quick_check"):
		return fmt.Errorf("the live %s is damaged too, so every backup will be until it is repaired (see DEPLOY.md, Backups): %v", file, liveErr)
	default:
		return fmt.Errorf("%w (couldn't check the live %s: %v)", err, file, liveErr)
	}
}

// checkAndRecordBackup checks backup name and writes the result into its
// sidecar (backupMu held, or nothing else writing backups).
func checkAndRecordBackup(name string, now time.Time) backupCheckResult {
	start := time.Now()
	sc, scErr := readSidecar(name)
	var err error
	if scErr != nil && !errors.Is(scErr, fs.ErrNotExist) {
		err = fmt.Errorf("its sidecar: %w", scErr)
	} else {
		err = checkBackup(name, sc)
		if dmg := (*copyDamagedError)(nil); errors.As(err, &dmg) {
			err = withLiveCheck(name, err)
		}
	}
	c := backupCheckResult{OK: err == nil, At: now.UTC()}
	if err != nil {
		c.Error = truncateText(err.Error(), backupCheckErrMax)
		slog.Error("backup: CHECK FAILED", "name", logsafe.Text(name), "err", logsafe.Text(c.Error))
	} else {
		slog.Info("backup: checked: ok", "name", logsafe.Text(name), "elapsed", time.Since(start).Round(time.Millisecond))
	}
	if scErr == nil || errors.Is(scErr, fs.ErrNotExist) {
		sc.Check = &c
		data, _ := json.Marshal(sc)
		logErr(writeFileAtomic(sidecarPath(name), data, 0o600), "backup: record check of "+name)
	}
	return c
}

// truncateText cuts s to at most n bytes, on a rune boundary, with "…".
func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// notifyBackupFailed tells every admin a backup failed its check
// (notifications.go, backup_failed: Title the backup, Subject the error).
func notifyBackupFailed(name, errText string) {
	if appDB == nil {
		return
	}
	rows, err := appDB.Query(`SELECT id FROM users WHERE is_admin = 1 AND disabled = 0 AND deleted_at IS NULL`)
	if err != nil {
		slog.Error("backup: notify admins", "err", logsafe.Text(err))
		return
	}
	var admins []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			admins = append(admins, id)
		}
	}
	rows.Close()
	if len(admins) == 0 {
		return
	}
	ev, err := addEvent(appDB, notificationEvent{Kind: notifyBackupCheckFailed, Title: name, Subject: errText})
	if err != nil {
		slog.Error("backup: notify admins", "err", logsafe.Text(err))
		return
	}
	for _, id := range admins {
		logErr(deliver(appDB, id, ev, false), "backup: notify admin")
	}
}

// ---------------------------------------------------------------------------
// -restore-backup
// ---------------------------------------------------------------------------

// listBackupsText writes the backups and their checks (-restore-backup list).
func listBackupsText(out io.Writer) error {
	list, err := listBackups()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Backups in %s:\n", backupRoot())
	if len(list) == 0 {
		fmt.Fprintln(out, "  none")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  NAME\tWHAT\tMADE (UTC)\tSIZE\tCHECK")
	for _, b := range list {
		check := b.CheckText()
		if b.Check != nil {
			check += " (" + b.Check.At.UTC().Format("2006-01-02 15:04") + ")"
			if !b.Check.OK {
				check += ": " + b.Check.Error
			}
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", b.Name, b.Label(), b.At.UTC().Format("2006-01-02 15:04:05"), humanSize(b.Size), check)
	}
	return tw.Flush()
}

// serverAnswers: a CalibreFast server answers on port (on this host).
var serverAnswers = func(port string) bool {
	c := http.Client{Timeout: 2 * time.Second}
	res, err := c.Get("http://127.0.0.1:" + port + "/kosync/healthcheck")
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusOK
}

// dbInUse: another connection (a running server, Calibre) holds the SQLite
// database at path open in WAL mode or in a transaction, so it can't be
// locked for itself. nil when it isn't there.
func dbInUse(path string) error {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	db, err := sql.Open("sqlite3", sqliteFileURI(path, "mode=rw&_locking_mode=EXCLUSIVE&_busy_timeout=0"))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`BEGIN EXCLUSIVE; COMMIT`)
	return err
}

// restoreAsideName is where moveAside puts path.
func restoreAsideName(path string, now time.Time) string {
	return path + ".before-restore-" + now.UTC().Format(backupStamp)
}

// moveAside renames path to its .before-restore- name, if it's there. It
// never overwrites: an aside name already taken is an error.
func moveAside(path string, now time.Time) (string, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	dst := restoreAsideName(path, now)
	if _, err := os.Lstat(dst); err == nil {
		return "", fmt.Errorf("%s is there already", dst)
	}
	if err := os.Rename(path, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// copyForRestore copies src to dst (which must not exist) with mode, synced.
func copyForRestore(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(mode)
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

// restoreBackup puts backup name back (-restore-backup NAME), saying what
// it does on out. The server must be stopped.
func restoreBackup(name string, now time.Time, out io.Writer) error {
	list, err := listBackups()
	if err != nil {
		return fmt.Errorf("can't list %s: %w", backupRoot(), err)
	}
	i := slices.IndexFunc(list, func(b backupInfo) bool { return b.Name == name })
	if i < 0 || !backupNameRe.MatchString(name) {
		return fmt.Errorf("no backup named %q in %s (see -restore-backup list)", name, backupRoot())
	}
	b := list[i]
	src := filepath.Join(backupRoot(), b.Name)

	// The server must be stopped: it holds calibrefast.db open (WAL), and
	// would go on with the old one, or write over the new.
	if serverAnswers(hostPort) {
		return fmt.Errorf("a server answers on port %s: stop it first", hostPort)
	}
	live := filepath.Join(dataDir, appDBFile)
	if err := dbInUse(live); err != nil {
		return fmt.Errorf("%s is in use (%v): stop the server first", live, err)
	}

	sc, err := readSidecar(b.Name)
	hasSidecar := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("can't read %s: %w", sidecarPath(b.Name), err)
	}
	fmt.Fprintf(out, "Checking %s…\n", src)
	if err := checkBackup(b.Name, sc); err != nil {
		return fmt.Errorf("%s failed its check, so it isn't restored: %w", b.Name, err)
	}
	fmt.Fprintln(out, "  ok (quick_check)")

	var target string
	var mode os.FileMode = 0o600
	switch b.Kind {
	case backupApp:
		target = live
	case backupLibrary:
		if baseDir == "" {
			return errors.New("restoring metadata.db needs -basedir (the Calibre library)")
		}
		if st, err := os.Stat(baseDir); err != nil || !st.IsDir() {
			return fmt.Errorf("-basedir %s isn't a folder", baseDir)
		}
		target = filepath.Join(baseDir, "metadata.db")
		if err := dbInUse(target); err != nil {
			return fmt.Errorf("%s is in use (%v): close Calibre and stop the server first", target, err)
		}
		if st, err := os.Stat(target); err == nil {
			mode = st.Mode().Perm() // as Calibre had it
		}
	default:
		return fmt.Errorf("unknown backup kind %q", b.Kind)
	}

	// The key first, as a copy beside it: checked above.
	var keySrc string
	var keyData []byte
	if b.Kind == backupApp && sc.Key != "" {
		keySrc = keyBackupPath(sc.Key)
		if keyData, err = os.ReadFile(keySrc); err != nil {
			return fmt.Errorf("its key copy: %w", err)
		}
	}

	// Copy the backup in beside the target, and check the copy.
	staged := target + ".restoring"
	if _, err := os.Lstat(staged); err == nil {
		return fmt.Errorf("%s is there (left by a restore that stopped?): move it away first", staged)
	}
	if err := copyForRestore(src, staged, mode); err != nil {
		return fmt.Errorf("copying the backup: %w", err)
	}
	if err := quickCheckFile(staged); err != nil {
		_ = os.Remove(staged)
		return fmt.Errorf("the copy failed its check, nothing changed: %w", err)
	}

	// Move the current file and its companions aside, then the copy in.
	var moved [][2]string // [from, to]
	undo := func() {
		for _, m := range slices.Backward(moved) {
			if err := os.Rename(m[1], m[0]); err != nil {
				fmt.Fprintf(out, "  COULD NOT MOVE %s BACK to %s: %v\n", m[1], m[0], err)
			}
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		p := target + suffix
		dst, err := moveAside(p, now)
		if err != nil {
			undo()
			_ = os.Remove(staged)
			return fmt.Errorf("moving %s aside: %w", p, err)
		}
		if dst != "" {
			moved = append(moved, [2]string{p, dst})
		}
	}
	if err := os.Rename(staged, target); err != nil {
		undo()
		_ = os.Remove(staged)
		return fmt.Errorf("putting the backup in place: %w", err)
	}
	if len(moved) == 0 {
		fmt.Fprintf(out, "There was no %s.\n", target)
	}
	for _, m := range moved {
		fmt.Fprintf(out, "Moved %s aside to %s\n", m[0], m[1])
	}
	fmt.Fprintf(out, "Restored %s to %s (mode %04o)\n", b.Name, target, mode)

	if b.Kind == backupApp {
		if err := restoreKey(hasSidecar, sc.Key, keySrc, keyData, now, out); err != nil {
			return fmt.Errorf("the database is restored, but its key isn't: %w", err)
		}
		fmt.Fprintln(out, "Start the server: it brings the database up to date if it's older than this version.")
	} else {
		fmt.Fprintln(out, "Start Calibre and the server. Books added after the backup are still in their folders: Calibre's Library maintenance → Restore database can find them.")
	}
	fmt.Fprintln(out, "Nothing was deleted: remove the .before-restore- files once you're happy with the restore.")
	return nil
}

// restoreKey puts the backup's secrets.key back, unless it's the one there.
// known: the backup's sidecar was there to say which key it was made with.
func restoreKey(known bool, fp, keySrc string, key []byte, now time.Time, out io.Writer) error {
	path := secretKeyPath()
	if !known {
		fmt.Fprintf(out, "The backup has no .json saying which key it was made with: %s is left as it is. If users' Hardcover links don't work, they link again.\n", path)
		return nil
	}
	if fp == "" {
		fmt.Fprintf(out, "The backup was made before there was a secrets.key: %s is left as it is.\n", path)
		return nil
	}
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, key) {
		fmt.Fprintf(out, "%s is already the backup's key (%s).\n", path, fp)
		return nil
	}
	staged := path + ".restoring"
	_ = os.Remove(staged) // only ever a copy of a key copy
	if err := os.WriteFile(staged, key, 0o600); err != nil {
		return err
	}
	dst, err := moveAside(path, now)
	if err != nil {
		_ = os.Remove(staged)
		return err
	}
	if err := os.Rename(staged, path); err != nil {
		if dst != "" {
			_ = os.Rename(dst, path)
		}
		_ = os.Remove(staged)
		return err
	}
	if dst != "" {
		fmt.Fprintf(out, "Moved %s aside to %s\n", path, dst)
	}
	fmt.Fprintf(out, "Restored the backup's key %s from %s to %s (mode 0600)\n", fp, keySrc, path)
	return nil
}

// runRestoreBackup is -restore-backup: "list", or a backup's name.
func runRestoreBackup(arg string, out io.Writer) error {
	if arg == "list" {
		return listBackupsText(out)
	}
	return restoreBackup(arg, time.Now(), out)
}
