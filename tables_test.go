package main

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io/ioutil"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

type pxField struct {
	name string
	kind byte
	size int
}

type pxFile struct {
	version    byte
	codepage   int
	blockKB    int
	headerSize int
	recSize    int
	records    int
	perBlock   int
	order      []int
	fields     []pxField
	rows       [][]byte
}

func (f pxFile) defaults() pxFile {
	if f.version == 0 {
		f.version = 0x0C
	}
	if f.codepage == 0 {
		f.codepage = 1252
	}
	if f.blockKB == 0 {
		f.blockKB = 2
	}
	if f.recSize == 0 {
		for _, c := range f.fields {
			if c.kind == 0x17 {
				f.recSize += 17
			} else {
				f.recSize += c.size
			}
		}
	}
	if f.records == 0 {
		f.records = len(f.rows)
	}
	if f.perBlock == 0 {
		f.perBlock = (f.blockKB*1024 - 6) / f.recSize
	}
	if f.order == nil {
		for i := 0; i*f.perBlock < len(f.rows); i++ {
			f.order = append(f.order, i+1)
		}
	}
	return f
}

func (f pxFile) header() []byte {
	info, tableName := 0x78, 79
	if f.version < 5 {
		info = 0x58
	}
	if f.version == 0x0C {
		tableName = 261
	}
	names := []byte{}
	for _, c := range f.fields {
		names = append(append(names, c.name...), 0)
	}
	used := info + 6*len(f.fields) + 4 + tableName + len(names)
	if f.headerSize == 0 {
		f.headerSize = (used + 0x7FF) / 0x800 * 0x800
	}
	h := make([]byte, f.headerSize)
	le := binary.LittleEndian
	le.PutUint16(h[0x00:], uint16(f.recSize))
	le.PutUint16(h[0x02:], uint16(f.headerSize))
	h[0x04] = 2
	h[0x05] = byte(f.blockKB)
	le.PutUint32(h[0x06:], uint32(f.records))
	le.PutUint16(h[0x0C:], uint16(len(f.order)))
	if len(f.order) > 0 {
		le.PutUint16(h[0x0E:], uint16(f.order[0]))
		le.PutUint16(h[0x10:], uint16(f.order[len(f.order)-1]))
	}
	le.PutUint16(h[0x21:], uint16(len(f.fields)))
	h[0x39] = f.version
	if f.version >= 5 {
		le.PutUint32(h[0x25:], 0xFF00FF00)
		le.PutUint16(h[0x6A:], uint16(f.codepage))
	}
	for i, c := range f.fields {
		h[info+2*i], h[info+2*i+1] = c.kind, byte(c.size)
	}
	copy(h[used-len(names):], names)
	return h
}

func (f pxFile) encode() []byte {
	f = f.defaults()
	size := f.blockKB * 1024
	data := make([]byte, len(f.order)*size)
	for i, number := range f.order {
		b := data[(number-1)*size:][:size]
		if i+1 < len(f.order) {
			binary.LittleEndian.PutUint16(b[0:], uint16(f.order[i+1]))
		}
		rows := f.rows[i*f.perBlock:]
		if len(rows) > f.perBlock {
			rows = rows[:f.perBlock]
		}
		binary.LittleEndian.PutUint16(b[4:], uint16(int16((len(rows)-1)*f.recSize)))
		for r, row := range rows {
			copy(b[6+r*f.recSize:], row)
		}
	}
	return append(f.header(), data...)
}

func writeFile(t *testing.T, path string, content []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := ioutil.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
}

func fromHex(t *testing.T, parts ...string) []byte {
	var out []byte
	for _, p := range parts {
		b, err := hex.DecodeString(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b...)
	}
	return out
}

func padded(text string, size int) string {
	return hex.EncodeToString(append([]byte(text), make([]byte, size-len(text))...))
}

type dbfColumn struct {
	name string
	kind byte
	size int
	dec  int
}

type dbfFile struct {
	version byte
	ldid    byte
	recLen  int
	records int
	columns []dbfColumn
	rows    []string
}

