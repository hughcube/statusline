package observe

import (
	"encoding/json"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hughcube/statusline/internal/agent"
)

// cbFrame is a realistic CodeBuddy Status payload: no quota, no account name.
const cbFrame = `{
	"hook_event_name": "Status",
	"session_id": "92c90ada-1c40-4b87-b1e2-3c9372b0f423",
	"session_name": "查询状态行脚本支持",
	"cwd": "C:/fixture/project",
	"workspace": {"current_dir": "C:/fixture/project", "project_dir": "C:/fixture/project"},
	"model": {"id": "deepseek-v4-flash", "display_name": "Deepseek-V4-Flash"},
	"version": "2.138.0",
	"context_window": {"used_percentage": 59.4, "remaining_percentage": 40.6}
}`

func cbSnapshot(total, expiring float64) *CreditsSnap {
	return &CreditsSnap{
		Total:       total,
		Expiring24h: expiring,
		FetchedAt:   "2026-12-01T08:29:00Z",
		Expiries: []ExpiryDay{
			{Date: "2026-12-05", Amount: 75},
			{Date: "2026-12-09", Amount: 100},
		},
	}
}

func readObsFile(t *testing.T, path string) CodeBuddyObs {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取观测文件失败: %v", err)
	}
	var got CodeBuddyObs
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("观测文件不是合法 JSON: %v\n%s", err, raw)
	}
	return got
}

func TestAllowedSpecParsing(t *testing.T) {
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE", "")
	t.Setenv("STATUSLINE_OBSERVE_AGY", "")
	t.Setenv("STATUSLINE_OBSERVE_CB", "")

	cases := []struct {
		spec  string
		agent string
		want  bool
	}{
		{"", "codebuddy", false},
		{"0", "codebuddy", false},
		{"false", "codebuddy", false},
		{"nonsense", "codebuddy", false},
		{"all", "codebuddy", true},
		{"all", "antigravity", true},
		{"1", "antigravity", true},
		{"*", "codebuddy", true},
		{"cb", "codebuddy", true},
		{"cb", "antigravity", false},
		{"agy", "antigravity", true},
		{"agy", "codebuddy", false},
		{"cb,agy", "antigravity", true},
		{"agy,cb", "codebuddy", true},
		{" CB , AGY ", "codebuddy", true},
		{"codebuddy", "codebuddy", true},
		{"workbuddy", "codebuddy", true},
		{"antigravity", "antigravity", true},
	}
	for _, tc := range cases {
		if got := Allowed(tc.agent, tc.spec); got != tc.want {
			t.Errorf("Allowed(%q, %q) = %v, want %v", tc.agent, tc.spec, got, tc.want)
		}
	}

	if got := Merge("", "cb"); got != "cb" {
		t.Errorf("Merge 空 spec = %q", got)
	}
	if got := Merge("agy", "cb"); got != "agy,cb" {
		t.Errorf("Merge = %q", got)
	}
	if !Allowed("antigravity", Merge("agy", "cb")) || !Allowed("codebuddy", Merge("agy", "cb")) {
		t.Error("合并后的 spec 必须同时覆盖两个 agent")
	}
}

func TestAllowedEnvironmentSources(t *testing.T) {
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE", "")
	t.Setenv("STATUSLINE_OBSERVE_AGY", "")
	t.Setenv("STATUSLINE_OBSERVE_CB", "")

	// 通用环境变量：一次打开全部
	t.Setenv("STATUSLINE_OBSERVE", "1")
	if !Allowed("codebuddy", "") || !Allowed("antigravity", "") {
		t.Fatal("STATUSLINE_OBSERVE=1 应打开所有支持的 agent")
	}

	// 通用环境变量也能只点名一个
	t.Setenv("STATUSLINE_OBSERVE", "agy")
	if Allowed("codebuddy", "") {
		t.Fatal("STATUSLINE_OBSERVE=agy 不得打开 codebuddy")
	}
	if !Allowed("antigravity", "") {
		t.Fatal("STATUSLINE_OBSERVE=agy 应打开 antigravity")
	}

	// 旧的 per-agent 变量仍然独立生效
	t.Setenv("STATUSLINE_OBSERVE", "")
	t.Setenv("STATUSLINE_OBSERVE_CB", "on")
	if !Allowed("codebuddy", "") {
		t.Fatal("STATUSLINE_OBSERVE_CB 仍必须生效")
	}
	if Allowed("antigravity", "") {
		t.Fatal("STATUSLINE_OBSERVE_CB 不得影响 antigravity")
	}

	// 测试模式压倒一切
	t.Setenv("STATUSLINE_TESTING", "1")
	if Allowed("codebuddy", "all") || Allowed("antigravity", "all") {
		t.Fatal("STATUSLINE_TESTING=1 必须无条件关闭")
	}
}

