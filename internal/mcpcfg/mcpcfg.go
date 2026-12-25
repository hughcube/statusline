// Package mcpcfg counts the MCP servers a CLI has enabled for one directory.
//
// None of the CLIs put MCP state in the status hook payload, so the count has
// to come from the same files the CLI itself reads. Each CLI has its own
// layout and its own notion of "disabled":
//
//	codebuddy    user:    ~/.codebuddy/.mcp.json > ~/.codebuddy/mcp.json >
//	                      ~/.codebuddy.json
//	             project: <dir>/.mcp.json > <dir>/mcp.json
//	             local:   ~/.codebuddy.json projects[<dir>].mcpServers
//	             toggle:  projects[<dir>].disabledMcpServers (user/local
//	                      servers), project file's list (project servers).
//	                      ~/.codebuddy/mcp.json's disabledMcpServers is
//	                      legacy: the CLI never reads it.
//	claude       user:    ~/.claude.json mcpServers, per-entry "disabled"
//	             local:   ~/.claude.json projects[<dir>].mcpServers
//	             project: <dir>/.mcp.json, gated by enabledMcpjsonServers /
//	                      enableAllProjectMcpServers / disabledMcpjsonServers
//	antigravity  ~/.gemini/config/mcp_config.json mcpServers
//
// A result of (0, 0) means "this CLI has no MCP configuration here" and the
// renderer shows nothing; (0, n>0) means every server was turned off.
package mcpcfg

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hughcube/statusline/internal/pathx"
)

// Count returns the number of enabled servers and the number of defined ones.
func Count(kind, dir string) (enabled, total int) {
	dir = pathx.Native(dir)
	if dir == "" {
		return 0, 0
	}
	home := homeDir()
	if home == "" {
		return 0, 0
	}
	files := candidateFiles(kind, home, dir)
	if len(files) == 0 {
		return 0, 0
	}
	key := kind + "|" + normKey(dir) + "|" + stamps(files)

	mu.Lock()
	if r, ok := cache[key]; ok {
		mu.Unlock()
		return r.enabled, r.total
	}
	mu.Unlock()

	switch kind {
	case "codebuddy":
		enabled, total = countCodeBuddy(home, dir)
	case "claude":
		enabled, total = countClaude(home, dir)
	case "antigravity":
		enabled, total = countAntigravity(home)
	case "opencode":
		enabled, total = countOpenCode(home, dir)
	case "codex":
		enabled, total = countCodex(home, dir)
	default:
		return 0, 0
	}

	mu.Lock()
	if len(cache) > 64 {
		cache = map[string]result{}
	}
	cache[key] = result{enabled: enabled, total: total}
	mu.Unlock()
	return enabled, total
}

func countFresh(kind, dir string) (enabled, total int) {
	dir = pathx.Native(dir)
	if dir == "" {
		return 0, 0
	}
	home := homeDir()
	if home == "" {
		return 0, 0
	}
	switch kind {
	case "codebuddy":
		return countCodeBuddy(home, dir)
	case "claude":
		return countClaude(home, dir)
	case "antigravity":
		return countAntigravity(home)
	case "opencode":
		return countOpenCode(home, dir)
	case "codex":
		return countCodex(home, dir)
	default:
		return 0, 0
	}
}

// diskTTL is how long a persisted count is reused without touching a single
// config file. Every status-bar frame is a separate process, so the in-memory
// cache above never survives one. Without a disk record each frame pays five
// config stats plus the JSONC parses — measured at ~17ms on Windows with a
// real-time scanner — inside the host's hard 5s status-line budget, for a number
// that changes about once a month.
//
// Expiry is not free either: the frame that finds the record stale re-counts
// and rewrites it (temp file plus rename). At 5s that was one cold count and
// one write per 5 seconds of rendering, to publish a number that changes when
// someone edits a config file. 30s keeps an edit visible within half a minute
// and cuts that work sixfold.
const diskTTL = 30 * time.Second

// recordVersion makes a future format change detectable instead of silently
// misreading an old record.
const recordVersion = 1

// record is the on-disk envelope.
type record struct {
	Version int   `json:"version"`
	Enabled int   `json:"enabled"`
	Total   int   `json:"total"`
	At      int64 `json:"at"` // unix milliseconds
}

const cacheSubdir = "mcp"

