package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	lockPatience   = 3 * time.Second
	callLimit      = 25 * time.Second
	maxListed      = 5
	repladoMinWord = 3
)

var momentTypes = map[string]bool{"date": true, "time": true, "timestamp": true}

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

var toolDefs = []ToolDef{
	{"list_sources", "Listet die lokalen Datenbestände (z.B. einer alten Faktura-Software) auf diesem PC: ID, Pfad, erkannte Software, Hinweise zur Bedeutung der Tabellen und Tabellen mit Zeilenzahl. Immer zuerst aufrufen.",
		json.RawMessage(`{"type":"object","properties":{"rescan":{"type":"boolean","description":"Festplatte neu durchsuchen"}}}`)},
	{"describe_table", "Zeigt Spalten (Name, Typ) und einige Beispielzeilen einer Tabelle. Nutzen, um die Bedeutung einer unbekannten Tabelle zu verstehen.",
		json.RawMessage(`{"type":"object","required":["source","table"],"properties":{"source":{"type":"string"},"table":{"type":"string"},"sample":{"type":"integer","description":"Anzahl Beispielzeilen, Standard 5"}}}`)},
	{"query", "Liest Zeilen aus einer Tabelle mit Filtern, Sortierung und Limit. Operatoren: eq, ne, contains, gt, gte, lt, lte. Datumswerte als JJJJ-MM-TT. Steht errors im Ergebnis, war die Tabelle nicht ganz lesbar.",
		json.RawMessage(`{"type":"object","required":["source","table"],"properties":{"source":{"type":"string"},"table":{"type":"string"},"where":{"type":"array","items":{"type":"object","required":["field","op","value"],"properties":{"field":{"type":"string"},"op":{"type":"string","enum":["eq","ne","contains","gt","gte","lt","lte"]},"value":{}}}},"order_by":{"type":"string"},"desc":{"type":"boolean"},"fields":{"type":"array","items":{"type":"string"}},"limit":{"type":"integer","description":"max. 200, Standard 50"}}}`)},
	{"search", "Volltextsuche über alle Textspalten einer Quelle oder einer Tabelle. Jedes Wort des Suchtexts muss irgendwo in der Zeile vorkommen, auch verteilt auf mehrere Spalten; Groß/Klein, Umlaute (ö = oe, ß = ss), Bindestriche und Leerzeichen spielen keine Rolle. Gut, um z.B. einen Kunden anhand von Firma, Name, Ort oder E-Mail zu finden. errors im Ergebnis nennt Tabellen, die nicht oder nicht ganz lesbar waren.",
		json.RawMessage(`{"type":"object","required":["source","text"],"properties":{"source":{"type":"string"},"text":{"type":"string"},"table":{"type":"string"},"limit":{"type":"integer","description":"max. Treffer, Standard 20"}}}`)},
}

type condition struct {
	Field string      `json:"field"`
	Op    string      `json:"op"`
	Value interface{} `json:"value"`
}

type toolArgs struct {
	Rescan  bool        `json:"rescan"`
	Source  string      `json:"source"`
	Table   string      `json:"table"`
	Sample  int         `json:"sample"`
	Text    string      `json:"text"`
	OrderBy string      `json:"order_by"`
	Desc    bool        `json:"desc"`
	Fields  []string    `json:"fields"`
	Limit   int         `json:"limit"`
	Where   []condition `json:"where"`
}

func callTool(name string, raw json.RawMessage) (interface{}, error) {
	var a toolArgs
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, errf("ungültige Argumente: %v", err)
		}
	}
	switch name {
	case "list_sources":
		if a.Rescan || getSources() == nil {
			Scan(scanRoots())
		}
		return map[string]interface{}{"sources": getSources()}, nil
	case "describe_table":
		return readTable(a, describeTable)
	case "query":
		return readTable(a, queryTable)
	case "search":
		return searchSource(a)
	}
	return nil, errf("unbekanntes Werkzeug %q", name)
}

