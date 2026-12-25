// Package cbspeed reports CodeBuddy CLI's decode speed (tokens/sec) for the
// current session.
//
// Why the session transcript and not the status line payload: the payload
// carries only cumulative session tokens plus wall-clock durations
// (cost.total_duration_ms covers the whole session, including tool execution,
// user idle time and every turn since it started), so a ratio built from it
// reads a few tokens per second on a session that actually decodes at ~100.
// The payload carries no per-call timing at all.
//
// The transcript the host names in its own payload (transcript_path) does:
// every assistant message records its provider call as
//
//	providerData.rawUsage.model_calls[] = {
//	    attempt_no, duration_ms, time_to_first_token_ms, output_tokens
//	}
//
// which is measured by the CLI itself around the request. Decode speed is the
// quantity every other adapter shows and the one a reader compares across
// models:
//
//	tps = output_tokens / (duration_ms - time_to_first_token_ms)
//
// Subtracting the first-token wait is what keeps this readable. On a measured
// session the wait was 32% of the call (median), so a number built from
// duration_ms alone would read ~62 t/s where the model actually decoded at
// ~98 t/s. This is the same quantity internal/agyspeed produces for
// Antigravity (outputTokens / streaming time). It is not the same measure as
// OpenCode's own footer number, which deliberately includes the first-token
// wait in its window; see internal/agent/opencode.go.
//
// Cost model, mirroring agyspeed:
//   - hot path (transcript unchanged): one stat, no read;
//   - after a completed call: read only the appended bytes, walking them
//     forward for the newest usable model call;
//   - a cold start on a large session reads the last 256 KiB at most;
//   - never spawns a subprocess, never blocks past the frame budget: a denied
//     budget keeps the last known value.
package cbspeed

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	cacheSubdir  = "speed"
	cacheVersion = 3

	// coldTailBytes bounds the first read of a session transcript, which grows
	// to megabytes as tool output is appended. maxChunkBytes bounds one
	// incremental read so a long idle gap cannot turn into a large parse.
	coldTailBytes = 256 << 10
	maxChunkBytes = 8 << 20

	// sealBytes is how much of the consumed region identifies it. A transcript
	// is append-only in practice, so changed bytes there mean it was rewritten
	// (compacted or replayed into a fresh file). It spans several rows because
	// two runs of the same work differ only in digits near the end of a row.
	sealBytes = 4096

	// maxLineBytes skips a single huge line (a tool result that echoes a file)
	// before it is handed to the JSON decoder. Real provider rows stay well
	// under this; the widest observed is ~22 KB.
	maxLineBytes = 512 << 10

	// minDurationMS, minDecodeMS and minDecodeTPS reject rows that cannot carry
	// a meaningful decode rate: a call that answered in one burst has no
	// measurable decode window, and a rate outside the window is a misread row
	// rather than a fast model.
	minDurationMS = 100
	minDecodeMS   = 100
	minDecodeTPS  = 0.05
	maxDecodeTPS  = 800.0

	cacheMaxAge    = 14 * 24 * time.Hour
	cacheTmpMaxAge = time.Hour
	pruneInterval  = time.Hour
	cacheSoftLimit = 64
)

// Disabled reports whether local speed probing is explicitly turned off. It
// shares the switch with agyspeed: one knob for "may the bar touch my disk for
// a speed reading".
func Disabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STATUSLINE_SPEED"))) {
	case "0", "off", "false", "no":
		return true
	}
	return false
}

// cacheEntry is the file position the reader has consumed plus the speed that
// position produced. Size and mtime are only a fast "nothing changed" check;
// the offset is what makes an append cost proportional to the append.
type cacheEntry struct {
	Version int     `json:"version"`
	Path    string  `json:"path"`
	Seal    string  `json:"seal"`
	Offset  int64   `json:"offset"`
	Size    int64   `json:"size"`
	Mtime   int64   `json:"mtime"`
	TPS     float64 `json:"tps"`
	Out     int64   `json:"out"`
	DurMS   int64   `json:"duration_ms"`
	TTFTMS  int64   `json:"ttft_ms"`
	At      int64   `json:"at"`
}

