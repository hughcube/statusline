// Package codexstatusline renders Codex's experimental MCP status-line
// provider. Codex supplies a StatuslineState snapshot with every resource
// read; this package turns that snapshot into a small JSON UI tree with the
// same two logical rows as the native statusline bar.
package codexstatusline

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hughcube/statusline/internal/agent"
	"github.com/hughcube/statusline/internal/billing"
	"github.com/hughcube/statusline/internal/budget"
	"github.com/hughcube/statusline/internal/gitstats"
	"github.com/hughcube/statusline/internal/localtime"
	"github.com/hughcube/statusline/internal/mcpcfg"
	"github.com/hughcube/statusline/internal/render"
)

const (
	// ResourceURI is the MCP resource advertised by the statusline tool.
	ResourceURI = "ui://statusline/current"
	// ToolName is the provider tool saved in tui.status_line_provider.
	ToolName = "statusline"
)

var errInvalidState = errors.New("decode Codex statusline state")

// BuildTree renders one injected Codex statusline state as a UI Tree payload.
// cacheDir is only used for the asynchronous git cache. The result is the JSON
// document Codex expects from a statusline MCP resource read.
func BuildTree(stateJSON []byte, cacheDir string) ([]byte, error) {
	var state statuslineState
	if err := json.Unmarshal(stateJSON, &state); err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidState, err)
	}

	// Unlike bar, this provider is a long-lived process. Start a fresh frame
	// budget for each resource read so git/billing refresh locks and worker
	// spawning use this refresh's clock instead of the server's startup time.
	budget.Frame()
	git := loadGit(state.Thread.Workspace.CWD, cacheDir)
	mcpEnabled := loadMCP(state.Thread.Workspace.CWD, cacheDir)
	bill := loadBilling(state.Thread.Model.Provider, cacheDir)
	tree := statuslineTree(state, git, mcpEnabled, bill)
	return json.Marshal(tree)
}

func statuslineTree(state statuslineState, git render.Git, mcpEnabled int, bill render.Billing) map[string]any {
	path := render.OneLine(render.DisplayPath(state.Thread.Workspace.CWD, render.HomeDir()))
	gitSeg := gitSegment(git)
	left := path + gitSeg
	if path == "" {
		left = strings.TrimSpace(gitSeg)
	}

	title := threadTitle(state)
	var rightParts []string
	if ctx := contextSegment(state.Thread.Usage.Context); ctx != "" {
		rightParts = append(rightParts, ctx)
	}
	if usage := usageSegment(state.Thread.Usage.Total, state.Thread.Usage.Cost); usage != "" {
		rightParts = append(rightParts, usage)
	}
	if title != "" && !sameProject(title, path) {
		rightParts = append(rightParts, render.TruncHead(title, 32))
	}
	right := strings.Join(rightParts, " | ")

	// Line 2 follows the exact native bar reading order:
	// account/provider | billing | quotas | MCP×N | model | version
	var line2 []string
	billSeg := billingSegment(bill)
	if acct := accountSegment(state, title, billSeg != "", bill.Label); acct != "" {
		line2 = append(line2, acct)
	}
	if billSeg != "" {
		line2 = append(line2, billSeg)
	}
	if rates := rateLimitSegment(state.Account.RateLimits); rates != "" {
		line2 = append(line2, rates)
	}
	if mcpEnabled > 0 {
		line2 = append(line2, fmt.Sprintf("MCP×%d", mcpEnabled))
	}
	if model := statuslineModelSegment(state.Thread.Model, state.Thread.Usage.Context.ContextWindowSize); model != "" {
		line2 = append(line2, model)
	}
	if version := strings.TrimPrefix(render.OneLine(state.App.CLIVersion), "v"); version != "" {
		line2 = append(line2, "v"+version)
	}

	rows := make([]any, 0, 2)
	if left != "" || right != "" {
		justify := "between"
		switch {
		case left == "":
			justify = "end"
		case right == "":
			justify = "start"
		}
		rows = append(rows, alignedRow(left, right, justify))
	}
	if len(line2) > 0 {
		rows = append(rows, alignedRow("", strings.Join(line2, " | "), "end"))
	}
	return node("col", map[string]any{"gap": 0}, rows)
}

func alignedRow(left, right, justify string) map[string]any {
	children := make([]any, 0, 2)
	if left != "" {
		children = append(children, oneLineText(left))
	}
	if right != "" {
		children = append(children, oneLineText(right))
	}
	gap := 0
	if left != "" && right != "" {
		gap = 1
	}
	return node("row", map[string]any{
		"gap":     gap,
		"rowGap":  0,
		"justify": justify,
	}, children)
}

