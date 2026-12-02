package app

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
