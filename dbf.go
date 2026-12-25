package main

import (
	"encoding/binary"
	"io"
	"math"
	"strconv"
	"strings"
)

const (
	dbfDeleted   = '*'
	dbfEnd       = 0x1A
	julianOffset = 1721425
)

type dbfHeader struct {
	version        byte
	numRecords     int64
	hdrLen, recLen int
	ldid           int
}

func parseDBFHeader(b []byte) (*dbfHeader, bool) {
	if len(b) < 32 {
		return nil, false
	}
	h := &dbfHeader{version: b[0], numRecords: int64(binary.LittleEndian.Uint32(b[4:])), hdrLen: le16(b, 8), recLen: le16(b, 10), ldid: int(b[29])}
	switch h.version {
	case 0x02, 0x03, 0x04, 0x05, 0x30, 0x31, 0x32, 0x43, 0x63, 0x83, 0x8B, 0x8E, 0xCB, 0xF5, 0xFB:
	default:
		return nil, false
	}
	mm, dd := int(b[2]), int(b[3])
	if mm < 1 || mm > 12 || dd < 1 || dd > 31 {
		return nil, false
	}
	if h.hdrLen < 33 || h.recLen < 2 {
		return nil, false
	}
	return h, true
}

var ldidCP = map[int]int{0x01: 437, 0x02: 850, 0x03: 1252, 0x37: 850, 0x57: 1252, 0x58: 1252, 0x59: 1252, 0x64: 852, 0xC8: 1250, 0xC9: 1251}

type dbfField struct {
	name      string
	typ       byte
	size, dec int
}

func dbfFields(b []byte) []dbfField {
	var fs []dbfField
	for p := 32; p+32 <= len(b) && b[p] != 0x0D; p += 32 {
		fs = append(fs, dbfField{name: string(trimNul(b[p : p+11])), typ: b[p+11], size: int(b[p+16]), dec: int(b[p+17])})
	}
	return fs
}

func isDBFText(typ byte) bool { return typ == 'C' || typ == 'V' }

func dbfColumns(fs []dbfField, longText bool) ([]column, int) {
	var cols []column
	offset := 1
	for _, f := range fs {
		c := column{kind: f.typ, offset: offset, size: f.size}
		if longText && f.typ == 'C' {
			c.size += f.dec << 8
		}
		if isDBFText(f.typ) {
			c.text = c.size
		}
		cols = append(cols, c)
		offset += c.size
	}
	return cols, offset
}

type dbfLayout struct {
	start   int64
	recLen  int
	records int64
}

func openDBF(d *tableData) (*Table, error) {
	b, err := d.at(0, 32)
	if err != nil {
		return nil, err
	}
	h, ok := parseDBFHeader(b)
	if !ok {
		return nil, problemLayout
	}
	if b, err = d.at(0, h.hdrLen); err != nil {
		return nil, err
	}
	fs := dbfFields(b)
	cols, recLen := dbfColumns(fs, true)
	if recLen != h.recLen {
		cols, recLen = dbfColumns(fs, false)
	}
	if len(fs) == 0 || recLen != h.recLen {
		return nil, problemLayout
	}
	cp, ok := ldidCP[h.ldid]
	if !ok {
		if cp, err = d.guessCodepage(int64(h.hdrLen)); err != nil {
			return nil, err
		}
	}
	t := &Table{Format: "dbf", Codepage: cp, columns: cols, data: d, layout: &dbfLayout{start: int64(h.hdrLen), recLen: h.recLen, records: h.numRecords}}
	for _, f := range fs {
		t.Fields = append(t.Fields, Field{Name: decodeCP([]byte(f.name), cp), Type: dbfTypeName(f.typ)})
	}
	return t, nil
}

func (l *dbfLayout) walk(d *tableData, visit func(rec []byte) bool) error {
	for r := int64(0); r < l.records; r++ {
		rec, err := d.at(l.start+r*int64(l.recLen), l.recLen)
		if err == io.ErrUnexpectedEOF || (err == nil && rec[0] == dbfEnd) {
			return problemIncomplete(r, l.records)
		}
		if err != nil {
			return err
		}
		if rec[0] != dbfDeleted && !visit(rec) {
			return nil
		}
	}
	return nil
}

func dbfTypeName(t byte) string {
	switch t {
	case 'C', 'V':
		return "text"
	case 'N', 'F', 'B', 'Y', 'O':
		return "number"
	case 'I', '+':
		return "integer"
	case 'D':
		return "date"
	case 'T', '@':
		return "timestamp"
	case 'L':
		return "bool"
	case 'M', 'G', 'P':
		return "memo"
	}
	return "binary"
}

func (l *dbfLayout) value(c column, d []byte) interface{} {
	switch c.kind {
	case 'N', 'F':
		return dbfNumber(strings.TrimSpace(string(trimNul(d))))
	case 'D':
		return dbfDate(string(d))
	case 'L':
		return dbfBool(d)
	case 'I', '+':
		if len(d) == 4 {
			return int64(int32(binary.LittleEndian.Uint32(d)))
		}
	case 'Y':
		if len(d) == 8 {
			return float64(int64(binary.LittleEndian.Uint64(d))) / 10000
		}
	case 'B', 'O':
		if len(d) == 8 {
			return number(math.Float64frombits(binary.LittleEndian.Uint64(d)))
		}
	case 'T', '@':
		if len(d) == 8 {
			return dbfMoment(int64(int32(binary.LittleEndian.Uint32(d))), int64(int32(binary.LittleEndian.Uint32(d[4:]))))
		}
	}
	return nil
}

func dbfNumber(s string) interface{} {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	v, err := strconv.ParseFloat(strings.Replace(s, ",", ".", -1), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return v
}

func dbfDate(s string) interface{} {
	if len(s) != 8 || s == "00000000" {
		return nil
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return nil
		}
	}
	return s[0:4] + "-" + s[4:6] + "-" + s[6:8]
}

func dbfBool(d []byte) interface{} {
	if len(d) == 0 {
		return nil
	}
	switch d[0] {
	case 'T', 't', 'Y', 'y', 'J', 'j':
		return true
	case 'F', 'f', 'N', 'n':
		return false
	}
	return nil
}

func dbfMoment(julian, millis int64) interface{} {
	seconds := (millis + 500) / 1000
	return momentText(julian-julianOffset+seconds/86400, seconds%86400*1000)
}