func TestRecordCodeBuddyWritesCredits(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)

	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u-8888", Account: "泽"},
		agent.Parse([]byte(cbFrame)), cbSnapshot(3660.024, 75.5), now)

	path := CodeBuddyObservationPath(cacheDir, "u-8888")
	got := readObsFile(t, path)

	if got.Source != "statusline" {
		t.Errorf("source = %q, want statusline", got.Source)
	}
	if got.UID != "u-8888" || got.Account != "泽" {
		t.Errorf("身份字段错误: %+v", got)
	}
	if got.Version != "2.138.0" {
		t.Errorf("version = %q", got.Version)
	}
	if got.CapturedAt != "2026-12-01T08:30:00Z" {
		t.Errorf("captured_at = %q, want UTC RFC3339", got.CapturedAt)
	}
	if got.Model == nil || got.Model.DisplayName != "Deepseek-V4-Flash" || got.Model.ID != "deepseek-v4-flash" {
		t.Errorf("model = %+v", got.Model)
	}
	if got.Credits == nil {
		t.Fatal("credits 缺失")
	}
	if math.Abs(got.Credits.Total-3660.02) > 1e-9 {
		t.Errorf("total = %v, want 3660.02（保留两位小数）", got.Credits.Total)
	}
	if got.Credits.Expiring24h != 75.5 {
		t.Errorf("expiring_24h = %v", got.Credits.Expiring24h)
	}
	if len(got.Credits.Expiries) != 2 || got.Credits.Expiries[1].Date != "2026-12-09" {
		t.Errorf("expiries = %+v", got.Credits.Expiries)
	}
	if got.Quota != nil {
		t.Errorf("载荷没有 rate_limits 时不应写 quota: %+v", got.Quota)
	}

	// 契约：schema 里只允许出现这些键。新增字段必须显式改这条断言，
	// 否则日后塞进 token / 路径之类的东西不会有人发现。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	var keys map[string]any
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("非法 JSON: %v", err)
	}
	var gotKeys []string
	for k := range keys {
		gotKeys = append(gotKeys, k)
	}
	sort.Strings(gotKeys)
	want := []string{"account", "captured_at", "credits", "model", "source", "uid", "version"}
	if strings.Join(gotKeys, ",") != strings.Join(want, ",") {
		t.Fatalf("顶层键 = %v, want %v", gotKeys, want)
	}

	// 嵌套 schema 同样冻结：字段改名 / 新增都必须先改这条断言，跨工具契约才不会悄悄变形。
	credits, ok := keys["credits"].(map[string]any)
	if !ok {
		t.Fatalf("credits 不是对象: %T", keys["credits"])
	}
	var gotCredits []string
	for k := range credits {
		gotCredits = append(gotCredits, k)
	}
	sort.Strings(gotCredits)
	wantCredits := []string{"expiries", "expiring_24h", "fetched_at", "total"}
	if strings.Join(gotCredits, ",") != strings.Join(wantCredits, ",") {
		t.Fatalf("credits 键 = %v, want %v", gotCredits, wantCredits)
	}
	items, ok := credits["expiries"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("expiries 必须是数组（带排期时非空）: %v", credits["expiries"])
	}
	first, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("expiries 元素不是对象: %T", items[0])
	}
	var gotElem []string
	for k := range first {
		gotElem = append(gotElem, k)
	}
	sort.Strings(gotElem)
	if strings.Join(gotElem, ",") != "amount,date" {
		t.Fatalf("expiries 元素键 = %v, want [amount date]", gotElem)
	}

	// 没有排期时必须写成 []，不能缺键（缺键会让消费方猜「没排期」还是「没上报」）。
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u-empty"}, agent.Parse([]byte(cbFrame)),
		&CreditsSnap{Total: 1, FetchedAt: "2026-12-01T08:29:00Z"}, now)
	rawEmpty, err := os.ReadFile(CodeBuddyObservationPath(cacheDir, "u-empty"))
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	quote := string(rune(34)) // 避免在测试源码里写转义引号
	if !strings.Contains(string(rawEmpty), quote+"expiries"+quote+": []") {
		t.Fatalf("空排期必须写成 []:\n%s", rawEmpty)
	}
}

