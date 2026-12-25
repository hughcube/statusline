// Package pathx 处理 MSYS(POSIX)风格路径与 Windows 原生路径的互转。
//
// 背景:同一份测试/配置里既有 "C:/Users/..." 也有 bash 传下来的 "/tmp/..."。
// 原生进程(本程序)不认识 "/tmp",需要显式映射,否则 stat/git 都会失败。
package pathx

import (
	"flag"
	"os"
	"runtime"
	"strings"
)

// IsTestBinary reports whether the current process is a Go test binary.
// Background workers self-exec os.Executable() with an internal subcommand
// (__gitcache / __billingcache); a test binary ignores positional arguments
// and re-runs the entire test suite instead, turning any unguarded spawn into
// an exponential fork bomb.
func IsTestBinary(exe string) bool {
	if flag.Lookup("test.v") != nil {
		return true
	}
	lower := strings.ToLower(exe)
	return strings.HasSuffix(lower, ".test") || strings.HasSuffix(lower, ".test.exe")
}

// Native 把常见的 POSIX/MSYS 路径映射成 Windows 原生路径;
// 非 Windows 平台直接原样返回，避免改写 Unix 下合法的 /tmp 或单字母顶层目录。
func Native(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	return nativeWindows(p)
}

func nativeWindows(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") {
		return p
	}
	// /c/Users/... -> C:/Users/...
	if len(p) >= 3 && p[2] == '/' {
		c := p[1]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return strings.ToUpper(string(c)) + ":" + p[2:]
		}
	}
	// /tmp/... -> %TEMP%/...
	if p == "/tmp" {
		return os.TempDir()
	}
	if strings.HasPrefix(p, "/tmp/") {
		return os.TempDir() + p[len("/tmp"):]
	}
	return p
}
