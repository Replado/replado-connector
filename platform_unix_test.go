//go:build !windows
// +build !windows

package main

import (
	"io/ioutil"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

var lockedError error = syscall.EAGAIN

type fakeLinux struct {
	t   *testing.T
	dir string
}

func newFakeLinux(t *testing.T, screen bool, commands map[string]string) (*fakeLinux, func()) {
	f := &fakeLinux{t: t, dir: tempDir(t)}
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("keine Shell")
	}
	for name, body := range commands {
		script := "#!" + shell + "\necho \"" + name + " $*\" >> '" + f.path("aufrufe") + "'\n" + strings.Replace(body, "$DIR", f.dir, -1) + "\n"
		if err := ioutil.WriteFile(f.path(name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	display := ""
	if screen {
		display = ":0"
	}
	env := map[string]string{"PATH": f.dir + ":/bin:/usr/bin", "HOME": f.dir, "XDG_CONFIG_HOME": f.path("config"), "DISPLAY": display, "WAYLAND_DISPLAY": "", "USER": "max"}
	old := map[string]string{}
	for name, value := range env {
		old[name] = os.Getenv(name)
		os.Setenv(name, value)
	}
	oldDir := processDir
	processDir = f.path("proc")
	return f, func() {
		for name, value := range old {
			os.Setenv(name, value)
		}
		processDir = oldDir
		os.RemoveAll(f.dir)
	}
}

func (f *fakeLinux) path(name string) string { return filepath.Join(f.dir, name) }

func (f *fakeLinux) read(name string) string {
	b, _ := ioutil.ReadFile(f.path(name))
	return string(b)
}

func (f *fakeLinux) cronDaemon() {
	writeFile(f.t, filepath.Join(processDir, "17", "comm"), []byte("cron\n"))
}

const (
	noSystemd   = "exit 1"
	fakeCrontab = `if [ "$1" = -l ]; then [ -f "$DIR/tab" ] && cat "$DIR/tab" || { echo "no crontab for max" >&2; exit 1; }; else cat > "$DIR/tab"; fi`
	fakeLinger  = `if [ "$1" = enable-linger ]; then touch "$DIR/linger"; else [ -f "$DIR/linger" ] && echo Linger=yes || echo Linger=no; fi`
	noLinger    = `if [ "$1" = enable-linger ]; then echo "Could not enable linger: Access denied" >&2; exit 1; else echo Linger=no; fi`
	program     = "/home/max/.config/replado-connector/replado-connector"
)

func TestRootLeavesEverythingToTheOwnerOfTheFolder(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("nur als root")
	}
	const julia = 1234
	home := tempDir(t)
	defer os.RemoveAll(home)
	if err := os.Chown(home, julia, julia); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("REPLADO_CONNECTOR_DIR")
	defer os.Setenv("REPLADO_CONNECTOR_DIR", old)
	os.Setenv("REPLADO_CONNECTOR_DIR", filepath.Join(home, ".config", "replado-connector"))
	writeProtocol := func() {
		record(Entry{Kind: "ordner", Text: strings.Repeat("x", maxProtocolBytes)})
		record(Entry{Kind: "ordner", Text: "nach dem Wechsel"})
	}
	signedInConfig(t, "/daten")
	writeProtocol()
	writeStatus(func(st *Status) { st.Sources = 1 })
	setupLog()
	log.SetOutput(os.Stderr)
	if !singleInstance() {
		t.Fatal("zweite Instanz")
	}
	instanceLock.Close()
	if err := writeEntry(filepath.Join(home, "Library", "LaunchAgents", "start.plist"), "x"); err != nil {
		t.Fatal(err)
	}
	seen := 0
	filepath.Walk(home, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		seen++
		if owner := fi.Sys().(*syscall.Stat_t); owner.Uid != julia || owner.Gid != julia {
			t.Errorf("%s gehört %d:%d", path, owner.Uid, owner.Gid)
		}
		return nil
	})
	if seen < 14 {
		t.Errorf("nur %d Dateien und Ordner geprüft", seen)
	}
}

func TestServerWithSystemdKeepsRunningWithoutLogin(t *testing.T) {
	f, restore := newFakeLinux(t, false, map[string]string{"systemctl": "exit 0", "loginctl": fakeLinger, "crontab": fakeCrontab})
	defer restore()
	if err := setLinuxAutostart(program); err != nil {
		t.Fatal(err)
	}
	if calls := f.read("aufrufe"); !strings.Contains(calls, "loginctl enable-linger "+userID()) || strings.Contains(calls, "crontab -\n") {
		t.Errorf("Aufrufe:\n%s", calls)
	}
	if state := linuxAutostartState(program); state.Alert || !strings.Contains(state.Text, "auch wenn niemand angemeldet ist") {
		t.Errorf("%+v", state)
	}
}

func TestRefusedLingerIsReportedWithTheCommand(t *testing.T) {
	_, restore := newFakeLinux(t, false, map[string]string{"systemctl": "exit 0", "loginctl": noLinger, "crontab": fakeCrontab})
	defer restore()
	if err := setLinuxAutostart(program); err != nil {
		t.Fatal(err)
	}
	state := linuxAutostartState(program)
	if !state.Alert || !strings.Contains(state.Text, "nur, solange Sie") || len(state.Steps) != 1 || state.Steps[0] != "sudo loginctl enable-linger max" {
		t.Fatalf("%+v", state)
	}
	var out strings.Builder
	state.print(&out, false)
	if !strings.Contains(out.String(), "\n  sudo loginctl enable-linger max\n") {
		t.Errorf("Befehlszeile:\n%s", out.String())
	}
}

func TestDesktopIsNotSwitchedToPermanentOperation(t *testing.T) {
	f, restore := newFakeLinux(t, true, map[string]string{"systemctl": "exit 0", "loginctl": fakeLinger, "crontab": fakeCrontab})
	defer restore()
	if err := setLinuxAutostart(program); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.read("aufrufe"), "enable-linger") {
		t.Error("auf einem Rechner mit Bildschirm wurde Dauerbetrieb eingeschaltet")
	}
	if state := linuxAutostartState(program); state.Alert || !strings.Contains(state.Text, "nur, solange Sie") || len(state.Steps) != 1 {
		t.Errorf("%+v", state)
	}
}