func TestRecordCodeBuddyNeedsAttributableUID(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	frame := agent.Parse([]byte(cbFrame))

	for _, uid := range []string{"", "   ", "\t"} {
		RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: uid}, frame, cbSnapshot(10, 0), now)
	}
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, nil, cbSnapshot(10, 0), now)
	RecordCodeBuddy("", CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(10, 0), now)

	entries, _ := filepath.Glob(filepath.Join(cacheDir, "observations", "codebuddy", "*.json"))
	if len(entries) != 0 {
		t.Fatalf("无可归属身份时不得写文件: %v", entries)
	}
}

func TestRecordCodeBuddySkipsFramesWithoutData(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)

	// 首帧：积分缓存还没建立，载荷也没有 rate_limits。
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, agent.Parse([]byte(cbFrame)), nil, now)
	entries, _ := filepath.Glob(filepath.Join(cacheDir, "observations", "codebuddy", "*.json"))
	if len(entries) != 0 {
		t.Fatalf("没有任何实质数据时不得写文件: %v", entries)
	}

	// 只有重置时间、没有用量：同样不算数据，不许凭空写 0%。
	resetOnly := agent.Parse([]byte(`{"version":"2.138.0","rate_limits":{"five_hour":{"resets_at":1762473600}}}`))
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, resetOnly, nil, now)
	if entries, _ := filepath.Glob(filepath.Join(cacheDir, "observations", "codebuddy", "*.json")); len(entries) != 0 {
		t.Fatalf("只有重置时间时不得写文件: %v", entries)
	}

	// 同样的帧，但带上 quota：应当写。
	quotaFrame := agent.Parse([]byte(`{"version":"2.138.0","rate_limits":{"five_hour":{"used_percentage":10}}}`))
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, quotaFrame, nil, now)
	if readObsFile(t, CodeBuddyObservationPath(cacheDir, "u1")).UID != "u1" {
		t.Fatal("有 quota 时应当写文件")
	}
}

func TestCodeBuddyObservationPathSanitizes(t *testing.T) {
	cacheDir := t.TempDir()
	dir := filepath.Join(cacheDir, "observations", "codebuddy")

	plain := map[string]string{
		"u-8888":                "u-8888.json",
		"user_1.2-3":            "user_1.2-3.json",
		strings.Repeat("x", 64): strings.Repeat("x", 64) + ".json",
	}
	for uid, want := range plain {
		path := CodeBuddyObservationPath(cacheDir, uid)
		if filepath.Dir(path) != dir {
			t.Fatalf("uid %q 逃出了观测目录: %s", uid, path)
		}
		if filepath.Base(path) != want {
			t.Errorf("uid %q → %q, want %q", uid, filepath.Base(path), want)
		}
	}

	for _, uid := range []string{
		"../../etc/passwd",
		"a/b",
		"a\\b",
		"user@example.com",
		"泽",
		strings.Repeat("x", 65),
		"u1..u2",
	} {
		path := CodeBuddyObservationPath(cacheDir, uid)
		if filepath.Dir(path) != dir {
			t.Fatalf("uid %q 越界: %s", uid, path)
		}
		base := filepath.Base(path)
		if !strings.HasPrefix(base, "u-") || len(base) != len("u-")+16+len(".json") {
			t.Errorf("uid %q 应换成哈希文件名, got %q", uid, base)
		}
		if strings.ContainsAny(base, "/\\") {
			t.Errorf("哈希文件名仍含分隔符: %q", base)
		}
	}

	// 跨语言固定向量：ai-codebuddy(codebuddy.py) 的 _obs_key 对同一 uid 必须算出
	// 同一个文件名。两边各自用同一组向量断言，规则一漂移就会有一侧变红。
	vectors := map[string]string{
		"泽":                     "u-02de3d45c5f5706a.json",
		" user@example.com ":    "u-bef01ff52b38595d.json",
		"a@b.com":               "u-d7b49c35a8da53c0.json",
		"  U-1  ":               "u-2ea345f5884378f6.json", // 大写不行：Windows/macOS 大小写不敏感
		"ABC":                   "u-75e2173cdd8f4051.json",
		"con":                   "u-1bdae69c2bbe5de9.json", // DOS 保留名
		"u-0123456789abcdef":    "u-732ee84c181bd1c6.json", // 与哈希名同形，必须再哈希
		strings.Repeat("x", 65): "u-f105db4f5fc26cdc.json",
		"../x":                  "u-fe314b45086a460d.json",
	}
	for uid, want := range vectors {
		if got := filepath.Base(CodeBuddyObservationPath(cacheDir, uid)); got != want {
			t.Errorf("uid %q → %q, want %q", uid, got, want)
		}
	}

	// 同一 uid 必须始终落到同一文件，否则消费者的 join 会随机漂移。
	if CodeBuddyObservationPath(cacheDir, "泽") != CodeBuddyObservationPath(cacheDir, "泽") {
		t.Fatal("哈希文件名不稳定")
	}
	if CodeBuddyObservationPath(cacheDir, "泽") == CodeBuddyObservationPath(cacheDir, "海") {
		t.Fatal("不同 uid 撞到了同一文件")
	}
	if CodeBuddyObservationPath(cacheDir, "u-8888") == CodeBuddyObservationPath(cacheDir, "u-8889") {
		t.Fatal("普通 uid 不应互相覆盖")
	}
}

