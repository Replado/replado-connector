package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"io/ioutil"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	uiIdleTimeout = 10 * time.Minute
	maxUIBody     = 64 * 1024
	maxDirEntries = 500
)

type uiServer struct {
	key      string
	session  string
	origin   string
	mu       sync.Mutex
	lastPing time.Time
	client   *http.Client
	install  func() error
	repair   func() error
}

func newToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func sameSecret(given, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(given), []byte(want)) == 1
}

func (u *uiServer) redeem(key string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !sameSecret(key, u.key) {
		return ""
	}
	u.key, u.session = "", newToken()
	return u.session
}

func (u *uiServer) cookieName() string {
	return "replado-" + u.origin[strings.LastIndex(u.origin, ":")+1:]
}

func (u *uiServer) signedIn(r *http.Request) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	cookie, err := r.Cookie(u.cookieName())
	return err == nil && sameSecret(cookie.Value, u.session)
}

func (u *uiServer) enter(w http.ResponseWriter, key string) {
	if session := u.redeem(key); session != "" {
		w.Header().Set("Set-Cookie", u.cookieName()+"="+session+"; Path=/; HttpOnly; SameSite=Strict")
	}
	w.Header().Set("Location", u.origin+"/")
	w.WriteHeader(http.StatusFound)
}

func (u *uiServer) touch() {
	u.mu.Lock()
	u.lastPing = time.Now()
	u.mu.Unlock()
}

func (u *uiServer) idle() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return time.Since(u.lastPing) > uiIdleTimeout
}

func securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-UA-Compatible", "IE=edge")
}

func (u *uiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w)
	if r.Host != strings.TrimPrefix(u.origin, "http://") {
		http.Error(w, "Falscher Host", http.StatusForbidden)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && o != u.origin {
		http.Error(w, "Falscher Ursprung", http.StatusForbidden)
		return
	}
	if fromOtherUser(r.RemoteAddr, r.Host) {
		http.Error(w, "Diese Seite gehört einem anderen Benutzer dieses Rechners. Bitte öffnen Sie den Replado Connector mit Ihrem eigenen Benutzer.", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/":
		if key := r.URL.Query().Get("t"); key != "" {
			u.enter(w, key)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, strings.Replace(uiHTML, "REOPEN", html.EscapeString(reopenHint()), 1))
		return
	case "/app.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		io.WriteString(w, uiJS)
		return
	case "/favicon.ico":
		w.WriteHeader(http.StatusNoContent)
		return
	case "/app.css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		io.WriteString(w, uiCSS)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	if !u.signedIn(r) {
		http.Error(w, "Nicht berechtigt", http.StatusUnauthorized)
		return
	}
	if r.Method != "POST" {
		http.Error(w, "Nur POST", http.StatusMethodNotAllowed)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "Nur JSON", http.StatusUnsupportedMediaType)
		return
	}
	u.touch()
	body, err := ioutil.ReadAll(io.LimitReader(r.Body, maxUIBody+1))
	if err != nil || len(body) > maxUIBody {
		http.Error(w, "Anfrage zu groß", http.StatusRequestEntityTooLarge)
		return
	}
	res, err := u.handle(strings.TrimPrefix(r.URL.Path, "/api/"), body)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(res)
}

type uiRequest struct {
	Server    string `json:"server"`
	Email     string `json:"email"`
	Password  string `json:"password"`
	Code      string `json:"code"`
	Path      string `json:"path"`
	Confirmed bool   `json:"confirmed"`
	Filter    string `json:"filter"`
	Limit     int    `json:"limit"`
}