func TestDesktopWithoutSystemdStartsAtLogin(t *testing.T) {
	f, restore := newFakeLinux(t, true, map[string]string{"systemctl": noSystemd, "crontab": fakeCrontab})
	defer restore()
	if err := setLinuxAutostart(program); err != nil {
		t.Fatal(err)
	}
	if entry := f.read("config/autostart/replado-connector.desktop"); !strings.Contains(entry, program) {
		t.Errorf("Eintrag: %q", entry)
	}
	if state := linuxAutostartState(program); state.Alert || !strings.Contains(state.Text, "sobald Sie sich an diesem Rechner anmelden") {
		t.Errorf("%+v", state)
	}
}

func TestServerWithoutSystemdUsesCron(t *testing.T) {
	f, restore := newFakeLinux(t, false, map[string]string{"systemctl": noSystemd, "crontab": fakeCrontab})
	defer restore()
	f.cronDaemon()
	own := "# Sicherung\n0 3 * * * /home/max/sichern.sh\n@reboot /home/max/anderes serve\n"
	writeFile(t, f.path("tab"), []byte(own))
	entry := "@reboot '" + program + "' serve\n"
	for i := 0; i < 2; i++ {
		if err := setLinuxAutostart(program); err != nil {
			t.Fatal(err)
		}
		if got := f.read("tab"); got != own+entry {
			t.Fatalf("Durchlauf %d:\n%s", i, got)
		}
	}
	if state := linuxAutostartState(program); state.Alert || !strings.Contains(state.Text, "auch wenn niemand angemeldet ist") {
		t.Errorf("%+v", state)
	}
	os.RemoveAll(processDir)
	if state := linuxAutostartState(program); !state.Alert {
		t.Errorf("ohne laufenden Zeitplaner: %+v", state)
	}
	removeLinuxAutostart()
	if got := f.read("tab"); got != own {
		t.Errorf("nach dem Entfernen:\n%s", got)
	}
}

func TestFirstCronEntryIsWritten(t *testing.T) {
	f, restore := newFakeLinux(t, false, map[string]string{"systemctl": noSystemd, "crontab": fakeCrontab})
	defer restore()
	if err := setLinuxAutostart("/srv/100% Büro's/replado-connector"); err != nil {
		t.Fatal(err)
	}
	if got := f.read("tab"); got != `@reboot '/srv/100\% Büro'\''s/replado-connector' serve`+"\n" {
		t.Errorf("%q", got)
	}
}

func TestUnreadableCronTableIsNotReplaced(t *testing.T) {
	f, restore := newFakeLinux(t, false, map[string]string{"systemctl": noSystemd,
		"crontab": `if [ "$1" = -l ]; then echo "crontab: cannot open: Input/output error" >&2; exit 1; else cat > "$DIR/tab"; fi`})
	defer restore()
	f.cronDaemon()
	writeFile(t, f.path("tab"), []byte("0 3 * * * /home/max/sichern.sh\n"))
	if err := setLinuxAutostart(program); err != nil {
		t.Fatal(err)
	}
	if got := f.read("tab"); got != "0 3 * * * /home/max/sichern.sh\n" {
		t.Errorf("vorhandene Einträge überschrieben: %q", got)
	}
	if state := linuxAutostartState(program); !state.Alert || !strings.Contains(state.Text, "startet der Connector nicht von selbst") || state.Steps[0] != "'"+program+"' serve" {
		t.Errorf("%+v", state)
	}
}

func TestMissingCronIsReported(t *testing.T) {
	_, restore := newFakeLinux(t, false, map[string]string{"systemctl": noSystemd})
	defer restore()
	os.Setenv("PATH", os.Getenv("HOME"))
	if err := setLinuxAutostart(program); err != nil {
		t.Fatal(err)
	}
	if state := linuxAutostartState(program); !state.Alert {
		t.Errorf("%+v", state)
	}
}
