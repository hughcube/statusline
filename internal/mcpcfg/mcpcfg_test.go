package mcpcfg

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// homeDirFixture points USERPROFILE/HOME at a temp directory and returns it.
func homeDirFixture(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	return home
}

func TestCodeBuddyDirectoryToggle(t *testing.T) {
	home := homeDirFixture(t)
	dir := filepath.Join(home, "work", "demo")
	write(t, filepath.Join(home, ".codebuddy", "mcp.json"), `{
		// two servers, one is turned off for this directory
		"mcpServers": {"alpha": {"command": "a"}, "beta": {"command": "b"}},
		"disabledMcpServers": ["alpha"],
	}`)
	write(t, filepath.Join(home, ".codebuddy.json"), fmt.Sprintf(`{
		"projects": {
			%q: {
				"mcpServers": {},
				"disabledMcpServers": ["beta"],
			},
		},
	}`, filepath.ToSlash(dir)))

	enabled, total := Count("codebuddy", dir)
	if enabled != 1 || total != 2 {
		t.Fatalf("enabled=%d total=%d, want 1/2", enabled, total)
	}
}

func TestCodeBuddyLegacyDisabledIsIgnored(t *testing.T) {
	home := homeDirFixture(t)
	dir := filepath.Join(home, "repo")
	write(t, filepath.Join(home, ".codebuddy", "mcp.json"), `{
		"mcpServers": {"chrome-devtools": {"command": "npx"}},
		"disabledMcpServers": ["chrome-devtools"]
	}`)

	// The CLI never reads disabledMcpServers from the user-scope file, so the
	// server is still enabled; the count must agree with "mcp list".
	enabled, total := Count("codebuddy", dir)
	if enabled != 1 || total != 1 {
		t.Fatalf("enabled=%d total=%d, want 1/1", enabled, total)
	}
}

func TestCodeBuddyProjectScope(t *testing.T) {
	home := homeDirFixture(t)
	dir := filepath.Join(home, "repo")
	write(t, filepath.Join(dir, ".mcp.json"), `{
		"mcpServers": {"local-tool": {"command": "x"}, "other": {"command": "y"}},
		"disabledMcpServers": ["other"]
	}`)

	enabled, total := Count("codebuddy", dir)
	if enabled != 1 || total != 2 {
		t.Fatalf("enabled=%d total=%d, want 1/2", enabled, total)
	}
}

func TestClaudeEntryDisabled(t *testing.T) {
	home := homeDirFixture(t)
	dir := filepath.Join(home, "repo")
	write(t, filepath.Join(home, ".claude.json"), `{
		"mcpServers": {
			"chrome-devtools": {"command": "npx", "disabled": true},
			"other": {"command": "x"}
		}
	}`)

	enabled, total := Count("claude", dir)
	if enabled != 1 || total != 2 {
		t.Fatalf("enabled=%d total=%d, want 1/2", enabled, total)
	}
}

func TestClaudeProjectNeedsApproval(t *testing.T) {
	home := homeDirFixture(t)
	dir := filepath.Join(home, "repo")
	write(t, filepath.Join(dir, ".mcp.json"), `{"mcpServers": {"approved": {}, "pending": {}}}`)
	write(t, filepath.Join(home, ".claude.json"), fmt.Sprintf(`{
		"projects": {%q: {"enabledMcpjsonServers": ["approved"]}}
	}`, filepath.ToSlash(dir)))

	enabled, total := Count("claude", dir)
	if enabled != 1 || total != 2 {
		t.Fatalf("enabled=%d total=%d, want 1/2", enabled, total)
	}
}

func TestAntigravity(t *testing.T) {
	home := homeDirFixture(t)
	write(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"),
		`{"mcpServers": {"chrome-devtools": {"command": "npx"}}}`)

	enabled, total := Count("antigravity", filepath.Join(home, "repo"))
	if enabled != 1 || total != 1 {
		t.Fatalf("enabled=%d total=%d, want 1/1", enabled, total)
	}
}

