package main

// -supervise: restarts that don't refuse connections, without systemd.
//
// The supervisor opens the listening socket once and runs the server as a
// child process (this same binary, the same arguments), handing it the
// socket as file descriptor 3 (one for each -host, 3 and up). When the server stops (an admin's Stop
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
	listenFDEnv   = "CALIBREFAST_LISTEN_FD"  // the first passed socket: 3
	listenFDsEnv  = "CALIBREFAST_LISTEN_FDS" // how many, from there on (absent: 1)
)

// supervisedChild: this process is a server the supervisor started, and
// started again when it stops.
func supervisedChild() bool { return os.Getenv(supervisedEnv) == "1" }

// supervisorListeners are the sockets the supervisor passed in, or nil when
// there are none. The variables are cleared so a child process can't take
// them for its own.
func supervisorListeners() ([]net.Listener, error) {
	fd, count := os.Getenv(listenFDEnv), os.Getenv(listenFDsEnv)
	os.Unsetenv(listenFDEnv)
	os.Unsetenv(listenFDsEnv)
	if fd == "" || !supervisedChild() {
		return nil, nil
	}
	if fd != strconv.Itoa(firstPassedFD) {
		return nil, fmt.Errorf("%s=%q: not a passed descriptor", listenFDEnv, fd)
	}
	n := 1 // a supervisor from before -host passes one, and no count
	if count != "" {
		var err error
		if n, err = strconv.Atoi(count); err != nil || n < 1 {
			return nil, fmt.Errorf("%s=%q: not a number of sockets", listenFDsEnv, count)
		}
	}
	return passedSockets(n, "the supervisor")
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

// runSupervisor listens on addrs and keeps a server running on them until
// it's told to stop. It returns the exit status.
func runSupervisor(addrs []listenAddr) int {
	lns, err := listenAll(addrs)
	if err != nil {
		slog.Error("supervisor", "err", logsafe.Text(err))
		return 1
	}
	var socks []*os.File // copies the child inherits; lns stay open here
	for _, ln := range lns {
		tl, ok := ln.(*net.TCPListener)
		if !ok {
			slog.Error("supervisor: not a TCP socket", "addr", logsafe.Text(ln.Addr()))
			return 1
		}
		sock, err := tl.File()
		if err != nil {
			slog.Error("supervisor", "err", logsafe.Text(err))
			return 1
		}
		socks = append(socks, sock)
	}
	exe, err := os.Executable()
	if err != nil {
		slog.Error("supervisor", "err", logsafe.Text(err))
		return 1
	}
	slog.Info("supervisor: listening on", "addr", logsafe.Text(listenerAddrs(lns)))

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	backoff, failures := supervisorMinBackoff, 0
	for {
		cmd := exec.Command(exe, os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.ExtraFiles = socks // descriptors 3 and up (firstPassedFD)
		ownProcessGroup(cmd)
		cmd.Env = append(os.Environ(), supervisedEnv+"=1", listenFDEnv+"="+strconv.Itoa(firstPassedFD), listenFDsEnv+"="+strconv.Itoa(len(socks)))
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

// runHealthcheck asks the server on -host and -port whether it answers and
// returns the exit status for Docker's HEALTHCHECK.
func runHealthcheck(addrs []listenAddr) int {
	if err := askHealth(addrs, 5*time.Second); err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	return 0
}
