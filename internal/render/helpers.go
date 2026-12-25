package render

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hughcube/statusline/internal/agent"
)

// HomeDir returns the normalized home directory (USERPROFILE first, like the shell version).
func HomeDir() string {
	if h := os.Getenv("USERPROFILE"); h != "" {
		return NormalizePath(h)
	}
	return NormalizePath(os.Getenv("HOME"))
}

// NormalizePath converts backslashes and collapses duplicate separators.
func NormalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return p
}

// DisplayPath abbreviates the home prefix to ~ (drive letter is case-insensitive).
// A prefix match requires a path separator boundary so /Users/alice-work does not
// become ~-work when home is /Users/alice.
func DisplayPath(dir, home string) string {
	dir = NormalizePath(dir)
	home = NormalizePath(home)
	if dir == "" || home == "" {
		return dir
	}
	hasBoundary := func(d, h string) bool {
		return len(d) == len(h) || strings.HasSuffix(h, "/") || d[len(h)] == '/'
	}
	if strings.HasPrefix(dir, home) && hasBoundary(dir, home) {
		return "~" + dir[len(home):]
	}
	if len(dir) > 2 && len(home) > 2 && strings.EqualFold(dir[:2], home[:2]) &&
		len(dir) >= len(home) && dir[2:len(home)] == home[2:] && hasBoundary(dir, home) {
		return "~" + dir[len(home):]
	}
	return dir
}

// BaseName returns the last path element.
func BaseName(p string) string {
	p = strings.TrimSuffix(NormalizePath(p), "/")
	if p == "" {
		return ""
	}
	return filepath.Base(p)
}

