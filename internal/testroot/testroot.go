// Package testroot, imported for its side effect by the server's tests,
// changes the working directory to the repository root, where the server
// runs: it reads templates/ and static/ from there, some of it while its
// package initializes. An imported package initializes first, so this runs
// before any of that (a TestMain would be too late).
package testroot

import (
	"os"
	"path/filepath"
)

func init() {
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if err := os.Chdir(dir); err != nil {
				panic(err)
			}
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic("testroot: no go.mod above the working directory")
		}
		dir = parent
	}
}