func oneLineText(text string) map[string]any {
	return node("text", map[string]any{"maxLines": 1}, []any{text})
}

// statuslineState mirrors the stable parts of Codex's provider-facing
// StatuslineState. Unknown future fields are intentionally ignored.
type statuslineState struct {
	Account stateAccount `json:"account"`
	App     stateApp     `json:"app"`
	Config  stateConfig  `json:"config"`
	Thread  stateThread  `json:"thread"`
}

type stateAccount struct {
	RateLimits []stateRateLimit `json:"rate_limits"`
	Workspace  *struct {
		Headline string `json:"headline"`
	} `json:"workspace"`
}

type stateRateLimit struct {
	LimitID        string           `json:"limit_id"`
	LimitName      *string          `json:"limit_name"`
	PrimaryLimit   *stateRateWindow `json:"primary_limit"`
	SecondaryLimit *stateRateWindow `json:"secondary_limit"`
}

type stateRateWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes *int64  `json:"window_minutes"`
	ResetsAt      *int64  `json:"resets_at"`
}

type stateApp struct {
	CLIVersion  string `json:"cli_version"`
	DisplayMode string `json:"display_mode"`
}

type stateConfig struct {
	StatuslineItems []string `json:"statusline_items"`
	Profile         *string  `json:"profile"`
}

type stateThread struct {
	ID          string            `json:"id"`
	Name        *string           `json:"name"`
	Agent       stateAgent        `json:"agent"`
	Model       stateModel        `json:"model"`
	Workspace   stateWorkspace    `json:"workspace"`
	Usage       stateUsage        `json:"usage"`
	Approval    *stateApproval    `json:"approval"`
	Permissions *statePermissions `json:"permissions"`
}

type stateWorkspace struct {
	CWD string `json:"cwd"`
}

type stateAgent struct {
	State string `json:"state"`
}

type stateModel struct {
	DisplayName            string  `json:"display_name"`
	ID                     *string `json:"id"`
	Provider               string  `json:"provider"`
	ReasoningLevel         *string `json:"reasoning_level"`
	ServiceTier            *string `json:"service_tier"`
	ServiceTierDisplayName *string `json:"service_tier_display_name"`
}

type stateApproval struct {
	Policy   string `json:"policy"`
	Reviewer string `json:"reviewer"`
}

type statePermissions struct {
	DisplayName string  `json:"display_name"`
	ProfileID   *string `json:"profile_id"`
	Type        string  `json:"type"`
}

type stateUsage struct {
	Context stateContext `json:"context"`
	Total   *stateCounts `json:"total"`
	Cost    *stateCost   `json:"cost"`
}

type stateContext struct {
	ContextWindowSize *int64   `json:"context_window_size"`
	UsedTokens        *int64   `json:"used_tokens"`
	UsedPercentage    *float64 `json:"used_percentage"`
}

type stateCounts struct {
	TotalInputTokens      int64 `json:"total_input_tokens"`
	CacheReadInputTokens  int64 `json:"cache_read_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OtherInputTokens      int64 `json:"other_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
}

type stateCost struct {
	TotalCostUSD *float64 `json:"total_cost_usd"`
	TotalCredits *float64 `json:"total_credits"`
}

func loadGit(cwd, cacheDir string) render.Git {
	root, native := gitstats.Locate(cwd)
	if root == "" {
		return render.Git{}
	}
	st := gitstats.Load(cacheDir, root, native, false)
	return render.Git{
		Branch: st.Branch,
		Dirty:  st.Dirty,
		Ahead:  st.Ahead,
		Behind: st.Behind,
		Add:    st.Add,
		Del:    st.Del,
	}
}

func loadMCP(cwd, cacheDir string) int {
	dir := strings.TrimSpace(cwd)
	if dir == "" {
		dir = render.HomeDir()
	}
	if dir == "" {
		return 0
	}
	enabled, _ := mcpcfg.CountCachedBudget(cacheDir, "codex", dir, budget.Allow)
	return enabled
}

func loadBilling(provider, cacheDir string) render.Billing {
	if billing.Disabled() {
		return render.Billing{}
	}
	src, ok := billing.PickCodexSource(provider)
	if !ok {
		return render.Billing{}
	}
	st := billing.LoadSource(cacheDir, "codex", src)
	return render.Billing{
		Label: render.OneLine(st.Label),
		Text:  render.OneLine(st.Amount),
		Stale: st.Stale,
	}
}

