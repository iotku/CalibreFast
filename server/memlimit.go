package main

import (
	"log"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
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
	log.Printf("memory: container limit %d MiB, Go's soft limit set to %d MiB (GOMEMLIMIT overrides)", limit>>20, soft>>20)
}
