package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/ioutil"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var customerColumns = []dbfColumn{{"NR", 'N', 6, 0}, {"NAME", 'C', 20, 0}}

func customerRow(nr int, name string) string {
	number := strconv.Itoa(nr)
	return strings.Repeat(" ", 6-len(number)) + number + name + strings.Repeat(" ", 20-len(name))
}

func customers(names ...string) dbfFile {
	f := dbfFile{columns: customerColumns}
	for i, name := range names {
		f.rows = append(f.rows, customerRow(i+1, name))
	}
	return f
}

func manyCustomers(n int) dbfFile {
	var names []string
	for i := 0; i < n; i++ {
		names = append(names, "Kunde "+strconv.Itoa(i))
	}
	return customers(names...)
}

func hitTables(res map[string]interface{}) []string {
	var out []string
	for _, h := range res["hits"].([]map[string]interface{}) {
		out = append(out, h["table"].(string))
	}
	return out
}

func withoutCache() func() {
	tableCache.mu.Lock()
	old := tableCache.used
	tableCache.used = cacheLimit
	tableCache.mu.Unlock()
	return func() {
		tableCache.mu.Lock()
		tableCache.used = old
		tableCache.mu.Unlock()
	}
}

func TestDamagedTableDoesNotHideTheOthers(t *testing.T) {
	good := customers("Hans Meier", "Anna Schmidt").encode()
	many := manyCustomers(200).encode()
	px := paradoxTypesFile(t)
	px.version, px.codepage = 0x0C, 866
	unknownCodepage := px.encode()
	wrongLength := append([]byte(nil), many...)
	wrongLength[32+16] = 200
	zeroed := append([]byte(nil), many...)
	for i := 500; i < 3000; i++ {
		zeroed[i] = 0
	}
	brokenChain := pxFile{fields: []pxField{{"Name", 0x01, 60}}, perBlock: 2, rows: make([][]byte, 20)}
	for i := range brokenChain.rows {
		brokenChain.rows[i] = fromHex(t, padded("Kunde", 60))
	}
	chain := brokenChain.encode()
	binary.LittleEndian.PutUint16(chain[0x800+2*0x800:], 0)
	cases := []struct {
		name    string
		file    string
		content []byte
		silent  bool
	}{
		{"Datei endet im Kopf", "DEFEKT.DBF", many[:80], false},
		{"Datei endet mitten in den Daten", "DEFEKT.DBF", many[:len(many)/2], false},
		{"Feldlänge im Kopf falsch", "DEFEKT.DBF", wrongLength, false},
		{"Bereich mit Nullen überschrieben", "DEFEKT.DBF", zeroed, true},
		{"Paradox endet im Kopf, Zeichensatz unbekannt", "DEFEKT.DB", unknownCodepage[:0x7F0], false},
		{"Paradox-Blockkette reißt ab", "DEFEKT.DB", chain, false},
		{"Paradox endet mitten in einem Block", "DEFEKT.DB", chain[:0x800+0x800/2], false},
	}
	for _, c := range cases {
		dir := tempDir(t)
		writeFile(t, filepath.Join(dir, "KUNDEN.DBF"), good)
		writeFile(t, filepath.Join(dir, c.file), c.content)
		source := sourceIn(t, dir)
		res, err := ask("search", map[string]interface{}{"source": source, "text": "Meier"})
		if err != nil {
			t.Errorf("%s: Treffer in der heilen Tabelle fehlt: %v", c.name, err)
			continue
		}
		if tables := hitTables(res); !reflect.DeepEqual(tables, []string{"KUNDEN"}) {
			t.Errorf("%s: Treffer in %v", c.name, tables)
		}
		problems, _ := res["errors"].(map[string]string)
		if (problems["DEFEKT"] == "") != c.silent {
			t.Errorf("%s: Meldungen %v", c.name, problems)
		}
		_, err = ask("search", map[string]interface{}{"source": source, "text": "gibtesnicht"})
		if !c.silent && (err == nil || !strings.Contains(err.Error(), "Tabelle DEFEKT: ")) {
			t.Errorf("%s: ohne Treffer kommt %v", c.name, err)
		}
		if _, err := ask("query", map[string]interface{}{"source": source, "table": "KUNDEN"}); err != nil {
			t.Errorf("%s: heile Tabelle nicht lesbar: %v", c.name, err)
		}
		os.RemoveAll(dir)
	}
}

func TestQueryOnTruncatedTableSaysSo(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	whole := manyCustomers(100).encode()
	writeFile(t, filepath.Join(dir, "KUNDEN.DBF"), whole[:len(whole)/2])
	source := sourceIn(t, dir)
	for _, tool := range []string{"query", "describe_table"} {
		res, err := ask(tool, map[string]interface{}{"source": source, "table": "kunden"})
		if err != nil {
			t.Fatal(err)
		}
		if problems, _ := res["errors"].(map[string]string); !strings.Contains(problems["KUNDEN"], "von 100 Zeilen waren lesbar") {
			t.Errorf("%s: %v", tool, res["errors"])
		}
	}
	_, err := ask("query", map[string]interface{}{"source": source, "table": "kunden", "where": []map[string]interface{}{{"field": "NR", "op": "eq", "value": 99}}})
	if err == nil || !strings.Contains(err.Error(), "Tabelle KUNDEN: nur ") {
		t.Errorf("ohne passende Zeile: %v", err)
	}
}

