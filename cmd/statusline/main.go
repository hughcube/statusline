// Command statusline is the single entry point for the agent status bar and
// terminal title.
//
// Usage:
//
//	statusline bar   [--agent codebuddy|antigravity|opencode|claude|generic|auto] [--width N] [--format text|json] [--mcp] [--observe[=off]] [--debug]
//	statusline title [--agent ...] [--debug]
//	statusline mcp   [--debug]
//	statusline init  <opencode|claude|codebuddy|antigravity|all> [--dry-run] [--uninstall] [--keep-sidebar] [--bin PATH] [--package SPEC] [--mcp[=false]] [--observe[=false]]
//	statusline --version
//
// bar and title read the host payload from stdin; mcp serves the experimental
// Codex extension statusline protocol over stdin/stdout.
//
// Debugging: build with "-tags diag" to get a binary that also writes every
// frame to <cache>/statusline/diag/. See AGENTS.md for the full procedure.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/hughcube/statusline/internal/agent"
	"github.com/hughcube/statusline/internal/app"
	"github.com/hughcube/statusline/internal/billing"
	"github.com/hughcube/statusline/internal/budget"
	"github.com/hughcube/statusline/internal/codexstatusline"
	"github.com/hughcube/statusline/internal/diag"
	"github.com/hughcube/statusline/internal/gitstats"
	"github.com/hughcube/statusline/internal/setup"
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
	case "mcp":
		os.Exit(runMCP(os.Args[2:]))
	case "init", "setup":
		os.Exit(runInit(os.Args[2:]))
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
		"  statusline mcp   [--debug]  (experimental Codex MCP statusline provider)\n"+
		"  statusline init  <opencode|claude|codebuddy|antigravity|all> [--dry-run] [--uninstall] [--keep-sidebar] [--bin PATH] [--package SPEC] [--mcp[=false]] [--observe[=false]]\n"+
		"  statusline --version\n\n"+
		"agent: auto(default) | codebuddy | antigravity | opencode | claude | generic\n"+
		"init targets: opencode (oc) | claude (cc) | codebuddy (cb) | antigravity (agy) | all\n"+
		"payload is read from stdin for bar/title.\n")
}

func runInit(args []string) int {
	// Separate flags from positional targets so flags after the target (for
	// example "init --bin /custom claude --dry-run") are never silently swallowed
	// by flag.FlagSet stopping at the first non-flag argument.
	flagArgs, positionals := splitInitArgs(args)

	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "preview configuration changes without writing files")
	uninstall := fs.Bool("uninstall", false, "remove statusline from the target agent config")
	keepSidebar := fs.Bool("keep-sidebar", false, "(opencode) keep session.sidebar unchanged")
	binCmd := fs.String("bin", setup.DefaultBinCommand, "statusline command path written to hook configs")
	pkgSpec := fs.String("package", setup.DefaultOpenCodePackage, "(opencode) npm package spec written to cli.json")
	var mcpOpt, obsOpt optBoolFlag
	fs.Var(&mcpOpt, "mcp", "override --mcp flag in generated hook command (use --mcp=true|false)")
	fs.Var(&obsOpt, "observe", "override --observe flag in generated hook command (use --observe=true|false)")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "Usage: statusline init <opencode|claude|codebuddy|antigravity|all> [flags]\n\n"+
			"Configure one or all detected AI CLIs to use statusline.\n"+
			"OpenCode installs @hughcube/statusline via ~/.config/opencode/cli.json and hides the sidebar.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(flagArgs); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	positionals = append(positionals, fs.Args()...)
	if len(positionals) == 0 {
		fs.Usage()
		return 2
	}
	if len(positionals) > 1 {
		fmt.Fprintf(os.Stderr, "statusline init: unexpected arguments: %s (hint: use --flag=value for boolean overrides)\n", strings.Join(positionals[1:], " "))
		return 2
	}
	target := positionals[0]

	results, err := setup.Run(target, setup.Options{
		BinCommand:  *binCmd,
		PackageSpec: *pkgSpec,
		DryRun:      *dryRun,
		Uninstall:   *uninstall,
		KeepSidebar: *keepSidebar,
		MCP:         mcpOpt.ptr,
		Observe:     obsOpt.ptr,
	})
	for _, r := range results {
		prefix := ""
		if *dryRun && r.Action != "unchanged" && r.Action != "skipped" {
			prefix = "[dry-run] "
		}
		fmt.Printf("%s%-12s %-10s %s", prefix, r.Agent, r.Action, r.ConfigPath)
		if r.BackupPath != "" {
			fmt.Printf(" (backup: %s)", r.BackupPath)
		}
		fmt.Println()
		if *dryRun && r.Preview != "" && r.Action != "unchanged" && r.Action != "skipped" {
			fmt.Println(r.Preview)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "statusline init: %v\n", err)
		return 1
	}
	return 0
}

func splitInitArgs(args []string) (flagArgs, positionals []string) {
	takesValue := func(a string) bool {
		switch a {
		case "-bin", "--bin", "-package", "--package":
			return true
		}
		return false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flagArgs = append(flagArgs, a)
			if takesValue(a) && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		positionals = append(positionals, a)
	}
	return flagArgs, positionals
}

// optBoolFlag records whether a boolean override was explicitly passed.
type optBoolFlag struct {
	ptr *bool
}

func (f *optBoolFlag) String() string {
	if f.ptr == nil {
		return "auto"
	}
	if *f.ptr {
		return "true"
	}
	return "false"
}

func (f *optBoolFlag) Set(v string) error {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "1", "true", "yes", "on":
		b := true
		f.ptr = &b
		return nil
	case "0", "false", "no", "off":
		b := false
		f.ptr = &b
		return nil
	default:
		return fmt.Errorf("invalid boolean value %q", v)
	}
}

func (f *optBoolFlag) IsBoolFlag() bool { return true }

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
		costUSD := res.Fields.CostUSD
		if math.IsNaN(costUSD) || math.IsInf(costUSD, 0) {
			costUSD = 0
		}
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
				CostUSD:      costUSD,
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

func runMCP(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	debug := fs.Bool("debug", false, "log MCP lifecycle details to stderr")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "Usage: statusline mcp [--debug]\n\n"+
			"Run the experimental Codex extension statusline provider over MCP stdio.\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	if *debug {
		fmt.Fprintf(os.Stderr, "statusline mcp: provider=%s resource=%s version=%s\n",
			codexstatusline.ToolName, codexstatusline.ResourceURI, versionString())
	}
	if err := codexstatusline.Serve(os.Stdin, os.Stdout, app.CacheDir(), versionString()); err != nil {
		fmt.Fprintf(os.Stderr, "statusline mcp: %v\n", err)
		return 1
	}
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
