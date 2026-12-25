package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"strconv"
	"strings"
)

const (
	pxAlpha     = 0x01
	pxDate      = 0x02
	pxShort     = 0x03
	pxLong      = 0x04
	pxCurrency  = 0x05
	pxNumber    = 0x06
	pxLogical   = 0x09
	pxMemo      = 0x0C
	pxFmtMemo   = 0x0E
	pxTime      = 0x14
	pxTimestamp = 0x15
	pxAutoInc   = 0x16
	pxBCD       = 0x17

	pxBCDSize     = 17
	pxBlobPointer = 10
	pxBlockHeader = 6
	pxExactDigits = 15
)

func le16(b []byte, o int) int { return int(binary.LittleEndian.Uint16(b[o:])) }

type pxHeader struct {
	recSize, hdrSize, blockSize, numFields, firstBlock int
	numRecords                                         int64
	fileType, version                                  byte
	encrypted                                          bool
}

func (h *pxHeader) extended() bool { return h.version >= 5 }

func (h *pxHeader) fieldsAt() int {
	if h.extended() {
		return 0x78
	}
	return 0x58
}

func (h *pxHeader) namesAt() int {
	tableName := 79
	if h.version >= 0x0C {
		tableName = 261
	}
	return h.fieldsAt() + 2*h.numFields + 4 + 4*h.numFields + tableName
}

func parsePxHeader(b []byte) (*pxHeader, bool) {
	if len(b) < 0x78 {
		return nil, false
	}
	h := &pxHeader{
		recSize: le16(b, 0), hdrSize: le16(b, 2), fileType: b[4], blockSize: int(b[5]) * 1024,
		numRecords: int64(binary.LittleEndian.Uint32(b[6:])), firstBlock: le16(b, 0x0E),
		numFields: le16(b, 0x21), version: b[0x39],
	}
	switch b[5] {
	case 1, 2, 3, 4, 8, 16, 32:
	default:
		return nil, false
	}
	if h.fileType != 0 && h.fileType != 2 {
		return nil, false
	}
	if h.version < 3 || h.version > 0x0C {
		return nil, false
	}
	if h.recSize == 0 || h.numFields == 0 || h.numFields > 255 || h.hdrSize < h.namesAt() || h.extended() && h.hdrSize%0x800 != 0 {
		return nil, false
	}
	enc := binary.LittleEndian.Uint32(b[0x25:])
	if enc == 0xFF00FF00 {
		enc = 0
		if h.extended() {
			enc = binary.LittleEndian.Uint32(b[0x5C:])
		}
	}
	h.encrypted = enc != 0
	return h, true
}

type pxLayout struct {
	start     int64
	recSize   int
	blockSize int
	first     int
	records   int64
}

func openParadox(d *tableData) (*Table, error) {
	b, err := d.at(0, 0x78)
	if err != nil {
		return nil, err
	}
	h, ok := parsePxHeader(b)
	if !ok {
		return nil, problemLayout
	}
	if h.encrypted {
		return nil, problemCrypted
	}
	if b, err = d.at(0, h.hdrSize); err != nil {
		return nil, err
	}
	cols, names, err := pxColumns(h, b)
	if err != nil {
		return nil, err
	}
	cp := 0
	if h.extended() {
		cp = le16(b, 0x6A)
	}
	if _, ok := codepages[cp]; !ok {
		if cp, err = d.guessCodepage(int64(h.hdrSize)); err != nil {
			return nil, err
		}
	}
	t := &Table{Format: "paradox", Codepage: cp, columns: cols, data: d, layout: &pxLayout{start: int64(h.hdrSize), recSize: h.recSize, blockSize: h.blockSize, first: h.firstBlock, records: h.numRecords}}
	for i, c := range cols {
		t.Fields = append(t.Fields, Field{Name: decodeCP([]byte(names[i]), cp), Type: pxTypeName(c.kind)})
	}
	return t, nil
}

func pxColumns(h *pxHeader, b []byte) ([]column, []string, error) {
	info, p := h.fieldsAt(), h.namesAt()
	cols := make([]column, h.numFields)
	names := make([]string, h.numFields)
	offset := 0
	for i := range cols {
		c := column{kind: b[info+2*i], size: int(b[info+2*i+1]), offset: offset}
		if c.kind == pxBCD {
			c.places, c.size = c.size, pxBCDSize
		}
		c.text = pxTextSize(c.kind, c.size)
		cols[i] = c
		offset += c.size
		end := bytes.IndexByte(b[p:], 0)
		if end < 0 {
			return nil, nil, problemDamaged
		}
		names[i] = string(b[p : p+end])
		p += end + 1
	}
	if offset != h.recSize {
		return nil, nil, problemLayout
	}
	return cols, names, nil
}

func pxTextSize(kind byte, size int) int {
	switch kind {
	case pxAlpha:
		return size
	case pxMemo, pxFmtMemo:
		if size > pxBlobPointer {
			return size - pxBlobPointer
		}
	}
	return 0
}

