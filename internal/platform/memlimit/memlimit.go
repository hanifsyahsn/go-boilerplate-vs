// Package memlimit gives the Go runtime a soft memory limit below the
// container's hard one (decision 0022 item 13). The limit covers all the
// memory the runtime manages (heap, goroutine stacks, its own structures).
//
// Without it the garbage collector only follows GOGC: the heap may grow to
// twice the live data before a collection, so a container with a memory limit
// is killed by the kernel (OOM) although a collection would have freed enough.
// With GOMEMLIMIT the collector works harder as the heap nears the limit. The
// container's limit is set once, in compose (APP_MEMORY_LIMIT); the app reads
// it from its cgroup, so there is no second number to keep in step.
package memlimit

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
)

// Share is the part of the container's limit given to the Go runtime: the
// rest is for what it doesn't count (OS thread stacks, the binary's pages, a
// tmpfs file, which the cgroup charges too) and for the collector to catch up.
// A route that spills big uploads into /tmp needs a lower share or more memory.
const Share = 0.9

// Source says where the limit came from.
type Source string

const (
	// SourceEnv: GOMEMLIMIT was set; the runtime already applied it.
	SourceEnv Source = "GOMEMLIMIT"
	// SourceCgroup: the container's memory limit, times Share.
	SourceCgroup Source = "cgroup"
	// SourceNone: no limit found (no container, or an unlimited one).
	SourceNone Source = "none"
)

// cgroup files holding the memory limit: v2, then v1.
var limitFiles = []string{"memory.max", "memory/memory.limit_in_bytes"}

// noLimitV1 is above any real limit: cgroup v1 reports "no limit" as a huge
// number (page-rounded math.MaxInt64), not as "max".
const noLimitV1 = int64(1) << 62

// Limit returns the cgroup's memory limit in bytes under root (normally
// /sys/fs/cgroup), or 0 when there is none.
func Limit(root string) (int64, error) {
	for _, name := range limitFiles {
		b, err := os.ReadFile(filepath.Join(root, name)) // #nosec G304 -- root is main's constant /sys/fs/cgroup (a test's temp dir), name one of limitFiles
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("memlimit: read %s: %w", name, err)
		}
		s := strings.TrimSpace(string(b))
		if s == "max" {
			return 0, nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("memlimit: %s holds %q: %w", name, s, err)
		}
		if n <= 0 || n >= noLimitV1 {
			return 0, nil
		}
		return n, nil
	}
	return 0, nil
}

// Apply sets the runtime's soft memory limit to Share of the cgroup's limit
// under root, unless GOMEMLIMIT is set (getenv), which the runtime has
// already applied and which wins. It returns the limit in force (0 = none)
// and where it came from.
func Apply(getenv func(string) string, root string) (int64, Source, error) {
	if getenv("GOMEMLIMIT") != "" {
		limit := debug.SetMemoryLimit(-1) // the runtime's value, read without changing it
		if limit == math.MaxInt64 {       // GOMEMLIMIT=off
			limit = 0
		}
		return limit, SourceEnv, nil
	}
	limit, err := Limit(root)
	if err != nil || limit == 0 {
		return 0, SourceNone, err
	}
	soft := int64(float64(limit) * Share)
	debug.SetMemoryLimit(soft)
	return soft, SourceCgroup, nil
}
