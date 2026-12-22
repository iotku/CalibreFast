//go:build slow

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The supervisor keeps the socket while the server restarts: a request
// sent just after the server stopped waits for the next one instead of
// being refused, and SIGTERM stops both cleanly.
//
// The test binary plays both parts: run with supervisorHelperEnv it's the
// supervisor (runSupervisor), which starts the same command again as its
// child; the child (supervisedChild) answers with its process ID and
// stops on /stop, as the Stop button does.
func TestSupervisorRestartKeepsSocket(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes; skipped with -short")
	}
	// Two addresses, as for -host with two; both open at once, so they differ.
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr, addr2 := free.Addr().String(), free2.Addr().String()
	free.Close()
	free2.Close()

	sup := exec.Command(os.Args[0], "-test.run=^TestSupervisorHelper$")
	sup.Env = append(os.Environ(), supervisorHelperEnv+"="+addr+","+addr2)
	sup.Stdout, sup.Stderr = os.Stderr, os.Stderr
	if err := sup.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sup.Process.Kill() })

	getFrom := func(addr, path string) string {
		t.Helper()
		c := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		res, err := c.Get("http://" + addr + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	get := func(path string) string { t.Helper(); return getFrom(addr, path) }
	// Wait for the supervisor to listen.
	for i := 0; ; i++ {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			c.Close()
			break
		}
		if i > 100 {
			t.Fatal("the supervisor never listened")
		}
		time.Sleep(50 * time.Millisecond)
	}

	first := get("/pid")
	get("/stop")
	second := get("/pid") // sent while the first server is stopping or gone
	if first == "" || second == "" || first == second {
		t.Fatalf("server process before and after a stop: %q, %q; want two different ones", first, second)
	}

	if on2 := getFrom(addr2, "/pid"); on2 != second {
		t.Errorf("the second address is answered by %q, want %q", on2, second)
	}

	if err := sup.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- sup.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("supervisor after SIGTERM: %v, want exit 0", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the supervisor didn't exit after SIGTERM")
	}
	if pid, _ := strconv.Atoi(second); pid > 0 && syscall.Kill(pid, 0) == nil {
		t.Errorf("the server (pid %d) is still running after the supervisor exited", pid)
	}
}

const supervisorHelperEnv = "CALIBREFAST_TEST_SUPERVISOR"

// TestSupervisorHelper is the supervisor, or its server, for the test
// above; it does nothing in a normal run.
func TestSupervisorHelper(t *testing.T) {
	addr := os.Getenv(supervisorHelperEnv)
	if addr == "" {
		t.Skip("helper process for TestSupervisorRestartKeepsSocket")
	}
	if !supervisedChild() {
		var addrs []listenAddr
		for _, a := range strings.Split(addr, ",") {
			addrs = append(addrs, listenAddr{"tcp", a})
		}
		os.Exit(runSupervisor(addrs))
	}
	lns, err := supervisorListeners()
	if err != nil || len(lns) != 2 {
		fmt.Fprintln(os.Stderr, "child: not two sockets from the supervisor:", err)
		os.Exit(3)
	}
	stop := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/pid", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, os.Getpid())
	})
	mux.HandleFunc("/stop", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "stopping")
		close(stop)
	})
	srv := &http.Server{Handler: mux}
	for _, ln := range lns {
		go func() { _ = srv.Serve(ln) }()
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	select {
	case <-stop:
		// As the server does: stop accepting at once, let the answer out.
		_ = srv.Shutdown(context.Background())
		os.Exit(0)
	case sig := <-sigs:
		_ = srv.Close()
		if !strings.Contains(sig.String(), "terminated") {
			os.Exit(4)
		}
		os.Exit(0)
	}
}
