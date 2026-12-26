//go:build windows
// +build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

var (
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	user32               = syscall.NewLazyDLL("user32.dll")
	ntdll                = syscall.NewLazyDLL("ntdll.dll")
	mpr                  = syscall.NewLazyDLL("mpr.dll")
	procAttachConsole    = kernel32.NewProc("AttachConsole")
	procGetLogicalDrives = kernel32.NewProc("GetLogicalDrives")
	procGetDriveType     = kernel32.NewProc("GetDriveTypeW")
	procLockFileEx       = kernel32.NewProc("LockFileEx")
	procUnlockFileEx     = kernel32.NewProc("UnlockFileEx")
	procMoveFileEx       = kernel32.NewProc("MoveFileExW")
	procFinalPathName    = kernel32.NewProc("GetFinalPathNameByHandleW")
	procMessageBox       = user32.NewProc("MessageBoxW")
	procRtlGetVersion    = ntdll.NewProc("RtlGetVersion")
	procGetConnection    = mpr.NewProc("WNetGetConnectionW")
)

const (
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
	approvedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
	runValue    = "ReplaDoConnector"

	longestPath          = 1024
	fileNameOpened       = 0x8
	lockExclusiveNow     = 0x2 | 0x1
	moveReplaceSynced    = 0x1 | 0x8
	errorSharing         = syscall.Errno(32)
	errorLocked          = syscall.Errno(33)
	errorLockUnavailable = syscall.Errno(997)
)

func exeName() string { return "replado-connector.exe" }

func homeDir() string { return os.Getenv("USERPROFILE") }

func systemDirs() []string {
	dir := os.Getenv("WINDIR")
	if dir == "" {
		dir = `C:\Windows`
	}
	return []string{dir}
}

func userFolders() []string {
	if public := os.Getenv("PUBLIC"); public != "" {
		return []string{filepath.Dir(public)}
	}
	return []string{`C:\Users`}
}

