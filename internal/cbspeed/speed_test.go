package cbspeed

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSession = "01a26419-2a32-7853-bc40-ddae65e02bcd"

// call builds one entry of providerData.rawUsage.model_calls.
func call(attempt int, out, durMS int, ttftMS float64) map[string]any {
	return map[string]any{
		"attempt_no":             attempt,
		"output_tokens":          out,
		"duration_ms":            durMS,
		"time_to_first_token_ms": ttftMS,
	}
}

// row builds one transcript line carrying provider calls.
func row(calls ...map[string]any) string {
	rec := map[string]any{
		"type": "function_call",
		"providerData": map[string]any{
			"stepSeq":  1,
			"rawUsage": map[string]any{"model_calls": calls},
		},
	}
	b, _ := json.Marshal(rec)
	return string(b) + "\n"
}

// plainRow is a transcript line with no provider call (a tool result).
func plainRow(pad int) string {
	rec := map[string]any{"type": "function_call_result", "data": map[string]any{"output": strings.Repeat("x", pad)}}
	b, _ := json.Marshal(rec)
	return string(b) + "\n"
}

func writeTranscript(t *testing.T, dir, sid, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	path := filepath.Join(dir, sid+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func appendTo(t *testing.T, path, more string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.WriteString(more); err != nil {
		t.Fatalf("append %s: %v", path, err)
	}
}

func load(t *testing.T, cacheDir, path string) float64 {
	t.Helper()
	return LoadFromFile(cacheDir, testSession, path, nil)
}

func TestDecodeExcludesFirstTokenWait(t *testing.T) {
	dir := t.TempDir()
	path := writeTranscript(t, dir, testSession, row(call(1, 553, 7459, 1682)))
	got := load(t, t.TempDir(), path)
	want := 553 * 1000.0 / (7459 - 1682)
	if got != want {
		t.Fatalf("speed = %v, want %v (tokens / decode window)", got, want)
	}
	if incl := 553 * 1000.0 / 7459; got <= incl {
		t.Fatalf("speed %v must exceed the first-token-inclusive %v", got, incl)
	}
}

func TestNewestCallWinsAndOnlyAppendsAreRead(t *testing.T) {
	dir := t.TempDir()
	cache := t.TempDir()
	path := writeTranscript(t, dir, testSession, row(call(1, 400, 4000, 1000))) // 133.3
	if got, want := load(t, cache, path), 400*1000.0/3000; got != want {
		t.Fatalf("first read = %v, want %v", got, want)
	}

	appendTo(t, path, row(call(1, 300, 3000, 1200))) // 166.7
	if got, want := load(t, cache, path), 300*1000.0/1800; got != want {
		t.Fatalf("after append = %v, want %v", got, want)
	}

	// A tool result carries no model call: the reading must survive it.
	appendTo(t, path, plainRow(2048))
	if got, want := load(t, cache, path), 300*1000.0/1800; got != want {
		t.Fatalf("after a callless row = %v, want the previous %v", got, want)
	}
}

func TestLastAttemptOfARowWins(t *testing.T) {
	dir := t.TempDir()
	path := writeTranscript(t, dir, testSession, row(call(1, 40, 2000, 1900), call(2, 500, 6000, 1000)))
	if got, want := load(t, t.TempDir(), path), 500*1000.0/5000; got != want {
		t.Fatalf("speed = %v, want the successful attempt %v", got, want)
	}
}

func TestUnmeasurableCallsAreSkipped(t *testing.T) {
	dir := t.TempDir()
	cache := t.TempDir()
	path := writeTranscript(t, dir, testSession, row(call(1, 400, 4000, 1000))) // usable
	good := 400 * 1000.0 / 3000
	if got := load(t, cache, path); got != good {
		t.Fatalf("baseline = %v, want %v", got, good)
	}

	bad := strings.Join([]string{
		row(call(1, 0, 5000, 1000)),   // no output tokens
		row(call(1, 50, 90, 10)),      // call too short to measure
		row(call(1, 900, 1100, 1090)), // decode window under the floor
		row(call(1, 100000, 200, 0)),  // 500000 t/s: a misread row, not a model
		row(call(1, 400, 4000, 9000)), // first token after the call ended
	}, "")
	appendTo(t, path, bad)
	if got := load(t, cache, path); got != good {
		t.Fatalf("after unmeasurable rows = %v, want the previous %v", got, good)
	}
}

func TestPartialTrailingLineIsReadNextTime(t *testing.T) {
	dir := t.TempDir()
	cache := t.TempDir()
	full := row(call(1, 600, 5000, 1000))
	path := writeTranscript(t, dir, testSession, strings.TrimSuffix(full, "\n"))
	if got := load(t, cache, path); got != 0 {
		t.Fatalf("speed = %v, want 0 while the row is incomplete", got)
	}
	appendTo(t, path, "\n")
	want := 600 * 1000.0 / 4000
	if got := load(t, cache, path); got != want {
		t.Fatalf("after completion = %v, want %v", got, want)
	}
}

func TestRewrittenFileIsRescanned(t *testing.T) {
	dir := t.TempDir()
	cache := t.TempDir()
	path := writeTranscript(t, dir, testSession, row(call(1, 400, 4000, 1000)))
	load(t, cache, path)

	if err := os.WriteFile(path, []byte(row(call(1, 900, 6000, 1000))), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := load(t, cache, path), 900*1000.0/5000; got != want {
		t.Fatalf("after rewrite = %v, want %v", got, want)
	}
}

func TestColdStartReadsOnlyTheTail(t *testing.T) {
	dir := t.TempDir()
	var body strings.Builder
	for i := 0; i < 20; i++ { // ~40 KB each: past the 256 KiB cold window
		body.WriteString(plainRow(40000))
	}
	body.WriteString(row(call(1, 500, 5000, 1000)))
	path := writeTranscript(t, dir, testSession, body.String())
	fi, err := os.Stat(path)
	if err != nil || fi.Size() <= coldTailBytes {
		t.Fatalf("fixture must exceed the %d byte window", coldTailBytes)
	}
	if got, want := load(t, t.TempDir(), path), 500*1000.0/4000; got != want {
		t.Fatalf("speed = %v, want %v from the tail", got, want)
	}
}

func TestBudgetDeniedKeepsLastValue(t *testing.T) {
	dir := t.TempDir()
	cache := t.TempDir()
	path := writeTranscript(t, dir, testSession, row(call(1, 400, 4000, 1000)))
	good := load(t, cache, path)

	appendTo(t, path, row(call(1, 900, 6000, 1000)))
	denied := func() bool { return false }
	if got := LoadFromFile(cache, testSession, path, denied); got != good {
		t.Fatalf("speed under a denied budget = %v, want the previous %v", got, good)
	}
}

func TestSwitches(t *testing.T) {
	dir := t.TempDir()
	path := writeTranscript(t, dir, testSession, row(call(1, 400, 4000, 1000)))

	t.Setenv("STATUSLINE_SPEED", "off")
	if got := Load(t.TempDir(), testSession, path, nil); got != 0 {
		t.Fatalf("speed = %v with STATUSLINE_SPEED=off", got)
	}

	t.Setenv("STATUSLINE_SPEED", "")
	t.Setenv("STATUSLINE_TESTING", "1")
	if got := Load(t.TempDir(), testSession, path, nil); got != 0 {
		t.Fatalf("speed = %v with STATUSLINE_TESTING=1", got)
	}
}

func TestForeignTranscriptIsRejected(t *testing.T) {
	dir := t.TempDir()
	other := writeTranscript(t, dir, "01a26400-1111-2222-3333-444455556666", row(call(1, 400, 4000, 1000)))
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if got := Load(t.TempDir(), testSession, other, nil); got != 0 {
		t.Fatalf("speed = %v for another session's transcript", got)
	}
}

func TestDiscoveryWhenPayloadHasNoPath(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, ".codebuddy", "projects", "c-project")
	writeTranscript(t, projects, testSession, row(call(1, 900, 6000, 1000)))
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	if got, want := Load(t.TempDir(), testSession, "", nil), 900*1000.0/5000; got != want {
		t.Fatalf("discovered speed = %v, want %v", got, want)
	}
}

func TestDecodeTPSBounds(t *testing.T) {
	cases := []struct {
		name string
		c    ModelCall
		ok   bool
	}{
		{"normal", ModelCall{Out: 500, DurMS: 5000, TTFTMS: 1000}, true},
		{"no tokens", ModelCall{Out: 0, DurMS: 5000, TTFTMS: 1000}, false},
		{"short call", ModelCall{Out: 5, DurMS: 40, TTFTMS: 0}, false},
		{"instant answer", ModelCall{Out: 800, DurMS: 1200, TTFTMS: 1150}, false},
		{"too fast", ModelCall{Out: 100000, DurMS: 200, TTFTMS: 0}, false},
		{"negative wait", ModelCall{Out: 500, DurMS: 5000, TTFTMS: -1}, false},
	}
	for _, tc := range cases {
		if _, ok := DecodeTPS(tc.c); ok != tc.ok {
			t.Errorf("%s: ok = %v, want %v", tc.name, ok, tc.ok)
		}
	}
}

func TestMissingFileYieldsNothing(t *testing.T) {
	cache := t.TempDir()
	if got := LoadFromFile(cache, testSession, filepath.Join(t.TempDir(), "nope.jsonl"), nil); got != 0 {
		t.Fatalf("speed = %v for a missing file", got)
	}
}

func TestDecodeTPSRejectsNaNAndInf(t *testing.T) {
	for _, c := range []ModelCall{
		{Out: 500, DurMS: 5000, TTFTMS: math.NaN()},
		{Out: 500, DurMS: 5000, TTFTMS: math.Inf(1)},
		{Out: 500, DurMS: 5000, TTFTMS: math.Inf(-1)},
	} {
		if _, ok := DecodeTPS(c); ok {
			t.Fatalf("DecodeTPS accepted %+v", c)
		}
	}
}

func TestSealHashesUTF8AndPreservesMetadataOnAppend(t *testing.T) {
	dir := t.TempDir()
	cache := t.TempDir()
	// Prefix with multi-byte UTF-8 text > 4096 bytes so offset-sealBytes lands
	// inside a multi-byte rune and verify cache seal does not leak plaintext or
	// falsely flag a rewrite.
	secret := "TOP_SECRET_MARKER_XYZ"
	utf8Row := `{"type":"note","text":"` + secret + strings.Repeat("中", 2000) + `"}` + "\n"
	path := writeTranscript(t, dir, testSession, utf8Row+row(call(1, 400, 4000, 1000)))
	want := 400 * 1000.0 / 3000
	if got := load(t, cache, path); got != want {
		t.Fatalf("first read = %v, want %v", got, want)
	}

	cachePath := filepath.Join(cache, cacheSubdir, "cb-"+testSession+".json")
	rawCache, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCache), secret) || strings.Contains(string(rawCache), "中") {
		t.Fatalf("cache file must not store plaintext transcript bytes: %s", rawCache)
	}

	// Append a callless row: cached speed AND metadata (Out/DurMS/TTFTMS) survive.
	appendTo(t, path, plainRow(64))
	if got := load(t, cache, path); got != want {
		t.Fatalf("after plain append = %v, want %v", got, want)
	}
	ent, ok := readCache(cachePath)
	if !ok || ent.Out != 400 || ent.DurMS != 4000 || ent.TTFTMS != 1000 {
		t.Fatalf("cached call metadata was wiped: %+v", ent)
	}

	// Rewriting the transcript with no model_calls must reset TPS to 0 instead
	// of keeping the previous file's speed.
	if err := os.WriteFile(path, []byte(plainRow(128)), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := load(t, cache, path); got != 0 {
		t.Fatalf("rewritten callless transcript = %v, want 0", got)
	}
}

func TestIsSafeSessionIDRejectsDotSegments(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a..b", "../x", "a/b"} {
		if isSafeSessionID(bad) {
			t.Errorf("isSafeSessionID(%q) = true, want false", bad)
		}
	}
}
