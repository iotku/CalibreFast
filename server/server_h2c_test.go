package main

import (
	"net"
	"net/http"
	"testing"
)

// TestServerSpeaksH2C: a proxy can send HTTP/2 without TLS (prior knowledge),
// HTTP/1.1 still works, and -http2-cleartext=false turns HTTP/2 off.
func TestServerSpeaksH2C(t *testing.T) {
	defer func(was bool) { cleartextHTTP2 = was }(cleartextHTTP2)
	get := func(protos func(*http.Protocols)) (string, error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Protocols: serverProtocols(), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(r.Proto))
		})}
		go func() { _ = srv.Serve(ln) }()
		defer srv.Close()
		p := new(http.Protocols)
		protos(p)
		c := &http.Client{Transport: &http.Transport{Protocols: p}}
		defer c.CloseIdleConnections()
		resp, err := c.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		return resp.Proto, nil
	}
	h2 := func(p *http.Protocols) { p.SetUnencryptedHTTP2(true) }
	h1 := func(p *http.Protocols) { p.SetHTTP1(true) }

	cleartextHTTP2 = true
	if got, err := get(h2); err != nil || got != "HTTP/2.0" {
		t.Errorf("h2c: %q, %v; want HTTP/2.0", got, err)
	}
	if got, err := get(h1); err != nil || got != "HTTP/1.1" {
		t.Errorf("HTTP/1.1: %q, %v", got, err)
	}
	cleartextHTTP2 = false
	if got, err := get(h2); err == nil {
		t.Errorf("h2c with -http2-cleartext=false: %q, want an error", got)
	}
	if got, err := get(h1); err != nil || got != "HTTP/1.1" {
		t.Errorf("HTTP/1.1 with -http2-cleartext=false: %q, %v", got, err)
	}
}
