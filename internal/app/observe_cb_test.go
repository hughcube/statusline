package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hughcube/statusline/internal/billing"
	"github.com/hughcube/statusline/internal/observe"
)

// fakeJWT builds a well-formed token. The adapter only decodes the payload, so
// the signature is never inspected.
func fakeJWT(claims map[string]string) string {
	enc := base64.RawURLEncoding
	head, _ := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	body, _ := json.Marshal(claims)
	return enc.EncodeToString(head) + "." + enc.EncodeToString(body) + ".sig"
}

// seedCreditsCache writes the billing cache a successful refresh would have
// written, so the frame never needs the network.
func seedCreditsCache(t *testing.T, total float64, expiry [][2]float64) {
	t.Helper()
	srcs := billing.SourcesFor("codebuddy")
	if len(srcs) == 0 {
		t.Fatal("codebuddy 凭据未被发现（CODEBUDDY_AUTH_TOKEN 未生效）")
	}
	now := time.Now()
	// 真实 worker 现在会把按天分组的排期一并写进缓存；帧只读它，不做时区换算。
	days := make([]map[string]any, 0, len(expiry))
	for _, p := range expiry {
		days = append(days, map[string]any{
			"date":   time.Unix(int64(p[0]), 0).In(time.Local).Format("2006-01-02"),
			"amount": p[1],
		})
	}
	raw, err := json.Marshal(map[string]any{
		"version":      1,
		"fetched_at":   now.Unix(),
		"last_attempt": now.Unix(),
		"status":       "ok",
		"account":      "测试",
		"response": map[string]any{
			"summary": map[string]any{
				"code": 0,
				"data": map[string]any{
					"TotalCredits": fmt.Sprintf("%.2f", total),
					"Packages": []map[string]any{
						{"PackageCode": "P1", "CycleRemainCapacity": fmt.Sprintf("%.2f", total)},
					},
				},
			},
			"expiry":      expiry,
			"expiry_days": days,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := billing.CachePath(CacheDir(), srcs[0])
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

const cbStatusPayload = `{
	"hook_event_name": "Status",
	"session_id": "92c90ada-1c40-4b87-b1e2-3c9372b0f423",
	"session_name": "查询状态行脚本支持",
	"cwd": "C:/fixture/project",
	"workspace": {"current_dir": "C:/fixture/project"},
	"model": {"id": "deepseek-v4-flash", "display_name": "Deepseek-V4-Flash"},
	"version": "2.138.0",
	"context_window": {"used_percentage": 59.4, "context_window_size": 1000000}
}`

func TestBarWithOptionsObserveCodeBuddyDefaultOffAndOptIn(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE_CB", "")
	t.Setenv("STATUSLINE_BILLING_TTL", "3600")
	t.Setenv("CODEBUDDY_AUTH_TOKEN", fakeJWT(map[string]string{"sub": "u-4242", "nickname": "18200001234"}))

	now := time.Now()
	seedCreditsCache(t, 3660.02, [][2]float64{
		{float64(now.Add(12 * time.Hour).Unix()), 75},
		{float64(now.Add(5 * 24 * time.Hour).Unix()), 100},
	})

	payload := []byte(cbStatusPayload)
	obsPath := observe.CodeBuddyObservationPath(CacheDir(), "u-4242")

	// 默认关闭：既没有 flag 也没有环境变量，一个字都不该写。
	off := BarWithOptions(payload, "auto", BarOptions{WidthOverride: 120})
	if off.Output == "" {
		t.Fatal("状态栏没有渲染输出")
	}
	if _, err := os.Stat(obsPath); !os.IsNotExist(err) {
		t.Fatalf("默认关闭时不应写观测文件, err=%v", err)
	}

	// 打开 flag：写一份，且渲染结果必须逐字节不变。
	on := BarWithOptions(payload, "auto", BarOptions{WidthOverride: 120, Observe: "cb"})
	if on.Output != off.Output {
		t.Fatalf("旁路观测改变了状态栏输出:\n%s\n--- vs ---\n%s", off.Output, on.Output)
	}

	raw, err := os.ReadFile(obsPath)
	if err != nil {
		t.Fatalf("打开观测后应有文件: %v", err)
	}
	var obs observe.CodeBuddyObs
	if err := json.Unmarshal(raw, &obs); err != nil {
		t.Fatalf("观测文件非法: %v", err)
	}
	if obs.UID != "u-4242" {
		t.Errorf("uid = %q", obs.UID)
	}
	if obs.Account != "182****1234" {
		t.Errorf("账号必须脱敏, got %q", obs.Account)
	}
	if obs.Credits == nil {
		t.Fatal("积分缓存已就绪，观测里必须有 credits")
	}
	if obs.Credits.Total != 3660.02 {
		t.Errorf("total = %v", obs.Credits.Total)
	}
	if obs.Credits.Expiring24h != 75 {
		t.Errorf("expiring_24h = %v", obs.Credits.Expiring24h)
	}
	if len(obs.Credits.Expiries) != 2 {
		t.Errorf("到期排期 = %+v", obs.Credits.Expiries)
	}
	if obs.Credits.Stale {
		t.Error("刚续期的缓存不应标记 stale")
	}

	// 环境变量同样能打开（launcher 用它的场景）。
	if err := os.Remove(obsPath); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STATUSLINE_OBSERVE_CB", "1")
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 120})
	if _, err := os.Stat(obsPath); err != nil {
		t.Fatalf("STATUSLINE_OBSERVE_CB=1 应能打开观测: %v", err)
	}

	// 别的 agent 即使打开开关也不该生成 codebuddy 观测。
	if err := os.Remove(obsPath); err != nil {
		t.Fatal(err)
	}
	claudePayload := []byte(`{"workspace":{"current_dir":"C:/fixture/project"},"model":{"display_name":"Opus"},"rate_limits":{"five_hour":{"used_percentage":10}}}`)
	BarWithOptions(claudePayload, "claude", BarOptions{WidthOverride: 120, Observe: "cb"})
	if _, err := os.Stat(obsPath); !os.IsNotExist(err) {
		t.Fatalf("claude 帧不应写 codebuddy 观测, err=%v", err)
	}
}

func TestBarWithOptionsObserveCodeBuddySilentWithoutCredential(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE_CB", "")
	t.Setenv("STATUSLINE_BILLING", "off")
	t.Setenv("CODEBUDDY_AUTH_TOKEN", "")

	BarWithOptions([]byte(cbStatusPayload), "codebuddy", BarOptions{WidthOverride: 100, Observe: "cb"})

	entries, _ := filepath.Glob(filepath.Join(cacheDir, "statusline", "observations", "codebuddy", "*.json"))
	if len(entries) != 0 {
		t.Fatalf("没有凭据时不得写出任何观测: %v", entries)
	}
}

func TestCreditsSnapRefusesWhatTheBarCannotDraw(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name    string
		st      billing.State
		wantNil bool
	}{
		{"还没有取数成功", billing.State{Provider: billing.ProviderCodeBuddy}, true},
		{"缓存解析失败（Amount 空）", billing.State{
			Provider: billing.ProviderCodeBuddy, FetchedAt: now, Err: "invalid credits payload",
		}, true},
		{"余额型 provider", billing.State{
			Provider: "deepseek", FetchedAt: now, Amount: "¥1.00",
		}, true},
		{"正常积分", billing.State{
			Provider: billing.ProviderCodeBuddy, FetchedAt: now, Amount: "3,660", AmountValue: 3660,
		}, false},
		{"真的 0 积分也要发布", billing.State{
			Provider: billing.ProviderCodeBuddy, FetchedAt: now, Amount: "0",
		}, false},
	}
	for _, tc := range cases {
		got := creditsSnap(tc.st)
		if (got == nil) != tc.wantNil {
			t.Errorf("%s: nil=%v, want nil=%v (%+v)", tc.name, got == nil, tc.wantNil, got)
		}
	}

	// 发布出去的数字必须与状态栏渲染的完全同源。
	snap := creditsSnap(billing.State{
		Provider: billing.ProviderCodeBuddy, FetchedAt: now, Amount: "3,660",
		AmountValue: 3660, ExpiringValue: 75, Stale: true, Err: "http 500",
	})
	if snap == nil || snap.Total != 3660 || !snap.Stale || snap.Error != "http 500" {
		t.Fatalf("上次成功 + 本次失败时必须带 stale 发布: %+v", snap)
	}
}

// writeBillingEntry writes a raw billing cache entry, so a test can reproduce a
// payload the bar itself refuses to draw.
func writeBillingEntry(t *testing.T, body string) {
	t.Helper()
	srcs := billing.SourcesFor("codebuddy")
	if len(srcs) == 0 {
		t.Fatal("codebuddy 凭据未被发现")
	}
	path := billing.CachePath(CacheDir(), srcs[0])
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBarWithOptionsObserveCodeBuddyRespectsTestingAndAgentGate(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_OBSERVE_CB", "")
	t.Setenv("STATUSLINE_OBSERVE_AGY", "")
	t.Setenv("STATUSLINE_BILLING_TTL", "3600")
	t.Setenv("CODEBUDDY_AUTH_TOKEN", fakeJWT(map[string]string{"sub": "u-7777", "nickname": "测试"}))
	seedCreditsCache(t, 100, nil)
	payload := []byte(cbStatusPayload)
	obsDir := filepath.Join(cacheDir, "statusline", "observations", "codebuddy")

	has := func() bool {
		entries, _ := filepath.Glob(filepath.Join(obsDir, "*.json"))
		return len(entries) > 0
	}

	// 1) 测试模式无条件静默，即使显式打开 flag
	t.Setenv("STATUSLINE_TESTING", "1")
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 120, Observe: "cb"})
	if has() {
		t.Fatal("STATUSLINE_TESTING=1 时不得写观测")
	}

	// 2) 旧的分 agent 环境变量现在等价于"打开"（开关属于宿主命令，不区分 agent）
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE_CB", "1")
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 120})
	if !has() {
		t.Fatal("STATUSLINE_OBSERVE_CB 仍必须打开观测")
	}
	for _, f := range mustGlob(t, obsDir) {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("STATUSLINE_OBSERVE_CB", "")

	// 3) 对照：flag 仍然有效
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 120, Observe: "cb"})
	if !has() {
		t.Fatal("flag 应能打开观测")
	}

	// 4) 积分解析失败（code != 0）时，绝不能发布「假 0」：状态栏自己都不画 0，
	//    侧信道就更不该发布一个它没显示过的数。
	now := time.Now().Unix()
	writeBillingEntry(t, fmt.Sprintf(
		`{"version":1,"fetched_at":%d,"last_attempt":%d,"status":"ok","response":{"summary":{"code":7}}}`,
		now, now))
	for _, f := range mustGlob(t, obsDir) {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	BarWithOptions(payload, "auto", BarOptions{WidthOverride: 120, Observe: "cb"})
	if has() {
		t.Fatal("解析不出积分时不得发布 credits（哪怕 total 是 0）")
	}
}

