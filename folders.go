package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxFolders = 20

const confirmationText = "Ich bestätige, dass dieses Unternehmen berechtigt ist, die Daten in diesem Ordner zu nutzen, und dass ich die Lizenzbedingungen der Software, zu der diese Daten gehören, geprüft habe: Sie erlauben, dass ein anderes Programm die Daten liest. Der Replado Connector liest nur und ändert nichts."

func cleanPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if share := filepath.VolumeName(p); len(share) > len("C:") && len(p) == len(share)+1 {
		return share
	}
	return p
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func inside(path, folder string) bool {
	p := strings.ToLower(filepath.Clean(path))
	f := strings.ToLower(filepath.Clean(folder))
	if p == f {
		return true
	}
	if !strings.HasSuffix(f, string(os.PathSeparator)) {
		f += string(os.PathSeparator)
	}
	return strings.HasPrefix(p, f)
}

func isLink(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

func followLink(path string) string {
	if !isLink(path) {
		return path
	}
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target
	}
	return path
}

func followLinks(paths []string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, followLink(cleanPath(p)))
	}
	return out
}

func missedByName(missed []string) []string {
	var out []string
	for _, p := range missed {
		if isLink(p) {
			p += " (nur eine Verknüpfung, bitte entfernen und neu freigeben)"
		}
		out = append(out, p)
	}
	return listed(out)
}

func spellings(path string) []string {
	path = localForm(filepath.Clean(path))
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return []string{path, localForm(target)}
	}
	return []string{path}
}

func isRootLike(p string) bool {
	for _, path := range spellings(p) {
		if isWholeDrive(path) || holdsUserFolder(path) || isSystemFolder(path) {
			return true
		}
	}
	return false
}

func isWholeDrive(path string) bool {
	volume := filepath.VolumeName(path)
	inVolume := strings.Trim(path[len(volume):], string(os.PathSeparator))
	return inVolume == "" && !isNetworkShare(volume)
}

func isNetworkShare(volume string) bool { return strings.HasPrefix(volume, `\\`) }

func holdsUserFolder(path string) bool {
	for _, folder := range append(userFolders(), homeDir()) {
		if folder == "" {
			continue
		}
		for _, one := range spellings(folder) {
			if inside(one, path) {
				return true
			}
		}
	}
	return false
}

func isSystemFolder(path string) bool {
	for _, folder := range systemDirs() {
		for _, one := range spellings(folder) {
			if inside(path, one) || inside(one, path) {
				return true
			}
		}
	}
	return false
}

func validateFolder(p string) (string, error) {
	clean := cleanPath(p)
	if clean == "" {
		return "", errf("Bitte einen Ordner angeben.")
	}
	st, err := os.Stat(clean)
	if err != nil || !st.IsDir() {
		return "", errf("Den Ordner %s gibt es nicht oder er ist nicht lesbar.", clean)
	}
	clean = shareBehindDrive(followLink(clean))
	if isLink(clean) || isRootLike(clean) {
		return "", errf("Bitte den Ordner der Software wählen, nicht ein ganzes Laufwerk, einen Benutzerordner oder einen Systemordner.")
	}
	return clean, nil
}

func addFolder(c *Config, p string, confirmed bool) error {
	clean, err := validateFolder(p)
	if err != nil {
		return err
	}
	if !confirmed {
		return errf("Bitte zuerst bestätigen, dass die Lizenz der Software das Auslesen erlaubt.")
	}
	for i, f := range c.Folders {
		if samePath(f.Path, clean) {
			c.Folders[i] = Folder{Path: clean, Confirmed: true, Confirmation: confirmationText, ConfirmedAt: time.Now().Format(time.RFC3339)}
			return nil
		}
	}
	if len(c.Folders) >= maxFolders {
		return errf("Es können höchstens %d Ordner freigegeben werden.", maxFolders)
	}
	c.Folders = append(c.Folders, Folder{Path: clean, Confirmed: true, Confirmation: confirmationText, ConfirmedAt: time.Now().Format(time.RFC3339)})
	return nil
}

func removeFolder(c *Config, p string) bool {
	for _, path := range []string{p, followLink(cleanPath(p))} {
		for i, f := range c.Folders {
			if samePath(f.Path, path) {
				c.Folders = append(c.Folders[:i], c.Folders[i+1:]...)
				return true
			}
		}
	}
	return false
}