func TestRecordCodeBuddyThrottlePolicy(t *testing.T) {
	cacheDir := t.TempDir()
	frame := agent.Parse([]byte(cbFrame))
	path := CodeBuddyObservationPath(cacheDir, "u1")
	base := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)

	capturedAt := func() string { return readObsFile(t, path).CapturedAt }

	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(100, 0), base)
	if got := capturedAt(); got != "2026-12-01T08:30:00Z" {
		t.Fatalf("首帧应写盘, captured_at=%q", got)
	}

	// 5 秒强制冷却内即使数字变了也不写。
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(50, 0), base.Add(3*time.Second))
	if got := capturedAt(); got != "2026-12-01T08:30:00Z" {
		t.Fatalf("冷却期内不应写盘, captured_at=%q", got)
	}

	// 冷却之后、心跳之前：数字变了就立刻写。
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(50, 0), base.Add(10*time.Second))
	if got := capturedAt(); got != "2026-12-01T08:30:10Z" {
		t.Fatalf("积分变化应触发写盘, captured_at=%q", got)
	}

	// 没有变化：压制。
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(50, 0), base.Add(20*time.Second))
	if got := capturedAt(); got != "2026-12-01T08:30:10Z" {
		t.Fatalf("无变化不应写盘, captured_at=%q", got)
	}

	// 心跳：一分钟一次，保证消费者能看出「这条还活着」。
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(50, 0), base.Add(70*time.Second))
	if got := capturedAt(); got != "2026-12-01T08:31:10Z" {
		t.Fatalf("心跳未写盘, captured_at=%q", got)
	}

	// 重取时间变化（后台 worker 刚刷新过）也算实质变化。
	changed := cbSnapshot(50, 0)
	changed.FetchedAt = "2026-12-01T08:31:00Z"
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, changed, base.Add(80*time.Second))
	if got := capturedAt(); got != "2026-12-01T08:31:20Z" {
		t.Fatalf("fetched_at 变化应触发写盘, captured_at=%q", got)
	}
}

