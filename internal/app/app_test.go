package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE_AGY", "")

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
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 140, ObserveAgy: true})
	if _, err := os.Stat(obsPath); err != nil {
		t.Fatalf("expected observation file to exist when ObserveAgy=true: %v", err)
	}

	// Remove and verify env var enables it too.
	_ = os.Remove(obsPath)
	t.Setenv("STATUSLINE_OBSERVE_AGY", "1")
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 140})
	if _, err := os.Stat(obsPath); err != nil {
		t.Fatalf("expected observation file to exist when STATUSLINE_OBSERVE_AGY=1: %v", err)
	}
}
