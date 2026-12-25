package main

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/hughcube/statusline/internal/app"
)

// The observe flag is the only contract in this binary that a launcher types by
// hand, and it had no test: dropping IsBoolFlag would make a bare --observe exit
// 2 and blank the line, and un-normalising the blank value would make a flag the
// user typed fall back to the environment.
func TestObserveFlagParsing(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, ""},                                       // absent: defer to STATUSLINE_OBSERVE
		{[]string{"--observe"}, "true"},                 // bare form must not exit 2
		{[]string{"--observe=1"}, "1"},                  //
		{[]string{"--observe=off"}, "off"},              // one frame off, beats the environment
		{[]string{"--observe="}, "true"},                // explicit empty is still "on"
		{[]string{"--observe=  "}, "true"},              // blank is still "on"
		{[]string{"--observe", "--observe=off"}, "off"}, // last one wins, like every flag
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("bar", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var v observeFlag
		fs.Var(&v, "observe", "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatalf("Parse(%q) 失败: %v", c.args, err)
		}
		if got := string(v); got != c.want {
			t.Fatalf("Parse(%q) = %q, want %q", c.args, got, c.want)
		}
	}
}

// The removed per-agent spellings must stay removed: they are not silently
// accepted, and they are not silently ignored either -- the flag set rejects
// them, which is what makes a stale command visible instead of quietly wrong.
func TestRemovedObserveSpellingsAreRejected(t *testing.T) {
	for _, arg := range []string{"--observe-agy", "--observe-cb"} {
		fs := flag.NewFlagSet("bar", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var v observeFlag
		fs.Var(&v, "observe", "")
		if err := fs.Parse([]string{arg}); err == nil {
			t.Fatalf("%s 应该被拒绝，实际被接受了", arg)
		}
	}
}

// Keep heavy stdlib packages out of the statusline binary: net/http, net,
// crypto/tls, and regexp all pay init/DLL cost on every short-lived frame
// even though only the detached __billingcache/__gitcache workers use them.
func TestNoHeavyStartupDeps(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not in PATH")
	}
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	forbidden := map[string]bool{
		"net":         true,
		"net/http":    true,
		"crypto/tls":  true,
		"crypto/x509": true,
		"regexp":      true,
	}
	for _, dep := range strings.Fields(string(out)) {
		if forbidden[dep] {
			t.Errorf("forbidden startup dependency reintroduced: %s", dep)
		}
	}
}