func TestCodeBuddyChangedMatrix(t *testing.T) {
	base := func() *CodeBuddyObs {
		return &CodeBuddyObs{
			CapturedAt: "2026-12-01T08:30:00Z",
			Source:     "statusline",
			UID:        "u1",
			Account:    "泽",
			Version:    "2.138.0",
			Model:      &ModelInfo{ID: "m", DisplayName: "M", Effort: "high"},
			Credits:    cbSnapshot(100, 20),
			Quota: &QuotaWindows{
				FiveHour: &QuotaWindow{UsedPercent: 10, ResetsAt: "2026-12-01T11:00:00Z"},
				SevenDay: &QuotaWindow{UsedPercent: 20, ResetsAt: "2026-12-08T00:00:00Z"},
			},
		}
	}

	tests := []struct {
		name    string
		mutate  func(o *CodeBuddyObs)
		changed bool
	}{
		{"完全相同", func(o *CodeBuddyObs) {}, false},
		{"只有 captured_at 不同", func(o *CodeBuddyObs) { o.CapturedAt = "2026-12-01T09:00:00Z" }, false},
		{"积分掉 1", func(o *CodeBuddyObs) { o.Credits.Total = 99 }, true},
		{"积分差 0.4（噪声）", func(o *CodeBuddyObs) { o.Credits.Total = 100.4 }, false},
		{"24h 内作废变化", func(o *CodeBuddyObs) { o.Credits.Expiring24h = 40 }, true},
		{"重取时间变化", func(o *CodeBuddyObs) { o.Credits.FetchedAt = "2026-12-01T08:31:00Z" }, true},
		{"转为陈旧", func(o *CodeBuddyObs) { o.Credits.Stale = true }, true},
		{"错误信息变化", func(o *CodeBuddyObs) { o.Credits.Error = "http 500" }, true},
		{"到期档增减", func(o *CodeBuddyObs) { o.Credits.Expiries = o.Credits.Expiries[:1] }, true},
		{"到期额度变化", func(o *CodeBuddyObs) { o.Credits.Expiries[0].Amount = 76 }, true},
		{"积分整体消失", func(o *CodeBuddyObs) { o.Credits = nil }, true},
		{"模型变化", func(o *CodeBuddyObs) { o.Model.DisplayName = "Other" }, true},
		{"模型消失", func(o *CodeBuddyObs) { o.Model = nil }, true},
		{"版本变化", func(o *CodeBuddyObs) { o.Version = "2.139.0" }, true},
		{"账号名变化", func(o *CodeBuddyObs) { o.Account = "海" }, true},
		{"5h 用量变化", func(o *CodeBuddyObs) { o.Quota.FiveHour.UsedPercent = 12 }, true},
		{"5h 用量噪声", func(o *CodeBuddyObs) { o.Quota.FiveHour.UsedPercent = 10.4 }, false},
		{"重置时间挪了 2 分钟", func(o *CodeBuddyObs) { o.Quota.FiveHour.ResetsAt = "2026-12-01T11:02:00Z" }, true},
		{"重置时间挪了 5 秒", func(o *CodeBuddyObs) { o.Quota.FiveHour.ResetsAt = "2026-12-01T11:00:05Z" }, false},
		{"周窗口消失", func(o *CodeBuddyObs) { o.Quota.SevenDay = nil }, true},
		{"quota 整体消失", func(o *CodeBuddyObs) { o.Quota = nil }, true},
		{"uid 变化", func(o *CodeBuddyObs) { o.UID = "u2" }, true},
	}

	for _, tc := range tests {
		prev := base()
		next := base()
		tc.mutate(next)
		if got := codeBuddyChanged(prev, next); got != tc.changed {
			t.Errorf("%s: changed=%v, want %v", tc.name, got, tc.changed)
		}
	}
}

func TestRecordCodeBuddyQuotaPassthrough(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	frame := agent.Parse([]byte(`{
		"hook_event_name": "Status",
		"version": "2.199.0",
		"rate_limits": {
			"five_hour": {"used_percentage": 23.5, "resets_at": 1762473600},
			"seven_day": {"used_percentage": 141.2, "resets_in_seconds": 86400}
		}
	}`))

	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, nil, now)
	got := readObsFile(t, CodeBuddyObservationPath(cacheDir, "u1"))
	if got.Quota == nil || got.Quota.FiveHour == nil || got.Quota.SevenDay == nil {
		t.Fatalf("quota 丢失: %+v", got.Quota)
	}
	if got.Quota.FiveHour.UsedPercent != 23.5 {
		t.Errorf("5h 用量 = %v", got.Quota.FiveHour.UsedPercent)
	}
	if got.Quota.FiveHour.ResetsAt != "2025-11-07T00:00:00Z" {
		t.Errorf("resets_at = %q", got.Quota.FiveHour.ResetsAt)
	}
	if got.Quota.SevenDay.UsedPercent != 100 {
		t.Errorf("超过 100%% 必须夹紧, got %v", got.Quota.SevenDay.UsedPercent)
	}
	if got.Quota.SevenDay.ResetsAt != "2026-12-02T08:30:00Z" {
		t.Errorf("resets_in_seconds 未换算: %q", got.Quota.SevenDay.ResetsAt)
	}
	if got.Credits != nil {
		t.Errorf("没有积分缓存时不应编造 credits: %+v", got.Credits)
	}
}

