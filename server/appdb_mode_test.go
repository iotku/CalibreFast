package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The app database and its -wal and -shm are owner-only from the start, also
// in a folder others can open.
func TestAppDBFilesOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := openAppDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		fi, err := os.Stat(filepath.Join(dir, appDBFile+suffix))
		if err != nil {
			t.Errorf("%s: %v", suffix, err)
		} else if fi.Mode().Perm() != 0o600 {
			t.Errorf("%q is %v, want 0600", appDBFile+suffix, fi.Mode().Perm())
		}
	}
}
