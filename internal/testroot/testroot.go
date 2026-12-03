// Package testroot, imported for its side effect by the server's tests,
// changes the working directory to the repository root, where the server
// runs: it reads templates/ and static/ from there, some of it while its
// package initializes. An imported package initializes first, so this runs
// before any of that (a TestMain would be too late).
//
// go test's cache doesn't see this change of directory (it only watches
// from when the tests start), so it would look for files the tests read,
// like "web/x.ts", in the package's folder. Tests that read files of the
// repository call os.Chdir(Dir) again first, which it does see.
package testroot

import (
	"os"
	"path/filepath"
)

// Dir is the repository root: the nearest folder above the package's own
// with a go.mod.
var Dir = find()

func find() string {
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic("testroot: no go.mod above the working directory")
		}
		dir = parent
	}
}

func init() {
	if err := os.Chdir(Dir); err != nil {
		panic(err)
	}
}
