package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hughcube/statusline/internal/budget"
)

func TestBarWithSharesTitleCacheForUUIDSession(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_TESTING", "1")

	sid := "96efab6b-64f5-4101-a8d4-4683d4b2dd03"
	titleDir := filepath.Join(cacheDir, "statusline", "title")
	if err := os.MkdirAll(titleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cacheFile := filepath.Join(titleDir, "title_"+sid[:8])
	if err := os.WriteFile(cacheFile, []byte("修复状态栏标题与账单\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	payload := []byte(`{
		"product": "antigravity",
		"workspace": {"current_dir": "C:/fixture/project"},
		"model": {"display_name": "Gemini 3.8 Flash"},
		"version": "1.5.3",
		"session_id": "` + sid + `",
		"context_window": {"context_window_size": 1048576, "total_input_tokens": 1000, "total_output_tokens": 200},
		"terminal_width": 140
	}`)

	res := BarWith(payload, "auto", 140, false)
	if !strings.Contains(res.Output, "修复状态栏标题与账单") {
		t.Fatalf("BarWith output does not contain shared title:\n%s", res.Output)
	}
	if strings.Contains(res.Output, sid) {
		t.Fatalf("BarWith output still leaked raw UUID:\n%s", res.Output)
	}
}

func TestBarWithOptionsObserveAgyDefaultOffAndOptIn(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	clearObserveEnv(t)

	payload := []byte(`{
		"product": "antigravity",
		"workspace": {"current_dir": "C:/fixture/project"},
		"model": {"id": "Gemini 3.8 Flash (High)", "display_name": "Gemini 3.8 Flash (High)"},
		"version": "1.5.10",
		"email": "obs@example.com",
		"plan_tier": "Google AI Pro",
		"quota": {
			"gemini-5h": {"remaining_fraction": 0.75, "reset_time": "2026-12-01T11:00:00Z"},
			"gemini-weekly": {"remaining_fraction": 0.90, "reset_time": "2026-12-08T06:00:00Z"}
		},
		"terminal_width": 140
	}`)

	obsPath := filepath.Join(cacheDir, "statusline", "observations", "antigravity", "obs@example.com.json")

	// Default off: neither flag nor env var set -> file must not be created.
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 140})
	if _, err := os.Stat(obsPath); !os.IsNotExist(err) {
		t.Fatalf("expected observation file not to exist when disabled, err=%v", err)
	}

	// Enabled via flag -> file must be created.
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 140, Observe: "1"})
	if _, err := os.Stat(obsPath); err != nil {
		t.Fatalf("expected observation file to exist when ObserveAgy=true: %v", err)
	}

	// Remove and verify env var enables it too.
	_ = os.Remove(obsPath)
	t.Setenv("STATUSLINE_OBSERVE", "1")
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 140})
	if _, err := os.Stat(obsPath); err != nil {
		t.Fatalf("expected observation file to exist when STATUSLINE_OBSERVE=1: %v", err)
	}
}

// TestMCPCountSurvivesExhaustedBudget pins what --mcp must do on a slow frame:
// the segment stays on the line with the last known count instead of vanishing.
// The old outer gate (opts.MCPEnabled && budget.Allow()) dropped it entirely,
// which is exactly the frame the user notices.
func TestMCPCountSurvivesExhaustedBudget(t *testing.T) {
	cacheDir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AI_CACHE_HOME", cacheDir)
	clearObserveEnv(t)
	t.Setenv("STATUSLINE_BILLING", "off")
	t.Setenv("CODEBUDDY_AUTH_TOKEN", "")

	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(home, ".codebuddy"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, ".codebuddy", "mcp.json")
	if err := os.WriteFile(cfg, []byte(`{"mcpServers": {"alpha": {"command": "a"}, "beta": {"command": "b"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"` + filepath.ToSlash(proj) + `"},"model":{"display_name":"Demo"}}`)

	if res := BarWithOptions(payload, "codebuddy", BarOptions{MCPEnabled: true}); !strings.Contains(res.Output, "MCP×2") {
		t.Fatalf("first frame must render the MCP segment: %s", res.Output)
	}

	// Expire the record and delete the config: a recount answers 0, the stale
	// record still answers 2.
	records, err := filepath.Glob(filepath.Join(cacheDir, "statusline", "mcp", "mcp-codebuddy-*.json"))
	if err != nil || len(records) != 1 {
		t.Fatalf("record files unexpected: %v %v", records, err)
	}
	var rec map[string]any
	raw, err := os.ReadFile(records[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	rec["at"] = float64(time.Now().Add(-2 * time.Hour).UnixMilli())
	out, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(records[0], out, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}

	// A frame that has already spent its budget must keep showing MCP×2.
	t.Setenv("STATUSLINE_BUDGET_MS", "1")
	budget.Frame()
	time.Sleep(5 * time.Millisecond)
	res := BarWithOptions(payload, "codebuddy", BarOptions{MCPEnabled: true, ContinueBudget: true})
	if !strings.Contains(res.Output, "MCP×2") {
		t.Fatalf("MCP segment must survive an exhausted budget: %s", res.Output)
	}

	// A frame with room recounts to 0 and drops the segment: staleness is bounded.
	t.Setenv("STATUSLINE_BUDGET_MS", "2000")
	budget.Frame()
	res = BarWithOptions(payload, "codebuddy", BarOptions{MCPEnabled: true, ContinueBudget: true})
	if strings.Contains(res.Output, "MCP") {
		t.Fatalf("room to recount must clear the segment: %s", res.Output)
	}
}

func TestBarOpenCodePrefersLiveMCPCount(t *testing.T) {
	cacheDir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_TESTING", "1")
	clearObserveEnv(t)

	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "opencode", "opencode.json"),
		[]byte(`{"mcp":{"servers":{"disk-only":{"type":"local","command":["x"]}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Payload carries live connected MCP count (4) -> must beat disk count (1).
	livePayload := []byte(`{
		"product": "opencode",
		"workspace": {"current_dir": "` + filepath.ToSlash(proj) + `"},
		"model": {"display_name": "Gemini 4 Neon"},
		"version": "2.5.1",
		"mcp": {"enabled": 4}
	}`)
	res := BarWithOptions(livePayload, "auto", BarOptions{WidthOverride: 140, MCPEnabled: true})
	if res.Agent != "opencode" {
		t.Fatalf("agent = %q, want opencode", res.Agent)
	}
	if !strings.Contains(res.Layout.Line2, "MCP×4") {
		t.Fatalf("expected live MCP×4 in line2, got %q", res.Layout.Line2)
	}

	// Payload without mcp.enabled falls back to opencode.json on disk (1).
	diskPayload := []byte(`{
		"product": "opencode",
		"workspace": {"current_dir": "` + filepath.ToSlash(proj) + `"},
		"model": {"display_name": "Gemini 4 Neon"},
		"version": "2.5.1"
	}`)
	res = BarWithOptions(diskPayload, "auto", BarOptions{WidthOverride: 140, MCPEnabled: true})
	if !strings.Contains(res.Layout.Line2, "MCP×1") {
		t.Fatalf("expected disk fallback MCP×1 in line2, got %q", res.Layout.Line2)
	}
}

func TestBarAntigravityRendersNativeSpeedOnLine2(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_TESTING", "1")
	clearObserveEnv(t)

	payload := []byte(`{
		"product": "antigravity",
		"workspace": {"current_dir": "C:/fixture/project"},
		"model": {"display_name": "Gemini 4 Neon (XHigh)"},
		"version": "1.5.28",
		"session_id": "11111111-2222-3333-4444-555555555555",
		"context_window": {"context_window_size": 1048576, "total_input_tokens": 32800, "total_output_tokens": 7300, "cache_read_input_tokens": 25000},
		"cost": {"tokens_per_second": 181.9},
		"terminal_width": 160
	}`)
	res := BarWithOptions(payload, "auto", BarOptions{WidthOverride: 160})
	if !strings.Contains(res.Layout.Line2, "181.9t/s") {
		t.Fatalf("expected 181.9t/s on line2, got %q", res.Layout.Line2)
	}
	if strings.Contains(res.Layout.Line1Right, "181.9t/s") {
		t.Fatalf("antigravity speed should be on line2, not line1: %q", res.Layout.Line1Right)
	}
}

// TestCodeBuddySpeedFromTranscript pins the wiring: a payload build that
// reports no speed is filled from the session transcript the payload names, and
// a build that reports one keeps its own number. The transcript value excludes
// the first-token wait, which is why it reads higher than the same call's
// duration would suggest.
func TestCodeBuddySpeedFromTranscript(t *testing.T) {
	home := t.TempDir()
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_SPEED", "")
	t.Setenv("STATUSLINE_BILLING", "off")
	t.Setenv("CODEBUDDY_AUTH_TOKEN", "")

	sid := "01a263e2-b95b-7524-ad27-4167f6f1575a"
	dir := filepath.Join(home, ".codebuddy", "projects", "c-fixture-project")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(dir, sid+".jsonl")
	// 400 tokens over 2000 ms of which 1000 ms was the first-token wait: the
	// decode rate is 400 t/s, while the call as a whole is 200 t/s.
	line := `{"type":"function_call","providerData":{"rawUsage":{"model_calls":[{"attempt_no":1,"output_tokens":400,"duration_ms":2000,"time_to_first_token_ms":1000}]}}}` + "\n"
	if err := os.WriteFile(transcript, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	payload := []byte(`{
		"hook_event_name": "Status",
		"session_id": "` + sid + `",
		"transcript_path": "` + strings.ReplaceAll(transcript, `\`, `\\`) + `",
		"workspace": {"current_dir": "C:/fixture/project"},
		"model": {"display_name": "Deepseek-V4.1-Flash"},
		"version": "2.138.0",
		"cost": {"total_duration_ms": 9000},
		"context_window": {"context_window_size": 1000000, "total_input_tokens": 1000, "total_output_tokens": 200}
	}`)

	res := BarWithOptions(payload, "codebuddy", BarOptions{WidthOverride: 200})
	if res.Fields.SpeedTPS != 400 {
		t.Fatalf("SpeedTPS = %v, want 400 (400 tokens / 1000 ms decode window)", res.Fields.SpeedTPS)
	}
	// The rate reads on line 2, in front of the model, the same slot opencode and
	// antigravity use. The session duration stays with the token counters.
	if !strings.Contains(res.Layout.Line2, "400.0t/s") {
		t.Fatalf("line2 does not show the speed: %q", res.Layout.Line2)
	}
	if strings.Contains(res.Layout.Line1Right, "t/s") {
		t.Fatalf("codebuddy speed belongs on line2, not line1: %q", res.Layout.Line1Right)
	}
	if !strings.Contains(res.Layout.Line1Right, "0m9s") {
		t.Fatalf("line1.right dropped the session duration: %q", res.Layout.Line1Right)
	}
	if strings.Index(res.Layout.Line2, "400.0t/s") > strings.Index(res.Layout.Line2, "Deepseek") {
		t.Fatalf("speed must precede the model segment: %q", res.Layout.Line2)
	}

	// A build that reports its own number wins over the transcript.
	own := []byte(strings.Replace(string(payload), `"total_duration_ms": 9000`, `"total_duration_ms": 9000, "tokens_per_second": 88.5`, 1))
	res = BarWithOptions(own, "codebuddy", BarOptions{WidthOverride: 200})
	if res.Fields.SpeedTPS != 88.5 {
		t.Fatalf("SpeedTPS = %v, want the payload's 88.5", res.Fields.SpeedTPS)
	}
}

// TestBarWithCodeBuddyTokenNeverSpawnsFromTestBinary pins the fork-bomb fix:
// even when STATUSLINE_TESTING is cleared and a live CODEBUDDY_AUTH_TOKEN is
// inherited from the host environment with an empty cache dir, BarWithOptions
// must never self-exec the go test binary as a detached __billingcache worker.
func TestBarWithCodeBuddyTokenNeverSpawnsFromTestBinary(t *testing.T) {
	home := t.TempDir()
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_BILLING", "")
	t.Setenv("STATUSLINE_SPEED", "off")
	t.Setenv("CODEBUDDY_AUTH_TOKEN", fakeJWT(map[string]string{"sub": "u-fork-guard", "nickname": "guard"}))

	payload := []byte(`{
		"hook_event_name": "Status",
		"session_id": "fork-guard-session",
		"workspace": {"current_dir": "C:/fixture/project"},
		"model": {"display_name": "Demo"},
		"version": "2.138.0"
	}`)

	BarWithOptions(payload, "codebuddy", BarOptions{WidthOverride: 160})
	BarWithOptions(payload, "codebuddy", BarOptions{WidthOverride: 160})

	locks, _ := filepath.Glob(filepath.Join(cacheDir, "statusline", "billing", "*.lock"))
	if len(locks) != 0 {
		t.Fatalf("billing lock left behind after suppressed test-binary spawn: %v", locks)
	}
}

func TestBarAntigravityUltraMultiplierFromEnv(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_TESTING", "1")
	t.Setenv("STATUSLINE_BILLING", "off")
	t.Setenv("HAIKIT_ACCOUNT", "6fengchao@gmail.com")
	t.Setenv("HAIKIT_ACCOUNT_MULTIPLIER", "5")

	payload := []byte(`{
		"product": "antigravity",
		"workspace": {"current_dir": "C:/fixture/project"},
		"model": {"display_name": "Gemini 4 Hydrogen (High)"},
		"version": "1.5.32",
		"plan_tier": "Google AI Ultra",
		"quota": {
			"3p-5h": {"remaining_fraction": 1},
			"3p-weekly": {"remaining_fraction": 0, "reset_in_seconds": 86400}
		},
		"terminal_width": 160
	}`)

	res := BarWithOptions(payload, "antigravity", BarOptions{WidthOverride: 160})
	if !strings.Contains(res.Output, "6fengchao@gmail.com(Ultra5x)") {
		t.Fatalf("expected 6fengchao@gmail.com(Ultra5x) in output:\n%s", res.Output)
	}
}

func TestBarForceWidthOverridesLiveAndJSON(t *testing.T) {
	t.Setenv("STATUSLINE_TESTING", "1")
	t.Setenv("AI_CACHE_HOME", t.TempDir())
	live := filepath.Join(t.TempDir(), "width.live")
	if err := os.WriteFile(live, []byte("200\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STATUSLINE_WIDTH_FILE", live)

	payload := []byte(`{"product":"antigravity","model":{"display_name":"M"},"version":"1","terminal_width":120}`)
	res := BarWithOptions(payload, "antigravity", BarOptions{ForceWidth: 157})
	if res.ProbeW != 157 {
		t.Fatalf("ForceWidth must beat live file and jsonWidth, got %d (%s)", res.ProbeW, res.WidthFrom)
	}
}
