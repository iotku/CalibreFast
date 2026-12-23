package main

// Stopping the server cleanly. SIGINT/SIGTERM (Ctrl-C, systemctl stop) and
// an admin's Stop button (/admin/server) end the same way: no new
// connections, requests in progress finish (up to shutdownTimeout), the
// handlers of any cut off finish what they were doing (up to handlerGrace),
// the databases close, and the process exits 0.
//
// Coming back is the service manager's job: the systemd unit in
// deploy/systemd/ restarts it (Restart=always), pulling and rebuilding
// first (docs/DEPLOY.md). Without systemd, -supervise does the same
// (supervise.go): the Docker image runs that way.
//
// Under systemd socket activation (deploy/systemd/calibrefast.socket)
// systemd holds the listening socket and hands it over (systemdListener),
// so while the server restarts new connections wait in the kernel's queue
// instead of being refused.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/iotku/CalibreFast/pkg/logsafe"
)

// shutdownTimeout is how long requests in progress (a download, an
// upload) get to finish once a stop is asked for; then they're cut off.
const shutdownTimeout = 30 * time.Second

// handlerGrace is how long, after the connections still open at
// shutdownTimeout are cut, their handlers get to return before the
// databases close. Cutting a connection doesn't stop its handler: one
// partway through saving (an upload's files, then its database rows)
// carries on, and closing the databases under it would leave the work half
// done. Their requests' contexts are cancelled, so most return at once.
const handlerGrace = 15 * time.Second

// running counts the handlers in progress (trackHandlers), so stopping can
// wait for them, and names them for the log if they don't finish.
var running = struct {
	sync.Mutex
	next uint64
	reqs map[uint64]string
	done chan struct{} // closed when reqs empties, while someone waits
}{reqs: map[uint64]string{}}

// trackHandlers counts h's calls in running while they run.
func trackHandlers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Lock()
		running.next++
		id := running.next
		running.reqs[id] = r.Method + " " + loggedPath(r.URL.Path)
		running.Unlock()
		defer func() {
			running.Lock()
			delete(running.reqs, id)
			if len(running.reqs) == 0 && running.done != nil {
				close(running.done)
				running.done = nil
			}
			running.Unlock()
		}()
		h.ServeHTTP(w, r)
	})
}

// waitForHandlers waits until no handler is running, or until deadline.
// It returns the ones still running then ("POST /api/upload"), sorted.
func waitForHandlers(deadline time.Time) []string {
	running.Lock()
	if len(running.reqs) == 0 {
		running.Unlock()
		return nil
	}
	if running.done == nil {
		running.done = make(chan struct{})
	}
	done := running.done
	running.Unlock()

	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
	}
	running.Lock()
	defer running.Unlock()
	left := make([]string, 0, len(running.reqs))
	for _, what := range running.reqs {
		left = append(left, what)
	}
	sort.Strings(left)
	return left
}

// stopRequests carries why the server should stop (the admin who asked).
var stopRequests = make(chan string, 1)

// requestStop asks serve to stop; a second ask while one is pending is dropped.
func requestStop(why string) {
	select {
	case stopRequests <- why:
	default:
	}
}

