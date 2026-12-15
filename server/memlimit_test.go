package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCgroupMemoryLimit(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	missing := filepath.Join(dir, "missing")
	for _, tc := range []struct {
		name  string
		files []string
		want  int64
	}{
		{"v2", []string{write("v2", "2147483648\n")}, 2 << 30},
		{"v2 unlimited", []string{write("v2max", "max\n"), write("v1a", "1073741824\n")}, 0},
		{"v1", []string{missing, write("v1", "1073741824\n")}, 1 << 30},
		{"v1 unlimited", []string{missing, write("v1max", "9223372036854771712\n")}, 0},
		{"garbage", []string{write("bad", "lots\n")}, 0},
		{"none", []string{missing}, 0},
	} {
		if got := cgroupMemoryLimit(tc.files); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}
