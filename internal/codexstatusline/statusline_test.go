package codexstatusline

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildTreeMatchesStatuslineTwoRowShape(t *testing.T) {
	t.Setenv("USERPROFILE", "C:/Users/tester")
	t.Setenv("HOME", "C:/Users/tester")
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
}
