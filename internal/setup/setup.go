// Package setup configures host AI CLIs to use statusline via explicit
// user-invoked subcommands ("statusline init <agent>").
//
// Rendering commands ("bar" and "title") never import or call this package:
// host configuration is only ever touched when the user asks for it explicitly.
package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	DefaultBinCommand      = "~/.agents/statusline"
	DefaultOpenCodePackage = "@hughcube/statusline"
	openCodeCLISchema      = "https://opencode.ai/v2/cli.json"
)

// Options controls how init/uninstall updates a host configuration file.
type Options struct {
	HomeDir       string
	XDGConfigHome string
	BinCommand    string
	PackageSpec   string
	DryRun        bool
	Uninstall     bool
	KeepSidebar   bool
	// Optional overrides for hook flags; nil selects each agent's recommended default.
	MCP     *bool
	Observe *bool
}

// Result reports what one agent target did (or would do under DryRun).
type Result struct {
	Agent      string
	ConfigPath string
	BackupPath string
	Action     string // "created", "updated", "removed", "unchanged", "skipped"
	Preview    string
}

// SupportedAgents lists the concrete agents supported by init in display order.
var SupportedAgents = []string{"codebuddy", "antigravity", "claude", "opencode"}

// NormalizeTarget maps short aliases to canonical agent names or "all".
func NormalizeTarget(name string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "all":
		return "all", nil
	case "codebuddy", "cb":
		return "codebuddy", nil
	case "antigravity", "agy", "gemini":
		return "antigravity", nil
	case "claude", "cc":
		return "claude", nil
	case "opencode", "oc":
		return "opencode", nil
	default:
		return "", fmt.Errorf("unsupported agent %q (want opencode, claude, codebuddy, antigravity, or all)", name)
	}
}

