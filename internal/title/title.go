// Package title produces the terminal window title used by Antigravity and
// other CLIs.
//
// The status glyph comes from the agent_state field supplied by the host; this
// package never guesses. The session title is resolved in this order:
// session_name -> local cache -> first <USER_REQUEST> found in the transcript.
package title

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hughcube/statusline/internal/agent"
	"github.com/hughcube/statusline/internal/pathx"
	"github.com/hughcube/statusline/internal/render"
)

// MaxTitleCols is the column budget for the session part of the title.
const MaxTitleCols = 28

// negativeTTL throttles transcript scans so high-frequency rendering cannot
// hammer the disk.
const negativeTTL = 5 * time.Second

// CacheDir returns the title cache directory, unified under ~/.cache/statusline/title.
func CacheDir() string {
	root := os.Getenv("AI_CACHE_HOME")
	if root == "" {
		home := os.Getenv("HOME")
		if home == "" {
			home = os.Getenv("USERPROFILE")
		}
		root = filepath.Join(pathx.Native(home), ".cache")
	} else {
		root = pathx.Native(root)
		if !filepath.IsAbs(root) {
			if abs, err := filepath.Abs(root); err == nil {
				root = abs
			}
		}
	}
	return filepath.Join(root, "statusline", "title")
}

// Resolve returns the human-readable session title for f. It checks in order:
// 1. f.Session (if human-authored and not a raw machine ID/UUID)
// 2. the shared title cache (~/.cache/statusline/title/title_<sid>)
// 3. transcript scan for the first user request
// The status bar and window title share this single source of truth and cache.
func Resolve(f *agent.Fields) string {
	if f == nil {
		return ""
	}
	if s := clean(f.Session); s != "" && !IsSessionID(s, f.SessionID) {
		return s
	}
	if f.SessionID != "" {
		if t := FromCache(f.SessionID); t != "" {
			return t
		}
		if t := fromTranscript(f); t != "" {
			return t
		}
	}
	return ""
}

// Render builds the title text.
func Render(f *agent.Fields) string {
	project := render.BaseName(f.Dir)
	if project == "" {
		project = "workspace"
	}

	sessionTitle := ""
	if t := Resolve(f); t != "" {
		sessionTitle = render.TruncHead(t, MaxTitleCols)
	}

	state := f.State
	isError := f.IsError

	// Self-healing: if the host payload still reports working/running due to
	// event-loop tick latency, inspect the transcript tail. If the final step is
	// already DONE with no pending tool calls, heal the state to idle immediately.
	if isWorkingState(state) {
		if path := ResolveTranscriptPath(f); path != "" {
			if override := TailState(path); override != "" {
				state = override
				if override == "error" {
					isError = true
				}
			}
		}
	}

	status := glyph(state, isError)
	if sessionTitle != "" {
		return fmt.Sprintf("%s %s [%s]", status, sessionTitle, project)
	}
	return fmt.Sprintf("%s [%s]", status, project)
}

func isWorkingState(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "working", "running", "executing", "busy", "in_progress":
		return true
	}
	return false
}

// IsSessionID reports whether s is a raw machine session/conversation identifier
// (e.g. UUID or matching SessionID) rather than a human-readable title.
func IsSessionID(s, sessionID string) bool {
	if s == "" {
		return true
	}
	if sessionID != "" && (s == sessionID || strings.HasPrefix(sessionID, s)) {
		return true
	}
	return isUUID(s)
}

// isUUID checks whether s matches the standard 36-char or 32-char hex UUID format.
func isUUID(s string) bool {
	if len(s) == 36 && s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-' {
		for i, r := range s {
			if i == 8 || i == 13 || i == 18 || i == 23 {
				continue
			}
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				return false
			}
		}
		return true
	}
	if len(s) == 32 {
		for _, r := range s {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				return false
			}
		}
		return true
	}
	return false
}

// glyph maps agent_state to an icon. working/thinking animate by the clock.
func glyph(state string, isError bool) string {
	if isError {
		return "❌"
	}
	state = strings.ToLower(strings.TrimSpace(state))
	switch state {
	case "working", "running", "executing", "busy", "in_progress":
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		return frames[int((millis()/73)%int64(len(frames)))]
	case "thinking", "generating", "reasoning":
		frames := []string{"✦", "✧", "✦", "✧", "✨", "✦", "✧", "✦"}
		return frames[int((millis()/113)%int64(len(frames)))]
	case "error", "failed", "failure", "exception":
		return "❌"
	case "cancelled", "canceled", "interrupted", "stopped", "aborted", "paused":
		return "⏹️"
	case "waiting_approval", "waiting_permission", "waiting_confirmation", "confirm", "blocked", "pending":
		return "⚠️"
	case "waiting_for_input", "waiting_user", "idle", "ready", "done", "":
		return "❇️"
	}
	return "[" + clean(state) + "]"
}

