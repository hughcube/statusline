// Package app wires "read payload -> pick agent -> render" together so the
// command line stays a thin argument parser and tests can call it directly.
package app

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/hughcube/statusline/internal/agent"
	"github.com/hughcube/statusline/internal/agyspeed"
	"github.com/hughcube/statusline/internal/billing"
	"github.com/hughcube/statusline/internal/budget"
	"github.com/hughcube/statusline/internal/cbspeed"
	"github.com/hughcube/statusline/internal/gitstats"
	"github.com/hughcube/statusline/internal/localtime"
	"github.com/hughcube/statusline/internal/mcpcfg"
	"github.com/hughcube/statusline/internal/observe"
	"github.com/hughcube/statusline/internal/pathx"
	"github.com/hughcube/statusline/internal/render"
	"github.com/hughcube/statusline/internal/title"
	"github.com/hughcube/statusline/internal/widthsource"
)

// BarResult is everything one rendering produced, for --debug and for tests.
type BarResult struct {
	Output    string
	Layout    render.Layout
	Agent     string
	ProbeW    int
	WidthFrom widthsource.Source
	Fields    *agent.Fields
	Git       render.Git
	Billing   billing.State
	// Stage is per-stage wall time in milliseconds, for diag captures only.
	Stage map[string]int64
}

// BarOptions configures optional bar rendering and side-channel features.
type BarOptions struct {
	// WidthOverride acts like STATUSLINE_WIDTH (below live file and payload
	// terminal_width, preserving the legacy shell contract used by golden tests).
	WidthOverride int
	// ForceWidth unconditionally overrides every automatic width source (used by
	// the explicit CLI --width debugging flag).
	ForceWidth int
	MCPEnabled bool
	// Observe is the frame's decision: "" (or blank) defers to STATUSLINE_OBSERVE,
	// and any other value decides on its own ("off" disables a frame the
	// environment turned on). The agent is whoever invoked us, not a parameter.
	Observe string
	// ContinueBudget says the caller already started the frame clock (main does
	// it before reading stdin, so the read is charged to this frame). Tests and
	// the title path leave it false and get a fresh window.
	ContinueBudget bool
}

// Bar renders the two status lines without the MCP segment. widthOverride >
// 20 acts like STATUSLINE_WIDTH (tests and legacy fallback).
func Bar(raw []byte, agentName string, widthOverride int) BarResult {
	return BarWithOptions(raw, agentName, BarOptions{WidthOverride: widthOverride})
}

// BarWith renders the two status lines. mcpEnabled adds the "MCP×N" segment,
// which has to be read from the CLI's own configuration files.
func BarWith(raw []byte, agentName string, widthOverride int, mcpEnabled bool) BarResult {
	return BarWithOptions(raw, agentName, BarOptions{WidthOverride: widthOverride, MCPEnabled: mcpEnabled})
}

