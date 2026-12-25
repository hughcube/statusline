package agent

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Antigravity handles the Google Antigravity CLI hook payload.
//
// Its quota object comes in three shapes and all of them must work:
//   - two groups: 3p-5h/3p-weekly plus gemini-5h/gemini-weekly
//   - three groups: additionally gemini-argon*-5h / gemini-argon*-weekly
//   - single level: quota carries remaining_fraction directly
type Antigravity struct{}

func (Antigravity) Name() string { return "antigravity" }

func (Antigravity) Detect(p *Payload) bool {
	if p.Str("product") == "antigravity" {
		return true
	}
	if q, ok := p.Get("quota").(map[string]any); ok && len(q) > 0 {
		return true
	}
	return false
}

// Parse normalizes the payload. Token counts always use the cumulative totals,
// matching the historical shell behaviour.
func (Antigravity) Parse(p *Payload) *Fields {
	f := &Fields{
		Dir:       p.StrAny([]string{"workspace", "current_dir"}, []string{"workspace", "project_dir"}, []string{"cwd"}),
		Model:     p.Str("model", "display_name"),
		Version:   p.Str("version"),
		SessionID: p.Str("session_id"),
		PlanTier:  p.Str("plan_tier"),
		Email:     p.Str("email"),
		Style:     p.Str("output_style", "name"),
		State:     p.Str("agent_state"),
		Worktree:  p.Str("worktree", "name"),
	}
	if f.Model == "" {
		f.Model = p.Str("model", "id")
	}
	if f.SessionID == "" {
		f.SessionID = p.Str("conversation_id")
	}

	// Antigravity persists human-readable conversation titles directly in
	// ~/.gemini/antigravity-cli/annotations/<sid>.pbtxt as title:"...".
	// Direct read is microsecond-fast (~0.05ms) and needs no secondary cache.
	// If missing, fall back to payload session_name (if not a raw UUID); never
	// fall back to machine UUIDs.
	if t := readAntigravityTitle(f.SessionID); t != "" {
		f.Session = t
	} else if s := p.Str("session_name"); s != "" && !isUUID(s) {
		f.Session = s
	}

	f.InTokens = p.Int("context_window", "total_input_tokens")
	f.OutTokens = p.Int("context_window", "total_output_tokens")
	f.CacheRead = p.Int("context_window", "current_usage", "cache_read_input_tokens")
	if f.CacheRead == 0 {
		f.CacheRead = p.Int("context_window", "cache_read_input_tokens")
	}
	f.CacheCreate = p.Int("context_window", "current_usage", "cache_creation_input_tokens")
	if f.CacheCreate == 0 {
		f.CacheCreate = p.Int("context_window", "cache_creation_input_tokens")
	}
	f.CtxSize = p.Int("context_window", "context_window_size")
	// Antigravity CLI reports used_percentage aligned with /context and the
	// active auto-compaction ceiling (which may be lower than raw
	// context_window_size, e.g. 512K for Neon/Helium or an explicit override).
	// Keep total_input_tokens as CtxUsed so the displayed token count matches
	// the real active context instead of adding cumulative output tokens or
	// back-computing UsedPct * context_window_size.
	if v, ok := p.Float("context_window", "used_percentage"); ok && v >= 0 {
		f.UsedPct = &v
		switch {
		case f.InTokens > 0:
			used := f.InTokens
			f.CtxUsed = &used
		default:
			cuIn := p.Int("context_window", "current_usage", "input_tokens") +
				p.Int("context_window", "current_usage", "cache_read_input_tokens") +
				p.Int("context_window", "current_usage", "cache_creation_input_tokens")
			if cuIn > 0 {
				f.CtxUsed = &cuIn
			} else if v == 0 {
				var zero int64
				f.CtxUsed = &zero
			}
		}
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
	if v, ok := p.Bool("sandbox", "enabled"); ok {
		f.Sandbox = v
	}
	f.CostUSD, _ = p.Float("cost", "total_cost_usd")
	f.SpeedTPS = parsePayloadSpeed(p)
	f.DurMS = p.Int("cost", "total_duration_ms")

	f.Quotas = parseAntigravityQuotas(p)
	return f
}

// parsePayloadSpeed reads a decode speed a host states outright, under any of
// the names in the wild, and otherwise derives one from a token count and the
// streaming window it was produced in. Every adapter calls it, so a client that
// starts reporting a rate gets it drawn on line 2 without a new code path; a
// client that reports none is simply left without the segment.
func parsePayloadSpeed(p *Payload) float64 {
	for _, path := range [][]string{
		{"cost", "tokens_per_second"},
		{"decode_tokens_per_sec"},
		{"tokens_per_second"},
	} {
		if v, ok := p.Float(path...); ok && v >= 0.05 {
			return v
		}
	}
	if out := p.Int("context_window", "current_usage", "output_tokens"); out > 0 {
		for _, path := range [][]string{
			{"decode_duration_ms"},
			{"streaming_ms"},
			{"timing", "decode_duration_ms"},
		} {
			if ms, ok := p.Float(path...); ok && ms >= 100 {
				if tps := float64(out) * 1000.0 / ms; tps >= 0.05 && tps <= 2000 {
					return tps
				}
			}
		}
	}
	return 0
}

// parseAntigravityQuotas flattens the three quota shapes into one list.
func parseAntigravityQuotas(p *Payload) []Quota {
	q, _ := p.Get("quota").(map[string]any)
	if q == nil {
		return nil
	}
	now := time.Now()
	var out []Quota

	build := func(label, h5Key, w7Key, prefix string) {
		var h5, w7 map[string]any
		if h5Key != "" {
			h5, _ = q[h5Key].(map[string]any)
		}
		if w7Key != "" {
			w7, _ = q[w7Key].(map[string]any)
		}
		if prefix != "" {
			for k, v := range q {
				m, ok := v.(map[string]any)
				if !ok || !strings.HasPrefix(k, prefix) {
					continue
				}
				if strings.HasSuffix(k, "-5h") {
					h5 = m
				} else if strings.HasSuffix(k, "-weekly") {
					w7 = m
				}
			}
		}
		if h5 == nil && w7 == nil {
			return
		}
		g := Quota{Label: label, Used5: -1, Used7: -1}
		if h5 != nil {
			rf, ok := h5["remaining_fraction"].(float64)
			g.Used5 = CalcUsed(rf, ok)
			if s, ok := h5["reset_in_seconds"].(float64); ok && s > 0 {
				g.Reset5 = now.Add(time.Duration(s) * time.Second)
			}
		}
		if w7 != nil {
			rf, ok := w7["remaining_fraction"].(float64)
			g.Used7 = CalcUsed(rf, ok)
			if s, ok := w7["reset_in_seconds"].(float64); ok && s > 0 {
				g.Reset7 = now.Add(time.Duration(s) * time.Second)
			}
		}
		out = append(out, g)
	}

	build("P", "3p-5h", "3p-weekly", "")
	build("G", "gemini-5h", "gemini-weekly", "")
	build("Argon", "", "", "gemini-argon")

	if len(out) == 0 {
		if rf, ok := q["remaining_fraction"].(float64); ok {
			g := Quota{Label: "G", Used5: CalcUsed(rf, true), Used7: -1}
			if s, ok := q["reset_in_seconds"].(float64); ok && s > 0 {
				g.Reset5 = now.Add(time.Duration(s) * time.Second)
			}
			out = append(out, g)
		}
	}
	return out
}

// readAntigravityTitle reads the session title directly from the Antigravity
// annotations file (~/.gemini/antigravity-cli/annotations/<sid>.pbtxt).
func readAntigravityTitle(sessionID string) string {
	if !isSafeSessionID(sessionID) {
		return ""
	}
	base := os.Getenv("AI_APP_DATA_DIR")
	if base == "" {
		if os.Getenv("STATUSLINE_TESTING") == "1" {
			return ""
		}
		home := os.Getenv("USERPROFILE")
		if home == "" {
			home = os.Getenv("HOME")
		}
		base = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	path := filepath.Join(base, "annotations", sessionID+".pbtxt")
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return parsePbtxtTitle(string(b))
}

// parsePbtxtTitle extracts a top-level `title: "..."` string value from a
// Protobuf Text Format document, supporting adjacent multi-line quoted string
// concatenation and pbtxt escape sequences (\n, \r, \t, \ooo octal UTF-8 bytes,
// \xHH, \uHHHH).
func parsePbtxtTitle(doc string) string {
	lines := strings.Split(doc, "\n")
	for idx, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "title:") {
			continue
		}
		// Collect this line's remainder plus any indented continuation string lines.
		rest := strings.TrimSpace(line[len("title:"):])
		var combined strings.Builder
		combined.WriteString(rest)
		for j := idx + 1; j < len(lines); j++ {
			next := strings.TrimSpace(lines[j])
			if strings.HasPrefix(next, "\"") {
				combined.WriteByte(' ')
				combined.WriteString(next)
				continue
			}
			break
		}
		s := combined.String()
		var out []byte
		i := 0
		found := false
		for i < len(s) {
			for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
				i++
			}
			if i >= len(s) || s[i] != '"' {
				break
			}
			found = true
			i++ // skip opening '"'
			for i < len(s) {
				c := s[i]
				if c == '"' {
					i++
					break
				}
				if c != '\\' {
					out = append(out, c)
					i++
					continue
				}
				i++
				if i >= len(s) {
					break
				}
				switch e := s[i]; e {
				case 'n', 'r', 't':
					out = append(out, ' ')
					i++
				case '"', '\'', '\\':
					out = append(out, e)
					i++
				case 'x', 'X':
					if i+2 < len(s) {
						if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
							out = append(out, byte(v))
							i += 3
							continue
						}
					}
					out = append(out, e)
					i++
				case 'u':
					if i+4 < len(s) {
						if v, err := strconv.ParseUint(s[i+1:i+5], 16, 32); err == nil {
							out = append(out, string(rune(v))...)
							i += 5
							continue
						}
					}
					out = append(out, e)
					i++
				default:
					if e >= '0' && e <= '7' {
						end := i + 1
						for end < len(s) && end < i+3 && s[end] >= '0' && s[end] <= '7' {
							end++
						}
						if v, err := strconv.ParseUint(s[i:end], 8, 8); err == nil {
							out = append(out, byte(v))
							i = end
							continue
						}
					}
					out = append(out, e)
					i++
				}
			}
		}
		if found {
			return strings.TrimSpace(string(out))
		}
	}
	return ""
}

func isSafeSessionID(sid string) bool {
	if sid == "" || len(sid) > 128 || sid == "." || sid == ".." || strings.Contains(sid, "..") {
		return false
	}
	if strings.ContainsAny(sid, `/\:*?"<>|`) {
		return false
	}
	for i := 0; i < len(sid); i++ {
		c := sid[i]
		if c < 0x20 || c >= 0x7f {
			return false
		}
	}
	base := sid
	if idx := strings.IndexByte(base, '.'); idx >= 0 {
		base = base[:idx]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return false
	}
	if len(base) == 4 {
		prefix := strings.ToUpper(base[:3])
		if (prefix == "COM" || prefix == "LPT") && base[3] >= '1' && base[3] <= '9' {
			return false
		}
	}
	return true
}

// isUUID checks whether s matches the standard 36-char or 32-char hex UUID format.
func isUUID(s string) bool {
	if len(s) == 36 && s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-' {
		for i, r := range s {
			if i == 8 || i == 13 || i == 18 || i == 23 {
				continue
			}
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				return false
			}
		}
		return true
	}
	if len(s) == 32 {
		for _, r := range s {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				return false
			}
		}
		return true
	}
	return false
}
