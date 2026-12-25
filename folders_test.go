package main

import (
	"os"
	"path/filepath"
	"runtime"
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

func TestFoldersHoldingUserOrSystemFoldersAreRefused(t *testing.T) {
	refused := []string{homeDir(), filepath.Dir(homeDir())}
	for _, dir := range append(userFolders(), systemDirs()...) {
		refused = append(refused, dir, filepath.Dir(dir))
	}
	for _, dir := range refused {
		if !isRootLike(dir) {
			t.Errorf("%s lässt sich freigeben", dir)
		}
	}
	for _, dir := range []string{filepath.Join(homeDir(), "Topfakt"), filepath.Join(filepath.Dir(systemDirs()[0]), "Topfakt", "Daten")} {
		if isRootLike(dir) {
			t.Errorf("%s lässt sich nicht freigeben", dir)
		}
	}
}

func TestFoldersAroundAMovedUserFolderAreRefused(t *testing.T) {
	variable := "HOME"
	if runtime.GOOS == "windows" {
		variable = "USERPROFILE"
	}
	f := newLinkedFolders(t)
	defer os.RemoveAll(f.base)
	defer os.Setenv(variable, os.Getenv(variable))
	users := filepath.Join(f.base, "benutzer")
	os.Setenv(variable, filepath.Join(users, "julia"))
	if err := os.MkdirAll(filepath.Join(users, "julia", "Topfakt"), 0700); err != nil {
		t.Fatal(err)
	}
	detour := filepath.Join(f.base, "umweg")
	f.link(t, f.base, detour)
	for path, refused := range map[string]bool{
		f.base:                                   true,
		users:                                    true,
		filepath.Join(users, "julia"):            true,
		filepath.Join(users, "julia", "Topfakt"): false,
		filepath.Join(detour, "benutzer"):        true,
		filepath.Join(detour, "freigegeben"):     false,
		f.released:                               false,
	} {
		if clean, err := validateFolder(path); (err != nil) != refused {
			t.Errorf("%s: %q %v", path, clean, err)
		}
	}
}

func TestLinkedFolderIsReleasedAtItsTarget(t *testing.T) {
	defer useAppDir(t)()
	f := newLinkedFolders(t)
	defer os.RemoveAll(f.base)
	link := filepath.Join(f.base, "Topfakt")
	f.link(t, f.released, link)
	clean, err := validateFolder(link)
	if err != nil || !samePath(clean, f.released) {
		t.Fatalf("%q statt %q, %v", clean, f.released, err)
	}
	if found := scanOnly([]string{clean}); len(found) != 2 {
		t.Errorf("%d Datenbanken gefunden", len(found))
	}
	c := &Config{}
	for _, path := range []string{link, f.released} {
		if err := addFolder(c, path, true); err != nil || len(c.Folders) != 1 {
			t.Fatalf("%s: %v %+v", path, err, c.Folders)
		}
	}
	if !removeFolder(c, link) || len(c.Folders) != 0 {
		t.Error("über die Verknüpfung nicht entfernt")
	}
	for name, target := range map[string]string{"alle": filepath.Dir(homeDir()), "ich": homeDir(), "system": systemDirs()[0], "nichts": filepath.Join(f.base, "gibt-es-nicht")} {
		path := filepath.Join(f.base, name)
		f.link(t, target, path)
		if clean, err := validateFolder(path); err == nil {
			t.Errorf("Verknüpfung auf %s freigegeben als %s", target, clean)
		}
	}
}

func TestFolderBrowserShowsLinkedFolders(t *testing.T) {
	f := newLinkedFolders(t)
	defer os.RemoveAll(f.base)
	f.link(t, f.released, filepath.Join(f.base, "Topfakt"))
	f.link(t, filepath.Join(f.base, "fehlt"), filepath.Join(f.base, "tot"))
	f.link(t, filepath.Join(f.payroll, "ALT.DBF"), filepath.Join(f.base, "datei"))
	res, err := listDirs(f.base)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range res.(map[string]interface{})["dirs"].([]dirEntry) {
		names = append(names, d.Name)
	}
	if got := strings.Join(names, ","); got != "freigegeben,lohn,probe,Topfakt" {
		t.Errorf("angeboten werden %s", got)
	}
}

func TestReleasedLinkFromAnOlderVersionIsReported(t *testing.T) {
	defer useAppDir(t)()
	f := newLinkedFolders(t)
	defer os.RemoveAll(f.base)
	link := filepath.Join(f.base, "Topfakt")
	f.link(t, f.released, link)
	(&scanner{}).ensure(&Config{Folders: []Folder{{Path: link, Confirmed: true, Confirmation: confirmationText}}}, false)
	want := link + " (nur eine Verknüpfung, bitte entfernen und neu freigeben)"
	if st := readStatus(); st.Sources != 0 || len(st.Unreadable) != 1 || st.Unreadable[0] != want {
		t.Errorf("%+v", st)
	}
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
