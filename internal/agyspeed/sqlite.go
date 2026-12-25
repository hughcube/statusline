package agyspeed

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
)

var (
	errInvalidSQLite  = errors.New("agyspeed: invalid sqlite file")
	errTableNotFound  = errors.New("agyspeed: table not found")
	errBudgetExceeded = errors.New("agyspeed: budget exceeded")
	errOverflowLoop   = errors.New("agyspeed: overflow loop")
)

const (
	sqliteMagic      = "SQLite format 3\x00"
	walMagicLE       = 0x377f0682
	walMagicBE       = 0x377f0683
	walFormatVersion = 3007000
	walHeaderSize    = 32
	walFrameHdrSize  = 24
	maxBTreeDepth    = 16
	maxOverflowPages = 4096
	maxWALScanBytes  = 64 << 20 // 64 MiB cap per single foreground scan
	walReadBufMax    = 1 << 20  // 1 MiB sequential read buffer to minimize ReadFile syscalls on Windows
	walBudgetStride  = 32       // check frame budget every 32 frames (~1 MiB)
)

// walState captures the committed WAL prefix so subsequent frames only scan
// newly appended WAL frames rather than re-reading the entire file.
type walState struct {
	Seq     uint32
	Salt1   uint32
	Salt2   uint32
	Off     int64
	S0      uint32
	S1      uint32
	Pages   map[uint32]int64
	Page1Ok bool // true if page 1 was NOT modified in this incremental scan
}

// sqliteReader provides zero-dependency, read-only access to a SQLite3 database
// with an optional WAL overlay.
type sqliteReader struct {
	db         *os.File
	wal        *os.File
	pageSize   int
	usableSize int
	walPages   map[uint32]int64
	pageCache  map[uint32][]byte
}

func openSQLite(dbPath, walPath string, prev *walState, allow func() bool) (*sqliteReader, *walState, error) {
	dbf, err := openReadShared(dbPath)
	if err != nil {
		return nil, nil, err
	}

	var hdr [100]byte
	if _, err := io.ReadFull(io.NewSectionReader(dbf, 0, 100), hdr[:]); err != nil {
		_ = dbf.Close()
		return nil, nil, errInvalidSQLite
	}
	if string(hdr[:16]) != sqliteMagic {
		_ = dbf.Close()
		return nil, nil, errInvalidSQLite
	}
	rawPS := int(binary.BigEndian.Uint16(hdr[16:18]))
	if rawPS == 1 {
		rawPS = 65536
	}
	if rawPS < 512 || rawPS > 65536 || (rawPS&(rawPS-1)) != 0 {
		_ = dbf.Close()
		return nil, nil, errInvalidSQLite
	}
	reserved := int(hdr[20])
	usable := rawPS - reserved
	if usable < 480 {
		_ = dbf.Close()
		return nil, nil, errInvalidSQLite
	}

	r := &sqliteReader{
		db:         dbf,
		pageSize:   rawPS,
		usableSize: usable,
		pageCache:  make(map[uint32][]byte, 8),
	}

	var nextWAL *walState
	if walPath != "" {
		wf, err := openReadShared(walPath)
		if err == nil {
			ws, err := scanWAL(wf, rawPS, prev, allow)
			if err != nil {
				_ = wf.Close()
				_ = dbf.Close()
				// Return partial committed WAL progress (ws) on errBudgetExceeded so
				// the caller can checkpoint it and resume next frame without starting over.
				return nil, ws, err
			}
			if ws != nil && len(ws.Pages) > 0 {
				r.wal = wf
				r.walPages = ws.Pages
			} else {
				_ = wf.Close()
			}
			nextWAL = ws
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
			// On Windows, a WAL file being deleted on close returns
			// STATUS_DELETE_PENDING (mapped to os.ErrPermission); fall back to
			// reading the main DB file cleanly instead of aborting.
			_ = dbf.Close()
			return nil, nil, err
		}
	}
	return r, nextWAL, nil
}