func localForm(path string) string {
	for _, device := range []string{`\\?\`, `\\.\`} {
		if strings.HasPrefix(strings.ToUpper(path), device+`UNC\`) {
			path = `\\` + path[len(device+`UNC\`):]
		}
		path = strings.TrimPrefix(path, device)
	}
	volume := filepath.VolumeName(path)
	share := strings.ToUpper(volume[strings.LastIndex(volume, `\`)+1:])
	rest := path[len(volume):]
	switch {
	case !isNetworkShare(volume) || !strings.HasSuffix(share, "$"):
		return path
	case share == "ADMIN$":
		return systemDirs()[0] + rest
	case len(share) == len("C$"):
		return share[:1] + ":" + nonEmpty(rest, `\`)
	}
	return path
}

func shareBehindDrive(path string) string {
	volume := filepath.VolumeName(path)
	if len(volume) != len("Z:") || !isWholeDrive(path) || procGetConnection.Find() != nil {
		return path
	}
	drive, err := syscall.UTF16PtrFromString(volume)
	if err != nil {
		return path
	}
	share := make([]uint16, longestPath)
	length := uint32(len(share))
	if r, _, _ := procGetConnection.Call(uintptr(unsafe.Pointer(drive)), uintptr(unsafe.Pointer(&share[0])), uintptr(unsafe.Pointer(&length))); r != 0 {
		return path
	}
	return cleanPath(syscall.UTF16ToString(share))
}

func browseRoots() []string { return defaultRoots() }

func openBrowser(url string) error {
	c := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	return c.Start()
}

func reopenInstalled() string {
	return "über das Symbol neben der Uhr oder im Startmenü unter „Replado Connector“"
}

func fromOtherUser(client, server string) bool { return false }

func startsItself() bool { return false }

func userDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.Getenv("APPDATA")
	}
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "Replado")
}

func initConsole() {
	if h, err := syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE); err == nil && h != syscall.InvalidHandle && h != 0 {
		return
	}
	if r, _, _ := procAttachConsole.Call(uintptr(0xFFFFFFFF)); r == 0 {
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
	if f, err := os.Open("CONIN$"); err == nil {
		os.Stdin = f
	}
}

func defaultRoots() []string {
	mask, _, _ := procGetLogicalDrives.Call()
	var roots []string
	for i := uint(0); i < 26; i++ {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p, _ := syscall.UTF16PtrFromString(root)
		t, _, _ := procGetDriveType.Call(uintptr(unsafe.Pointer(p)))
		if t == 3 || t == 4 {
			roots = append(roots, root)
		}
	}
	return roots
}

func lockFile(f *os.File) error {
	r, _, err := procLockFileEx.Call(f.Fd(), lockExclusiveNow, 0, 1, 0, uintptr(unsafe.Pointer(&syscall.Overlapped{})))
	if r == 0 {
		return err
	}
	return nil
}

func unlockFile(f *os.File) {
	procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&syscall.Overlapped{})))
}

func ownerForRoot(folder string) (int, int, bool) { return 0, 0, false }

func fileLocked(err error) bool {
	errno, ok := cause(err).(syscall.Errno)
	return ok && (errno == errorSharing || errno == errorLocked || errno == errorLockUnavailable)
}

func fileBusy(err error) bool { return fileLocked(err) || os.IsPermission(err) }

func openWithoutLinks(path string) (*os.File, error) { return os.Open(path) }

func handlePath(h uintptr) (string, error) {
	if err := procFinalPathName.Find(); err != nil {
		return "", err
	}
	name := make([]uint16, longestPath)
	n, _, err := procFinalPathName.Call(h, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)), fileNameOpened)
	if n == 0 || n >= uintptr(len(name)) {
		return "", err
	}
	return syscall.UTF16ToString(name[:n]), nil
}

func filePath(f *os.File) (string, error) { return handlePath(f.Fd()) }

func folderPath(dir string) (string, error) {
	name, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	const share = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	h, err := syscall.CreateFile(name, 0, share, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(h)
	return handlePath(uintptr(h))
}

func renameSynced(from, to string) error {
	source, err := syscall.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	target, err := syscall.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	r, _, err := procMoveFileEx.Call(uintptr(unsafe.Pointer(source)), uintptr(unsafe.Pointer(target)), moveReplaceSynced)
	if r == 0 {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

func showMessage(title, text string) {
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(text)
	procMessageBox.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x40)
}

type osVersionInfo struct {
	size, major, minor, build, platform uint32
	csd                                 [128]uint16
}

func osVersion() string {
	var v osVersionInfo
	v.size = uint32(unsafe.Sizeof(v))
	procRtlGetVersion.Call(uintptr(unsafe.Pointer(&v)))
	name := "Windows " + strconv.Itoa(int(v.major)) + "." + strconv.Itoa(int(v.minor))
	switch {
	case v.major == 6 && v.minor == 0:
		name = "Windows Vista"
	case v.major == 6 && v.minor == 1:
		name = "Windows 7"
	case v.major == 6 && v.minor == 2:
		name = "Windows 8"
	case v.major == 6 && v.minor == 3:
		name = "Windows 8.1"
	case v.major == 10 && v.build >= 22000:
		name = "Windows 11"
	case v.major == 10:
		name = "Windows 10"
	}
	return name + " Build " + strconv.Itoa(int(v.build))
}

func hideWindow(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }

func run(name string, args ...string) error {
	c := exec.Command(name, args...)
	hideWindow(c)
	return c.Run()
}

func setAutostart(exe string) error {
	return run("reg", "add", `HKCU\`+runKey, "/v", runValue, "/t", "REG_SZ", "/d", runCommandLine(exe), "/f")
}

func removeAutostart() { run("reg", "delete", `HKCU\`+runKey, "/v", runValue, "/f") }

func allowAutostart() { run("reg", "delete", `HKCU\`+approvedKey, "/v", runValue, "/f") }

func quoted(path string) string { return `"` + path + `"` }

func runCommandLine(exe string) string { return quoted(exe) + " serve" }

func registryValue(key string) []byte {
	path, _ := syscall.UTF16PtrFromString(key)
	name, _ := syscall.UTF16PtrFromString(runValue)
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, path, 0, syscall.KEY_READ, &h) != nil {
		return nil
	}
	defer syscall.RegCloseKey(h)
	value := make([]byte, 2*longestPath)
	length := uint32(len(value))
	if syscall.RegQueryValueEx(h, name, nil, nil, &value[0], &length) != nil {
		return nil
	}
	return value[:length]
}

func startsAtSignIn(exe string) bool {
	entry := registryValue(runKey)
	line := make([]uint16, len(entry)/2)
	for i := range line {
		line[i] = uint16(entry[2*i]) | uint16(entry[2*i+1])<<8
	}
	approved := registryValue(approvedKey)
	switchedOff := len(approved) > 0 && approved[0]&1 != 0
	return strings.EqualFold(syscall.UTF16ToString(line), runCommandLine(exe)) && !switchedOff
}

func startsWithTask() bool { return run("schtasks", "/query", "/tn", trayAppName) == nil }

func autostartState() autostart {
	exe := installedTarget()
	if !startsAtSignIn(exe) {
		if startsWithTask() {
			return autostart{Text: "Der Connector startet über die Windows-Aufgabe „" + trayAppName + "“."}
		}
		return noAutostart()
	}
	return autostart{
		Text: "Der Connector startet, sobald Sie sich an Windows anmelden.",
		More: "Ohne Anmeldung starten, etwa auf einem Server",
		Steps: []string{
			"Öffnen Sie in Windows die „Aufgabenplanung“ und klicken Sie rechts auf „Aufgabe erstellen“.",
			"Allgemein: Name „" + trayAppName + "“ eintragen und „Unabhängig von der Benutzeranmeldung ausführen“ wählen. Das Benutzerkonto bleibt, wie es ist.",
			"Trigger: „Neu“ und dann „Beim Start“ wählen.",
			"Aktionen: „Neu“, als Programm " + exe + " und als Argument serve eintragen.",
			"Einstellungen: den Haken entfernen, der die Aufgabe nach 3 Tagen beendet.",
			"Mit OK speichern und Ihr Windows-Kennwort eingeben.",
		},
		Hint: "Liegen die Daten auf einem anderen Rechner, geben Sie den Ordner dann als \\\\Server\\Freigabe frei. Verbundene Netzlaufwerke wie Z: gibt es ohne Anmeldung nicht.",
	}
}

func stopRunning() {
	windows := trayWindows()
	defer func() { removeLeftIcons(windows) }()
	run("taskkill", "/F", "/IM", exeName(), "/FI", "PID ne "+strconv.Itoa(os.Getpid()))
}

func keepOld(program, old string) error { return os.Rename(program, old) }

func scheduleRemoveDir(dir string) {
	c := exec.Command("cmd", "/C", "ping 127.0.0.1 -n 3 > nul & rmdir /S /Q \""+dir+"\"")
	hideWindow(c)
	c.Start()
}

func restartAfterUpdate(exe string) {
	c := exec.Command(exe, "serve", "--nach-update")
	c.Dir = filepath.Dir(exe)
	hideWindow(c)
	if err := c.Start(); err != nil {
		return
	}
	trayRemove()
	os.Exit(0)
}
