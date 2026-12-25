package observe

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hughcube/statusline/internal/agent"
)

// obsCodeBuddyDir is the per-agent folder under <cacheDir>/observations.
const obsCodeBuddyDir = "codebuddy"

// codeBuddyKeyMaxLen bounds a file name taken verbatim from the uid.
const codeBuddyKeyMaxLen = 64

// CodeBuddyIdentity is the account the frame belongs to.
//
// It always comes from the credential the host runs with (the JWT in
// CODEBUDDY_AUTH_TOKEN), never from the payload: the CodeBuddy payload does not
// name the account, and an observation nobody can attribute is useless. Account
// is already masked by the agent adapter when it is a phone number.
type CodeBuddyIdentity struct {
	UID     string
	Account string
}

// CodeBuddyObs is the schema written to
// <cacheDir>/observations/codebuddy/<key>.json.
//
// It is deliberately small and stable: consumers join on uid and read credits /
// quota, everything else is display or debugging material.
type CodeBuddyObs struct {
	CapturedAt string        `json:"captured_at"`
	Source     string        `json:"source"`
	UID        string        `json:"uid"`
	Account    string        `json:"account,omitempty"`
	Version    string        `json:"version,omitempty"`
	Model      *ModelInfo    `json:"model,omitempty"`
	Credits    *CreditsSnap  `json:"credits,omitempty"`
	Quota      *QuotaWindows `json:"quota,omitempty"`
}

// CreditsSnap is the credit pool the billing layer already cached this frame.
//
// Recording it is free: the number is read from a local file that the status
// bar renders anyway, so a consumer gets a live balance with no extra API call.
type CreditsSnap struct {
	Total       float64 `json:"total"`
	Expiring24h float64 `json:"expiring_24h,omitempty"`
	FetchedAt   string  `json:"fetched_at,omitempty"`
	Stale       bool    `json:"stale,omitempty"`
	Error       string  `json:"error,omitempty"`
	// Expiries is always present (possibly empty) whenever Credits is: a missing
	// key would leave a consumer guessing between "no schedule" and "was not
	// reported", and guessing is how a stale schedule gets reused.
	Expiries []ExpiryDay `json:"expiries"`
}

// ExpiryDay is one local calendar day on which credits lapse.
type ExpiryDay struct {
	Date   string  `json:"date"` // YYYY-MM-DD, local time
	Amount float64 `json:"amount"`
}

// QuotaWindows mirrors the rate-limit windows some hosts report.
//
// CodeBuddy does not report them today; the fields stay wired so the day it
// does, the observation channel needs no schema change.
type QuotaWindows struct {
	FiveHour *QuotaWindow `json:"five_hour,omitempty"`
	SevenDay *QuotaWindow `json:"seven_day,omitempty"`
}

// QuotaWindow is one rate-limit window: how much is used and when it resets.
type QuotaWindow struct {
	UsedPercent float64 `json:"used_percentage"`
	ResetsAt    string  `json:"resets_at,omitempty"`
}

// RecordCodeBuddy extracts identity + credits + quota from one frame and
// atomically writes an observation file under
// <cacheDir>/observations/codebuddy/<key>.json.
//
// Nothing is written when the frame carries no real data (a first frame before
// the credit cache exists and a payload without rate limits): a file that only
// repeats the uid would just burn a write every minute.
func RecordCodeBuddy(cacheDir string, id CodeBuddyIdentity, p *agent.Payload, cr *CreditsSnap, now time.Time) {
	if cacheDir == "" || p == nil {
		return
	}
	uid := strings.TrimSpace(id.UID)
	if uid == "" {
		return
	}

	obs := CodeBuddyObs{
		CapturedAt: now.UTC().Format(time.RFC3339),
		Source:     "statusline",
		UID:        uid,
		Account:    strings.TrimSpace(id.Account),
		Version:    strings.TrimSpace(p.Str("version")),
		Model:      extractModel(p),
		Credits:    normalizeCredits(cr),
		Quota:      extractRateLimits(p, now),
	}
	if obs.Credits == nil && obs.Quota == nil {
		return
	}

	path := CodeBuddyObservationPath(cacheDir, uid)
	if shouldSkipCodeBuddyWrite(path, &obs, now) {
		return
	}
	writeAtomicJSON(path, &obs)
}

