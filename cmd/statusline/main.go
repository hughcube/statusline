// Command statusline is the single entry point for the agent status bar and
// terminal title.
//
// Usage:
//
//	statusline bar   [--agent codebuddy|antigravity|opencode|claude|generic|auto] [--width N] [--format text|json] [--mcp] [--observe[=off]] [--debug]
//	statusline title [--agent ...] [--debug]
//	statusline --version
//
// Both subcommands read the host payload from stdin.
//
// Debugging: build with "-tags diag" to get a binary that also writes every
// frame to <cache>/statusline/diag/. See AGENTS.md for the full procedure.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hughcube/statusline/internal/agent"
	"github.com/hughcube/statusline/internal/app"
	"github.com/hughcube/statusline/internal/billing"
	"github.com/hughcube/statusline/internal/budget"
	"github.com/hughcube/statusline/internal/diag"
	"github.com/hughcube/statusline/internal/gitstats"
)

// version is injected at build time: -ldflags "-X main.version=1.2.3"
var version = "dev"

func main() {
	defer func() {
		if r := recover(); r != nil {
			// In case of unexpected panic, exit cleanly with 0 so the host
			// statusline runner never marks it as a failure or kills the hook.
			os.Exit(0)
		}
	}()
	diag.SetVersion(version)
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "bar":
		os.Exit(runBar(os.Args[2:]))
	case "title":
		os.Exit(runTitle(os.Args[2:]))
	case "__gitcache":
		if len(os.Args) < 4 {
			os.Exit(2)
		}
		gitstats.CacheWorker(os.Args[2], os.Args[3])
		return
	case "__billingcache":
		if len(os.Args) < 4 {
			os.Exit(2)
		}
		billing.CacheWorker(os.Args[2], os.Args[3])
		return
	case "--version", "-v", "version":
		fmt.Println(versionString())
		return
	case "--help", "-h", "help":
		usage()
		return
	}
	usage()
	os.Exit(2)
}

// versionString marks diagnostic builds so the deployed binary is never
// ambiguous during a debugging session.
func versionString() string {
	if diag.Enabled() {
		return version + "+diag"
	}
	return version
}

func usage() {
	fmt.Fprint(os.Stderr, "statusline — agent status bar / terminal title\n\n"+
		"  statusline bar   [--agent NAME] [--width N] [--format text|json] [--mcp] [--observe[=off]] [--debug]\n"+
		"  statusline title [--agent NAME] [--debug]\n"+
		"  statusline --version\n\n"+
		"agent: auto(default) | codebuddy | antigravity | opencode | claude | generic\n"+
		"payload is read from stdin.\n")
}

type barJSON struct {
	Agent    string       `json:"agent"`
	Width    int          `json:"width"`
	WidthSrc string       `json:"width_src"`
	Line1    barLine1JSON `json:"line1"`
	Line2    string       `json:"line2"`
	Meta     barMetaJSON  `json:"meta"`
}

type barLine1JSON struct {
	Left  string `json:"left"`
	Right string `json:"right"`
}

type barMetaJSON struct {
	UsedPct      int     `json:"used_pct"`
	CostUSD      float64 `json:"cost_usd"`
	MCPEnabled   int     `json:"mcp_enabled"`
	GitBranch    string  `json:"git_branch,omitempty"`
	GitDirty     int     `json:"git_dirty,omitempty"`
	BillingStale bool    `json:"billing_stale,omitempty"`
}

func formatBarOutput(res app.BarResult, format string) (string, error) {
	switch format {
	case "", "text":
		return res.Output, nil
	case "json":
		doc := barJSON{
			Agent:    res.Agent,
			Width:    res.ProbeW,
			WidthSrc: string(res.WidthFrom),
			Line1: barLine1JSON{
				Left:  res.Layout.Line1Left,
				Right: res.Layout.Line1Right,
			},
			Line2: res.Layout.Line2,
			Meta: barMetaJSON{
				UsedPct:      res.Layout.UsedPct,
				CostUSD:      res.Fields.CostUSD,
				MCPEnabled:   res.Fields.MCPEnabled,
				GitBranch:    res.Git.Branch,
				GitDirty:     res.Git.Dirty,
				BillingStale: res.Billing.Stale,
			},
		}
		b, err := json.Marshal(doc)
		if err != nil {
			return "", err
		}
		return string(b), nil
	default:
		return "", fmt.Errorf("invalid --format %q (want text or json)", format)
	}
}

