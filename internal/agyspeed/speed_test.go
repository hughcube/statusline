package agyspeed

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// --- Protobuf test encoders ---

func appendProtoVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func appendProtoTag(dst []byte, field, wire uint64) []byte {
	return appendProtoVarint(dst, (field<<3)|wire)
}

func appendProtoBytes(dst []byte, field uint64, payload []byte) []byte {
	dst = appendProtoTag(dst, field, 2)
	dst = appendProtoVarint(dst, uint64(len(payload)))
	return append(dst, payload...)
}

func encodeDuration(sec, nanos int64) []byte {
	var b []byte
	if sec != 0 {
		b = appendProtoTag(b, 1, 0)
		b = appendProtoVarint(b, uint64(sec))
	}
	if nanos != 0 {
		b = appendProtoTag(b, 2, 0)
		b = appendProtoVarint(b, uint64(nanos))
	}
	return b
}

func encodeGenBlob(outTokens int64, ttftSec, ttftNanos, streamSec, streamNanos int64, leadingPadBytes, trailingPadBytes int) []byte {
	var chat []byte
	if leadingPadBytes > 0 {
		pad := make([]byte, leadingPadBytes)
		for i := range pad {
			pad[i] = byte('a' + (i % 26))
		}
		chat = appendProtoBytes(chat, 1, pad) // big system prompt
	}

	var usage []byte
	usage = appendProtoTag(usage, 2, 0)
	usage = appendProtoVarint(usage, 5000) // input_tokens
	usage = appendProtoTag(usage, 3, 0)
	usage = appendProtoVarint(usage, uint64(outTokens))
	chat = appendProtoBytes(chat, 4, usage)

	if ttftSec > 0 || ttftNanos > 0 {
		chat = appendProtoBytes(chat, 11, encodeDuration(ttftSec, ttftNanos))
	}
	if streamSec > 0 || streamNanos > 0 {
		chat = appendProtoBytes(chat, 12, encodeDuration(streamSec, streamNanos))
	}
	if trailingPadBytes > 0 {
		chat = appendProtoBytes(chat, 16, make([]byte, trailingPadBytes))
	}

	var gen []byte
	gen = appendProtoBytes(gen, 3, make([]byte, 512)) // plannerConfig before field 1
	gen = appendProtoBytes(gen, 1, chat)
	return gen
}

// --- Minimal SQLite3 + WAL test builder (no external sqlite3 dependency) ---

func appendSQLiteVarint(dst []byte, v uint64) []byte {
	if v < 1<<7 {
		return append(dst, byte(v))
	}
	var tmp [9]byte
	if v >= 1<<56 {
		tmp[8] = byte(v)
		v >>= 8
		for i := 7; i >= 0; i-- {
			tmp[i] = byte(v&0x7f) | 0x80
			v >>= 7
		}
		return append(dst, tmp[:]...)
	}
	n := 0
	for v > 0 {
		tmp[n] = byte(v & 0x7f)
		v >>= 7
		n++
	}
	for i := n - 1; i >= 0; i-- {
		b := tmp[i]
		if i > 0 {
			b |= 0x80
		}
		dst = append(dst, b)
	}
	return dst
}

func buildSchemaRecord(typ, name string, rootPage int64) []byte {
	var body []byte
	body = append(body, typ...)
	body = append(body, name...)
	body = append(body, name...) // tbl_name
	var rbuf [4]byte
	binary.BigEndian.PutUint32(rbuf[:], uint32(rootPage))
	body = append(body, rbuf[:]...)

	var hdrFields []byte
	hdrFields = appendSQLiteVarint(hdrFields, uint64(len(typ)*2+13))
	hdrFields = appendSQLiteVarint(hdrFields, uint64(len(name)*2+13))
	hdrFields = appendSQLiteVarint(hdrFields, uint64(len(name)*2+13))
	hdrFields = appendSQLiteVarint(hdrFields, 4) // int32

	// Header size includes its own varint length.
	hdrSize := uint64(len(hdrFields) + 1)
	if hdrSize >= 128 {
		hdrSize++
	}
	var rec []byte
	rec = appendSQLiteVarint(rec, hdrSize)
	rec = append(rec, hdrFields...)
	rec = append(rec, body...)
	return rec
}