func (f dbfFile) encode() []byte {
	if f.version == 0 {
		f.version = 0x03
	}
	if f.ldid == 0 {
		f.ldid = 0x57
	}
	if f.records == 0 {
		f.records = len(f.rows)
	}
	hdrLen := 32 + 32*len(f.columns) + 1
	h := make([]byte, hdrLen)
	h[0], h[1], h[2], h[3] = f.version, 126, 11, 10
	recLen := 1
	for i, c := range f.columns {
		d := h[32+32*i:]
		copy(d[:11], c.name)
		d[11], d[16], d[17] = c.kind, byte(c.size), byte(c.dec)
		recLen += c.size
		if c.kind == 'C' && c.size > 255 {
			d[17] = byte(c.size >> 8)
		}
	}
	if f.recLen > 0 {
		recLen = f.recLen
	}
	binary.LittleEndian.PutUint32(h[4:], uint32(f.records))
	binary.LittleEndian.PutUint16(h[8:], uint16(hdrLen))
	binary.LittleEndian.PutUint16(h[10:], uint16(recLen))
	h[29] = f.ldid
	h[hdrLen-1] = 0x0D
	for _, row := range f.rows {
		h = append(append(h, ' '), row...)
	}
	return append(h, 0x1A)
}

func soon() time.Time { return time.Now().Add(100 * time.Millisecond) }

func readAll(t *testing.T, path string) ([]map[string]interface{}, error) {
	var rows []map[string]interface{}
	err := withTable(path, newTimeLimit(), func(table *Table) error {
		return table.Each(func(rec []byte) bool {
			rows = append(rows, table.RowMap(rec, nil))
			return true
		})
	})
	return rows, err
}

func sourceIn(t *testing.T, dir string) string {
	setRoots([]string{dir})
	found := Scan([]string{dir})
	if len(found) != 1 {
		t.Fatalf("erwartet eine Quelle in %s, gefunden %d", dir, len(found))
	}
	return found[0].ID
}

func ask(tool string, args map[string]interface{}) (map[string]interface{}, error) {
	raw, _ := json.Marshal(args)
	res, err := callTool(tool, raw)
	if err != nil {
		return nil, err
	}
	return res.(map[string]interface{}), nil
}

func rowMatches(row []interface{}, words []string) bool {
	table := &Table{Codepage: 1252}
	var rec []byte
	for _, v := range row {
		text, isText := v.(string)
		c := column{offset: len(rec)}
		for _, r := range text {
			rec = append(rec, byte(r))
		}
		if isText {
			c.size, c.text = len(rec)-c.offset, len(rec)-c.offset
		}
		table.columns = append(table.columns, c)
		table.Fields = append(table.Fields, Field{})
	}
	return newMatcher(table, words).matches(rec)
}

func allParadoxTypes() []pxField {
	return []pxField{
		{"Kürzel", 0x01, 12}, {"Datum", 0x02, 4}, {"Kurz", 0x03, 2}, {"Lang", 0x04, 4}, {"Währung", 0x05, 8},
		{"Zahl", 0x06, 8}, {"Logisch", 0x09, 1}, {"Notiz", 0x0C, 18}, {"Bild", 0x0D, 10}, {"Brief", 0x0E, 16},
		{"Ole", 0x0F, 10}, {"Grafik", 0x10, 10}, {"Zeit", 0x14, 4}, {"Zeitpunkt", 0x15, 8}, {"Nr", 0x16, 4},
		{"Betrag", 0x17, 6}, {"Bytes", 0x18, 5}, {"Ort", 0x01, 12},
	}
}

func latin1(s string) string {
	var b []byte
	for _, r := range s {
		b = append(b, byte(r))
	}
	return string(b)
}

