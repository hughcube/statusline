package agent

import (
	"strings"
	"time"
)

// OpenCode handles the payload assembled by the OpenCode V2 TUI plugin.
//
// Unlike Claude Code or CodeBuddy, OpenCode exposes no native statusLine shell
// hook; instead, a thin TUI plugin snapshots live state from context.data and
// feeds it into statusline over stdin. Because OpenCode counts context window
// usage across input + output + reasoning + cache tokens on the latest
// assistant turn, the plugin reports context_window.used_percentage directly
// alongside cumulative session token totals.
type OpenCode struct{}

func (OpenCode) Name() string { return "opencode" }

func (OpenCode) Detect(p *Payload) bool {
	return strings.EqualFold(p.Str("product"), "opencode")
}

func (OpenCode) Parse(p *Payload) *Fields {
	f := &Fields{
		Dir:          p.StrAny([]string{"workspace", "current_dir"}, []string{"workspace", "project_dir"}, []string{"cwd"}),
		Model:        p.Str("model", "display_name"),
		Version:      p.Str("version"),
		SessionID:    p.Str("session_id"),
		PlanTier:     p.Str("plan_tier"),
		Email:        p.Str("email"),
		ChannelUsage: p.Str("channel_usage"),
		State:        p.Str("agent_state"),
	}
	if f.Model == "" {
		f.Model = p.Str("model", "id")
	}
	if s := strings.TrimSpace(p.Str("session_name")); s != "" && s != f.SessionID && !isUUID(s) {
		f.Session = s
	}

	f.Worktree = p.StrAny([]string{"workspace", "git_worktree"}, []string{"worktree", "name"}, []string{"git_worktree"})

	f.Style = p.Str("output_style", "name")
	if f.Style == "" {
		f.Style = p.Str("agent", "name")
	}

	f.InTokens = p.Int("context_window", "total_input_tokens")
	if f.InTokens == 0 {
		f.InTokens = p.IntAny([]string{"context_window", "current_usage", "input_tokens"}, []string{"context_window", "input_tokens"}, []string{"input_tokens"})
	}
	f.OutTokens = p.Int("context_window", "total_output_tokens")
	if f.OutTokens == 0 {
		f.OutTokens = p.IntAny([]string{"context_window", "current_usage", "output_tokens"}, []string{"context_window", "output_tokens"}, []string{"output_tokens"})
	}
	f.CacheRead = p.Int("context_window", "current_usage", "cache_read_input_tokens")
	if f.CacheRead == 0 {
		f.CacheRead = p.Int("context_window", "cache_read_input_tokens")
	}
	f.CacheCreate = p.Int("context_window", "current_usage", "cache_creation_input_tokens")
	if f.CacheCreate == 0 {
		f.CacheCreate = p.Int("context_window", "cache_creation_input_tokens")
	}
	f.CtxSize = p.Int("context_window", "context_window_size")
	if v, ok := p.Float("context_window", "used_percentage"); ok {
		f.UsedPct = &v
	}

	f.Effort = p.StrAny([]string{"effort", "level"}, []string{"model", "variant"}, []string{"model", "effort"})
	if strings.EqualFold(strings.TrimSpace(f.Effort), "default") {
		f.Effort = ""
	}
	if on, ok := p.Bool("thinking", "enabled"); ok {
		if on {
			f.Think = "think"
		} else {
			f.Think = "no-think"
		}
	}
	if v, ok := p.Bool("fast_mode"); ok {
		f.Fast = v
	}

	f.CostUSD, _ = p.Float("cost", "total_cost_usd")
	f.SpeedTPS, _ = p.Float("cost", "tokens_per_second")
	f.DurMS = p.Int("cost", "total_duration_ms")

	// OpenCode's TUI plugin knows the live connected MCP server count from
	// context.data.location.mcp.server.list; pass it through directly so the
	// foreground frame does not have to re-scan opencode.json(c) on disk.
	if n := p.Int("mcp", "enabled"); n > 0 {
		f.MCPEnabled = int(n)
	}

	q := Quota{Used5: -1, Used7: -1}
	have := false
	if v, ok := p.Float("rate_limits", "five_hour", "used_percentage"); ok {
		q.Used5 = int(v)
		have = true
	}
	if sec := p.Int("rate_limits", "five_hour", "resets_at"); sec > 0 {
		q.Reset5 = time.Unix(sec, 0)
	}
	if v, ok := p.Float("rate_limits", "seven_day", "used_percentage"); ok {
		q.Used7 = int(v)
		have = true
	}
	if sec := p.Int("rate_limits", "seven_day", "resets_at"); sec > 0 {
		q.Reset7 = time.Unix(sec, 0)
	}
	if have {
		f.Quotas = append(f.Quotas, q)
	}
	return f
}