func buildGenRecord(data []byte) []byte {
	var hdrFields []byte
	hdrFields = appendSQLiteVarint(hdrFields, 0) // idx (INTEGER PRIMARY KEY -> NULL)
	hdrFields = appendSQLiteVarint(hdrFields, uint64(len(data)*2+12))
	hdrFields = appendSQLiteVarint(hdrFields, 4) // size int32

	// Compute exact header size including varint(hdrSize).
	szLen := 1
	for {
		cand := len(hdrFields) + szLen
		encoded := appendSQLiteVarint(nil, uint64(cand))
		if len(encoded) == szLen {
			break
		}
		szLen = len(encoded)
	}
	var rec []byte
	rec = appendSQLiteVarint(rec, uint64(len(hdrFields)+szLen))
	rec = append(rec, hdrFields...)
	rec = append(rec, data...)
	var sbuf [4]byte
	binary.BigEndian.PutUint32(sbuf[:], uint32(len(data)))
	rec = append(rec, sbuf[:]...)
	return rec
}

type testRow struct {
	rowid   int64
	payload []byte
}

// buildSQLiteDB constructs a valid SQLite3 database with page 1 (sqlite_schema)
// and gen_metadata starting at page 2, including overflow pages for large rows.
func buildSQLiteDB(pageSize int, rows []testRow) [][]byte {
	pages := make([][]byte, 2) // index 0 = page 1, index 1 = page 2
	for i := range pages {
		pages[i] = make([]byte, pageSize)
	}

	// Page 1 header (100 bytes)
	p1 := pages[0]
	copy(p1[:16], sqliteMagic)
	if pageSize == 65536 {
		binary.BigEndian.PutUint16(p1[16:18], 1)
	} else {
		binary.BigEndian.PutUint16(p1[16:18], uint16(pageSize))
	}
	p1[18] = 2 // WAL write version
	p1[19] = 2 // WAL read version
	p1[20] = 0 // reserved space
	p1[21] = 64
	p1[22] = 32
	p1[23] = 32

	schemaRec := buildSchemaRecord("table", "gen_metadata", 2)
	writeLeafPage(p1, 100, []testRow{{rowid: 1, payload: schemaRec}}, pageSize, nil)

	allocOverflow := func(data []byte) uint32 {
		perPage := pageSize - 4
		first := uint32(len(pages) + 1)
		for len(data) > 0 {
			pg := make([]byte, pageSize)
			n := len(data)
			if n > perPage {
				n = perPage
			}
			copy(pg[4:4+n], data[:n])
			data = data[n:]
			if len(data) > 0 {
				binary.BigEndian.PutUint32(pg[0:4], uint32(len(pages)+2))
			}
			pages = append(pages, pg)
		}
		return first
	}

	writeLeafPage(pages[1], 0, rows, pageSize, allocOverflow)
	binary.BigEndian.PutUint32(p1[28:32], uint32(len(pages)))
	return pages
}

func writeLeafPage(page []byte, hdrOff int, rows []testRow, pageSize int, allocOverflow func([]byte) uint32) {
	page[hdrOff] = 0x0d
	binary.BigEndian.PutUint16(page[hdrOff+3:hdrOff+5], uint16(len(rows)))
	x := pageSize - 35
	m := ((pageSize-12)*32)/255 - 23

	contentTop := pageSize
	ptrBase := hdrOff + 8
	for i, row := range rows {
		p := row.payload
		localLen := len(p)
		var firstOver uint32
		if len(p) > x {
			k := m + ((len(p) - m) % (pageSize - 4))
			if k <= x {
				localLen = k
			} else {
				localLen = m
			}
			firstOver = allocOverflow(p[localLen:])
		}
		var cell []byte
		cell = appendSQLiteVarint(cell, uint64(len(p)))
		cell = appendSQLiteVarint(cell, uint64(row.rowid))
		cell = append(cell, p[:localLen]...)
		if firstOver != 0 {
			var ov [4]byte
			binary.BigEndian.PutUint32(ov[:], firstOver)
			cell = append(cell, ov[:]...)
		}
		contentTop -= len(cell)
		copy(page[contentTop:contentTop+len(cell)], cell)
		binary.BigEndian.PutUint16(page[ptrBase+i*2:ptrBase+i*2+2], uint16(contentTop))
	}
	binary.BigEndian.PutUint16(page[hdrOff+5:hdrOff+7], uint16(contentTop))
}