// serve runs the HTTP server until it's asked to stop (a signal, or an
// admin), then shuts it down cleanly and closes the databases.
func serve(addrs []listenAddr, h http.Handler) {
	// ReadHeaderTimeout and IdleTimeout stop slowloris / idle sockets from
	// holding connections forever, without cutting off legitimate large book
	// uploads, downloads, backups, or slow CPU TTS responses.
	srv := &http.Server{
		Handler:           trackHandlers(h),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 20,
		Protocols:         serverProtocols(),
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	lns, from, err := passedListeners()
	switch {
	case err != nil:
		fatal("passed listening socket", "err", logsafe.Text(err))
	case lns != nil:
		slog.Info("listening", "addr", logsafe.Text(listenerAddrs(lns)), "socket_from", logsafe.Text(from))
	default:
		if lns, err = listenAll(addrs); err != nil {
			fatal("can't listen", "err", logsafe.Text(err)) // port in use, not this machine's address, …
		}
		slog.Info("listening", "addr", logsafe.Text(listenerAddrs(lns)))
	}

	prunerCtx, stopPruner := context.WithCancel(context.Background())
	prunerDone := startSessionPruner(prunerCtx)

	served := make(chan error, len(lns))
	for _, ln := range lns {
		go func() { served <- srv.Serve(ln) }()
	}

	var why string
	select {
	case err := <-served:
		fatal("server", "err", logsafe.Text(err))
	case sig := <-signals:
		why = "signal " + sig.String()
	case why = <-stopRequests:
	}
	signal.Stop(signals) // a second Ctrl-C kills it the usual way

	slog.Info("stopping: finishing requests in progress", "why", logsafe.Text(why))
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("requests still running at the shutdown timeout, closing them", "timeout", shutdownTimeout, "err", logsafe.Text(err))
		_ = srv.Close()
	}
	for range lns {
		if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server", "err", logsafe.Text(err))
		}
	}
	// Cut-off connections' handlers may still be saving something.
	if left := waitForHandlers(time.Now().Add(handlerGrace)); len(left) > 0 {
		slog.Error("handlers still running after the grace period, closing the databases under them (their next query fails)", "grace", handlerGrace, "running", logsafe.Text(strings.Join(left, ", ")))
	}
	stopPruner()
	<-prunerDone
	stopBulkEdits(time.Now().Add(shutdownTimeout))          // bulk_queue.go
	stopHardcover(time.Now().Add(5 * time.Second))          // hardcover.go
	stopHardcoverSync(time.Now().Add(5 * time.Second))      // internal/hardcoversync/sync.go
	imports.stopItemWriter(time.Now().Add(shutdownTimeout)) // imports_edit_queue.go
	closeDatabases()
	slog.Info("stopped")
}

// cleartextHTTP2: -http2-cleartext.
var cleartextHTTP2 = true

// serverProtocols: HTTP/1.1, and unless -http2-cleartext=false, HTTP/2
// without TLS (h2c). Browsers only speak HTTP/2 over TLS, so this is for the
// proxy in front (Caddy's h2c transport, Traefik's h2c:// servers; not
// cloudflared, whose HTTP/2 to the origin needs TLS): one
// connection carries all of a page's covers at once instead of a handful of
// HTTP/1.1 connections taking turns. Only prior knowledge: Go never honours an
// "Upgrade: h2c" header, so a request a proxy passes through can't switch a
// connection to HTTP/2 under it (h2c smuggling).
func serverProtocols() *http.Protocols {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(cleartextHTTP2)
	return p
}

// passedListeners are the listening sockets systemd or the supervisor
// (supervise.go) passed in, and which of them, or nil when there are none.
func passedListeners() ([]net.Listener, string, error) {
	if lns, err := systemdListeners(); lns != nil || err != nil {
		return lns, "systemd; -host and -port are not used", err
	}
	lns, err := supervisorListeners()
	return lns, "the supervisor", err
}

// systemdListeners are the listening sockets systemd passed in (socket
// activation: LISTEN_PID is this process and LISTEN_FDS how many, one for
// each ListenStream), or nil when there are none. The variables are cleared
// so a child process can't take them for its own.
func systemdListeners() ([]net.Listener, error) {
	pid, fds := os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS")
	os.Unsetenv("LISTEN_PID")
	os.Unsetenv("LISTEN_FDS")
	os.Unsetenv("LISTEN_FDNAMES")
	if pid == "" || pid != strconv.Itoa(os.Getpid()) {
		return nil, nil
	}
	n, err := strconv.Atoi(fds)
	if err != nil || n < 1 {
		return nil, nil
	}
	return passedSockets(n, "systemd")
}