// ModelCall is one provider request as the CLI recorded it.
type ModelCall struct {
	Attempt int     `json:"attempt_no"`
	Out     int64   `json:"output_tokens"`
	DurMS   int64   `json:"duration_ms"`
	TTFTMS  float64 `json:"time_to_first_token_ms"`
}

// transcriptRow is the subset of one transcript line this package needs. Every
// other field (message text, tool payloads) is deliberately not decoded.
type transcriptRow struct {
	ProviderData struct {
		RawUsage struct {
			ModelCalls []ModelCall `json:"model_calls"`
		} `json:"rawUsage"`
	} `json:"providerData"`
}

// DecodeTPS turns one recorded call into a decode rate, or reports that the
// call carries no measurable decode window.
func DecodeTPS(c ModelCall) (float64, bool) {
	if c.Out < 1 || c.DurMS < minDurationMS || !(c.TTFTMS >= 0) || math.IsInf(c.TTFTMS, 0) {
		return 0, false
	}
	decodeMS := float64(c.DurMS) - c.TTFTMS
	if !(decodeMS >= minDecodeMS) {
		return 0, false
	}
	tps := float64(c.Out) * 1000.0 / decodeMS
	if !(tps >= minDecodeTPS && tps <= maxDecodeTPS) {
		return 0, false
	}
	return tps, true
}

// Load returns the decode speed of the newest completed call in this session,
// or 0 when it is unavailable, disabled, or skipped under frame budget
// pressure. transcriptPath is the path the host put in its own payload; when it
// is missing or does not belong to sessionID, the file is located by name
// under the CodeBuddy / WorkBuddy project directories.
func Load(cacheDir, sessionID, transcriptPath string, allow func() bool) float64 {
	if Disabled() || !isSafeSessionID(sessionID) {
		return 0
	}
	if os.Getenv("STATUSLINE_TESTING") == "1" {
		return 0
	}
	path := ""
	if p, ok := validTranscript(transcriptPath, sessionID); ok {
		path = p
	}
	if path == "" {
		path = findTranscript(sessionID)
	}
	if path == "" {
		return 0
	}
	return LoadFromFile(cacheDir, sessionID, path, allow)
}