func (r *sqliteReader) Close() {
	if r.wal != nil {
		_ = r.wal.Close()
		r.wal = nil
	}
	if r.db != nil {
		_ = r.db.Close()
		r.db = nil
	}
}

// scanWAL validates the WAL header and scans committed frames, resuming from
// prev when the WAL identity (checkpointSeq, salt1, salt2) is unchanged.
func scanWAL(f *os.File, pageSize int, prev *walState, allow func() bool) (*walState, error) {
	fi, err := f.Stat()
	if err != nil || fi.Size() < walHeaderSize {
		return nil, nil
	}
	walSize := fi.Size()

	var hdr [walHeaderSize]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		return nil, nil
	}
	magic := binary.BigEndian.Uint32(hdr[0:4])
	var bigEndian bool
	switch magic {
	case walMagicLE:
		bigEndian = false
	case walMagicBE:
		bigEndian = true
	default:
		return nil, nil
	}
	if binary.BigEndian.Uint32(hdr[4:8]) != walFormatVersion {
		return nil, nil
	}
	if int(binary.BigEndian.Uint32(hdr[8:12])) != pageSize {
		return nil, nil
	}
	seq := binary.BigEndian.Uint32(hdr[12:16])
	salt1 := binary.BigEndian.Uint32(hdr[16:20])
	salt2 := binary.BigEndian.Uint32(hdr[20:24])
	hcs0 := binary.BigEndian.Uint32(hdr[24:28])
	hcs1 := binary.BigEndian.Uint32(hdr[28:32])

	s0, s1 := walChecksum(hdr[:24], 0, 0, bigEndian)
	if s0 != hcs0 || s1 != hcs1 {
		return nil, nil
	}

	ws := &walState{
		Seq:     seq,
		Salt1:   salt1,
		Salt2:   salt2,
		Off:     walHeaderSize,
		S0:      s0,
		S1:      s1,
		Pages:   make(map[uint32]int64),
		Page1Ok: false,
	}

	// Resume from previously verified committed prefix if the WAL generation
	// matches and the cached page map is complete (when Pages was dropped due to
	// maxCachedWALPages, rescan from byte 32 so earlier dirty pages are not lost).
	if prev != nil &&
		(prev.Off == walHeaderSize || len(prev.Pages) > 0) &&
		prev.Seq == seq &&
		prev.Salt1 == salt1 &&
		prev.Salt2 == salt2 &&
		prev.Off >= walHeaderSize &&
		prev.Off <= walSize {
		ws.Off = prev.Off
		ws.S0 = prev.S0
		ws.S1 = prev.S1
		ws.Page1Ok = true
		ws.Pages = make(map[uint32]int64, len(prev.Pages)+16)
		for k, v := range prev.Pages {
			ws.Pages[k] = v
		}
	}

	frameSize := int64(walFrameHdrSize + pageSize)
	remBytes := walSize - ws.Off
	if remBytes < frameSize {
		return ws, nil
	}

	readBufSize := int(remBytes)
	if readBufSize > walReadBufMax {
		readBufSize = walReadBufMax
	}
	if readBufSize < int(frameSize) {
		readBufSize = int(frameSize)
	}
	br := bufio.NewReaderSize(io.NewSectionReader(f, ws.Off, remBytes), readBufSize)

	buf := make([]byte, frameSize)
	pending := make(map[uint32]int64, 16)
	off := ws.Off
	curS0, curS1 := ws.S0, ws.S1
	var scanned int64
	frames := 0

	for off+frameSize <= walSize {
		if frames > 0 && frames%walBudgetStride == 0 && allow != nil && !allow() {
			return ws, errBudgetExceeded
		}
		if scanned >= maxWALScanBytes {
			return ws, errBudgetExceeded
		}
		if _, err := io.ReadFull(br, buf); err != nil {
			break
		}
		scanned += frameSize
		frames++

		fh := buf[:walFrameHdrSize]
		fSalt1 := binary.BigEndian.Uint32(fh[8:12])
		fSalt2 := binary.BigEndian.Uint32(fh[12:16])
		if fSalt1 != salt1 || fSalt2 != salt2 {
			break
		}
		curS0, curS1 = walChecksum(fh[:8], curS0, curS1, bigEndian)
		curS0, curS1 = walChecksum(buf[walFrameHdrSize:], curS0, curS1, bigEndian)
		if curS0 != binary.BigEndian.Uint32(fh[16:20]) || curS1 != binary.BigEndian.Uint32(fh[20:24]) {
			break
		}

		pageNo := binary.BigEndian.Uint32(fh[0:4])
		dbSize := binary.BigEndian.Uint32(fh[4:8])
		if pageNo > 0 {
			pending[pageNo] = off + walFrameHdrSize
		}
		off += frameSize
		if dbSize > 0 {
			for pno, poff := range pending {
				ws.Pages[pno] = poff
				if pno == 1 {
					ws.Page1Ok = false
				}
			}
			for k := range pending {
				delete(pending, k)
			}
			ws.Off = off
			ws.S0 = curS0
			ws.S1 = curS1
		}
	}

	return ws, nil
}

