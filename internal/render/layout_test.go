package render

import (
	"strings"
	"testing"

	"github.com/hughcube/statusline/internal/agent"
)

func TestBuildLayoutMatchesBuildWithAndHasNoANSI(t *testing.T) {
	pct := 34.6
	f := &agent.Fields{
		Dir:         "C:/Users/tester/workspace/statusline",
		Model:       "Gemini 4 Neon",
		Version:     "2.5.1",
		Session:     "把右侧栏改成底栏",
		SessionID:   "ses_001",
		Worktree:    "feat-oc",
		InTokens:    125000,
		OutTokens:   14200,
		CacheRead:   90000,
		CacheCreate: 4500,
		CtxSize:     1000000,
		UsedPct:     &pct,
		CostUSD:     0.42,
		DurMS:       65000,
		Effort:      "high",
		Style:       "build",
		MCPEnabled:  3,
	}
	git := Git{Branch: "feature/opencode", Dirty: 2, Ahead: 1, Add: 120, Del: 15}
	bill := Billing{Label: "DeepSeek", Text: "¥10.26"}

	for _, w := range []int{24, 48, 80, 120, 160} {
		layout := BuildLayout(f, "opencode", w, git, bill)
		if got, want := FormatLayout(layout), BuildWith(f, "opencode", w, git, bill); got != want {
			t.Fatalf("width %d: FormatLayout != BuildWith\ngot:  %q\nwant: %q", w, got, want)
		}
		if layout.Container != w {
			t.Fatalf("width %d: opencode container = %d, want %d", w, layout.Container, w)
		}
		if layout.UsedPct != 35 {
			t.Fatalf("width %d: UsedPct = %d, want 35", w, layout.UsedPct)
		}
		for name, s := range map[string]string{
			"line1_left":  layout.Line1Left,
			"line1_right": layout.Line1Right,
			"line2":       layout.Line2,
		} {
			if strings.Contains(s, "\x1b") || strings.ContainsAny(s, "\r\n") {
				t.Errorf("width %d %s contains ANSI or newline: %q", w, name, s)
			}
		}
		line1Cols := SegWidth(layout.Line1Left) + SegWidth(layout.Line1Right)
		if layout.Line1Right != "" {
			line1Cols += 1
		}
		if line1Cols > layout.Container {
			t.Errorf("width %d: line1 cols %d > container %d (%q | %q)", w, line1Cols, layout.Container, layout.Line1Left, layout.Line1Right)
		}
		if SegWidth(layout.Line2) > layout.Container {
			t.Errorf("width %d: line2 cols %d > container %d (%q)", w, SegWidth(layout.Line2), layout.Container, layout.Line2)
		}
	}
}