// OneLine collapses control characters into single spaces so a text segment can
// never add a row to the status bar. Host payloads carry user-authored text:
// CodeBuddy derives session_name from the first message, so a multi-line prompt
// would otherwise be pasted into line 1 verbatim and break the two-line layout.
func OneLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := true
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == '\u2028' || r == '\u2029' {
			r = ' '
		}
		if r == ' ' {
			if space {
				continue
			}
			space = true
		} else {
			space = false
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func rawAccount(f *agent.Fields) string {
	a := os.Getenv("HAIKIT_ACCOUNT")
	if a == "" && f != nil {
		a = f.Email
	}
	return OneLine(a)
}

// Account returns the account label: HAIKIT_ACCOUNT wins, payload email is the fallback.
func Account(f *agent.Fields) string {
	a := rawAccount(f)
	if a == "" {
		return ""
	}
	return TruncHead(a, 40)
}

type haikitAccountMeta struct {
	Email      string  `json:"email"`
	Multiplier float64 `json:"multiplier"`
}

// AccountPlan returns the shortened plan label, attaching an Ultra multiplier
// from HAIKIT_ACCOUNT_MULTIPLIER when the plan is an Ultra tier without an
// explicit multiplier.
func AccountPlan(f *agent.Fields) string {
	plan := ""
	if f != nil {
		plan = PlanName(f.PlanTier)
	}
	return applyUltraMultiplier(plan, rawAccount(f), os.Getenv("HAIKIT_ACCOUNT_MULTIPLIER"))
}

func applyUltraMultiplier(plan, acct, rawMult string) string {
	rawMult = strings.TrimSpace(rawMult)
	if plan == "" || rawMult == "" {
		return plan
	}
	head, rest, hasDot := strings.Cut(plan, "·")
	if !strings.Contains(strings.ToLower(head), "ultra") {
		return plan
	}
	if trailingMultiplierIndex(head) > 0 {
		return plan
	}
	multVal, metaEmail, ok := parseAccountMultiplier(rawMult)
	if !ok {
		return plan
	}
	if metaEmail != "" && !strings.EqualFold(metaEmail, acct) {
		return plan
	}
	tag := formatMultiplierTag(multVal)
	if tag == "" {
		return plan
	}
	if hasDot {
		return head + tag + "·" + rest
	}
	return head + tag
}

func parseAccountMultiplier(raw string) (float64, string, bool) {
	if strings.HasPrefix(raw, "{") {
		var meta haikitAccountMeta
		if err := json.Unmarshal([]byte(raw), &meta); err != nil {
			return 0, "", false
		}
		return meta.Multiplier, OneLine(meta.Email), meta.Multiplier > 0 && !math.IsNaN(meta.Multiplier) && !math.IsInf(meta.Multiplier, 0)
	}
	trimmed := strings.TrimSuffix(strings.TrimSuffix(raw, "x"), "X")
	v, err := strconv.ParseFloat(strings.TrimSpace(trimmed), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, "", false
	}
	return v, "", true
}

func formatMultiplierTag(w float64) string {
	if math.IsNaN(w) || math.IsInf(w, 0) || w <= 0 {
		return ""
	}
	rounded := math.Round(w)
	if math.Abs(w-rounded) < 1e-9 {
		return strconv.FormatInt(int64(rounded), 10) + "x"
	}
	val := math.Round(w*10000) / 10000
	return strconv.FormatFloat(val, 'f', -1, 64) + "x"
}

// PlanName shortens known plan names; unknown tiers are shown verbatim.
// A " · Trial" suffix is collapsed to "T" (e.g. "Google AI Pro · Trial" -> "ProT",
// "Google AI Ultra 5x · Trial" -> "UltraT5x").
func PlanName(tier string) string {
	if base, rest, ok := strings.Cut(tier, "·"); ok {
		b := shortPlan(strings.TrimSpace(base))
		r := strings.TrimSpace(rest)
		switch {
		case r == "":
			return b
		case strings.EqualFold(r, "Trial"):
			return appendTrial(b)
		case b == "":
			return r
		default:
			return b + "·" + r
		}
	}
	return shortPlan(tier)
}

func appendTrial(plan string) string {
	if head, tail, ok := strings.Cut(plan, " "); ok && isMultiplier(tail) {
		return head + sharedStyle.TrialSuffix + tail
	}
	if idx := trailingMultiplierIndex(plan); idx > 0 {
		return plan[:idx] + sharedStyle.TrialSuffix + plan[idx:]
	}
	return plan + sharedStyle.TrialSuffix
}

func trailingMultiplierIndex(s string) int {
	if len(s) < 3 || (s[len(s)-1] != 'x' && s[len(s)-1] != 'X') {
		return -1
	}
	i := len(s) - 2
	seenDot := false
	seenDigit := false
	for i >= 0 {
		c := s[i]
		if c >= '0' && c <= '9' {
			seenDigit = true
			i--
			continue
		}
		if c == '.' && !seenDot && seenDigit {
			seenDot = true
			i--
			continue
		}
		break
	}
	if !seenDigit || i < 0 || s[i+1] == '.' {
		return -1
	}
	return i + 1
}

func isMultiplier(s string) bool {
	if len(s) < 2 || s[len(s)-1] != 'x' {
		return false
	}
	for i := 0; i < len(s)-1; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func shortPlan(tier string) string {
	if mapped, ok := sharedStyle.PlanNames[tier]; ok {
		return mapped
	}
	return tier
}

var effortWords = func() map[string]string {
	m := make(map[string]string, len(sharedStyle.EffortWords))
	for _, w := range sharedStyle.EffortWords {
		m[w] = w
	}
	return m
}()

// Normalize fills fields the payload may omit (effort / think):
// infer from model annotations first, then fall back to CodeBuddy settings.json.
func Normalize(f *agent.Fields, client string) *agent.Fields {
	out := *f
	effort := strings.ToLower(strings.TrimSpace(out.Effort))
	think := strings.ToLower(strings.TrimSpace(out.Think))
	out.Effort, out.Think = effort, think

	// Infer explicit effort / think annotations from the model name before
	// falling back to CodeBuddy's settings defaults so a "(no-think)" model is
	// never inverted into "think".
	if out.Effort == "" {
		for _, w := range parenWords(f.Model) {
			if effortWords[w] != "" {
				out.Effort = w
				break
			}
		}
	}
	if out.Think == "" {
		for _, w := range parenWords(f.Model) {
			switch w {
			case "no-think", "no-thinking", "nothink":
				out.Think = "no-think"
			case "think", "thinking":
				out.Think = "think"
			}
			if out.Think != "" {
				break
			}
		}
	}
	if client == "codebuddy" && (out.Effort == "" || out.Think == "") {
		re, always := readCodeBuddyThinking()
		if out.Effort == "" && re != "" && re != "auto" {
			out.Effort = strings.ToLower(re)
		}
		if out.Think == "" {
			if always == "false" {
				out.Think = "no-think"
				out.Effort = ""
			} else {
				out.Think = "think"
			}
		}
	}
	if out.Think == "nothink" {
		out.Think = "no-think"
	}
	if out.Think == "no-think" {
		out.Effort = ""
	}
	return &out
}

// parenWords returns every parenthesized annotation, lowercased, e.g.
// "Gemini 3.7 Flash (High) (Thinking)" -> ["high", "thinking"].
func parenWords(model string) []string {
	var out []string
	for i := 0; i < len(model); i++ {
		if model[i] != '(' {
			continue
		}
		j := strings.IndexByte(model[i:], ')')
		if j < 0 {
			break
		}
		out = append(out, strings.ToLower(strings.TrimSpace(model[i+1:i+j])))
		i += j
	}
	return out
}

// readCodeBuddyThinking reads reasoning settings from ~/.codebuddy/settings.json.
func readCodeBuddyThinking() (effort, always string) {
	home := os.Getenv("HOME")
	if home == "" {
		home = os.Getenv("USERPROFILE")
	}
	paths := []string{filepath.Join(home, ".codebuddy", "settings.json")}
	if d := os.Getenv("CODEBUDDY_PROJECT_DIR"); d != "" {
		paths = append(paths, filepath.Join(d, ".codebuddy", "settings.json"))
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var cfg struct {
			ReasoningEffort       string `json:"reasoningEffort"`
			AlwaysThinkingEnabled *bool  `json:"alwaysThinkingEnabled"`
		}
		if json.Unmarshal(b, &cfg) != nil {
			continue
		}
		if cfg.ReasoningEffort != "" {
			effort = cfg.ReasoningEffort
		}
		if cfg.AlwaysThinkingEnabled != nil {
			if *cfg.AlwaysThinkingEnabled {
				always = "true"
			} else {
				always = "false"
			}
		}
	}
	return
}

// ModelSeg renders "model capacity flags".
func ModelSeg(f *agent.Fields) string {
	name := cleanModel(f.Model, f.Effort)
	if name == "" {
		name = f.Model
	}
	seg := name
	if f.CtxSize > 0 {
		seg += " " + FmtTokens(f.CtxSize)
	}
	var flags []string
	if f.Effort != "" {
		flags = append(flags, f.Effort)
	}
	if f.Fast {
		flags = append(flags, "fast")
	}
	if f.Think == "think" {
		flags = append(flags, "think")
	}
	if f.Think == "no-think" {
		flags = append(flags, "no-think")
	}
	if f.Sandbox {
		flags = append(flags, "🔒sandbox")
	}
	if f.Style != "" && f.Style != "default" {
		flags = append(flags, "["+f.Style+"]")
	}
	if len(flags) > 0 {
		seg += " " + strings.Join(flags, " ")
	}
	return OneLine(seg)
}

// cleanModel strips capacity annotations ([1m]/[200k]) and consumed parentheses.
func cleanModel(model, effort string) string {
	s := model
	for {
		i := strings.Index(s, "[")
		if i < 0 {
			break
		}
		j := strings.Index(s[i:], "]")
		if j < 0 {
			break
		}
		inner := s[i+1 : i+j]
		if inner != "" && strings.ContainsAny(inner, "0123456789") &&
			(strings.HasSuffix(inner, "m") || strings.HasSuffix(inner, "M") ||
				strings.HasSuffix(inner, "k") || strings.HasSuffix(inner, "K")) {
			s = s[:i] + s[i+j+1:]
			continue
		}
		break
	}
	for {
		i := strings.LastIndex(s, "(")
		if i < 0 || !strings.HasSuffix(s, ")") {
			break
		}
		w := strings.ToLower(strings.TrimSpace(s[i+1 : len(s)-1]))
		if effortWords[w] == "" && w != "thinking" && w != "think" && w != "no-think" &&
			w != "no-thinking" && w != "nothink" && w != effort {
			break
		}
		s = strings.TrimSpace(s[:i])
	}
	for {
		i := strings.Index(s, "(")
		if i < 0 {
			break
		}
		j := strings.IndexByte(s[i:], ')')
		if j < 0 {
			break
		}
		w := strings.ToLower(strings.TrimSpace(s[i+1 : i+j]))
		if effortWords[w] == "" && w != "thinking" && w != "think" && w != "no-think" &&
			w != "no-thinking" && w != "nothink" {
			break
		}
		s = strings.TrimSpace(s[:i] + s[i+j+1:])
	}
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return strings.TrimSpace(s)
}