// walProbeUnchanged performs a minimal 56-byte check (32-byte WAL header +
// 24-byte next-frame header at hdr.WALOff) to guard against Windows NTFS
// delaying LastWriteTime updates on an open WAL handle or SQLite reusing a
// pre-allocated WAL file without changing its size.
func walProbeUnchanged(walPath string, walSize int64, hdr cacheHeader) bool {
	if walSize < walHeaderSize || hdr.WALOff < walHeaderSize || hdr.WALOff > walSize {
		return false
	}
	f, err := openReadShared(walPath)
	if err != nil {
		return false
	}
	defer f.Close()

	var wh [walHeaderSize]byte
	if _, err := f.ReadAt(wh[:], 0); err != nil {
		return false
	}
	magic := binary.BigEndian.Uint32(wh[0:4])
	if magic != walMagicLE && magic != walMagicBE {
		return false
	}
	if binary.BigEndian.Uint32(wh[12:16]) != hdr.WALSeq ||
		binary.BigEndian.Uint32(wh[16:20]) != hdr.WALSalt1 ||
		binary.BigEndian.Uint32(wh[20:24]) != hdr.WALSalt2 {
		return false
	}

	// Always probe from hdr.WALOff directly rather than gating on walSize,
	// because NTFS can lag directory-entry EndOfFile updates on an open WAL
	// handle while ReadAt still sees newly appended bytes. Walk past trailing
	// uncommitted frames (dbSize == 0) so an uncommitted tail does not defeat
	// the hot path on every frame.
	pageSize := int64(binary.BigEndian.Uint32(wh[8:12]))
	if pageSize < 512 || pageSize > 65536 || (pageSize&(pageSize-1)) != 0 {
		return false
	}
	frameSize := walFrameHdrSize + pageSize
	off := hdr.WALOff
	var fh [walFrameHdrSize]byte
	for steps := 0; steps < 64; steps++ {
		if _, err := f.ReadAt(fh[:], off); err != nil {
			break
		}
		fSalt1 := binary.BigEndian.Uint32(fh[8:12])
		fSalt2 := binary.BigEndian.Uint32(fh[12:16])
		if fSalt1 != hdr.WALSalt1 || fSalt2 != hdr.WALSalt2 {
			break
		}
		// dbSize > 0 marks a committed transaction frame -> WAL has new data.
		if binary.BigEndian.Uint32(fh[4:8]) > 0 {
			return false
		}
		off += frameSize
		if steps == 63 {
			return false
		}
	}
	return true
}

