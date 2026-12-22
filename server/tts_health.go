package main

// Whether the server's speech engine can be reached, so that a reader isn't
// kept waiting on one that's off: a connection that fails is given up on
// within seconds, remembered, and answered with 503 (the reader reads on with
// the browser's voice and asks GET /api/tts/status until the engine is back).

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const (
	ttsDialTimeout  = 3 * time.Second
	ttsTLSTimeout   = 1500 * time.Millisecond // with the dial, under 5 s
	ttsProbeTimeout = 4 * time.Second
	ttsProbeEvery   = 2 * time.Second // a down engine's answer is reused this long
)

// ttsTransport dials afresh for every request: on a kept connection, an engine
// whose machine went away would only be noticed when the whole request timed out.
func ttsTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: ttsDialTimeout}).DialContext
	t.TLSHandshakeTimeout = ttsTLSTimeout
	t.DisableKeepAlives = true
	return t
}

var ttsHealth struct {
	sync.Mutex
	down    string // the base URL that couldn't be reached; "" when none
	checked time.Time
	probing sync.Mutex // one probe at a time; the rest use its answer
}

func setTTSDown(base string, down bool) {
	ttsHealth.Lock()
	defer ttsHealth.Unlock()
	if down {
		if ttsHealth.down != base {
			slog.Warn("read aloud: the engine can't be reached")
		}
		ttsHealth.down, ttsHealth.checked = base, time.Now()
	} else if ttsHealth.down == base {
		ttsHealth.down = ""
		slog.Info("read aloud: the engine is back")
	}
}

// ttsGatewayDown: a proxy in front of the engine saying it isn't there.
func ttsGatewayDown(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

// ttsEngineUp: true unless the engine is known to be down and, asked again
// (at most every ttsProbeEvery), still is.
func ttsEngineUp(c ttsConfig) bool {
	state := func() (down, fresh bool) {
		ttsHealth.Lock()
		defer ttsHealth.Unlock()
		return ttsHealth.down == c.URL, time.Since(ttsHealth.checked) < ttsProbeEvery
	}
	if down, fresh := state(); !down || fresh {
		return !down
	}
	ttsHealth.probing.Lock()
	defer ttsHealth.probing.Unlock()
	if down, fresh := state(); !down || fresh {
		return !down
	}
	up := probeTTSEngine(c)
	setTTSDown(c.URL, !up)
	return up
}

// probeTTSEngine: any answer will do, but a gateway's. Not tied to a request's
// context: a reader who stops waiting says nothing about the engine.
func probeTTSEngine(c ttsConfig) bool {
	ctx, cancel := context.WithTimeout(context.Background(), ttsProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+"/audio/voices?model="+url.QueryEscape(ttsModel(c)), nil)
	if err != nil {
		return false
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	res, err := ttsHTTP.Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return !ttsGatewayDown(res.StatusCode)
}

// GET /api/tts/status: {"up": bool}, for a reader that fell back to the
// browser's voice and wants the server's again.
func ttsStatusHandler(w http.ResponseWriter, r *http.Request) {
	c := loadTTSConfig()
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{"up": c.on() && ttsEngineUp(c)})
}