func (u *uiServer) handle(action string, body []byte) (interface{}, error) {
	var req uiRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return nil, errf("Ungültige Anfrage")
		}
	}
	switch action {
	case "ping":
		return map[string]bool{"ok": true}, nil
	case "state":
		if _, err := readConfig(); err != nil && err != errDamagedConfig {
			return nil, err
		}
		return u.state(), nil
	case "login":
		if _, err := login(u.client, req.Server, req.Email, req.Password, req.Code); err != nil {
			if err == errSecondFactor {
				return map[string]interface{}{"second_factor": true, "message": err.Error()}, nil
			}
			return nil, err
		}
		if u.install != nil {
			if err := u.install(); err != nil {
				return nil, errf("Angemeldet, aber der Hintergrunddienst ließ sich nicht einrichten: %v", err)
			}
		}
		return u.state(), nil
	case "logout":
		if err := logout(u.client); err != nil {
			return nil, err
		}
		return u.state(), nil
	case "dirs":
		return listDirs(req.Path)
	case "preview":
		clean, err := validateFolder(req.Path)
		if err != nil {
			return nil, err
		}
		found := previewScan(clean)
		return map[string]interface{}{"path": clean, "sources": found, "confirmation": confirmationText}, nil
	case "add-folder":
		_, err := updateConfig(func(c *Config) error { return addFolder(c, req.Path, req.Confirmed) })
		if err != nil {
			return nil, err
		}
		record(Entry{Kind: "ordner", Text: "Ordner freigegeben, Lizenz bestätigt: " + cleanPath(req.Path)})
		return u.state(), nil
	case "remove-folder":
		_, err := updateConfig(func(c *Config) error {
			if !removeFolder(c, req.Path) {
				return errf("Diesen Ordner gibt es nicht in der Liste.")
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		record(Entry{Kind: "ordner", Text: "Freigabe entfernt: " + req.Path})
		return u.state(), nil
	case "rescan":
		if _, err := updateConfig(func(c *Config) error {
			c.RescanAt = time.Now().Unix()
			return nil
		}); err != nil {
			return nil, err
		}
		return u.state(), nil
	case "autostart":
		if err := u.repair(); err != nil {
			return nil, errf("Der automatische Start ließ sich nicht einrichten: %v", err)
		}
		return u.state(), nil
	case "log":
		limit := req.Limit
		if limit <= 0 || limit > 1000 {
			limit = 25
		}
		entries, more := readProtocolPage(req.Filter, limit)
		return map[string]interface{}{"entries": entries, "more": more}, nil
	}
	return nil, errf("Unbekannte Aktion")
}

func signInNotice(c *Config, err error) string {
	if err != nil {
		return err.Error()
	}
	if c.SignedOut {
		return "Replado hat diesen Rechner abgemeldet. Bitte melden Sie sich neu an. Ihre freigegebenen Ordner bleiben erhalten."
	}
	return ""
}

func (u *uiServer) state() map[string]interface{} {
	c, err := readConfig()
	folders := c.Folders
	if folders == nil {
		folders = []Folder{}
	}
	st := readStatus()
	running := version
	if newerVersion(st.Version, version) {
		running = st.Version
	}
	return map[string]interface{}{
		"version":      running,
		"outdated":     running != version,
		"downloaded":   !installedHere(),
		"installed":    fileExists(installedTarget()),
		"os":           osVersion(),
		"server":       c.Server,
		"account":      c.Account,
		"connected":    c.Secret != "",
		"notice":       signInNotice(c, err),
		"autostart":    autostartState(),
		"reopen":       reopenHint(),
		"folders":      folders,
		"status":       st,
		"rescanning":   rescanning(c, st, time.Now()),
		"confirmation": confirmationText,
	}
}

func rescanning(c *Config, st Status, now time.Time) bool {
	asked := time.Unix(c.RescanAt, 0)
	if len(c.confirmedPaths()) == 0 || now.Sub(asked) > rescanShown {
		return false
	}
	scanned, err := time.Parse(time.RFC3339, st.ScannedAt)
	return err != nil || scanned.Before(asked)
}

func reopenHint() string {
	if !fileExists(installedTarget()) {
		return "mit der heruntergeladenen Datei"
	}
	return reopenInstalled()
}

func previewScan(path string) []*Source {
	found := scanOnly([]string{path})
	if found == nil {
		found = []*Source{}
	}
	return found
}

type dirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func linksToFolder(fi os.FileInfo, path string) bool {
	if fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	return err == nil || err == io.EOF
}

func listDirs(p string) (interface{}, error) {
	if strings.TrimSpace(p) == "" {
		var out []dirEntry
		for _, r := range browseRoots() {
			if st, err := os.Stat(r); err == nil && st.IsDir() {
				out = append(out, dirEntry{Name: r, Path: r})
			}
		}
		return map[string]interface{}{"path": "", "parent": "", "dirs": out}, nil
	}
	clean := cleanPath(p)
	infos, err := ioutil.ReadDir(clean)
	if err != nil {
		return nil, errf("Der Ordner lässt sich nicht öffnen.")
	}
	out := []dirEntry{}
	for _, fi := range infos {
		path := filepath.Join(clean, fi.Name())
		if strings.HasPrefix(fi.Name(), ".") || !fi.IsDir() && !linksToFolder(fi, path) {
			continue
		}
		out = append(out, dirEntry{Name: fi.Name(), Path: path})
		if len(out) >= maxDirEntries {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	parent := filepath.Dir(clean)
	if parent == clean {
		parent = ""
	}
	return map[string]interface{}{"path": clean, "parent": parent, "dirs": out}, nil
}

func refreshService(c *Config, install func() error) error {
	if install == nil || c == nil || c.Secret == "" {
		return nil
	}
	return install()
}

func runUI(open bool, install func() error) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	u := &uiServer{key: newToken(), origin: "http://" + ln.Addr().String(), client: httpClient(60 * time.Second), install: install, repair: enableAutostart}
	if err := refreshService(loadConfig(), install); err != nil {
		fmt.Println("Hintergrunddienst: " + err.Error())
	}
	u.touch()
	srv := &http.Server{Handler: u, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 90 * time.Second}
	address := u.origin + "/?t=" + u.key
	go func() {
		for range time.Tick(30 * time.Second) {
			if u.idle() {
				srv.Close()
				return
			}
		}
	}()
	if open {
		go func() {
			if err := openBrowser(address); err != nil {
				showMessage("Replado Connector", "Bitte diese Adresse im Browser öffnen:\n\n"+address)
			}
		}()
	}
	fmt.Println("Einstellungen: " + address)
	err = srv.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