// Run configures (or uninstalls) one agent, or every detected agent when target is "all".
func Run(target string, opts Options) ([]Result, error) {
	canon, err := NormalizeTarget(target)
	if err != nil {
		return nil, err
	}
	opts = fillDefaults(opts)
	if opts.HomeDir == "" {
		return nil, errors.New("cannot resolve home directory (HOME / USERPROFILE empty)")
	}

	if canon != "all" {
		res, err := applyOne(canon, opts)
		if err != nil {
			return nil, err
		}
		return []Result{res}, nil
	}

	var results []Result
	for _, agent := range SupportedAgents {
		cfgPath := ConfigPath(agent, opts.HomeDir, opts.XDGConfigHome)
		if !dirExists(filepath.Dir(cfgPath)) {
			results = append(results, Result{
				Agent:      agent,
				ConfigPath: cfgPath,
				Action:     "skipped",
			})
			continue
		}
		res, err := applyOne(agent, opts)
		if err != nil {
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

// ConfigPath returns the host settings path for one agent.
func ConfigPath(agent, home, xdgConfigHome string) string {
	switch agent {
	case "codebuddy":
		return filepath.Join(home, ".codebuddy", "settings.json")
	case "antigravity":
		return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	case "claude":
		return filepath.Join(home, ".claude", "settings.json")
	case "opencode":
		if strings.TrimSpace(xdgConfigHome) != "" {
			return filepath.Join(xdgConfigHome, "opencode", "cli.json")
		}
		return filepath.Join(home, ".config", "opencode", "cli.json")
	default:
		return ""
	}
}

func fillDefaults(opts Options) Options {
	if strings.TrimSpace(opts.HomeDir) == "" {
		if h := os.Getenv("USERPROFILE"); h != "" {
			opts.HomeDir = h
		} else {
			opts.HomeDir = os.Getenv("HOME")
		}
	}
	if strings.TrimSpace(opts.XDGConfigHome) == "" {
		opts.XDGConfigHome = os.Getenv("XDG_CONFIG_HOME")
	}
	if strings.TrimSpace(opts.BinCommand) == "" {
		opts.BinCommand = DefaultBinCommand
	}
	if strings.TrimSpace(opts.PackageSpec) == "" {
		opts.PackageSpec = DefaultOpenCodePackage
	}
	return opts
}

func applyOne(agent string, opts Options) (Result, error) {
	path := ConfigPath(agent, opts.HomeDir, opts.XDGConfigHome)
	res := Result{Agent: agent, ConfigPath: path}

	raw, err := os.ReadFile(path)
	existed := true
	if err != nil {
		if !os.IsNotExist(err) {
			return res, fmt.Errorf("read %s: %w", path, err)
		}
		existed = false
		if opts.Uninstall {
			res.Action = "unchanged"
			return res, nil
		}
	}

	doc := map[string]any{}
	if existed && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(stripJSONC(raw), &doc); err != nil {
			return res, fmt.Errorf("parse %s: %w (refusing to overwrite invalid JSON)", path, err)
		}
	}
	if doc == nil {
		doc = map[string]any{}
	}

	beforeNorm, _ := json.Marshal(doc)
	var changed bool
	if opts.Uninstall {
		changed = removeAgent(agent, doc, opts)
	} else {
		changed = configureAgent(agent, doc, opts)
	}
	afterNorm, err := json.Marshal(doc)
	if err != nil {
		return res, fmt.Errorf("encode %s: %w", path, err)
	}

	formatted, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return res, fmt.Errorf("format %s: %w", path, err)
	}
	formatted = append(formatted, '\n')
	res.Preview = string(formatted)

	if existed && (!changed || bytes.Equal(beforeNorm, afterNorm)) {
		res.Action = "unchanged"
		return res, nil
	}

	switch {
	case opts.Uninstall:
		res.Action = "removed"
	case existed:
		res.Action = "updated"
	default:
		res.Action = "created"
	}

	if opts.DryRun {
		return res, nil
	}

	if existed {
		bak := path + ".bak"
		if err := writeAtomic(bak, raw); err != nil {
			return res, fmt.Errorf("backup %s: %w", bak, err)
		}
		res.BackupPath = bak
	}
	if err := writeAtomic(path, formatted); err != nil {
		return res, fmt.Errorf("write %s: %w", path, err)
	}
	return res, nil
}

func configureAgent(agent string, doc map[string]any, opts Options) bool {
	switch agent {
	case "codebuddy":
		mcp := boolOr(opts.MCP, true)
		obs := boolOr(opts.Observe, true)
		doc["statusLine"] = map[string]any{
			"type":    "command",
			"command": barCommand(opts.BinCommand, "codebuddy", mcp, obs),
			"padding": 0,
		}
		return true

	case "antigravity":
		mcp := boolOr(opts.MCP, false)
		obs := boolOr(opts.Observe, true)
		doc["statusLine"] = map[string]any{
			"type":    "command",
			"command": barCommand(opts.BinCommand, "antigravity", mcp, obs),
			"enabled": true,
		}
		doc["title"] = map[string]any{
			"type":    "command",
			"command": opts.BinCommand + " title --agent antigravity",
			"enabled": true,
		}
		return true

	case "claude":
		mcp := boolOr(opts.MCP, false)
		obs := boolOr(opts.Observe, false)
		doc["statusLine"] = map[string]any{
			"type":    "command",
			"command": barCommand(opts.BinCommand, "claude", mcp, obs),
		}
		return true

	case "opencode":
		if _, ok := doc["$schema"]; !ok {
			doc["$schema"] = openCodeCLISchema
		}
		if !opts.KeepSidebar {
			ses, _ := doc["session"].(map[string]any)
			if ses == nil {
				ses = map[string]any{}
			}
			ses["sidebar"] = "hide"
			doc["session"] = ses
		}
		plugins, _ := doc["plugins"].([]any)
		doc["plugins"] = upsertOpenCodePlugin(plugins, opts.PackageSpec)
		return true
	}
	return false
}

func removeAgent(agent string, doc map[string]any, opts Options) bool {
	switch agent {
	case "codebuddy", "claude":
		if _, ok := doc["statusLine"]; ok {
			delete(doc, "statusLine")
			return true
		}
		return false

	case "antigravity":
		changed := false
		if _, ok := doc["statusLine"]; ok {
			delete(doc, "statusLine")
			changed = true
		}
		if _, ok := doc["title"]; ok {
			delete(doc, "title")
			changed = true
		}
		return changed

	case "opencode":
		changed := false
		if plugins, ok := doc["plugins"].([]any); ok {
			next := make([]any, 0, len(plugins))
			for _, item := range plugins {
				if isOurOpenCodePlugin(item, opts.PackageSpec) {
					changed = true
					continue
				}
				next = append(next, item)
			}
			doc["plugins"] = next
		}
		if !opts.KeepSidebar {
			if ses, ok := doc["session"].(map[string]any); ok {
				if sb, _ := ses["sidebar"].(string); sb == "hide" {
					ses["sidebar"] = "auto"
					changed = true
				}
			}
		}
		return changed
	}
	return false
}

func barCommand(bin, agent string, mcp, observe bool) string {
	parts := []string{bin, "bar", "--agent", agent}
	if mcp {
		parts = append(parts, "--mcp")
	}
	if observe {
		parts = append(parts, "--observe")
	}
	return strings.Join(parts, " ")
}

func boolOr(p *bool, def bool) bool {
	if p != nil {
		return *p
	}
	return def
}

func upsertOpenCodePlugin(plugins []any, pkgSpec string) []any {
	out := make([]any, 0, len(plugins)+1)
	found := false
	for _, item := range plugins {
		if isOurOpenCodePlugin(item, pkgSpec) {
			if found {
				// Deduplicate if multiple entries somehow exist.
				continue
			}
			found = true
			out = append(out, mergeOpenCodePluginEntry(item, pkgSpec))
			continue
		}
		out = append(out, item)
	}
	if !found {
		out = append(out, map[string]any{
			"package": pkgSpec,
			"options": map[string]any{
				"placement":  "replace",
				"homeFooter": true,
			},
		})
	}
	return out
}

func mergeOpenCodePluginEntry(existing any, pkgSpec string) map[string]any {
	opts := map[string]any{
		"placement":  "replace",
		"homeFooter": true,
	}
	if m, ok := existing.(map[string]any); ok {
		if prevOpts, ok := m["options"].(map[string]any); ok {
			for k, v := range prevOpts {
				opts[k] = v
			}
		}
	}
	return map[string]any{
		"package": pkgSpec,
		"options": opts,
	}
}

func isOurOpenCodePlugin(entry any, targetSpec string) bool {
	var spec string
	switch v := entry.(type) {
	case string:
		spec = strings.TrimSpace(v)
	case map[string]any:
		spec, _ = v["package"].(string)
		spec = strings.TrimSpace(spec)
	default:
		return false
	}
	if spec == "" {
		return false
	}
	baseName := stripPackageVersion(spec)
	targetBase := stripPackageVersion(targetSpec)
	return baseName == targetBase || baseName == DefaultOpenCodePackage
}

func stripPackageVersion(spec string) string {
	// Keep leading "@" for scoped packages like "@hughcube/statusline@1.5.2".
	if strings.HasPrefix(spec, "@") {
		if idx := strings.LastIndex(spec, "@"); idx > 0 {
			return spec[:idx]
		}
		return spec
	}
	if idx := strings.Index(spec, "@"); idx > 0 {
		return spec[:idx]
	}
	return spec
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// stripJSONC strips // and /* */ comments and trailing commas so user-edited
// JSONC files parse cleanly without pulling in regexp.
func stripJSONC(b []byte) []byte {
	out := make([]byte, 0, len(b))
	inStr, esc := false, false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inStr {
			out = append(out, c)
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out = append(out, c)
			continue
		}
		if c == '/' && i+1 < len(b) {
			if b[i+1] == '/' {
				for i < len(b) && b[i] != '\n' {
					i++
				}
				if i < len(b) {
					out = append(out, '\n')
				}
				continue
			}
			if b[i+1] == '*' {
				i += 2
				for i+1 < len(b) && !(b[i] == '*' && b[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		out = append(out, c)
	}
	clean := make([]byte, 0, len(out))
	for i := 0; i < len(out); i++ {
		if out[i] == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\r' || out[j] == '\n') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		clean = append(clean, out[i])
	}
	return clean
}
