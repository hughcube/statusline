package render

import (
	"math"
	"strings"
	"testing"

	"github.com/hughcube/statusline/internal/agent"
)

// TestDecodeSpeedAlwaysLivesOnLine2 is the placement spec as an assertion: the
// rate reads on line 2, in front of the model, and never on line 1, for every
// client name — including one this package has never heard of. Line 1 keeps its
// width for path, git stats and the session title, and its usage segment ends
// with the duration.
func TestDecodeSpeedAlwaysLivesOnLine2(t *testing.T) {
	for _, client := range []string{
		"codebuddy", "antigravity", "opencode", "claude", "workbuddy", "auto", "something-new",
	} {
		for _, width := range []int{80, 120, 157, 200} {
			f := &agent.Fields{
				Dir:      "C:/fixture/project",
				Model:    "DeepSeek-V4.1-Flash",
				InTokens: 1200, OutTokens: 300, CacheRead: 40000,
				CtxSize: 1000000, DurMS: 60000, SpeedTPS: 160.1, MCPEnabled: 1,
			}
			l := BuildLayout(f, client, width, Git{Branch: "main", Dirty: 2}, Billing{})
			if strings.Contains(l.Line1Right, "t/s") || strings.Contains(l.Line1Left, "t/s") {
				t.Errorf("%s/%d: speed leaked onto line 1: left %q right %q", client, width, l.Line1Left, l.Line1Right)
			}
			if !strings.Contains(l.Line2, "160.1t/s") {
				t.Errorf("%s/%d: line 2 does not carry the rate: %q", client, width, l.Line2)
			}
			if strings.Contains(l.Line2, "1m0s") {
				t.Errorf("%s/%d: duration belongs on line 1: %q", client, width, l.Line2)
			}
			// Reading order on line 2: what the session talks to (MCP), then how
			// the model is doing (rate), then which model it is.
			mcp, rate, model := strings.Index(l.Line2, "MCP×1"), strings.Index(l.Line2, "160.1t/s"), strings.Index(l.Line2, "DeepSeek")
			if mcp >= 0 && rate >= 0 && mcp > rate {
				t.Errorf("%s/%d: MCP must precede the rate: %q", client, width, l.Line2)
			}
			if rate >= 0 && model >= 0 && rate > model {
				t.Errorf("%s/%d: the rate must precede the model: %q", client, width, l.Line2)
			}
		}
	}
}

// TestDecodeSpeedLeavesLine2WhenTheLineIsTight pins the give-up order: the rate
// is dropped at the same level as the MCP count, never kept at the cost of the
// model segment.
func TestDecodeSpeedLeavesLine2WhenTheLineIsTight(t *testing.T) {
	f := &agent.Fields{Dir: "C:/x", InTokens: 1, OutTokens: 1, CtxSize: 1000, SpeedTPS: 160.1}
	if s := perfTailSeg(f, 2); s != "160.1t/s" {
		t.Errorf("level 2 should still draw the rate: %q", s)
	}
	if s := perfTailSeg(f, 3); s != "" {
		t.Errorf("level 3 must give the rate up: %q", s)
	}
	if s := perfTailSeg(&agent.Fields{SpeedTPS: 0.01}, 0); s != "" {
		t.Errorf("below 0.05 nothing is drawn: %q", s)
	}
}