func readTable(a toolArgs, read func(t *Table, a toolArgs) (map[string]interface{}, int64, error)) (interface{}, error) {
	path, err := tablePath(a.Source, a.Table)
	if err != nil {
		return nil, err
	}
	var res map[string]interface{}
	limits := newTimeLimit()
	once := func() error {
		return withTable(path, limits, func(t *Table) error {
			found, rows, err := read(t, a)
			res = found
			if p, ok := err.(tableProblem); ok && rows > 0 {
				res["errors"] = map[string]string{t.Name: p.Error()}
				return nil
			}
			return err
		})
	}
	if err = once(); err == problemMissing {
		time.Sleep(busyWaitMax)
		err = once()
	}
	if p, ok := err.(tableProblem); ok {
		return nil, errf("Tabelle %s: %s", tableName(path), p)
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

func describeTable(t *Table, a toolArgs) (map[string]interface{}, int64, error) {
	last := make([][]byte, clampLimit(a.Sample, 5, 50))
	rows := int64(0)
	err := t.Each(func(rec []byte) bool {
		i := rows % int64(len(last))
		last[i] = append(last[i][:0], rec...)
		rows++
		return true
	})
	sample := []map[string]interface{}{}
	for i := rows - 1; i >= 0 && len(sample) < len(last); i-- {
		sample = append(sample, t.RowMap(last[i%int64(len(last))], nil))
	}
	return map[string]interface{}{"table": t.Name, "format": t.Format, "rows": rows, "fields": t.Fields, "sample": sample}, rows, err
}

func queryTable(t *Table, a toolArgs) (map[string]interface{}, int64, error) {
	var filters, sorting []string
	for _, w := range a.Where {
		filters = append(filters, w.Field)
	}
	if a.OrderBy != "" {
		sorting = []string{a.OrderBy}
	}
	filterAt, err := t.fieldsNamed(filters)
	if err != nil {
		return nil, 0, err
	}
	sortAt, err := t.fieldsNamed(sorting)
	if err != nil {
		return nil, 0, err
	}
	only, err := t.fieldsNamed(a.Fields)
	if err != nil {
		return nil, 0, err
	}
	best := &selection{limit: clampLimit(a.Limit, 50, 200), sorted: len(sortAt) > 0, desc: a.Desc}
	matches := int64(0)
	err = t.Each(func(rec []byte) bool {
		for i, w := range a.Where {
			if !match(t.Value(rec, filterAt[i]), strings.ToLower(w.Op), w.Value) {
				return true
			}
		}
		matches++
		var key interface{}
		if best.sorted {
			key = t.Value(rec, sortAt[0])
		}
		best.add(key, rec)
		return true
	})
	if err != nil && best.sorted {
		return nil, 0, unsorted(err, matches)
	}
	rows := []map[string]interface{}{}
	for _, r := range best.rows {
		rows = append(rows, t.RowMap(r.rec, only))
	}
	return map[string]interface{}{"table": t.Name, "matches": matches, "returned": len(rows), "rows": rows}, matches, err
}

func unsorted(err error, matches int64) error {
	p, ok := err.(tableProblem)
	if !ok || matches == 0 {
		return err
	}
	return p + ". Die richtige Reihenfolge steht damit nicht fest"
}

type selectedRow struct {
	key interface{}
	rec []byte
}

type selection struct {
	limit  int
	sorted bool
	desc   bool
	rows   []selectedRow
}

func (s *selection) add(key interface{}, rec []byte) {
	at := len(s.rows)
	if s.sorted {
		at = sort.Search(len(s.rows), func(i int) bool {
			if s.desc {
				return order(key, s.rows[i].key) > 0
			}
			return order(key, s.rows[i].key) < 0
		})
	}
	if at >= s.limit {
		return
	}
	row := selectedRow{key: key}
	if len(s.rows) == s.limit {
		row.rec = s.rows[s.limit-1].rec[:0]
	} else {
		s.rows = append(s.rows, selectedRow{})
	}
	row.rec = append(row.rec, rec...)
	copy(s.rows[at+1:], s.rows[at:])
	s.rows[at] = row
}

type tableSearch struct {
	words    []string
	limit    int
	hits     []map[string]interface{}
	problems map[string]string
	gone     []TableInfo
}

func (f *tableSearch) full() bool { return len(f.hits) >= f.limit }

func (f *tableSearch) read(ti TableInfo, limits timeLimit) error {
	err := withTable(ti.file, limits, func(t *Table) error {
		m := newMatcher(t, f.words)
		return t.Each(func(rec []byte) bool {
			if m.matches(rec) {
				f.hits = append(f.hits, map[string]interface{}{"table": t.Name, "row": t.RowMap(rec, nil)})
			}
			return !f.full()
		})
	})
	if err != nil {
		f.problems[ti.Name] = err.Error()
	}
	return err
}

func (f *tableSearch) readAll(tables []TableInfo, limits timeLimit) error {
	for i, ti := range tables {
		if f.full() {
			break
		}
		share := limits
		if i+1 < len(tables) {
			share = limits.half()
		}
		switch f.read(ti, share) {
		case problemFolder:
			return problemFolder
		case problemMissing:
			f.gone = append(f.gone, ti)
		}
	}
	return nil
}

func (f *tableSearch) forgetDeleted(tables int, limits timeLimit) {
	if len(f.gone) > 0 && !f.full() {
		time.Sleep(busyWaitMax)
	}
	missing := 0
	for _, ti := range f.gone {
		delete(f.problems, ti.Name)
		if !f.full() && f.read(ti, limits) == problemMissing {
			delete(f.problems, ti.Name)
			missing++
		}
	}
	if missing > 0 && missing == tables {
		f.problems[f.gone[0].Name] = problemMissing.Error()
	}
}

func searchSource(a toolArgs) (interface{}, error) {
	s := findSource(a.Source)
	if s == nil {
		return nil, unknownSource(a.Source)
	}
	words := searchWords(a.Text)
	if len(words) == 0 {
		return nil, errf("Suchtext fehlt")
	}
	tables, err := s.searchable(a.Table)
	if err != nil {
		return nil, err
	}
	limits := newTimeLimit()
	found := &tableSearch{words: words, limit: clampLimit(a.Limit, 20, 100), hits: []map[string]interface{}{}, problems: map[string]string{}}
	if found.readAll(tables, limits) == problemFolder && len(found.hits) == 0 {
		return nil, errf("Der Ordner %s ist gerade nicht erreichbar", s.Path)
	}
	if a.Table == "" {
		found.forgetDeleted(len(tables), limits)
	}
	if len(found.problems) == 0 {
		return map[string]interface{}{"hits": found.hits}, nil
	}
	if len(found.hits) == 0 && !searchedWordByWord(a.Text) {
		return nil, errf("Nichts gefunden, aber nicht alles war lesbar. %s", problemList(found.problems))
	}
	return map[string]interface{}{"hits": found.hits, "errors": found.problems}, nil
}

func searchedWordByWord(text string) bool {
	words := 0
	for _, w := range strings.Fields(text) {
		if utf8.RuneCountInString(w) >= repladoMinWord {
			words++
		}
	}
	return words > 1
}

func (s *Source) searchable(table string) ([]TableInfo, error) {
	var out []TableInfo
	for _, ti := range s.Tables {
		if strings.EqualFold(table, ti.Name) || table == "" && !ti.Locked {
			out = append(out, ti)
		}
	}
	if len(out) == 0 && table != "" {
		return nil, unknownTable(table, s)
	}
	if len(out) == 0 {
		return nil, errf("In dieser Quelle sind alle Tabellen %s", problemCrypted)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].size < out[j].size })
	return out, nil
}

