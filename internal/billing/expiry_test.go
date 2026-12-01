package billing

import (
	"fmt"
	"testing"
	"time"

	"github.com/hughcube/statusline/internal/agent"
)

// day builds the epoch of a local wall-clock moment, so the grouping assertion
// never depends on the machine's timezone.
func day(y int, m time.Month, d, h int) int64 {
	return time.Date(y, m, d, h, 0, 0, 0, time.Local).Unix()
}

func TestExpiryDaysGroupsByLocalDayAndDropsPast(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.Local)
	schedule := [][2]float64{
		{float64(day(2026, 12, 2, 9)), 100},
		{float64(day(2026, 12, 2, 21)), 50},
		{float64(day(2026, 12, 5, 12)), 30},
		{float64(day(2026, 11, 30, 12)), 999}, // 已过去，必须丢弃
		{float64(day(2026, 12, 6, 12)), 0},    // 额度为 0，必须丢弃
	}

	got := ExpiryDays(schedule, now)
	if len(got) != 2 {
		t.Fatalf("分组数 = %d, want 2 (%+v)", len(got), got)
	}
	if got[0].Day != "2026-12-02" || got[0].Amount != 150 {
		t.Errorf("首档 = %+v, want 2026-12-02 / 150", got[0])
	}
	if got[1].Day != "2026-12-05" || got[1].Amount != 30 {
		t.Errorf("次档 = %+v, want 2026-12-05 / 30", got[1])
	}

	if ExpiryDays(nil, now) != nil {
		t.Error("空排期应返回 nil")
	}
	if ExpiryDays([][2]float64{{float64(day(2026, 11, 1, 0)), 10}}, now) != nil {
		t.Error("全是过去的日子应返回 nil")
	}
}

func TestStateFromFillsMachineReadableCredits(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.Local)
	raw := []byte(fmt.Sprintf(
		`{"summary":{"code":0,"data":{"TotalCredits":"3660.02"}},"expiry":[[%d,75],[%d,100]]}`,
		day(2026, 12, 2, 1), day(2026, 12, 9, 9)))

	e := entry{lastOK: now, lastAttempt: now, status: statusOK, response: raw, account: "测试"}
	src := agent.BillingSource{
		Provider: providerCodeBuddy,
		BaseURL:  "https://www.workbuddy.cn",
		UID:      "u-1",
	}

	st := stateFrom(e, src, now, 60*time.Second)
	if st.Amount != "3,660" {
		t.Errorf("展示值 = %q, want 3,660", st.Amount)
	}
	if st.AmountValue != 3660.02 {
		t.Errorf("机读积分 = %v, want 3660.02", st.AmountValue)
	}
	if st.ExpiringValue != 75 || st.Expiring != "75" {
		t.Errorf("24h 内作废 = %v / %q, want 75", st.ExpiringValue, st.Expiring)
	}
	if len(st.Schedule) != 2 {
		t.Fatalf("原始排期应原样保留: %+v", st.Schedule)
	}
	days := ExpiryDays(st.Schedule, now)
	if len(days) != 2 || days[0].Day != "2026-12-02" || days[1].Amount != 100 {
		t.Errorf("到期排期 = %+v", days)
	}
	// 帧里只读 st.Expiries（worker 预分组）；缓存里没有该字段时必须为空，
	// 绝不能在帧里临时换算时区。
	if st.Expiries != nil {
		t.Errorf("缓存没有 expiry_days 时不应凭空生成排期: %+v", st.Expiries)
	}
	if st.Stale {
		t.Error("刚刷新的缓存不应标记为陈旧")
	}

	// 余额型 provider（如 DeepSeek）不得填这些字段，否则消费者会把它当积分。
	e2 := entry{lastOK: now, lastAttempt: now, status: statusOK, response: []byte(
		`{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"10.26","granted_balance":"0","topped_up_balance":"10.26"}]}`)}
	src2 := agent.BillingSource{Provider: providerDeepSeek, BaseURL: officialBaseURL}
	st2 := stateFrom(e2, src2, now, 60*time.Second)
	if st2.AmountValue != 0 || st2.ExpiringValue != 0 || st2.Schedule != nil {
		t.Errorf("余额型 provider 不应写积分字段: %+v", st2)
	}
}

func TestStateFromKeepsAmountEmptyWhenCreditsPayloadIsBroken(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.Local)
	// code != 0：parseCredits 失败。这条路径保留 FetchedAt（上次成功时刻），Amount 留空，
	// 所以上游只能用「Amount 为空」判断「这一帧没有可发布的数字」—— 只看 FetchedAt 会发布假 0。
	e := entry{lastOK: now, lastAttempt: now, status: statusOK, response: []byte(`{"summary":{"code":7}}`)}
	src := agent.BillingSource{
		Provider: providerCodeBuddy,
		BaseURL:  "https://www.workbuddy.cn", UID: "u-1",
	}

	st := stateFrom(e, src, now, 60*time.Second)
	if st.Amount != "" || st.AmountValue != 0 || st.Err == "" {
		t.Fatalf("解析失败时必须留空 Amount 并记录 Err: %+v", st)
	}
	if st.FetchedAt.IsZero() {
		t.Fatal("解析失败时 FetchedAt 仍会被设置，这正是上游必须靠 Amount 兜底的原因")
	}
	if st.Stale {
		t.Error("解析失败时 Stale 不置位，因此上游不能只看 Stale")
	}
	if len(st.Schedule) != 0 {
		t.Errorf("解析失败时不应有排期: %+v", st.Schedule)
	}
}
