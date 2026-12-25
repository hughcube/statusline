// Package agyspeed reads Antigravity CLI's per-generation decode speed (tok/s)
// from its local SQLite WAL database (~/.gemini/antigravity-cli/conversations/<sid>.db)
// with zero external dependencies and a sub-millisecond cached hot path.
//
// Performance model:
//   - Hot path (unchanged DB/WAL, or same payload output_tokens after sync):
//     reads a 112-byte fixed binary cache header + 2 stats (~0.1ms), never
//     opens the SQLite database or WAL.
//   - Incremental refresh (once per completed LLM generation):
//     resumes WAL checksum verification from the last committed WAL offset,
//     walks the gen_metadata B-tree right-to-left (O(log N)), and streams the
//     protobuf blob while skipping large prompt/history overflow pages by
//     reading only their 4-byte page links.
//   - Never spawns a subprocess (Windows CreateProcess costs ~900ms), never
//     takes a SQLite lock, and respects the caller's frame budget.
package agyspeed

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	cacheSubdir       = "speed"
	cacheMagic        = "AGYS"
	cacheVersion      = 1
	cacheHeaderSize   = 112
	cacheFlagSynced   = 1 << 0
	maxCachedWALPages = 16384
	maxLookbackRows   = 24

	minStreamMS     = 500.0
	minStreamTokens = 50
	maxDecodeTPS    = 800.0

	// Short streams (<2s or <250 tokens) pack first-chunk tokens into a tiny
	// streaming_duration window, inflating reported decode rates. Prefer a
	// recent sustained generation when one exists in the lookback window, and
	// fall back to shorter valid rows only at the start of a session.
	sustainedStreamMS     = 2000.0
	sustainedStreamTokens = 250
	sustainedWindow       = 5

	pruneInterval = time.Hour
	recordMaxAge  = 14 * 24 * time.Hour
	tmpMaxAge     = time.Hour
)

// Disabled reports whether local speed probing is explicitly turned off.
func Disabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("STATUSLINE_SPEED"))) {
	case "0", "off", "false", "no":
		return true
	}
	return false
}

