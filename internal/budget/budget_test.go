package budget

import (
	"testing"
	"time"
)

func TestAllowAndSpawnBudget(t *testing.T) {
	t.Setenv("STATUSLINE_BUDGET_MS", "")
	t.Setenv("STATUSLINE_HOST_LIMIT_MS", "")
	Frame()
	if !Allow() {
		t.Fatal("新帧必须允许可选工作")
	}

	// 一帧只允许启动一个 worker：第二个必须被拒，否则两个子进程会抢 IO。
	if !AllowSpawn(0) {
		t.Fatal("首个子进程应被允许")
	}
	if AllowSpawn(0) {
		t.Fatal("同一帧不得启动第二个 worker")
	}
	Frame()
	if !AllowSpawn(0) {
		t.Fatal("新帧应重新允许启动 worker")
	}
}

func TestBudgetExpiry(t *testing.T) {
	t.Setenv("STATUSLINE_BUDGET_MS", "1")
	Frame()
	time.Sleep(5 * time.Millisecond)
	if Allow() {
		t.Fatal("超过预算后必须拒绝可选工作")
	}
	if AllowSpawn(0) {
		t.Fatal("超过预算后不得启动 worker")
	}
}

// TestAllowSpawnRefusesWhenHostWindowIsTiny pins the second gate: a frame that
// still has budget of its own must not start a ~1s process when the host would
// drop the line first.
func TestAllowSpawnRefusesWhenHostWindowIsTiny(t *testing.T) {
	t.Setenv("STATUSLINE_BUDGET_MS", "")
	t.Setenv("STATUSLINE_HOST_LIMIT_MS", "1")
	Frame()
	if !Allow() {
		t.Fatal("帧预算应当仍然充足")
	}
	if AllowSpawn(0) {
		t.Fatal("宿主窗口已不足时不得启动 worker")
	}
}

// TestAllowSpawnChargesTheGivenCost: 显式成本要参与判定，不能被忽略。
func TestAllowSpawnChargesTheGivenCost(t *testing.T) {
	t.Setenv("STATUSLINE_BUDGET_MS", "")
	t.Setenv("STATUSLINE_HOST_LIMIT_MS", "2000")
	Frame()
	if AllowSpawn(5 * time.Second) {
		t.Fatal("成本超过宿主窗口时必须拒绝")
	}
}

func TestReadDeadlineClampedToBudget(t *testing.T) {
	t.Setenv("STATUSLINE_BUDGET_MS", "2000")
	t.Setenv("STATUSLINE_HOST_LIMIT_MS", "")
	Frame()
	if d := ReadDeadline(500 * time.Millisecond); d != 500*time.Millisecond {
		t.Fatalf("预算宽裕时应取上限 500ms, got %v", d)
	}

	t.Setenv("STATUSLINE_BUDGET_MS", "100")
	Frame()
	if d := ReadDeadline(500 * time.Millisecond); d > 100*time.Millisecond {
		t.Fatalf("不得超过剩余预算, got %v", d)
	}

	// 已经超预算的帧仍要拿到下限，否则读 stdin 会零等待。
	t.Setenv("STATUSLINE_BUDGET_MS", "1")
	Frame()
	time.Sleep(5 * time.Millisecond)
	if d := ReadDeadline(500 * time.Millisecond); d < 40*time.Millisecond {
		t.Fatalf("超预算后仍应保留下限, got %v", d)
	}
}

func TestElapsedTracksFrame(t *testing.T) {
	t.Setenv("STATUSLINE_BUDGET_MS", "")
	Frame()
	time.Sleep(5 * time.Millisecond)
	if e := Elapsed(); e < 5*time.Millisecond {
		t.Fatalf("Elapsed 未随帧推进, got %v", e)
	}
}

func TestInvalidBudgetFallsBack(t *testing.T) {
	// 非法值不能让预算变成 0（那等于每帧都跳过工作），必须回落到默认值。
	for _, bad := range []string{"not-a-number", "0", "-5", ""} {
		t.Setenv("STATUSLINE_BUDGET_MS", bad)
		Frame()
		if limitOf() != defaultLimit {
			t.Fatalf("STATUSLINE_BUDGET_MS=%q 应回落到 %v, got %v", bad, defaultLimit, limitOf())
		}
	}
	t.Setenv("STATUSLINE_BUDGET_MS", "50")
	Frame()
	if limitOf() != 50*time.Millisecond {
		t.Fatalf("合法配置应生效, got %v", limitOf())
	}

	// 同一回落规则适用于宿主窗口。
	for _, bad := range []string{"x", "0", ""} {
		t.Setenv("STATUSLINE_HOST_LIMIT_MS", bad)
		Frame()
		if hostLimit != defaultHostLimit {
			t.Fatalf("STATUSLINE_HOST_LIMIT_MS=%q 应回落到 %v, got %v", bad, defaultHostLimit, hostLimit)
		}
	}
}