// CodeBuddyObservationPath returns the observation file for a uid.
//
// The uid comes from a signed-in account, but it is still untrusted input: a
// value that is not a plain token is replaced by a domain-separated hash so no
// uid can ever escape the observation directory or collide with a directory
// name. Consumers scan the directory and index by the uid field, so the file
// name is a storage detail, not part of the contract.
func CodeBuddyObservationPath(cacheDir, uid string) string {
	return filepath.Join(cacheDir, obsRootDir, obsCodeBuddyDir, codeBuddyKey(uid)+".json")
}

// codeBuddyKey turns a uid into a safe file name, deterministically.
func codeBuddyKey(uid string) string {
	uid = strings.TrimSpace(uid)
	if isPlainKey(uid) {
		return uid
	}
	sum := sha256.Sum256([]byte("statusline:observe:codebuddy:" + uid))
	return "u-" + hex.EncodeToString(sum[:8])
}

// isPlainKey reports whether s is usable verbatim as a file name component.
//
// Three shapes are excluded even though they look harmless:
//   - "u-<16 hex>" is exactly what the hash fallback produces, so a uid of that
//     shape would overwrite another account's file;
//   - anything with an uppercase letter: Windows and macOS file systems are case
//     insensitive, so "ABC" and "abc" would share one file;
//   - DOS device names: writing CON.json happens to work today, which is not a
//     property every file system or consumer shares.
func isPlainKey(s string) bool {
	if s == "" || len(s) > codeBuddyKeyMaxLen || strings.Contains(s, "..") {
		return false
	}
	if strings.ToLower(s) != s || isHashShape(s) || isDeviceName(s) {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// isHashShape matches the fallback name this package generates.
func isHashShape(s string) bool {
	if len(s) != len("u-")+16 || !strings.HasPrefix(s, "u-") {
		return false
	}
	for _, r := range s[2:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// isDeviceName matches the reserved DOS names, with or without an extension.
func isDeviceName(s string) bool {
	base := s
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(base) == 4 {
		prefix := strings.ToUpper(base[:3])
		if (prefix == "COM" || prefix == "LPT") && base[3] >= '1' && base[3] <= '9' {
			return true
		}
	}
	return false
}

// normalizeCredits copies a snapshot with every number forced into a sane range,
// so a hostile or broken upstream value cannot poison the file.
func normalizeCredits(cr *CreditsSnap) *CreditsSnap {
	if cr == nil {
		return nil
	}
	out := &CreditsSnap{
		Total:       saneAmount(cr.Total),
		Expiring24h: saneAmount(cr.Expiring24h),
		FetchedAt:   strings.TrimSpace(cr.FetchedAt),
		Stale:       cr.Stale,
		Error:       strings.TrimSpace(cr.Error),
		Expiries:    []ExpiryDay{},
	}
	for _, e := range cr.Expiries {
		day := strings.TrimSpace(e.Date)
		amount := saneAmount(e.Amount)
		if day == "" || amount <= 0 {
			continue
		}
		out.Expiries = append(out.Expiries, ExpiryDay{Date: day, Amount: amount})
	}
	return out
}

// maxSaneAmount bounds a credit number. Anything larger is corrupt data, and a
// consumer that sizes a column from the value must never be pushed around by it.
const maxSaneAmount = 1e9

// saneAmount drops NaN / ±Inf / negatives, clamps to maxSaneAmount and rounds to
// two decimals, which is the precision the credits API reports.
func saneAmount(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > maxSaneAmount {
		v = maxSaneAmount
	}
	return math.Round(v*100) / 100
}

// extractRateLimits reads the rate-limit windows when the host reports them.
func extractRateLimits(p *agent.Payload, now time.Time) *QuotaWindows {
	out := &QuotaWindows{
		FiveHour: extractQuotaWindow(p, "five_hour", now),
		SevenDay: extractQuotaWindow(p, "seven_day", now),
	}
	if out.FiveHour == nil && out.SevenDay == nil {
		return nil
	}
	return out
}

// extractQuotaWindow reads one window; nil means "the host said nothing".
//
// A window without a used percentage is dropped on purpose: inventing "0% used"
// from a reset time alone would publish a number nobody measured.
func extractQuotaWindow(p *agent.Payload, name string, now time.Time) *QuotaWindow {
	used, hasUsed := p.Float("rate_limits", name, "used_percentage")
	if !hasUsed {
		return nil
	}
	w := &QuotaWindow{UsedPercent: sanePercent(used)}
	// resets_at is documented as unix seconds, but a host that switches to an
	// RFC3339 string must not silently lose the reset time: try the epoch form,
	// then the string form, then the relative form. Validate directly on time.Time
	// so a millisecond epoch (year 57820, which fails 4-digit RFC3339 re-parsing)
	// or a far-future timestamp is reliably dropped.
	var ts time.Time
	hasTS := false
	if reset := p.Int("rate_limits", name, "resets_at"); reset > 0 {
		ts = time.Unix(reset, 0).UTC()
		hasTS = true
	} else if raw := strings.TrimSpace(p.Str("rate_limits", name, "resets_at")); raw != "" {
		if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
			ts = parsed.UTC()
			hasTS = true
		}
	} else if sec := p.Int("rate_limits", name, "resets_in_seconds"); sec > 0 && sec <= 366*24*60*60 {
		ts = now.UTC().Add(time.Duration(sec) * time.Second)
		hasTS = true
	}
	// A millisecond timestamp read as seconds lands in the year 50000; publish
	// nothing rather than a reset time no window can ever reach.
	if hasTS {
		if ts.Year() >= 2000 && ts.Year() <= 9999 && !ts.After(now.UTC().AddDate(1, 0, 0)) {
			w.ResetsAt = ts.Format(time.RFC3339)
		}
	}
	return w
}

// sanePercent clamps a percentage into [0,100].
func sanePercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}

// shouldSkipCodeBuddyWrite reports whether the record on disk already says the
// same thing.
//
// Policy (shared with the Antigravity channel): never more than one write per
// minForceInterval, one heartbeat write per minWriteInterval, and anything in
// between only when the numbers actually moved.
func shouldSkipCodeBuddyWrite(path string, next *CodeBuddyObs, now time.Time) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var prev CodeBuddyObs
	if err := json.Unmarshal(raw, &prev); err != nil {
		return false
	}
	prevAt, err := time.Parse(time.RFC3339, prev.CapturedAt)
	if err != nil {
		return false
	}
	age := now.Sub(prevAt)
	if age < -minForceInterval {
		// A record stamped clearly in the future means the clock moved backwards
		// (resume from sleep, NTP correction). Skipping it as "too new" would
		// freeze this file until the old time catches up, so rewrite it.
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
	return !codeBuddyChanged(&prev, next)
}

// codeBuddyChanged reports whether two records differ in a way a consumer cares
// about. captured_at alone is not a difference: that is what the heartbeat is
// for.
func codeBuddyChanged(prev, next *CodeBuddyObs) bool {
	if prev.UID != next.UID || prev.Account != next.Account || prev.Version != next.Version {
		return true
	}
	if !sameModel(prev.Model, next.Model) || !sameQuota(prev.Quota, next.Quota) {
		return true
	}
	return !sameCredits(prev.Credits, next.Credits)
}

// sameModel compares the display metadata.
func sameModel(a, b *ModelInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.ID == b.ID && a.DisplayName == b.DisplayName && a.Effort == b.Effort
}

// sameCredits compares two credit snapshots; fracDeltaThresh is far too fine for
// a credit count, so a whole credit is the threshold.
func sameCredits(a, b *CreditsSnap) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.FetchedAt != b.FetchedAt || a.Stale != b.Stale || a.Error != b.Error {
		return false
	}
	if math.Abs(a.Total-b.Total) >= 1 || math.Abs(a.Expiring24h-b.Expiring24h) >= 1 {
		return false
	}
	if len(a.Expiries) != len(b.Expiries) {
		return false
	}
	for i := range a.Expiries {
		if a.Expiries[i].Date != b.Expiries[i].Date || math.Abs(a.Expiries[i].Amount-b.Expiries[i].Amount) >= 1 {
			return false
		}
	}
	return true
}

// sameQuota compares two rate-limit reports.
func sameQuota(a, b *QuotaWindows) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return sameQuotaWindow(a.FiveHour, b.FiveHour) && sameQuotaWindow(a.SevenDay, b.SevenDay)
}

// sameQuotaWindow treats a whole percentage point and a minute of reset drift as
// noise. A percentage point is deliberately coarser than the Antigravity
// channel's fraction: CodeBuddy reports usage in whole points, so anything
// finer would rewrite the file on every frame.
func sameQuotaWindow(a, b *QuotaWindow) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if math.Abs(a.UsedPercent-b.UsedPercent) >= 1 {
		return false
	}
	at, aerr := time.Parse(time.RFC3339, a.ResetsAt)
	bt, berr := time.Parse(time.RFC3339, b.ResetsAt)
	if aerr != nil || berr != nil {
		return a.ResetsAt == b.ResetsAt
	}
	return math.Abs(at.Sub(bt).Seconds()) < 60
}