func TestContextSegHandlesCeilingAndUnknownWindow(t *testing.T) {
	pct61 := 61.3
	used314k := int64(314000)

	// Explicit CtxUsed + UsedPct: never back-computes UsedPct * CtxSize even
	// when CtxSize (1M raw) differs from the auto-compaction ceiling (512K).
	seg, pct := contextSegWithPct(&agent.Fields{
		InTokens:  314000,
		OutTokens: 90000,
		CtxSize:   1048576,
		CtxUsed:   &used314k,
		UsedPct:   &pct61,
	})
	if seg != "314.0K(61%)" || pct != 61 {
		t.Fatalf("ceiling mismatch case = (%q, %d), want (\"314.0K(61%%)\", 61)", seg, pct)
	}

	// Unknown CtxSize (0) with CtxUsed + UsedPct still shows both accurately.
	seg, pct = contextSegWithPct(&agent.Fields{
		CtxSize: 0,
		CtxUsed: &used314k,
		UsedPct: &pct61,
	})
	if seg != "314.0K(61%)" || pct != 61 {
		t.Fatalf("unknown ctx with CtxUsed = (%q, %d), want (\"314.0K(61%%)\", 61)", seg, pct)
	}

	// Unknown CtxSize (0) with UsedPct only: never fabricates a 1M token count.
	seg, pct = contextSegWithPct(&agent.Fields{
		CtxSize: 0,
		UsedPct: &pct61,
	})
	if seg != "61%" || pct != 61 {
		t.Fatalf("unknown ctx with UsedPct only = (%q, %d), want (\"61%%\", 61)", seg, pct)
	}

	// Unknown CtxSize (0) without UsedPct and non-zero tokens: never fabricates a 1M percentage.
	seg, pct = contextSegWithPct(&agent.Fields{
		InTokens:  314000,
		OutTokens: 0,
		CtxSize:   0,
	})
	if seg != "314.0K" || pct != 0 {
		t.Fatalf("unknown ctx with tokens only = (%q, %d), want (\"314.0K\", 0)", seg, pct)
	}

	// Unknown CtxSize (0) with zero tokens keeps 0.0K(0%).
	seg, pct = contextSegWithPct(&agent.Fields{CtxSize: 0})
	if seg != "0.0K(0%)" || pct != 0 {
		t.Fatalf("unknown ctx zero state = (%q, %d), want (\"0.0K(0%%)\", 0)", seg, pct)
	}

	// Unknown CtxSize (0) with 0 < UsedPct < 0.5 outputs "0%" (never fabricates "0.0K(0%)").
	pct04 := 0.4
	seg, pct = contextSegWithPct(&agent.Fields{CtxSize: 0, UsedPct: &pct04})
	if seg != "0%" || pct != 0 {
		t.Fatalf("unknown ctx UsedPct=0.4 = (%q, %d), want (\"0%%\", 0)", seg, pct)
	}

	// Explicit CtxUsed avoids double-rounding (59.496% rounds once to 59%, not 60%).
	pct59496 := 59.496
	seg, pct = contextSegWithPct(&agent.Fields{CtxSize: 1000000, CtxUsed: &used314k, UsedPct: &pct59496})
	if seg != "314.0K(59%)" || pct != 59 {
		t.Fatalf("single rounding with CtxUsed = (%q, %d), want (\"314.0K(59%%)\", 59)", seg, pct)
	}

	// Non-finite UsedPct (+Inf / NaN) and negative tokens never overflow or print "-1.-5K".
	posInf := math.Inf(1)
	nanVal := math.NaN()
	for _, bad := range []*float64{&posInf, &nanVal} {
		seg, pct = contextSegWithPct(&agent.Fields{CtxSize: 1000000, InTokens: 1000, UsedPct: bad})
		if seg != "1.0K(0%)" || pct != 0 {
			t.Fatalf("non-finite UsedPct = (%q, %d), want (\"1.0K(0%%)\", 0)", seg, pct)
		}
	}
	if got := FmtTokens(-1500); got != "0.0K" {
		t.Fatalf("FmtTokens(-1500) = %q, want \"0.0K\"", got)
	}
	if s := perfSegAt(&agent.Fields{InTokens: -100, OutTokens: -200, CostUSD: posInf}, 0); s != "In:0.0K Out:0.0K" {
		t.Fatalf("perfSegAt non-finite/negative = %q", s)
	}
	if s := perfTailSeg(&agent.Fields{SpeedTPS: posInf}, 0); s != "" {
		t.Fatalf("perfTailSeg(+Inf) = %q, want empty", s)
	}
}