// LoadFromFile reads path and caches the result under cacheDir/speed. The path
// is taken as given: validation and discovery belong to Load.
func LoadFromFile(cacheDir, sessionID, path string, allow func() bool) float64 {
	if path == "" || !isSafeSessionID(sessionID) {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return 0
	}

	var cachePath string
	var cached cacheEntry
	haveCache := false
	if cacheDir != "" {
		cachePath = filepath.Join(cacheDir, cacheSubdir, "cb-"+sessionID+".json")
		cached, haveCache = readCache(cachePath)
		if haveCache && (cached.Version != cacheVersion || cached.Path != path) {
			haveCache = false
			cached = cacheEntry{}
		}
	}

	size, mtime := fi.Size(), fi.ModTime().UnixNano()

	// Hot path: nothing was appended since the last frame, so the speed is
	// exactly what that frame already produced.
	if haveCache && cached.Size == size && cached.Mtime == mtime {
		return lastKnown(cached, haveCache)
	}

	if allow != nil && !allow() {
		return lastKnown(cached, haveCache)
	}

	// The bytes just before the resume point identify the file, not just its
	// length. A transcript rewritten or compacted in place keeps a size this
	// cache would otherwise trust, and resuming at the old offset would then
	// read a different line.
	rewritten := haveCache && cached.Seal != "" && readSeal(path, cached.Offset) != cached.Seal

	// Resume where the last read stopped. A file that shrank below that offset
	// was rotated or truncated, so the whole (bounded) tail is re-read instead
	// of trusting a position that now points into a different line.
	start := int64(0)
	if haveCache && !rewritten && cached.Offset > 0 && size >= cached.Offset {
		start = cached.Offset
	}
	if start == 0 && size > coldTailBytes {
		start = size - coldTailBytes
	}
	if size == 0 {
		// Transcript was truncated to empty: clear stale speed and seal.
		writeCache(cachePath, cacheEntry{
			Version: cacheVersion, Path: path, Size: 0, Mtime: mtime,
			At: time.Now().UnixNano(),
		})
		return 0
	}
	chunk := size - start
	if chunk <= 0 {
		// The size moved but no byte was added: nothing to learn from it, and
		// the cached reading still describes this session.
		writeCache(cachePath, cacheEntry{
			Version: cacheVersion, Path: path, Seal: cached.Seal, Offset: start, Size: size, Mtime: mtime,
			TPS: lastKnown(cached, haveCache), Out: cached.Out, DurMS: cached.DurMS,
			TTFTMS: cached.TTFTMS, At: time.Now().UnixNano(),
		})
		return lastKnown(cached, haveCache)
	}
	if chunk > maxChunkBytes {
		start = size - maxChunkBytes
		chunk = maxChunkBytes
	}

	buf, err := readRange(path, start, chunk)
	if err != nil {
		return lastKnown(cached, haveCache)
	}

	tps, call, consumed, found := scanForward(buf, start)
	out := cacheEntry{
		Version: cacheVersion, Path: path, Seal: readSeal(path, consumed), Offset: consumed, Size: size, Mtime: mtime,
		At: time.Now().UnixNano(),
	}
	if found {
		out.TPS = tps
		out.Out = call.Out
		out.DurMS = call.DurMS
		out.TTFTMS = int64(call.TTFTMS)
	} else if !rewritten {
		// No completed call in the appended bytes: a turn still streaming its
		// first response, or rows that carry no provider call at all. Keep the
		// previous reading and its metadata instead of dropping the segment
		// mid-turn. Rewritten files intentionally reset to 0 until a new call
		// lands in the replacement transcript.
		out.TPS = lastKnown(cached, haveCache)
		if out.TPS >= minDecodeTPS {
			out.Out, out.DurMS, out.TTFTMS = cached.Out, cached.DurMS, cached.TTFTMS
		}
	}
	writeCache(cachePath, out)
	return out.TPS
}

// scanForward walks complete lines in buf and returns the newest usable decode
// rate together with the offset just past the last complete line, so a partial
// trailing line is re-read by the next frame instead of being skipped. A
// leading partial line (cold start in the middle of the file) is dropped
// because it cannot start with '{'.
func scanForward(buf []byte, base int64) (float64, ModelCall, int64, bool) {
	tps, best, found := 0.0, ModelCall{}, false
	consumed := base
	for {
		idx := bytes.IndexByte(buf, '\n')
		if idx < 0 {
			break // trailing partial line: leave it for the next read
		}
		line := buf[:idx]
		buf = buf[idx+1:]
		consumed += int64(idx) + 1

		if len(line) < 2 || len(line) > maxLineBytes || line[0] != '{' {
			continue
		}
		// Cheap rejection first: provider rows are the only ones that carry a
		// model call, and a tool result may contain this word inside its text.
		if !bytes.Contains(line, []byte(`"model_calls"`)) {
			continue
		}
		var rec transcriptRow
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		calls := rec.ProviderData.RawUsage.ModelCalls
		if len(calls) == 0 {
			continue
		}
		// The last entry is the attempt that produced the message; an earlier
		// one is a retry whose timing says nothing about this answer.
		if v, ok := DecodeTPS(calls[len(calls)-1]); ok {
			tps, best, found = v, calls[len(calls)-1], true
		}
	}
	return tps, best, consumed, found
}