// BarWithOptions renders the two status lines with explicit options.
func BarWithOptions(raw []byte, agentName string, opts BarOptions) BarResult {
	// The frame's budget normally starts here: everything the budget gates (MCP
	// count, git/billing workers, observation writes) happens inside this call,
	// and a caller that is not main -- a test, the title path -- must get a fresh
	// window instead of inheriting a timer from process start. main instead
	// starts the clock before it reads stdin, because the host times the whole
	// process and the read belongs to the frame it is timing.
	if !opts.ContinueBudget {
		budget.Frame()
	}
	stage := map[string]int64{}
	mark := func(name string, since time.Time) time.Time {
		now := time.Now()
		stage[name] = now.Sub(since).Milliseconds()
		return now
	}
	t0 := time.Now()
	p := agent.Parse(raw)
	a := agent.Resolve(agentName, p)
	f := a.Parse(p)
	t := mark("parse", t0)
	if opts.MCPEnabled && f.MCPEnabled == 0 {
		// CountCachedBudget keeps this to a single small file read per frame and
		// only pays for a recount while the frame still has room; a frame that
		// has none renders the last known count instead. Dropping the segment
		// entirely (what an outer budget gate used to do) made MCP servers
		// vanish from the bar on exactly the slow frames, which is worse than a
		// number that lags by one TTL.
		//
		// When the host payload already carries a live count (for example
		// OpenCode's TUI plugin reading connected servers from memory), keep
		// that count and avoid touching disk.
		f.MCPEnabled, _ = mcpcfg.CountCachedBudget(CacheDir(), a.Name(), f.Dir, budget.Allow)
	}
	t = mark("mcp", t)

	// Share the unified title cache with the status bar: if f.Session is a raw
	// machine ID/UUID and the title cache exists, render the real title.
	// To keep status bar rendering instantaneous (<1ms) on new sessions, the
	// foreground Bar never blocks on transcript disk parsing; that is left to
	// the window title runner or subsequent frames once cached.
	if title.IsSessionID(f.Session, f.SessionID) {
		if t := title.FromCache(f.SessionID); t != "" {
			f.Session = t
		}
	}

	var probeW int
	var src widthsource.Source
	if opts.ForceWidth >= 20 {
		probeW = opts.ForceWidth
		src = widthsource.SourceEnv
	} else {
		envWidth := ""
		if opts.WidthOverride > 20 {
			envWidth = strconv.Itoa(opts.WidthOverride)
		}
		probeW, src = widthsource.Resolve(jsonWidth(p, a.Name()), envWidth)
	}

	var cacheDir string
	getCacheDir := func() string {
		if cacheDir == "" {
			cacheDir = CacheDir()
		}
		return cacheDir
	}

	var git render.Git
	if root, native := gitstats.Locate(f.Dir); root != "" {
		st := gitstats.Load(getCacheDir(), root, native, os.Getenv("STATUSLINE_TESTING") == "1")
		git = render.Git{Branch: st.Branch, Dirty: st.Dirty, Ahead: st.Ahead, Behind: st.Behind, Add: st.Add, Del: st.Del}
	}
	t = mark("git", t)

	// The balance is a cache read only; a miss or an expired entry schedules a
	// detached worker and this frame renders the previous value immediately.
	//
	// The credential is resolved once and reused for both the balance and the
	// observation identity, so a record can never be attributed to a different
	// account than the number it carries. It is resolved at all only when one of
	// the two consumers is enabled.
	billingOn := !billing.Disabled()
	observeCB := a.Name() == "codebuddy" && observe.Enabled(opts.Observe)
	var bstate billing.State
	var cred agent.BillingSource
	haveSrc := false
	bill := render.Billing{}
	if billingOn || observeCB {
		cred, haveSrc = billing.PickSource(a.Name())
	}
	if billingOn && haveSrc {
		bstate = billing.LoadSource(getCacheDir(), a.Name(), cred)
		bill = render.Billing{
			Label:    bstate.Label,
			Text:     bstate.Amount,
			Stale:    bstate.Stale,
			Account:  bstate.Account,
			Expiring: bstate.Expiring,
		}
	}

	t = mark("billing", t)

	// A decode speed the payload does not carry is read from the CLI's own
	// on-disk state; both readers keep the last value under budget pressure and
	// return 0 rather than a guess when they have nothing.
	if f.SpeedTPS < 0.05 && f.SessionID != "" {
		switch a.Name() {
		case "antigravity":
			f.SpeedTPS = agyspeed.Load(getCacheDir(), f.SessionID, f.OutTokens, budget.Allow)
		case "codebuddy":
			f.SpeedTPS = cbspeed.Load(getCacheDir(), f.SessionID, f.TranscriptPath, budget.Allow)
		}
	}
	t = mark("speed", t)

	// Render before the side channel runs, so a slow write can never change the
	// text the host will show. It can still delay the frame: budget.Allow() below
	// only decides whether the write starts, not how long a temp file and a rename
	// take on a cache directory that is on a stalled disk or a dead network share.
	layout := render.BuildLayout(f, a.Name(), probeW, git, bill)
	output := render.FormatLayout(layout)
	t = mark("render", t)

	if a.Name() == "antigravity" && observe.Enabled(opts.Observe) && budget.Allow() {
		observe.RecordAntigravity(getCacheDir(), p, time.Now())
	}
	if observeCB && haveSrc && budget.Allow() {
		now := time.Now()
		observe.RecordCodeBuddy(getCacheDir(), observe.CodeBuddyIdentity{UID: cred.UID, Account: cred.Account},
			p, creditsSnap(bstate, now), now)
	}

	mark("observe", t)

	return BarResult{
		Output:    output,
		Layout:    layout,
		Agent:     a.Name(),
		ProbeW:    probeW,
		WidthFrom: src,
		Fields:    f,
		Git:       git,
		Billing:   bstate,
		Stage:     stage,
	}
}

