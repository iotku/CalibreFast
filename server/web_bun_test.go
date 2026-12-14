package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestFrontendBun runs the browser-module unit tests under web-tests/ with
// Bun. It fails hard if Bun is missing so frontend regressions can't silently
// pass without a test runner. Locally (never in CI), CF_SKIP_WEB_TESTS=1
// skips with a warning.
func TestFrontendBun(t *testing.T) {
	atRoot(t)
	// Touch web-tests/ entries in-process so `go test`'s cache invalidates when
	// a frontend test file changes (Go only tracks files opened by the test binary).
	entries, err := os.ReadDir("web-tests")
	if err != nil {
		t.Fatalf("reading web-tests/: %v", err)
	}
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join("web-tests", e.Name())); err != nil {
			t.Fatalf("stat web-tests/%s: %v", e.Name(), err)
		}
	}
	bun, err := findBun()
	if err != nil {
		if os.Getenv("CI") == "" && os.Getenv("CF_SKIP_WEB_TESTS") == "1" {
			t.Log("WARNING: bun not found on PATH; frontend tests in web-tests/ were NOT run (CF_SKIP_WEB_TESTS=1)")
			t.Skip("bun not installed")
		}
		t.Fatalf("WARNING: bun not found on PATH; frontend tests in web-tests/ did NOT run (install bun, or set CF_SKIP_WEB_TESTS=1 to skip locally): %v", err)
	}
	cmd := exec.Command(bun, "test", "web-tests")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bun test web-tests failed: %v\n%s", err, out)
	}
}

func findBun() (string, error) {
	if p, err := exec.LookPath("bun"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".bun", "bin", "bun")
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}
