package main

// -supervise: restarts that don't refuse connections, without systemd.
//
// The supervisor opens the listening socket once and runs the server as a
// child process (this same binary, the same arguments), handing it the
// socket as file descriptor 3. When the server stops (an admin's Stop
// button, or a crash) the supervisor starts it again; meanwhile new
// connections wait in the socket's queue instead of being refused, as with
// systemd's socket activation (deploy/systemd/calibrefast.socket). It's the
// Docker image's entrypoint (Dockerfile, docs/DOCKER.md), where nothing
// outside the container can hold the socket.
//
// SIGTERM and SIGINT (docker stop, Ctrl-C) go to the server, which stops
// cleanly as usual; the supervisor then exits with its status.

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// The variables the supervisor sets for its child. Not CF_ ones: those are
// options (config.go).
const (
	supervisedEnv = "CALIBREFAST_SUPERVISED"
	listenFDEnv   = "CALIBREFAST_LISTEN_FD"
)

// supervisedChild: this process is a server the supervisor started, and
// started again when it stops.
func supervisedChild() bool { return os.Getenv(supervisedEnv) == "1" }

// supervisorListener is the socket the supervisor passed in, or nil when
// there's none. The variable is cleared so a child process can't take it
// for its own.
func supervisorListener() (net.Listener, error) {
	fd := os.Getenv(listenFDEnv)
	os.Unsetenv(listenFDEnv)
	if fd == "" || !supervisedChild() {
		return nil, nil
	}
	n, err := strconv.Atoi(fd)
	if err != nil || n < 3 {
		return nil, fmt.Errorf("%s=%q: not a passed descriptor", listenFDEnv, fd)
	}
	f := os.NewFile(uintptr(n), "supervisor-socket")
	defer f.Close() // FileListener has its own copy
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("socket from the supervisor: %w", err)
	}
	return ln, nil
}

// Restarting after a crash backs off, from supervisorMinBackoff doubling up
// to supervisorMaxBackoff; a server that ran supervisorSteady counts as
// having started fine. After supervisorMaxFailures crashes in a row, each
// before supervisorSteady, the supervisor gives up and exits, so Docker
// shows the container failing (and its restart policy takes over).
const (
	supervisorCleanDelay  = 200 * time.Millisecond
	supervisorMinBackoff  = time.Second
	supervisorMaxBackoff  = 30 * time.Second
	supervisorSteady      = time.Minute
	supervisorMaxFailures = 5
)

// runSupervisor listens on addr and keeps a server running on it until
// it's told to stop. It returns the exit status.
func runSupervisor(addr string) int {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("supervisor", "err", logsafe.Text(err))
		return 1
	}
	tl, ok := ln.(*net.TCPListener)
	if !ok {
		slog.Info("supervisor: not a TCP socket", "addr", logsafe.Text(addr))
		return 1
	}
	sock, err := tl.File() // a copy the child inherits; ln stays open here
	if err != nil {
		slog.Error("supervisor", "err", logsafe.Text(err))
		return 1
	}
	exe, err := os.Executable()
	if err != nil {
		slog.Error("supervisor", "err", logsafe.Text(err))
		return 1
	}
	slog.Info("supervisor: listening on", "addr", logsafe.Text(addr))

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	backoff, failures := supervisorMinBackoff, 0
	for {
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.ExtraFiles = []*os.File{sock} // descriptor 3
		ownProcessGroup(cmd)
		cmd.Env = append(os.Environ(), supervisedEnv+"=1", listenFDEnv+"=3")
		started := time.Now()
		if err := cmd.Start(); err != nil {
			slog.Error("supervisor: starting the server", "err", logsafe.Text(err))
			return 1
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()

		var waitErr error
		stopping := false
	wait:
		for {
			select {
			case sig := <-signals:
				stopping = true
				slog.Info("supervisor: signal, stopping the server", "signal", logsafe.Text(sig))
				_ = cmd.Process.Signal(sig)
			case waitErr = <-done:
				break wait
			}
		}
		code := exitCode(waitErr)
		if stopping {
			return code
		}

		var delay time.Duration
		if code == 0 {
			// Stopped on purpose (the Stop button): back at once.
			delay, backoff, failures = supervisorCleanDelay, supervisorMinBackoff, 0
			slog.Info("supervisor: the server stopped; starting it again")
		} else {
			if time.Since(started) >= supervisorSteady {
				backoff, failures = supervisorMinBackoff, 0
			}
			failures++
			if failures >= supervisorMaxFailures {
				slog.Error("supervisor: the server failed too many times in a row; giving up", "failures", failures, "err", logsafe.Text(waitErr))
				return code
			}
			delay = backoff
			backoff = min(backoff*2, supervisorMaxBackoff)
			slog.Error("supervisor: the server failed; starting it again", "err", logsafe.Text(waitErr), "in", delay)
		}
		select {
		case <-time.After(delay):
		case sig := <-signals:
			slog.Info("supervisor: signal while the server was down; exiting", "signal", logsafe.Text(sig))
			return 0
		}
	}
}

// exitCode is a finished command's exit status (1 when it didn't exit
// normally, as when killed by a signal).
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 {
		return ee.ExitCode()
	}
	return 1
}

// runHealthcheck asks the server on this machine's port whether it
// answers (KOReader's health check: no account needed, no database work)
// and returns the exit status for Docker's HEALTHCHECK.
func runHealthcheck(port string) int {
	c := http.Client{Timeout: 5 * time.Second}
	res, err := c.Get("http://127.0.0.1:" + port + "/kosync/healthcheck")
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck:", res.Status)
		return 1
	}
	return 0
}
