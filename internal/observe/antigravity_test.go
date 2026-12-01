package observe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hughcube/statusline/internal/agent"
)

func TestEnabledOptInAndTestingGate(t *testing.T) {
	t.Setenv("STATUSLINE_TESTING", "")
	t.Setenv("STATUSLINE_OBSERVE_AGY", "")

	if EnabledFor("antigravity", false) {
		t.Fatal("expected EnabledFor(antigravity,false) to default to false")
	}
	if !EnabledFor("antigravity", true) {
		t.Fatal("expected EnabledFor(antigravity,true) to enable recording")
	}

	for _, val := range []string{"1", "true", "YES", "on"} {
		t.Setenv("STATUSLINE_OBSERVE_AGY", val)
		if !EnabledFor("antigravity", false) {
			t.Fatalf("expected STATUSLINE_OBSERVE_AGY=%q to enable recording", val)
		}
	}

	t.Setenv("STATUSLINE_TESTING", "1")
	if EnabledFor("antigravity", true) {
		t.Fatal("expected STATUSLINE_TESTING=1 to suppress recording even with flag")
	}
}

func TestRecordAntigravityWritesAndThrottles(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Date(2026, 12, 1, 6, 30, 0, 0, time.UTC)

	p := agent.Parse([]byte(`{
		"product": "antigravity",
		"email": "user@example.com",
		"plan_tier": "Google AI Pro",
		"version": "1.5.10",
		"model": {"id": "Gemini 3.8 Flash (High)", "display_name": "Gemini 3.8 Flash (High)", "effort": "high"},
		"quota": {
			"gemini-5h": {"remaining_fraction": 0.80, "reset_time": "2026-12-01T11:00:00Z", "reset_in_seconds": 16200},
			"gemini-weekly": {"remaining_fraction": 0.92, "reset_in_seconds": 86400}
		}
	}`))

	RecordAntigravity(cacheDir, p, now)
	path := ObservationPath(cacheDir, "user@example.com")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected observation file to be created: %v", err)
	}

	var got AntigravityObs
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if got.Source != "statusline" || got.Email != "user@example.com" {
		t.Fatalf("unexpected metadata: %+v", got)
	}
	if got.CapturedAt != "2026-12-01T06:30:00Z" {
		t.Fatalf("unexpected captured_at: %q", got.CapturedAt)
	}
	if got.Model == nil || got.Model.DisplayName != "Gemini 3.8 Flash (High)" {
		t.Fatalf("unexpected model: %+v", got.Model)
	}
	if rt, _ := got.Quota["gemini-weekly"]["reset_time"].(string); rt != "2026-12-02T06:30:00Z" {
		t.Fatalf("expected computed reset_time for gemini-weekly, got %q", rt)
	}

	// Within minWriteInterval and unchanged quota -> skipped.
	RecordAntigravity(cacheDir, p, now.Add(20*time.Second))
	raw2, _ := os.ReadFile(path)
	var got2 AntigravityObs
	_ = json.Unmarshal(raw2, &got2)
	if got2.CapturedAt != got.CapturedAt {
		t.Fatalf("expected throttled write to preserve captured_at %q, got %q", got.CapturedAt, got2.CapturedAt)
	}

	// Significant quota drop after minForceInterval -> written immediately.
	pDrop := agent.Parse([]byte(`{
		"product": "antigravity",
		"email": "user@example.com",
		"plan_tier": "Google AI Pro",
		"quota": {
			"gemini-5h": {"remaining_fraction": 0.70, "reset_time": "2026-12-01T11:00:00Z"},
			"gemini-weekly": {"remaining_fraction": 0.90, "reset_in_seconds": 86390}
		}
	}`))
	RecordAntigravity(cacheDir, pDrop, now.Add(10*time.Second))
	raw3, _ := os.ReadFile(path)
	var got3 AntigravityObs
	_ = json.Unmarshal(raw3, &got3)
	if got3.CapturedAt != "2026-12-01T06:30:10Z" {
		t.Fatalf("expected quota drop to trigger immediate write, got %q", got3.CapturedAt)
	}

	// After minWriteInterval -> heartbeat refreshes captured_at.
	RecordAntigravity(cacheDir, pDrop, now.Add(75*time.Second))
	raw4, _ := os.ReadFile(path)
	var got4 AntigravityObs
	_ = json.Unmarshal(raw4, &got4)
	if got4.CapturedAt != "2026-12-01T06:31:15Z" {
		t.Fatalf("expected write after interval, got %q", got4.CapturedAt)
	}
}

func TestRecordAntigravityRejectsUnsafeEmailAndMissingQuota(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Now().UTC()

	badPayloads := []string{
		`{"product":"antigravity","email":"../evil@x.com","quota":{"gemini-weekly":{"remaining_fraction":1}}}`,
		`{"product":"antigravity","email":"bad/slash@x.com","quota":{"gemini-weekly":{"remaining_fraction":1}}}`,
		`{"product":"antigravity","email":"user@example.com"}`,
		`{"product":"antigravity","email":"user@example.com","quota":{}}`,
	}
	for _, raw := range badPayloads {
		RecordAntigravity(cacheDir, agent.Parse([]byte(raw)), now)
	}
	entries, _ := filepath.Glob(filepath.Join(cacheDir, "observations", "antigravity", "*.json"))
	if len(entries) != 0 {
		t.Fatalf("expected no files written for invalid payloads, got %v", entries)
	}
}

func TestRecordAntigravityRewritesFutureStampedFile(t *testing.T) {
	cacheDir := t.TempDir()
	base := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	p := agent.Parse([]byte(`{"product":"antigravity","email":"a@b.com","quota":{"gemini-5h":{"remaining_fraction":0.5}}}`))
	path := ObservationPath(cacheDir, "a@b.com")

	RecordAntigravity(cacheDir, p, base.Add(time.Hour))
	RecordAntigravity(cacheDir, p, base)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got AntigravityObs
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.CapturedAt != "2026-12-01T08:30:00Z" {
		t.Fatalf("时钟回拨后应立即重写, got %q", got.CapturedAt)
	}
}