func writeDBFile(t *testing.T, path string, pages [][]byte) {
	t.Helper()
	var flat []byte
	for _, p := range pages {
		flat = append(flat, p...)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, flat, 0o644); err != nil {
		t.Fatal(err)
	}
}

type walBuilder struct {
	pageSize  int
	seq       uint32
	salt1     uint32
	salt2     uint32
	bigEndian bool
	s0, s1    uint32
	buf       []byte
}

func newWALBuilder(pageSize int, seq, salt1, salt2 uint32, bigEndian bool) *walBuilder {
	wb := &walBuilder{pageSize: pageSize, seq: seq, salt1: salt1, salt2: salt2, bigEndian: bigEndian}
	var hdr [walHeaderSize]byte
	if bigEndian {
		binary.BigEndian.PutUint32(hdr[0:4], walMagicBE)
	} else {
		binary.BigEndian.PutUint32(hdr[0:4], walMagicLE)
	}
	binary.BigEndian.PutUint32(hdr[4:8], walFormatVersion)
	binary.BigEndian.PutUint32(hdr[8:12], uint32(pageSize))
	binary.BigEndian.PutUint32(hdr[12:16], seq)
	binary.BigEndian.PutUint32(hdr[16:20], salt1)
	binary.BigEndian.PutUint32(hdr[20:24], salt2)
	s0, s1 := walChecksum(hdr[:24], 0, 0, bigEndian)
	binary.BigEndian.PutUint32(hdr[24:28], s0)
	binary.BigEndian.PutUint32(hdr[28:32], s1)
	wb.s0, wb.s1 = s0, s1
	wb.buf = append(wb.buf, hdr[:]...)
	return wb
}

func (wb *walBuilder) appendFrame(pageNo, dbSize uint32, page []byte) {
	var fh [walFrameHdrSize]byte
	binary.BigEndian.PutUint32(fh[0:4], pageNo)
	binary.BigEndian.PutUint32(fh[4:8], dbSize)
	binary.BigEndian.PutUint32(fh[8:12], wb.salt1)
	binary.BigEndian.PutUint32(fh[12:16], wb.salt2)
	wb.s0, wb.s1 = walChecksum(fh[:8], wb.s0, wb.s1, wb.bigEndian)
	wb.s0, wb.s1 = walChecksum(page[:wb.pageSize], wb.s0, wb.s1, wb.bigEndian)
	binary.BigEndian.PutUint32(fh[16:20], wb.s0)
	binary.BigEndian.PutUint32(fh[20:24], wb.s1)
	wb.buf = append(wb.buf, fh[:]...)
	wb.buf = append(wb.buf, page[:wb.pageSize]...)
}

func assertNear(t *testing.T, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("got %.3f, want %.3f (±%.3f)", got, want, tol)
	}
}

func TestOverflowSkip800KBAndDecodeTPS(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "11111111-2222-3333-4444-555555555555"

	// Row 1: small normal row (100 t/s)
	row1 := encodeGenBlob(1000, 3, 0, 10, 0, 0, 0)
	// Row 2: 800KB row mimicking latest Antigravity generation (1229 / 6.77066s = 181.518 t/s)
	row2 := encodeGenBlob(1229, 8, 500_300_000, 6, 770_660_000, 720_000, 65_000)

	pages := buildSQLiteDB(32768, []testRow{
		{rowid: 1, payload: buildGenRecord(row1)},
		{rowid: 2, payload: buildGenRecord(row2)},
	})
	dbPath := filepath.Join(appData, "conversations", sid+".db")
	writeDBFile(t, dbPath, pages)

	got := LoadFromDir(appData, cacheDir, sid, 2229, nil)
	assertNear(t, got, 140.759, 0.05)

	// Hot path hit: identical stat returns exact cached value.
	got2 := LoadFromDir(appData, cacheDir, sid, 2229, func() bool {
		t.Fatal("hot cache hit must not invoke budget check or re-read DB")
		return false
	})
	assertNear(t, got2, 140.759, 0.05)
}

