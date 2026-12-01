package localtime

import (
	"testing"
	"time"
)

func TestOffsetMatchesTheTimePackage(t *testing.T) {
	_, want := time.Now().Zone()
	if got := Offset(); got != want {
		t.Fatalf("Offset() = %d, want %d", got, want)
	}
}

func TestFormatMatchesLocalWallClock(t *testing.T) {
	// 用 UTC 输入，输出必须与本机墙上时钟一致（这条测试会主动初始化 time.Local，
	// 只在测试里发生）。
	base := time.Date(2026, 12, 1, 6, 30, 0, 0, time.UTC)
	for _, layout := range []string{"15:04", "02 15:04", "2006-01-02"} {
		want := base.In(time.Local).Format(layout)
		if got := Format(base, layout); got != want {
			t.Errorf("layout %q: Format() = %q, want %q", layout, got, want)
		}
	}
}
