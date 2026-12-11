package codexstatusline

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildTreeProducesTwoLogicalRows(t *testing.T) {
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
}
