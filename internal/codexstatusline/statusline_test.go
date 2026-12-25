package codexstatusline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hughcube/statusline/internal/agent"
	"github.com/hughcube/statusline/internal/billing"
)

func TestBuildTreeMatchesStatuslineTwoRowShape(t *testing.T) {
	t.Setenv("USERPROFILE", "C:/Users/tester")
	t.Setenv("HOME", "C:/Users/tester")
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("HAIKIT_ACCOUNT", "")
	t.Setenv("STATUSLINE_TESTING", "1")

	raw := []byte(`{
		"app":{"cli_version":"0.177.1"},
		"thread":{
			"id":"thread-id",
			"name":"ai-hook",
			"agent":{"state":"working"},
			"model":{"display_name":"DeepSeek-V4-Flash","provider":"deepseek","reasoning_level":"max"},
			"workspace":{"cwd":"C:/Users/tester/Data/ms/ai-hook"},
			"usage":{
				"context":{"context_window_size":200000,"used_tokens":1000,"used_percentage":1},
				"total":{"total_input_tokens":73400000,"output_tokens":130600,"cache_read_input_tokens":500000}
			}
		}
	}`)
	out, err := BuildTree(raw, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := json.Unmarshal(out, &tree); err != nil {
		t.Fatal(err)
	}
	if tree["type"] != "col" {
		t.Fatalf("root type = %v", tree["type"])
	}
	rows := tree["children"].([]any)
	if len(rows) != 2 {
		t.Fatalf("logical rows = %d, want 2", len(rows))
	}

	// Row 1 must split left (workspace/git) and right (context/usage/title)
	// with justify=between, matching the native statusline layout spec.
	row1 := rows[0].(map[string]any)
	if row1["type"] != "row" {
		t.Fatalf("row1 type = %v, want row", row1["type"])
	}
	row1Props := row1["props"].(map[string]any)
	if row1Props["justify"] != "between" {
		t.Fatalf("row1 justify = %v, want between", row1Props["justify"])
	}
	row1Children := row1["children"].([]any)
	if len(row1Children) != 2 {
		t.Fatalf("row1 children = %d, want 2 (left + right)", len(row1Children))
	}
	leftText := row1Children[0].(map[string]any)["children"].([]any)[0].(string)
	rightText := row1Children[1].(map[string]any)["children"].([]any)[0].(string)
	if leftText != "~/Data/ms/ai-hook" {
		t.Fatalf("row1 left = %q, want ~/Data/ms/ai-hook", leftText)
	}
	if rightText != "1.0K(1%) | In:73.4M Out:130.6K Cache:500.0K" {
		t.Fatalf("row1 right = %q", rightText)
	}

	if strings.Count(string(out), "ai-hook") != 1 {
		t.Fatalf("project name should appear once, got %s", out)
	}
	if strings.Contains(string(out), " |  | ") {
		t.Fatalf("duplicate separator in tree: %s", out)
	}
	if strings.Contains(string(out), `"children":null`) {
		t.Fatalf("children must never be null: %s", out)
	}
}

func TestBuildTreeEdgeCases(t *testing.T) {
	t.Setenv("USERPROFILE", "C:/Users/tester")
	t.Setenv("HOME", "C:/Users/tester")
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("HAIKIT_ACCOUNT", "")
	t.Setenv("STATUSLINE_TESTING", "1")

	t.Run("empty state produces valid empty array children", func(t *testing.T) {
		out, err := BuildTree([]byte(`{}`), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), `"children":null`) {
			t.Fatalf("null children in empty state: %s", out)
		}
		var tree map[string]any
		if err := json.Unmarshal(out, &tree); err != nil {
			t.Fatal(err)
		}
		rows, ok := tree["children"].([]any)
		if !ok || len(rows) != 0 {
			t.Fatalf("rows = %#v, want empty slice", tree["children"])
		}
	})

	t.Run("missing cwd right-aligns row1 without leading separator", func(t *testing.T) {
		raw := []byte(`{
			"app":{"cli_version":"v0.177.1"},
			"account":{"rate_limits":[{
				"limit_id":"other",
				"secondary_limit":{"used_percent":142.4,"window_minutes":10080}
			}]},
			"thread":{
				"model":{"display_name":"DeepSeek-V4.1-Flash[1m] (High)\n","reasoning_level":"high","service_tier":"fast"},
				"usage":{
					"context":{"context_window_size":1000000,"used_tokens":999990,"used_percentage":120},
					"total":{"total_input_tokens":50000,"output_tokens":0}
				}
			}
		}`)
		out, err := BuildTree(raw, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		s := string(out)
		if strings.Contains(s, `" | `) {
			t.Fatalf("leading separator leaked when cwd is empty: %s", s)
		}
		if strings.Contains(s, "vv0.177.1") {
			t.Fatalf("double v prefix in version: %s", s)
		}
		if strings.Contains(s, "1000.0K") {
			t.Fatalf("unexpected 1000.0K rounding: %s", s)
		}
		var tree map[string]any
		if err := json.Unmarshal(out, &tree); err != nil {
			t.Fatal(err)
		}
		row1 := tree["children"].([]any)[0].(map[string]any)
		if row1["props"].(map[string]any)["justify"] != "end" {
			t.Fatalf("row1 justify without cwd = %v, want end", row1["props"])
		}
		for _, want := range []string{
			"999.9K(100%)",
			"In:50.0K Out:0.0K",
			"7d 100%",
			"DeepSeek-V4.1-Flash 1.0M high fast",
			"v0.177.1",
		} {
			if !strings.Contains(s, want) {
				t.Errorf("missing %q in %s", want, s)
			}
		}
	})

	t.Run("line1 left-only uses justify start and omits empty line2 row", func(t *testing.T) {
		raw := []byte(`{"thread":{"workspace":{"cwd":"C:/Users/tester/proj"}}}`)
		out, err := BuildTree(raw, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		var tree map[string]any
		if err := json.Unmarshal(out, &tree); err != nil {
			t.Fatal(err)
		}
		rows := tree["children"].([]any)
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1 (%s)", len(rows), out)
		}
		row1 := rows[0].(map[string]any)
		if row1["props"].(map[string]any)["justify"] != "start" {
			t.Fatalf("row1 justify left-only = %v, want start", row1["props"])
		}
	})

	t.Run("fractional used_percentage parses and rounds cleanly", func(t *testing.T) {
		raw := []byte(`{
			"thread":{
				"workspace":{"cwd":"C:/Users/tester/proj"},
				"usage":{
					"context":{"context_window_size":200000,"used_tokens":85200,"used_percentage":42.6}
				}
			}
		}`)
		out, err := BuildTree(raw, t.TempDir())
		if err != nil {
			t.Fatalf("BuildTree failed on fractional used_percentage: %v", err)
		}
		if !strings.Contains(string(out), "85.2K(43%)") {
			t.Fatalf("expected 85.2K(43%%), got %s", out)
		}
	})
}

func TestBuildTreeLine2IncludesBillingMCPQuotasAndDedupsProvider(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	cacheDir := t.TempDir()
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("HAIKIT_ACCOUNT", "")
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_BILLING", "")
	t.Setenv("TEST_DS_CODEX_KEY", "fixture-codex-ds-token")

	cfg := `
model_provider = "deepseek"

[model_providers.deepseek]
base_url = "https://api.deepseek.com/"
env_key = "TEST_DS_CODEX_KEY"

[mcp_servers.statusline]
command = "statusline"

[mcp_servers.node_repl]
command = "node_repl"

[mcp_servers.docs]
command = "docs"
enabled = false
`
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pre-populate fresh billing cache so BuildTree reads it without network I/O.
	src := agent.BillingSource{Provider: "deepseek", Token: "fixture-codex-ds-token"}
	billPath := billing.CachePath(cacheDir, src)
	if err := os.MkdirAll(filepath.Dir(billPath), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	billJSON := `{"version":1,"fetched_at":` + jsonInt(now) + `,"last_attempt":` + jsonInt(now) + `,"status":"ok","response":{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"10.26"}]}}`
	if err := os.WriteFile(billPath, []byte(billJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	raw := []byte(`{
		"app":{"cli_version":"0.177.1"},
		"account":{"rate_limits":[{
			"limit_id":"codex",
			"primary_limit":{"used_percent":23,"window_minutes":300,"resets_at":1797060997},
			"secondary_limit":{"used_percent":41,"window_minutes":10080,"resets_at":1797477024}
		}]},
		"thread":{
			"model":{"display_name":"DeepSeek-V4-Flash","provider":"deepseek","reasoning_level":"high"},
			"workspace":{"cwd":"` + filepath.ToSlash(filepath.Join(home, "proj")) + `"},
			"usage":{"context":{"context_window_size":1000000,"used_tokens":132500,"used_percentage":13}}
		}
	}`)
	out, err := BuildTree(raw, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := json.Unmarshal(out, &tree); err != nil {
		t.Fatal(err)
	}
	rows := tree["children"].([]any)
	line2Text := rows[1].(map[string]any)["children"].([]any)[0].(map[string]any)["children"].([]any)[0].(string)

	for _, want := range []string{
		"DeepSeek ¥10.26",
		"23%(",
		")/41%(",
		"MCP×1",
		"DeepSeek-V4-Flash 1.0M high",
		"v0.177.1",
	} {
		if !strings.Contains(line2Text, want) {
			t.Errorf("line2 missing %q: %q", want, line2Text)
		}
	}
	// Bare "deepseek" provider tag must be deduplicated when "DeepSeek ¥10.26" is shown.
	if strings.HasPrefix(line2Text, "deepseek | ") {
		t.Fatalf("redundant provider label before DeepSeek balance: %q", line2Text)
	}
	// Order check: billing < quotas < MCP < model < version
	iBill := strings.Index(line2Text, "DeepSeek ¥10.26")
	iQuota := strings.Index(line2Text, "23%(")
	iMCP := strings.Index(line2Text, "MCP×1")
	iModel := strings.Index(line2Text, "DeepSeek-V4-Flash")
	iVer := strings.Index(line2Text, "v0.177.1")
	if !(iBill < iQuota && iQuota < iMCP && iMCP < iModel && iModel < iVer) {
		t.Fatalf("line2 segment order wrong: %q", line2Text)
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
