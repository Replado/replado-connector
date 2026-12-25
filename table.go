package main

import (
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const codepageSample = 1 << 20

type Field struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type column struct {
	kind   byte
	offset int
	size   int
	places int
	text   int
}

type layout interface {
	walk(d *tableData, visit func(rec []byte) bool) error
	value(c column, d []byte) interface{}
}

type Table struct {
	Name     string
	Format   string
	Codepage int
	Fields   []Field
	columns  []column
	layout   layout
	data     *tableData
}

type tableProblem string

func (p tableProblem) Error() string { return string(p) }

const (
	problemLayout  = tableProblem("der Aufbau ist unbekannt, zur Sicherheit wird sie nicht gelesen")
	problemDamaged = tableProblem("die Datei ist beschädigt")
	problemLocked  = tableProblem("gerade von einem anderen Programm gesperrt, bitte später noch einmal versuchen")
	problemMissing = tableProblem("die Datei ist nicht mehr da")
	problemFolder  = tableProblem("der Ordner ist gerade nicht erreichbar")
	problemSlow    = tableProblem("die Zeit reichte nicht, um alles zu lesen")
	problemDenied  = tableProblem("der Connector darf die Datei nicht lesen")
	problemCrypted = tableProblem("mit einem Passwort geschützt")
	problemLinked  = tableProblem("dort liegt nur noch eine Verknüpfung, zur Sicherheit wird sie nicht gelesen")
	problemChanged = tableProblem("sie wurde während des Lesens geändert, bitte noch einmal versuchen")
)

func problemIncomplete(read, want int64) error {
	return tableProblem("nur " + strconv.FormatInt(read, 10) + " von " + strconv.FormatInt(want, 10) + " Zeilen waren lesbar, die Datei ist beschädigt oder wird gerade geändert")
}

func problemOf(err error) error {
	if _, ok := err.(tableProblem); ok || err == nil {
		return err
	}
	switch {
	case err == io.EOF || err == io.ErrUnexpectedEOF:
		return problemDamaged
	case fileLocked(err):
		return problemLocked
	case os.IsNotExist(err):
		return problemMissing
	case os.IsPermission(err):
		return problemDenied
	}
	return tableProblem("die Datei lässt sich nicht lesen (" + cause(err).Error() + ")")
}

func tableName(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}

func openProblem(path string, err error) error {
	if _, gone := os.Stat(filepath.Dir(path)); gone != nil {
		return problemFolder
	}
	problem := problemOf(err)
	if problem == problemMissing {
		atomic.StoreInt32(&tableGone, 1)
	}
	return problem
}

func withTable(path string, limit timeLimit, use func(t *Table) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("Tabelle %s: %v", path, r)
			err = problemDamaged
		}
	}()
	data, err := openTableData(path, limit)
	if err != nil {
		return openProblem(path, err)
	}
	defer data.close()
	open := openDBF
	if strings.EqualFold(filepath.Ext(path), ".db") {
		open = openParadox
	}
	t, err := open(data)
	if err != nil {
		return problemOf(err)
	}
	t.Name = tableName(path)
	return use(t)
}

func (t *Table) Each(visit func(rec []byte) bool) error {
	return problemOf(t.layout.walk(t.data, visit))
}

func (t *Table) FieldIndex(name string) int {
	for i, f := range t.Fields {
		if strings.EqualFold(f.Name, name) {
			return i
		}
	}
	return -1
}

func (t *Table) fieldsNamed(names []string) ([]int, error) {
	var out []int
	for _, name := range names {
		i := t.FieldIndex(name)
		if i < 0 {
			return nil, errf("Spalte %q gibt es in %s nicht", name, t.Name)
		}
		out = append(out, i)
	}
	return out, nil
}

func (t *Table) Value(rec []byte, i int) interface{} {
	c := t.columns[i]
	d := rec[c.offset : c.offset+c.size]
	if c.text > 0 {
		return strings.TrimSpace(decodeCP(trimNul(d[:c.text]), t.Codepage))
	}
	return t.layout.value(c, d)
}

func (t *Table) RowMap(rec []byte, only []int) map[string]interface{} {
	m := make(map[string]interface{})
	if only != nil {
		for _, i := range only {
			m[t.Fields[i].Name] = t.Value(rec, i)
		}
		return m
	}
	for i, f := range t.Fields {
		if v := t.Value(rec, i); v != nil && v != "" {
			m[f.Name] = v
		}
	}
	return m
}

func (d *tableData) guessCodepage(from int64) (int, error) {
	n := d.size - from
	if n > codepageSample {
		n = codepageSample
	}
	if n < 0 {
		return 0, problemDamaged
	}
	sample, err := d.at(from, int(n))
	return guessCP(sample), err
}

func decodeCP(b []byte, cp int) string {
	tab, ok := codepages[cp]
	if !ok {
		tab = codepages[1252]
	}
	var sb strings.Builder
	for _, c := range b {
		if c < 0x80 {
			sb.WriteByte(c)
		} else {
			sb.WriteRune(tab[c-0x80])
		}
	}
	return strings.TrimRight(sb.String(), " ")
}

func guessCP(b []byte) int {
	dos, win := 0, 0
	for _, c := range b {
		switch c {
		case 0x81, 0x84, 0x94, 0x8E, 0x99, 0x9A, 0xE1:
			dos++
		case 0xE4, 0xF6, 0xFC, 0xC4, 0xD6, 0xDC, 0xDF:
			win++
		}
	}
	if win > dos {
		return 1252
	}
	return 850
}

func trimNul(d []byte) []byte {
	for i, c := range d {
		if c == 0 {
			return d[:i]
		}
	}
	return d
}

func number(f float64) interface{} {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	if f == 0 {
		return 0.0
	}
	if r := math.Round(f*1e4) / 1e4; math.Abs(r-f) <= 1e-9 && r != 0 {
		return r
	}
	v, err := strconv.ParseFloat(strconv.FormatFloat(f, 'g', 15, 64), 64)
	if err != nil {
		return f
	}
	return v
}

var day0 = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)

const (
	lastDay   = 3652059
	dayMillis = 24 * 60 * 60 * 1000
)

func dayText(day int64) interface{} {
	if day < 1 || day > lastDay {
		return nil
	}
	return day0.AddDate(0, 0, int(day)-1).Format("2006-01-02")
}

func timeText(millis int64) interface{} {
	if millis < 0 || millis >= dayMillis {
		return nil
	}
	return day0.Add(time.Duration(millis) * time.Millisecond).Format("15:04:05")
}

func momentText(day, millis int64) interface{} {
	date, clock := dayText(day), timeText(millis)
	if date == nil || clock == nil {
		return nil
	}
	return date.(string) + " " + clock.(string)
}
