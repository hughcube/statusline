package observe

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hughcube/statusline/internal/agent"
)

const (
	obsAgentDir     = "antigravity"
	fracDeltaThresh = 0.005
	emailMaxLen     = 128
	maxResetSeconds = 366 * 24 * 60 * 60
)

// AntigravityObs is the schema written to
// <cacheDir>/observations/antigravity/<email>.json.
type AntigravityObs struct {
	CapturedAt string                    `json:"captured_at"`
	Source     string                    `json:"source"`
	Email      string                    `json:"email"`
	PlanTier   string                    `json:"plan_tier,omitempty"`
	Version    string                    `json:"version,omitempty"`
	Model      *ModelInfo                `json:"model,omitempty"`
	Quota      map[string]map[string]any `json:"quota"`
}

// RecordAntigravity extracts email + quota from p and atomically writes an
// observation file under <cacheDir>/observations/antigravity/<email>.json.
// Writes are throttled so repeated frames do not cause redundant disk I/O.
func RecordAntigravity(cacheDir string, p *agent.Payload, now time.Time) {
	if cacheDir == "" || p == nil {
		return
	}
	email := strings.TrimSpace(p.Str("email"))
	if !isSafeEmail(email) {
		return
	}
	rawQuota, ok := p.Get("quota").(map[string]any)
	if !ok || len(rawQuota) == 0 {
		return
	}

	quota := normalizeQuota(rawQuota, now)
	if len(quota) == 0 {
		return
	}

	obs := AntigravityObs{
		CapturedAt: now.UTC().Format(time.RFC3339),
		Source:     "statusline",
		Email:      email,
		PlanTier:   strings.TrimSpace(p.Str("plan_tier")),
		Version:    strings.TrimSpace(p.Str("version")),
		Model:      extractModel(p),
		Quota:      quota,
	}

	path := ObservationPath(cacheDir, email)
	if shouldSkipWrite(path, &obs, now) {
		return
	}
	writeAtomicJSON(path, &obs)
}

// ObservationPath returns the observation file path for an Antigravity email.
func ObservationPath(cacheDir, email string) string {
	return filepath.Join(cacheDir, obsRootDir, obsAgentDir, email+".json")
}

func isSafeEmail(email string) bool {
	if email == "" || len(email) > emailMaxLen || !strings.Contains(email, "@") {
		return false
	}
	if strings.HasSuffix(email, ".") || strings.HasSuffix(email, " ") {
		return false
	}
	if strings.ContainsAny(email, `/\:*?"<>|`) || strings.Contains(email, "..") {
		return false
	}
	if isDeviceName(email) {
		return false
	}
	for _, r := range email {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func normalizeQuota(raw map[string]any, now time.Time) map[string]map[string]any {
	out := make(map[string]map[string]any, len(raw))
	for k, v := range raw {
		m, ok := v.(map[string]any)
		if !ok || len(m) == 0 {
			continue
		}
		bucket := make(map[string]any, len(m)+1)
		for bk, bv := range m {
			bucket[bk] = bv
		}
		if rt, _ := bucket["reset_time"].(string); strings.TrimSpace(rt) == "" {
			if sec, ok := bucket["reset_in_seconds"].(float64); ok && sec > 0 && sec <= maxResetSeconds {
				bucket["reset_time"] = now.UTC().Add(time.Duration(sec) * time.Second).Format(time.RFC3339)
			}
		}
		out[k] = bucket
	}
	return out
}

func shouldSkipWrite(path string, next *AntigravityObs, now time.Time) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var prev AntigravityObs
	if err := json.Unmarshal(raw, &prev); err != nil {
		return false
	}
	prevAt, err := time.Parse(time.RFC3339, prev.CapturedAt)
	if err != nil {
		return false
	}
	age := now.Sub(prevAt)
	if age < -minForceInterval {
		// Clock moved backwards: rewrite instead of freezing the file until the
		// old timestamp catches up.
		return false
	}
	if age < 0 {
		age = 0
	}
	if age < minForceInterval {
		return true
	}
	if age >= minWriteInterval {
		return false
	}
	if prev.PlanTier != next.PlanTier || prev.Version != next.Version || !sameModel(prev.Model, next.Model) {
		return false
	}
	return !quotaChangedSignificantly(prev.Quota, next.Quota)
}

func quotaChangedSignificantly(prev, next map[string]map[string]any) bool {
	if len(prev) != len(next) {
		return true
	}
	for k, nb := range next {
		pb, ok := prev[k]
		if !ok {
			return true
		}
		nf, nok := nb["remaining_fraction"].(float64)
		pf, pok := pb["remaining_fraction"].(float64)
		if nok != pok || (nok && math.Abs(nf-pf) >= fracDeltaThresh) {
			return true
		}
		nrt, _ := nb["reset_time"].(string)
		prt, _ := pb["reset_time"].(string)
		if resetTimeChanged(prt, nrt) {
			return true
		}
	}
	return false
}

func resetTimeChanged(prev, next string) bool {
	if prev == next {
		return false
	}
	pt, perr := time.Parse(time.RFC3339, prev)
	nt, nerr := time.Parse(time.RFC3339, next)
	if perr == nil && nerr == nil {
		return math.Abs(nt.Sub(pt).Seconds()) >= 60
	}
	return true
}
