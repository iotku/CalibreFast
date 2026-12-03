package main

import (
	"os"
	"testing"

	// The tests run from the repository root, like the server: templates/,
	// static/, web/, tools/ and TestData/ are found by paths relative to it.
	"github.com/iotku/CalibreFast/internal/testroot"
)

// atRoot goes to the repository root again (the tests are already there)
// so that go test's cache sees it, and notices when a file of the
// repository this test reads (web/, templates/, TestData/) changes. Call it
// first in any test that reads one.
func atRoot(t testing.TB) {
	t.Helper()
	if err := os.Chdir(testroot.Dir); err != nil {
		t.Fatal(err)
	}
}