func runBar(args []string) int {
	fs := flag.NewFlagSet("bar", flag.ContinueOnError)
	name := fs.String("agent", "auto", "agent name or auto")
	width := fs.Int("width", 0, "override the terminal width (debugging)")
	format := fs.String("format", "text", "output format: text or json")
	mcp := fs.Bool("mcp", false, "show the number of enabled MCP servers")
	var observeSpec observeFlag
	fs.Var(&observeSpec, "observe", "publish observation records for this agent (no value needed)")
	verbose := fs.Bool("debug", false, "dump the parsed payload to stderr")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fmtMode := strings.ToLower(strings.TrimSpace(*format))
	if fmtMode != "" && fmtMode != "text" && fmtMode != "json" {
		fmt.Fprintf(os.Stderr, "invalid --format %q (want text or json)\n", *format)
		return 2
	}
	// The clock starts before the payload is read: the host times the whole
	// process, so a slow stdin belongs to this frame instead of being invisible
	// to every budget decision that follows.
	budget.Frame()
	raw := readPayload(os.Stdin, budget.ReadDeadline(500*time.Millisecond))
	start := time.Now()
	// Empty means "no flag given", so the decision stays with STATUSLINE_OBSERVE;
	// any value is this frame's decision, which is what makes --observe=off work.
	spec := string(observeSpec)
	res := app.BarWithOptions(raw, *name, app.BarOptions{
		WidthOverride: *width,
		MCPEnabled:    *mcp,
		// main already started the clock, so the frame must not restart it.
		ContinueBudget: true,
		Observe:        spec,
	})
	if *verbose {
		dumpDebug(res.Agent, res.ProbeW, string(res.WidthFrom), res.Fields, res.Git, res.Billing)
	}
	out, err := formatBarOutput(res, fmtMode)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var billDiag any
	if res.Billing.Provider != "" {
		billDiag = res.Billing
	}
	diag.Capture(diag.Info{
		Kind:       "bar",
		Agent:      res.Agent,
		Session:    sessionOf(res.Fields),
		Width:      res.ProbeW,
		WidthSrc:   string(res.WidthFrom),
		DurationMS: time.Since(start).Milliseconds(),
		Payload:    raw,
		Output:     out,
		Extra:      res.Git,
		Billing:    billDiag,
		Stage:      res.Stage,
	})
	fmt.Println(out)
	return 0
}

func runTitle(args []string) int {
	fs := flag.NewFlagSet("title", flag.ContinueOnError)
	name := fs.String("agent", "auto", "agent name or auto")
	verbose := fs.Bool("debug", false, "dump the parsed payload to stderr")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	budget.Frame()
	raw := readPayload(os.Stdin, budget.ReadDeadline(500*time.Millisecond))
	start := time.Now()
	out, resolved, fields := app.Title(raw, *name)
	if *verbose {
		dumpDebug(resolved, 0, "", fields, nil, nil)
	}
	diag.Capture(diag.Info{
		Kind:       "title",
		Agent:      resolved,
		Session:    sessionOf(fields),
		DurationMS: time.Since(start).Milliseconds(),
		Payload:    raw,
		Output:     out,
	})
	fmt.Println(out)
	return 0
}

func dumpDebug(agentName string, probeW int, src string, f any, g any, bill any) {
	b, _ := json.MarshalIndent(map[string]any{
		"agent":     agentName,
		"probe_w":   probeW,
		"width_src": src,
		"fields":    f,
		"git":       g,
		"billing":   bill,
	}, "", "  ")
	fmt.Fprintln(os.Stderr, string(b))
}

// sessionOf picks the most specific session identifier available, so captured
// frames from different windows never overwrite each other.
func sessionOf(f *agent.Fields) string {
	if f == nil {
		return ""
	}
	if f.SessionID != "" {
		return f.SessionID
	}
	return f.Session
}

// observeFlag accepts the bare form (--observe) and an optional value. A bool
// flag would accept the bare form too, but not --observe=off, which is how one
// frame overrides a launcher's STATUSLINE_OBSERVE without touching its command.
type observeFlag string

func (o *observeFlag) String() string { return string(*o) }

// Set never leaves the flag empty, so "present" and "non-empty" are the same
// question: a bare --observe arrives as "true", and --observe= (empty or blank)
// means the same, because a flag someone typed on purpose should not fall back
// to the environment. Only an absent flag stays empty and defers to it.
func (o *observeFlag) Set(v string) error {
	if strings.TrimSpace(v) == "" {
		*o = observeFlag("true")
		return nil
	}
	*o = observeFlag(v)
	return nil
}

// IsBoolFlag is what lets `--observe` stand alone on the command line.
func (o *observeFlag) IsBoolFlag() bool { return true }