func (l *pxLayout) walk(d *tableData, visit func(rec []byte) bool) error {
	rows := int64(0)
	seen := make([]bool, (d.size-l.start)/int64(l.blockSize)+2)
	for block := l.first; block > 0 && block < len(seen) && !seen[block]; {
		seen[block] = true
		b, err := l.block(d, block)
		if err != nil {
			return err
		}
		if b == nil {
			break
		}
		for r := 0; r < l.rowsIn(b); r++ {
			rows++
			if !visit(b[pxBlockHeader+r*l.recSize:][:l.recSize]) {
				return nil
			}
		}
		block = le16(b, 0)
	}
	if rows < l.records {
		return problemIncomplete(rows, l.records)
	}
	return nil
}

func (l *pxLayout) block(d *tableData, number int) ([]byte, error) {
	off := l.start + int64(number-1)*int64(l.blockSize)
	n := int64(l.blockSize)
	if off+n > d.size {
		n = d.size - off
	}
	if n < pxBlockHeader {
		return nil, nil
	}
	return d.at(off, int(n))
}

func (l *pxLayout) rowsIn(b []byte) int {
	more := int(int16(le16(b, 4)))
	if more < 0 || more/l.recSize >= (l.blockSize-pxBlockHeader)/l.recSize {
		return 0
	}
	rows := more/l.recSize + 1
	if present := (len(b) - pxBlockHeader) / l.recSize; rows > present {
		return present
	}
	return rows
}

func pxTypeName(t byte) string {
	switch t {
	case pxAlpha:
		return "text"
	case pxDate:
		return "date"
	case pxShort, pxLong, pxAutoInc:
		return "integer"
	case pxCurrency:
		return "currency"
	case pxNumber, pxBCD:
		return "number"
	case pxLogical:
		return "bool"
	case pxMemo, pxFmtMemo:
		return "memo"
	case pxTime:
		return "time"
	case pxTimestamp:
		return "timestamp"
	}
	return "binary"
}

func allZero(d []byte) bool {
	for _, c := range d {
		if c != 0 {
			return false
		}
	}
	return true
}

func pxFloat(d []byte) float64 {
	bits := binary.BigEndian.Uint64(d)
	if bits>>63 == 1 {
		return math.Float64frombits(bits &^ (1 << 63))
	}
	return math.Float64frombits(^bits)
}

func pxInt(d []byte) int64 {
	return int64(int32(binary.BigEndian.Uint32(d) ^ 1<<31))
}

func pxValueSize(kind byte) int {
	switch kind {
	case pxShort:
		return 2
	case pxDate, pxLong, pxTime, pxAutoInc:
		return 4
	case pxCurrency, pxNumber, pxTimestamp:
		return 8
	case pxLogical:
		return 1
	case pxBCD:
		return pxBCDSize
	}
	return 0
}

func (l *pxLayout) value(c column, d []byte) interface{} {
	if len(d) != pxValueSize(c.kind) || allZero(d) {
		return nil
	}
	switch c.kind {
	case pxDate:
		return dayText(pxInt(d))
	case pxTime:
		return timeText(pxInt(d))
	case pxLong, pxAutoInc:
		return pxInt(d)
	case pxShort:
		return int64(int16(binary.BigEndian.Uint16(d) ^ 1<<15))
	case pxCurrency, pxNumber:
		return number(pxFloat(d))
	case pxTimestamp:
		return pxMoment(pxFloat(d))
	case pxLogical:
		return d[0]&0x7f != 0
	case pxBCD:
		return pxDecimal(d, c.places)
	}
	return nil
}

func pxMoment(millis float64) interface{} {
	millis = math.Round(millis)
	if !(millis >= dayMillis && millis < (lastDay+1)*dayMillis) {
		return nil
	}
	n := int64(millis)
	return momentText(n/dayMillis, n%dayMillis)
}

func pxDecimal(d []byte, places int) interface{} {
	negative := d[0]&0x80 == 0
	digits := make([]byte, 2*(pxBCDSize-1))
	if places != int(d[0]&0x3f) || places > len(digits) {
		return nil
	}
	for i := range digits {
		digit := d[1+i/2]
		if i%2 == 0 {
			digit >>= 4
		}
		digit &= 0x0f
		if negative {
			digit ^= 0x0f
		}
		if digit > 9 {
			return nil
		}
		digits[i] = '0' + digit
	}
	point := len(digits) - places
	whole := strings.TrimLeft(string(digits[:point]), "0")
	part := strings.TrimRight(string(digits[point:]), "0")
	text := nonEmpty(whole, "0")
	if part != "" {
		text += "." + part
	}
	if negative {
		text = "-" + text
	}
	if len(whole)+len(part) > pxExactDigits {
		return text
	}
	v, _ := strconv.ParseFloat(text, 64)
	return v
}