func closeDatabases() {
	if appDB != nil {
		logErr(appDB.Close(), "close app database")
	}
	if calibreDB != nil {
		logErr(calibreDB.Close(), "close metadata.db")
	}
}

// underSystemd: systemd sets INVOCATION_ID for the processes of a unit,
// so a stopped server will be started again (with Restart=always).
func underSystemd() bool { return os.Getenv("INVOCATION_ID") != "" }

// restartManager is what starts this server again when it stops:
// "systemd", "supervisor" (-supervise, as in the Docker image), or "".
func restartManager() string {
	switch {
	case underSystemd():
		return "systemd"
	case supervisedChild():
		return "supervisor"
	}
	return ""
}

// buildRevision is the commit the binary was built from ("" when unknown),
// with "+" when the checkout had uncommitted changes.
func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev, at string
	dirty := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.time":
			at = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if rev != "" && dirty {
		rev += "+"
	}
	if rev != "" && at != "" {
		rev += " (" + at + ")"
	}
	return rev
}

type serverPageData struct {
	Title          string
	Revision       string
	Started        string
	Uptime         string
	Manager        string // what starts the server again when it stops: "systemd", "supervisor" or ""
	GoVersion      string
	Storage        []storageMeter
	Measuring      bool     // the backups and the Recycling Bin aren't measured yet (folder_sizes.go)
	FolderWarnings []string // the backups or the Recycling Bin past their limit
	Budgets        []apiBudget
	TTSUsage       ttsUsageView
	Backups        backupView
	Health         healthView // health.go
	RefreshMS      int64      // how often the page asks for serverLive
	NoUpdate       string     // why Update isn't offered (server_update.go), or ""
}

// serverData is what the Server page shows. Cheap enough to build every
// few seconds: build info and the limiters' counts are in memory, and
// serverStorage measures the disks at most every storageTTL.
func serverData() serverPageData {
	now := time.Now()
	started := time.Unix(0, serverStarted)
	info, _ := debug.ReadBuildInfo()
	goVersion := ""
	if info != nil {
		goVersion = info.GoVersion
	}
	backups := backupData()
	checkFolderSizes()
	folders := lastFolderSizes()
	return serverPageData{
		Title:          SiteTitle,
		Revision:       buildRevision(),
		Started:        started.Format("2006-01-02 15:04:05"),
		Uptime:         now.Sub(started).Round(time.Second).String(),
		Manager:        restartManager(),
		GoVersion:      goVersion,
		Storage:        serverStorage(),
		Measuring:      folders == nil,
		FolderWarnings: folderWarnings(folders),
		Budgets:        apiBudgets(now),
		TTSUsage:       ttsUsage.snapshot(loadTTSConfig()),
		Backups:        backups,
		Health:         healthData(now, backups),
		RefreshMS:      serverRefresh.Milliseconds(),
		NoUpdate:       updateAvailable(),
	}
}

// serverRefresh is how often the Server page asks for serverLive.
const serverRefresh = 5 * time.Second

// GET /admin/server: what's running, and the Stop button.
func serverPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	logErr(templates.ExecuteTemplate(w, "admin-server.html", serverData()), "render admin-server")
}

// GET /admin/server/live: the page's sections that change on their own
// (uptime, API budgets, storage), for the page to swap in every
// serverRefresh (web/admin-server.ts).
func serverLive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	logErr(templates.ExecuteTemplate(w, "server-live-all", serverData()), "render server-live")
}

// POST /api/admin/server/stop: stop the server cleanly. Admins only: the
// route is behind requireAdminUser, so editors, users and visitors get a 404.
func serverStopHandler(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	slog.InfoContext(r.Context(), "admin asked the server to stop", "admin", logsafe.Text(u.Username))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]bool{"stopping": true, "restarts": restartManager() != ""})
	// Shutdown waits for this request to finish, so the answer gets out.
	requestStop("asked by admin " + u.Username)
}