func mustGlob(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// TestBarWithOptionsStartsItsOwnBudget reproduces the CI failure that the move
// of budget.Frame() into BarWithOptions fixed: on a slow runner the gap between
// process start and the call could exceed the budget, and the observation write
// was silently skipped.
func TestBarWithOptionsStartsItsOwnBudget(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE", "")
	t.Setenv("STATUSLINE_OBSERVE_CB", "")
	t.Setenv("STATUSLINE_BILLING_TTL", "3600")
	t.Setenv("STATUSLINE_BUDGET_MS", "") // 默认 400ms
	t.Setenv("CODEBUDDY_AUTH_TOKEN", fakeJWT(map[string]string{"sub": "u-slow", "nickname": "测试"}))
	seedCreditsCache(t, 50, nil)

	// 故意拖过预算窗口，模拟慢 runner 上「进程启动到渲染之间」的空档。
	time.Sleep(500 * time.Millisecond)

	BarWithOptions([]byte(cbStatusPayload), "auto", BarOptions{WidthOverride: 120, Observe: "1"})

	path := observe.CodeBuddyObservationPath(CacheDir(), "u-slow")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("每一帧必须重新开始计时，慢 runner 上也不能因为进程启动早而丢掉观测: %v", err)
	}
}

// TestBarWithOptionsHonoursASpentBudget keeps the other direction honest: when
// the frame really has run out of time, the optional write is skipped.
func TestBarWithOptionsHonoursASpentBudget(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AI_CACHE_HOME", cacheDir)
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE", "")
	t.Setenv("STATUSLINE_BILLING_TTL", "3600")
	t.Setenv("STATUSLINE_BUDGET_MS", "1") // 1ms 预算：几乎必然已用尽
	seedCreditsCache(t, 50, nil)

	time.Sleep(5 * time.Millisecond)
	BarWithOptions([]byte(cbStatusPayload), "auto", BarOptions{WidthOverride: 120, Observe: "1"})

	path := observe.CodeBuddyObservationPath(CacheDir(), "u-slow")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("预算用尽时不应再写观测, err=%v", err)
	}
}
