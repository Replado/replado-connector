//go:build windows
// +build windows

package main

import (
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

var lockedError error = errorSharing

func TestSharesOnOtherComputersCanBeReleasedAsAWhole(t *testing.T) {
	defer func(old string) { os.Setenv("PUBLIC", old) }(os.Getenv("PUBLIC"))
	os.Setenv("PUBLIC", `C:\Users\Public`)
	for path, refused := range map[string]bool{
		`\\Server\Freigabe`:                 false,
		`\\Server\Freigabe\`:                false,
		`//SERVER/Topfakt`:                  false,
		`\\Server\Freigabe\Daten`:           false,
		`\\Server\Topfakt$`:                 false,
		`\\Server\C$\Topfakt`:               false,
		`\\?\UNC\Server\Freigabe`:           false,
		`\\Server\C$`:                       true,
		`\\localhost\d$\`:                   true,
		`\\Server\ADMIN$`:                   true,
		`\\Server\C$\Users`:                 true,
		`\\?\UNC\Server\C$`:                 true,
		`\\Server\C$` + systemDirs()[0][2:]: true,
		`Z:\`:                               true,
		`C:\`:                               true,
		`\\?\C:\`:                           true,
		`\\.\C:\`:                           true,
		`C:\Users`:                          true,
		`C:\Topfakt`:                        false,
		`C:\Users\Public\Documents\Topfakt`: false,
	} {
		if got := isRootLike(cleanPath(path)); got != refused {
			t.Errorf("%s: abgelehnt %v", path, got)
		}
	}
	if clean := cleanPath(`\\Server\Freigabe\`); clean != `\\Server\Freigabe` {
		t.Errorf("dieselbe Freigabe in zwei Schreibweisen: %s", clean)
	}
}

func TestShareIsReadFromItsRoot(t *testing.T) {
	defer useAppDir(t)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, filepath.Join(dir, "KUNDEN.DBF"), customers("Hans Meier").encode())
	writeFile(t, filepath.Join(dir, "2025", "AUFTRAG.DBF"), customers("Auftrag 1").encode())
	const name = "repladotest"
	if err := run("net", "share", name+"="+dir, "/grant:"+os.Getenv("USERNAME")+",READ"); err != nil {
		t.Skipf("keine Freigabe möglich: %v", err)
	}
	defer run("net", "share", name, "/delete", "/y")
	share := `\\localhost\` + name
	if _, err := ioutil.ReadDir(share + `\`); err != nil {
		t.Skipf("Freigabe nicht erreichbar: %v", err)
	}
	clean, err := validateFolder(share + `\`)
	if err != nil || clean != share {
		t.Fatalf("%q %v", clean, err)
	}
	setRoots([]string{clean})
	found := Scan([]string{clean})
	if len(found) != 2 || len(getUnreadable()) != 0 {
		t.Fatalf("%d Datenbanken, nicht lesbar %v", len(found), getUnreadable())
	}
	for _, s := range found {
		if names, err := namesIn(s.ID, s.Tables[0].Name); names == "" || strings.HasSuffix(s.Path, `\`) {
			t.Errorf("%s: %q %v", s.Path, names, err)
		}
	}
}

func keepAutostart() func() {
	before := registryValue(runKey)
	return func() {
		removeAutostart()
		if len(before) == 0 {
			return
		}
		line := make([]uint16, len(before)/2)
		for i := range line {
			line[i] = uint16(before[2*i]) | uint16(before[2*i+1])<<8
		}
		run("reg", "add", `HKCU\`+runKey, "/v", runValue, "/t", "REG_SZ", "/d", syscall.UTF16ToString(line), "/f")
	}
}

func TestAutostartIsReadFromWindows(t *testing.T) {
	defer useAppDir(t)()
	defer keepAutostart()()
	removeAutostart()
	allowAutostart()
	exe, task := installedTarget(), startsWithTask()
	missing := func(what string) {
		state := autostartState()
		if startsAtSignIn(exe) || !task && (!state.Alert || !state.Repair || state.Steps[0] != installCommand()) {
			t.Errorf("%s: %+v", what, state)
		}
	}
	works := func(what string) {
		if state := autostartState(); !startsAtSignIn(exe) || state.Alert || state.Text != "Der Connector startet, sobald Sie sich an Windows anmelden." {
			t.Errorf("%s: %+v", what, state)
		}
	}
	missing("ohne Eintrag")
	if err := setAutostart(`C:\Alt\replado-connector.exe`); err != nil {
		t.Fatal(err)
	}
	missing("Eintrag für ein anderes Programm")
	if err := setAutostart(exe); err != nil {
		t.Fatal(err)
	}
	works("eingerichtet")
	for value, off := range map[string]bool{"020000000000000000000000": false, "030000001122334455667788": true, "060000000000000000000000": false, "070000001122334455667788": true} {
		if err := run("reg", "add", `HKCU\`+approvedKey, "/v", runValue, "/t", "REG_BINARY", "/d", value, "/f"); err != nil {
			t.Fatal(err)
		}
		if off {
			missing("abgeschaltet mit " + value)
		} else {
			works("eingeschaltet mit " + value)
		}
	}
	allowAutostart()
	works("wieder erlaubt")
}

func openAlone(path string) (syscall.Handle, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
}

func triesUntil(t *testing.T, what string, do func() error) int {
	start := time.Now()
	for tries := 1; ; tries++ {
		err := do()
		if err == nil {
			return tries
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("%s: nach %d Versuchen noch %v", what, tries, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOldSoftwareGetsItsTurnWhileALargeTableIsRead(t *testing.T) {
	defer withoutCache()()
	defer slowDisk(50 * time.Millisecond)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "AUFTRAG.DBF")
	records, rows := bigTable(t, path, 60<<20), 0
	done := make(chan error, 1)
	go func() {
		done <- withTable(path, newTimeLimit(), func(table *Table) error {
			return table.Each(func(rec []byte) bool { rows++; return true })
		})
	}()
	time.Sleep(300 * time.Millisecond)
	for round := 0; round < 3; round++ {
		tries := triesUntil(t, "allein öffnen", func() error {
			h, err := openAlone(path)
			if err == nil {
				time.Sleep(200 * time.Millisecond)
				syscall.CloseHandle(h)
			}
			return err
		})
		t.Logf("allein geöffnet beim %d. Versuch", tries)
		tries = triesUntil(t, "umbenennen", func() error { return os.Rename(path, path+".alt") })
		triesUntil(t, "zurück umbenennen", func() error { return os.Rename(path+".alt", path) })
		t.Logf("umbenannt beim %d. Versuch", tries)
	}
	if err := <-done; err != nil || rows != records {
		t.Fatalf("%d von %d Sätzen gelesen, %v", rows, records, err)
	}
}
