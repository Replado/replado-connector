//go:build !windows
// +build !windows

package main

import (
	"bytes"
	"fmt"
	"io/ioutil"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	launchLabel      = "com.replado.connector"
	systemdUnitName  = "replado-connector.service"
	darwinPathOfFile = 0x32
	tcpEstablished   = "01"
)

var processDir = "/proc"

func exeName() string { return "replado-connector" }

func homeDir() string { return os.Getenv("HOME") }

func userDir() string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(homeDir(), "Library", "Application Support", "Replado")
	}
	if base := os.Getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, "replado-connector")
	}
	return filepath.Join(homeDir(), ".config", "replado-connector")
}

func systemDirs() []string {
	if runtime.GOOS == "darwin" {
		return []string{"/System", "/usr", "/bin", "/sbin", "/etc", "/dev", "/private/etc", "/private/var/db"}
	}
	return []string{"/usr", "/bin", "/sbin", "/etc", "/proc", "/sys", "/dev", "/boot", "/run", "/lib", "/lib64"}
}

func userFolders() []string {
	if runtime.GOOS == "darwin" {
		return []string{"/Users", "/var/root"}
	}
	return []string{"/home", "/root"}
}

func localForm(path string) string { return path }

func shareBehindDrive(path string) string { return path }

func browseRoots() []string {
	roots := []string{}
	if home := homeDir(); home != "" {
		roots = append(roots, home)
	}
	if runtime.GOOS == "darwin" {
		roots = append(roots, "/Volumes")
	} else {
		roots = append(roots, "/mnt", "/media", "/srv", "/opt")
	}
	return append(roots, "/")
}

func initConsole() {}

func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func unlockFile(f *os.File) { syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

func ownerForRoot(folder string) (int, int, bool) {
	st, err := os.Stat(folder)
	if err != nil || os.Geteuid() != 0 {
		return 0, 0, false
	}
	owner, known := st.Sys().(*syscall.Stat_t)
	if !known {
		return 0, 0, false
	}
	return int(owner.Uid), int(owner.Gid), true
}

func fileLocked(err error) bool {
	errno, ok := cause(err).(syscall.Errno)
	return ok && (errno == syscall.EAGAIN || errno == syscall.EBUSY)
}

func fileBusy(err error) bool { return fileLocked(err) }

func openWithoutLinks(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

func filePath(f *os.File) (string, error) {
	if runtime.GOOS != "darwin" {
		return os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
	}
	var name [1024]byte
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), darwinPathOfFile, uintptr(unsafe.Pointer(&name[0]))); errno != 0 {
		return "", errno
	}
	return string(trimNul(name[:])), nil
}

func folderPath(dir string) (string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return filePath(f)
}

func renameSynced(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(to)); err == nil {
		syncFile(dir)
		dir.Close()
	}
	return nil
}

func showMessage(title, text string) { fmt.Println(title + ": " + text) }

func osVersion() string {
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			return "macOS " + strings.TrimSpace(string(out))
		}
		return "macOS"
	}
	if b, err := ioutil.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "PRETTY_NAME=") {
				return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
			}
		}
	}
	return "Linux"
}

func hideWindow(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func openBrowser(url string) error {
	if runtime.GOOS != "darwin" {
		return exec.Command("xdg-open", url).Start()
	}
	c := exec.Command("/usr/bin/osascript")
	c.Stdin = strings.NewReader(`open location "` + url + `"`)
	return c.Run()
}

func reopenInstalled() string {
	return "im Terminal mit diesem Befehl: " + quoted(installedTarget())
}

func fromOtherUser(client, server string) bool {
	owner, established := socketOwner(client, server)
	if owner == "" {
		return false
	}
	return !established || owner != userID() && owner != "0" && owner != os.Getenv("SUDO_UID")
}

func socketOwner(client, server string) (string, bool) {
	from, to := kernelAddress(client), kernelAddress(server)
	for table, prefix := range map[string]string{"tcp": "", "tcp6": "0000000000000000FFFF0000"} {
		b, err := ioutil.ReadFile(filepath.Join(processDir, "net", table))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if f := strings.Fields(line); len(f) > 7 && f[1] == prefix+from && f[2] == prefix+to {
				return f[7], f[3] == tcpEstablished
			}
		}
	}
	return "", false
}

func kernelAddress(address string) string {
	host, port, _ := net.SplitHostPort(address)
	number, _ := strconv.Atoi(port)
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return ""
	}
	return fmt.Sprintf("%02X%02X%02X%02X:%04X", ip[3], ip[2], ip[1], ip[0], number)
}

func launchAgentPath() string {
	return filepath.Join(homeDir(), "Library", "LaunchAgents", launchLabel+".plist")
}

func systemdUnitPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(homeDir(), ".config")
	}
	return filepath.Join(base, "systemd", "user", systemdUnitName)
}

func desktopAutostartPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(homeDir(), ".config")
	}
	return filepath.Join(base, "autostart", "replado-connector.desktop")
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func launchAgent(exe string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>` + launchLabel + `</string>
  <key>ProgramArguments</key><array><string>` + xmlEscape(exe) + `</string><string>serve</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Background</string>
</dict>
</plist>
`
}

func systemdUnit(exe string) string {
	return "[Unit]\nDescription=Replado Connector\nAfter=network-online.target\n\n[Service]\nExecStart=\"" + exe + "\" serve\nRestart=on-failure\nRestartSec=30\nNoNewPrivileges=true\n\n[Install]\nWantedBy=default.target\n"
}

func desktopEntry(exe string) string {
	return "[Desktop Entry]\nType=Application\nName=Replado Connector\nExec=\"" + exe + "\" serve\nNoDisplay=true\nX-GNOME-Autostart-enabled=true\n"
}

func hasSystemdUser() bool {
	return exec.Command("systemctl", "--user", "show-environment").Run() == nil
}

func hasScreen() bool { return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" }

func writeEntry(path, content string) error {
	makeFolder(filepath.Dir(path), 0755)
	return saveFile(path, []byte(content), 0644)
}

func setAutostart(exe string) error {
	if runtime.GOOS != "darwin" {
		return setLinuxAutostart(exe)
	}
	p := launchAgentPath()
	if err := writeEntry(p, launchAgent(exe)); err != nil {
		return err
	}
	exec.Command("launchctl", "unload", p).Run()
	return exec.Command("launchctl", "load", "-w", p).Run()
}

func setLinuxAutostart(exe string) error {
	systemd := hasSystemdUser()
	if !systemd && hasScreen() {
		return writeEntry(desktopAutostartPath(), desktopEntry(exe))
	}
	if !systemd {
		setCron(cronLine(exe))
		return nil
	}
	if err := writeEntry(systemdUnitPath(), systemdUnit(exe)); err != nil {
		return err
	}
	exec.Command("systemctl", "--user", "daemon-reload").Run()
	if !hasScreen() {
		exec.Command("loginctl", "enable-linger", userID(), "--no-ask-password").Run()
	}
	return exec.Command("systemctl", "--user", "enable", "--now", systemdUnitName).Run()
}

func removeAutostart() {
	if runtime.GOOS != "darwin" {
		removeLinuxAutostart()
		return
	}
	exec.Command("launchctl", "unload", launchAgentPath()).Run()
	os.Remove(launchAgentPath())
}

func removeLinuxAutostart() {
	if fileExists(systemdUnitPath()) {
		exec.Command("systemctl", "--user", "disable", "--now", systemdUnitName).Run()
		os.Remove(systemdUnitPath())
		exec.Command("systemctl", "--user", "daemon-reload").Run()
	}
	os.Remove(desktopAutostartPath())
	setCron()
}

func userID() string { return strconv.Itoa(os.Getuid()) }

func lingers() bool {
	out, _ := exec.Command("loginctl", "show-user", userID(), "--property=Linger").Output()
	return strings.TrimSpace(string(out)) == "Linger=yes"
}

func autostartState() autostart {
	if runtime.GOOS == "darwin" {
		return macAutostartState(installedTarget())
	}
	return linuxAutostartState(installedTarget())
}

func macAutostartState(exe string) autostart {
	if !fileContains(launchAgentPath(), "<string>"+xmlEscape(exe)+"</string><string>serve</string>") || launchAgentDisabled() {
		return noAutostart()
	}
	return autostart{Text: "Der Connector startet, sobald Sie sich an diesem Mac anmelden."}
}

func launchAgentDisabled() bool {
	out, _ := exec.Command("launchctl", "print-disabled", "gui/"+userID()).Output()
	for _, line := range strings.Split(string(out), "\n") {
		if state := strings.Split(line, "=>"); len(state) == 2 && strings.Contains(state[0], `"`+launchLabel+`"`) {
			value := strings.TrimSpace(state[1])
			return value == "true" || value == "disabled"
		}
	}
	return false
}

func allowAutostart() {
	if runtime.GOOS == "darwin" {
		exec.Command("launchctl", "enable", "gui/"+userID()+"/"+launchLabel).Run()
		return
	}
	exec.Command("systemctl", "--user", "unmask", systemdUnitName).Run()
}

func linuxAutostartState(exe string) autostart {
	unit := unitStarts(exe)
	switch {
	case unit && lingers(), !unit && cronStarts(exe):
		return autostart{Text: "Der Connector startet mit dem Rechner, auch wenn niemand angemeldet ist."}
	case unit:
		return autostart{
			Text:  "Der Connector läuft nur, solange Sie an diesem Rechner angemeldet sind.",
			Alert: !hasScreen(),
			More:  "Damit er immer läuft, geben Sie einmal diesen Befehl ein",
			Steps: []string{"sudo loginctl enable-linger " + nonEmpty(os.Getenv("USER"), userID())},
		}
	case desktopEntryStarts(exe):
		return autostart{Text: "Der Connector startet, sobald Sie sich an diesem Rechner anmelden."}
	case hasSystemdUser() || hasScreen() || cronUsable():
		return noAutostart()
	}
	return autostart{
		Text:  "Nach einem Neustart des Rechners startet der Connector nicht von selbst.",
		Alert: true,
		More:  "Bitte richten Sie ein, dass beim Hochfahren dieser Befehl läuft",
		Steps: []string{quoted(exe) + " serve"},
	}
}

func fileContains(path, text string) bool {
	b, err := ioutil.ReadFile(path)
	return err == nil && strings.Contains(string(b), text)
}

func unitStarts(exe string) bool {
	if !fileContains(systemdUnitPath(), "ExecStart=\""+exe+"\" serve\n") {
		return false
	}
	out, _ := exec.Command("systemctl", "--user", "is-enabled", systemdUnitName).Output()
	state := strings.TrimSpace(string(out))
	return state != "disabled" && state != "masked"
}

func desktopEntryStarts(exe string) bool {
	path := desktopAutostartPath()
	return fileContains(path, "Exec=\""+exe+"\" serve\n") && !fileContains(path, "Hidden=true") && !fileContains(path, "X-GNOME-Autostart-enabled=false")
}

func quoted(s string) string { return "'" + strings.Replace(s, "'", `'\''`, -1) + "'" }

func cronLine(exe string) string {
	return "@reboot " + strings.Replace(quoted(exe), "%", `\%`, -1) + " serve"
}

func readCron() ([]string, error) {
	var out, problem bytes.Buffer
	c := exec.Command("crontab", "-l")
	c.Env = append(os.Environ(), "LC_ALL=C")
	c.Stdout, c.Stderr = &out, &problem
	err := c.Run()
	text := strings.ToLower(problem.String())
	if err != nil && !strings.Contains(text, "no crontab") && !strings.Contains(text, "no such file") {
		return nil, err
	}
	if err != nil || out.Len() == 0 {
		return nil, nil
	}
	return strings.Split(strings.TrimRight(out.String(), "\n"), "\n"), nil
}

func setCron(ours ...string) error {
	before, err := readCron()
	if err != nil {
		return err
	}
	var after []string
	for _, line := range before {
		if !strings.HasPrefix(line, "@reboot ") || !strings.HasSuffix(line, exeName()+"' serve") {
			after = append(after, line)
		}
	}
	after = append(after, ours...)
	if reflect.DeepEqual(after, before) {
		return nil
	}
	c := exec.Command("crontab", "-")
	c.Stdin = strings.NewReader(strings.Join(append(after, ""), "\n"))
	return c.Run()
}

func cronStarts(exe string) bool {
	lines, _ := readCron()
	for _, line := range lines {
		if line == cronLine(exe) {
			return cronRuns()
		}
	}
	return false
}

func cronUsable() bool {
	_, err := readCron()
	return err == nil && cronRuns()
}

func cronRuns() bool {
	names, _ := filepath.Glob(filepath.Join(processDir, "[0-9]*", "comm"))
	for _, name := range names {
		b, _ := ioutil.ReadFile(name)
		switch strings.TrimSpace(string(b)) {
		case "cron", "crond", "fcron":
			return true
		}
	}
	return false
}

func stopRunning() {
	b, err := ioutil.ReadFile(pidPath())
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 || pid == os.Getpid() {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		p.Signal(syscall.SIGTERM)
	}
}

func startsItself() bool {
	if runtime.GOOS == "darwin" {
		return true
	}
	return fileExists(systemdUnitPath()) && hasSystemdUser()
}

func keepOld(program, old string) error {
	os.Remove(old)
	if os.Link(program, old) == nil {
		return nil
	}
	return os.Rename(program, old)
}

func scheduleRemoveDir(dir string) { os.RemoveAll(dir) }

func restartAfterUpdate(exe string) {
	if runtime.GOOS == "darwin" || os.Getenv("INVOCATION_ID") != "" {
		os.Exit(3)
	}
	c := exec.Command(exe, "serve", "--nach-update")
	c.Dir = filepath.Dir(exe)
	if err := c.Start(); err != nil {
		return
	}
	os.Exit(0)
}
