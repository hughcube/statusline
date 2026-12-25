package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return m
}

func TestInitOpenCodeCreatesUpdatesIdempotentAndUninstalls(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, "xdg")
	cliPath := filepath.Join(xdg, "opencode", "cli.json")

	// Seed existing cli.json with unrelated settings and another plugin.
	if err := os.MkdirAll(filepath.Dir(cliPath), 0o755); err != nil {
		t.Fatal(err)
	}
	seed := `{
  // user config with comments
  "theme": {"name": "tokyonight"},
  "plugins": [
    "other-plugin",
  ],
  "session": {"sidebar": "auto", "scrollbar": false},
}`
	if err := os.WriteFile(cliPath, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}

	// Dry-run must not modify file or create backup.
	dryRes, err := Run("opencode", Options{HomeDir: home, XDGConfigHome: xdg, DryRun: true})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if len(dryRes) != 1 || dryRes[0].Action != "updated" {
		t.Fatalf("dry-run result = %+v, want updated", dryRes)
	}
	if _, err := os.Stat(cliPath + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create backup")
	}

	// Real run writes updated config + backup, preserving unrelated settings.
	res, err := Run("oc", Options{HomeDir: home, XDGConfigHome: xdg})
	if err != nil {
		t.Fatalf("init opencode failed: %v", err)
	}
	if len(res) != 1 || res[0].Action != "updated" || res[0].BackupPath == "" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if _, err := os.Stat(cliPath + ".bak"); err != nil {
		t.Fatalf("expected backup file: %v", err)
	}

	doc := readJSONMap(t, cliPath)
	if doc["$schema"] != openCodeCLISchema {
		t.Fatalf("$schema = %v", doc["$schema"])
	}
	theme := doc["theme"].(map[string]any)
	if theme["name"] != "tokyonight" {
		t.Fatalf("unrelated theme clobbered: %+v", theme)
	}
	ses := doc["session"].(map[string]any)
	if ses["sidebar"] != "hide" || ses["scrollbar"] != false {
		t.Fatalf("session = %+v", ses)
	}
	plugins := doc["plugins"].([]any)
	if len(plugins) != 2 || plugins[0] != "other-plugin" {
		t.Fatalf("plugins = %+v", plugins)
	}
	entry := plugins[1].(map[string]any)
	if entry["package"] != DefaultOpenCodePackage {
		t.Fatalf("package = %v", entry["package"])
	}

	// Second run must be a no-op (unchanged).
	res2, err := Run("opencode", Options{HomeDir: home, XDGConfigHome: xdg})
	if err != nil {
		t.Fatalf("second run failed: %v", err)
	}
	if res2[0].Action != "unchanged" {
		t.Fatalf("second run action = %q, want unchanged", res2[0].Action)
	}

	// Updating package version preserves custom user options.
	entry["options"].(map[string]any)["gitRefreshMs"] = 30000
	b, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(cliPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	res3, err := Run("opencode", Options{HomeDir: home, XDGConfigHome: xdg, PackageSpec: "@hughcube/statusline@1.5.2"})
	if err != nil || res3[0].Action != "updated" {
		t.Fatalf("version pin update failed: res=%+v err=%v", res3, err)
	}
	doc3 := readJSONMap(t, cliPath)
	p3 := doc3["plugins"].([]any)[1].(map[string]any)
	if p3["package"] != "@hughcube/statusline@1.5.2" {
		t.Fatalf("package not updated: %+v", p3)
	}
	if p3["options"].(map[string]any)["gitRefreshMs"] != float64(30000) {
		t.Fatalf("custom user option lost: %+v", p3["options"])
	}

	// Uninstall removes only our plugin and restores sidebar to auto.
	unRes, err := Run("opencode", Options{HomeDir: home, XDGConfigHome: xdg, Uninstall: true})
	if err != nil || unRes[0].Action != "removed" {
		t.Fatalf("uninstall failed: res=%+v err=%v", unRes, err)
	}
	docAfter := readJSONMap(t, cliPath)
	if len(docAfter["plugins"].([]any)) != 1 || docAfter["plugins"].([]any)[0] != "other-plugin" {
		t.Fatalf("uninstall damaged other plugins: %+v", docAfter["plugins"])
	}
	if docAfter["session"].(map[string]any)["sidebar"] != "auto" {
		t.Fatalf("sidebar not restored: %+v", docAfter["session"])
	}
}