func problemList(problems map[string]string) string {
	parts := make([]string, 0, len(problems))
	for name, problem := range problems {
		parts = append(parts, "Tabelle "+name+": "+problem)
	}
	sort.Strings(parts)
	return strings.Join(listed(parts), "; ")
}

func listed(items []string) []string {
	if len(items) <= maxListed {
		return items
	}
	return append(append([]string{}, items[:maxListed]...), "und "+strconv.Itoa(len(items)-maxListed)+" weitere")
}

var umlauts = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss")

func normalized(s string) string {
	s = umlauts.Replace(strings.ToLower(s))
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, s)
}

func searchWords(text string) []string {
	var out []string
	for _, w := range strings.Fields(text) {
		if n := normalized(w); n != "" {
			out = append(out, n)
		}
	}
	return out
}

type matcher struct {
	table   *Table
	words   [][]byte
	columns []int
	letters [256]string
	text    []byte
}

func newMatcher(t *Table, words []string) *matcher {
	m := &matcher{table: t}
	digitsOnly := false
	for _, w := range words {
		m.words = append(m.words, []byte(w))
		digitsOnly = digitsOnly || strings.Trim(w, "0123456789") == ""
	}
	for i, c := range t.columns {
		if c.text > 0 || digitsOnly && momentTypes[t.Fields[i].Type] {
			m.columns = append(m.columns, i)
		}
	}
	for b := range m.letters {
		m.letters[b] = normalized(decodeCP([]byte{byte(b)}, t.Codepage))
	}
	return m
}