func halfOf(f dbfFile) []byte {
	whole := f.encode()
	return whole[:len(whole)-f.recordLength()*len(f.rows)/2]
}

func (f dbfFile) recordLength() int { return int(binary.LittleEndian.Uint16(f.encode()[10:])) }

func TestUnreadableTableIsNamed(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, filepath.Join(dir, "KUNDEN.DBF"), customers("Hans Meier").encode())
	writeFile(t, filepath.Join(dir, "DEFEKT.DBF"), halfOf(customers("a", "b", "c", "d")))
	source := sourceIn(t, dir)
	const problem = "nur 2 von 4 Zeilen waren lesbar, die Datei ist beschädigt oder wird gerade geändert"
	res, err := ask("search", map[string]interface{}{"source": source, "text": "Meier"})
	if err != nil || len(hitTables(res)) != 1 || !reflect.DeepEqual(res["errors"], map[string]string{"DEFEKT": problem}) {
		t.Errorf("mit Treffer: %v %v", res, err)
	}
	for _, text := range []string{"Schmidt", "Schmidt AG", "Dr Schmidt"} {
		_, err = ask("search", map[string]interface{}{"source": source, "text": text})
		if err == nil || err.Error() != "Nichts gefunden, aber nicht alles war lesbar. Tabelle DEFEKT: "+problem {
			t.Errorf("%q ohne Treffer: %v", text, err)
		}
	}
	res, err = ask("search", map[string]interface{}{"source": source, "text": "Schmidt GmbH Musterstadt"})
	if err != nil || len(hitTables(res)) != 0 || !reflect.DeepEqual(res["errors"], map[string]string{"DEFEKT": problem}) {
		t.Errorf("Replado sucht nur nach einem leeren Ergebnis Wort für Wort weiter, bekommt aber %v %v", res, err)
	}
	if _, err := ask("search", map[string]interface{}{"source": source, "table": "GIBTESNICHT", "text": "Meier"}); err == nil {
		t.Error("Suche in unbekannter Tabelle meldet nichts")
	}
}

func TestDeletedHelperTableIsNoGap(t *testing.T) {
	defer useAppDir(t)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, filepath.Join(dir, "KUNDEN.DBF"), customers("Hans Meier").encode())
	helper := filepath.Join(dir, "TEMP0001.DBF")
	writeFile(t, helper, customers("Zwischenergebnis").encode())
	c := &Config{Folders: []Folder{{Path: dir, Confirmed: true, Confirmation: confirmationText}}}
	s := &scanner{}
	s.ensure(c, false)
	source := getSources()[0].ID
	os.Remove(helper)
	for _, text := range []string{"Meier", "Schmidt", "Schmidt GmbH Musterstadt"} {
		res, err := ask("search", map[string]interface{}{"source": source, "text": text})
		if err != nil || res["errors"] != nil || len(hitTables(res)) != map[string]int{"Meier": 1}[text] {
			t.Errorf("%q: %v %v", text, res, err)
		}
	}
	for tool, args := range map[string]map[string]interface{}{
		"search":         {"source": source, "table": "temp0001", "text": "Zwischenergebnis"},
		"query":          {"source": source, "table": "Temp0001"},
		"describe_table": {"source": source, "table": "TEMP0001"},
	} {
		if _, err := ask(tool, args); err == nil || !strings.HasSuffix(err.Error(), "Tabelle TEMP0001: die Datei ist nicht mehr da") {
			t.Errorf("%s nach der gelöschten Tabelle selbst: %v", tool, err)
		}
	}
	if s.ensure(c, false); len(getSources()[0].Tables) != 2 {
		t.Error("bei jeder Abfrage neu eingelesen")
	}
	s.at = s.at.Add(-soonRescan)
	if s.ensure(c, false); len(getSources()[0].Tables) != 1 {
		t.Error("nach einer Minute nicht neu eingelesen")
	}
	s.at = s.at.Add(-soonRescan)
	before := s.at
	if s.ensure(c, false); s.at != before {
		t.Error("ohne neuen Anlass wieder eingelesen")
	}
}

func TestReplacedTableIsFoundAgain(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "KUNDEN.DBF")
	writeFile(t, path, customers("Hans Meier").encode())
	writeFile(t, filepath.Join(dir, "ARTIKEL.DBF"), customers("Tragrolle", "Lager").encode())
	source := sourceIn(t, dir)
	if err := os.Rename(path, path+".neu"); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(busyWaitMax/5, func() { os.Rename(path+".neu", path) })
	res, err := ask("search", map[string]interface{}{"source": source, "text": "Meier"})
	if err != nil || !reflect.DeepEqual(hitTables(res), []string{"KUNDEN"}) {
		t.Fatalf("während des Austauschs: %v %v", res, err)
	}
}

func TestDeletedTableWithATwinIsNotCountedTwice(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, filepath.Join(dir, "KUNDEN.DBF"), customers("Hans Meier").encode())
	twin := filepath.Join(dir, "KUNDEN.DB")
	writeFile(t, twin, pxFile{fields: []pxField{{"NAME", 0x01, 12}}, rows: [][]byte{fromHex(t, padded("Hans Meier", 12)), fromHex(t, padded("Anna", 12)), fromHex(t, padded("Karl", 12))}}.encode())
	source := sourceIn(t, dir)
	if res, err := ask("search", map[string]interface{}{"source": source, "text": "Meier"}); err != nil || len(hitTables(res)) != 2 {
		t.Fatalf("%v %v", res, err)
	}
	os.Remove(twin)
	if res, err := ask("search", map[string]interface{}{"source": source, "text": "Meier"}); err != nil || len(hitTables(res)) != 1 || res["errors"] != nil {
		t.Errorf("%v %v", res, err)
	}
}