func walChecksum(b []byte, s0, s1 uint32, bigEndian bool) (uint32, uint32) {
	if bigEndian {
		for i := 0; i+8 <= len(b); i += 8 {
			s0 += binary.BigEndian.Uint32(b[i:i+4]) + s1
			s1 += binary.BigEndian.Uint32(b[i+4:i+8]) + s0
		}
		return s0, s1
	}
	for i := 0; i+8 <= len(b); i += 8 {
		s0 += binary.LittleEndian.Uint32(b[i:i+4]) + s1
		s1 += binary.LittleEndian.Uint32(b[i+4:i+8]) + s0
	}
	return s0, s1
}

// readPage returns the raw page bytes (1-based page number), reading from the
// WAL overlay first and falling back to the main database file.
func (r *sqliteReader) readPage(pageNo uint32) ([]byte, error) {
	if pageNo == 0 {
		return nil, errInvalidSQLite
	}
	if p, ok := r.pageCache[pageNo]; ok {
		return p, nil
	}
	buf := make([]byte, r.pageSize)
	if err := r.readPageSlice(pageNo, 0, buf); err != nil {
		return nil, err
	}
	if len(r.pageCache) < 16 {
		r.pageCache[pageNo] = buf
	}
	return buf, nil
}

// readPageSlice reads len(dst) bytes starting at pageOff inside pageNo.
// Used by blobReader.Skip to read just the 4-byte next-overflow pointer
// without touching the remaining 32 KiB of skipped pages.
func (r *sqliteReader) readPageSlice(pageNo uint32, pageOff int, dst []byte) error {
	if pageNo == 0 || pageOff < 0 || pageOff+len(dst) > r.pageSize {
		return errInvalidSQLite
	}
	if p, ok := r.pageCache[pageNo]; ok {
		copy(dst, p[pageOff:pageOff+len(dst)])
		return nil
	}
	if r.wal != nil {
		if walOff, ok := r.walPages[pageNo]; ok {
			if _, err := r.wal.ReadAt(dst, walOff+int64(pageOff)); err != nil {
				return err
			}
			return nil
		}
	}
	dbOff := int64(pageNo-1)*int64(r.pageSize) + int64(pageOff)
	if _, err := r.db.ReadAt(dst, dbOff); err != nil {
		return err
	}
	return nil
}

// findTableRoot locates the root page of tableName by scanning sqlite_schema (page 1).
func (r *sqliteReader) findTableRoot(tableName string) (uint32, error) {
	var found uint32
	visited := make(map[uint32]struct{}, 8)
	err := r.walkTableForward(1, 0, visited, func(_ int64, cell *cellPayload) bool {
		br := newBlobReader(r, cell)
		typ, name, root, ok := parseSchemaRow(br)
		if ok && typ == "table" && name == tableName && root > 0 {
			found = root
			return false
		}
		return true
	})
	if err != nil && !errors.Is(err, errStopWalk) {
		return 0, err
	}
	if found == 0 {
		return 0, errTableNotFound
	}
	return found, nil
}

type cellPayload struct {
	local     []byte
	firstOver uint32
	totalSize int64
}

