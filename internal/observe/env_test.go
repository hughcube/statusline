package observe

import "testing"

// clearObserveEnv isolates a test from the shell that runs it. The host exports
// STATUSLINE_TESTING and STATUSLINE_OBSERVE into every status-line child, so a
// developer machine has them set while CI does not: a test that clears only the
// names it remembers passes in CI and fails on a machine that runs the bar.
func clearObserveEnv(t *testing.T) {
	t.Helper()
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE", "")
}

// TestFlagValueBeatsEnvironment locks the precedence AGENTS.md documents. An
// explicit --observe=off has to beat a launcher's STATUSLINE_OBSERVE, otherwise
// the only per-frame override does nothing on the machines that set it.
func TestFlagValueBeatsEnvironment(t *testing.T) {
	clearObserveEnv(t)
	t.Setenv("STATUSLINE_OBSERVE", "1")
	if Enabled("off") {
		t.Fatal("--observe=off 必须压过 STATUSLINE_OBSERVE=1")
	}
	if Enabled("0") {
		t.Fatal("--observe=0 必须压过 STATUSLINE_OBSERVE=1")
	}
	if !Enabled("1") {
		t.Fatal("--observe=1 必须打开观测")
	}
	t.Setenv("STATUSLINE_OBSERVE", "")
	if Enabled("off") {
		t.Fatal("没有环境变量时 --observe=off 也必须关闭")
	}
}
