package budget

import (
	"testing"
	"time"
)

func TestAllowAndSpawnBudget(t *testing.T) {
	t.Setenv("STATUSLINE_BUDGET_MS", "")
	Frame()
	if !Allow() {
		t.Fatal("新帧必须允许可选工作")
	}

	// 一帧只允许启动一个 worker：第二个必须被拒，否则两个子进程会抢 IO。
	if !AllowSpawn() {
		t.Fatal("首个子进程应被允许")
	}
	if AllowSpawn() {
		t.Fatal("同一帧不得启动第二个 worker")
	}
	Frame()
	if !AllowSpawn() {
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
	if AllowSpawn() {
		t.Fatal("超过预算后不得启动 worker")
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
}