func (r *sqliteReader) walkTableForward(pageNo uint32, depth int, visited map[uint32]struct{}, visit func(rowid int64, cell *cellPayload) bool) error {
	if depth >= maxBTreeDepth {
		return errInvalidSQLite
	}
	if _, seen := visited[pageNo]; seen {
		return errInvalidSQLite
	}
	visited[pageNo] = struct{}{}

	page, err := r.readPage(pageNo)
	if err != nil {
		return err
	}
	hdrOff := 0
	if pageNo == 1 {
		hdrOff = 100
	}
	if hdrOff+8 > len(page) {
		return errInvalidSQLite
	}
	pageType := page[hdrOff]
	cellCount := int(binary.BigEndian.Uint16(page[hdrOff+3 : hdrOff+5]))

	switch pageType {
	case 0x0d: // table leaf
		ptrBase := hdrOff + 8
		if ptrBase+cellCount*2 > len(page) {
			return errInvalidSQLite
		}
		for i := 0; i < cellCount; i++ {
			off := int(binary.BigEndian.Uint16(page[ptrBase+i*2 : ptrBase+i*2+2]))
			rowid, cell, ok := r.parseLeafCell(page, off)
			if !ok {
				continue
			}
			if !visit(rowid, cell) {
				return errStopWalk
			}
		}
	case 0x05: // table interior
		if hdrOff+12 > len(page) {
			return errInvalidSQLite
		}
		rightMost := binary.BigEndian.Uint32(page[hdrOff+8 : hdrOff+12])
		ptrBase := hdrOff + 12
		if ptrBase+cellCount*2 > len(page) {
			return errInvalidSQLite
		}
		for i := 0; i < cellCount; i++ {
			off := int(binary.BigEndian.Uint16(page[ptrBase+i*2 : ptrBase+i*2+2]))
			if off+4 > len(page) {
				continue
			}
			child := binary.BigEndian.Uint32(page[off : off+4])
			if err := r.walkTableForward(child, depth+1, visited, visit); err != nil {
				return err
			}
		}
		if rightMost > 0 {
			if err := r.walkTableForward(rightMost, depth+1, visited, visit); err != nil {
				return err
			}
		}
	default:
		return errInvalidSQLite
	}
	return nil
}

var errStopWalk = errors.New("agyspeed: stop walk")

// walkTableReverse visits rows in descending rowid order (right-to-left),
// stopping when visit returns false or maxRows have been inspected.
func (r *sqliteReader) walkTableReverse(rootPage uint32, maxRows int, visit func(rowid int64, cell *cellPayload) bool) error {
	visited := make(map[uint32]struct{}, 16)
	seen := 0
	err := r.walkTableReverseRec(rootPage, 0, visited, func(rowid int64, cell *cellPayload) bool {
		seen++
		if !visit(rowid, cell) {
			return false
		}
		return seen < maxRows
	})
	if errors.Is(err, errStopWalk) {
		return nil
	}
	return err
}

func (r *sqliteReader) walkTableReverseRec(pageNo uint32, depth int, visited map[uint32]struct{}, visit func(rowid int64, cell *cellPayload) bool) error {
	if depth >= maxBTreeDepth {
		return errInvalidSQLite
	}
	if _, seen := visited[pageNo]; seen {
		return errInvalidSQLite
	}
	visited[pageNo] = struct{}{}

	page, err := r.readPage(pageNo)
	if err != nil {
		return err
	}
	hdrOff := 0
	if pageNo == 1 {
		hdrOff = 100
	}
	if hdrOff+8 > len(page) {
		return errInvalidSQLite
	}
	pageType := page[hdrOff]
	cellCount := int(binary.BigEndian.Uint16(page[hdrOff+3 : hdrOff+5]))

	switch pageType {
	case 0x0d: // table leaf
		ptrBase := hdrOff + 8
		if ptrBase+cellCount*2 > len(page) {
			return errInvalidSQLite
		}
		for i := cellCount - 1; i >= 0; i-- {
			off := int(binary.BigEndian.Uint16(page[ptrBase+i*2 : ptrBase+i*2+2]))
			rowid, cell, ok := r.parseLeafCell(page, off)
			if !ok {
				continue
			}
			if !visit(rowid, cell) {
				return errStopWalk
			}
		}
	case 0x05: // table interior
		if hdrOff+12 > len(page) {
			return errInvalidSQLite
		}
		rightMost := binary.BigEndian.Uint32(page[hdrOff+8 : hdrOff+12])
		if rightMost > 0 {
			if err := r.walkTableReverseRec(rightMost, depth+1, visited, visit); err != nil {
				return err
			}
		}
		ptrBase := hdrOff + 12
		if ptrBase+cellCount*2 > len(page) {
			return errInvalidSQLite
		}
		for i := cellCount - 1; i >= 0; i-- {
			off := int(binary.BigEndian.Uint16(page[ptrBase+i*2 : ptrBase+i*2+2]))
			if off+4 > len(page) {
				continue
			}
			child := binary.BigEndian.Uint32(page[off : off+4])
			if err := r.walkTableReverseRec(child, depth+1, visited, visit); err != nil {
				return err
			}
		}
	default:
		return errInvalidSQLite
	}
	return nil
}

