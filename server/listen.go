package main

// Where the server listens: -host and -port, or the sockets systemd or the
// supervisor (supervise.go) passed in, which replace both.

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"
)

// listenHosts: -host. "": every interface.
var listenHosts string

// listenAddr is an address to listen on, as net.Listen takes it.
type listenAddr struct{ network, addr string }

// parseListenAddrs is where to listen for -host (addresses separated by
// commas) and -port. An IPv4 address gets IPv4 only and an IPv6 one IPv6
// only: Go's plain "tcp" would take 0.0.0.0 for every IPv6 address too, and
// "0.0.0.0,::" for the same socket twice.
func parseListenAddrs(hosts, port string) ([]listenAddr, error) {
	if strings.TrimSpace(hosts) == "" {
		return []listenAddr{{"tcp", ":" + port}}, nil
	}
	var out []listenAddr
	seen := map[netip.Addr]bool{}
	for _, h := range strings.Split(hosts, ",") {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		ip, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(h, "["), "]"))
		if err != nil {
			return nil, fmt.Errorf("%q isn't an IP address (such as 127.0.0.1 or ::1; the port goes in -port)", h)
		}
		ip = ip.Unmap()
		if seen[ip] {
			continue
		}
		seen[ip] = true
		network := "tcp6"
		if ip.Is4() {
			network = "tcp4"
		}
		out = append(out, listenAddr{network, net.JoinHostPort(ip.String(), port)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%q names no address", hosts)
	}
	return out, nil
}

// listenAll opens every address, or none: one that can't be had is an error,
// not a server quietly missing from it.
func listenAll(addrs []listenAddr) ([]net.Listener, error) {
	var lns []net.Listener
	for _, a := range addrs {
		ln, err := net.Listen(a.network, a.addr)
		if err != nil {
			for _, l := range lns {
				l.Close()
			}
			return nil, err
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

// firstPassedFD: passed sockets are descriptors 3, 4, ….
const firstPassedFD = 3

// maxPassedFDs bounds the count a passed variable may claim.
const maxPassedFDs = 64

// passedSockets takes n sockets passed as descriptors from firstPassedFD on.
func passedSockets(n int, from string) ([]net.Listener, error) {
	if n > maxPassedFDs {
		return nil, fmt.Errorf("%d sockets from %s: at most %d", n, from, maxPassedFDs)
	}
	var lns []net.Listener
	for i := range n {
		f := os.NewFile(uintptr(firstPassedFD+i), from+" socket")
		ln, err := net.FileListener(f)
		f.Close() // FileListener has its own copy
		if err != nil {
			for _, l := range lns {
				l.Close()
			}
			return nil, fmt.Errorf("socket from %s: %w", from, err)
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

func listenerAddrs(lns []net.Listener) string {
	var s []string
	for _, ln := range lns {
		s = append(s, ln.Addr().String())
	}
	return strings.Join(s, ", ")
}

// healthURLs: where a server listening on addrs can be asked, from this
// machine, whether it answers.
func healthURLs(addrs []listenAddr) []string {
	var urls []string
	for _, a := range addrs {
		host, port, err := net.SplitHostPort(a.addr)
		if err != nil {
			continue
		}
		switch host {
		case "", "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		// A zone's % is written %25 in a URL.
		urls = append(urls, "http://"+strings.ReplaceAll(net.JoinHostPort(host, port), "%", "%25")+"/kosync/healthcheck")
	}
	return urls
}

// askHealth asks a server on addrs whether it answers (KOReader's health
// check: no account needed, no database work): nil once any address does,
// else why the last didn't. timeout is for all of them together.
func askHealth(addrs []listenAddr, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// Straight to the server, never through HTTP_PROXY.
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	last := fmt.Errorf("no address to ask")
	for _, u := range healthURLs(addrs) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			last = err
			continue
		}
		res, err := client.Do(req)
		if err != nil {
			last = err
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<10))
		res.Body.Close()
		if res.StatusCode == http.StatusOK {
			return nil
		}
		last = fmt.Errorf("%s: %s", u, res.Status)
	}
	return last
}
