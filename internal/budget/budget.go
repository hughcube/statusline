// Package budget bounds the optional work a single status-line frame is allowed
// to do.
//
// The host runs this binary on a hook and silently drops a frame that takes too
// long: the cost is not a wrong line, it is no line at all. Everything below the
// "draw the line" minimum — spawning a background worker, counting MCP servers,
// writing an observation — is therefore skippable once a frame has already spent
// its budget. Fast frames (the norm) never notice.
//
// The clock starts in main, before argument parsing, so the budget covers the
// whole process, not just the rendering call.
package budget

import (
	"os"
	"strconv"
	"sync"
	"time"
)

// defaultLimit is deliberately generous: a healthy frame finishes in a few
// milliseconds, so this only ever trips on a frame that is already in trouble.
const defaultLimit = 400 * time.Millisecond

var (
	mu      sync.Mutex
	started = time.Now()
	limit   = defaultLimit
	spawned bool
)

// Frame marks the start of one frame. Called from main.
func Frame() {
	mu.Lock()
	started = time.Now()
	limit = readLimit()
	spawned = false
	mu.Unlock()
}

// Allow reports whether optional work may still run in this frame.
func Allow() bool {
	mu.Lock()
	elapsed := time.Since(started)
	mu.Unlock()
	return elapsed < limitOf()
}

// AllowSpawn reports whether this frame may start a background worker.
//
// At most one per frame: two detached children doing disk I/O at the same time
// compete with the frame the host is timing, and that is exactly the tail we are
// trying to remove. The caller releases its lock when this returns false, so the
// next frame retries.
func AllowSpawn() bool {
	if !Allow() {
		return false
	}
	mu.Lock()
	defer mu.Unlock()
	if spawned {
		return false
	}
	spawned = true
	return true
}

// limitOf returns the budget this frame runs under.
func limitOf() time.Duration {
	mu.Lock()
	defer mu.Unlock()
	return limit
}

// readLimit parses STATUSLINE_BUDGET_MS; invalid values fall back to the default
// so a typo can never make every frame skip its work.
func readLimit() time.Duration {
	v := os.Getenv("STATUSLINE_BUDGET_MS")
	if v == "" {
		return defaultLimit
	}
	ms, err := strconv.Atoi(v)
	if err != nil || ms <= 0 {
		return defaultLimit
	}
	return time.Duration(ms) * time.Millisecond
}