// CountCached is Count backed by a small cross-process cache in cacheDir.
//
// The record is keyed by agent and normalized directory only, so a config edit
// is picked up within diskTTL. That lag is invisible on a status bar and buys
// a frame that reads one ~120 byte file instead of stat-ing and parsing the
// CLI's configuration. An empty cacheDir (tests) degrades to Count.
func CountCached(cacheDir, kind, dir string) (enabled, total int) {
	return CountCachedBudget(cacheDir, kind, dir, nil)
}

// CountCachedBudget is CountCached with a say over the expensive path only.
//
// When the record is fresh, allow is never consulted: one small read answers the
// frame. When it is stale, allow reports whether this frame still has room for
// the recount (five config stats plus the JSONC parses); a frame that does not
// gets the previous count instead of no segment at all. The number can therefore
// lag by up to one TTL on a slow frame, which is invisible on a status bar, while
// MCP servers never disappear from the line.
//
// A missing record still recounts regardless of allow: the first frame of a new
// project has nothing else to show. allow == nil always recounts.
func CountCachedBudget(cacheDir, kind, dir string, allow func() bool) (enabled, total int) {
	if cacheDir == "" || dir == "" {
		return Count(kind, dir)
	}
	path := recordPath(cacheDir, kind, dir)
	r, ok := readRecord(path)
	if !ok {
		legacy := legacyRecordPath(cacheDir, kind, dir)
		if migrateRecord(legacy, path) {
			r, ok = readRecord(path)
		}
	}
	if ok {
		elapsed := time.Since(time.UnixMilli(r.At))
		if elapsed >= 0 && elapsed < diskTTL {
			return r.Enabled, r.Total
		}
	}
	if ok && allow != nil && !allow() {
		return r.Enabled, r.Total
	}
	enabled, total = countFresh(kind, dir)
	if os.Getenv("STATUSLINE_TESTING") != "1" {
		writeRecord(path, enabled, total)
	}
	return enabled, total
}

func recordFileName(kind, dir string) string {
	sum := sha256.Sum256([]byte(kind + "|" + normKey(dir)))
	return "mcp-" + kind + "-" + hex.EncodeToString(sum[:8]) + ".json"
}

// recordPath carries a hash of the directory, never the directory itself: the
// cache directory is shared and a project path can spell a customer name.
func recordPath(cacheDir, kind, dir string) string {
	return filepath.Join(cacheDir, cacheSubdir, recordFileName(kind, dir))
}

func legacyRecordPath(cacheDir, kind, dir string) string {
	return filepath.Join(cacheDir, recordFileName(kind, dir))
}

func migrateRecord(legacy, current string) bool {
	if _, err := os.Stat(legacy); err != nil {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(current), 0o755); err != nil {
		return false
	}
	return os.Rename(legacy, current) == nil
}

func readRecord(path string) (record, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return record{}, false
	}
	var r record
	if json.Unmarshal(b, &r) != nil || r.Version != recordVersion || r.At <= 0 {
		return record{}, false
	}
	return r, true
}

// writeRecord is atomic (tmp + rename) and lock-free: concurrent frames write
// the same value, so a lost race costs one recomputation and never a stale
// count from a torn file.
func writeRecord(path string, enabled, total int) {
	r := record{Version: recordVersion, Enabled: enabled, Total: total, At: time.Now().UnixMilli()}
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
	if os.WriteFile(tmp, b, 0o644) == nil {
		if os.Rename(tmp, path) != nil {
			_ = os.Remove(tmp)
		}
	}
}

type result struct{ enabled, total int }

var (
	mu    sync.Mutex
	cache = map[string]result{}
)

// candidateFiles must list exactly the files the count functions read, so the
// cache key changes whenever any of them does.
func candidateFiles(kind, home, dir string) []string {
	dir = pathx.Native(dir)
	switch kind {
	case "codebuddy":
		return []string{
			filepath.Join(home, ".codebuddy", ".mcp.json"),
			filepath.Join(home, ".codebuddy", "mcp.json"),
			filepath.Join(home, ".codebuddy.json"),
			filepath.Join(dir, ".mcp.json"),
			filepath.Join(dir, "mcp.json"),
		}
	case "claude":
		return []string{
			filepath.Join(home, ".claude.json"),
			filepath.Join(home, ".claude", "settings.json"),
			filepath.Join(dir, ".mcp.json"),
			filepath.Join(dir, ".claude", "settings.json"),
			filepath.Join(dir, ".claude", "settings.local.json"),
		}
	case "antigravity":
		return []string{filepath.Join(home, ".gemini", "config", "mcp_config.json")}
	case "opencode":
		cfgDir := opencodeConfigDir(home)
		return []string{
			filepath.Join(cfgDir, "opencode.json"),
			filepath.Join(cfgDir, "opencode.jsonc"),
			filepath.Join(dir, "opencode.json"),
			filepath.Join(dir, "opencode.jsonc"),
			filepath.Join(dir, ".opencode", "opencode.json"),
			filepath.Join(dir, ".opencode", "opencode.jsonc"),
		}
	case "codex":
		return []string{
			filepath.Join(codexConfigDir(home), "config.toml"),
			filepath.Join(dir, ".codex", "config.toml"),
		}
	}
	return nil
}

