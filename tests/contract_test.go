// Package tests holds cross-package contract tests.
//
// Golden files under testdata/golden were produced by the legacy shell
// implementation, so these assertions mean "byte-identical to the historical
// behaviour", not "matches whatever the current code happens to print".
package tests

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hughcube/statusline/internal/app"
	"github.com/hughcube/statusline/internal/render"
)

// renderBar renders one status bar with a fixed environment.
func renderBar(t *testing.T, payload string, width int) string {
	t.Helper()
	setupEnv(t)
	return app.Bar([]byte(payload), "auto", width).Output
}

func assertParts(t *testing.T, out string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(out, p) {
			t.Errorf("missing fragment %q\noutput:\n%s", p, out)
		}
	}
}

func assertNotParts(t *testing.T, out string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(out, p) {
			t.Errorf("unexpected fragment %q\noutput:\n%s", p, out)
		}
	}
}

func TestContractClaude(t *testing.T) {
	out := renderBar(t, `{"workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Opus"},"version":"2.1.0","context_window":{"total_input_tokens":15500,"total_output_tokens":1200,"context_window_size":200000,"current_usage":{"cache_read_input_tokens":2000,"cache_creation_input_tokens":5000}},"cost":{"total_cost_usd":0.42,"total_duration_ms":3600000},"rate_limits":{"five_hour":{"used_percentage":23.5},"seven_day":{"used_percentage":41.2}},"session_name":"my-session","effort":{"level":"high"}}`, 120)
	assertParts(t, out,
		"16.7K(8%)", "$0.42",
		"In:15.5K Out:1.2K Cache:2.0K CacheWrite:5.0K",
		"23%/41%", "Opus 200.0K high", "v2.1.0", "1h0m")
}

func TestContractAntigravity(t *testing.T) {
	out := renderBar(t, `{"product":"antigravity","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Gemini 3.7 Flash (High)"},"version":"1.1.17","session_name":"session title","plan_tier":"Google AI Pro","context_window":{"context_window_size":1048576,"total_input_tokens":32800,"total_output_tokens":7300,"cache_read_input_tokens":25000},"quota":{"3p-5h":{"remaining_fraction":0.68},"3p-weekly":{"remaining_fraction":0.85},"gemini-5h":{"remaining_fraction":0.64},"gemini-weekly":{"remaining_fraction":0.9}},"effort":{"level":"High"},"thinking":{"enabled":true},"terminal_width":120}`, 120)
	assertParts(t, out,
		"40.1K(4%)", "In:32.8K Out:7.3K Cache:25.0K", "Pro",
		"P·32%", "G·36%", "Gemini 3.7 Flash 1.0M high think", "v1.1.17")
}

func TestContractSingleQuota(t *testing.T) {
	out := renderBar(t, `{"product":"antigravity","model":{"display_name":"Gemini"},"version":"1","quota":{"remaining_fraction":0.85},"terminal_width":120}`, 120)
	assertParts(t, out, "G·15%")
}

func TestContractMinimalAndZero(t *testing.T) {
	out := renderBar(t, `{"model":{"display_name":"Mystery CLI"},"version":"1.0.0"}`, 100)
	assertParts(t, out, "Mystery CLI", "v1.0.0")

	out = renderBar(t, `{"model":{"display_name":"M"},"version":"1","context_window":{"context_window_size":0},"session_id":"zz"}`, 100)
	assertParts(t, out, "0.0K(0%)", "In:0.0K Out:0.0K", "| zz")
}

func TestContractWorktree(t *testing.T) {
	out := renderBar(t, `{"workspace":{"current_dir":"C:/fixture/project","git_worktree":"feature-xyz"},"model":{"display_name":"Opus"},"version":"2.0.0","session_id":"11111111-2222-3333-4444-555555555555"}`, 120)
	assertParts(t, out, "wt:feature-xyz", "11111111")
	assertNotParts(t, out, "working")
}

func TestContractUserCase(t *testing.T) {
	out := renderBar(t, `{"workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Gemini 3.7 Flash (High)"},"version":"1.1.17","context_window":{"context_window_size":1048576,"total_input_tokens":114600,"total_output_tokens":33300,"cache_read_input_tokens":110000},"product":"antigravity"}`, 160)
	assertParts(t, out, "147.9K(14%) | In:114.6K Out:33.3K Cache:110.0K")
}

