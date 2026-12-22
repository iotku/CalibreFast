package main

import (
	"fmt"
	"net"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestParseListenAddrs(t *testing.T) {
	for hosts, want := range map[string][]listenAddr{
		"":                         {{"tcp", ":8080"}},
		"0.0.0.0":                  {{"tcp4", "0.0.0.0:8080"}},
		"0.0.0.0,::":               {{"tcp4", "0.0.0.0:8080"}, {"tcp6", "[::]:8080"}},
		"127.0.0.1, 192.168.1.5":   {{"tcp4", "127.0.0.1:8080"}, {"tcp4", "192.168.1.5:8080"}},
		"[::1],::1,fe80::1%en0,":   {{"tcp6", "[::1]:8080"}, {"tcp6", "[fe80::1%en0]:8080"}},
		"::ffff:10.0.0.1,10.0.0.1": {{"tcp4", "10.0.0.1:8080"}},
	} {
		if got, err := parseListenAddrs(hosts, "8080"); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, %v; want %v", hosts, got, err, want)
		}
	}
	for _, bad := range []string{"localhost", "127.0.0.1:8080", "10.0.0.0/8", "example.com,127.0.0.1", ","} {
		if got, err := parseListenAddrs(bad, "8080"); err == nil {
			t.Errorf("%q: taken as %v", bad, got)
		}
	}
}

func TestHealthURLs(t *testing.T) {
	addrs, err := parseListenAddrs("0.0.0.0,::,192.168.1.5,fe80::1%en0", "81")
	if err != nil {
		t.Fatal(err)
	}
	const p = "/kosync/healthcheck"
	want := []string{"http://127.0.0.1:81" + p, "http://[::1]:81" + p, "http://192.168.1.5:81" + p, "http://[fe80::1%25en0]:81" + p}
	if got := healthURLs(addrs); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// All the addresses are listened on, or none; and the health check finds a
// server on any of them.
func TestListenAll(t *testing.T) {
	addrs, err := parseListenAddrs("127.0.0.1,::1", "0")
	if err != nil {
		t.Fatal(err)
	}
	lns, err := listenAll(addrs)
	if err != nil {
		t.Skip("no IPv6 loopback here:", err)
	}
	if len(lns) != 2 {
		t.Fatalf("%d listeners, want 2", len(lns))
	}
	lns[0].Close()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") })}
	go func() { _ = srv.Serve(lns[1]) }()
	defer srv.Close()
	used := listenAddr{"tcp6", lns[1].Addr().String()}
	if err := askHealth([]listenAddr{{"tcp4", lns[0].Addr().String()}, used}, 5*time.Second); err != nil {
		t.Errorf("health: %v", err)
	}

	free, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free.Close()
	first := listenAddr{"tcp4", free.Addr().String()}
	if _, err := listenAll([]listenAddr{first, used}); err == nil {
		t.Fatal("an address in use was no error")
	}
	again, err := listenAll([]listenAddr{first})
	if err != nil {
		t.Fatalf("the first address wasn't let go: %v", err)
	}
	again[0].Close()
}