// Title renders the terminal title, returning the output, the resolved agent
// name and the normalized fields.
func Title(raw []byte, agentName string) (string, string, *agent.Fields) {
	p := agent.Parse(raw)
	a := agent.Resolve(agentName, p)
	f := a.Parse(p)
	// Title semantics are CLI independent: state and transcript come straight
	// from the payload rather than from an adapter's status bar focus.
	f.State = p.Str("agent_state")
	if f.TranscriptPath == "" {
		f.TranscriptPath = p.Str("transcript_path")
	}
	f.IsError = HasError(p)
	return title.Render(f), a.Name(), f
}

// jsonWidth reads the terminal width reported in the payload.
//
// Antigravity reports terminal_width on every frame; when it is missing the
// historical behaviour is to fall back to 120, which also wins over
// STATUSLINE_WIDTH because that CLI can always measure itself. Other agents
// leave this at 0 so widthsource can fall through to COLUMNS or the launcher.
func jsonWidth(p *agent.Payload, name string) int64 {
	w := int64(0)
	if v, ok := p.Get("terminal_width").(float64); ok {
		w = int64(v)
	}
	if w <= 20 {
		if v, ok := p.Get("columns").(float64); ok {
			w = int64(v)
		}
	}
	if name == "antigravity" && w <= 20 {
		w = 120
	}
	return w
}

// creditsSnap turns the cached balance into the observation schema.
//
// It only publishes a number the bar itself would draw, which gives three
// guards for free:
//   - no fetch has succeeded yet (FetchedAt zero) -> nothing to publish;
//   - the cached payload did not parse (Amount empty) -> the bar draws nothing,
//     so a "0 credits" file would be a lie no other frame ever showed;
//   - a different provider -> not our schema.
func creditsSnap(st billing.State, now time.Time) *observe.CreditsSnap {
	if st.Provider != billing.ProviderCodeBuddy || st.FetchedAt.IsZero() || st.Amount == "" {
		return nil
	}
	snap := &observe.CreditsSnap{
		Total:       st.AmountValue,
		Expiring24h: st.ExpiringValue,
		FetchedAt:   st.FetchedAt.UTC().Format(time.RFC3339),
		Stale:       st.Stale,
		Error:       st.Err,
		Expiries:    make([]observe.ExpiryDay, 0, len(st.Expiries)),
	}
	// st.Expiries 是 worker 预先按本地日历日分好组的：帧里绝不做时区换算，
	// 仅用无注册表开销的 localtime.Format 过滤已过去的历史日期，避免跨天离线时
	// credits.expiries 仍携带昨天已过期的条目。
	today := localtime.Format(now, "2006-01-02")
	for _, e := range st.Expiries {
		if e.Day != "" && e.Day < today {
			continue
		}
		snap.Expiries = append(snap.Expiries, observe.ExpiryDay{Date: e.Day, Amount: e.Amount})
	}
	return snap
}

// CacheDir returns the shared cache directory (AI_CACHE_HOME wins), matching
// the shell implementation. Directory creation is deferred to cache writers
// so read-only frames avoid redundant filesystem metadata calls.
func CacheDir() string {
	root := os.Getenv("AI_CACHE_HOME")
	if root == "" {
		home := os.Getenv("HOME")
		if home == "" {
			home = os.Getenv("USERPROFILE")
		}
		root = filepath.Join(pathx.Native(home), ".cache")
	} else {
		root = pathx.Native(root)
	}
	// A relative AI_CACHE_HOME would otherwise resolve against this process's
	// working directory (the project being edited), while the launcher and the
	// hub resolve it against theirs. Absolute here keeps every side channel on
	// one directory no matter who started the frame.
	//
	// IsAbs is a pure string check on Windows, while Abs is a GetFullPathName
	// syscall: the normal case (AI_CACHE_HOME already absolute, or HOME derived)
	// skips it, so a frame does not spend a syscall to learn nothing.
	if !filepath.IsAbs(root) {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
	}
	return filepath.Join(root, "statusline")
}

// HasError reports whether the payload says an error just happened, which
// turns the title glyph into ❌.
func HasError(p *agent.Payload) bool {
	if v, ok := p.Bool("is_error"); ok && v {
		return true
	}
	if v, ok := p.Bool("has_error"); ok && v {
		return true
	}
	if e := p.Get("error"); e != nil {
		if s, ok := e.(string); !ok || s != "" {
			return true
		}
	}
	return false
}
