package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCalcUsed(t *testing.T) {
	cases := []struct {
		in   float64
		ok   bool
		want int
	}{
		{1, true, 0},
		{0, true, 100},
		{0.68, true, 32},
		{0.681448, true, 32},
		{0.9795087, true, 3},
		{0.99923146, true, 1},
		{0.4811144, true, 52},
		{0.5, true, 50},
		{0, false, -1},
	}
	for _, c := range cases {
		if got := CalcUsed(c.in, c.ok); got != c.want {
			t.Errorf("CalcUsed(%v,%v) = %d, want %d", c.in, c.ok, got, c.want)
		}
	}
}

func TestDetectAndParseCodeBuddy(t *testing.T) {
	raw := []byte(`{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"c:/a"},
	"model":{"display_name":"M"},"version":"1","context_window":{"context_window_size":1000,
	"current_usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":7},
	"used_percentage":59.4}}`)
	p := Parse(raw)
	a := Detect(p)
	if a.Name() != "codebuddy" {
		t.Fatalf("detect = %s", a.Name())
	}
	f := a.Parse(p)
	if f.InTokens != 10 || f.OutTokens != 5 || f.CacheRead != 7 {
		t.Errorf("token 提取错误: %+v", f)
	}
	if f.UsedPct == nil || *f.UsedPct != 59.4 {
		t.Errorf("used_percentage 未取到")
	}
}

func TestParseAntigravityQuotas(t *testing.T) {
	raw := []byte(`{"product":"antigravity","model":{"display_name":"G"},"version":"1","plan_tier":"Google AI Pro",
	"quota":{"3p-5h":{"remaining_fraction":0.68},"3p-weekly":{"remaining_fraction":0.85},
	"gemini-5h":{"remaining_fraction":0.64},"gemini-weekly":{"remaining_fraction":0.9},
	"gemini-argon-5h":{"remaining_fraction":0.8},"gemini-argon-wtu-weekly":{"remaining_fraction":0.5}}}`)
	p := Parse(raw)
	f := Antigravity{}.Parse(p)
	if len(f.Quotas) != 3 {
		t.Fatalf("配额组数 = %d, want 3 (%+v)", len(f.Quotas), f.Quotas)
	}
	if f.Quotas[0].Used5 != 32 || f.Quotas[0].Used7 != 15 {
		t.Errorf("P 组错误: %+v", f.Quotas[0])
	}
	if f.Quotas[1].Used5 != 36 || f.Quotas[1].Used7 != 10 {
		t.Errorf("G 组错误: %+v", f.Quotas[1])
	}
	if f.Quotas[2].Label != "Argon" || f.Quotas[2].Used5 != 20 || f.Quotas[2].Used7 != 50 {
		t.Errorf("Argon 组错误: %+v", f.Quotas[2])
	}
}

func TestParseClaudeRateLimits(t *testing.T) {
	raw := []byte(`{"workspace":{"current_dir":"/x"},"model":{"display_name":"Opus"},"version":"2.1.0",
	"rate_limits":{"five_hour":{"used_percentage":23.5,"resets_at":1762473600},"seven_day":{"used_percentage":41.2,"resets_at":1762992000}}}`)
	p := Parse(raw)
	if Detect(p).Name() != "claude" {
		t.Fatalf("detect = %s", Detect(p).Name())
	}
	f := Claude{}.Parse(p)
	if len(f.Quotas) != 1 || f.Quotas[0].Used5 != 23 || f.Quotas[0].Used7 != 41 {
		t.Errorf("rate_limits 解析错误: %+v", f.Quotas)
	}
	if !f.Quotas[0].Reset5.Equal(time.Unix(1762473600, 0)) {
		t.Errorf("five_hour resets_at 解析错误: %v", f.Quotas[0].Reset5)
	}
	if !f.Quotas[0].Reset7.Equal(time.Unix(1762992000, 0)) {
		t.Errorf("seven_day resets_at 解析错误: %v", f.Quotas[0].Reset7)
	}
}

