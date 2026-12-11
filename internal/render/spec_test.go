package render

import (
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
