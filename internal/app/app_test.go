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

func TestBarAntigravityRendersNativeSpeedOnLine1(t *testing.T) {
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
	if !strings.Contains(res.Layout.Line1Right, "181.9t/s") {
		t.Fatalf("expected 181.9t/s on line1_right, got %q", res.Layout.Line1Right)
	}
	if strings.Contains(res.Layout.Line2, "181.9t/s") {
		t.Fatalf("antigravity speed should stay on line1, not line2: %q", res.Layout.Line2)
	}
}
