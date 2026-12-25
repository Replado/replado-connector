package main

import (
	"crypto/sha1"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type TableInfo struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	Rows   int64  `json:"rows"`
	Locked bool   `json:"password_protected,omitempty"`
	file   string
	size   int64
}

type Source struct {
	ID       string      `json:"id"`
	Path     string      `json:"path"`
	Software string      `json:"software,omitempty"`
	Hint     string      `json:"hint,omitempty"`
	Changed  string      `json:"last_changed"`
	Tables   []TableInfo `json:"tables"`
}

var skipDirs = map[string]bool{
	"windows": true, "$recycle.bin": true, "system volume information": true, "recycler": true,
	"temp": true, "tmp": true, "node_modules": true, ".git": true, "winsxs": true,
	"microsoft.net": true, "windowsapps": true, "msocache": true, "programdata\\microsoft": true,
	"inetcache": true, "temporary internet files": true, "cache": true, "lost+found": true,
}

const maxDepth = 9

var (
	sources    []*Source
	unreadable []string
	sourcesMu  sync.Mutex
	tableGone  int32
)

func Scan(paths []string) []*Source {
	out, missed := scanFolders(paths)
	sourcesMu.Lock()
	defer sourcesMu.Unlock()
	sources, unreadable = withMissed(out, sources, missed), missed
	return sources
}

func withMissed(found, before []*Source, missed []string) []*Source {
	have := map[string]bool{}
	for _, s := range found {
		have[s.ID] = true
	}
	for _, s := range before {
		for _, p := range missed {
			if !have[s.ID] && inside(s.Path, p) {
				have[s.ID] = true
				found = append(found, s)
			}
		}
	}
	return found
}

func getUnreadable() []string {
	sourcesMu.Lock()
	defer sourcesMu.Unlock()
	return unreadable
}

func scanOnly(roots []string) []*Source {
	out, _ := scanFolders(roots)
	return out
}

func sniffTable(path, folder string, until time.Time) (*TableInfo, error) {
	head := make([]byte, 0x78)
	err := whileBusy(until, func() error {
		f, err := openInside(path, folder)
		if err != nil {
			return err
		}
		defer f.Close()
		n, err := io.ReadFull(f, head)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			head, err = head[:n], nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(filepath.Ext(path), ".db") {
		if h, ok := parsePxHeader(head); ok {
			return &TableInfo{Name: tableName(path), Format: "paradox", Rows: h.numRecords, Locked: h.encrypted, file: path}, nil
		}
	} else if h, ok := parseDBFHeader(head); ok {
		return &TableInfo{Name: tableName(path), Format: "dbf", Rows: h.numRecords, file: path}, nil
	}
	return nil, nil
}

func knownTable(path string) *TableInfo {
	for _, s := range getSources() {
		for _, t := range s.Tables {
			if t.file == path {
				known := t
				return &known
			}
		}
	}
	return nil
}

func scanFolders(roots []string) ([]*Source, []string) {
	byDir := map[string][]TableInfo{}
	newest := map[string]time.Time{}
	var missed []string
	until := time.Now().Add(lockPatience)
	for _, root := range roots {
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
		base := strings.Count(root, string(os.PathSeparator))
		folder, _ := realFolder(root)
		filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
			if err != nil {
				missed = append(missed, p)
				if fi != nil && fi.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if p == root && fi.Mode()&os.ModeSymlink != 0 {
				missed = append(missed, p)
				return nil
			}
			if fi.IsDir() {
				n := strings.ToLower(fi.Name())
				if p != root && (skipDirs[n] || strings.HasPrefix(n, ".")) {
					return filepath.SkipDir
				}
				if strings.Count(p, string(os.PathSeparator))-base > maxDepth {
					return filepath.SkipDir
				}
				return nil
			}
			if fi.Mode()&os.ModeSymlink != 0 || fi.Size() < 32 {
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".db", ".dbf":
			default:
				return nil
			}
			ti, err := sniffTable(p, folder, until)
			if err != nil {
				missed = append(missed, p)
				ti = knownTable(p)
			}
			if ti != nil {
				ti.size = fi.Size()
				d := cleanPath(filepath.Dir(p))
				byDir[d] = append(byDir[d], *ti)
				if fi.ModTime().After(newest[d]) {
					newest[d] = fi.ModTime()
				}
			}
			return nil
		})
	}
	var out []*Source
	for d, ts := range byDir {
		total := int64(0)
		for _, t := range ts {
			total += t.Rows
		}
		if total == 0 {
			continue
		}
		sort.Slice(ts, func(i, j int) bool { return ts[i].Rows > ts[j].Rows })
		h := sha1.Sum([]byte(strings.ToLower(d)))
		s := &Source{ID: hex.EncodeToString(h[:])[:8], Path: d, Tables: ts, Changed: newest[d].Format("2006-01-02")}
		if k := identify(ts); k != nil {
			s.Software, s.Hint = k.Name, k.Hint
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Software != "") != (out[j].Software != "") {
			return out[i].Software != ""
		}
		return out[i].Changed > out[j].Changed
	})
	return out, missed
}

var (
	rootsMu sync.Mutex
	roots   []string
)

func setRoots(paths []string) {
	rootsMu.Lock()
	roots = append([]string(nil), paths...)
	rootsMu.Unlock()
}

func scanRoots() []string {
	rootsMu.Lock()
	defer rootsMu.Unlock()
	return append([]string(nil), roots...)
}

func releasedFolder(path string) string {
	for _, r := range scanRoots() {
		if inside(path, r) {
			return r
		}
	}
	return ""
}

func allowedPath(p string) bool { return releasedFolder(p) != "" }

func realFolder(folder string) (string, error) {
	if folder == "" {
		return "", nil
	}
	if isLink(folder) {
		return "", problemLinked
	}
	real, err := folderPath(folder)
	if err != nil {
		return "", nil
	}
	return real, nil
}

func openInside(path, folder string) (*os.File, error) {
	f, err := openWithoutLinks(path)
	if err != nil {
		return nil, err
	}
	if real, err := filePath(f); folder != "" && err == nil && !inside(real, folder) {
		f.Close()
		return nil, problemLinked
	}
	return f, nil
}

func getSources() []*Source {
	sourcesMu.Lock()
	defer sourcesMu.Unlock()
	return sources
}

func findSource(id string) *Source {
	if getSources() == nil {
		Scan(scanRoots())
	}
	for _, s := range getSources() {
		if (s.ID == id || strings.EqualFold(s.Path, id)) && allowedPath(s.Path) {
			return s
		}
	}
	return nil
}

func (s *Source) tableFile(name string) string {
	for _, t := range s.Tables {
		if strings.EqualFold(t.Name, name) {
			return t.file
		}
	}
	return ""
}
