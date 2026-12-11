package codexstatusline

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestServeMCPHandshakeAndStatuslineRead(t *testing.T) {
	t.Setenv("USERPROFILE", "C:/Users/tester")
	t.Setenv("HOME", "C:/Users/tester")
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("HAIKIT_ACCOUNT", "")
	t.Setenv("STATUSLINE_TESTING", "1")

	stateRaw := `{
		"account":{"rate_limits":[{
			"limit_id":"codex",
			"primary_limit":{"used_percent":23,"window_minutes":300,"resets_at":1797060997},
			"secondary_limit":{"used_percent":41,"window_minutes":10080,"resets_at":1797477024}
		}]},
		"app":{"cli_version":"0.177.1","display_mode":"standard"},
		"config":{"statusline_items":[],"profile":"deepseek"},
		"thread":{
			"id":"01a26486-aa4d-7cf0-aebb-17546b365298",
			"name":"statusline 优化",
			"agent":{"state":"ready"},
			"model":{"display_name":"DeepSeek-V4-Flash","provider":"deepseek","reasoning_level":"high"},
			"workspace":{"cwd":"C:/Users/tester/Data/ms/ai-hook"},
			"usage":{
				"context":{"context_window_size":1000000,"used_tokens":132500,"used_percentage":13},
				"total":{"total_input_tokens":6092151,"cache_read_input_tokens":130816,"cache_write_input_tokens":0,"other_input_tokens":0,"output_tokens":63389},
				"cost":{"total_cost_usd":0.42}
			},
			"approval":{"policy":"never","reviewer":"user"},
			"permissions":{"display_name":"Full Access","type":"disabled"}
		}
	}`
	var state bytes.Buffer
	if err := json.Compact(&state, []byte(stateRaw)); err != nil {
		t.Fatal(err)
	}

	var input bytes.Buffer
	input.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}` + "\n")
	input.WriteString(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
	input.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}` + "\n")
	input.WriteString(`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"` + ResourceURI + `","_meta":{"` + statuslineStateMeta + `":` + state.String() + `}}}` + "\n")

	var output bytes.Buffer
	if err := Serve(&input, &output, t.TempDir(), "test-version"); err != nil {
		t.Fatal(err)
	}

	scanner := bufio.NewScanner(strings.NewReader(output.String()))
	var responses []map[string]any
	for scanner.Scan() {
		var response map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
			t.Fatalf("invalid response JSON: %v\n%s", err, scanner.Text())
		}
		responses = append(responses, response)
	}
	if len(responses) != 3 {
		t.Fatalf("got %d responses, want 3\n%s", len(responses), output.String())
	}

	init := responses[0]["result"].(map[string]any)
	if init["protocolVersion"] != protocolVersion {
		t.Fatalf("protocolVersion = %v", init["protocolVersion"])
	}

	tools := responses[1]["result"].(map[string]any)["tools"].([]any)
	tool := tools[0].(map[string]any)
	meta := tool["_meta"].(map[string]any)
	ui := meta["openai/ui"].(map[string]any)
	entrypoint := ui["entrypoints"].([]any)[0].(map[string]any)
	if entrypoint["type"] != "statusline" || entrypoint["resourceUri"] != ResourceURI {
		t.Fatalf("bad statusline entrypoint: %#v", entrypoint)
	}

	rawResult, err := json.Marshal(responses[2]["result"])
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Contents []struct {
			MIMEType string `json:"mimeType"`
			Text     string `json:"text"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(rawResult, &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Contents) != 1 || envelope.Contents[0].MIMEType != "application/json" {
		t.Fatalf("bad resource envelope: %s", rawResult)
	}
	text := envelope.Contents[0].Text
	for _, want := range []string{
		"~/Data/ms/ai-hook",
		"statusline 优化",
		"132.5K(13%)",
		"In:6.0M Out:63.3K Cache:130.8K $0.42",
		"deepseek",
		"23%(",
		")/41%(",
		"DeepSeek-V4-Flash 1.0M high",
		"v0.177.1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("tree missing %q: %s", want, text)
		}
	}
	if strings.Contains(text, "01a26486-aa4d-7cf0-aebb-17546b365298") {
		t.Fatalf("thread id should not be rendered: %s", text)
	}
}

func TestServeIgnoresNotifications(t *testing.T) {
	input := strings.NewReader(
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
			`{"jsonrpc":"2.0","id":null,"method":"notifications/cancelled"}` + "\n",
	)
	var output bytes.Buffer
	if err := Serve(input, &output, t.TempDir(), "test"); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatalf("notification produced output: %q", output.String())
	}
}

func TestServeInvalidStateReturnsInvalidParams(t *testing.T) {
	input := strings.NewReader(
		`{"jsonrpc":"2.0","id":7,"method":"resources/read","params":{"uri":"` + ResourceURI + `","_meta":{"` + statuslineStateMeta + `":"not-an-object"}}}` + "\n",
	)
	var output bytes.Buffer
	if err := Serve(input, &output, t.TempDir(), "test"); err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(output.Bytes(), &resp); err != nil {
		t.Fatalf("bad JSON: %v (%s)", err, output.String())
	}
	if resp.Error == nil || resp.Error.Code != -32602 {
		t.Fatalf("got error %+v, want -32602 invalid params", resp.Error)
	}
}