func TestInitAllOnlyConfiguresDetectedAgents(t *testing.T) {
	home := t.TempDir()
	// Create directories only for codebuddy, antigravity, and claude (leave opencode absent).
	for _, dir := range []string{
		filepath.Join(home, ".codebuddy"),
		filepath.Join(home, ".gemini", "antigravity-cli"),
		filepath.Join(home, ".claude"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	results, err := Run("all", Options{HomeDir: home, XDGConfigHome: filepath.Join(home, ".config")})
	if err != nil {
		t.Fatalf("Run(all) failed: %v", err)
	}
	byAgent := map[string]Result{}
	for _, r := range results {
		byAgent[r.Agent] = r
	}
	if byAgent["opencode"].Action != "skipped" {
		t.Fatalf("absent opencode dir must be skipped, got %+v", byAgent["opencode"])
	}
	for _, a := range []string{"codebuddy", "antigravity", "claude"} {
		if byAgent[a].Action != "created" {
			t.Fatalf("agent %s action = %q, want created", a, byAgent[a].Action)
		}
	}

	cb := readJSONMap(t, filepath.Join(home, ".codebuddy", "settings.json"))["statusLine"].(map[string]any)
	if cb["command"] != "~/.agents/statusline bar --agent codebuddy --mcp --observe" || cb["padding"] != float64(0) {
		t.Fatalf("codebuddy statusLine = %+v", cb)
	}
	agy := readJSONMap(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"))
	if agy["statusLine"].(map[string]any)["command"] != "~/.agents/statusline bar --agent antigravity --observe" {
		t.Fatalf("antigravity statusLine = %+v", agy["statusLine"])
	}
	if agy["title"].(map[string]any)["command"] != "~/.agents/statusline title --agent antigravity" {
		t.Fatalf("antigravity title = %+v", agy["title"])
	}
	cl := readJSONMap(t, filepath.Join(home, ".claude", "settings.json"))["statusLine"].(map[string]any)
	if cl["command"] != "~/.agents/statusline bar --agent claude" {
		t.Fatalf("claude statusLine = %+v", cl)
	}
}

func TestInitRefusesInvalidJSON(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run("claude", Options{HomeDir: home}); err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Fatalf("expected invalid JSON refusal error, got %v", err)
	}
}

func TestInitPreservesStringsWithCommasHTMLAndQuotesSpacedBin(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := `{
  // comment
  "pattern": "a,} [1,]",
  "hook": "cmd1 && cmd2 > /dev/null",
  "bigId": 9007199254740993,
}`
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Run("claude", Options{
		HomeDir:    home,
		BinCommand: `C:\Program Files\statusline\statusline.exe`,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"a,} [1,]"`) {
		t.Fatalf("stripJSONC corrupted comma inside string: %s", s)
	}
	if !strings.Contains(s, `"cmd1 && cmd2 > /dev/null"`) {
		t.Fatalf("HTML-escaped existing user command: %s", s)
	}
	if !strings.Contains(s, `9007199254740993`) {
		t.Fatalf("lost big integer precision: %s", s)
	}
	doc := readJSONMap(t, path)
	sl := doc["statusLine"].(map[string]any)["command"].(string)
	if !strings.HasPrefix(sl, `"C:\Program Files\statusline\statusline.exe" bar`) {
		t.Fatalf("spaced --bin not quoted: %q", sl)
	}
}

func TestUninstallPreservesForeignHooksAndSidebar(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, "xdg")

	// Foreign statusLine in claude must never be removed by --uninstall.
	clPath := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(clPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clPath, []byte(`{"statusLine":{"type":"command","command":"~/my-custom-bar.sh"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Run("claude", Options{HomeDir: home, Uninstall: true})
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Action != "unchanged" {
		t.Fatalf("foreign statusLine must not be removed: %+v", res[0])
	}
	doc := readJSONMap(t, clPath)
	if doc["statusLine"].(map[string]any)["command"] != "~/my-custom-bar.sh" {
		t.Fatalf("foreign statusLine modified: %+v", doc)
	}

	// OpenCode without our plugin must not alter user's sidebar: hide.
	ocPath := filepath.Join(xdg, "opencode", "cli.json")
	if err := os.MkdirAll(filepath.Dir(ocPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ocPath, []byte(`{"session":{"sidebar":"hide"},"plugins":["other"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ocRes, err := Run("opencode", Options{HomeDir: home, XDGConfigHome: xdg, Uninstall: true})
	if err != nil {
		t.Fatal(err)
	}
	if ocRes[0].Action != "unchanged" {
		t.Fatalf("opencode without our plugin must be unchanged: %+v", ocRes[0])
	}
	ocDoc := readJSONMap(t, ocPath)
	if ocDoc["session"].(map[string]any)["sidebar"] != "hide" {
		t.Fatalf("user sidebar preference altered: %+v", ocDoc)
	}

	// Custom --bin without "statusline" in its name must still uninstall cleanly,
	// while a foreign spaced path containing "bar" must not be removed.
	cbPath := filepath.Join(home, ".codebuddy", "settings.json")
	if err := os.MkdirAll(filepath.Dir(cbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cbPath, []byte(`{"statusLine":{"type":"command","command":"\"C:\\Users\\statusline\\my bar tools\\custom.exe\" --run"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cbRes, err := Run("codebuddy", Options{HomeDir: home, Uninstall: true})
	if err != nil || cbRes[0].Action != "unchanged" {
		t.Fatalf("foreign spaced command containing bar was misclassified: res=%+v err=%v", cbRes, err)
	}
	if _, err := Run("claude", Options{HomeDir: home, BinCommand: "~/.agents/mybar"}); err != nil {
		t.Fatal(err)
	}
	clUn, err := Run("claude", Options{HomeDir: home, BinCommand: "~/.agents/mybar", Uninstall: true})
	if err != nil || clUn[0].Action != "removed" {
		t.Fatalf("custom --bin uninstall failed: res=%+v err=%v", clUn, err)
	}
}