// validTranscript accepts a payload path only when it really is this session's
// transcript: same base name as the session id. A wrong path would otherwise
// report another session's speed, which is worse than reporting none.
func validTranscript(path, sessionID string) (string, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", false
	}
	if !strings.EqualFold(filepath.Base(path), sessionID+".jsonl") {
		return "", false
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return "", false
	}
	return path, true
}

// findTranscript locates <sessionID>.jsonl under the project directories of
// both brands. It runs only when the payload carries no usable path, and it
// reads directory entries rather than file contents, so it stays cheap.
func findTranscript(sessionID string) string {
	home := os.Getenv("USERPROFILE")
	if home == "" {
		home = os.Getenv("HOME")
	}
	if home == "" {
		return ""
	}
	name := sessionID + ".jsonl"
	var newest string
	var newestAt int64
	for _, root := range []string{
		filepath.Join(home, ".codebuddy", "projects"),
		filepath.Join(home, ".workbuddy", "projects"),
	} {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			path := filepath.Join(root, e.Name(), name)
			fi, err := os.Stat(path)
			if err != nil || fi.IsDir() {
				continue
			}
			if at := fi.ModTime().UnixNano(); at > newestAt {
				newest, newestAt = path, at
			}
		}
	}
	return newest
}

// lastKnown keeps the bar stable when a refresh cannot run: a slightly old
// speed is still this session's speed, a missing one stays missing.
func lastKnown(c cacheEntry, have bool) float64 {
	if have && c.TPS >= minDecodeTPS && c.TPS <= maxDecodeTPS {
		return c.TPS
	}
	return 0
}

// readSeal hashes the sealBytes before offset. Hashing keeps cache files small,
// never persists transcript text on disk, and avoids JSON UTF-8 replacement
// mismatches when offset-sealBytes lands mid-rune.
func readSeal(path string, offset int64) string {
	n := int64(sealBytes)
	if offset < n {
		n = offset
	}
	if n <= 0 {
		return ""
	}
	b, err := readRange(path, offset-n, n)
	if err != nil || len(b) == 0 {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func readRange(path string, start, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, n))
}

func readCache(path string) (cacheEntry, bool) {
	var ent cacheEntry
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return ent, false
	}
	if json.Unmarshal(b, &ent) != nil {
		return cacheEntry{}, false
	}
	return ent, true
}

func writeCache(path string, ent cacheEntry) {
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	b, err := json.Marshal(ent)
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
	if os.WriteFile(tmp, b, 0o644) == nil {
		if os.Rename(tmp, path) != nil {
			_ = os.Remove(tmp)
		}
	}
	pruneDir(dir)
}

// pruneDir stops the speed cache from growing one file per session forever and
// sweeps orphaned temp files. Throttled to once per hour via a stamp file.
func pruneDir(dir string) {
	stamp := filepath.Join(dir, ".cb-prune")
	now := time.Now()
	if fi, err := os.Stat(stamp); err == nil && now.Sub(fi.ModTime()) < pruneInterval {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	_ = os.WriteFile(stamp, nil, 0o644)
	if len(entries) <= cacheSoftLimit {
		// Still clean up old tmp files even under the soft limit.
		for _, e := range entries {
			if e.IsDir() || !strings.HasPrefix(e.Name(), "cb-") || !strings.HasSuffix(e.Name(), ".tmp") {
				continue
			}
			info, err := e.Info()
			if err != nil || now.Sub(info.ModTime()) <= cacheTmpMaxAge {
				continue
			}
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "cb-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		age := now.Sub(info.ModTime())
		if strings.HasSuffix(e.Name(), ".tmp") && age > cacheTmpMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		} else if strings.HasSuffix(e.Name(), ".json") && age > cacheMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func isSafeSessionID(sid string) bool {
	if sid == "" || len(sid) > 128 || sid == "." || sid == ".." || strings.Contains(sid, "..") {
		return false
	}
	for i := 0; i < len(sid); i++ {
		c := sid[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}
