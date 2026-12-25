package agent

import "time"

// Claude handles the Claude Code statusLine payload.
// It has no quota object, only rate_limits with used percentages.
type Claude struct{}

func (Claude) Name() string { return "claude" }

// BillingSources exposes the DeepSeek credential this Claude Code session is
// actually using. The base URL must be the official host; a relay's token is
// never treated as a DeepSeek key. Only the live process environment counts —
// falling back to a settings file could show a different account than the one
// the current session is using.
func (Claude) BillingSources() []BillingSource {
	return deepSeekFromAnthropicEnv("claude")
}

func (Claude) Detect(p *Payload) bool {
	if p.Str("product") == "antigravity" {
		return false
	}
	if q, ok := p.Get("quota").(map[string]any); ok && len(q) > 0 {
		return false
	}
	// Claude Code's status payload always carries a nested workspace object, and
	// usually its own context window, session cost and rate limits. Requiring at
	// least one of those keeps the old "anything with a cwd is Claude" rule from
	// claiming another CLI's hook JSON: codex sends cwd + model + transcript_path
	// and none of these, and being detected as Claude would route it to the wrong
	// renderer and to DeepSeek billing it never used.
	claudeShape := p.Get("workspace") != nil || p.Get("rate_limits") != nil ||
		p.Get("context_window") != nil || p.Get("cost") != nil
	if !claudeShape {
		return false
	}
	return p.Get("workspace") != nil || p.Get("cwd") != nil || p.Get("model") != nil
}

func (Claude) Parse(p *Payload) *Fields {
	f := &Fields{
		Dir:     p.StrAny([]string{"workspace", "current_dir"}, []string{"workspace", "project_dir"}, []string{"cwd"}),
		Model:   p.Str("model", "display_name"),
		Version: p.Str("version"),
		Session: p.StrAny([]string{"session_name"}, []string{"session_id"}),
		Style:   p.Str("output_style", "name"),
	}
	if f.Model == "" {
		f.Model = p.Str("model", "id")
	}
	f.SessionID = p.Str("session_id")
	f.Worktree = p.StrAny([]string{"workspace", "git_worktree"}, []string{"git_worktree"})
	if f.Worktree == "" {
		f.Worktree = p.Str("worktree", "name")
	}

	f.InTokens = p.Int("context_window", "total_input_tokens")
	if f.InTokens == 0 {
		f.InTokens = p.IntAny([]string{"context_window", "input_tokens"}, []string{"input_tokens"})
	}
	f.OutTokens = p.Int("context_window", "total_output_tokens")
	if f.OutTokens == 0 {
		f.OutTokens = p.IntAny([]string{"context_window", "output_tokens"}, []string{"output_tokens"})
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
	cuInput := p.Int("context_window", "current_usage", "input_tokens")
	cuIn := cuInput +
		p.Int("context_window", "current_usage", "cache_read_input_tokens") +
		p.Int("context_window", "current_usage", "cache_creation_input_tokens")
	if v, ok := p.Float("context_window", "used_percentage"); ok && v >= 0 {
		f.UsedPct = &v
		if cuIn > 0 {
			f.CtxUsed = &cuIn
		} else if v == 0 {
			var zero int64
			f.CtxUsed = &zero
		}
	} else if cuInput > 0 {
		// Modern multi-turn frames may briefly omit used_percentage while still
		// reporting complete current_usage (with non-zero input_tokens); prefer
		// active turn usage over cumulative total_input_tokens + total_output_tokens.
		f.CtxUsed = &cuIn
	}

	f.Effort = p.Str("effort", "level")
	if f.Effort == "" {
		f.Effort = p.Str("model", "effort")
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
	f.DurMS = p.Int("cost", "total_duration_ms")
	f.SpeedTPS = parsePayloadSpeed(p)

	// rate_limits carry used percentages and absolute reset times (Unix
	// seconds). Truncate the percentages like the shell version did, and keep
	// both reset timestamps so the renderer can show them at the levels where
	// the legacy bar showed them.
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