func homeDir() string {
	if h := os.Getenv("USERPROFILE"); h != "" {
		return pathx.Native(h)
	}
	return pathx.Native(os.Getenv("HOME"))
}

// stamps renders (mtime,size) for every path; a missing file has a stable
// marker of its own so creating one invalidates the cache too.
func stamps(paths []string) string {
	var b strings.Builder
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			b.WriteString(p)
			b.WriteByte('=')
			b.WriteString(st.ModTime().UTC().Format("20060102150405.000000000"))
			b.WriteByte(':')
			b.WriteString(itoa(st.Size()))
			b.WriteByte('|')
			continue
		}
		b.WriteString(p)
		b.WriteString("=-|")
	}
	return b.String()
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// normKey makes project keys comparable: separators unified, case folded, no
// trailing slash. Windows project keys use backslashes and a lowercase drive.
func normKey(p string) string {
	p = pathx.Native(p)
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.ToLower(p)
	return strings.TrimSuffix(p, "/")
}

// readJSONC reads a JSONC document (comments and trailing commas allowed).
// A missing or unparsable file yields nil: a broken config must never blank
// the status line.
func readJSONC(path string) map[string]any {
	doc, _ := readJSONCStatus(path)
	return doc
}

func readJSONCStatus(path string) (map[string]any, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, !os.IsNotExist(err)
	}
	var doc map[string]any
	if json.Unmarshal(stripJSONC(b), &doc) != nil {
		return nil, true
	}
	return doc, true
}

