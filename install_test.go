package main

import (
	"errors"
	"io/ioutil"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func versionFromContent() func() {
	old := checkNewBinary
	checkNewBinary = func(path string) (string, error) {
		b, err := ioutil.ReadFile(path)
		if err == nil && string(b) == "startet nicht" {
			err = errors.New("kaputt")
		}
		return strings.TrimPrefix(string(b), "programm "), err
	}
	return func() { checkNewBinary = old }
}

func TestAnOldDownloadNeverReplacesANewerInstallation(t *testing.T) {
	defer useAppDir(t)()
	defer versionFromContent()()
	download := filepath.Join(tempDir(t), "Download")
	defer os.RemoveAll(filepath.Dir(download))
	writeFile(t, download, []byte("programm "+version))
	target := installedTarget()
	cases := []struct {
		installed string
		replaced  bool
	}{
		{"", true},
		{"programm 0.0.1", true},
		{"startet nicht", true},
		{"ohne Versionsnummer", true},
		{"programm " + version, false},
		{"programm 99.0.0", false},
	}
	for _, c := range cases {
		os.Remove(target)
		if c.installed != "" {
			writeFile(t, target, []byte(c.installed))
		}
		if err := placeProgram(download, target); err != nil {
			t.Fatal(err)
		}
		b, _ := ioutil.ReadFile(target)
		if want := map[bool]string{true: "programm " + version, false: c.installed}[c.replaced]; string(b) != want {
			t.Errorf("installiert war %q, danach %q statt %q", c.installed, b, want)
		}
		if st, err := os.Stat(target); err != nil || runtime.GOOS != "windows" && c.replaced && st.Mode().Perm() != 0700 {
			t.Errorf("%q: Datei nicht ausführbar: %v %v", c.installed, st, err)
		}
	}
	if err := placeProgram(target, target); err != nil {
		t.Errorf("Start aus dem Installationsordner: %v", err)
	}
}

func TestFailedInstallationKeepsTheOldProgram(t *testing.T) {
	defer useAppDir(t)()
	defer versionFromContent()()
	download := filepath.Join(tempDir(t), "Download")
	defer os.RemoveAll(filepath.Dir(download))
	writeFile(t, download, []byte("programm "+version))
	target := installedTarget()
	writeFile(t, target, []byte("programm 0.0.1"))
	old := syncFile
	defer func() { syncFile = old }()
	syncFile = func(*os.File) error { return errors.New("Platte voll") }
	if err := placeProgram(download, target); err == nil {
		t.Fatal("Fehler beim Schreiben verschwiegen")
	}
	if b, _ := ioutil.ReadFile(target); string(b) != "programm 0.0.1" || fileExists(freshPath(target)) {
		t.Fatalf("danach installiert: %q", b)
	}
}

func recordSyncs() (func(name string) bool, func()) {
	old := syncFile
	synced := map[string]bool{}
	syncFile = func(f *os.File) error {
		synced[f.Name()] = true
		return old(f)
	}
	return func(name string) bool { return synced[name] }, func() { syncFile = old }
}

func TestUpdateReachesTheDiskBeforeItIsUsed(t *testing.T) {
	f := newUpdateFixture(t, "0.9.0", []byte("programm 0.9.0"))
	defer f.close()
	synced, restore := recordSyncs()
	defer restore()
	check := checkNewBinary
	checkNewBinary = func(path string) (string, error) {
		if !synced(path) {
			t.Error("das neue Programm wurde benutzt, bevor es auf der Platte war")
		}
		if f.content(t) != "alt" {
			t.Error("das alte Programm ist schon ersetzt")
		}
		return check(path)
	}
	if got, err := applyUpdate(http.DefaultClient, "0.4.0", f.ask(true)); err != nil || got != "0.9.0" {
		t.Fatalf("%q %v", got, err)
	}
	if runtime.GOOS != "windows" && !synced(f.dir) {
		t.Error("der Ordner wurde nach dem Umbenennen nicht gesichert")
	}
}

func TestInstallationReachesTheDisk(t *testing.T) {
	defer useAppDir(t)()
	defer versionFromContent()()
	synced, restore := recordSyncs()
	defer restore()
	download := filepath.Join(tempDir(t), "Download")
	defer os.RemoveAll(filepath.Dir(download))
	writeFile(t, download, []byte("programm "+version))
	if err := placeProgram(download, installedTarget()); err != nil || !synced(freshPath(installedTarget())) {
		t.Fatalf("nicht gesichert, %v", err)
	}
}

func TestTheProgramIsNeverMissingDuringAnUpdate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ersetzt kein laufendes Programm")
	}
	defer versionFromContent()()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	target := filepath.Join(dir, exeName())
	writeFile(t, target, []byte("programm 0.0"))
	stop, missing := make(chan struct{}), make(chan bool, 1)
	go func() {
		for {
			select {
			case <-stop:
				missing <- false
				return
			default:
				if !fileExists(target) {
					missing <- true
					return
				}
			}
		}
	}()
	for i := 1; i <= 50; i++ {
		if err := replaceBinary(target, []byte("programm "+itoa(i)), itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if <-missing {
		t.Fatal("beim Austausch fehlte das Programm kurz")
	}
	if b, _ := ioutil.ReadFile(target + ".alt"); string(b) != "programm 49" {
		t.Fatalf("vorige Fassung: %q", b)
	}
}