func TestFormatBarOutputJSONAndText(t *testing.T) {
	t.Setenv("STATUSLINE_TESTING", "1")
	raw := []byte(`{
		"product": "opencode",
		"workspace": {"current_dir": "C:/fixture/project"},
		"model": {"display_name": "Gemini 4 Neon", "variant": "high"},
		"agent": {"name": "build"},
		"version": "2.5.1",
		"session_id": "ses_1",
		"session_name": "bottom-bar",
		"context_window": {
			"context_window_size": 1000000,
			"total_input_tokens": 50000,
			"total_output_tokens": 4000,
			"used_percentage": 12.4
		},
		"cost": {"total_cost_usd": 0.15, "total_duration_ms": 12000},
		"mcp": {"enabled": 2}
	}`)
	res := app.BarWithOptions(raw, "auto", app.BarOptions{WidthOverride: 130, MCPEnabled: true})

	textOut, err := formatBarOutput(res, "text")
	if err != nil || textOut != res.Output {
		t.Fatalf("text format mismatch: err=%v", err)
	}

	jsonOut, err := formatBarOutput(res, "json")
	if err != nil {
		t.Fatalf("json format failed: %v", err)
	}
	if strings.Contains(jsonOut, "\x1b") {
		t.Fatalf("json output must not contain ANSI escapes: %q", jsonOut)
	}
	var doc barJSON
	if err := json.Unmarshal([]byte(jsonOut), &doc); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, jsonOut)
	}
	if doc.Agent != "opencode" || doc.Width != 130 {
		t.Fatalf("unexpected header: %+v", doc)
	}
	if !strings.Contains(doc.Line1.Right, "124.0K(12%)") || !strings.Contains(doc.Line1.Right, "bottom-bar") {
		t.Fatalf("unexpected line1.right: %q", doc.Line1.Right)
	}
	if !strings.Contains(doc.Line2, "MCP×2") || !strings.Contains(doc.Line2, "Gemini 4 Neon 1.0M high") || strings.Contains(doc.Line2, "[build]") || !strings.Contains(doc.Line2, "v2.5.1") {
		t.Fatalf("unexpected line2: %q", doc.Line2)
	}
	if doc.Meta.UsedPct != 12 || doc.Meta.MCPEnabled != 2 || doc.Meta.CostUSD != 0.15 {
		t.Fatalf("unexpected meta: %+v", doc.Meta)
	}

	if _, err := formatBarOutput(res, "yaml"); err == nil {
		t.Fatalf("expected invalid format error")
	}

	// Non-finite string fields ("NaN", "Infinity") must never fail json.Marshal
	// or overflow used_pct.
	badRaw := []byte(`{
		"product": "antigravity",
		"workspace": {"current_dir": "C:/fixture/project"},
		"model": {"display_name": "Gemini Neon (High)"},
		"context_window": {"context_window_size": 1000000, "total_input_tokens": 1000, "used_percentage": "Infinity"},
		"cost": {"total_cost_usd": "NaN"}
	}`)
	badRes := app.BarWithOptions(badRaw, "auto", app.BarOptions{WidthOverride: 130})
	badJSON, err := formatBarOutput(badRes, "json")
	if err != nil {
		t.Fatalf("json format failed on non-finite payload: %v", err)
	}
	var badDoc barJSON
	if err := json.Unmarshal([]byte(badJSON), &badDoc); err != nil {
		t.Fatalf("invalid json output on non-finite payload: %v\n%s", err, badJSON)
	}
	if badDoc.Meta.CostUSD != 0 || badDoc.Meta.UsedPct < 0 {
		t.Fatalf("unexpected meta on non-finite payload: %+v", badDoc.Meta)
	}
}

func TestRunInitCommandDryRunAndTargetOrder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home+"/.config")

	// Target before flag and flag before target must both succeed.
	if code := runInit([]string{"opencode", "--dry-run"}); code != 0 {
		t.Fatalf("runInit(opencode --dry-run) = %d, want 0", code)
	}
	if code := runInit([]string{"--dry-run", "claude"}); code != 0 {
		t.Fatalf("runInit(--dry-run claude) = %d, want 0", code)
	}
	if code := runInit([]string{"--help"}); code != 0 {
		t.Fatalf("runInit(--help) = %d, want 0", code)
	}
	if code := runInit(nil); code != 2 {
		t.Fatalf("runInit(nil) = %d, want 2", code)
	}
	if code := runInit([]string{"unknown-cli"}); code != 1 {
		t.Fatalf("runInit(unknown-cli) = %d, want 1", code)
	}
	// Interleaved flags after the target (especially --dry-run) must never be
	// silently swallowed into positional args and trigger a real write.
	if code := runInit([]string{"--bin", "/custom/statusline", "claude", "--dry-run"}); code != 0 {
		t.Fatalf("runInit(--bin ... claude --dry-run) = %d, want 0", code)
	}
	if _, err := os.Stat(home + "/.claude/settings.json"); !os.IsNotExist(err) {
		t.Fatalf("--dry-run after target was ignored and wrote config: %v", err)
	}
	// Space-separated boolean override ("--mcp false") must fail cleanly instead
	// of treating "false" as an extra positional arg and enabling --mcp.
	if code := runInit([]string{"claude", "--mcp", "false"}); code != 2 {
		t.Fatalf("runInit(claude --mcp false) = %d, want 2", code)
	}
}