func TestUnknownAgent(t *testing.T) {
	if e, n := Count("generic", "/tmp"); e != 0 || n != 0 {
		t.Fatalf("got %d/%d, want 0/0", e, n)
	}
}

func TestStripJSONC(t *testing.T) {
	in := `{
		// line comment
		"url": "https://example.com/mcp", /* block */
		"servers": ["a", "b",],
	}`
	var doc map[string]any
	if err := json.Unmarshal(stripJSONC([]byte(in)), &doc); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if doc["url"] != "https://example.com/mcp" {
		t.Fatalf("url = %v", doc["url"])
	}
}

// resetMemo simulates a fresh process: the in-memory memo never survives a
// status-bar frame, so only the disk record can make a repeat frame cheap.
func resetMemo() {
	mu.Lock()
	cache = map[string]result{}
	mu.Unlock()
}

// clearTesting keeps the cache writes these tests depend on: CountCached skips
// them under STATUSLINE_TESTING=1, and the host exports that variable into every
// status-line child on a machine that runs the bar.
func clearTesting(t *testing.T) {
	t.Helper()
	t.Setenv("STATUSLINE_TESTING", "")
}

// TestCountCachedReusesTheRecord pins the contract the status bar relies on: a
// repeat frame answers from the record without touching the configuration, and
// an expired record re-reads it.
func TestCountCachedReusesTheRecord(t *testing.T) {
	clearTesting(t)
	home := homeDirFixture(t)
	dir := filepath.Join(home, "proj")
	cfg := filepath.Join(home, ".codebuddy", "mcp.json")
	write(t, cfg, `{"mcpServers": {"alpha": {"command": "a"}}}`)
	cacheDir := t.TempDir()

	if enabled, total := CountCached(cacheDir, "codebuddy", dir); enabled != 1 || total != 1 {
		t.Fatalf("enabled=%d total=%d, want 1/1", enabled, total)
	}

	// Delete the config: only the record can answer now.
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	resetMemo()
	if enabled, total := CountCached(cacheDir, "codebuddy", dir); enabled != 1 || total != 1 {
		t.Fatalf("record not reused: enabled=%d total=%d, want 1/1", enabled, total)
	}

	// Expire the record: the config is gone, so the count must drop to zero.
	path := recordPath(cacheDir, "codebuddy", dir)
	r, ok := readRecord(path)
	if !ok {
		t.Fatal("record missing")
	}
	r.At = time.Now().Add(-2 * diskTTL).UnixMilli()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	resetMemo()
	if enabled, total := CountCached(cacheDir, "codebuddy", dir); enabled != 0 || total != 0 {
		t.Fatalf("expired record must re-read: enabled=%d total=%d, want 0/0", enabled, total)
	}
}

// BenchmarkCountCachedRecordHit is the per-frame cost with --mcp: one small file
// read instead of five stats plus the JSONC parses.
func BenchmarkCountCachedRecordHit(b *testing.B) {
	home := b.TempDir()
	b.Setenv("USERPROFILE", home)
	b.Setenv("HOME", home)
	dir := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(home, ".codebuddy"), 0o755); err != nil {
		b.Fatal(err)
	}
	cfg := filepath.Join(home, ".codebuddy", "mcp.json")
	if err := os.WriteFile(cfg, []byte(`{"mcpServers": {"a": {"command": "x"}}}`), 0o600); err != nil {
		b.Fatal(err)
	}
	cacheDir := b.TempDir()
	if enabled, _ := CountCached(cacheDir, "codebuddy", dir); enabled != 1 {
		b.Fatal("warm-up failed")
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetMemo()
		CountCached(cacheDir, "codebuddy", dir)
	}
}

