// Package observe persists lightweight passive telemetry snapshots from
// statusline payloads into statusline's own cache directory so external tools
// (such as agy-hub or ai-codebuddy) can consume live data without coupling to
// statusline's private cache schemas or performing extra API probes.
//
// Recording is strictly opt-in (disabled by default) and enabled per agent by
// its own command-line flag or environment switch. Every record is written
// atomically, throttled per agent, and never contains a credential: only
// identity, usage numbers and display metadata leave a frame.
//
// Layout: <cacheDir>/observations/<agent>/<identity>.json
//
// The files are a one-way side channel: a frame reads only the previous record
// (to decide whether another write is worth it), and nothing in them can affect
// what the status bar renders.
package observe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hughcube/statusline/internal/agent"
)

// observeEnv keeps the per-agent switches that shipped with the first version of
// this channel. They are still honoured so an existing launcher never loses
// recording, but the generic STATUSLINE_OBSERVE / --observe is the way forward.
var observeEnv = map[string]string{
	"antigravity": "STATUSLINE_OBSERVE_AGY",
	"codebuddy":   "STATUSLINE_OBSERVE_CB",
}

// observeAliases maps every accepted spelling to a canonical agent name, so a
// command line can say --observe=agy,cb without spelling both out.
var observeAliases = map[string]string{
	"agy":         "antigravity",
	"antigravity": "antigravity",
	"cb":          "codebuddy",
	"codebuddy":   "codebuddy",
	"workbuddy":   "codebuddy",
}

// truthy reports whether an environment value means "on".
func truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Allowed reports whether agentName should record observations for this frame.
//
// Three sources can switch it on, in this order of specificity:
//   - the command line (--observe, --observe=cb,agy, or a deprecated per-agent
//     flag that main folds into the same spec);
//   - STATUSLINE_OBSERVE, the generic launcher switch;
//   - the per-agent environment variable this package shipped with.
//
// STATUSLINE_TESTING=1 always wins so tests stay deterministic.
func Allowed(agentName, spec string) bool {
	if os.Getenv("STATUSLINE_TESTING") == "1" {
		return false
	}
	if enabledBy(spec, agentName) {
		return true
	}
	if enabledBy(os.Getenv("STATUSLINE_OBSERVE"), agentName) {
		return true
	}
	if name, ok := observeEnv[agentName]; ok {
		return truthy(os.Getenv(name))
	}
	return false
}

// enabledBy reports whether spec names agentName, or switches every agent on.
//
// Accepted forms: "1/true/yes/on/all" for every agent, and a comma/space
// separated list of agent names or aliases.
func enabledBy(spec, agentName string) bool {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return false
	}
	for _, tok := range strings.FieldsFunc(strings.ToLower(spec), func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '	'
	}) {
		switch tok {
		case "1", "true", "yes", "on", "all", "*":
			return true
		}
		if name, ok := observeAliases[tok]; ok && name == agentName {
			return true
		}
	}
	return false
}

// Merge folds one agent alias into a spec, so a deprecated per-agent flag can
// share the same code path as --observe.
func Merge(spec, agent string) string {
	if strings.TrimSpace(spec) == "" {
		return agent
	}
	return spec + "," + agent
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
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return
	}
	data = append(data, 0x0a) // trailing newline, like the other cache writers
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		return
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

// pruneState remembers when each observation directory was last swept.
var pruneState = struct {
	mu   sync.Mutex
	last map[string]time.Time
}{last: map[string]time.Time{}}

// pruneDir removes leftovers that no frame will ever need again:
//
//   - *.tmp.* files abandoned by a process killed between CreateTemp and rename;
//   - records older than recordMaxAge, which every consumer already ignores.
//
// It is called from the write path, which is itself throttled, and does its own
// directory scan at most once per hour, so a fast frame never pays for it.
func pruneDir(dir string, now time.Time) {
	pruneState.mu.Lock()
	if last, ok := pruneState.last[dir]; ok && now.Sub(last) < pruneInterval {
		pruneState.mu.Unlock()
		return
	}
	pruneState.last[dir] = now
	pruneState.mu.Unlock()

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
