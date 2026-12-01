package observe

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hughcube/statusline/internal/agent"
)

func ageFile(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestPruneDirRemovesAbandonedTempsAndOldRecords(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

	staleTmp := filepath.Join(dir, "u1.json.tmp.123456")
	freshTmp := filepath.Join(dir, "u1.json.tmp.654321")
	oldRecord := filepath.Join(dir, "u1.json")
	freshRecord := filepath.Join(dir, "u2.json")
	otherFile := filepath.Join(dir, "notes.txt")
	subdir := filepath.Join(dir, "keepdir")

	ageFile(t, staleTmp, now.Add(-2*tmpMaxAge))
	ageFile(t, freshTmp, now.Add(-time.Minute))
	ageFile(t, oldRecord, now.Add(-recordMaxAge-time.Hour))
	ageFile(t, freshRecord, now.Add(-time.Hour))
	ageFile(t, otherFile, now.Add(-48*time.Hour))
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}

	pruneDir(dir, now)

	if exists(staleTmp) {
		t.Error("超过 1 小时的 *.tmp.* 必须被清理")
	}
	if !exists(freshTmp) {
		t.Error("正在写的 *.tmp.* 不得被清理")
	}
	if exists(oldRecord) {
		t.Error("超过 30 天的观测记录必须被清理")
	}
	if !exists(freshRecord) {
		t.Error("新鲜记录不得被清理")
	}
	if !exists(otherFile) {
		t.Error("非观测文件不得被碰")
	}
	if !exists(subdir) {
		t.Error("子目录不得被碰")
	}
}

func TestPruneDirIsThrottledPerDirectory(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

	pruneDir(dir, now) // 这一帧登记目录

	stale := filepath.Join(dir, "late.json.tmp.1")
	ageFile(t, stale, now.Add(-3*time.Hour))

	pruneDir(dir, now.Add(time.Minute)) // 一小时内：不再扫盘
	if !exists(stale) {
		t.Fatal("同一个目录一小时内不得重复扫描")
	}

	pruneDir(dir, now.Add(2*time.Hour)) // 超过间隔：恢复扫描
	if exists(stale) {
		t.Fatal("超过间隔后应重新清理")
	}
}

func TestWriteTriggersPrune(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	dir := filepath.Join(cacheDir, obsRootDir, obsCodeBuddyDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	staleTmp := filepath.Join(dir, "leftover.json.tmp.999")
	ageFile(t, staleTmp, now.Add(-5*time.Hour))

	RecordCodeBuddy(cacheDir, CodeBuddyIdentity{UID: "u1"},
		agent.Parse([]byte(cbFrame)), cbSnapshot(10, 0), now)

	if exists(staleTmp) {
		t.Fatal("写盘时应顺手清掉上次被杀进程留下的临时文件")
	}
	if !exists(CodeBuddyObservationPath(cacheDir, "u1")) {
		t.Fatal("正常写入不应被清理逻辑影响")
	}
}