func (m *matcher) matches(rec []byte) bool {
	text := m.text[:0]
	for _, i := range m.columns {
		c := m.table.columns[i]
		if c.text == 0 {
			text = append(text, normalized(toStr(m.table.Value(rec, i)))...)
		}
		for _, b := range rec[c.offset : c.offset+c.text] {
			if b == 0 {
				break
			}
			if letter := m.letters[b]; len(letter) == 1 {
				text = append(text, letter[0])
			} else {
				text = append(text, letter...)
			}
		}
		text = append(text, ' ')
	}
	m.text = text
	for _, w := range m.words {
		if !bytes.Contains(text, w) {
			return false
		}
	}
	return true
}

func unknownSource(id string) error {
	return errf("Quelle %q unbekannt, erst list_sources aufrufen", id)
}

func unknownTable(name string, s *Source) error {
	return errf("Tabelle %q gibt es in Quelle %s nicht", name, s.ID)
}

func tablePath(source, table string) (string, error) {
	s := findSource(source)
	if s == nil {
		return "", unknownSource(source)
	}
	path := s.tableFile(table)
	if path == "" {
		return "", unknownTable(table, s)
	}
	return path, nil
}

func clampLimit(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

func toFloat(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		return parseNumber(strings.Replace(strings.TrimSpace(x), ",", ".", -1))
	}
	return 0, false
}

func parseNumber(s string) (float64, bool) {
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

func toStr(v interface{}) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func compare(a, b interface{}) int {
	if a == nil || b == nil {
		switch {
		case a == nil && b == nil:
			return 0
		case a == nil:
			return -1
		}
		return 1
	}
	as, aStr := a.(string)
	bs, bStr := b.(string)
	numericText := aStr && bStr && isNum(as) && isNum(bs)
	if !aStr || !bStr || numericText {
		fa, ok1 := toFloat(a)
		fb, ok2 := toFloat(b)
		if ok1 && ok2 {
			switch {
			case fa < fb:
				return -1
			case fa > fb:
				return 1
			}
			return 0
		}
	}
	return strings.Compare(strings.ToLower(toStr(a)), strings.ToLower(toStr(b)))
}

func rank(v interface{}) int {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		return 2
	case string:
		if x == "" {
			return 0
		}
		if !isNum(x) {
			return 2
		}
	}
	return 1
}

func order(a, b interface{}) int {
	if d := rank(a) - rank(b); d != 0 {
		return d
	}
	return compare(a, b)
}

func match(v interface{}, op string, want interface{}) bool {
	switch op {
	case "contains":
		return strings.Contains(strings.ToLower(toStr(v)), strings.ToLower(toStr(want)))
	case "eq":
		if want == nil {
			return v == nil || v == ""
		}
		return compare(v, want) == 0 || strings.EqualFold(strings.TrimSpace(toStr(v)), strings.TrimSpace(toStr(want)))
	case "ne":
		return !match(v, "eq", want)
	}
	if v == nil {
		return false
	}
	c := compare(v, want)
	switch op {
	case "gt":
		return c > 0
	case "gte":
		return c >= 0
	case "lt":
		return c < 0
	case "lte":
		return c <= 0
	}
	return false
}

func isNum(s string) bool {
	if s == "" || strings.Count(s, "-") > 1 {
		return false
	}
	_, ok := parseNumber(s)
	return ok
}

func errf(f string, a ...interface{}) error { return fmt.Errorf(f, a...) }
