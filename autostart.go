package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type autostart struct {
	Text   string   `json:"text"`
	Alert  bool     `json:"alert"`
	Repair bool     `json:"repair,omitempty"`
	More   string   `json:"more,omitempty"`
	Steps  []string `json:"steps,omitempty"`
	Hint   string   `json:"hint,omitempty"`
}

func installCommand() string {
	program := installedTarget()
	if self, err := os.Executable(); err == nil && !fileExists(program) {
		program = self
	}
	return quoted(program) + " install"
}

func noAutostart() autostart {
	return autostart{
		Text:   "Der Connector startet zurzeit nicht von selbst. Nach einem Neustart des Rechners bleibt er aus.",
		Alert:  true,
		Repair: true,
		More:   "Mit diesem Befehl richten Sie den automatischen Start ein",
		Steps:  []string{installCommand()},
	}
}

func enableAutostart() error {
	allowAutostart()
	return ensureInstalled()
}

func (a autostart) print(out io.Writer, detailed bool) {
	fmt.Fprintln(out, a.Text)
	if len(a.Steps) == 0 || !detailed && !a.Alert {
		return
	}
	fmt.Fprintln(out, a.More+":")
	for _, step := range a.Steps {
		fmt.Fprintln(out, "  "+step)
	}
	if a.Hint != "" {
		fmt.Fprintln(out, a.Hint)
	}
}

var ownDir = programDir()

func programDir() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	return installationOf(self)
}

func installationOf(program string) string {
	dir := filepath.Dir(program)
	settings := filepath.Join(dir, "connector.json")
	if !strings.EqualFold(filepath.Base(program), exeName()) || !fileExists(settings) && !fileExists(freshPath(settings)) {
		return ""
	}
	return dir
}

func appDir() string {
	if dir := os.Getenv("REPLADO_CONNECTOR_DIR"); dir != "" {
		return dir
	}
	if ownDir != "" {
		return ownDir
	}
	return userDir()
}
