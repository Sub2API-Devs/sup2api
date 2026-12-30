package acp

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
)

// A minimal read-only SQLite reader, enough to read the rows of one table of agy's conversation database without
// CGO. It includes transactions that are still only in the write-ahead log. Every offset comes from the file, so
// every access is bounds checked and a damaged or half-written file yields fewer rows, never a panic.
// Format: https://www.sqlite.org/fileformat2.html

const (
	sqliteMagic       = "SQLite format 3\x00"
	walHeaderSize     = 32
	walFrameHeader    = 24
	maxSQLitePayload  = 256 << 20
	maxBTreeDepth     = 32
	pageInteriorTable = 0x05
	pageLeafTable     = 0x0d
)

type sqliteFile struct {
	main     []byte
	wal      map[uint32][]byte // the committed pages of the log
	pageSize int
	usable   int
}

type sqliteRow struct {
	rowID int64
	texts []string // text columns in order
	ints  []int64  // integer columns in order
	blobs [][]byte // blob columns in order
}

// openSQLite loads path and its log. It returns nil when path is no SQLite database.
func openSQLite(path string) *sqliteFile {
	// The log goes first: a checkpoint in between then only means that the main file is newer.
	walRaw, _ := os.ReadFile(path + "-wal")
	main, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	db := &sqliteFile{main: main}
	db.wal, db.pageSize = readWAL(walRaw)
	header := db.wal[1]
	if header == nil {
		header = main
	}
	if len(header) < 100 || string(header[:16]) != sqliteMagic {
		return nil
	}
	db.pageSize = int(binary.BigEndian.Uint16(header[16:]))
	if db.pageSize == 1 {
		db.pageSize = 65536
	}
	db.usable = db.pageSize - int(header[20])
	if db.pageSize < 512 || db.usable < 480 {
		return nil
	}
	return db
}

// readWAL returns the pages of all committed frames, the latest version of each.
func readWAL(raw []byte) (pages map[uint32][]byte, pageSize int) {
	if len(raw) < walHeaderSize {
		return nil, 0
	}
	var order binary.ByteOrder = binary.LittleEndian
	switch binary.BigEndian.Uint32(raw) {
	case 0x377f0682:
	case 0x377f0683:
		order = binary.BigEndian
	default:
		return nil, 0
	}
	pageSize = int(binary.BigEndian.Uint32(raw[8:]))
	if pageSize < 512 || pageSize > 65536 {
		return nil, 0
	}
	salt := raw[16:24]
	s0, s1 := walChecksum(order, 0, 0, raw[:24])
	if !checksumMatches(raw[24:32], s0, s1) {
		return nil, 0
	}
	pages = make(map[uint32][]byte)
	uncommitted := make(map[uint32][]byte)
	size := walFrameHeader + pageSize
	for off := walHeaderSize; off+size <= len(raw); off += size {
		frame := raw[off : off+size]
		s0, s1 = walChecksum(order, s0, s1, frame[:8])
		s0, s1 = walChecksum(order, s0, s1, frame[walFrameHeader:])
		if !bytes.Equal(frame[8:16], salt) || !checksumMatches(frame[16:24], s0, s1) {
			break // left over from before the last checkpoint, or still being written
		}
		uncommitted[binary.BigEndian.Uint32(frame)] = frame[walFrameHeader:]
		if binary.BigEndian.Uint32(frame[4:]) != 0 { // the last frame of a transaction
			for n, page := range uncommitted {
				pages[n] = page
			}
			clear(uncommitted)
		}
	}
	return pages, pageSize
}

func walChecksum(order binary.ByteOrder, s0, s1 uint32, data []byte) (uint32, uint32) {
	for i := 0; i+8 <= len(data); i += 8 {
		s0 += order.Uint32(data[i:]) + s1
		s1 += order.Uint32(data[i+4:]) + s0
	}
	return s0, s1
}

func checksumMatches(stored []byte, s0, s1 uint32) bool {
	return binary.BigEndian.Uint32(stored) == s0 && binary.BigEndian.Uint32(stored[4:]) == s1
}

func (db *sqliteFile) page(n uint32) []byte {
	if p := db.wal[n]; p != nil {
		return p
	}
	start := (int64(n) - 1) * int64(db.pageSize)
	if n == 0 || start+int64(db.pageSize) > int64(len(db.main)) {
		return nil
	}
	return db.main[start : start+int64(db.pageSize)]
}

// tableRoot looks a table up in the schema table, whose rows are (type, name, tbl_name, rootpage, sql).
func (db *sqliteFile) tableRoot(name string) uint32 {
	var root uint32
	db.eachRow(1, func(row sqliteRow) {
		if len(row.texts) >= 2 && row.texts[0] == "table" && row.texts[1] == name && len(row.ints) > 0 &&
			row.ints[0] > 0 && row.ints[0] <= math.MaxUint32 {
			root = uint32(row.ints[0])
		}
	})
	return root
}