func TestEmptiedFolderIsNotTakenForNothingFound(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "KUNDEN.DBF")
	writeFile(t, path, customers("Hans Meier").encode())
	source := sourceIn(t, dir)
	os.Remove(path)
	_, err := ask("search", map[string]interface{}{"source": source, "text": "Meier"})
	if err == nil || !strings.Contains(err.Error(), "Tabelle KUNDEN: die Datei ist nicht mehr da") {
		t.Fatalf("%v", err)
	}
}

func slowDisk(perBlock time.Duration) func() {
	readAt = func(f *os.File, p []byte, off int64) (int, error) {
		time.Sleep(perBlock * time.Duration(len(p)) / readAheadMax)
		return f.ReadAt(p, off)
	}
	return func() { readAt = (*os.File).ReadAt }
}

func searchWithin(t *testing.T, tables []TableInfo, text string, within time.Duration) *tableSearch {
	found := &tableSearch{words: searchWords(text), limit: 10, problems: map[string]string{}}
	now := time.Now()
	if err := found.readAll(tables, timeLimit{locks: now, end: now.Add(within)}); err != nil {
		t.Fatal(err)
	}
	return found
}

func TestSmallTablesAreSearchedBeforeLargeOnes(t *testing.T) {
	defer slowDisk(20 * time.Millisecond)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	bigTable(t, filepath.Join(dir, "ATRPOS.DBF"), 90<<20)
	bigTable(t, filepath.Join(dir, "AUFTRAG.DBF"), 70<<20)
	many := manyCustomers(3000)
	many.rows[2999] = customerRow(3000, "Anna Schmidt")
	writeFile(t, filepath.Join(dir, "KUNDEN.DBF"), many.encode())
	sourceIn(t, dir)
	tables, err := getSources()[0].searchable("")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, ti := range tables {
		names = append(names, ti.Name)
	}
	if !reflect.DeepEqual(names, []string{"KUNDEN", "AUFTRAG", "ATRPOS"}) {
		t.Fatalf("Reihenfolge %v", names)
	}
	found := searchWithin(t, tables, "Schmidt", 600*time.Millisecond)
	if len(found.hits) != 1 || found.hits[0]["table"] != "KUNDEN" {
		t.Errorf("Kunde nicht gefunden: %v", found.hits)
	}
	want := map[string]string{"AUFTRAG": problemSlow.Error(), "ATRPOS": problemSlow.Error()}
	if !reflect.DeepEqual(found.problems, want) {
		t.Errorf("Hinweise: %v", found.problems)
	}
}