func (r *sqliteReader) parseLeafCell(page []byte, off int) (int64, *cellPayload, bool) {
	if off < 0 || off >= len(page) {
		return 0, nil, false
	}
	pSizeU, n1 := readSQLiteVarint(page[off:])
	if n1 == 0 {
		return 0, nil, false
	}
	off += n1
	rowidU, n2 := readSQLiteVarint(page[off:])
	if n2 == 0 {
		return 0, nil, false
	}
	off += n2

	pSize := int64(pSizeU)
	if pSize < 0 {
		return 0, nil, false
	}
	u := int64(r.usableSize)
	x := u - 35
	localLen := pSize
	var firstOver uint32
	if pSize > x {
		m := ((u-12)*32)/255 - 23
		k := m + ((pSize - m) % (u - 4))
		if k <= x {
			localLen = k
		} else {
			localLen = m
		}
		if int64(off)+localLen+4 > int64(len(page)) {
			return 0, nil, false
		}
		firstOver = binary.BigEndian.Uint32(page[int64(off)+localLen : int64(off)+localLen+4])
	} else {
		if int64(off)+localLen > int64(len(page)) {
			return 0, nil, false
		}
	}

	return int64(rowidU), &cellPayload{
		local:     page[off : off+int(localLen)],
		firstOver: firstOver,
		totalSize: pSize,
	}, true
}

// readSQLiteVarint decodes a SQLite big-endian varint (1..9 bytes).
func readSQLiteVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < 8 && i < len(b); i++ {
		c := b[i]
		v = (v << 7) | uint64(c&0x7f)
		if c&0x80 == 0 {
			return v, i + 1
		}
	}
	if len(b) < 9 {
		return 0, 0
	}
	v = (v << 8) | uint64(b[8])
	return v, 9
}

// blobReader streams a SQLite cell payload across its local prefix and any
// overflow pages without allocating the full payload. Skip() jumps over whole
// overflow pages by reading only their 4-byte next-page pointer.
type blobReader struct {
	r         *sqliteReader
	local     []byte
	localPos  int
	overPage  uint32 // page currently loaded or next to load
	overBuf   []byte // lazily allocated single page buffer (usableSize bytes)
	overPos   int    // current read offset inside overBuf (4..usableSize), 0 means unloaded
	overNext  uint32 // next overflow page pointer of the currently loaded overBuf
	overSteps int
	rem       int64
}

func newBlobReader(r *sqliteReader, cell *cellPayload) *blobReader {
	return &blobReader{
		r:        r,
		local:    cell.local,
		overPage: cell.firstOver,
		rem:      cell.totalSize,
	}
}

func (b *blobReader) Remaining() int64 { return b.rem }

func (b *blobReader) ensureChunk() ([]byte, error) {
	if b.rem <= 0 {
		return nil, io.EOF
	}
	if b.localPos < len(b.local) {
		n := len(b.local) - b.localPos
		if int64(n) > b.rem {
			n = int(b.rem)
		}
		return b.local[b.localPos : b.localPos+n], nil
	}
	if b.overPos > 0 && b.overPos < b.r.usableSize {
		n := b.r.usableSize - b.overPos
		if int64(n) > b.rem {
			n = int(b.rem)
		}
		return b.overBuf[b.overPos : b.overPos+n], nil
	}
	// Load the next overflow page.
	if b.overPage == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	b.overSteps++
	if b.overSteps > maxOverflowPages {
		return nil, errOverflowLoop
	}
	if b.overBuf == nil {
		b.overBuf = make([]byte, b.r.usableSize)
	}
	if err := b.r.readPageSlice(b.overPage, 0, b.overBuf); err != nil {
		return nil, err
	}
	b.overNext = binary.BigEndian.Uint32(b.overBuf[:4])
	b.overPage = b.overNext
	b.overPos = 4
	n := b.r.usableSize - 4
	if int64(n) > b.rem {
		n = int(b.rem)
	}
	return b.overBuf[4 : 4+n], nil
}