func paradoxTypesFile(t *testing.T) pxFile {
	fields := allParadoxTypes()
	for i := range fields {
		fields[i].name = latin1(fields[i].name)
	}
	blob := strings.Repeat("00", 10)
	return pxFile{fields: fields, rows: [][]byte{
		fromHex(t, padded(latin1("Müller"), 12), "800b4921", "7fff", "7ffeee8f", "3fd751eb851eb851", "bfff4b1465e89225", "81",
			padded("Hallo", 8), blob, blob, padded("Brief", 6), blob, blob, blob, "82667c98", "c2cd1208ae27c000", "80000002",
			"46ffffffffffffffffffffffffbfffffff", "0102030405", padded("Musterstadt", 12)),
		fromHex(t, padded("leer", 12), "00000000", "0000", "00000000", "0000000000000000", "0000000000000000", "00",
			padded("", 8), blob, blob, padded("", 6), blob, blob, blob, "00000000", "0000000000000000", "00000000",
			"0600000000000000000000000000000000", "0000000000", padded("", 12)),
		fromHex(t, padded("null", 12), "800af93b", "8000", "80000000", "c02a010624dd2f1b", "8000000000000000", "80",
			padded("", 8), blob, blob, padded("", 6), blob, blob, blob, "80000000", "c2cc418cd7b9c000", "80000003",
			"c600000000000000000000000013123457", "0000000000", padded("Ende", 12)),
	}}
}

func TestParadoxReadsEveryFieldType(t *testing.T) {
	path := filepath.Join(tempDir(t), "TYPEN.DB")
	defer os.RemoveAll(filepath.Dir(path))
	writeFile(t, path, paradoxTypesFile(t).encode())
	rows, err := readAll(t, path)
	if err != nil {
		t.Fatal(err)
	}
	want := []map[string]interface{}{
		{"Kürzel": "Müller", "Datum": "2026-01-01", "Kurz": int64(-1), "Lang": int64(-70001), "Währung": -12.34, "Zahl": 1.95583,
			"Logisch": true, "Notiz": "Hallo", "Brief": "Brief", "Zeit": "11:11:11", "Zeitpunkt": "2026-10-02 00:34:56", "Nr": int64(2), "Betrag": -40.0, "Ort": "Musterstadt"},
		{"Kürzel": "leer"},
		{"Kürzel": "null", "Datum": "1970-01-01", "Kurz": int64(0), "Lang": int64(0), "Währung": 13.002, "Zahl": 0.0, "Logisch": false,
			"Zeit": "00:00:00", "Zeitpunkt": "1970-01-01 11:00:00", "Nr": int64(3), "Betrag": 13.123457, "Ort": "Ende"},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d Zeilen statt %d", len(rows), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(rows[i], want[i]) {
			t.Errorf("Zeile %d:\n%v\nerwartet\n%v", i, rows[i], want[i])
		}
	}
}

func TestLargestNumberReachesReplado(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, filepath.Join(dir, "PREISE.DB"), pxFile{fields: []pxField{{"Name", 0x01, 12}, {"BisMenge", 0x06, 8}}, rows: [][]byte{
		fromHex(t, padded("Hans Meier", 12), "c059000000000000"),
		fromHex(t, padded("Anna Schmidt", 12), "ffefffffffffffff"),
	}}.encode())
	source := sourceIn(t, dir)
	for tool, args := range map[string]map[string]interface{}{
		"query":          {"source": source, "table": "PREISE"},
		"search":         {"source": source, "text": "Schmidt"},
		"describe_table": {"source": source, "table": "PREISE"},
	} {
		res, err := ask(tool, args)
		if err != nil {
			t.Fatal(err)
		}
		if b, err := json.Marshal(res); err != nil || !strings.Contains(string(b), `"BisMenge":1.7976931348623157e+308`) {
			t.Errorf("%s: %s %v", tool, b, err)
		}
	}
}

