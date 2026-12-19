package main

import (
	"log/slog"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Go follows a container's CPU limit (GOMAXPROCS) but not its memory limit:
// without a limit the GC lets the heap grow to twice what's live, and the
// kernel kills the server before the GC works harder. setMemoryLimit sets
// Go's soft memory limit to 90% of the container's, unless GOMEMLIMIT is
// set (which Go applies itself, and which overrides this).

// cgroupMemoryFiles are where cgroup v2 and v1 give a container's limit.
var cgroupMemoryFiles = []string{
	"/sys/fs/cgroup/memory.max",
	"/sys/fs/cgroup/memory/memory.limit_in_bytes",
}

// cgroupMemoryLimit is the first limit found in files, 0 for none. cgroup
// v2 writes "max" for no limit; v1 writes a number near the largest int64.
func cgroupMemoryLimit(files []string) int64 {
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		s := strings.TrimSpace(string(raw))
		if s == "max" {
			return 0
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 || n >= 1<<60 {
			return 0
		}
		return n
	}
	return 0
}

func setMemoryLimit() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	limit := cgroupMemoryLimit(cgroupMemoryFiles)
	if limit == 0 {
		return
	}
	soft := limit / 10 * 9
	debug.SetMemoryLimit(soft)
	slog.Info("memory: Go's soft limit set from the container's (GOMEMLIMIT overrides)", "container_mib", limit>>20, "soft_limit_mib", soft>>20)
}

// Building the catalog and its pages (at startup, or when another program
// changed metadata.db) makes several times the catalog's size in garbage:
// ~500 MB at 68k books, for ~170 MB that stays. The GC frees it, but Go
// hands the freed pages back to the system only slowly, so an idle server
// would show that peak as its size for minutes. releaseMemorySoon gives
// them back once the build's follow-up work (caches, Discover) is done:
// one forced GC, off any request's path.
const releaseMemoryDelay = 30 * time.Second

var releaseMemory struct {
	sync.Mutex
	timer *time.Timer
}

func releaseMemorySoon() {
	releaseMemory.Lock()
	defer releaseMemory.Unlock()
	if releaseMemory.timer != nil {
		releaseMemory.timer.Reset(releaseMemoryDelay)
		return
	}
	releaseMemory.timer = time.AfterFunc(releaseMemoryDelay, debug.FreeOSMemory)
}
