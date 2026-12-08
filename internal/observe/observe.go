// Package observe persists lightweight passive telemetry snapshots from
// statusline payloads into statusline's own cache directory so external tools
// (such as agy-hub or ai-codebuddy) can consume live data without coupling to
// statusline's private cache schemas or performing extra API probes.
//
// Recording is strictly opt-in (disabled by default) and enabled by one switch
// (--observe or STATUSLINE_OBSERVE) for whichever host invoked us. Every record
// is written atomically, throttled per agent, and never contains a credential:
// only identity, usage numbers and display metadata leave a frame.
//
// Layout: <cacheDir>/observations/<agent>/<identity>.json
//
// The files are a one-way side channel: a frame reads only the previous record
// (to decide whether another write is worth it), and nothing in them can affect
// what the status bar renders.
package observe

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hughcube/statusline/internal/agent"
)

// Enabled reports whether this frame should publish an observation record.
//
// One switch, no aliases: every host runs its own status-line command, so "which
// agent" is decided by who invoked us, and there is nothing left for a second
// spelling to express. A non-blank value decides the frame by itself — the falsy
// spellings turn it off, anything else counts as on so a launcher cannot disable
// recording with a typo — while an empty value defers to STATUSLINE_OBSERVE.
//
// STATUSLINE_TESTING=1 always wins so tests stay deterministic.
func Enabled(v string) bool {
	if os.Getenv("STATUSLINE_TESTING") == "1" {
		return false
	}
	// An explicit value is the frame's decision, so --observe=off beats a
	// launcher's STATUSLINE_OBSERVE. Without that, the only per-frame override
	// does nothing on exactly the machines that set the variable.
	if strings.TrimSpace(v) != "" {
		return truthy(v)
	}
	return truthy(os.Getenv("STATUSLINE_OBSERVE"))
}

// truthy reports whether a value means "on". Everything except the explicit
// off spellings is treated as on, so a stray agent name never disables the
// channel by accident.
func truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

const (
	// obsRootDir is the folder every agent's observation lands in.
	obsRootDir = "observations"

	// minForceInterval is the floor between two writes; minWriteInterval is the
	// heartbeat that keeps a record provably fresh even when nothing changed.
	minWriteInterval = 60 * time.Second
	minForceInterval = 5 * time.Second
)

// ModelInfo captures the active model reported in the statusline payload.
type ModelInfo struct {
	ID          string `json:"id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Effort      string `json:"effort,omitempty"`
}

// extractModel reads the model identity every channel publishes.
func extractModel(p *agent.Payload) *ModelInfo {
	id := strings.TrimSpace(p.Str("model", "id"))
	name := strings.TrimSpace(p.Str("model", "display_name"))
	effort := strings.TrimSpace(p.Str("effort", "level"))
	if effort == "" {
		effort = strings.TrimSpace(p.Str("model", "effort"))
	}
	if id == "" && name == "" && effort == "" {
		return nil
	}
	return &ModelInfo{ID: id, DisplayName: name, Effort: effort}
}

// writeAtomicJSON replaces path in one step: a reader either sees the previous
// record or the new one, never a half-written file. Failures are silent by
// design — the status bar must render whatever happens to the side channel.
func writeAtomicJSON(path string, v any) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return
	}
	data = append(data, 0x0a) // trailing newline, like the other cache writers
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return
		}
		if os.MkdirAll(dir, 0o755) != nil {
			return
		}
		tmp, err = os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
		if err != nil {
			return
		}
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		return
	}
	cleanup = false
	// Sweep leftovers while we are already in this directory. Throttled to once
	// per hour inside pruneDir.
	pruneDir(dir, time.Now())
}

const (
	// tmpMaxAge is how long a *.tmp.* file may linger before it is presumed
	// abandoned: a live writer only ever keeps one for a few milliseconds.
	tmpMaxAge = time.Hour
	// recordMaxAge is how long a record may sit unread before it is dropped.
	// Consumers ignore anything older than their own window (days), so a month
	// is safely beyond every reader.
	recordMaxAge = 30 * 24 * time.Hour
	// pruneInterval bounds the directory scan to once per hour per directory.
	pruneInterval = time.Hour
)

// pruneMarker records the last sweep time in the directory itself so short-lived
// frame processes share the 1-hour throttle instead of scanning on every write.
const pruneMarker = ".prune"

// pruneDir removes leftovers that no frame will ever need again:
//
//   - *.tmp.* files abandoned by a process killed between CreateTemp and rename;
//   - records older than recordMaxAge, which every consumer already ignores.
//
// It is called from the write path, which is itself throttled, and does its own
// directory scan at most once per hour, so a fast frame never pays for it.
func pruneDir(dir string, now time.Time) {
	marker := filepath.Join(dir, pruneMarker)
	if fi, err := os.Stat(marker); err == nil {
		if elapsed := now.Sub(fi.ModTime()); elapsed >= 0 && elapsed < pruneInterval {
			return
		}
	}
	if os.WriteFile(marker, []byte(`{"source":"prune"}`+"\n"), 0o644) == nil {
		_ = os.Chtimes(marker, now, now)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		info, err := e.Info()
		if err != nil {
			continue
		}
		age := now.Sub(info.ModTime())
		switch {
		case strings.Contains(name, ".tmp."):
			if age >= tmpMaxAge {
				_ = os.Remove(filepath.Join(dir, name))
			}
		case strings.HasSuffix(name, ".json"):
			if age >= recordMaxAge {
				_ = os.Remove(filepath.Join(dir, name))
			}
		}
	}
}
