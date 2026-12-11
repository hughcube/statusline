// Package codexstatusline renders Codex's experimental MCP status-line
// provider. Codex supplies a StatuslineState snapshot with every resource
// read; this package turns that snapshot into a small JSON UI tree with the
// same two logical rows as the native statusline bar.
package codexstatusline

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hughcube/statusline/internal/budget"
	"github.com/hughcube/statusline/internal/gitstats"
	"github.com/hughcube/statusline/internal/localtime"
	"github.com/hughcube/statusline/internal/render"
)

const (
	// ResourceURI is the MCP resource advertised by the statusline tool.
	ResourceURI = "ui://statusline/current"
	// ToolName is the provider tool saved in tui.status_line_provider.
	ToolName = "statusline"
)

// BuildTree renders one injected Codex statusline state as a UI Tree payload.
// cacheDir is only used for the asynchronous git cache. The result is the JSON
// document Codex expects from a statusline MCP resource read.
func BuildTree(stateJSON []byte, cacheDir string) ([]byte, error) {
	var state statuslineState
	if err := json.Unmarshal(stateJSON, &state); err != nil {
		return nil, fmt.Errorf("decode Codex statusline state: %w", err)
	}

	// Unlike bar, this provider is a long-lived process. Start a fresh frame
	// budget for each resource read so git refresh locks and worker spawning use
	// this refresh's clock instead of the server's startup time.
	budget.Frame()
	git := loadGit(state.Thread.Workspace.CWD, cacheDir)
	line1Left, line1Right := firstLine(state, git)
	line2Left, line2Right := secondLine(state)

	tree := node("col", map[string]any{"gap": 0}, []any{
		statusRow(line1Left, line1Right),
		statusRow(line2Left, line2Right),
	})
	return json.Marshal(tree)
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
	ContextWindowSize *int64 `json:"context_window_size"`
	UsedTokens        *int64 `json:"used_tokens"`
	UsedPercentage    *int64 `json:"used_percentage"`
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

func firstLine(state statuslineState, git render.Git) (left, right string) {
	path := render.OneLine(render.DisplayPath(state.Thread.Workspace.CWD, render.HomeDir()))
	left = path + gitSegment(git)
	if title := threadTitle(state); title != "" && !sameProject(title, path) {
		left = join(left, "· "+title)
	}

	right = titleWord(state.Thread.Agent.State)
	if state.Thread.Permissions != nil {
		if d := render.OneLine(state.Thread.Permissions.DisplayName); d != "" {
			right = join(right, d)
		}
	}
	if ctx := contextSegment(state.Thread.Usage.Context); ctx != "" {
		right = join(right, ctx)
	}
	return left, right
}

func secondLine(state statuslineState) (left, right string) {
	left = modelSegment(state.Thread.Model)

	var usage []string
	if u := countsSegment(state.Thread.Usage.Total); u != "" {
		usage = append(usage, u)
	}
	if c := costSegment(state.Thread.Usage.Cost); c != "" {
		usage = append(usage, c)
	}
	left = join(left, strings.Join(usage, " "))

	right = rateLimitSegment(state.Account.RateLimits)
	if mode := render.OneLine(state.App.DisplayMode); mode != "" && mode != "standard" {
		right = join(right, mode)
	}
	right = join(right, identitySegment(state.Config.Profile, state.Thread.Model.Provider))
	if v := render.OneLine(state.App.CLIVersion); v != "" {
		right = join(right, "v"+v)
	}
	return left, right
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
	if git.Branch == "" {
		return ""
	}
	seg := " " + git.Branch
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

func contextSegment(ctx stateContext) string {
	if ctx.UsedPercentage != nil {
		used := ""
		if ctx.UsedTokens != nil {
			used = formatCount(*ctx.UsedTokens)
			if ctx.ContextWindowSize != nil && *ctx.ContextWindowSize > 0 {
				used += "/" + formatCount(*ctx.ContextWindowSize)
			}
			used += " "
		}
		return fmt.Sprintf("%s%d%% used", used, *ctx.UsedPercentage)
	}
	if ctx.UsedTokens != nil && ctx.ContextWindowSize != nil && *ctx.ContextWindowSize > 0 {
		pct := int(math.Round(float64(*ctx.UsedTokens) * 100 / float64(*ctx.ContextWindowSize)))
		return fmt.Sprintf("%s/%s %d%% used", formatCount(*ctx.UsedTokens), formatCount(*ctx.ContextWindowSize), pct)
	}
	return ""
}

func modelSegment(model stateModel) string {
	effort := ""
	if model.ReasoningLevel != nil {
		effort = strings.ToLower(strings.TrimSpace(*model.ReasoningLevel))
	}
	fast := model.ServiceTier != nil && strings.EqualFold(*model.ServiceTier, "fast")

	name := strings.TrimSpace(model.DisplayName)
	if name == "" && model.ID != nil {
		name = *model.ID
	}
	if name == "" {
		return ""
	}
	segs := []string{name}
	if effort != "" {
		segs = append(segs, effort)
	}
	if model.ServiceTierDisplayName != nil {
		if d := render.OneLine(*model.ServiceTierDisplayName); d != "" &&
			!strings.EqualFold(d, effort) {
			segs = append(segs, d)
		}
	} else if fast {
		segs = append(segs, "fast")
	}
	return strings.Join(segs, " ")
}

func countsSegment(counts *stateCounts) string {
	if counts == nil {
		return ""
	}
	if counts.TotalInputTokens == 0 && counts.OutputTokens == 0 &&
		counts.CacheReadInputTokens == 0 && counts.CacheWriteInputTokens == 0 {
		return ""
	}
	parts := []string{
		"In:" + formatCount(counts.TotalInputTokens),
		"Out:" + formatCount(counts.OutputTokens),
	}
	if counts.CacheReadInputTokens > 0 {
		parts = append(parts, "Cache:"+formatCount(counts.CacheReadInputTokens))
	}
	if counts.CacheWriteInputTokens > 0 {
		parts = append(parts, "CacheWrite:"+formatCount(counts.CacheWriteInputTokens))
	}
	return strings.Join(parts, " ")
}

func costSegment(cost *stateCost) string {
	if cost == nil {
		return ""
	}
	if cost.TotalCostUSD != nil && *cost.TotalCostUSD > 0 {
		if value := fmt.Sprintf("%.2f", *cost.TotalCostUSD); value != "0.00" {
			return "$" + value
		}
	}
	if cost.TotalCredits != nil && *cost.TotalCredits > 0 {
		return formatCount(int64(math.Round(*cost.TotalCredits))) + " credits"
	}
	return ""
}

func rateLimitSegment(limits []stateRateLimit) string {
	for _, limit := range limits {
		if limit.LimitID != "codex" {
			continue
		}
		var windows []string
		if w := rateWindowSegment(limit.PrimaryLimit); w != "" {
			windows = append(windows, w)
		}
		if w := rateWindowSegment(limit.SecondaryLimit); w != "" {
			windows = append(windows, w)
		}
		if len(windows) > 0 {
			return strings.Join(windows, "/")
		}
	}
	return ""
}

func rateWindowSegment(window *stateRateWindow) string {
	if window == nil {
		return ""
	}
	label := rateWindowLabel(window.WindowMinutes)
	used := int(math.Round(window.UsedPercent))
	seg := fmt.Sprintf("%s %d%%", label, used)
	if window.ResetsAt != nil {
		reset := time.Unix(*window.ResetsAt, 0)
		layout := "15:04"
		if window.WindowMinutes != nil && *window.WindowMinutes >= 24*60 {
			layout = "02 15:04"
		}
		seg += " (" + localtime.Format(reset, layout) + ")"
	}
	return strings.TrimSpace(seg)
}

func rateWindowLabel(minutes *int64) string {
	if minutes == nil {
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

func identitySegment(profile *string, provider string) string {
	p := ""
	if profile != nil {
		p = render.OneLine(*profile)
	}
	provider = render.OneLine(provider)
	switch {
	case p != "" && provider != "" && !strings.EqualFold(p, provider):
		return "profile:" + p + " provider:" + provider
	case provider != "":
		return "provider:" + provider
	case p != "":
		return "profile:" + p
	default:
		return ""
	}
}

func titleWord(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func formatCount(n int64) string {
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fK", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
}

func join(base, extra string) string {
	switch {
	case base == "":
		return extra
	case extra == "":
		return base
	default:
		return base + " · " + extra
	}
}

func statusRow(left, right string) map[string]any {
	children := make([]any, 0, 2)
	if left != "" {
		children = append(children, left)
	}
	if right != "" {
		children = append(children, right)
	}
	return node("row", map[string]any{
		"gap":     1,
		"rowGap":  0,
		"justify": "between",
	}, children)
}

func node(kind string, props map[string]any, children []any) map[string]any {
	return map[string]any{
		"type":     kind,
		"props":    props,
		"children": children,
	}
}
