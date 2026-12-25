package main

import (
	"bytes"
	"encoding/json"
	"io/ioutil"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func signedInConfig(t *testing.T, folders ...string) {
	_, err := updateConfig(func(c *Config) error {
		c.Server, c.Account, c.ConnectorID, c.Secret = "https://replado.firma.de", "admin@firma.de", "abc", "lc_geheim"
		for _, f := range folders {
			c.Folders = append(c.Folders, Folder{Path: f, Confirmed: true, Confirmation: confirmationText})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func impatient() func() {
	old := configPatience
	configPatience = 200 * time.Millisecond
	return func() { configPatience = old }
}

func rescanNow(c *Config) error {
	c.RescanAt++
	return nil
}

func TestUnreadableConfigIsNeverOverwritten(t *testing.T) {
	defer useAppDir(t)()
	if err := os.MkdirAll(configPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(); err == nil || !strings.Contains(err.Error(), "lassen sich gerade nicht lesen") {
		t.Errorf("Lesefehler wird verschwiegen: %v", err)
	}
	called := false
	if _, err := updateConfig(func(c *Config) error { called = true; return nil }); err == nil || called {
		t.Errorf("trotz Lesefehler wurde gespeichert: %v", err)
	}
	if st, err := os.Stat(configPath()); err != nil || !st.IsDir() {
		t.Error("die nicht lesbaren Einstellungen wurden ersetzt")
	}
	u := &uiServer{session: newToken(), origin: "http://127.0.0.1:1234"}
	if rec := callUI(u, "/api/state", nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "lassen sich gerade nicht lesen") {
		t.Errorf("Einstellungsseite: %d %s", rec.Code, rec.Body.String())
	}
	if err := runCommand([]string{"status"}, ioutil.Discard, nil); err == nil {
		t.Error("status verschweigt den Lesefehler")
	}
}

func TestDamagedConfigIsKeptAsideForANewLogin(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{}
	srv := fake.start()
	defer srv.Close()
	for _, damage := range []string{"", "\x00\x00\x00\x00", `{"server":"https://replado.firma.de","sec`} {
		writeFile(t, configPath(), []byte(damage))
		if _, err := updateConfig(rescanNow); err != errDamagedConfig {
			t.Errorf("%q: %v", damage, err)
		}
		if b, _ := ioutil.ReadFile(configPath()); string(b) != damage {
			t.Errorf("%q wurde überschrieben: %q", damage, b)
		}
		if notice := (&uiServer{}).state()["notice"]; notice != errDamagedConfig.Error() {
			t.Errorf("%q: Hinweis %q", damage, notice)
		}
		if _, err := login(srv.Client(), srv.URL, "admin@firma.de", "richtig", ""); err != nil {
			t.Fatalf("%q: neue Anmeldung geht nicht: %v", damage, err)
		}
		if c, err := readConfig(); err != nil || c.Secret == "" {
			t.Errorf("%q: Anmeldung nicht gespeichert: %+v %v", damage, c, err)
		}
		if b, err := ioutil.ReadFile(configPath() + ".defekt"); err != nil || string(b) != damage {
			t.Errorf("%q: beschädigte Datei nicht aufgehoben: %q %v", damage, b, err)
		}
	}
}

func TestInterruptedSaveIsRecovered(t *testing.T) {
	defer useAppDir(t)()
	signedInConfig(t, "/daten")
	if err := os.Rename(configPath(), freshPath(configPath())); err != nil {
		t.Fatal(err)
	}
	c, err := updateConfig(rescanNow)
	if err != nil || c.Secret != "lc_geheim" || len(c.Folders) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	if again, err := readConfig(); err != nil || again.Secret != "lc_geheim" || fileExists(freshPath(configPath())) {
		t.Fatalf("%+v %v", again, err)
	}
}

func TestCompleteLeftoverReplacesDamagedSettings(t *testing.T) {
	defer useAppDir(t)()
	signedInConfig(t, "/daten")
	complete, _ := ioutil.ReadFile(configPath())
	const damaged = `{"server":"https://replado.firma.de","folders":[{"path":"/daten`
	writeFile(t, freshPath(configPath()), complete)
	writeFile(t, configPath(), []byte(damaged))
	if c, err := readConfig(); err != nil || c.Secret != "lc_geheim" || len(c.Folders) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	if notice := (&uiServer{}).state()["notice"]; notice != "" {
		t.Errorf("Hinweis trotz vollständiger Einstellungen: %q", notice)
	}
	old := syncFile
	syncFile = func(f *os.File) error { return os.ErrPermission }
	_, err := updateConfig(rescanNow)
	syncFile = old
	if err == nil {
		t.Fatal("Schreibfehler verschwiegen")
	}
	if c, err := readConfig(); err != nil || c.Secret != "lc_geheim" || len(c.Folders) != 1 {
		t.Fatalf("nach einem Abbruch beim nächsten Speichern: %+v %v", c, err)
	}
	if c, err := updateConfig(rescanNow); err != nil || c.RescanAt != 1 || c.Secret != "lc_geheim" {
		t.Fatalf("%+v %v", c, err)
	}
	if b, err := ioutil.ReadFile(configPath() + ".defekt"); err != nil || string(b) != damaged {
		t.Errorf("beschädigte Datei nicht aufgehoben: %q %v", b, err)
	}
}

func TestTwoDamagedFilesAreBothKept(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{}
	srv := fake.start()
	defer srv.Close()
	writeFile(t, configPath(), []byte("eins"))
	writeFile(t, freshPath(configPath()), []byte("zwei"))
	if _, err := readConfig(); err != errDamagedConfig {
		t.Fatalf("%v", err)
	}
	if _, err := login(srv.Client(), srv.URL, "admin@firma.de", "richtig", ""); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{configPath(): "eins", freshPath(configPath()): "zwei"} {
		if b, err := ioutil.ReadFile(path + ".defekt"); err != nil || string(b) != want {
			t.Errorf("%s: %q %v", path, b, err)
		}
	}
}

func TestConfigFileIsCompleteAtEveryMoment(t *testing.T) {
	defer useAppDir(t)()
	signedInConfig(t, strings.Repeat("/lang", 2000))
	stop, broken := make(chan struct{}), make(chan string, 1)
	go func() {
		defer close(broken)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if runtime.GOOS == "windows" {
				time.Sleep(10 * time.Millisecond)
			}
			var c Config
			b, err := ioutil.ReadFile(configPath())
			if fileBusy(err) {
				continue
			}
			if err != nil || json.Unmarshal(b, &c) != nil || c.Secret != "lc_geheim" {
				broken <- strconv.Itoa(len(b)) + " Byte, Fehler " + toStr(err)
				return
			}
		}
	}()
	for i := 0; i < 50; i++ {
		if _, err := updateConfig(rescanNow); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if problem, seen := <-broken; seen {
		t.Fatalf("beim Speichern war die Datei kurz unvollständig: %s", problem)
	}
}

func TestSettingsReachTheDiskBeforeTheOldOnesGo(t *testing.T) {
	defer useAppDir(t)()
	signedInConfig(t)
	old := syncFile
	defer func() { syncFile = old }()
	synced := 0
	syncFile = func(f *os.File) error {
		if f.Name() == freshPath(configPath()) {
			synced++
			fresh, _ := ioutil.ReadFile(f.Name())
			current, _ := ioutil.ReadFile(configPath())
			if !bytes.Contains(fresh, []byte(`"rescan_at": 1`)) || bytes.Contains(current, []byte("rescan_at")) {
				t.Errorf("Reihenfolge falsch: neu %s, bisher %s", fresh, current)
			}
		}
		return old(f)
	}
	if _, err := updateConfig(rescanNow); err != nil || synced != 1 {
		t.Fatalf("%d-mal auf die Platte geschrieben, %v", synced, err)
	}
	syncFile = func(f *os.File) error { return os.ErrPermission }
	if _, err := updateConfig(rescanNow); err == nil {
		t.Fatal("Schreibfehler verschwiegen")
	}
	if c, err := readConfig(); err != nil || c.RescanAt != 1 || c.Secret != "lc_geheim" || fileExists(freshPath(configPath())) {
		t.Fatalf("nach dem Schreibfehler: %+v %v", c, err)
	}
}

func TestConfigWriterProcess(t *testing.T) {
	count, err := strconv.Atoi(os.Getenv("REPLADO_TEST_WRITES"))
	if err != nil {
		t.Skip("nur als zweiter Prozess")
	}
	for i := 0; i < count; i++ {
		if _, err := updateConfig(func(c *Config) error {
			c.Folders = append(c.Folders, Folder{Path: strconv.Itoa(os.Getpid()) + "/" + strconv.Itoa(i)})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTwoProcessesKeepEachOthersChanges(t *testing.T) {
	defer useAppDir(t)()
	signedInConfig(t)
	const writes = 40
	var others []*exec.Cmd
	for i := 0; i < 2; i++ {
		c := exec.Command(os.Args[0], "-test.run=TestConfigWriterProcess")
		c.Env = append(os.Environ(), "REPLADO_TEST_WRITES="+strconv.Itoa(writes))
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		others = append(others, c)
	}
	for i := 0; i < writes; i++ {
		if _, err := updateConfig(rescanNow); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range others {
		if err := c.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	c, err := readConfig()
	if err != nil || c.Secret != "lc_geheim" || c.RescanAt != writes || len(c.Folders) != 2*writes {
		t.Fatalf("Änderungen verloren: %d Ordner statt %d, %d statt %d, Zugang %q, %v", len(c.Folders), 2*writes, c.RescanAt, writes, c.Secret, err)
	}
}

func TestBusySettingsAreReportedNotLost(t *testing.T) {
	defer useAppDir(t)()
	signedInConfig(t)
	unlock, err := lockPath(configPath()+".lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	go func(release func()) {
		time.Sleep(100 * time.Millisecond)
		release()
	}(unlock)
	if c, err := updateConfig(rescanNow); err != nil || c.RescanAt != 1 {
		t.Fatalf("kurze Sperre: %+v %v", c, err)
	}
	defer impatient()()
	unlock, err = lockPath(configPath()+".lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := updateConfig(rescanNow); err == nil || !strings.Contains(err.Error(), "ließen sich nicht speichern") {
		t.Fatalf("dauerhafte Sperre: %v", err)
	}
}

func TestSecondInstanceIsRefusedAcrossProcesses(t *testing.T) {
	defer useAppDir(t)()
	if !singleInstance() {
		t.Fatal("erste Instanz abgelehnt")
	}
	defer func() {
		unlockFile(instanceLock)
		instanceLock.Close()
	}()
	if singleInstance() {
		t.Fatal("zweite Instanz zugelassen")
	}
	if b, err := ioutil.ReadFile(pidPath()); err != nil || string(b) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("%q %v", b, err)
	}
}

func TestInstalledProgramFindsItsSettingsNextToItself(t *testing.T) {
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	program := filepath.Join(dir, exeName())
	if got := installationOf(program); got != "" {
		t.Errorf("ohne Einstellungen: %q", got)
	}
	writeFile(t, filepath.Join(dir, "connector.json"), []byte("{}"))
	if got := installationOf(program); got != dir {
		t.Errorf("installiert: %q", got)
	}
	if got := installationOf(filepath.Join(dir, "anderes-programm")); got != "" {
		t.Errorf("anderes Programm: %q", got)
	}
}