func millis() int64 {
	return time.Now().UnixNano() / int64(time.Millisecond)
}

// clean sanitises text for terminal window titles: strips control characters
// (including ESC/BEL/C1 that could break out of OSC title sequences), collapses
// whitespace, and bounds length by runes so multi-byte UTF-8 is never split.
func clean(s string) string {
	s = strings.NewReplacer("\\r", " ", "\\n", " ", "\\t", " ", "\"", "").Replace(s)
	var b strings.Builder
	b.Grow(min(len(s), 256))
	runes := 0
	space := true
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == '\u2028' || r == '\u2029' {
			r = ' '
		}
		if r == ' ' {
			if space {
				continue
			}
			space = true
		} else {
			space = false
		}
		b.WriteRune(r)
		runes++
		if runes >= 200 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func isSafeSessionID(sid string) bool {
	if sid == "" || len(sid) > 128 || sid == "." || sid == ".." || strings.Contains(sid, "..") {
		return false
	}
	if strings.ContainsAny(sid, `/\:*?"<>|`) {
		return false
	}
	for i := 0; i < len(sid); i++ {
		c := sid[i]
		if c < 0x20 || c >= 0x7f {
			return false
		}
	}
	base := sid
	if idx := strings.IndexByte(base, '.'); idx >= 0 {
		base = base[:idx]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if len(base) == 4 {
		prefix := strings.ToUpper(base[:3])
		if (prefix == "COM" || prefix == "LPT") && base[3] >= '1' && base[3] <= '9' {
			return false
		}
	}
	return true
}

// FromCache returns the title resolved in a previous invocation.
func FromCache(sessionID string) string {
	if len(sessionID) < 8 || !isSafeSessionID(sessionID) {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(CacheDir(), "title_"+sessionID[:8]))
	if err != nil {
		return ""
	}
	return clean(string(b))
}

// ResolveTranscriptPath locates the transcript.jsonl file for f.
func ResolveTranscriptPath(f *agent.Fields) string {
	if f == nil {
		return ""
	}
	path := f.TranscriptPath
	if path != "" {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		// Antigravity CLI reports .gemini/antigravity instead of .gemini/antigravity-cli
		for _, pat := range []string{filepath.Join(".gemini", "antigravity"), "/.gemini/antigravity", "\\.gemini\\antigravity"} {
			if strings.Contains(path, pat) {
				fixPath := strings.Replace(path, pat, pat+"-cli", 1)
				if _, err := os.Stat(fixPath); err == nil {
					return fixPath
				}
			}
		}
		return ""
	}
	if f.SessionID != "" && isSafeSessionID(f.SessionID) {
		base := os.Getenv("AI_APP_DATA_DIR")
		if base == "" {
			base = filepath.Join(render.HomeDir(), ".gemini", "antigravity-cli")
		}
		cand := filepath.Join(base, "brain", f.SessionID, ".system_generated", "logs", "transcript.jsonl")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

type transcriptTail struct {
	Type      string `json:"type"`
	Status    string `json:"status"`
	ToolCalls []any  `json:"tool_calls"`
}

// TailState inspects the end of transcript.jsonl. If the final step is a
// completed PLANNER_RESPONSE with no pending tool calls, it returns "idle".
// If the final step indicates an error, it returns "error".
// Otherwise it returns "" (no override, maintaining the host payload state).
func TailState(transcriptPath string) string {
	if transcriptPath == "" {
		return ""
	}
	f, err := os.Open(transcriptPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return ""
	}

	const bufSize = 8192
	var readSize int64 = bufSize
	if fi.Size() < readSize {
		readSize = fi.Size()
	}
	offset := fi.Size() - readSize

	buf := make([]byte, readSize)
	if _, err := f.ReadAt(buf, offset); err != nil && err != io.EOF {
		return ""
	}

	lines := strings.Split(strings.TrimRight(string(buf), "\r\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var entry transcriptTail
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			// Chunk boundary might slice through the first line when offset > 0
			continue
		}
		if entry.Type == "PLANNER_RESPONSE" {
			if entry.Status == "ERROR" {
				return "error"
			}
			if entry.Status == "DONE" && len(entry.ToolCalls) == 0 {
				return "idle"
			}
		}
		// Found the last valid JSON entry; if it's not a terminal response, do not override
		break
	}
	return ""
}

// fromTranscript scans the transcript for the first user request and records a
// negative cache entry when nothing is found.
func fromTranscript(f *agent.Fields) string {
	if len(f.SessionID) < 8 || !isSafeSessionID(f.SessionID) {
		return ""
	}
	short := f.SessionID[:8]
	dir := CacheDir()
	negPath := filepath.Join(dir, "title_neg_"+short)

	if b, err := os.ReadFile(negPath); err == nil {
		var last int64
		fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &last)
		if last > 0 && time.Since(time.Unix(last, 0)) < negativeTTL {
			return ""
		}
	}

	recordNeg := func() {
		_ = os.MkdirAll(dir, 0o755)
		tmpNeg := fmt.Sprintf("%s.%d.%d.tmp", negPath, os.Getpid(), time.Now().UnixNano())
		if os.WriteFile(tmpNeg, []byte(fmt.Sprint(time.Now().Unix())), 0o644) == nil {
			if os.Rename(tmpNeg, negPath) != nil {
				_ = os.Remove(tmpNeg)
			}
		}
	}

	path := ResolveTranscriptPath(f)
	if path == "" {
		recordNeg()
		return ""
	}

	title := scanTranscript(path)
	if title == "" {
		recordNeg()
		return ""
	}
	_ = os.MkdirAll(dir, 0o755)
	target := filepath.Join(dir, "title_"+short)
	tmp := fmt.Sprintf("%s.%d.%d.tmp", target, os.Getpid(), time.Now().UnixNano())
	if os.WriteFile(tmp, []byte(title+"\n"), 0o644) == nil {
		if os.Rename(tmp, target) != nil {
			_ = os.Remove(tmp)
		}
	}
	_ = os.Remove(negPath)
	return title
}

// scanTranscript looks at the first 10 lines for a USER_INPUT entry carrying a
// <USER_REQUEST> block.
//
// The file is streamed with a hard per-line cap so a huge single line cannot
// allocate unbounded memory before truncation.
func scanTranscript(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	const maxLines = 10
	const maxLineBytes = 1 << 20
	reader := bufio.NewReaderSize(f, 32<<10)

	for n := 0; n < maxLines; n++ {
		line, readErr := readLineBounded(reader, maxLineBytes)
		if title := matchRequestLine(line); title != "" {
			return title
		}
		if readErr != nil {
			break
		}
	}
	return ""
}

func readLineBounded(r *bufio.Reader, limit int) (string, error) {
	var b strings.Builder
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 && b.Len() < limit {
			take := frag
			if rem := limit - b.Len(); len(take) > rem {
				take = take[:rem]
			}
			b.Write(take)
		}
		if err != bufio.ErrBufferFull {
			return b.String(), err
		}
	}
}

// matchRequestLine extracts the user request body from one transcript line.
func matchRequestLine(line string) string {
	if !strings.Contains(line, "\"type\":\"USER_INPUT\"") {
		return ""
	}
	if strings.Contains(line, "<USER_REQUEST>") {
		start := strings.Index(line, "<USER_REQUEST>") + len("<USER_REQUEST>")
		rest := line[start:]
		if end := strings.Index(rest, "</USER_REQUEST>"); end >= 0 {
			rest = rest[:end]
		}
		text := clean(rest)
		if text != "" {
			return render.TruncHead(text, MaxTitleCols)
		}
	}
	for _, key := range []string{"\"content\":\"", "\"text\":\""} {
		if idx := strings.Index(line, key); idx >= 0 {
			val := scanJSONStringBody(line[idx+len(key):])
			text := clean(val)
			if text != "" {
				return render.TruncHead(text, MaxTitleCols)
			}
		}
	}
	return ""
}

// scanJSONStringBody reads up to the unescaped closing quote of a JSON string
// literal and decodes it via encoding/json so \uXXXX (including surrogate pairs),
// \b/\f/\n/\r/\t and \" escapes all decode accurately.
func scanJSONStringBody(rest string) string {
	esc := false
	end := len(rest)
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if esc {
			esc = false
			continue
		}
		if c == '\\' {
			esc = true
			continue
		}
		if c == '"' {
			end = i
			break
		}
	}
	raw := `"` + rest[:end] + `"`
	var decoded string
	if json.Unmarshal([]byte(raw), &decoded) == nil {
		return decoded
	}
	// Fallback for truncated lines that end mid-escape.
	var b strings.Builder
	esc = false
	for i := 0; i < end; i++ {
		c := rest[i]
		if esc {
			esc = false
			switch c {
			case 'n', 'r', 't', 'b', 'f':
				b.WriteByte(' ')
			default:
				b.WriteByte(c)
			}
			continue
		}
		if c == '\\' {
			esc = true
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}