// BenchmarkCountCold is the path the status bar used before the record existed.
func BenchmarkCountCold(b *testing.B) {
	home := b.TempDir()
	b.Setenv("USERPROFILE", home)
	b.Setenv("HOME", home)
	dir := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(home, ".codebuddy"), 0o755); err != nil {
		b.Fatal(err)
	}
	cfg := filepath.Join(home, ".codebuddy", "mcp.json")
	if err := os.WriteFile(cfg, []byte(`{"mcpServers": {"a": {"command": "x"}}}`), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetMemo()
		Count("codebuddy", dir)
	}
}

func TestRecordPathInSubdirectory(t *testing.T) {
	cacheDir := t.TempDir()
	path := recordPath(cacheDir, "codebuddy", "C:/proj")
	rel, err := filepath.Rel(cacheDir, path)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(rel)
	if dir != "mcp" {
		t.Fatalf("expected recordPath to be in 'mcp' subdir, got %q (rel=%q)", dir, rel)
	}
}

func TestCountCachedMigratesLegacyRecord(t *testing.T) {
	clearTesting(t)
	home := homeDirFixture(t)
	dir := filepath.Join(home, "proj")
	cacheDir := t.TempDir()

	// Write legacy record in root of cacheDir
	legacy := legacyRecordPath(cacheDir, "codebuddy", dir)
	r := record{Version: recordVersion, Enabled: 2, Total: 3, At: time.Now().UnixMilli()}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, b, 0o644); err != nil {
		t.Fatal(err)
	}

	newPath := recordPath(cacheDir, "codebuddy", dir)
	if _, err := os.Stat(newPath); err == nil {
		t.Fatal("new record file already exists before migration")
	}

	enabled, total := CountCached(cacheDir, "codebuddy", dir)
	if enabled != 2 || total != 3 {
		t.Fatalf("expected migrated record 2/3, got %d/%d", enabled, total)
	}

	// Legacy file should be gone
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy record file still exists at %q", legacy)
	}

	// New file in mcp/ should exist
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("new record file not found at %q: %v", newPath, err)
	}
}

// TestCountCachedBudgetKeepsStaleRecord pins the contract that keeps the MCP
// segment on slow frames: an expired record is reused when the frame says it has
// no room to recount, and is still replaced once the frame has room, so the
// number can never go permanently stale.
func TestCountCachedBudgetKeepsStaleRecord(t *testing.T) {
	clearTesting(t)
	home := homeDirFixture(t)
	dir := filepath.Join(home, "proj")
	cfg := filepath.Join(home, ".codebuddy", "mcp.json")
	write(t, cfg, `{"mcpServers": {"alpha": {"command": "a"}, "beta": {"command": "b"}}}`)
	cacheDir := t.TempDir()

	if enabled, _ := CountCachedBudget(cacheDir, "codebuddy", dir, func() bool { return true }); enabled != 2 {
		t.Fatalf("首帧应重算, enabled=%d", enabled)
	}

	// 过期记录 + 删掉配置：只有旧记录还记得 2。
	path := recordPath(cacheDir, "codebuddy", dir)
	r, ok := readRecord(path)
	if !ok {
		t.Fatal("记录缺失")
	}
	r.At = time.Now().Add(-2 * diskTTL).UnixMilli()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	resetMemo()

	if enabled, _ := CountCachedBudget(cacheDir, "codebuddy", dir, func() bool { return false }); enabled != 2 {
		t.Fatalf("预算不足时应沿用旧值, enabled=%d", enabled)
	}

	resetMemo()
	if enabled, _ := CountCachedBudget(cacheDir, "codebuddy", dir, func() bool { return true }); enabled != 0 {
		t.Fatalf("预算充足时必须重算, enabled=%d", enabled)
	}
}