func (b *blobReader) advanceInChunk(n int) {
	if b.localPos < len(b.local) {
		b.localPos += n
	} else {
		b.overPos += n
	}
	b.rem -= int64(n)
}

func (b *blobReader) ReadByte() (byte, error) {
	chunk, err := b.ensureChunk()
	if err != nil {
		return 0, err
	}
	c := chunk[0]
	b.advanceInChunk(1)
	return c, nil
}

func (b *blobReader) ReadFull(dst []byte) error {
	if int64(len(dst)) > b.rem {
		return io.ErrUnexpectedEOF
	}
	for len(dst) > 0 {
		chunk, err := b.ensureChunk()
		if err != nil {
			return err
		}
		n := copy(dst, chunk)
		b.advanceInChunk(n)
		dst = dst[n:]
	}
	return nil
}

// Skip advances n bytes, jumping over whole overflow pages by reading only the
// 4-byte chain link rather than the full 32 KiB page body.
func (b *blobReader) Skip(n int64) error {
	if n < 0 {
		return errInvalidSQLite
	}
	if n > b.rem {
		return io.ErrUnexpectedEOF
	}
	// 1. Consume from local prefix.
	if b.localPos < len(b.local) {
		avail := int64(len(b.local) - b.localPos)
		if n <= avail {
			b.localPos += int(n)
			b.rem -= n
			return nil
		}
		b.localPos = len(b.local)
		b.rem -= avail
		n -= avail
	}
	// 2. Consume from currently buffered overflow page.
	if b.overPos > 0 && b.overPos < b.r.usableSize {
		avail := int64(b.r.usableSize - b.overPos)
		if n <= avail {
			b.overPos += int(n)
			b.rem -= n
			return nil
		}
		b.overPos = b.r.usableSize
		b.rem -= avail
		n -= avail
	}
	// 3. Fast-skip whole overflow pages by reading only their 4-byte next pointer.
	pageData := int64(b.r.usableSize - 4)
	var hdr [4]byte
	for n >= pageData {
		if b.overPage == 0 {
			return io.ErrUnexpectedEOF
		}
		b.overSteps++
		if b.overSteps > maxOverflowPages {
			return errOverflowLoop
		}
		if err := b.r.readPageSlice(b.overPage, 0, hdr[:]); err != nil {
			return err
		}
		b.overPage = binary.BigEndian.Uint32(hdr[:])
		b.overPos = 0
		b.rem -= pageData
		n -= pageData
	}
	// 4. Consume remaining tail (< pageData) inside the landing overflow page.
	if n > 0 {
		chunk, err := b.ensureChunk()
		if err != nil {
			return err
		}
		if int64(len(chunk)) < n {
			return io.ErrUnexpectedEOF
		}
		b.advanceInChunk(int(n))
	}
	return nil
}

func (b *blobReader) ReadSQLiteVarint() (uint64, int, error) {
	var v uint64
	for i := 0; i < 8; i++ {
		c, err := b.ReadByte()
		if err != nil {
			return 0, 0, err
		}
		v = (v << 7) | uint64(c&0x7f)
		if c&0x80 == 0 {
			return v, i + 1, nil
		}
	}
	c, err := b.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	v = (v << 8) | uint64(c)
	return v, 9, nil
}

