package main

import (
	"net/http/httptest"
	"testing"
)

// The visitor's address behind trusted proxies: read from the right of
// X-Forwarded-For, skipping trusted ones; never from a header sent by
// anyone else.
func TestClientIPTrustedProxies(t *testing.T) {
	orig := trustedProxies
	t.Cleanup(func() { trustedProxies = orig })

	var err error
	if trustedProxies, err = parseTrustedProxies("127.0.0.1, 172.20.0.0/16 ::1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, remote string
		xff          []string
		want         string
	}{
		{"no proxy, no header", "203.0.113.9:5000", nil, "203.0.113.9"},
		{"untrusted peer's header is ignored", "203.0.113.9:5000", []string{"198.51.100.1"}, "203.0.113.9"},
		{"through the proxy", "172.20.0.5:40000", []string{"198.51.100.1"}, "198.51.100.1"},
		{"spoofed left part is skipped", "172.20.0.5:40000", []string{"10.9.9.9, 198.51.100.1"}, "198.51.100.1"},
		{"two trusted proxies", "127.0.0.1:40000", []string{"198.51.100.1, 172.20.0.5"}, "198.51.100.1"},
		{"header split over lines", "172.20.0.5:40000", []string{"6.6.6.6", "198.51.100.1"}, "198.51.100.1"},
		{"with ports and IPv6", "[::1]:40000", []string{"[2001:db8::7]:4711"}, "2001:db8::7"},
		{"IPv4-mapped peer", "[::ffff:172.20.0.5]:40000", []string{"198.51.100.1"}, "198.51.100.1"},
		{"proxy without the header", "172.20.0.5:40000", nil, "172.20.0.5"},
		{"only trusted hops", "172.20.0.5:40000", []string{"127.0.0.1"}, "127.0.0.1"},
		{"garbage stops the walk", "172.20.0.5:40000", []string{"198.51.100.1, nonsense"}, "172.20.0.5"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := clientIP(r); got != c.want {
			t.Errorf("%s: clientIP = %q, want %q", c.name, got, c.want)
		}
	}

	// Without -trusted-proxies, nobody's header counts.
	trustedProxies = nil
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("X-Forwarded-For", "198.51.100.1")
	if got := clientIP(r); got != "127.0.0.1" {
		t.Errorf("no trusted proxies: clientIP = %q, want the connection's address", got)
	}

	if _, err := parseTrustedProxies("172.20.0.0/16, proxy.example"); err == nil {
		t.Error("a host name: no error, want one (addresses and ranges only)")
	}
}