func TestLookbackSkipsErrorAndZeroOutputRows(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "22222222-3333-4444-5555-666666666666"

	valid := encodeGenBlob(1500, 4, 0, 6, 0, 0, 0)                        // 250.0 t/s
	errRow := encodeGenBlob(0, 1, 0, 0, 0, 0, 0)                          // error / 0 output
	glitch := encodeGenBlob(10, 0, 5_000_000, 0, 0, 0, 0)                 // < 50 tokens & < 500ms
	burstyTool := encodeGenBlob(149, 8, 887_000_000, 0, 77_900_000, 0, 0) // 1912 t/s raw burst, 16.6 e2e -> must skip!

	pages := buildSQLiteDB(4096, []testRow{
		{rowid: 10, payload: buildGenRecord(valid)},
		{rowid: 11, payload: buildGenRecord(errRow)},
		{rowid: 12, payload: buildGenRecord(glitch)},
		{rowid: 13, payload: buildGenRecord(burstyTool)},
	})
	writeDBFile(t, filepath.Join(appData, "conversations", sid+".db"), pages)

	got := LoadFromDir(appData, cacheDir, sid, 1500, nil)
	assertNear(t, got, 250.0, 0.05)
}

func TestLookbackPrefersSustainedOverShortBurst(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "22222222-3333-4444-5555-777777777777"

	sustained := encodeGenBlob(7814, 58, 228_000_000, 36, 925_000_000, 0, 0) // 211.6 t/s
	shortBurst := encodeGenBlob(215, 198, 420_000_000, 0, 747_000_000, 0, 0) // 287.8 t/s short burst

	pages := buildSQLiteDB(4096, []testRow{
		{rowid: 1, payload: buildGenRecord(sustained)},
		{rowid: 2, payload: buildGenRecord(shortBurst)},
	})
	writeDBFile(t, filepath.Join(appData, "conversations", sid+".db"), pages)

	got := LoadFromDir(appData, cacheDir, sid, 8029, nil)
	assertNear(t, got, 211.618, 0.1)
}

func TestLookbackFallsBackToShortValidWhenNoSustainedRow(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "22222222-3333-4444-5555-888888888888"

	shortValid := encodeGenBlob(200, 4, 0, 0, 800_000_000, 0, 0) // 250.0 t/s, < 2s

	pages := buildSQLiteDB(4096, []testRow{
		{rowid: 1, payload: buildGenRecord(shortValid)},
	})
	writeDBFile(t, filepath.Join(appData, "conversations", sid+".db"), pages)

	got := LoadFromDir(appData, cacheDir, sid, 200, nil)
	assertNear(t, got, 250.0, 0.05)
}

func TestSustainedMedianDampensSingleSpike(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "22222222-3333-4444-5555-999999999999"

	// 5 sustained generations plus a 534 t/s tool-call burst at the end:
	// median of [220, 235, 240, 305, 534] = 240 t/s.
	pages := buildSQLiteDB(4096, []testRow{
		{rowid: 1, payload: buildGenRecord(encodeGenBlob(2200, 10, 0, 10, 0, 0, 0))},          // 220 t/s
		{rowid: 2, payload: buildGenRecord(encodeGenBlob(2350, 10, 0, 10, 0, 0, 0))},          // 235 t/s
		{rowid: 3, payload: buildGenRecord(encodeGenBlob(2400, 10, 0, 10, 0, 0, 0))},          // 240 t/s
		{rowid: 4, payload: buildGenRecord(encodeGenBlob(3050, 10, 0, 10, 0, 0, 0))},          // 305 t/s
		{rowid: 5, payload: buildGenRecord(encodeGenBlob(1403, 32, 0, 2, 627_000_000, 0, 0))}, // 534 t/s spike
	})
	writeDBFile(t, filepath.Join(appData, "conversations", sid+".db"), pages)

	got := LoadFromDir(appData, cacheDir, sid, 11403, nil)
	assertNear(t, got, 240.0, 0.05)
}