func serialTypeSize(st uint64) (int64, bool) {
	switch st {
	case 0, 8, 9:
		return 0, true
	case 1:
		return 1, true
	case 2:
		return 2, true
	case 3:
		return 3, true
	case 4:
		return 4, true
	case 5:
		return 6, true
	case 6, 7:
		return 8, true
	case 10, 11:
		return 0, false
	default:
		if st%2 == 0 {
			return int64((st - 12) / 2), true
		}
		return int64((st - 13) / 2), true
	}
}

func readRecordInt(b *blobReader, st uint64) (int64, error) {
	switch st {
	case 8:
		return 0, nil
	case 9:
		return 1, nil
	}
	sz, ok := serialTypeSize(st)
	if !ok || sz <= 0 || sz > 8 {
		return 0, errInvalidSQLite
	}
	var buf [8]byte
	if err := b.ReadFull(buf[:sz]); err != nil {
		return 0, err
	}
	var v int64
	if buf[0]&0x80 != 0 {
		v = -1
	}
	for i := int64(0); i < sz; i++ {
		v = (v << 8) | int64(buf[i])
	}
	return v, nil
}

func readRecordHeader(b *blobReader) ([]uint64, error) {
	hdrSize, n, err := b.ReadSQLiteVarint()
	if err != nil || hdrSize < uint64(n) || hdrSize > 4096 {
		return nil, errInvalidSQLite
	}
	var types []uint64
	read := uint64(n)
	for read < hdrSize {
		st, sn, err := b.ReadSQLiteVarint()
		if err != nil {
			return nil, err
		}
		read += uint64(sn)
		types = append(types, st)
	}
	if read != hdrSize {
		return nil, errInvalidSQLite
	}
	return types, nil
}

// parseSchemaRow extracts (type, name, rootpage) from a sqlite_schema row.
func parseSchemaRow(b *blobReader) (typ, name string, root uint32, ok bool) {
	types, err := readRecordHeader(b)
	if err != nil || len(types) < 4 {
		return "", "", 0, false
	}
	// Column 0: type (TEXT)
	if types[0] < 13 || types[0]%2 == 0 {
		return "", "", 0, false
	}
	s0, _ := serialTypeSize(types[0])
	if s0 > 64 {
		return "", "", 0, false
	}
	b0 := make([]byte, s0)
	if err := b.ReadFull(b0); err != nil {
		return "", "", 0, false
	}
	typ = string(b0)

	// Column 1: name (TEXT)
	if types[1] < 13 || types[1]%2 == 0 {
		return "", "", 0, false
	}
	s1, _ := serialTypeSize(types[1])
	if s1 > 256 {
		return "", "", 0, false
	}
	b1 := make([]byte, s1)
	if err := b.ReadFull(b1); err != nil {
		return "", "", 0, false
	}
	name = string(b1)

	// Column 2: tbl_name (skip)
	s2, valid := serialTypeSize(types[2])
	if !valid || b.Skip(s2) != nil {
		return "", "", 0, false
	}

	// Column 3: rootpage (INT)
	rv, err := readRecordInt(b, types[3])
	if err != nil || rv <= 0 || rv > math.MaxUint32 {
		return "", "", 0, false
	}
	return typ, name, uint32(rv), true
}

// seekGenDataColumn positions b at the start of column 1 (`data` BLOB) of a
// gen_metadata row and returns its exact byte length.
func seekGenDataColumn(b *blobReader) (int64, bool) {
	types, err := readRecordHeader(b)
	if err != nil || len(types) < 2 {
		return 0, false
	}
	// Column 0: idx (INTEGER PRIMARY KEY -> stored as NULL, skip if non-zero)
	s0, ok := serialTypeSize(types[0])
	if !ok || b.Skip(s0) != nil {
		return 0, false
	}
	// Column 1: data (BLOB -> even serialType >= 12)
	if types[1] < 12 || types[1]%2 != 0 {
		return 0, false
	}
	dataLen, _ := serialTypeSize(types[1])
	if dataLen <= 0 || dataLen > b.Remaining() {
		return 0, false
	}
	return dataLen, true
}