func accountSegment(state statuslineState, title string, hasBilling bool, billingLabel string) string {
	if a := render.OneLine(os.Getenv("HAIKIT_ACCOUNT")); a != "" {
		return render.TruncHead(a, 40)
	}
	if state.Account.Workspace != nil {
		if h := render.OneLine(state.Account.Workspace.Headline); h != "" && !strings.EqualFold(h, title) {
			return render.TruncHead(h, 40)
		}
	}
	profile := ""
	if state.Config.Profile != nil {
		profile = render.OneLine(*state.Config.Profile)
	}
	provider := render.OneLine(state.Thread.Model.Provider)
	var label string
	switch {
	case profile != "" && provider != "" && !strings.EqualFold(profile, provider):
		label = profile + "(" + provider + ")"
	case profile != "":
		label = profile
	case provider != "":
		label = provider
	}
	// When the billing segment already names this exact provider (for example
	// "DeepSeek ¥10.26"), drop the redundant bare provider tag.
	if hasBilling && billingLabel != "" && strings.EqualFold(label, billingLabel) {
		return ""
	}
	return render.TruncHead(label, 30)
}

func billingSegment(b render.Billing) string {
	if b.Text == "" {
		return ""
	}
	seg := b.Text
	if b.Stale {
		seg += "?"
	}
	if b.Label != "" {
		seg = b.Label + " " + seg
	}
	return seg
}

func threadTitle(state statuslineState) string {
	if state.Thread.Name != nil {
		if s := render.OneLine(*state.Thread.Name); s != "" {
			return s
		}
	}
	if state.Account.Workspace != nil {
		return render.OneLine(state.Account.Workspace.Headline)
	}
	return ""
}

func sameProject(title, path string) bool {
	title = strings.ToLower(strings.TrimSpace(title))
	base := strings.ToLower(render.BaseName(path))
	return title != "" && title == base
}

func gitSegment(git render.Git) string {
	branch := render.OneLine(git.Branch)
	if branch == "" {
		return ""
	}
	seg := " " + branch
	var items []string
	if git.Dirty > 0 {
		items = append(items, "*"+strconv.Itoa(git.Dirty))
	}
	switch {
	case git.Ahead > 0 && git.Behind > 0:
		items = append(items, fmt.Sprintf("^%dv%d", git.Ahead, git.Behind))
	case git.Ahead > 0:
		items = append(items, "^"+strconv.Itoa(git.Ahead))
	case git.Behind > 0:
		items = append(items, "v"+strconv.Itoa(git.Behind))
	}
	switch {
	case git.Add != 0 && git.Del != 0:
		items = append(items, fmt.Sprintf("+%d/-%d", git.Add, git.Del))
	case git.Add != 0:
		items = append(items, "+"+strconv.Itoa(git.Add))
	case git.Del != 0:
		items = append(items, "-"+strconv.Itoa(git.Del))
	}
	if len(items) > 0 {
		seg += " " + strings.Join(items, "/")
	}
	return seg
}