func TestWALOverlayIncrementalUncommittedAndCheckpoint(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "33333333-4444-5555-6666-777777777777"
	dbPath := filepath.Join(appData, "conversations", sid+".db")
	walPath := dbPath + "-wal"

	// Base DB has row 1 -> 100.0 t/s.
	row1 := encodeGenBlob(1000, 2, 0, 10, 0, 0, 0)
	basePages := buildSQLiteDB(4096, []testRow{{rowid: 1, payload: buildGenRecord(row1)}})
	writeDBFile(t, dbPath, basePages)

	// WAL commit 1 adds row 2 -> 150.0 t/s, followed by an UNCOMMITTED frame (row 99 -> 999 t/s)
	// that must be ignored.
	row2 := encodeGenBlob(1500, 2, 0, 10, 0, 0, 0)
	committedLeaf := make([]byte, 4096)
	writeLeafPage(committedLeaf, 0, []testRow{
		{rowid: 1, payload: buildGenRecord(row1)},
		{rowid: 2, payload: buildGenRecord(row2)},
	}, 4096, nil)

	uncommittedRow := encodeGenBlob(9990, 1, 0, 10, 0, 0, 0)
	uncommittedLeaf := make([]byte, 4096)
	writeLeafPage(uncommittedLeaf, 0, []testRow{
		{rowid: 1, payload: buildGenRecord(row1)},
		{rowid: 2, payload: buildGenRecord(row2)},
		{rowid: 3, payload: buildGenRecord(uncommittedRow)},
	}, 4096, nil)

	wb := newWALBuilder(4096, 1, 0x11223344, 0x55667788, false)
	wb.appendFrame(2, uint32(len(basePages)), committedLeaf)
	// Snapshot committed state before writing uncommitted trailing frame.
	committedPrefix := append([]byte(nil), wb.buf...)
	committedS0, committedS1 := wb.s0, wb.s1

	wb.appendFrame(2, 0, uncommittedLeaf) // dbSize=0 -> uncommitted!
	if err := os.WriteFile(walPath, wb.buf, 0o644); err != nil {
		t.Fatal(err)
	}

	got := LoadFromDir(appData, cacheDir, sid, 2500, nil)
	assertNear(t, got, 125.0, 0.05) // median of [100, 150]

	// Append a real commit 2 (row 3 -> 240.0 t/s) starting cleanly after commit 1.
	row3 := encodeGenBlob(2400, 2, 0, 10, 0, 0, 0)
	leaf3 := make([]byte, 4096)
	writeLeafPage(leaf3, 0, []testRow{
		{rowid: 1, payload: buildGenRecord(row1)},
		{rowid: 2, payload: buildGenRecord(row2)},
		{rowid: 3, payload: buildGenRecord(row3)},
	}, 4096, nil)
	wb2 := &walBuilder{
		pageSize: 4096, seq: 1, salt1: 0x11223344, salt2: 0x55667788,
		s0: committedS0, s1: committedS1, buf: committedPrefix,
	}
	wb2.appendFrame(2, uint32(len(basePages)), leaf3)
	// Touch future mtime so stat definitely changes even on coarse clocks.
	if err := os.WriteFile(walPath, wb2.buf, 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(walPath, future, future)

	// Incremental WAL scan picks up row 3 -> median of [100, 150, 240] = 150.0 t/s.
	got3 := LoadFromDir(appData, cacheDir, sid, 2500, nil)
	assertNear(t, got3, 150.0, 0.05)

	// Simulate in-place WAL append with identical file size and mtime (NTFS delayed
	// metadata flush): walProbeUnchanged must still detect the new frame at WALOff.
	row3b := encodeGenBlob(2850, 2, 0, 10, 0, 0, 0)
	leaf3b := make([]byte, 4096)
	writeLeafPage(leaf3b, 0, []testRow{
		{rowid: 1, payload: buildGenRecord(row1)},
		{rowid: 2, payload: buildGenRecord(row2)},
		{rowid: 3, payload: buildGenRecord(row3)},
		{rowid: 4, payload: buildGenRecord(row3b)},
	}, 4096, nil)
	// Pre-allocate trailing zero space so appending a frame keeps walSize constant.
	padded := append(append([]byte(nil), wb2.buf...), make([]byte, 4096+walFrameHdrSize)...)
	if err := os.WriteFile(walPath, padded, 0o644); err != nil {
		t.Fatal(err)
	}
	futurePad := future.Add(1 * time.Second)
	_ = os.Chtimes(walPath, futurePad, futurePad)
	// Warm cache at padded walSize (still at [100, 150, 240] -> 150 t/s).
	assertNear(t, LoadFromDir(appData, cacheDir, sid, 4900, nil), 150.0, 0.05)
	cacheStat, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	// Write row 4 frame into the pre-allocated slot and restore exact previous mtime!
	wb2.appendFrame(2, uint32(len(basePages)), leaf3b)
	if err := os.WriteFile(walPath, wb2.buf, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(walPath, cacheStat.ModTime(), cacheStat.ModTime())
	got3b := LoadFromDir(appData, cacheDir, sid, 4900, nil)
	assertNear(t, got3b, 195.0, 0.05) // median of [100, 150, 240, 285]

	// Simulate WAL reset / checkpoint with new salts and row 4 (310.0 t/s).
	row4 := encodeGenBlob(3100, 2, 0, 10, 0, 0, 0)
	leaf4 := make([]byte, 4096)
	writeLeafPage(leaf4, 0, []testRow{
		{rowid: 4, payload: buildGenRecord(row4)},
	}, 4096, nil)
	wbReset := newWALBuilder(4096, 2, 0xAABBCCDD, 0x11223344, true) // big-endian WAL magic too
	wbReset.appendFrame(2, uint32(len(basePages)), leaf4)
	if err := os.WriteFile(walPath, wbReset.buf, 0o644); err != nil {
		t.Fatal(err)
	}
	future2 := future.Add(2 * time.Second)
	_ = os.Chtimes(walPath, future2, future2)

	got4 := LoadFromDir(appData, cacheDir, sid, 8000, nil)
	assertNear(t, got4, 310.0, 0.05)
}

func TestBudgetDeniedKeepsCachedSpeed(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "44444444-5555-6666-7777-888888888888"
	dbPath := filepath.Join(appData, "conversations", sid+".db")

	row1 := encodeGenBlob(1800, 2, 0, 10, 0, 0, 0) // 180 t/s
	writeDBFile(t, dbPath, buildSQLiteDB(4096, []testRow{{rowid: 1, payload: buildGenRecord(row1)}}))

	assertNear(t, LoadFromDir(appData, cacheDir, sid, 1800, nil), 180.0, 0.05)

	// Mutate DB on disk but deny budget -> cached speed must survive without flashing off.
	row2 := encodeGenBlob(3000, 2, 0, 10, 0, 0, 0)
	writeDBFile(t, dbPath, buildSQLiteDB(4096, []testRow{{rowid: 2, payload: buildGenRecord(row2)}}))
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(dbPath, future, future)

	got := LoadFromDir(appData, cacheDir, sid, 4800, func() bool { return false })
	assertNear(t, got, 180.0, 0.05)
}

func TestWALBudgetInterruptionResumesNextFrame(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "55555555-6666-7777-8888-999999999999"
	dbPath := filepath.Join(appData, "conversations", sid+".db")
	walPath := dbPath + "-wal"

	row1 := encodeGenBlob(1000, 2, 0, 10, 0, 0, 0) // 100 t/s
	basePages := buildSQLiteDB(4096, []testRow{{rowid: 1, payload: buildGenRecord(row1)}})
	writeDBFile(t, dbPath, basePages)

	// Build a WAL with 70 committed frames so walBudgetStride (32) triggers twice.
	wb := newWALBuilder(4096, 1, 0xCAFEBABE, 0x12345678, false)
	for i := 0; i < 69; i++ {
		dummy := make([]byte, 4096)
		wb.appendFrame(uint32(10+i), uint32(10+i), dummy)
	}
	rowFinal := encodeGenBlob(2750, 2, 0, 10, 0, 0, 0) // 275 t/s
	finalLeaf := make([]byte, 4096)
	writeLeafPage(finalLeaf, 0, []testRow{
		{rowid: 1, payload: buildGenRecord(row1)},
		{rowid: 2, payload: buildGenRecord(rowFinal)},
	}, 4096, nil)
	wb.appendFrame(2, 80, finalLeaf)
	if err := os.WriteFile(walPath, wb.buf, 0o644); err != nil {
		t.Fatal(err)
	}

	// Frame 1: budget expires on the first mid-WAL check (after 32 frames).
	calls := 0
	got1 := LoadFromDir(appData, cacheDir, sid, 3750, func() bool {
		calls++
		// Call 1 = outer allow() in LoadFromDir; Call 2 = first stride check in scanWAL.
		return calls < 2
	})
	if got1 != 0 {
		t.Fatalf("frame 1 interrupted before finishing WAL should return 0, got %v", got1)
	}

	// Verify partial WAL progress was checkpointed to cache.
	cachePath := filepath.Join(cacheDir, cacheSubdir, "agy-"+sid+".bin")
	hdr, ok := readCacheHeader(cachePath)
	if !ok || hdr.WALOff <= walHeaderSize {
		t.Fatalf("expected partial WAL progress to be saved, ok=%v off=%d", ok, hdr.WALOff)
	}

	// Frame 2: resumes from hdr.WALOff and finishes the remaining frames to read median([100, 275]) = 187.5 t/s.
	got2 := LoadFromDir(appData, cacheDir, sid, 3750, func() bool { return true })
	assertNear(t, got2, 187.5, 0.05)
}

func TestDisabledAndUnsafeSessionID(t *testing.T) {
	t.Setenv("STATUSLINE_SPEED", "off")
	if !Disabled() {
		t.Fatal("expected Disabled() = true")
	}
	if got := Load(t.TempDir(), "abc", 100, nil); got != 0 {
		t.Fatalf("expected 0 when disabled, got %v", got)
	}
	t.Setenv("STATUSLINE_SPEED", "")
	for _, bad := range []string{"", "../evil", "a/b", `a\b`, "a:b"} {
		if isSafeSessionID(bad) {
			t.Fatalf("isSafeSessionID(%q) = true, want false", bad)
		}
	}
}

func BenchmarkHotCacheHit(b *testing.B) {
	appData := b.TempDir()
	cacheDir := b.TempDir()
	sid := "bench-hot-session"
	row := encodeGenBlob(1229, 8, 500_000_000, 6, 770_000_000, 720_000, 65_000)
	writeDBFile(&testing.T{}, filepath.Join(appData, "conversations", sid+".db"),
		buildSQLiteDB(32768, []testRow{{rowid: 1, payload: buildGenRecord(row)}}))

	// Warm cache once.
	if got := LoadFromDir(appData, cacheDir, sid, 1229, nil); got < 100 {
		b.Fatalf("unexpected warm tps: %v", got)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := LoadFromDir(appData, cacheDir, sid, 1229, nil); got < 100 {
			b.Fatalf("unexpected tps: %v", got)
		}
	}
}

func TestSkipProtoWireBufRejectsUint64WrapAround(t *testing.T) {
	// Field 1, wire type 2 (length-delimited), length = MaxUint64 - 5:
	// without overflow-safe subtraction, uint64(off+n)+ln wraps around and
	// makes decodeUsageOutput / decodeDurationMS loop forever.
	var payload []byte
	payload = appendProtoTag(payload, 1, 2)
	payload = appendProtoVarint(payload, math.MaxUint64-5)
	payload = append(payload, 0, 0, 0, 0)

	if _, ok := decodeUsageOutput(payload); ok {
		t.Fatal("decodeUsageOutput accepted wrapped length-delimited field")
	}
	if _, ok := decodeDurationMS(payload); ok {
		t.Fatal("decodeDurationMS accepted wrapped length-delimited field")
	}
	if ms, ok := decodeDurationMS(nil); !ok || ms != 0 {
		t.Fatalf("empty proto3 Duration = (%v, %v), want (0, true)", ms, ok)
	}
}

func TestComputeTPSRejectsNaNAndInf(t *testing.T) {
	for _, m := range []genMetrics{
		{OutputTokens: 500, StreamingMS: math.NaN()},
		{OutputTokens: 500, StreamingMS: math.Inf(1)},
		{OutputTokens: 500, StreamingMS: math.Inf(-1)},
	} {
		if _, ok := computeTPS(m); ok {
			t.Fatalf("computeTPS accepted invalid metric %+v", m)
		}
	}
}

func TestLoadRespectsTestingEnvEvenWithAppDataDir(t *testing.T) {
	appData := t.TempDir()
	cacheDir := t.TempDir()
	sid := "11111111-2222-3333-4444-555555555555"
	blob := encodeGenBlob(600, 0, 500_000_000, 3, 0, 0, 0)
	writeDBFile(t, filepath.Join(appData, "conversations", sid+".db"),
		buildSQLiteDB(4096, []testRow{{rowid: 1, payload: buildGenRecord(blob)}}))
	t.Setenv("AI_APP_DATA_DIR", appData)
	t.Setenv("STATUSLINE_SPEED", "")
	t.Setenv("STATUSLINE_TESTING", "1")
	if got := Load(cacheDir, sid, 0, nil); got != 0 {
		t.Fatalf("Load under STATUSLINE_TESTING=1 = %v, want 0", got)
	}
}

func BenchmarkColdRead800KBOverflow(b *testing.B) {
	appData := b.TempDir()
	sid := "bench-cold-overflow"
	row := encodeGenBlob(1229, 8, 500_000_000, 6, 770_000_000, 720_000, 65_000)
	writeDBFile(&testing.T{}, filepath.Join(appData, "conversations", sid+".db"),
		buildSQLiteDB(32768, []testRow{{rowid: 1, payload: buildGenRecord(row)}}))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Pass empty cacheDir to force full cold open + B-tree + 800KB overflow skip.
		if got := LoadFromDir(appData, "", sid, 1229, nil); got < 100 {
			b.Fatalf("unexpected tps: %v", got)
		}
	}
}

func BenchmarkLive25MBWAL(b *testing.B) {
	home := os.Getenv("USERPROFILE")
	if home == "" {
		home = os.Getenv("HOME")
	}
	appData := filepath.Join(home, ".gemini", "antigravity-cli")
	matches, err := filepath.Glob(filepath.Join(appData, "conversations", "*.db-wal"))
	if err != nil || len(matches) == 0 {
		b.Skip("no local agy WAL database")
	}
	var bestSID string
	var bestSize int64
	for _, m := range matches {
		if fi, err := os.Stat(m); err == nil && fi.Size() > bestSize {
			bestSize = fi.Size()
			base := filepath.Base(m)
			bestSID = base[:len(base)-len(".db-wal")]
		}
	}
	if bestSID == "" || bestSize < 1<<20 {
		b.Skip("no >=1MiB local agy WAL database")
	}

	b.Run("cold", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = LoadFromDir(appData, "", bestSID, 0, nil)
		}
	})
	b.Run("hot_cached", func(b *testing.B) {
		cacheDir := b.TempDir()
		_ = LoadFromDir(appData, cacheDir, bestSID, 10000, nil)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = LoadFromDir(appData, cacheDir, bestSID, 10000, nil)
		}
	})
}