func TestContractModelVariants(t *testing.T) {
	cases := []struct{ model, want string }{
		{"Claude Opus 4.6 (Thinking)", "Claude Opus 4.6 250.0K think"},
		{"Claude Sonnet 4.6 (Thinking)", "Claude Sonnet 4.6 250.0K think"},
		{"Gemini 3.7 Flash (High)", "Gemini 3.7 Flash 1.0M high"},
		{"Gemini 3.7 Flash (Low)", "Gemini 3.7 Flash 1.0M low"},
		{"Gemini 3.7 Flash(think)", "Gemini 3.7 Flash 1.0M think"},
		{"Gemini 3.7 Flash (High) (Thinking)", "Gemini 3.7 Flash 1.0M high think"},
		{"GPT-OSS 120B (Medium)", "GPT-OSS 120B 250.0K medium"},
		{"Gemini 3.7 Flash (no-think)", "Gemini 3.7 Flash 1.0M no-think"},
	}
	for _, c := range cases {
		payload := fmt.Sprintf(`{"product":"antigravity","model":{"display_name":%q},"context_window":{"context_window_size":%d},"version":"1","terminal_width":157}`, c.model, ctxFor(c.want))
		out := renderBar(t, payload, 157)
		if !strings.Contains(out, c.want) {
			t.Errorf("model %q: want %q, got:\n%s", c.model, c.want, out)
		}
	}
}

// ctxFor returns the context window that belongs to the expected rendering.
func ctxFor(want string) int {
	if strings.Contains(want, "250.0K") {
		return 250000
	}
	return 1048576
}

func TestContractArgonQuota(t *testing.T) {
	out := renderBar(t, `{"product":"antigravity","model":{"display_name":"Gemini 3.8 Flash"},"plan_tier":"Google AI Pro","version":"1.5.2","quota":{"gemini-argon-wtu-weekly":{"remaining_fraction":0}}}`, 180)
	assertParts(t, out, "Argon·100%")

	out = renderBar(t, `{"product":"antigravity","model":{"display_name":"Gemini 3.8 Flash"},"plan_tier":"Google AI Pro","version":"1.5.2","quota":{"gemini-argon-5h":{"remaining_fraction":0.8},"gemini-argon-wtu-weekly":{"remaining_fraction":0.5}}}`, 180)
	assertParts(t, out, "Argon·20%/50%")
}

func TestContractCodeBuddy(t *testing.T) {
	out := renderBar(t, `{"hook_event_name":"Status","session_id":"92c90ada","session_name":"code review session","workspace":{"current_dir":"C:/fixture/home/proj"},"model":{"display_name":"Deepseek-V4-Flash"},"version":"2.138.0","context_window":{"total_input_tokens":19497108,"total_output_tokens":98896,"context_window_size":1000000,"current_usage":{"input_tokens":357,"output_tokens":275,"cache_read_input_tokens":593664},"used_percentage":59.4}}`, 157)
	assertParts(t, out,
		"594.0K(59%)", "In:0.3K Out:0.2K Cache:593.6K", "~",
		"Deepseek-V4-Flash 1.0M", "v2.138.0", "code review session")
	assertNotParts(t, out, "200k+", "5h ", "7d ")

	// CodeBuddy wraps by byte width, so line 1 must fit the byte budget too.
	line1 := strings.SplitN(out, "\n", 2)[0]
	if bw := render.ByteWidth(stripCSI(line1)); bw > 157 {
		t.Errorf("line 1 byte width = %d, want <= 157", bw)
	}
}

func TestContractModelClean(t *testing.T) {
	out := renderBar(t, `{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"deepseek-v4-flash[1m]"},"version":"2.142.0","context_window":{"context_window_size":1000000}}`, 120)
	assertNotParts(t, out, "[1m]")
	assertParts(t, out, "deepseek-v4-flash 1.0M")

	out = renderBar(t, `{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Deepseek-V4-Flash"},"version":"2.142.0","context_window":{"context_window_size":1000000}}`, 120)
	assertParts(t, out, "Deepseek-V4-Flash 1.0M")
}