func clampPercent(pct int) int {
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func contextSegment(ctx stateContext) string {
	if ctx.UsedPercentage != nil && !math.IsNaN(*ctx.UsedPercentage) && !math.IsInf(*ctx.UsedPercentage, 0) {
		pct := clampPercent(int(math.Round(*ctx.UsedPercentage)))
		if ctx.UsedTokens != nil && *ctx.UsedTokens >= 0 {
			return fmt.Sprintf("%s(%d%%)", render.FmtTokens(*ctx.UsedTokens), pct)
		}
		return fmt.Sprintf("%d%%", pct)
	}
	if ctx.UsedTokens != nil && *ctx.UsedTokens >= 0 && ctx.ContextWindowSize != nil && *ctx.ContextWindowSize > 0 {
		pct := clampPercent(int(math.Round(float64(*ctx.UsedTokens) * 100 / float64(*ctx.ContextWindowSize))))
		return fmt.Sprintf("%s(%d%%)", render.FmtTokens(*ctx.UsedTokens), pct)
	}
	return ""
}

func statuslineModelSegment(model stateModel, contextSize *int64) string {
	name := render.OneLine(model.DisplayName)
	if name == "" && model.ID != nil {
		name = render.OneLine(*model.ID)
	}
	if name == "" {
		return ""
	}
	var ctxSize int64
	if contextSize != nil && *contextSize > 0 {
		ctxSize = *contextSize
	}
	effort := ""
	if model.ReasoningLevel != nil {
		effort = strings.ToLower(render.OneLine(*model.ReasoningLevel))
	}
	fast := model.ServiceTier != nil && strings.EqualFold(strings.TrimSpace(*model.ServiceTier), "fast")

	// Reuse the shared model normalizer so annotations like [1m] or (High) are
	// deduplicated identically to the native status bar.
	normalized := render.Normalize(&agent.Fields{
		Model:   name,
		CtxSize: ctxSize,
		Effort:  effort,
		Fast:    fast,
	}, "codex")
	seg := render.ModelSeg(normalized)
	return render.TruncHead(seg, 48)
}

func usageSegment(counts *stateCounts, cost *stateCost) string {
	var parts []string
	if counts != nil {
		in, out := counts.TotalInputTokens, counts.OutputTokens
		cacheRead, cacheWrite := counts.CacheReadInputTokens, counts.CacheWriteInputTokens
		if in > 0 || out > 0 || cacheRead > 0 || cacheWrite > 0 {
			if in < 0 {
				in = 0
			}
			if out < 0 {
				out = 0
			}
			tok := "In:" + render.FmtTokens(in) + " Out:" + render.FmtTokens(out)
			if cacheRead > 0 {
				tok += " Cache:" + render.FmtTokens(cacheRead)
			}
			if cacheWrite > 0 {
				tok += " CacheWrite:" + render.FmtTokens(cacheWrite)
			}
			parts = append(parts, tok)
		}
	}
	if cost != nil && cost.TotalCostUSD != nil &&
		!math.IsNaN(*cost.TotalCostUSD) && !math.IsInf(*cost.TotalCostUSD, 0) && *cost.TotalCostUSD > 0 {
		if cn := fmt.Sprintf("%.2f", *cost.TotalCostUSD); cn != "0.00" {
			parts = append(parts, "$"+cn)
		}
	}
	return strings.Join(parts, " ")
}

func rateLimitSegment(limits []stateRateLimit) string {
	pick := func(wantCodex bool) string {
		for _, limit := range limits {
			if wantCodex && limit.LimitID != "codex" {
				continue
			}
			w1 := formatRateWindow(limit.PrimaryLimit, false)
			w2 := formatRateWindow(limit.SecondaryLimit, true)
			switch {
			case w1 != "" && w2 != "":
				return w1 + "/" + w2
			case w1 != "":
				return w1
			case w2 != "":
				return rateWindowLabel(limit.SecondaryLimit.WindowMinutes) + " " + w2
			}
		}
		return ""
	}
	if s := pick(true); s != "" {
		return s
	}
	return pick(false)
}

func formatRateWindow(w *stateRateWindow, isSecondary bool) string {
	pct, ok := validPercent(w)
	if !ok {
		return ""
	}
	seg := fmt.Sprintf("%d%%", pct)
	if w.ResetsAt != nil && *w.ResetsAt > 0 {
		layout := "15:04"
		if isSecondary || (w.WindowMinutes != nil && *w.WindowMinutes >= 24*60) {
			layout = "02 15:04"
		}
		seg += "(" + localtime.Format(time.Unix(*w.ResetsAt, 0), layout) + ")"
	}
	return seg
}

func validPercent(w *stateRateWindow) (int, bool) {
	if w == nil || math.IsNaN(w.UsedPercent) || math.IsInf(w.UsedPercent, 0) {
		return 0, false
	}
	return clampPercent(int(math.Round(w.UsedPercent))), true
}

func rateWindowLabel(minutes *int64) string {
	if minutes == nil || *minutes <= 0 {
		return "limit"
	}
	switch {
	case *minutes == 300:
		return "5h"
	case *minutes == 7*24*60:
		return "7d"
	case *minutes >= 24*60 && *minutes%(24*60) == 0:
		return fmt.Sprintf("%dd", *minutes/(24*60))
	case *minutes >= 60 && *minutes%60 == 0:
		return fmt.Sprintf("%dh", *minutes/60)
	default:
		return fmt.Sprintf("%dm", *minutes)
	}
}

func node(kind string, props map[string]any, children []any) map[string]any {
	if children == nil {
		children = []any{}
	}
	return map[string]any{
		"type":     kind,
		"props":    props,
		"children": children,
	}
}