// stripJSONC removes // and /* */ comments plus trailing commas while leaving
// string contents untouched (so "https://..." survives).
func stripJSONC(b []byte) []byte {
	out := make([]byte, 0, len(b))
	inStr, esc := false, false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inStr {
			out = append(out, c)
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out = append(out, c)
			continue
		}
		if c == '/' && i+1 < len(b) {
			if b[i+1] == '/' {
				for i < len(b) && b[i] != '\n' {
					i++
				}
				if i < len(b) {
					out = append(out, '\n')
				}
				continue
			}
			if b[i+1] == '*' {
				i += 2
				for i+1 < len(b) && !(b[i] == '*' && b[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		out = append(out, c)
	}
	// Drop a comma whose next non-space byte closes an object or array,
	// without touching commas inside JSON string literals.
	clean := make([]byte, 0, len(out))
	inStr, esc = false, false
	for i := 0; i < len(out); i++ {
		c := out[i]
		if inStr {
			clean = append(clean, c)
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			clean = append(clean, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\r' || out[j] == '\n') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		clean = append(clean, c)
	}
	return clean
}

func strSet(v any) map[string]bool {
	set := map[string]bool{}
	arr, ok := v.([]any)
	if !ok {
		return set
	}
	for _, item := range arr {
		if s, ok := item.(string); ok {
			set[strings.ToLower(s)] = true
		}
	}
	return set
}

// projectEntry finds projects[<dir>] by comparing normalized keys.
func projectEntry(doc map[string]any, dir string) map[string]any {
	if doc == nil {
		return nil
	}
	projects, ok := doc["projects"].(map[string]any)
	if !ok {
		return nil
	}
	want := normKey(dir)
	for k, v := range projects {
		if normKey(k) != want {
			continue
		}
		if m, ok := v.(map[string]any); ok {
			return m
		}
	}
	return nil
}

// addServers merges one mcpServers object; later calls overwrite the scope of
// an earlier definition with the same name (local > project > user).
func addServers(dst map[string]string, v any, scope string) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	for name := range m {
		dst[strings.ToLower(name)] = scope
	}
}

func readFirstJSONC(paths ...string) (map[string]any, bool) {
	for _, p := range paths {
		if doc, found := readJSONCStatus(p); found {
			return doc, true
		}
	}
	return nil, false
}

func countCodeBuddy(home, dir string) (enabled, total int) {
	servers := map[string]string{} // name -> scope

	homeCfg := readJSONC(filepath.Join(home, ".codebuddy.json"))
	userDoc, found := readFirstJSONC(
		filepath.Join(home, ".codebuddy", ".mcp.json"),
		filepath.Join(home, ".codebuddy", "mcp.json"),
	)
	if !found {
		userDoc = homeCfg
	}
	if userDoc != nil {
		addServers(servers, userDoc["mcpServers"], "user")
	}

	var projectDisabled map[string]bool
	if doc, _ := readFirstJSONC(filepath.Join(dir, ".mcp.json"), filepath.Join(dir, "mcp.json")); doc != nil {
		projectDisabled = strSet(doc["disabledMcpServers"])
		addServers(servers, doc["mcpServers"], "project")
	}

	local := projectEntry(homeCfg, dir)
	localDisabled := map[string]bool{}
	if local != nil {
		localDisabled = strSet(local["disabledMcpServers"])
		addServers(servers, local["mcpServers"], "local")
	}

	for name, scope := range servers {
		off := localDisabled
		if scope == "project" {
			off = projectDisabled
		}
		if !off[name] {
			enabled++
		}
	}
	return enabled, len(servers)
}

func countClaude(home, dir string) (enabled, total int) {
	dir = pathx.Native(dir)
	doc := readJSONC(filepath.Join(home, ".claude.json"))
	local := projectEntry(doc, dir)

	servers := map[string]string{}      // name -> scope
	builtinOff := map[string]bool{}     // per-entry "disabled": true (layered: local > project > user)
	localDisabled := map[string]bool{}  // projects[dir].disabledMcpServers
	projectDenied := map[string]bool{}  // disabledMcpjsonServers
	projectAllowed := map[string]bool{} // enabledMcpjsonServers
	allProject := false

	mergeLayer := func(v any, scope string) {
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		for name, raw := range m {
			k := strings.ToLower(name)
			servers[k] = scope
			off := false
			if entry, ok := raw.(map[string]any); ok {
				if d, ok := entry["disabled"].(bool); ok && d {
					off = true
				}
			}
			builtinOff[k] = off
		}
	}
	applySettings := func(s map[string]any) {
		if s == nil {
			return
		}
		if v, ok := s["enableAllProjectMcpServers"].(bool); ok {
			allProject = v
		}
		for k := range strSet(s["enabledMcpjsonServers"]) {
			projectAllowed[k] = true
			delete(projectDenied, k)
		}
		for k := range strSet(s["disabledMcpjsonServers"]) {
			projectDenied[k] = true
			delete(projectAllowed, k)
		}
	}

	if doc != nil {
		mergeLayer(doc["mcpServers"], "user")
		applySettings(doc)
	}
	// Apply Claude settings layers: user settings -> project settings -> local settings -> projects[dir].
	applySettings(readJSONC(filepath.Join(home, ".claude", "settings.json")))
	applySettings(readJSONC(filepath.Join(dir, ".claude", "settings.json")))
	applySettings(readJSONC(filepath.Join(dir, ".claude", "settings.local.json")))

	if pdoc := readJSONC(filepath.Join(dir, ".mcp.json")); pdoc != nil {
		mergeLayer(pdoc["mcpServers"], "project")
	}
	if local != nil {
		localDisabled = strSet(local["disabledMcpServers"])
		applySettings(local)
		mergeLayer(local["mcpServers"], "local")
	}

	for name, scope := range servers {
		if builtinOff[name] {
			continue
		}
		switch scope {
		case "project":
			if !allProject && !projectAllowed[name] {
				continue
			}
			if projectDenied[name] {
				continue
			}
		default:
			if localDisabled[name] {
				continue
			}
		}
		enabled++
	}
	return enabled, len(servers)
}

func countAntigravity(home string) (enabled, total int) {
	doc := readJSONC(filepath.Join(home, ".gemini", "config", "mcp_config.json"))
	if doc == nil {
		return 0, 0
	}
	m, ok := doc["mcpServers"].(map[string]any)
	if !ok {
		return 0, 0
	}
	for _, raw := range m {
		off := false
		if entry, ok := raw.(map[string]any); ok {
			if d, ok := entry["disabled"].(bool); ok && d {
				off = true
			}
		}
		if !off {
			enabled++
		}
	}
	return enabled, len(m)
}

func opencodeConfigDir(home string) string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(pathx.Native(xdg), "opencode")
	}
	return filepath.Join(home, ".config", "opencode")
}

// countOpenCode follows OpenCode V2's config layering: global config first,
// then direct project opencode.json(c), then .opencode/opencode.json(c).
// Later layers override earlier entries of the same server name.
func countOpenCode(home, dir string) (enabled, total int) {
	cfgDir := opencodeConfigDir(home)
	paths := []string{
		filepath.Join(cfgDir, "opencode.json"),
		filepath.Join(cfgDir, "opencode.jsonc"),
		filepath.Join(dir, "opencode.json"),
		filepath.Join(dir, "opencode.jsonc"),
		filepath.Join(dir, ".opencode", "opencode.json"),
		filepath.Join(dir, ".opencode", "opencode.jsonc"),
	}
	// name (lowercased) -> enabled
	servers := map[string]bool{}
	for _, p := range paths {
		doc := readJSONC(p)
		if doc == nil {
			continue
		}
		mcpObj, ok := doc["mcp"].(map[string]any)
		if !ok {
			continue
		}
		// V2 puts servers under mcp.servers; V1 put them directly under mcp.
		entries := mcpObj
		if nested, ok := mcpObj["servers"].(map[string]any); ok {
			entries = nested
		}
		for name, raw := range entries {
			entry, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			on := true
			if d, ok := entry["disabled"].(bool); ok && d {
				on = false
			}
			if e, ok := entry["enabled"].(bool); ok && !e {
				on = false
			}
			servers[strings.ToLower(name)] = on
		}
	}
	for _, on := range servers {
		if on {
			enabled++
		}
	}
	return enabled, len(servers)
}

func codexConfigDir(home string) string {
	if ch := strings.TrimSpace(os.Getenv("CODEX_HOME")); ch != "" {
		return pathx.Native(ch)
	}
	return filepath.Join(home, ".codex")
}

// countCodex counts enabled MCP servers declared in Codex's user and project
// config.toml files. The UI-only "statusline" provider itself is excluded so
// mounting the status bar never inflates the model's tool-server count.
func countCodex(home, dir string) (enabled, total int) {
	paths := []string{filepath.Join(codexConfigDir(home), "config.toml")}
	if dir != "" {
		paths = append(paths, filepath.Join(dir, ".codex", "config.toml"))
	}
	servers := map[string]bool{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		parseCodexMCPTOML(b, servers)
	}
	for _, on := range servers {
		if on {
			enabled++
		}
	}
	return enabled, len(servers)
}

func parseCodexMCPTOML(b []byte, servers map[string]bool) {
	cur := ""
	for _, rawLine := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[[") {
			cur = ""
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			cur = parseCodexMCPHeader(strings.TrimSpace(line[1 : len(line)-1]))
			if cur != "" {
				if _, exists := servers[cur]; !exists {
					servers[cur] = true
				}
			}
			continue
		}
		if cur == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.ToLower(strings.TrimSpace(line[eq+1:]))
		switch key {
		case "enabled":
			if val == "false" {
				servers[cur] = false
			} else if val == "true" {
				servers[cur] = true
			}
		case "disabled":
			if val == "true" {
				servers[cur] = false
			} else if val == "false" {
				servers[cur] = true
			}
		}
	}
}

func parseCodexMCPHeader(hdr string) string {
	const prefix = "mcp_servers."
	if !strings.HasPrefix(hdr, prefix) {
		return ""
	}
	rest := strings.TrimSpace(hdr[len(prefix):])
	if rest == "" {
		return ""
	}
	var name string
	switch rest[0] {
	case '"', '\'':
		quote := rest[0]
		end := strings.IndexByte(rest[1:], quote)
		if end < 0 {
			return ""
		}
		name = rest[1 : 1+end]
		// Reject nested subtables such as [mcp_servers."foo".env].
		if strings.TrimSpace(rest[2+end:]) != "" {
			return ""
		}
	default:
		// Reject nested subtables such as [mcp_servers.node_repl.env].
		if strings.ContainsRune(rest, '.') {
			return ""
		}
		name = rest
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == "statusline" {
		return ""
	}
	return name
}

func stripTOMLComment(line string) string {
	inDouble, inSingle, esc := false, false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inDouble {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}