// eachRow visits the rows of the table b-tree at root in rowid order.
func (db *sqliteFile) eachRow(root uint32, visit func(sqliteRow)) {
	db.walk(root, 0, make(map[uint32]bool), visit)
}

func (db *sqliteFile) walk(n uint32, depth int, seen map[uint32]bool, visit func(sqliteRow)) {
	page := db.page(n)
	if page == nil || seen[n] || depth > maxBTreeDepth {
		return
	}
	seen[n] = true
	head := 0
	if n == 1 {
		head = 100 // the file header
	}
	kind := page[head]
	cells := int(binary.BigEndian.Uint16(page[head+3:]))
	pointers := head + 8
	if kind == pageInteriorTable {
		pointers = head + 12
	} else if kind != pageLeafTable {
		return
	}
	for i := 0; i < cells && pointers+2*i+2 <= len(page); i++ {
		at := int(binary.BigEndian.Uint16(page[pointers+2*i:]))
		if kind == pageLeafTable {
			db.visitCell(page, at, visit)
		} else if at+4 <= len(page) {
			db.walk(binary.BigEndian.Uint32(page[at:]), depth+1, seen, visit)
		}
	}
	if kind == pageInteriorTable {
		db.walk(binary.BigEndian.Uint32(page[head+8:]), depth+1, seen, visit)
	}
}

func (db *sqliteFile) visitCell(page []byte, at int, visit func(sqliteRow)) {
	size, at, ok := sqliteVarint(page, at)
	if !ok || size > maxSQLitePayload {
		return
	}
	rowID, at, ok := sqliteVarint(page, at)
	if !ok {
		return
	}
	payload := db.payload(page, at, int(size))
	if payload == nil {
		return
	}
	if row, ok := decodeRecord(payload); ok {
		row.rowID = int64(rowID)
		visit(row)
	}
}

// payload returns a cell's record, joined from its overflow pages when it does not fit on the leaf.
func (db *sqliteFile) payload(page []byte, at, size int) []byte {
	local := size
	if limit := db.usable - 35; size > limit {
		least := (db.usable-12)*32/255 - 23
		local = least + (size-least)%(db.usable-4)
		if local > limit {
			local = least
		}
	}
	if at+local > len(page) {
		return nil
	}
	if local == size {
		return page[at : at+size]
	}
	if at+local+4 > len(page) {
		return nil
	}
	out := bytes.Clone(page[at : at+local])
	next := binary.BigEndian.Uint32(page[at+local:])
	for len(out) < size { // each round adds at least one byte, so a cycle ends as well
		overflow := db.page(next)
		if len(overflow) < db.usable {
			return nil
		}
		out = append(out, overflow[4:4+min(size-len(out), db.usable-4)]...)
		next = binary.BigEndian.Uint32(overflow)
	}
	return out
}

// decodeRecord splits a record into its columns by the exact lengths in its header.
func decodeRecord(rec []byte) (row sqliteRow, ok bool) {
	headerSize, at, ok := sqliteVarint(rec, 0)
	if !ok || headerSize > uint64(len(rec)) {
		return row, false
	}
	body := int(headerSize)
	for at < int(headerSize) {
		var serial uint64
		if serial, at, ok = sqliteVarint(rec, at); !ok {
			return row, false
		}
		size := serialSize(serial)
		if size > uint64(len(rec)-body) {
			return row, false
		}
		row.add(serial, rec[body:body+int(size)])
		body += int(size)
	}
	return row, true
}

func serialSize(serial uint64) uint64 {
	if serial >= 12 {
		return (serial - 12) / 2
	}
	return []uint64{0, 1, 2, 3, 4, 6, 8, 8, 0, 0, 0, 0}[serial]
}

func (r *sqliteRow) add(serial uint64, value []byte) {
	switch {
	case serial >= 12 && serial%2 == 0:
		r.blobs = append(r.blobs, value)
	case serial >= 12:
		r.texts = append(r.texts, string(value))
	case serial >= 1 && serial <= 6:
		n := int64(int8(value[0]))
		for _, b := range value[1:] {
			n = n<<8 | int64(b)
		}
		r.ints = append(r.ints, n)
	case serial == 8 || serial == 9:
		r.ints = append(r.ints, int64(serial-8))
	}
}

// sqliteVarint reads SQLite's big-endian variable length integer.
func sqliteVarint(buf []byte, at int) (value uint64, next int, ok bool) {
	for i := range 9 {
		if at < 0 || at+i >= len(buf) {
			return 0, 0, false
		}
		b := buf[at+i]
		if i == 8 {
			return value<<8 | uint64(b), at + 9, true
		}
		value = value<<7 | uint64(b&0x7f)
		if b&0x80 == 0 {
			return value, at + i + 1, true
		}
	}
	return 0, 0, false
}