func TestOpenCodeLayeringAndJSONC(t *testing.T) {
	home := homeDirFixture(t)
	xdg := filepath.Join(home, "xdg")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dir := filepath.Join(home, "repo")

	// Global V2 config: alpha on, beta disabled, gamma on.
	write(t, filepath.Join(xdg, "opencode", "opencode.jsonc"), `{
		// global opencode v2 config
		"mcp": {
			"servers": {
				"alpha": {"type": "remote", "url": "https://a.example.com"},
				"beta":  {"type": "local", "command": ["x"], "disabled": true},
				"gamma": {"type": "local", "command": ["g"]},
			},
		},
	}`)
	// Direct project config: disables gamma (V1-style enabled:false), adds delta.
	write(t, filepath.Join(dir, "opencode.json"), `{
		"mcp": {
			"servers": {
				"gamma": {"type": "local", "command": ["g"], "enabled": false},
				"delta": {"type": "remote", "url": "https://d.example.com"}
			}
		}
	}`)
	// .opencode/opencode.jsonc overrides direct config: re-enables beta.
	write(t, filepath.Join(dir, ".opencode", "opencode.jsonc"), `{
		"mcp": {
			"servers": {
				"beta": {"type": "local", "command": ["x"], "disabled": false},
			}
		}
	}`)

	resetMemo()
	enabled, total := Count("opencode", dir)
	if enabled != 3 || total != 4 {
		t.Fatalf("enabled=%d total=%d, want 3/4 (alpha, beta, delta on; gamma off)", enabled, total)
	}
}

func TestCodexTOMLCountingAndLayering(t *testing.T) {
	home := homeDirFixture(t)
	codexHome := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", codexHome)
	dir := filepath.Join(home, "repo")

	write(t, filepath.Join(codexHome, "config.toml"), `
[mcp_servers.statusline]
command = "C:\\Users\\tester\\.agents\\statusline.exe"
args = ["mcp"]

[mcp_servers.openaiDeveloperDocs]
enabled = false # disabled globally

[mcp_servers.node_repl]
command = "node_repl"

[mcp_servers.node_repl.env]
enabled = false

[mcp_servers."chrome-devtools"]
command = "npx"
`)
	// Project config re-enables openaiDeveloperDocs and disables chrome-devtools.
	write(t, filepath.Join(dir, ".codex", "config.toml"), `
[mcp_servers.openaiDeveloperDocs]
enabled = true

[mcp_servers.'chrome-devtools']
enabled = false
`)

	resetMemo()
	enabled, total := Count("codex", dir)
	if enabled != 2 || total != 3 {
		t.Fatalf("codex enabled=%d total=%d, want 2/3 (node_repl + openaiDeveloperDocs on; chrome-devtools off; statusline excluded)", enabled, total)
	}
}

func TestCountClaudeLocalOverridesProjectAndSettingsJSON(t *testing.T) {
	home := homeDirFixture(t)
	dir := filepath.Join(home, "repo")
	// Same server "shared" defined in both project .mcp.json and local projects[dir].mcpServers:
	// local must win over project so "shared" is enabled without needing enabledMcpjsonServers.
	// Project-only "projOnly" is approved via .claude/settings.local.json.
	write(t, filepath.Join(home, ".claude.json"), `{
		"projects": {
			`+mustJSON(dir)+`: {
				"mcpServers": {
					"shared": {"command": "x"}
				}
			}
		}
	}`)
	write(t, filepath.Join(dir, ".mcp.json"), `{
		"mcpServers": {
			"shared": {"command": "y"},
			"projOnly": {"command": "z"},
			"projDisabled": {"command": "w", "disabled": true}
		}
	}`)
	write(t, filepath.Join(dir, ".claude", "settings.json"), `{
		"disabledMcpjsonServers": ["projOnly"]
	}`)
	write(t, filepath.Join(dir, ".claude", "settings.local.json"), `{
		"enabledMcpjsonServers": ["projOnly", "projDisabled"]
	}`)
	resetMemo()
	enabled, total := Count("claude", dir)
	if enabled != 2 || total != 3 {
		t.Fatalf("claude enabled=%d total=%d, want 2/3 (shared=local on, projOnly approved, projDisabled disabled)", enabled, total)
	}
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