func TestLargeTableLeavesTimeForTheOthers(t *testing.T) {
	defer slowDisk(20 * time.Millisecond)()
	defer withoutCache()()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	var tables []TableInfo
	for _, name := range []string{"EINS", "ZWEI", "DREI"} {
		path := filepath.Join(dir, name+".DBF")
		bigTable(t, path, 80<<20)
		f, err := os.OpenFile(path, os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteAt([]byte(" Anna Schmidt"), 32+2*32+1)
		f.Close()
		tables = append(tables, TableInfo{Name: name, file: path})
	}
	found := searchWithin(t, tables, "Schmidt", time.Second)
	if len(found.hits) != 3 || len(found.problems) != 3 {
		t.Fatalf("%d Treffer, %v", len(found.hits), found.problems)
	}
}

func TestInterruptedLoadingStillFindsWhatWasRead(t *testing.T) {
	defer slowDisk(20 * time.Millisecond)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "KUNDEN.DBF")
	bigTable(t, path, 40<<20)
	f, err := os.OpenFile(path, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteAt([]byte(" Anna Schmidt"), 2<<20-(2<<20-97)%251)
	f.Close()
	table := TableInfo{Name: "KUNDEN", file: path}
	found := searchWithin(t, []TableInfo{table}, "Schmidt", 300*time.Millisecond)
	if len(found.hits) != 1 || found.problems["KUNDEN"] != problemSlow.Error() {
		t.Fatalf("%v %v", found.hits, found.problems)
	}
	readAt = (*os.File).ReadAt
	if found = searchWithin(t, []TableInfo{table}, "Meier", 20*time.Second); len(found.hits) != 1 || len(found.problems) != 0 {
		t.Fatalf("danach: %v %v", found.hits, found.problems)
	}
}

func TestPartsSharedWithOtherSearchesAreNeverOverwritten(t *testing.T) {
	path := filepath.Join(tempDir(t), "KUNDEN.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	content := manyCustomers(20000).encode()
	writeFile(t, path, content)
	loaded := append(make([]byte, 0, len(content)), content[:100000]...)
	d := &tableData{path: path, size: int64(len(content)), limit: newTimeLimit(), began: time.Now(), buf: loaded, shared: true}
	defer d.close()
	for off := int64(0); off+27 <= d.size; off += 27 {
		if rec, err := d.at(off, 27); err != nil || !bytes.Equal(rec, content[off:off+27]) {
			t.Fatalf("ab Byte %d: %q %v", off, rec, err)
		}
	}
	if !bytes.Equal(loaded, content[:100000]) {
		t.Error("der gemeinsame Teil wurde überschrieben")
	}
}

func TestSortedQueryNeverAnswersFromAPartOfTheTable(t *testing.T) {
	defer withoutCache()()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, filepath.Join(dir, "KURZ.DBF"), halfOf(manyCustomers(100)))
	writeFile(t, filepath.Join(dir, "AUFTRAG.DBF"), manyCustomers(20000).encode())
	source := sourceIn(t, dir)
	const order = ". Die richtige Reihenfolge steht damit nicht fest"
	newest := map[string]interface{}{"source": source, "table": "KURZ", "order_by": "NR", "desc": true, "limit": 1}
	if res, err := ask("query", newest); err == nil || !strings.HasPrefix(err.Error(), "Tabelle KURZ: nur 50 von 100 Zeilen waren lesbar") || !strings.HasSuffix(err.Error(), order) {
		t.Errorf("abgeschnitten: %v %v", res, err)
	}
	newest["where"] = []map[string]interface{}{{"field": "NR", "op": "eq", "value": 99}}
	if res, err := ask("query", newest); err == nil || strings.HasSuffix(err.Error(), order) {
		t.Errorf("ohne passende Zeile: %v %v", res, err)
	}
	err := withTable(filepath.Join(dir, "AUFTRAG.DBF"), newTimeLimit(), func(table *Table) error {
		table.data.limit.end = time.Now().Add(-time.Second)
		res, rows, err := queryTable(table, toolArgs{OrderBy: "NR", Desc: true, Limit: 1})
		if res != nil || rows != 0 {
			t.Errorf("unvollständig gelesen, geliefert wird %v", res)
		}
		return err
	})
	if err == nil || err.Error() != problemSlow.Error()+order {
		t.Errorf("Zeitablauf: %v", err)
	}
	delete(newest, "where")
	newest["table"] = "AUFTRAG"
	if res, err := ask("query", newest); err != nil || res["rows"].([]map[string]interface{})[0]["NR"] != int64(20000) {
		t.Errorf("vollständig: %v %v", res, err)
	}
}

func TestReadProblemsArePlain(t *testing.T) {
	cases := map[error]string{
		&os.PathError{Op: "open", Path: "/daten/KUNDEN.DB", Err: lockedError}:        "gerade von einem anderen Programm gesperrt, bitte später noch einmal versuchen",
		&os.PathError{Op: "open", Path: "/daten/KUNDEN.DB", Err: os.ErrPermission}:   "der Connector darf die Datei nicht lesen",
		&os.PathError{Op: "open", Path: "/daten/KUNDEN.DB", Err: errors.New("Netz")}: "die Datei lässt sich nicht lesen (Netz)",
	}
	for err, want := range cases {
		if got := problemOf(err).Error(); got != want {
			t.Errorf("%v: %q", err, got)
		}
	}
	if problemOf(nil) != nil {
		t.Error("ohne Fehler darf keine Meldung kommen")
	}
}

func TestShortLocksAreWaitedFor(t *testing.T) {
	tries := 0
	err := whileBusy(time.Now().Add(5*time.Second), func() error {
		tries++
		if tries < 4 {
			return &os.PathError{Op: "open", Path: "x", Err: lockedError}
		}
		return nil
	})
	if err != nil || tries != 4 {
		t.Fatalf("%d Versuche, %v", tries, err)
	}
	tries = 0
	start := time.Now()
	err = whileBusy(start.Add(60*time.Millisecond), func() error { tries++; return lockedError })
	if err != lockedError || tries < 2 || time.Since(start) > time.Second {
		t.Fatalf("dauerhaft gesperrt: %d Versuche in %v, %v", tries, time.Since(start), err)
	}
	tries = 0
	if whileBusy(time.Now().Add(time.Second), func() error { tries++; return os.ErrNotExist }); tries != 1 {
		t.Fatalf("andere Fehler dürfen nicht wiederholt werden, %d Versuche", tries)
	}
}

func bigTable(t *testing.T, path string, size int64) int {
	columns := []dbfColumn{{"NAME", 'C', 20, 0}, {"FREI", 'M', 230, 0}}
	const recLen = 251
	header := dbfFile{columns: columns}.encode()
	header = header[:len(header)-1]
	records := int((size - int64(len(header))) / recLen)
	binary.LittleEndian.PutUint32(header[4:], uint32(records))
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	last := " Hans Meier" + strings.Repeat(" ", 10)
	if _, err := f.Write(header); err == nil {
		_, err = f.WriteAt([]byte(last), int64(len(header))+int64(records-1)*recLen)
	}
	if err == nil {
		err = f.Truncate(int64(len(header)) + int64(records)*recLen)
	}
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func allocatedBy(do func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	do()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestLargeTablesAreNeverLoadedWhole(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	records := bigTable(t, filepath.Join(dir, "GROSS.DBF"), 600<<20)
	source := sourceIn(t, dir)
	calls := map[string]map[string]interface{}{
		"search":         {"source": source, "text": "Meier"},
		"query":          {"source": source, "table": "GROSS", "order_by": "NAME", "desc": true, "limit": 1},
		"describe_table": {"source": source, "table": "GROSS", "sample": 1},
	}
	for tool, args := range calls {
		var res map[string]interface{}
		var err error
		used := allocatedBy(func() { res, err = ask(tool, args) })
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if used > 16<<20 {
			t.Errorf("%s fordert %d MB an", tool, used>>20)
		}
		switch tool {
		case "search":
			if len(hitTables(res)) != 1 {
				t.Errorf("letzter Satz nicht gefunden: %v", res)
			}
		case "query":
			if res["matches"] != int64(records) || res["rows"].([]map[string]interface{})[0]["NAME"] != "Hans Meier" {
				t.Errorf("Abfrage: %v", res)
			}
		case "describe_table":
			if res["rows"] != int64(records) || res["sample"].([]map[string]interface{})[0]["NAME"] != "Hans Meier" {
				t.Errorf("Aufbau: %v", res)
			}
		}
	}
	if tableCache.used > cacheLimit {
		t.Errorf("Zwischenspeicher belegt %d MB", tableCache.used>>20)
	}
}

func TestSlowReadsEndInTimeWithAMessage(t *testing.T) {
	defer withoutCache()()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "GROSS.DBF")
	bigTable(t, path, 30<<20)
	rows := 0
	limit := newTimeLimit()
	err := withTable(path, limit, func(table *Table) error {
		return table.Each(func(rec []byte) bool {
			rows++
			table.data.limit.end = limit.locks.Add(-time.Hour)
			return true
		})
	})
	if err != problemSlow || rows == 0 || rows > 10000 {
		t.Fatalf("nach %d Zeilen: %v", rows, err)
	}
}

func TestLargeTablesAreOpenOnlyForMoments(t *testing.T) {
	defer withoutCache()()
	const perBlock = 30 * time.Millisecond
	defer slowDisk(perBlock)()
	slowly := readAt
	path := filepath.Join(tempDir(t), "GROSS.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	records := bigTable(t, path, 24<<20)
	rows, seenOpen, blocks, short := 0, 0, 0, 0
	var last time.Time
	readAt = func(f *os.File, p []byte, off int64) (int, error) {
		if len(p) == readAheadMax {
			if blocks++; blocks > 1 && time.Since(last) < perBlock*9/10 {
				short++
			}
		}
		n, err := slowly(f, p, off)
		last = time.Now()
		return n, err
	}
	err := withTable(path, newTimeLimit(), func(table *Table) error {
		return table.Each(func(rec []byte) bool {
			if rows++; table.data.file != nil {
				seenOpen++
			}
			return true
		})
	})
	if err != nil || rows != records || blocks < 20 {
		t.Fatalf("%d von %d Sätzen in %d Blöcken, %v", rows, records, blocks, err)
	}
	if seenOpen > rows/10 || short > 0 {
		t.Errorf("bei %d von %d Sätzen war die Datei offen, %d von %d Pausen waren zu kurz", seenOpen, rows, short, blocks)
	}
}

func TestSlowDrivesAreReadInSmallerParts(t *testing.T) {
	defer withoutCache()()
	path := filepath.Join(tempDir(t), "GROSS.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	bigTable(t, path, 5<<20)
	smallest := func(perBlock time.Duration) int {
		restore := slowDisk(perBlock)
		defer restore()
		slowly, least := readAt, readAheadMax
		readAt = func(f *os.File, p []byte, off int64) (int, error) {
			if off > 2<<20 && off < 4<<20 && len(p) < least {
				least = len(p)
			}
			return slowly(f, p, off)
		}
		if _, err := readAll(t, path); err != nil {
			t.Fatal(err)
		}
		return least
	}
	if fast, slow := smallest(10*time.Millisecond), smallest(210*time.Millisecond); fast != readAheadMax || slow != readAheadMax>>mostHalvings {
		t.Errorf("gelesen wird mit %d KB am Stück, langsam mit %d KB", fast>>10, slow>>10)
	}
}

func TestPausesGetShorterOnlyWhenTimeIsShort(t *testing.T) {
	path := filepath.Join(tempDir(t), "KUNDEN.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	writeFile(t, path, customers("Hans Meier").encode())
	pause := func(read, size int64) time.Duration {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		d := &tableData{file: f, began: now.Add(-4 * time.Second), limit: timeLimit{end: now.Add(6 * time.Second)}, opened: now.Add(-time.Second), done: read, size: size}
		d.letOthersIn()
		if d.file != nil {
			t.Error("die Datei blieb offen")
		}
		return d.free.Sub(now)
	}
	if full, short := pause(60, 100), pause(40, 100); full < time.Second || short < time.Second/4 || short > time.Second/2 {
		t.Errorf("Pausen nach 1 s: %v bei genug Zeit, %v bei knapper Zeit", full, short)
	}
}

func TestTableReplacedWhileReadingIsReported(t *testing.T) {
	defer withoutCache()()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "KUNDEN.DBF")
	old := manyCustomers(200000).encode()
	cases := []struct {
		name   string
		change func()
		want   error
	}{
		{"neue Fassung an ihrer Stelle", func() {
			writeFile(t, path+".neu", manyCustomers(200001).encode())
			os.Remove(path)
			os.Rename(path+".neu", path)
		}, problemChanged},
		{"Sätze entfernt", func() { os.Truncate(path, int64(len(old)-1000)) }, problemChanged},
		{"Satz angehängt", func() {
			f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			f.Write(make([]byte, 27))
			f.Close()
		}, nil},
		{"gelöscht", func() { os.Remove(path) }, problemMissing},
	}
	for _, c := range cases {
		writeFile(t, path, old)
		rows := 0
		err := withTable(path, newTimeLimit(), func(table *Table) error {
			return table.Each(func(rec []byte) bool {
				if rows++; rows == 100 {
					table.data.close()
					c.change()
				}
				return true
			})
		})
		if err != c.want || c.want == nil && rows != 200000 {
			t.Errorf("%s: nach %d Zeilen %v statt %v", c.name, rows, err, c.want)
		}
	}
}

func TestFragmentedTablesKeepTheirOrder(t *testing.T) {
	defer withoutCache()()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	f := pxFile{blockKB: 1, fields: []pxField{{"Nr", 0x04, 4}, {"Text", 0x01, 60}}}
	for i := 0; i < 5000; i++ {
		row := make([]byte, 64)
		binary.BigEndian.PutUint32(row, uint32(i)|1<<31)
		f.rows = append(f.rows, row)
	}
	f = f.defaults()
	for i, p := range rand.New(rand.NewSource(7)).Perm(len(f.order)) {
		f.order[i] = p + 1
	}
	path := filepath.Join(dir, "KREUZ.DB")
	writeFile(t, path, f.encode())
	next := int64(0)
	err := withTable(path, newTimeLimit(), func(table *Table) error {
		if int64(len(table.data.buf)) == table.data.size {
			t.Error("Datei wurde ganz geladen")
		}
		return table.Each(func(rec []byte) bool {
			if table.Value(rec, 0) != next {
				t.Fatalf("Satz %d an Stelle %d", table.Value(rec, 0), next)
			}
			next++
			return true
		})
	})
	if err != nil || next != 5000 {
		t.Fatalf("%d Sätze, %v", next, err)
	}
}

func TestCacheStaysWithinItsLimitAndExpires(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	c := &fileCache{files: map[string]*cachedFile{}}
	loads := int32(0)
	read := func(name string, size int) bool {
		path := filepath.Join(dir, name)
		writeFile(t, path, make([]byte, 1))
		if err := os.Truncate(path, int64(size)); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		_, cached, err := c.get(path, st, func() ([]byte, error) { atomic.AddInt32(&loads, 1); return make([]byte, 8), nil })
		if err != nil {
			t.Fatal(err)
		}
		return cached
	}
	if !read("a", 40<<20) || !read("b", 20<<20) || read("c", 10<<20) || !read("d", 4<<20) || read("e", 1) {
		t.Fatalf("falsch zugelassen, belegt sind %d Byte", c.used)
	}
	if c.used != cacheLimit || loads != 3 {
		t.Fatalf("belegt %d, %d-mal geladen", c.used, loads)
	}
	for path, f := range c.files {
		c.expire(path, f.id-1)
		if c.files[path] == nil {
			t.Fatal("eine neuere Fassung darf nicht mit der alten verschwinden")
		}
		c.expire(path, f.id)
	}
	if c.used != 0 || len(c.files) != 0 {
		t.Fatalf("nach dem Ablauf noch %d Byte belegt", c.used)
	}
}

func TestSimultaneousReadsLoadATableOnce(t *testing.T) {
	path := filepath.Join(tempDir(t), "KUNDEN.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	writeFile(t, path, customers("Hans Meier").encode())
	st, _ := os.Stat(path)
	c := &fileCache{files: map[string]*cachedFile{}}
	loads := int32(0)
	fail := true
	load := func() ([]byte, error) {
		atomic.AddInt32(&loads, 1)
		time.Sleep(50 * time.Millisecond)
		if fail {
			return nil, lockedError
		}
		return []byte("inhalt"), nil
	}
	together := func(want error) {
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, err := c.get(path, st, load); err != want {
					t.Errorf("%v statt %v", err, want)
				}
			}()
		}
		wg.Wait()
	}
	together(lockedError)
	if loads != 1 || c.used != 0 {
		t.Fatalf("%d-mal geladen, belegt %d", loads, c.used)
	}
	fail = false
	together(nil)
	if loads != 2 || c.used != st.Size() {
		t.Fatalf("nach dem Fehler %d-mal geladen, belegt %d", loads, c.used)
	}
}

func TestChangedTablesAreReadAgain(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "KUNDEN.DBF")
	writeFile(t, path, customers("Hans Meier").encode())
	source := sourceIn(t, dir)
	for i, name := range []string{"Meier", "Schmidt", "Schulz"} {
		if i > 0 {
			writeFile(t, path, customers("Neu", name).encode())
			later := time.Now().Add(time.Duration(i) * time.Second)
			os.Chtimes(path, later, later)
		}
		res, err := ask("search", map[string]interface{}{"source": source, "text": name})
		if err != nil || len(hitTables(res)) != 1 {
			t.Errorf("%s: %v %v", name, res, err)
		}
	}
}

func TestQueryKeepsTheRowsAFullSortWouldKeep(t *testing.T) {
	random := rand.New(rand.NewSource(3))
	values := []interface{}{nil, "", "10", "9", "9a", "A-1", "b", 7.5, int64(7), "007", "Ü"}
	for round := 0; round < 200; round++ {
		var all []selectedRow
		s := &selection{limit: 1 + random.Intn(20), sorted: true, desc: round%2 == 0}
		for i := 0; i < 60; i++ {
			row := selectedRow{key: values[random.Intn(len(values))], rec: []byte{byte(i)}}
			all = append(all, row)
			s.add(row.key, row.rec)
		}
		sort.SliceStable(all, func(i, j int) bool {
			if s.desc {
				return order(all[i].key, all[j].key) > 0
			}
			return order(all[i].key, all[j].key) < 0
		})
		if !reflect.DeepEqual(s.rows, all[:s.limit]) {
			t.Fatalf("Runde %d: %v statt %v", round, s.rows, all[:s.limit])
		}
	}
}

func TestSortingPutsEmptyValuesFirstAndNumbersInOrder(t *testing.T) {
	want := []interface{}{nil, "", "9", "10", "100", "9a", "A-1", "b"}
	for i := range want {
		for j := range want {
			got := order(want[i], want[j])
			if (i < j) != (got < 0) || (i > j) != (got > 0) {
				t.Errorf("%v gegen %v: %d", want[i], want[j], got)
			}
		}
	}
}

func TestSearchComparesLikeTheFullText(t *testing.T) {
	random := rand.New(rand.NewSource(5))
	alphabet := []byte("aeiou nrst-ABZ09.\x81\x84\x94\x99\xe1\x8e\xfc\xf6\xe4\xdf\x00")
	for cp := range codepages {
		for i := 0; i < 500; i++ {
			rec := make([]byte, 24)
			for k := range rec {
				rec[k] = alphabet[random.Intn(len(alphabet))]
			}
			table := &Table{Codepage: cp, Fields: make([]Field, 2), columns: []column{{size: 12, text: 12}, {offset: 12, size: 12, text: 12}}}
			full := normalized(table.Value(rec, 0).(string)) + " " + normalized(table.Value(rec, 1).(string))
			word := normalized(decodeCP(rec[2:5], cp))
			if word == "" {
				continue
			}
			if got := newMatcher(table, []string{word}).matches(rec); got != strings.Contains(full, word) {
				t.Fatalf("Zeichensatz %d, %q in %q: %v", cp, word, full, got)
			}
		}
	}
}

func TestSearchFindsDates(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, filepath.Join(dir, "BELEGE.DBF"), dbfFile{columns: []dbfColumn{{"NAME", 'C', 6, 0}, {"DATUM", 'D', 8, 0}, {"NR", 'N', 8, 0}},
		rows: []string{"Meier 2026100220261002", "Meier 2026100320261002"}}.encode())
	source := sourceIn(t, dir)
	for text, want := range map[string]int{"2026-10-02": 1, "Meier 20261003": 1, "Meier": 2} {
		if res, err := ask("search", map[string]interface{}{"source": source, "text": text}); err != nil || len(hitTables(res)) != want {
			t.Errorf("%s: %v %v", text, res, err)
		}
	}
}

func TestUnreachableFoldersKeepTheirSourcesAndAreReadAgain(t *testing.T) {
	defer useAppDir(t)()
	base := tempDir(t)
	defer os.RemoveAll(base)
	folder := filepath.Join(base, "Daten")
	writeFile(t, filepath.Join(folder, "KUNDEN.DBF"), customers("Hans Meier").encode())
	c := &Config{Folders: []Folder{{Path: folder, Confirmed: true, Confirmation: confirmationText}}}
	s := &scanner{}
	s.ensure(c, true)
	if len(getSources()) != 1 || s.wait != fullRescan {
		t.Fatalf("%d Quellen, nächster Lauf in %v", len(getSources()), s.wait)
	}
	id := getSources()[0].ID
	if err := os.Rename(folder, folder+"-weg"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		s.at = s.at.Add(-s.wait)
		s.ensure(c, false)
		if len(getSources()) != 1 || getSources()[0].ID != id || s.wait != want {
			t.Fatalf("nicht erreichbar: %d Quellen, nächster Lauf in %v statt %v", len(getSources()), s.wait, want)
		}
	}
	if missing := readStatus().Unreadable; !reflect.DeepEqual(missing, []string{folder}) {
		t.Errorf("Meldung fehlt: %v", missing)
	}
	if _, err := ask("search", map[string]interface{}{"source": id, "text": "Meier"}); err == nil || err.Error() != "Der Ordner "+folder+" ist gerade nicht erreichbar" {
		t.Errorf("Suche ohne Ordner: %v", err)
	}
	if _, err := ask("query", map[string]interface{}{"source": id, "table": "KUNDEN"}); err == nil || err.Error() != "Tabelle KUNDEN: der Ordner ist gerade nicht erreichbar" {
		t.Errorf("Abfrage ohne Ordner: %v", err)
	}
	entries := 0
	for _, e := range readProtocol(-1) {
		if e.Kind == "einlesen" {
			entries++
		}
	}
	if entries != 2 {
		t.Errorf("%d Einträge im Protokoll statt je einem für erreichbar und nicht erreichbar", entries)
	}
	if err := os.Rename(folder+"-weg", folder); err != nil {
		t.Fatal(err)
	}
	s.at = s.at.Add(-s.wait)
	s.ensure(c, false)
	if s.wait != fullRescan || len(readStatus().Unreadable) != 0 {
		t.Errorf("wieder erreichbar: nächster Lauf in %v, Meldung %v", s.wait, readStatus().Unreadable)
	}
	s.ensure(&Config{}, false)
	if len(getSources()) != 0 {
		t.Error("ohne Freigabe dürfen keine Quellen bleiben")
	}
}

func TestTemporarilyUnreadableTableStaysKnown(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "KUNDEN.DBF")
	writeFile(t, path, customers("Hans Meier", "Anna Schmidt").encode())
	writeFile(t, filepath.Join(dir, "ARTIKEL.DBF"), customers("Tragrolle").encode())
	sourceIn(t, dir)
	info, _ := os.Stat(path)
	if known := knownTable(path); known == nil || known.Rows != 2 || info == nil {
		t.Fatalf("bekannte Tabelle fehlt: %+v", known)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ioutil.ReadFile(path); err == nil {
		t.Skip("Rechte greifen für diesen Benutzer nicht")
	}
	found := Scan([]string{dir})
	if len(found) != 1 || len(found[0].Tables) != 2 || len(getUnreadable()) != 1 {
		t.Fatalf("Tabelle ging beim Einlesen verloren: %+v, nicht lesbar %v", found, getUnreadable())
	}
	_, err := ask("search", map[string]interface{}{"source": found[0].ID, "text": "Schulz"})
	if err == nil || !strings.Contains(err.Error(), "Tabelle KUNDEN: der Connector darf die Datei nicht lesen") {
		t.Errorf("%v", err)
	}
}

func TestBrokenReaderOnlyFailsItsTable(t *testing.T) {
	path := filepath.Join(tempDir(t), "KUNDEN.DBF")
	defer os.RemoveAll(filepath.Dir(path))
	writeFile(t, path, customers("Hans Meier").encode())
	err := withTable(path, newTimeLimit(), func(table *Table) error {
		var none []byte
		_ = none[len(table.Fields)]
		return nil
	})
	if err != problemDamaged {
		t.Fatalf("%v", err)
	}
}

func damagedAtRandom(random *rand.Rand, content []byte) []byte {
	damaged := append([]byte(nil), content...)
	for n := random.Intn(6); n >= 0; n-- {
		at := random.Intn(len(damaged))
		if random.Intn(3) > 0 {
			at = random.Intn(0x200)
		}
		damaged[at] = byte(random.Intn(256))
	}
	if random.Intn(4) == 0 {
		damaged = damaged[:random.Intn(len(damaged))]
	}
	return damaged
}

func TestCacheAndFileAlwaysGiveTheSameRows(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	random := rand.New(rand.NewSource(23))
	px := pxFile{blockKB: 1, fields: []pxField{{"Nr", 0x04, 4}, {"Text", 0x01, 60}}}
	for i := 0; i < 4000; i++ {
		px.rows = append(px.rows, fromHex(t, "8000"+hexNumber(i), padded("Kunde "+strconv.Itoa(i), 60)))
	}
	px = px.defaults()
	for i, p := range random.Perm(len(px.order) / 2) {
		px.order[i] = p + 1
	}
	contents := map[string][]byte{"KUNDEN.DBF": manyCustomers(12000).encode(), "KREUZ.DB": px.encode()}
	complete := 0
	for i := 0; i < 200; i++ {
		for name, content := range contents {
			path := filepath.Join(dir, strconv.Itoa(i)+name)
			damaged := content
			if i > 0 {
				damaged = damagedAtRandom(random, content)
			}
			writeFile(t, path, damaged)
			cached, cachedErr := readAll(t, path)
			release := withoutCache()
			tableCache.expire(path, tableCache.lastID)
			direct, directErr := readAll(t, path)
			release()
			if !reflect.DeepEqual(cached, direct) || !reflect.DeepEqual(cachedErr, directErr) {
				t.Fatalf("%s: %d Zeilen und %v aus dem Speicher, %d Zeilen und %v aus der Datei", name, len(cached), cachedErr, len(direct), directErr)
			}
			if cachedErr == nil && len(cached) > 0 {
				complete++
			}
			os.Remove(path)
		}
	}
	if complete < 20 {
		t.Errorf("nur %d Tabellen waren ganz lesbar", complete)
	}
}

func hexNumber(i int) string { return hex.EncodeToString([]byte{byte(i >> 8), byte(i)}) }

func TestRandomDamageNeverCrashesTheReaders(t *testing.T) {
	random := rand.New(rand.NewSource(11))
	files := []struct {
		open    func(d *tableData) (*Table, error)
		content []byte
	}{
		{openDBF, manyCustomers(60).encode()},
		{openParadox, paradoxTypesFile(t).encode()},
	}
	for i := 0; i < 20000; i++ {
		f := files[i%len(files)]
		damaged := damagedAtRandom(random, f.content)
		d := &tableData{buf: damaged, size: int64(len(damaged)), limit: newTimeLimit()}
		table, err := f.open(d)
		if err != nil {
			continue
		}
		rows := 0
		matcher := newMatcher(table, []string{"meier", "2026"})
		table.Each(func(rec []byte) bool {
			if _, err := json.Marshal(table.RowMap(rec, nil)); err != nil {
				t.Fatalf("nicht übertragbar: %v", err)
			}
			matcher.matches(rec)
			rows++
			return rows < 100
		})
	}
}