func TestContractUsedPctFallback(t *testing.T) {
	// used_percentage 为 null 或缺失时,必须回退到 in+out 口径。
	base := `{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Kimi-K3"},"version":"2.140.0","context_window":{"context_window_size":1000000,"current_usage":{"input_tokens":1000,"output_tokens":500}}}`
	withNull := `{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Kimi-K3"},"version":"2.140.0","context_window":{"context_window_size":1000000,"current_usage":{"input_tokens":1000,"output_tokens":500},"used_percentage":null}}`
	for _, payload := range []string{base, withNull} {
		out := renderBar(t, payload, 120)
		assertParts(t, out, "1.5K(0%)")
	}
}

func TestContractANSI(t *testing.T) {
	cb := renderBar(t, `{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"M"},"version":"1","context_window":{"context_window_size":1000000}}`, 157)
	lines := strings.SplitN(cb, "\n", 2)
	if !strings.HasPrefix(lines[0], "\x1b[1G") {
		t.Errorf("codebuddy line 1 must start with CSI 1G: %q", lines[0])
	}
	if !strings.Contains(lines[0], "\x1b[") || !strings.Contains(lines[0], "C") {
		t.Errorf("codebuddy line 1 must use CUF positioning")
	}

	cl := renderBar(t, `{"workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Opus"},"version":"2.1.0","context_window":{"context_window_size":200000}}`, 120)
	if strings.Contains(cl, "\x1b[1G") || strings.Contains(cl, "\x1b[97m") {
		t.Errorf("claude must not emit CHA/bright-white: %q", cl)
	}
	if !strings.Contains(cl, "\n\x1b[0m") {
		t.Errorf("claude line 2 must start with ESC0 padding")
	}
}

func TestContractRightAlign(t *testing.T) {
	for _, width := range []int{80, 120, 157} {
		cb := renderBar(t, `{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"M"},"version":"1","context_window":{"context_window_size":1000000}}`, width)
		if got := rightEdge(cb); got != width-1 {
			t.Errorf("codebuddy width %d: right edge = %d, want %d", width, got, width-1)
		}
		cl := renderBar(t, `{"workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Opus"},"version":"2.1.0","context_window":{"context_window_size":200000}}`, width)
		if got := rightEdge(cl); got != width-4 {
			t.Errorf("claude width %d: right edge = %d, want %d", width, got, width-4)
		}
	}
}

// rightEdge returns CUF offset plus visible width (codebuddy) or visible width alone.
func rightEdge(out string) int {
	lines := strings.SplitN(out, "\n", 2)
	l2 := lines[len(lines)-1]
	cuf := 0
	if i := strings.LastIndex(l2, "\x1b["); i >= 0 {
		var n int
		if _, err := fmt.Sscanf(l2[i:], "\x1b[%dC", &n); err == nil {
			cuf = n
		}
	}
	return cuf + render.SegWidth(stripCSI(l2))
}

