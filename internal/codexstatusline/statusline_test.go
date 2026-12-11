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
			"usage":{"context":{"context_window_size":200000,"used_tokens":1000,"used_percentage":1}}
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

	t.Run("missing cwd has no leading separator", func(t *testing.T) {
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
			t.Fatalf("formatCount rounded into 1000.0K instead of 1.0M: %s", s)
		}
		for _, want := range []string{
			"1.0M(100%)",
			"In:50.0K",
			"7d 100%",
			"DeepSeek-V4.1-Flash 1.0M high fast",
			"v0.177.1",
		} {
			if !strings.Contains(s, want) {
				t.Errorf("missing %q in %s", want, s)
			}
		}
	})

	t.Run("line1 only omits empty line2 row", func(t *testing.T) {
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
	})
}