// Load returns the latest decode speed (tokens/sec) for an Antigravity session,
// or 0 when unavailable or skipped under frame budget pressure.
func Load(cacheDir, sessionID string, outTokens int64, allow func() bool) float64 {
	if Disabled() || sessionID == "" || !isSafeSessionID(sessionID) {
		return 0
	}
	if os.Getenv("STATUSLINE_TESTING") == "1" {
		return 0
	}
	appData := os.Getenv("AI_APP_DATA_DIR")
	if appData == "" {
		home := os.Getenv("USERPROFILE")
		if home == "" {
			home = os.Getenv("HOME")
		}
		if home == "" {
			return 0
		}
		appData = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	return LoadFromDir(appData, cacheDir, sessionID, outTokens, allow)
}

// LoadFromDir resolves conversations/<sessionID>.db under appDataDir and caches
// incremental WAL state under cacheDir/speed.
func LoadFromDir(appDataDir, cacheDir, sessionID string, outTokens int64, allow func() bool) float64 {
	if appDataDir == "" || sessionID == "" || !isSafeSessionID(sessionID) {
		return 0
	}
	dbPath := filepath.Join(appDataDir, "conversations", sessionID+".db")
	dbFI, err := os.Stat(dbPath)
	if err != nil || dbFI.IsDir() || dbFI.Size() < 100 {
		return 0
	}
	walPath := dbPath + "-wal"
	var walMtime, walSize int64
	if wfi, err := os.Stat(walPath); err == nil && !wfi.IsDir() {
		walMtime = wfi.ModTime().UnixNano()
		walSize = wfi.Size()
	}
	dbMtime := dbFI.ModTime().UnixNano()
	dbSize := dbFI.Size()

	var cachePath string
	var hdr cacheHeader
	haveCache := false
	if cacheDir != "" {
		cachePath = filepath.Join(cacheDir, cacheSubdir, "agy-"+sessionID+".bin")
		hdr, haveCache = readCacheHeader(cachePath)
	}

	if haveCache {
		// Fast path: neither DB nor WAL changed on disk. When a WAL file is
		// present, also verify the WAL header salts and next-frame slot so
		// NTFS open-handle mtime lag or in-place WAL reuse never stalls reads.
		if hdr.DBMtime == dbMtime && hdr.DBSize == dbSize &&
			hdr.WALMtime == walMtime && hdr.WALSize == walSize {
			if walSize < walHeaderSize || walProbeUnchanged(walPath, walSize, hdr) {
				return hdr.SpeedTPS
			}
		}
	}

	// Never blow the frame budget on a slow refresh; keep last known speed.
	if allow != nil && !allow() {
		if haveCache {
			return hdr.SpeedTPS
		}
		return 0
	}

	var prevWAL *walState
	var cachedRoot uint32
	sameDB := haveCache && hdr.DBMtime == dbMtime && hdr.DBSize == dbSize
	if haveCache && cachePath != "" && walSize > 0 && hdr.WALOff >= walHeaderSize && hdr.WALOff <= walSize &&
		(hdr.WALOff == walHeaderSize || hdr.PageCount > 0) {
		if full, ok := readCacheFull(cachePath); ok {
			prevWAL = &walState{
				Seq:   full.WALSeq,
				Salt1: full.WALSalt1,
				Salt2: full.WALSalt2,
				Off:   full.WALOff,
				S0:    full.WALS0,
				S1:    full.WALS1,
				Pages: full.Pages,
			}
			if sameDB {
				cachedRoot = full.GenRoot
			}
		}
	} else if sameDB && walSize == 0 {
		cachedRoot = hdr.GenRoot
	}

	res, err := readLatestSpeed(dbPath, walPath, prevWAL, cachedRoot, allow)
	if err != nil {
		// If a huge cold WAL hit the frame budget mid-scan, persist the verified
		// committed prefix (with Synced=false and stale WALMtime/WALSize=0) so
		// the next frame resumes from res.WAL.Off instead of restarting at byte 32.
		if errors.Is(err, errBudgetExceeded) && cachePath != "" && res.WAL != nil &&
			res.WAL.Off > walHeaderSize && len(res.WAL.Pages) <= maxCachedWALPages {
			prevOff := int64(0)
			if prevWAL != nil {
				prevOff = prevWAL.Off
			}
			if res.WAL.Off > prevOff {
				partialRoot := cachedRoot
				if !res.WAL.Page1Ok {
					partialRoot = 0
				}
				partial := cacheRecord{
					cacheHeader: cacheHeader{
						DBMtime:   dbMtime,
						DBSize:    dbSize,
						WALMtime:  0, // deliberately mismatched so next frame resumes
						WALSize:   0,
						OutTokens: hdr.OutTokens,
						GenIdx:    hdr.GenIdx,
						SpeedTPS:  hdr.SpeedTPS,
						GenRoot:   partialRoot,
						WALSeq:    res.WAL.Seq,
						WALSalt1:  res.WAL.Salt1,
						WALSalt2:  res.WAL.Salt2,
						WALOff:    res.WAL.Off,
						WALS0:     res.WAL.S0,
						WALS1:     res.WAL.S1,
					},
					Pages: res.WAL.Pages,
				}
				writeCacheAtomic(cachePath, &partial)
			}
		}
		if haveCache {
			return hdr.SpeedTPS
		}
		return 0
	}

	speed := res.SpeedTPS
	genIdx := res.GenIdx
	if !res.Found && haveCache {
		speed = hdr.SpeedTPS
		genIdx = hdr.GenIdx
	}

	// Mark synced only when we actually found a generation row and it didn't
	// lag behind a newly increased payload output_tokens.
	synced := res.Found && !(haveCache && outTokens > 0 && outTokens != hdr.OutTokens && res.GenIdx == hdr.GenIdx)

	if cachePath != "" {
		next := cacheRecord{
			cacheHeader: cacheHeader{
				DBMtime:   dbMtime,
				DBSize:    dbSize,
				WALMtime:  walMtime,
				WALSize:   walSize,
				OutTokens: outTokens,
				GenIdx:    genIdx,
				SpeedTPS:  speed,
				GenRoot:   res.GenRoot,
			},
		}
		if synced {
			next.Flags |= cacheFlagSynced
		}
		if res.WAL != nil {
			// Always persist the WAL checkpoint header (Seq/Salts/Off) so
			// walProbeUnchanged stays effective on unchanged frames even when
			// distinct dirty pages exceed maxCachedWALPages (in which case we
			// only drop the cached page map).
			next.WALSeq = res.WAL.Seq
			next.WALSalt1 = res.WAL.Salt1
			next.WALSalt2 = res.WAL.Salt2
			next.WALOff = res.WAL.Off
			next.WALS0 = res.WAL.S0
			next.WALS1 = res.WAL.S1
			if len(res.WAL.Pages) <= maxCachedWALPages {
				next.Pages = res.WAL.Pages
			}
		}
		writeCacheAtomic(cachePath, &next)
		maybePruneDir(filepath.Dir(cachePath))
	}

	return speed
}

type speedResult struct {
	SpeedTPS float64
	GenIdx   int64
	GenRoot  uint32
	Found    bool
	WAL      *walState
}

func readLatestSpeed(dbPath, walPath string, prevWAL *walState, cachedRoot uint32, allow func() bool) (speedResult, error) {
	sr, nextWAL, err := openSQLite(dbPath, walPath, prevWAL, allow)
	if err != nil {
		return speedResult{WAL: nextWAL}, err
	}
	defer sr.Close()

	root := cachedRoot
	if root == 0 || (nextWAL != nil && !nextWAL.Page1Ok) {
		root, err = sr.findTableRoot("gen_metadata")
		if err != nil {
			return speedResult{WAL: nextWAL}, err
		}
	}

	var out speedResult
	out.GenRoot = root
	out.WAL = nextWAL

	var sustained []float64
	var sustainedLatestRow int64
	var fallback []float64
	var fallbackLatestRow int64
	err = sr.walkTableReverse(root, maxLookbackRows, func(rowid int64, cell *cellPayload) bool {
		br := newBlobReader(sr, cell)
		dataLen, ok := seekGenDataColumn(br)
		if !ok {
			return true
		}
		m, ok := decodeGenMetrics(br, dataLen)
		if !ok {
			return true
		}
		tps, valid := computeTPS(m)
		if !valid {
			return true
		}
		if isSustainedDecode(m) {
			if len(sustained) == 0 {
				sustainedLatestRow = rowid
			}
			sustained = append(sustained, tps)
			return len(sustained) < sustainedWindow
		}
		if len(fallback) < sustainedWindow {
			if len(fallback) == 0 {
				fallbackLatestRow = rowid
			}
			fallback = append(fallback, tps)
		}
		return true
	})
	if err != nil {
		return out, err
	}
	if len(sustained) > 0 {
		out.SpeedTPS = medianTPS(sustained)
		out.GenIdx = sustainedLatestRow
		out.Found = true
	} else if len(fallback) > 0 {
		out.SpeedTPS = medianTPS(fallback)
		out.GenIdx = fallbackLatestRow
		out.Found = true
	}
	return out, nil
}

func isSustainedDecode(m genMetrics) bool {
	return m.OutputTokens >= sustainedStreamTokens && m.StreamingMS >= sustainedStreamMS
}

func medianTPS(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := slices.Clone(vals)
	slices.Sort(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2.0
}

func computeTPS(m genMetrics) (float64, bool) {
	if m.OutputTokens < minStreamTokens || !(m.StreamingMS >= minStreamMS) || math.IsInf(m.StreamingMS, 0) {
		return 0, false
	}
	tps := float64(m.OutputTokens) * 1000.0 / m.StreamingMS
	if !(tps >= 0.05 && tps <= maxDecodeTPS) {
		return 0, false
	}
	return tps, true
}

func isSafeSessionID(sid string) bool {
	if sid == "" || len(sid) > 128 {
		return false
	}
	if strings.Contains(sid, "..") || strings.ContainsAny(sid, `/\:*?"<>|`) {
		return false
	}
	for _, r := range sid {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// --- Compact binary cache ---

type cacheHeader struct {
	Flags     uint8
	DBMtime   int64
	DBSize    int64
	WALMtime  int64
	WALSize   int64
	OutTokens int64
	GenIdx    int64
	SpeedTPS  float64
	GenRoot   uint32
	WALSeq    uint32
	WALSalt1  uint32
	WALSalt2  uint32
	WALOff    int64
	WALS0     uint32
	WALS1     uint32
	PageCount uint32
}

type cacheRecord struct {
	cacheHeader
	Pages map[uint32]int64
}

func decodeCacheHeader(b []byte) (cacheHeader, bool) {
	if len(b) < cacheHeaderSize || string(b[0:4]) != cacheMagic || b[4] != cacheVersion {
		return cacheHeader{}, false
	}
	h := cacheHeader{
		Flags:     b[5],
		DBMtime:   int64(binary.LittleEndian.Uint64(b[8:16])),
		DBSize:    int64(binary.LittleEndian.Uint64(b[16:24])),
		WALMtime:  int64(binary.LittleEndian.Uint64(b[24:32])),
		WALSize:   int64(binary.LittleEndian.Uint64(b[32:40])),
		OutTokens: int64(binary.LittleEndian.Uint64(b[40:48])),
		GenIdx:    int64(binary.LittleEndian.Uint64(b[48:56])),
		SpeedTPS:  math.Float64frombits(binary.LittleEndian.Uint64(b[56:64])),
		GenRoot:   binary.LittleEndian.Uint32(b[64:68]),
		WALSeq:    binary.LittleEndian.Uint32(b[68:72]),
		WALSalt1:  binary.LittleEndian.Uint32(b[72:76]),
		WALSalt2:  binary.LittleEndian.Uint32(b[76:80]),
		WALOff:    int64(binary.LittleEndian.Uint64(b[80:88])),
		WALS0:     binary.LittleEndian.Uint32(b[88:92]),
		WALS1:     binary.LittleEndian.Uint32(b[92:96]),
		PageCount: binary.LittleEndian.Uint32(b[96:100]),
	}
	if math.IsNaN(h.SpeedTPS) || math.IsInf(h.SpeedTPS, 0) || h.SpeedTPS < 0 {
		return cacheHeader{}, false
	}
	return h, true
}

func readCacheHeader(path string) (cacheHeader, bool) {
	f, err := os.Open(path)
	if err != nil {
		return cacheHeader{}, false
	}
	defer f.Close()
	var buf [cacheHeaderSize]byte
	if _, err := io.ReadFull(f, buf[:]); err != nil {
		return cacheHeader{}, false
	}
	return decodeCacheHeader(buf[:])
}

func readCacheFull(path string) (cacheRecord, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return cacheRecord{}, false
	}
	h, ok := decodeCacheHeader(b)
	if !ok {
		return cacheRecord{}, false
	}
	if h.PageCount > maxCachedWALPages {
		return cacheRecord{}, false
	}
	want := cacheHeaderSize + int(h.PageCount)*12
	if len(b) < want {
		return cacheRecord{}, false
	}
	pages := make(map[uint32]int64, h.PageCount)
	off := cacheHeaderSize
	for i := uint32(0); i < h.PageCount; i++ {
		pno := binary.LittleEndian.Uint32(b[off : off+4])
		poff := int64(binary.LittleEndian.Uint64(b[off+4 : off+12]))
		pages[pno] = poff
		off += 12
	}
	return cacheRecord{cacheHeader: h, Pages: pages}, true
}

func writeCacheAtomic(path string, rec *cacheRecord) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	pageCount := len(rec.Pages)
	if pageCount > maxCachedWALPages {
		pageCount = 0
	}
	buf := make([]byte, cacheHeaderSize+pageCount*12)
	copy(buf[0:4], cacheMagic)
	buf[4] = cacheVersion
	buf[5] = rec.Flags
	binary.LittleEndian.PutUint64(buf[8:16], uint64(rec.DBMtime))
	binary.LittleEndian.PutUint64(buf[16:24], uint64(rec.DBSize))
	binary.LittleEndian.PutUint64(buf[24:32], uint64(rec.WALMtime))
	binary.LittleEndian.PutUint64(buf[32:40], uint64(rec.WALSize))
	binary.LittleEndian.PutUint64(buf[40:48], uint64(rec.OutTokens))
	binary.LittleEndian.PutUint64(buf[48:56], uint64(rec.GenIdx))
	binary.LittleEndian.PutUint64(buf[56:64], math.Float64bits(rec.SpeedTPS))
	binary.LittleEndian.PutUint32(buf[64:68], rec.GenRoot)
	binary.LittleEndian.PutUint32(buf[68:72], rec.WALSeq)
	binary.LittleEndian.PutUint32(buf[72:76], rec.WALSalt1)
	binary.LittleEndian.PutUint32(buf[76:80], rec.WALSalt2)
	binary.LittleEndian.PutUint64(buf[80:88], uint64(rec.WALOff))
	binary.LittleEndian.PutUint32(buf[88:92], rec.WALS0)
	binary.LittleEndian.PutUint32(buf[92:96], rec.WALS1)
	binary.LittleEndian.PutUint32(buf[96:100], uint32(pageCount))

	if pageCount > 0 {
		off := cacheHeaderSize
		for pno, poff := range rec.Pages {
			binary.LittleEndian.PutUint32(buf[off:off+4], pno)
			binary.LittleEndian.PutUint64(buf[off+4:off+12], uint64(poff))
			off += 12
		}
	}

	tmp := fmt.Sprintf("%s.%d.%d.tmp", path, os.Getpid(), time.Now().UnixNano())
	if os.WriteFile(tmp, buf, 0o644) == nil {
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
		}
	}
}

func maybePruneDir(dir string) {
	stamp := filepath.Join(dir, ".prune")
	now := time.Now()
	if fi, err := os.Stat(stamp); err == nil && now.Sub(fi.ModTime()) < pruneInterval {
		return
	}
	_ = os.WriteFile(stamp, nil, 0o644)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == ".prune" {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		age := now.Sub(fi.ModTime())
		if strings.HasSuffix(e.Name(), ".tmp") && age > tmpMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		} else if strings.HasSuffix(e.Name(), ".bin") && age > recordMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