// stripCSI removes ANSI control sequences.
func stripCSI(s string) string {
	var b strings.Builder
	inCSI := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inCSI {
			if c >= '@' && c <= '~' {
				inCSI = false
			}
			continue
		}
		if c == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			inCSI = true
			i++
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func TestContractThinkFromSettings(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codebuddy"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := `{"hook_event_name":"Status","session_id":"s1","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Kimi-K3"},"version":"1","context_window":{"context_window_size":1000000}}`

	cases := []struct {
		settings string
		want     []string
		notWant  []string
	}{
		{`{}`, []string{"think"}, nil},
		{`{"reasoningEffort":"xhigh"}`, []string{"xhigh think"}, nil},
		{`{"reasoningEffort":"xhigh","alwaysThinkingEnabled":false}`, []string{"no-think"}, []string{"xhigh"}},
	}
	for _, c := range cases {
		if err := os.WriteFile(filepath.Join(home, ".codebuddy", "settings.json"), []byte(c.settings), 0o644); err != nil {
			t.Fatal(err)
		}
		setupEnv(t)
		t.Setenv("HOME", home)
		out := app.Bar([]byte(payload), "auto", 120).Output
		assertParts(t, out, c.want...)
		if len(c.notWant) > 0 {
			assertNotParts(t, out, c.notWant...)
		}
	}
}

func TestContractLongEmailAndWeeklyReset(t *testing.T) {
	setupEnv(t)
	makePayload := func(tw int) string {
		return fmt.Sprintf(`{
			"product": "antigravity",
			"terminal_width": %d,
			"workspace": {"current_dir": "C:/fixture/project"},
			"model": {"display_name": "Gemini 3.8 Flash (High)"},
			"version": "1.5.3",
			"session_name": "statusline",
			"plan_tier": "Google AI Pro",
			"email": "kakuturichennakrishna@gmail.com",
			"context_window": {"context_window_size": 1048576, "total_input_tokens": 0, "total_output_tokens": 0},
			"quota": {
				"3p-5h": {"remaining_fraction": 1.0, "reset_in_seconds": 2700},
				"3p-weekly": {"remaining_fraction": 0.22, "reset_in_seconds": 66360},
				"gemini-5h": {"remaining_fraction": 0.96, "reset_in_seconds": 1440},
				"gemini-weekly": {"remaining_fraction": 0.98, "reset_in_seconds": 66360},
				"gemini-argon-5h": {"remaining_fraction": 0.99, "reset_in_seconds": 0}
			},
			"effort": {"level": "high"}
		}`, tw)
	}

	before := time.Now().Add(66360 * time.Second).Format("02 15:04")

	// 宽度 130 下（完整账号 41 列放不下），账号优先向左截断为 kakuturichenn…(Pro)，5h 和周重置时间均应显示
	out := renderBar(t, makePayload(130), 130)
	after := time.Now().Add(66360 * time.Second).Format("02 15:04")
	assertParts(t, out, "kakuturi", "…(Pro)", "P·0%", "/78%", "G·4%", "/2%", "Argon·1%", "Gemini 3.8 Flash 1.0M high", "v1.5.3")
	if !strings.Contains(out, "("+before+")") && !strings.Contains(out, "("+after+")") {
		t.Errorf("missing weekly reset time (%q or %q)\noutput:\n%s", before, after, out)
	}

	// 宽度 160 下（放得下全部），账号完整显示，不应带截断省略号
	beforeWide := time.Now().Add(66360 * time.Second).Format("02 15:04")
	outWide := renderBar(t, makePayload(160), 160)
	afterWide := time.Now().Add(66360 * time.Second).Format("02 15:04")
	assertParts(t, outWide, "kakuturichennakrishna@gmail.com(Pro)")
	if !strings.Contains(outWide, "("+beforeWide+")") && !strings.Contains(outWide, "("+afterWide+")") {
		t.Errorf("missing weekly reset time (%q or %q)\noutput:\n%s", beforeWide, afterWide, outWide)
	}
}

func TestContractPlanTrialSuffix(t *testing.T) {
	out := renderBar(t, `{"product":"antigravity","model":{"display_name":"Gemini 4 Hydrogen (High)"},"version":"1.5.25","email":"nileshbhaikhunti@gmail.com","plan_tier":"Google AI Pro · Trial","terminal_width":150}`, 150)
	assertParts(t, out, "nileshbhaikhunti@gmail.com(ProT)")
	assertNotParts(t, out, "Google AI Pro", "Trial")
}

func TestContractOpenCode(t *testing.T) {
	payload := `{"product":"opencode","workspace":{"current_dir":"C:/fixture/project","git_worktree":"oc-bar"},"model":{"display_name":"Gemini 4 Neon","variant":"high"},"agent":{"name":"plan"},"version":"2.5.1","session_id":"ses_42","session_name":"右侧栏改底栏","context_window":{"context_window_size":1000000,"total_input_tokens":84000,"total_output_tokens":9500,"current_usage":{"cache_read_input_tokens":60000,"cache_creation_input_tokens":2000},"used_percentage":15.2},"cost":{"total_cost_usd":0.28,"total_duration_ms":90000},"mcp":{"enabled":3},"terminal_width":140}`
	out := renderBar(t, payload, 140)
	assertParts(t, out,
		"wt:oc-bar",
		"152.0K(15%)",
		"In:84.0K Out:9.5K Cache:60.0K CacheWrite:2.0K",
		"$0.28",
		"1m30s",
		"右侧栏改底栏",
		"MCP×3",
		"Gemini 4 Neon 1.0M high",
		"v2.5.1",
	)
	assertNotParts(t, out, "[plan]")
	if strings.Contains(out, "\x1b[1G") {
		t.Errorf("opencode must not emit CSI CHA cursor moves: %q", out)
	}
	if got := rightEdge(out); got != 140 {
		t.Errorf("opencode right edge = %d, want 140", got)
	}
}

func TestContractAntigravityCeilingAnd512K(t *testing.T) {
	// Real v1.5.29 capture: total_input_tokens=103688, total_output_tokens=94447,
	// used_percentage=9.888%. Must not add cumulative total_output_tokens.
	out := renderBar(t, `{"product":"antigravity","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Gemini 4 Neon (High)"},"version":"1.5.29","context_window":{"total_input_tokens":103688,"total_output_tokens":94447,"context_window_size":1048576,"used_percentage":9.888458251953125,"current_usage":{"input_tokens":22546,"output_tokens":872,"cache_read_input_tokens":76080}},"terminal_width":160}`, 160)
	assertParts(t, out, "103.6K(10%)", "In:103.6K Out:94.4K Cache:76.0K")
	assertNotParts(t, out, "198.1K(19%)")

	// v1.6.4 Gemini Neon (512K compaction ceiling while raw context_window_size may be 1M):
	// must show real active tokens (314.0K) paired with host used_percentage (61%).
	out = renderBar(t, `{"product":"antigravity","workspace":{"current_dir":"C:/fixture/project"},"model":{"id":"gemini-4-neon-high","display_name":"Gemini Neon (High)","effort":"high"},"version":"1.6.4","context_window":{"total_input_tokens":314000,"total_output_tokens":90000,"context_window_size":1048576,"used_percentage":61.3,"remaining_percentage":38.7},"terminal_width":160}`, 160)
	assertParts(t, out, "314.0K(61%)")
	assertNotParts(t, out, "642.8K", "404.0K")

	// Gemini Neon reporting 512K context_window_size directly.
	out = renderBar(t, `{"product":"antigravity","workspace":{"current_dir":"C:/fixture/project"},"model":{"id":"gemini-4-neon-high","display_name":"Gemini Neon (High)","effort":"high"},"version":"1.6.4","context_window":{"total_input_tokens":314000,"total_output_tokens":90000,"context_window_size":524288,"used_percentage":61.3},"terminal_width":160}`, 160)
	assertParts(t, out, "314.0K(61%)", "Gemini Neon 524.2K high")

	// Unknown context_window_size (0) with used_percentage still renders cleanly.
	out = renderBar(t, `{"product":"antigravity","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Gemini Neon (High)"},"version":"1.6.4","context_window":{"total_input_tokens":314000,"total_output_tokens":90000,"context_window_size":0,"used_percentage":61.3},"terminal_width":160}`, 160)
	assertParts(t, out, "314.0K(61%)")
}

func TestContractClaudeUsedPercentage(t *testing.T) {
	out := renderBar(t, `{"workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Opus"},"version":"2.2.0","context_window":{"total_input_tokens":950000,"total_output_tokens":45000,"context_window_size":200000,"used_percentage":42.5,"current_usage":{"input_tokens":5000,"cache_read_input_tokens":78000,"cache_creation_input_tokens":2000}}}`, 140)
	assertParts(t, out, "85.0K(43%)", "Opus 200.0K")
	assertNotParts(t, out, "995.0K")

	// Missing/null used_percentage with complete current_usage keeps active context.
	out = renderBar(t, `{"workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Opus"},"version":"2.2.0","context_window":{"total_input_tokens":950000,"total_output_tokens":45000,"context_window_size":200000,"used_percentage":null,"current_usage":{"input_tokens":5000,"cache_read_input_tokens":78000,"cache_creation_input_tokens":2000}}}`, 140)
	assertParts(t, out, "85.0K(43%)", "Opus 200.0K")
	assertNotParts(t, out, "995.0K")

	// CodeBuddy cached turn with null used_percentage keeps active cache tokens.
	out = renderBar(t, `{"hook_event_name":"Status","session_id":"cb-cache","workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Deepseek-V4-Flash"},"version":"2.191.0","context_window":{"total_input_tokens":6092151,"total_output_tokens":63389,"context_window_size":1000000,"used_percentage":null,"current_usage":{"input_tokens":1650,"output_tokens":1766,"cache_read_input_tokens":130816}}}`, 157)
	assertParts(t, out, "132.4K(13%)")
	assertNotParts(t, out, "3.4K(0%)")
}