func TestParadoxTimestampsCanBeFiltered(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, filepath.Join(dir, "TYPEN.DB"), paradoxTypesFile(t).encode())
	res, err := ask("query", map[string]interface{}{"source": sourceIn(t, dir), "table": "Typen", "fields": []string{"Zeitpunkt"},
		"where": []map[string]interface{}{{"field": "Zeitpunkt", "op": "gte", "value": "2026-01-01"}}})
	if err != nil {
		t.Fatal(err)
	}
	if rows := res["rows"].([]map[string]interface{}); len(rows) != 1 || rows[0]["Zeitpunkt"] != "2026-10-02 00:34:56" {
		t.Fatalf("ab 2026-01-01: %+v", rows)
	}
}

func TestParadoxDecimalsKeepEveryDigit(t *testing.T) {
	cases := []struct {
		raw    string
		places int
		want   interface{}
	}{
		{"c600000000000000000000000040000000", 6, 40.0},
		{"c200000000000000000000000000125000", 2, 1250.0},
		{"c012345678901234567890123456789012", 0, "12345678901234567890123456789012"},
		{"42fffffffffffffedcba9876fedcba9876", 2, "-12345678901234567.89"},
		{"c600000000000000000000000013123457", 4, nil},
		{"c6000000000000000000000000131234af", 6, nil},
		{"0600000000000000000000000000000000", 6, nil},
	}
	for _, c := range cases {
		if got := pxDecimal(fromHex(t, c.raw), c.places); got != c.want {
			t.Errorf("%s: %v statt %v", c.raw, got, c.want)
		}
	}
}

func TestParadoxVersionsAndBlockSizes(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	fields := []pxField{{"Nr", 0x04, 4}, {"Name", 0x01, 20}}
	var rows [][]byte
	for i := 0; i < 500; i++ {
		row := make([]byte, 24)
		binary.BigEndian.PutUint32(row, uint32(i)|1<<31)
		copy(row[4:], "Kunde "+strconv.Itoa(i))
		rows = append(rows, row)
	}
	check := func(name string, f pxFile) {
		f.fields, f.rows = fields, rows
		path := filepath.Join(dir, name+".DB")
		writeFile(t, path, f.encode())
		if info, err := sniffTable(path, "", soon()); err != nil || info == nil || info.Rows != 500 {
			t.Errorf("%s nicht erkannt: %+v %v", name, info, err)
		}
		got, err := readAll(t, path)
		if err != nil || len(got) != 500 || got[499]["Name"] != "Kunde 499" || got[499]["Nr"] != int64(499) {
			t.Errorf("%s: %d Zeilen, %v", name, len(got), err)
		}
	}
	for _, version := range []byte{0x03, 0x04, 0x05, 0x09, 0x0A, 0x0B, 0x0C} {
		check("V"+strconv.Itoa(int(version)), pxFile{version: version})
	}
	for _, kb := range []int{1, 2, 3, 4, 8, 16, 32} {
		check("B"+strconv.Itoa(kb), pxFile{blockKB: kb})
	}
	check("ALT", pxFile{version: 0x03, blockKB: 1, headerSize: 237})
}

func TestUnknownRecordLengthIsRefused(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	px := paradoxTypesFile(t)
	px.recSize = px.defaults().recSize + 13
	writeFile(t, filepath.Join(dir, "PX.DB"), px.encode())
	writeFile(t, filepath.Join(dir, "DBF.DBF"), dbfFile{recLen: 40, columns: []dbfColumn{{"NAME", 'C', 10, 0}, {"ORT", 'C', 10, 0}}, rows: []string{strings.Repeat("x", 39)}}.encode())
	source := sourceIn(t, dir)
	for _, table := range []string{"PX", "DBF"} {
		for _, tool := range []string{"query", "describe_table"} {
			_, err := ask(tool, map[string]interface{}{"source": source, "table": table})
			if err == nil || !strings.Contains(err.Error(), "Tabelle "+table+": der Aufbau ist unbekannt") {
				t.Errorf("%s %s: %v", tool, table, err)
			}
		}
	}
}

