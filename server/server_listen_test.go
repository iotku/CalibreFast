//go:build unix

package main

import (
	"os"
	"strconv"
	"testing"
)

// Without systemd's variables, or with ones meant for another process,
// there's no socket to take: serve listens on -port itself.
func TestSystemdListenerNone(t *testing.T) {
	t.Setenv("LISTEN_PID", "")
	t.Setenv("LISTEN_FDS", "")
	if ln, err := systemdListeners(); ln != nil || err != nil {
		t.Fatalf("no variables: got %v, %v", ln, err)
	}
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()+1))
	t.Setenv("LISTEN_FDS", "1")
	if ln, err := systemdListeners(); ln != nil || err != nil {
		t.Fatalf("another process's socket: got %v, %v", ln, err)
	}
	if os.Getenv("LISTEN_PID") != "" || os.Getenv("LISTEN_FDS") != "" {
		t.Error("the variables should be cleared")
	}
}