func TestQuotaWindowAcceptsEpochAndRFC3339Reset(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	epoch := agent.Parse([]byte(`{"rate_limits":{"five_hour":{"used_percentage":10,"resets_at":1762473600}}}`))
	if q := extractRateLimits(epoch, now); q == nil || q.FiveHour.ResetsAt != "2025-11-07T00:00:00Z" {
		t.Fatalf("epoch 形式解析失败: %+v", q)
	}
	iso := agent.Parse([]byte(`{"rate_limits":{"five_hour":{"used_percentage":10,"resets_at":"2026-12-01T11:00:00+08:00"}}}`))
	if q := extractRateLimits(iso, now); q == nil || q.FiveHour.ResetsAt != "2026-12-01T03:00:00Z" {
		t.Fatalf("RFC3339 形式应被换算成 UTC: %+v", q)
	}
	// 没有用量就没有窗口：只有重置时间不算数据。
	bare := agent.Parse([]byte(`{"rate_limits":{"five_hour":{"resets_at":1762473600}}}`))
	if q := extractRateLimits(bare, now); q != nil {
		t.Fatalf("没有 used_percentage 时不得编造窗口: %+v", q)
	}
}

func TestNormalizeCreditsClampsNumbers(t *testing.T) {
	in := &CreditsSnap{
		Total:       math.NaN(),
		Expiring24h: math.Inf(1),
		Stale:       true,
		FetchedAt:   "  2026-12-01T08:29:00Z ",
		Error:       "  boom ",
		Expiries: []ExpiryDay{
			{Date: "2026-12-05", Amount: -3},
			{Date: "  ", Amount: 10},
			{Date: "2026-12-09", Amount: 1.239},
			{Date: "2026-12-10", Amount: math.Inf(1)},
		},
	}
	out := normalizeCredits(in)
	if out.Total != 0 || out.Expiring24h != 0 {
		t.Errorf("NaN/Inf 必须归零: %+v", out)
	}
	if out.FetchedAt != "2026-12-01T08:29:00Z" || out.Error != "boom" {
		t.Errorf("字符串未裁剪: %+v", out)
	}
	if !out.Stale {
		t.Error("stale 丢失")
	}
	if len(out.Expiries) != 1 || out.Expiries[0].Date != "2026-12-09" || out.Expiries[0].Amount != 1.24 {
		t.Errorf("到期档过滤错误: %+v", out.Expiries)
	}
	// 离谱量级必须夹紧：消费端会按内容算列宽，1e30 能把整张表撑歪。
	huge := normalizeCredits(&CreditsSnap{Total: 1e30, Expiring24h: 1e300})
	if huge.Total != maxSaneAmount || huge.Expiring24h != maxSaneAmount {
		t.Errorf("超大值未夹紧: %+v", huge)
	}
	if normalizeCredits(nil) != nil {
		t.Error("nil 输入应返回 nil")
	}
}

func TestRecordCodeBuddyRewritesCorruptFile(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	path := CodeBuddyObservationPath(cacheDir, "u1")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("}{ not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, agent.Parse([]byte(cbFrame)), cbSnapshot(7, 0), now)
	if got := readObsFile(t, path); got.Credits == nil || got.Credits.Total != 7 {
		t.Fatalf("损坏文件应被覆盖: %+v", got)
	}
}

func TestRecordCodeBuddySurvivesUnwritableTarget(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// cacheDir 的父路径是个普通文件 → MkdirAll 必然失败。
	RecordCodeBuddy(filepath.Join(blocker, "cache"), CodeBuddyIdentity{UID: "u1"},
		agent.Parse([]byte(cbFrame)), cbSnapshot(7, 0), time.Now())
	// 走到这里就说明没有 panic，也不会留下半截文件。
}

func TestRecordCodeBuddyConcurrentWritesStayValid(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	frame := agent.Parse([]byte(cbFrame))
	path := CodeBuddyObservationPath(cacheDir, "u1")

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(float64(i), 0), now)
		}(i)
	}
	wg.Wait()

	got := readObsFile(t, path)
	if got.Credits == nil || got.Credits.Total < 0 || got.Credits.Total > 23 {
		t.Fatalf("并发写坏了文件: %+v", got.Credits)
	}
	tmp, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.tmp*"))
	if len(tmp) != 0 {
		t.Fatalf("残留临时文件: %v", tmp)
	}
}

