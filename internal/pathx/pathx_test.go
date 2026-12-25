package pathx

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestNativeWindowsMapping(t *testing.T) {
	if got := nativeWindows("C:/Users/x"); got != "C:/Users/x" {
		t.Errorf("native path must pass through: %q", got)
	}
	if got := nativeWindows("/c/Users/x"); got != "C:/Users/x" {
		t.Errorf("/c/ form: %q", got)
	}
	if got := nativeWindows("/tmp"); got != os.TempDir() {
		t.Errorf("/tmp mapping: %q", got)
	}
	if got := nativeWindows("/tmp/a/b"); !strings.HasSuffix(got, "/a/b") {
		t.Errorf("/tmp prefix mapping: %q", got)
	}
	if got := nativeWindows(""); got != "" {
		t.Errorf("empty must stay empty: %q", got)
	}
}

func TestNativePlatformBehavior(t *testing.T) {
	if runtime.GOOS == "windows" {
		if got := Native("/c/Users/x"); got != "C:/Users/x" {
			t.Errorf("windows /c/ mapping: %q", got)
		}
	} else {
		for _, p := range []string{"/tmp/demo", "/u/alice", "/c/work"} {
			if got := Native(p); got != p {
				t.Errorf("non-windows must not rewrite %q, got %q", p, got)
			}
		}
	}
}

func TestIsTestBinary(t *testing.T) {
	// Inside `go test`, flag "test.v" is always registered regardless of exe name.
	if !IsTestBinary("/usr/local/bin/statusline") {
		t.Fatal("IsTestBinary must return true inside go test even for a non-.test path")
	}
	if !IsTestBinary(`C:\Temp\app.test.exe`) {
		t.Fatal("IsTestBinary must match .test.exe")
	}
}
