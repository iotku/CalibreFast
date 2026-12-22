//go:build unix && slow

package main

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Sockets passed as systemd does (descriptors 3 and 4, one per ListenStream,
// LISTEN_PID set to the process's own pid by the time it runs) are the ones
// the server accepts on.
func TestSystemdListenerPassed(t *testing.T) {
	if os.Getenv("CF_SYSTEMD_LISTENER_CHILD") == "1" {
		lns, err := systemdListeners()
		if err != nil || len(lns) != 2 {
			os.Stdout.WriteString("not two listeners\n")
			os.Exit(1)
		}
		for _, ln := range lns {
			c, err := ln.Accept()
			if err != nil {
				os.Exit(1)
			}
			c.Write([]byte("ok\n"))
			c.Close()
		}
		os.Exit(0)
	}

	var addrs []string
	var files []*os.File
	for range 2 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		f, err := ln.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		addrs, files = append(addrs, ln.Addr().String()), append(files, f)
		ln.Close() // the child holds its own copy, as systemd and the service do
	}

	// exec keeps the shell's pid, so $$ is the test binary's pid, as
	// systemd's LISTEN_PID is the service's.
	cmd := exec.Command("/bin/sh", "-c", `LISTEN_PID=$$ LISTEN_FDS=2 exec "$0" -test.run='^TestSystemdListenerPassed$'`, os.Args[0])
	cmd.Env = append(os.Environ(), "CF_SYSTEMD_LISTENER_CHILD=1")
	cmd.ExtraFiles = files // descriptors 3 and 4
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()

	for _, addr := range addrs {
		conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || line != "ok\n" {
			t.Fatalf("child answered %q, %v", line, err)
		}
	}
}