func TestCodeBuddyAndAntigravityChannelsStaySeparate(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)

	agy := agent.Parse([]byte(`{"product":"antigravity","email":"a@b.com","quota":{"gemini-5h":{"remaining_fraction":0.5}}}`))
	RecordAntigravity(cacheDir, agy, now)
	before, err := os.ReadFile(ObservationPath(cacheDir, "a@b.com"))
	if err != nil {
		t.Fatalf("antigravity 观测应已写入: %v", err)
	}

	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "a@b.com"}, agent.Parse([]byte(cbFrame)), cbSnapshot(5, 0), now)
	after, err := os.ReadFile(ObservationPath(cacheDir, "a@b.com"))
	if err != nil {
		t.Fatalf("antigravity 观测被破坏: %v", err)
	}
	if string(before) != string(after) {
		t.Fatal("codebuddy 观测改写了 antigravity 的目录")
	}
	if _, err := os.Stat(CodeBuddyObservationPath(cacheDir, "a@b.com")); err != nil {
		t.Fatalf("codebuddy 观测缺失: %v", err)
	}
}

// FuzzRecordCodeBuddy asserts the channel can never write outside its own
// directory or produce an unparseable file, whatever the host sends.
func FuzzRecordCodeBuddy(f *testing.F) {
	f.Add([]byte(cbFrame), "u1", 100.0, "")
	f.Add([]byte(`{"rate_limits":{"five_hour":{"used_percentage":5,"resets_at":1}}}`), "泽", 0.0, "boom")
	f.Add([]byte("{}"), "", 0.0, "")
	f.Add([]byte("not json"), "../../x", -5.0, "err")
	f.Add([]byte(cbFrame), strings.Repeat("y", 200), 1.5, "")

	f.Fuzz(func(t *testing.T, raw []byte, uid string, total float64, errMsg string) {
		cacheDir := t.TempDir()
		now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
		snap := &CreditsSnap{Total: total, Error: errMsg, FetchedAt: "2026-12-01T08:29:00Z"}
		RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: uid, Account: uid}, agent.Parse(raw), snap, now)

		want := filepath.Join(cacheDir, "observations", "codebuddy")
		// 扫整个 cacheDir（而不是只 glob 目标目录）：真发生路径逃逸时，
		// 只扫目标目录反而什么都看不到。
		var files []string
		err := filepath.WalkDir(cacheDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			files = append(files, p)
			return nil
		})
		if err != nil {
			t.Fatalf("walk: %v", err)
		}
		for _, f := range files {
			if filepath.Dir(f) != want {
				t.Fatalf("观测写到了观测目录之外: %s", f)
			}
			readObsFile(t, f)
		}
	})
}

func TestRecordCodeBuddyRewritesFutureStampedFile(t *testing.T) {
	cacheDir := t.TempDir()
	frame := agent.Parse([]byte(cbFrame))
	base := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	path := CodeBuddyObservationPath(cacheDir, "u1")

	// 先落一份「未来」记录（模拟休眠唤醒 / NTP 校正后的时钟回拨）。
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(10, 0), base.Add(time.Hour))
	if got := readObsFile(t, path).CapturedAt; got != "2026-12-01T09:30:00Z" {
		t.Fatalf("初始写入失败: %q", got)
	}

	// 回拨之后必须立刻重写，而不是把这个文件冻结到 09:30 才动。
	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"}, frame, cbSnapshot(10, 0), base)
	if got := readObsFile(t, path).CapturedAt; got != "2026-12-01T08:30:00Z" {
		t.Fatalf("时钟回拨后应立即重写, got %q", got)
	}
}
