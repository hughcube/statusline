// Package budget bounds the work a single status-line frame is allowed to do.
//
// The host runs this binary on a hook and silently drops a frame that takes too
// long: the cost is not a wrong line, it is no line at all. Everything below the
// "draw the line" minimum — spawning a background worker, counting MCP servers,
// writing an observation — is therefore skippable once a frame has already spent
// its budget. Fast frames (the norm) never notice.
//
// The clock starts in main, before the payload is read, so the budget covers the
// whole frame rather than just the rendering call.
package budget

import (
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// defaultLimit is deliberately generous: a healthy frame finishes in a few
// milliseconds, so this only ever trips on a frame that is already in trouble.
const defaultLimit = 400 * time.Millisecond

// defaultHostLimit is the wall clock the host gives one status-line frame before
// it drops the line outright. CodeBuddy spawns the command with a 5s timeout and
// hides the whole bar when it expires; its log recorded 311 such drops in six
// days on a loaded Windows machine. STATUSLINE_HOST_LIMIT_MS only exists for a
// host whose contract differs.
const defaultHostLimit = 5000 * time.Millisecond

// spawnReserve is what one process creation costs on this platform, and it is
// charged before a background worker is allowed to start.
//
// Measured on Windows 11 with an endpoint agent installed: 0.84–1.32s per
// CreateProcess (git --version 984ms, a copy of this binary 842ms, node -e 0
// 1320ms), against 10–30ms on a healthy machine. The constant only has to be the
// right order of magnitude — it exists to refuse a start that cannot fit in the
// host's window, not to predict the exact cost.
func spawnReserve() time.Duration {
	if runtime.GOOS == "windows" {
		return 900 * time.Millisecond
	}
	return 100 * time.Millisecond
}

var (
	mu        sync.Mutex
	started   = time.Now()
	limit     = defaultLimit
	hostLimit = defaultHostLimit
	spawned   bool
)

// Frame marks the start of one frame. Called from main before the payload is
// read, because the host times the whole process and a slow stdin belongs to the
// frame it is timing.
func Frame() {
	mu.Lock()
	started = time.Now()
	limit = readLimit()
	hostLimit = readHostLimit()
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

// Elapsed is how much of this frame's budget has been spent so far.
func Elapsed() time.Duration {
	mu.Lock()
	defer mu.Unlock()
	return time.Since(started)
}

// Remaining is what is left of this frame's budget, never less than floor.
func Remaining(floor time.Duration) time.Duration {
	left := limitOf() - Elapsed()
	if left < floor {
		return floor
	}
	return left
}

// ReadDeadline bounds one payload read: whatever is left of the frame, capped at
// limit. The payload is the one input the renderer cannot do without, so a frame
// that is somehow already over its budget still gets a floor instead of zero.
func ReadDeadline(limit time.Duration) time.Duration {
	left := Remaining(50 * time.Millisecond)
	if limit > 0 && left > limit {
		return limit
	}
	return left
}

// AllowSpawn reports whether this frame may start a background worker whose
// creation costs cost (<= 0 means the platform default).
//
// Two gates, because they answer different questions. The frame budget says the
// frame still has room for optional work at all. The host window says one more
// process creation — plus a reserve, since the next frame pays the same cost —
// still fits before the host hides the line. Without the second gate a frame
// already seconds into the host's window would keep adding ~1s to the very
// frames that are about to time out; without the first, a frame that spent its
// budget on a slow stdin would still start a worker.
//
// At most one per frame: two detached children doing disk I/O at the same time
// compete with the frame the host is timing. The caller releases its lock when
// this returns false, so the next frame retries.
func AllowSpawn(cost time.Duration) bool {
	if !Allow() {
		return false
	}
	if cost <= 0 {
		cost = spawnReserve()
	}
	mu.Lock()
	defer mu.Unlock()
	if spawned {
		return false
	}
	if time.Since(started)+cost+spawnReserve() >= hostLimit {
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
	return readMillis("STATUSLINE_BUDGET_MS", defaultLimit)
}

// readHostLimit parses STATUSLINE_HOST_LIMIT_MS with the same fallback rule.
func readHostLimit() time.Duration {
	return readMillis("STATUSLINE_HOST_LIMIT_MS", defaultHostLimit)
}

// readMillis parses a millisecond environment value, falling back on anything
// that is not a positive integer.
func readMillis(name string, fallback time.Duration) time.Duration {
	v := os.Getenv(name)
	if v == "" {
		return fallback
	}
	ms, err := strconv.Atoi(v)
	if err != nil || ms <= 0 {
		return fallback
	}
	return time.Duration(ms) * time.Millisecond
}