func TestDBFReadsLongClipperText(t *testing.T) {
	path := filepath.Join(tempDir(t), "NOTIZEN.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	long := "Der Kunde wünscht " + strings.Repeat("sehr ", 40) + "viel"
	columns := []dbfColumn{{"NR", 'N', 5, 0}, {"TEXT", 'C', 300, 0}, {"DATUM", 'D', 8, 0}, {"BETRAG", 'N', 10, 2}, {"ORT", 'C', 12, 0}}
	row := " 4711" + latin1(long) + strings.Repeat(" ", 300-len(latin1(long))) + "20261002" + "    714.50" + "Musterstadt "
	writeFile(t, path, dbfFile{columns: columns, rows: []string{row}}.encode())
	rows, err := readAll(t, path)
	want := map[string]interface{}{"NR": int64(4711), "TEXT": long, "DATUM": "2026-10-02", "BETRAG": 714.5, "ORT": "Musterstadt"}
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0], want) {
		t.Fatalf("%v %v", rows, err)
	}
}

func TestDBFIgnoresDecimalsOfShortText(t *testing.T) {
	path := filepath.Join(tempDir(t), "KUNDEN.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	writeFile(t, path, dbfFile{columns: []dbfColumn{{"NAME", 'C', 10, 7}, {"ORT", 'C', 6, 3}}, rows: []string{"Hans MeierBerlin"}}.encode())
	rows, err := readAll(t, path)
	if err != nil || len(rows) != 1 || rows[0]["NAME"] != "Hans Meier" || rows[0]["ORT"] != "Berlin" {
		t.Fatalf("%v %v", rows, err)
	}
}

func TestDBFReadsEveryFieldType(t *testing.T) {
	path := filepath.Join(tempDir(t), "TYPEN.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	columns := []dbfColumn{
		{latin1("STRAßE"), 'C', 8, 0}, {"EAN", 'N', 19, 0}, {"KURS", 'F', 9, 5}, {"DATUM", 'D', 8, 0}, {"AKTIV", 'L', 1, 0},
		{"LFD", 'I', 4, 0}, {"PREIS", 'Y', 8, 4}, {"FAKTOR", 'B', 8, 0}, {"ZEIT", 'T', 8, 0}, {"NOTIZ", 'M', 4, 0},
	}
	full := latin1("Am Bühl ") + "9223372036854775807" + "  1.95583" + "20240229" + "J" +
		string(fromHex(t, "67120000", "70b2060000000000", "2592e865144bff3f", "848e2500", "5ff6f201", "00000000"))
	broken := "Garten  " + "nan                " + "*********" + " ueb-er-" + "?" +
		string(fromHex(t, "00000000", "0000000000000000", "000000000000f87f", "2020202020202020", "00000000"))
	writeFile(t, path, dbfFile{version: 0x30, columns: columns, rows: []string{full, broken}}.encode())
	rows, err := readAll(t, path)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %v", rows, err)
	}
	want := map[string]interface{}{"STRAßE": "Am Bühl", "EAN": int64(9223372036854775807), "KURS": 1.95583, "DATUM": "2024-02-29", "AKTIV": true,
		"LFD": int64(4711), "PREIS": 43.8896, "FAKTOR": 1.95583, "ZEIT": "2026-10-02 09:05:00"}
	if !reflect.DeepEqual(rows[0], want) {
		t.Errorf("%v\nerwartet\n%v", rows[0], want)
	}
	if want := map[string]interface{}{"STRAßE": "Garten", "LFD": int64(0), "PREIS": 0.0}; !reflect.DeepEqual(rows[1], want) {
		t.Errorf("unlesbare Werte: %v", rows[1])
	}
}

func TestNumbersLoseOnlyNoise(t *testing.T) {
	for in, want := range map[float64]interface{}{0.1 + 0.2: 0.3, 1234.5600000001: 1234.56, 1.95583: 1.95583, 0.0000123: 0.0000123, 4711: 4711.0, 0: 0.0, 1e17: 1e17,
		math.MaxFloat64: math.MaxFloat64, -math.MaxFloat64: -math.MaxFloat64, math.Inf(1): nil} {
		if got := number(in); got != want {
			t.Errorf("%v: %v statt %v", in, got, want)
		}
	}
}
