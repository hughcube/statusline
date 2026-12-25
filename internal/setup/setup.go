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

	"github.com/hughcube/statusline/internal/pathx"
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
	opts.HomeDir = pathx.Native(opts.HomeDir)
	if strings.TrimSpace(opts.XDGConfigHome) == "" {
		opts.XDGConfigHome = os.Getenv("XDG_CONFIG_HOME")
	}
	opts.XDGConfigHome = pathx.Native(opts.XDGConfigHome)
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
	perm := os.FileMode(0o644)
	writeTarget := path
	if err != nil {
		if !os.IsNotExist(err) {
			return res, fmt.Errorf("read %s: %w", path, err)
		}
		existed = false
		// Preserve dangling symlinks (e.g. dotfiles-managed configs whose target
		// does not exist yet) instead of replacing the symlink with a regular file.
		if lfi, lerr := os.Lstat(path); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
			if linkTarget, rerr := os.Readlink(path); rerr == nil && linkTarget != "" {
				if filepath.IsAbs(linkTarget) {
					writeTarget = linkTarget
				} else {
					writeTarget = filepath.Join(filepath.Dir(path), linkTarget)
				}
			}
		}
		if opts.Uninstall {
			res.Action = "unchanged"
			return res, nil
		}
	} else {
		if fi, serr := os.Stat(path); serr == nil {
			perm = fi.Mode().Perm()
		}
		// Follow symlinks before writing so dotfiles-managed configs keep their
		// symlink intact instead of being replaced with a regular file.
		if resolved, rerr := filepath.EvalSymlinks(path); rerr == nil && resolved != "" {
			writeTarget = resolved
		}
	}

	doc := map[string]any{}
	if existed && len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(stripJSONC(raw)))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return res, fmt.Errorf("parse %s: %w (refusing to overwrite invalid JSON)", path, err)
		}
	}
	if doc == nil {
		doc = map[string]any{}
	}

	beforeNorm, _ := marshalCompact(doc)
	var changed bool
	if opts.Uninstall {
		changed = removeAgent(agent, doc, opts)
	} else {
		changed = configureAgent(agent, doc, opts)
	}
	afterNorm, err := marshalCompact(doc)
	if err != nil {
		return res, fmt.Errorf("encode %s: %w", path, err)
	}

	formatted, err := marshalPretty(doc)
	if err != nil {
		return res, fmt.Errorf("format %s: %w", path, err)
	}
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
		// Preserve the first original backup (e.g. containing user JSONC comments)
		// if a backup already exists from an earlier init run.
		if _, serr := os.Stat(bak); os.IsNotExist(serr) {
			bakPerm := perm & 0o600
			if bakPerm == 0 {
				bakPerm = 0o600
			}
			// Keep owner write bit on backup so future cleanup/updates never fail
			// with Access Denied on Windows read-only files.
			bakPerm |= 0o200
			if err := writeAtomic(bak, raw, bakPerm); err != nil {
				return res, fmt.Errorf("backup %s: %w", bak, err)
			}
			res.BackupPath = bak
		}
	}
	writePerm := perm | 0o200
	if err := writeAtomic(writeTarget, formatted, writePerm); err != nil {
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
			"command": quoteCommandBin(opts.BinCommand) + " title --agent antigravity",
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
		if entry, ok := doc["statusLine"]; ok && isOurHookEntry(entry, "bar", opts.BinCommand) {
			delete(doc, "statusLine")
			return true
		}
		return false

	case "antigravity":
		changed := false
		if entry, ok := doc["statusLine"]; ok && isOurHookEntry(entry, "bar", opts.BinCommand) {
			delete(doc, "statusLine")
			changed = true
		}
		if entry, ok := doc["title"]; ok && isOurHookEntry(entry, "title", opts.BinCommand) {
			delete(doc, "title")
			changed = true
		}
		return changed

	case "opencode":
		removedPlugin := false
		if plugins, ok := doc["plugins"].([]any); ok {
			next := make([]any, 0, len(plugins))
			for _, item := range plugins {
				if isOurOpenCodePlugin(item, opts.PackageSpec) {
					removedPlugin = true
					continue
				}
				next = append(next, item)
			}
			if removedPlugin {
				doc["plugins"] = next
			}
		}
		if !removedPlugin {
			return false
		}
		if !opts.KeepSidebar {
			if ses, ok := doc["session"].(map[string]any); ok {
				if sb, _ := ses["sidebar"].(string); sb == "hide" {
					ses["sidebar"] = "auto"
				}
			}
		}
		return true
	}
	return false
}

// isOurHookEntry reports whether a statusLine/title object belongs to statusline,
// preventing --uninstall from deleting a user's unrelated custom hook script.
// Uses quote-aware argument splitting so spaced Windows paths containing "bar"
// or "title" are never misclassified, and matches either a "statusline" binary
// basename or the configured opts.BinCommand.
func isOurHookEntry(entry any, subcmd, binCmd string) bool {
	m, ok := entry.(map[string]any)
	if !ok {
		return false
	}
	cmd, _ := m["command"].(string)
	args := splitCommandArgs(cmd)
	if len(args) < 2 || !strings.EqualFold(args[1], subcmd) {
		return false
	}
	exeNorm := normHookExe(args[0])
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(exeNorm, "\\", "/"))), ".exe")
	if base == "statusline" {
		return true
	}
	if bin := strings.TrimSpace(binCmd); bin != "" {
		want := normHookExe(bin)
		if strings.EqualFold(exeNorm, want) {
			return true
		}
	}
	return false
}

func normHookExe(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = s[1 : len(s)-1]
	}
	return strings.ReplaceAll(s, "\\", "/")
}

// splitCommandArgs splits a shell command line into tokens while keeping
// single- and double-quoted segments intact.
func splitCommandArgs(s string) []string {
	var args []string
	var cur strings.Builder
	inQuote := byte(0)
	inTok := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		switch c {
		case '"', '\'':
			inQuote = c
			inTok = true
		case ' ', '\t', '\r', '\n':
			if inTok {
				args = append(args, cur.String())
				cur.Reset()
				inTok = false
			}
		default:
			cur.WriteByte(c)
			inTok = true
		}
	}
	if inTok {
		args = append(args, cur.String())
	}
	return args
}

func barCommand(bin, agent string, mcp, observe bool) string {
	parts := []string{quoteCommandBin(bin), "bar", "--agent", agent}
	if mcp {
		parts = append(parts, "--mcp")
	}
	if observe {
		parts = append(parts, "--observe")
	}
	return strings.Join(parts, " ")
}

func quoteCommandBin(bin string) string {
	b := strings.TrimSpace(bin)
	if b == "" {
		return DefaultBinCommand
	}
	if strings.ContainsAny(b, " \t") && !(strings.HasPrefix(b, `"`) && strings.HasSuffix(b, `"`)) {
		return `"` + b + `"`
	}
	return b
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

func marshalCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func marshalPretty(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if perm == 0 {
		perm = 0o644
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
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
	inStr, esc = false, false
	for i := 0; i < len(out); i++ {
		c := out[i]
		if inStr {
			clean = append(clean, c)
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
			clean = append(clean, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\r' || out[j] == '\n') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		clean = append(clean, c)
	}
	return clean
}
