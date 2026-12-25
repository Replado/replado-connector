package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type linkedFolders struct {
	base     string
	released string
	payroll  string
}

func newLinkedFolders(t *testing.T) linkedFolders {
	base, err := filepath.EvalSymlinks(tempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	f := linkedFolders{base: base, released: filepath.Join(base, "freigegeben"), payroll: filepath.Join(base, "lohn")}
	writeFile(t, filepath.Join(f.released, "KUNDEN.DBF"), customers("Hans Meier").encode())
	writeFile(t, filepath.Join(f.released, "Archiv", "ALT.DBF"), customers("Alte Kundin").encode())
	writeFile(t, filepath.Join(f.payroll, "KUNDEN.DBF"), customers("Geheimes Gehalt").encode())
	writeFile(t, filepath.Join(f.payroll, "ALT.DBF"), customers("Geheimes Gehalt").encode())
	f.link(t, f.payroll, filepath.Join(base, "probe"))
	return f
}

func (f linkedFolders) link(t *testing.T, target, name string) {
	if err := os.Symlink(target, name); err != nil {
		os.RemoveAll(f.base)
		t.Skipf("Verknüpfungen lassen sich hier nicht anlegen: %v", err)
	}
}

func (f linkedFolders) scan(folder string) map[string]string {
	setRoots([]string{folder})
	ids := map[string]string{}
	for _, s := range Scan([]string{folder}) {
		for _, table := range s.Tables {
			ids[table.Name] = s.ID
		}
	}
	return ids
}

func namesIn(source, table string) (string, error) {
	res, err := ask("query", map[string]interface{}{"source": source, "table": table})
	if err != nil {
		return "", err
	}
	var names []string
	for _, row := range res["rows"].([]map[string]interface{}) {
		names = append(names, row["NAME"].(string))
	}
	return strings.Join(names, ","), nil
}

func TestTablesTurnedIntoLinksAreNotRead(t *testing.T) {
	f := newLinkedFolders(t)
	defer os.RemoveAll(f.base)
	ids := f.scan(f.released)
	if names, err := namesIn(ids["ALT"], "ALT"); names != "Alte Kundin" {
		t.Fatalf("Unterordner: %q %v", names, err)
	}
	refused := func(what, table string) {
		if names, err := namesIn(ids[table], table); err == nil || err.Error() != "Tabelle "+table+": "+problemLinked.Error() {
			t.Errorf("%s: %q %v", what, names, err)
		}
	}
	file := filepath.Join(f.released, "KUNDEN.DBF")
	os.Remove(file)
	f.link(t, filepath.Join(f.payroll, "KUNDEN.DBF"), file)
	refused("Datei", "KUNDEN")
	archive := filepath.Join(f.released, "Archiv")
	os.RemoveAll(archive)
	f.link(t, f.payroll, archive)
	refused("Unterordner", "ALT")
	os.RemoveAll(f.released)
	f.link(t, f.payroll, f.released)
	refused("freigegebener Ordner", "KUNDEN")
}

func TestFoldersBelowALinkStayReadable(t *testing.T) {
	f := newLinkedFolders(t)
	defer os.RemoveAll(f.base)
	disk := filepath.Join(f.base, "platte")
	f.link(t, f.base, disk)
	ids := f.scan(filepath.Join(disk, "freigegeben"))
	if names, err := namesIn(ids["KUNDEN"], "KUNDEN"); names != "Hans Meier" {
		t.Fatalf("%q %v", names, err)
	}
}

func TestQuickSwapsNeverLeadOutOfTheFolder(t *testing.T) {
	f := newLinkedFolders(t)
	defer os.RemoveAll(f.base)
	defer withoutCache()()
	f.scan(f.released)
	archive := filepath.Join(f.released, "Archiv")
	real, link := archive+"-echt", archive+"-verknuepft"
	f.link(t, f.payroll, link)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				os.Rename(archive, real)
				os.Rename(link, archive)
				os.Rename(archive, link)
				os.Rename(real, archive)
			}
		}
	}()
	defer func() { close(stop); <-done }()
	read := 0
	for i := 0; i < 2000; i++ {
		rows, err := readAll(t, filepath.Join(archive, "ALT.DBF"))
		if err != nil {
			continue
		}
		read++
		if len(rows) != 1 || rows[0]["NAME"] != "Alte Kundin" {
			t.Fatalf("Durchlauf %d: %v", i, rows)
		}
	}
	if read == 0 {
		t.Error("die echte Tabelle wurde nie gelesen")
	}
}