func TestAntigravityReadsAnnotationPbtxtDirectly(t *testing.T) {
	appData := t.TempDir()
	t.Setenv("AI_APP_DATA_DIR", appData)

	sid := "ad7eec22-0aa0-490e-b7db-ce732dd01bf3"
	annotDir := filepath.Join(appData, "annotations")
	if err := os.MkdirAll(annotDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pbtxtFile := filepath.Join(annotDir, sid+".pbtxt")
	if err := os.WriteFile(pbtxtFile, []byte("title:\"Fix Statusline Error\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	payload := []byte(`{
		"product": "antigravity",
		"session_id": "` + sid + `",
		"conversation_id": "` + sid + `",
		"model": {"display_name": "Gemini 3.8 Flash"}
	}`)
	p := Parse(payload)
	f := Antigravity{}.Parse(p)
	if f.Session != "Fix Statusline Error" {
		t.Fatalf("Session = %q, want %q", f.Session, "Fix Statusline Error")
	}
	if f.SessionID != sid {
		t.Fatalf("SessionID = %q, want %q", f.SessionID, sid)
	}
}

func TestAntigravityFallbackIgnoresRawUUID(t *testing.T) {
	appData := t.TempDir()
	t.Setenv("AI_APP_DATA_DIR", appData)

	sid := "ad7eec22-0aa0-490e-b7db-ce732dd01bf3"
	payload := []byte(`{
		"product": "antigravity",
		"session_id": "` + sid + `",
		"session_name": "` + sid + `",
		"model": {"display_name": "Gemini 3.8 Flash"}
	}`)
	p := Parse(payload)
	f := Antigravity{}.Parse(p)
	if f.Session != "" {
		t.Fatalf("Session should be empty when no title and session_name is UUID, got %q", f.Session)
	}
}

func TestAntigravityCacheReadCurrentUsage(t *testing.T) {
	payload := []byte(`{
		"product": "antigravity",
		"session_id": "test-sid",
		"context_window": {
			"total_input_tokens": 63187,
			"total_output_tokens": 115449,
			"context_window_size": 1048576,
			"current_usage": {
				"input_tokens": 3215,
				"output_tokens": 969,
				"cache_creation_input_tokens": 120,
				"cache_read_input_tokens": 64709
			}
		}
	}`)
	p := Parse(payload)
	f := Antigravity{}.Parse(p)
	if f.InTokens != 63187 {
		t.Fatalf("InTokens = %d, want 63187", f.InTokens)
	}
	if f.OutTokens != 115449 {
		t.Fatalf("OutTokens = %d, want 115449", f.OutTokens)
	}
	if f.CacheRead != 64709 {
		t.Fatalf("CacheRead = %d, want 64709", f.CacheRead)
	}
	if f.CacheCreate != 120 {
		t.Fatalf("CacheCreate = %d, want 120", f.CacheCreate)
	}
}

func TestAntigravityContextUsedPctAndActiveTokens(t *testing.T) {
	// v1.5.30+ / Gemini Neon 512K: used_percentage is aligned with the active
	// auto-compaction ceiling (512K), while context_window_size may still report
	// raw capacity (1M) or 512K. total_input_tokens is the active context size.
	payload := []byte(`{
		"product": "antigravity",
		"session_id": "neon-512k",
		"model": {"id": "gemini-4-neon-high", "display_name": "Gemini Neon (High)", "effort": "high"},
		"context_window": {
			"total_input_tokens": 314000,
			"total_output_tokens": 94447,
			"context_window_size": 1048576,
			"used_percentage": 61.3,
			"remaining_percentage": 38.7,
			"current_usage": {
				"input_tokens": 12000,
				"output_tokens": 800,
				"cache_read_input_tokens": 302000,
				"cache_creation_input_tokens": 0
			}
		}
	}`)
	f := Antigravity{}.Parse(Parse(payload))
	if f.UsedPct == nil || *f.UsedPct != 61.3 {
		t.Fatalf("UsedPct = %v, want 61.3", f.UsedPct)
	}
	if f.CtxUsed == nil || *f.CtxUsed != 314000 {
		t.Fatalf("CtxUsed = %v, want 314000", f.CtxUsed)
	}

	// When total_input_tokens is 0, fall back to current_usage input + cache tokens.
	payloadCU := []byte(`{
		"product": "antigravity",
		"context_window": {
			"context_window_size": 524288,
			"used_percentage": 20.0,
			"current_usage": {
				"input_tokens": 4000,
				"cache_read_input_tokens": 100000,
				"cache_creation_input_tokens": 857
			}
		}
	}`)
	f2 := Antigravity{}.Parse(Parse(payloadCU))
	if f2.UsedPct == nil || *f2.UsedPct != 20.0 {
		t.Fatalf("UsedPct = %v, want 20.0", f2.UsedPct)
	}
	if f2.CtxUsed == nil || *f2.CtxUsed != 104857 {
		t.Fatalf("CtxUsed = %v, want 104857", f2.CtxUsed)
	}
}

func TestClaudeContextUsedPctUsesCurrentUsage(t *testing.T) {
	payload := []byte(`{
		"workspace": {"current_dir": "/path/to/project"},
		"model": {"display_name": "Claude Opus 5.5"},
		"context_window": {
			"total_input_tokens": 950000,
			"total_output_tokens": 45000,
			"context_window_size": 200000,
			"used_percentage": 42.5,
			"current_usage": {
				"input_tokens": 5000,
				"cache_read_input_tokens": 78000,
				"cache_creation_input_tokens": 2000
			}
		}
	}`)
	f := Claude{}.Parse(Parse(payload))
	if f.UsedPct == nil || *f.UsedPct != 42.5 {
		t.Fatalf("UsedPct = %v, want 42.5", f.UsedPct)
	}
	if f.CtxUsed == nil || *f.CtxUsed != 85000 {
		t.Fatalf("CtxUsed = %v, want 85000", f.CtxUsed)
	}

	// Missing used_percentage with complete current_usage (input_tokens > 0) still
	// avoids falling back to cumulative total_input_tokens + total_output_tokens.
	payloadNoPct := []byte(`{
		"workspace": {"current_dir": "/path/to/project"},
		"model": {"display_name": "Claude Opus 5.5"},
		"context_window": {
			"total_input_tokens": 950000,
			"total_output_tokens": 45000,
			"context_window_size": 200000,
			"used_percentage": null,
			"current_usage": {
				"input_tokens": 5000,
				"cache_read_input_tokens": 78000,
				"cache_creation_input_tokens": 2000
			}
		}
	}`)
	f2 := Claude{}.Parse(Parse(payloadNoPct))
	if f2.UsedPct != nil {
		t.Fatalf("UsedPct = %v, want nil", f2.UsedPct)
	}
	if f2.CtxUsed == nil || *f2.CtxUsed != 85000 {
		t.Fatalf("CtxUsed fallback = %v, want 85000", f2.CtxUsed)
	}
}

func TestCodeBuddyFallbackIncludesPromptCacheAndRejectsNonFinite(t *testing.T) {
	// Missing used_percentage on a cached turn must include cache_read tokens.
	raw := []byte(`{
		"hook_event_name": "Status",
		"session_id": "cb-1",
		"workspace": {"current_dir": "/repo"},
		"model": {"display_name": "Deepseek-V4-Flash"},
		"context_window": {
			"total_input_tokens": 6092151,
			"total_output_tokens": 63389,
			"context_window_size": 1000000,
			"used_percentage": null,
			"current_usage": {
				"input_tokens": 1650,
				"output_tokens": 1766,
				"cache_read_input_tokens": 130816,
				"cache_creation_input_tokens": 0
			}
		}
	}`)
	f := CodeBuddy{}.Parse(Parse(raw))
	if f.UsedPct != nil {
		t.Fatalf("UsedPct = %v, want nil", f.UsedPct)
	}
	if f.CtxUsed == nil || *f.CtxUsed != 132466 {
		t.Fatalf("CtxUsed = %v, want 132466", f.CtxUsed)
	}

	// Non-finite float strings ("NaN", "Inf", "+Inf", "-Inf") must be rejected by Payload.Float.
	for _, bad := range []string{`"NaN"`, `"Inf"`, `"+Inf"`, `"-Inf"`, `"Infinity"`} {
		p := Parse([]byte(`{"context_window":{"used_percentage":` + bad + `},"cost":{"total_cost_usd":` + bad + `}}`))
		if v, ok := p.Float("context_window", "used_percentage"); ok {
			t.Fatalf("Payload.Float accepted non-finite %s -> %v", bad, v)
		}
		if v, ok := p.Float("cost", "total_cost_usd"); ok {
			t.Fatalf("Payload.Float accepted non-finite cost %s -> %v", bad, v)
		}
	}
}

func TestAntigravityNativeSpeedPayload(t *testing.T) {
	p1 := Parse([]byte(`{
		"product": "antigravity",
		"session_id": "s1",
		"cost": {"tokens_per_second": 181.9}
	}`))
	if got := (Antigravity{}).Parse(p1).SpeedTPS; got != 181.9 {
		t.Fatalf("cost.tokens_per_second = %v, want 181.9", got)
	}

	p2 := Parse([]byte(`{
		"product": "antigravity",
		"session_id": "s2",
		"decode_tokens_per_sec": 142.5
	}`))
	if got := (Antigravity{}).Parse(p2).SpeedTPS; got != 142.5 {
		t.Fatalf("decode_tokens_per_sec = %v, want 142.5", got)
	}

	p3 := Parse([]byte(`{
		"product": "antigravity",
		"session_id": "s3",
		"context_window": {"current_usage": {"output_tokens": 1000}},
		"decode_duration_ms": 5000
	}`))
	if got := (Antigravity{}).Parse(p3).SpeedTPS; got != 200 {
		t.Fatalf("computed decode_duration_ms speed = %v, want 200", got)
	}
}

func TestClaudeDetectWithEmptyQuota(t *testing.T) {
	payload := []byte(`{
		"workspace": {"current_dir": "/path/to/project"},
		"model": {"display_name": "Claude 3.7 Sonnet"},
		"quota": {}
	}`)
	p := Parse(payload)
	a := Detect(p)
	if a.Name() != "claude" {
		t.Fatalf("Detect with empty quota = %s, want claude", a.Name())
	}
}

func TestClaudeTokensFallbackAndThinking(t *testing.T) {
	payload := []byte(`{
		"workspace": {"current_dir": "/path/to/project"},
		"model": {"display_name": "Claude 3.7 Sonnet"},
		"context_window": {
			"input_tokens": 1234,
			"output_tokens": 567
		},
		"thinking": {"enabled": true},
		"fast_mode": true
	}`)
	p := Parse(payload)
	f := Claude{}.Parse(p)
	if f.InTokens != 1234 {
		t.Fatalf("InTokens = %d, want 1234", f.InTokens)
	}
	if f.OutTokens != 567 {
		t.Fatalf("OutTokens = %d, want 567", f.OutTokens)
	}
	if f.Think != "think" {
		t.Fatalf("Think = %s, want think", f.Think)
	}
	if !f.Fast {
		t.Fatalf("Fast = false, want true")
	}
}

// TestClaudeDetectRejectsForeignPayload pins the routing bug that kept any
// payload with a cwd from falling through: codex 的 hook stdin JSON 带 cwd、model
// 和 transcript_path，但没有 workspace / context_window / cost / rate_limits。
// 旧规则会把它判成 claude，于是渲染口径与 DeepSeek 计费全部错位。
func TestClaudeDetectRejectsForeignPayload(t *testing.T) {
	payload := []byte(`{
		"session_id": "s1",
		"turn_id": "t1",
		"transcript_path": "/home/u/.codex/sessions/r.jsonl",
		"cwd": "/repo",
		"hook_event_name": "PreToolUse",
		"model": "gpt-5.1-codex",
		"permission_mode": "default",
		"tool_name": "shell"
	}`)
	if a := Detect(Parse(payload)); a.Name() == "claude" {
		t.Fatalf("codex hook payload 不得被判成 claude, got %s", a.Name())
	}
}

func TestDetectAndParseOpenCode(t *testing.T) {
	raw := []byte(`{
		"product": "opencode",
		"session_id": "ses_abc12345",
		"session_name": "把右侧栏改成底栏",
		"workspace": {"current_dir": "C:/fixture/project", "git_worktree": "feat-oc"},
		"model": {"id": "gemini-4-neon", "display_name": "Gemini 4 Neon", "variant": "high"},
		"agent": {"name": "build"},
		"version": "2.5.1",
		"context_window": {
			"context_window_size": 1000000,
			"total_input_tokens": 120000,
			"total_output_tokens": 8500,
			"current_usage": {
				"input_tokens": 3000,
				"output_tokens": 1200,
				"cache_read_input_tokens": 95000,
				"cache_creation_input_tokens": 4200
			},
			"used_percentage": 14.3
		},
		"cost": {"total_cost_usd": 0.38, "total_duration_ms": 65000},
		"mcp": {"enabled": 3},
		"rate_limits": {
			"five_hour": {"used_percentage": 18.9, "resets_at": 1762473600},
			"seven_day": {"used_percentage": 42.1, "resets_at": 1762992000}
		}
	}`)
	p := Parse(raw)
	if a := Detect(p); a.Name() != "opencode" {
		t.Fatalf("Detect = %s, want opencode", a.Name())
	}
	if a := Resolve("oc", p); a.Name() != "opencode" {
		t.Fatalf("Resolve(oc) = %s, want opencode", a.Name())
	}
	f := OpenCode{}.Parse(p)
	if f.Dir != "C:/fixture/project" || f.Worktree != "feat-oc" {
		t.Fatalf("dir/worktree = %q/%q", f.Dir, f.Worktree)
	}
	if f.Model != "Gemini 4 Neon" || f.Effort != "high" || f.Style != "" || f.Version != "2.5.1" {
		t.Fatalf("model/effort/style/version = %q/%q/%q/%q", f.Model, f.Effort, f.Style, f.Version)
	}
	if f.Session != "把右侧栏改成底栏" || f.SessionID != "ses_abc12345" {
		t.Fatalf("session = %q (%q)", f.Session, f.SessionID)
	}
	if f.InTokens != 120000 || f.OutTokens != 8500 || f.CacheRead != 95000 || f.CacheCreate != 4200 || f.CtxSize != 1000000 {
		t.Fatalf("tokens mismatch: %+v", f)
	}
	if f.UsedPct == nil || *f.UsedPct != 14.3 {
		t.Fatalf("UsedPct = %v, want 14.3", f.UsedPct)
	}
	if f.MCPEnabled != 3 {
		t.Fatalf("MCPEnabled = %d, want 3", f.MCPEnabled)
	}
	if len(f.Quotas) != 1 || f.Quotas[0].Used5 != 18 || f.Quotas[0].Used7 != 42 {
		t.Fatalf("Quotas = %+v", f.Quotas)
	}
}

func TestOpenCodeIgnoresDefaultVariantAndRawSessionID(t *testing.T) {
	raw := []byte(`{
		"product": "opencode",
		"session_id": "ses_999",
		"session_name": "ses_999",
		"model": {"id": "claude-sonnet", "variant": "default"}
	}`)
	f := OpenCode{}.Parse(Parse(raw))
	if f.Session != "" {
		t.Fatalf("Session should ignore raw session_id, got %q", f.Session)
	}
	if f.Effort != "" {
		t.Fatalf("Effort should ignore default variant, got %q", f.Effort)
	}
	if f.Model != "claude-sonnet" {
		t.Fatalf("Model fallback = %q, want claude-sonnet", f.Model)
	}
}
