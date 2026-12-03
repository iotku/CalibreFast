package main

// The visitor's address, for the limits per address (sign-in attempts,
// KOReader and OPDS sign-ins, one-time links). Behind a reverse proxy every
// request comes from the proxy, so those limits would count everyone
// together; -trusted-proxies names the proxies, and for requests from one
// of them the address comes from X-Forwarded-For instead.
//
// X-Forwarded-For is whatever the client sent plus what each proxy
// appended, so only its right end is reliable: it's read from the right,
// skipping trusted proxies, and the first address that isn't one is the
// visitor. A client can put anything on the left; it never gets used. A
// request that doesn't come from a trusted proxy keeps its own address,
// whatever its headers say.

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// trustedProxies are the reverse proxies whose X-Forwarded-For counts
// (-trusted-proxies); none by default.
var trustedProxies []netip.Prefix

// parseTrustedProxies reads -trusted-proxies: addresses or CIDR ranges,
// separated by commas or spaces ("127.0.0.1, 172.20.0.0/16").
func parseTrustedProxies(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, fmt.Errorf("-trusted-proxies: %q is neither an address nor a CIDR range", f)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

func isTrustedProxy(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range trustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// clientIP is the visitor's address: the connection's, or for a request
// from a trusted proxy, the nearest address in X-Forwarded-For that isn't
// one of the trusted proxies.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || len(trustedProxies) == 0 || !isTrustedProxy(peer) {
		return host
	}
	nearest := peer.Unmap()
	var hops []string
	for _, h := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(h, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := forwardedAddr(hops[i])
		if !ok {
			break // nothing left of a hop that can't be read counts
		}
		if !isTrustedProxy(a) {
			return a.String()
		}
		nearest = a
	}
	return nearest.String()
}

// forwardedAddr reads one X-Forwarded-For entry: an address, perhaps with
// a port ("203.0.113.7:4711", "[2001:db8::1]:4711").
func forwardedAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), true
	}
	return netip.Addr{}, false
}
