package main

import (
	"encoding/json"
	"io/ioutil"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type replado struct {
	secret    string
	answer    func(w http.ResponseWriter) bool
	logouts   []string
	polls     int
	logins    int
	continues bool
	known     string
	previous  []string
}

func init() {
	pause = func(time.Duration) { time.Sleep(time.Millisecond) }
}

func (f *replado) start() *httptest.Server { return httptest.NewServer(f) }

func (f *replado) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	secret := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch r.URL.Path {
	case "/api/connector/v1/login":
		body := map[string]interface{}{"previous_id": "Feld fehlt"}
		json.NewDecoder(r.Body).Decode(&body)
		f.previous = append(f.previous, toStr(body["previous_id"]))
		f.logins++
		f.secret = "lc_" + itoa(f.logins)
		if !f.continues || f.known == "" || body["previous_id"] != f.known {
			f.known = itoa(f.logins)
		}
		json.NewEncoder(w).Encode(map[string]string{"connector_id": f.known, "secret": f.secret})
	case "/api/connector/v1/logout":
		f.logouts = append(f.logouts, secret)
		w.WriteHeader(204)
	case "/api/connector/v1/poll":
		f.polls++
		if f.answer != nil && f.answer(w) {
			return
		}
		if secret != f.secret {
			w.Header().Set("X-Replado-Code", "connector_abgemeldet")
			w.WriteHeader(401)
			w.Write([]byte(`{"detail":"Der Connector ist nicht oder nicht mehr angemeldet"}`))
			return
		}
		w.Write([]byte(`{"calls":[]}`))
	}
}

func proxyRefusal(w http.ResponseWriter) bool {
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(401)
	w.Write([]byte("<html><body>Anmeldung am Proxy erforderlich</body></html>"))
	return true
}

func signedInService(t *testing.T, srv *httptest.Server) *service {
	if _, err := login(srv.Client(), srv.URL, "admin@firma.de", "richtig", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := updateConfig(func(c *Config) error {
		c.Folders = []Folder{{Path: "/gibt/es/nicht", Confirmed: true, Confirmation: confirmationText}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return &service{long: srv.Client(), short: srv.Client(), scanner: &scanner{}}
}

func TestForeignRefusalKeepsTheAccess(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{answer: proxyRefusal}
	srv := fake.start()
	defer srv.Close()
	s := signedInService(t, srv)
	for i, want := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second} {
		if _, wait := s.step(); wait != want {
			t.Errorf("Versuch %d: nächster in %v statt %v", i, wait, want)
		}
	}
	c, err := readConfig()
	if err != nil || c.Secret != "lc_1" || c.ConnectorID == "" || c.SignedOut || len(c.Folders) != 1 {
		t.Fatalf("Zugang verworfen: %+v %v", c, err)
	}
	if st := readStatus(); !st.Rejected || !strings.Contains(st.LastError, "kein Replado") {
		t.Fatalf("Ablehnung nicht gemeldet: %+v", st)
	}
	refusals := 0
	for _, e := range readProtocol(-1) {
		if e.Kind == "abmeldung" {
			t.Errorf("Protokoll meldet eine Abmeldung: %+v", e)
		}
		if e.Text == "Anmeldung abgelehnt" {
			refusals++
		}
	}
	if refusals != 1 {
		t.Errorf("%d Einträge zur Ablehnung", refusals)
	}
	fake.answer = nil
	if _, wait := s.step(); wait != 0 {
		t.Errorf("nach der Störung wartet der Connector noch %v", wait)
	}
	if st := readStatus(); st.Rejected || st.LastError != "" || st.LastContact == "" {
		t.Errorf("nach der Störung: %+v", st)
	}
}

func TestSignOutByRepladoKeepsFoldersAndSaysSo(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{}
	srv := fake.start()
	defer srv.Close()
	s := signedInService(t, srv)
	fake.secret = "entfernt"
	s.step()
	c, err := readConfig()
	if err != nil || c.Secret != "" || c.ConnectorID != "" || !c.SignedOut || c.Account != "admin@firma.de" || c.Server != srv.URL || len(c.Folders) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	u := &uiServer{client: srv.Client()}
	if state := u.state(); state["connected"] != false || !strings.Contains(state["notice"].(string), "abgemeldet") || !strings.Contains(state["notice"].(string), "Ordner bleiben erhalten") {
		t.Errorf("Hinweis fehlt: %v", state["notice"])
	}
	polls := fake.polls
	if s.step(); fake.polls != polls {
		t.Error("ohne Zugang wurde weiter gefragt")
	}
	if _, err := u.handle("login", []byte(`{"server":"`+srv.URL+`","email":"admin@firma.de","password":"richtig"}`)); err != nil {
		t.Fatal(err)
	}
	if c, _ := readConfig(); c.Secret != "lc_2" || c.SignedOut || len(c.Folders) != 1 {
		t.Errorf("neue Anmeldung: %+v", c)
	}
	if state := u.state(); state["notice"] != "" || state["connected"] != true {
		t.Errorf("nach der neuen Anmeldung: %v", state["notice"])
	}
	if _, wait := s.step(); wait != 0 {
		t.Errorf("neuer Zugang wird nicht benutzt, Pause %v", wait)
	}
}

func TestNewLoginReplacesTheOldAccessOnlyWhenSaved(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{}
	srv := fake.start()
	defer srv.Close()
	signedInService(t, srv)
	unlock, err := lockPath(configPath()+".lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer impatient()()
	if _, err := login(srv.Client(), srv.URL, "admin@firma.de", "richtig", ""); err == nil {
		t.Fatal("nicht gespeicherte Anmeldung gilt als gelungen")
	}
	unlock()
	if c, _ := readConfig(); c.Secret != "lc_1" || len(fake.logouts) != 1 || fake.logouts[0] != "lc_2" {
		t.Fatalf("bisheriger Zugang %q, abgemeldet %v", c.Secret, fake.logouts)
	}
	if _, err := login(srv.Client(), srv.URL, "admin@firma.de", "richtig", ""); err != nil {
		t.Fatal(err)
	}
	if c, _ := readConfig(); c.Secret != "lc_3" || len(c.Folders) != 1 || len(fake.logouts) != 2 || fake.logouts[1] != "lc_1" {
		t.Fatalf("neuer Zugang %q, abgemeldet %v", c.Secret, fake.logouts)
	}
}

func TestPasswordIsNotPassedOn(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{}
	srv := fake.start()
	defer srv.Close()
	defer os.Unsetenv(passwordVariable)
	for _, args := range [][]string{{"login", "--server", srv.URL, "--email", "admin@firma.de", "--ohne-dienst"}, {"version"}} {
		os.Setenv(passwordVariable, "richtig")
		if err := runCommand(args, ioutil.Discard, strings.NewReader("")); err != nil {
			t.Fatal(err)
		}
		if _, there := os.LookupEnv(passwordVariable); there {
			t.Errorf("%s: das Passwort steht noch in der Umgebung und geht an den Hintergrunddienst", args[0])
		}
	}
	if fake.logins != 1 {
		t.Errorf("%d Anmeldungen", fake.logins)
	}
}

func TestNewLoginKeepsTheEntryInReplado(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{continues: true}
	srv := fake.start()
	defer srv.Close()
	s := signedInService(t, srv)
	if _, err := login(srv.Client(), srv.URL, "admin@firma.de", "richtig", ""); err != nil {
		t.Fatal(err)
	}
	if c, _ := readConfig(); c.Secret != "lc_2" || c.ConnectorID != "1" || len(c.Folders) != 1 {
		t.Fatalf("%+v", c)
	}
	if len(fake.logouts) != 0 {
		t.Fatalf("der weitergeführte Eintrag wurde abgemeldet: %v", fake.logouts)
	}
	fake.secret = "entfernt"
	s.step()
	if _, err := login(srv.Client(), srv.URL, "admin@firma.de", "richtig", ""); err != nil {
		t.Fatal(err)
	}
	if sent := strings.Join(fake.previous, ","); sent != ",1," {
		t.Fatalf("bisherige Einträge gemeldet: %q", sent)
	}
	if c, _ := readConfig(); c.ConnectorID != "3" || len(fake.logouts) != 0 {
		t.Fatalf("%+v, abgemeldet %v", c, fake.logouts)
	}
}

func TestNewLoginDuringARequestLeavesNoFalseAlarm(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{}
	srv := fake.start()
	defer srv.Close()
	s := signedInService(t, srv)
	writeStatus(func(st *Status) { st.LastError, st.Rejected = "abgelehnt", true })
	for _, code := range []string{"", "connector_abgemeldet"} {
		fake.answer = func(w http.ResponseWriter) bool {
			if _, err := login(srv.Client(), srv.URL, "admin@firma.de", "richtig", ""); err != nil {
				t.Error(err)
			}
			w.Header().Set("X-Replado-Code", code)
			w.WriteHeader(401)
			return true
		}
		if _, wait := s.step(); wait != 0 {
			t.Errorf("Kopfzeile %q: neuer Zugang erst nach %v", code, wait)
		}
		if st := readStatus(); st.Rejected || st.LastError != "" {
			t.Errorf("Kopfzeile %q: %+v", code, st)
		}
		if c, err := readConfig(); err != nil || c.Secret != fake.secret || c.SignedOut {
			t.Errorf("Kopfzeile %q: %+v %v", code, c, err)
		}
	}
	for _, e := range readProtocol(-1) {
		if e.Kind == "abmeldung" || e.Text == "Anmeldung abgelehnt" {
			t.Errorf("falscher Eintrag: %+v", e)
		}
	}
}

func TestNewAccessGetsFoldersAndDatabasesAgain(t *testing.T) {
	defer useAppDir(t)()
	allowed, _ := sampleData(t)
	fake := &fakeReplado{secret: "lc_eins"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	c := &Config{Server: srv.URL, Secret: "lc_eins"}
	if err := addFolder(c, allowed, true); err != nil {
		t.Fatal(err)
	}
	s := &scanner{}
	s.ensure(c, false)
	for _, secret := range []string{"lc_eins", "lc_eins", "lc_zwei"} {
		fake.secret, c.Secret = secret, secret
		if err := pollOnce(srv.Client(), srv.Client(), c, s); err != nil {
			t.Fatal(err)
		}
	}
	var sent []bool
	for _, poll := range fake.polls {
		sent = append(sent, poll["sources"] != nil && poll["folders"] != nil)
	}
	if !reflect.DeepEqual(sent, []bool{true, false, true}) {
		t.Fatalf("Ordner und Datenbanken gemeldet: %v", sent)
	}
}

func TestLoginStillBeingSavedLeavesNoFalseAlarm(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{}
	srv := fake.start()
	defer srv.Close()
	s := signedInService(t, srv)
	fake.secret = "lc_neu"
	old := pause
	defer func() { pause = old }()
	pause = func(time.Duration) {
		updateConfig(func(c *Config) error { c.Secret = "lc_neu"; return nil })
	}
	if c, wait := s.step(); wait != 0 || c.Secret != "lc_neu" {
		t.Errorf("neuer Zugang erst nach %v: %+v", wait, c)
	}
	if c, _ := readConfig(); c.Secret != "lc_neu" || c.SignedOut || c.ConnectorID == "" {
		t.Errorf("%+v", c)
	}
	for _, e := range readProtocol(-1) {
		if e.Kind == "abmeldung" {
			t.Errorf("falscher Eintrag: %+v", e)
		}
	}
}

func TestUnreadableSettingsDoNotReachReplado(t *testing.T) {
	defer useAppDir(t)()
	fake := &replado{}
	srv := fake.start()
	defer srv.Close()
	s := signedInService(t, srv)
	s.step()
	polls := fake.polls
	if err := os.Rename(configPath(), configPath()+".weg"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(configPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if _, wait := s.step(); wait == 0 || fake.polls != polls {
		t.Errorf("Pause %v, %d weitere Anfragen", wait, fake.polls-polls)
	}
	if st := readStatus(); !strings.Contains(st.LastError, "lassen sich gerade nicht lesen") || st.Rejected {
		t.Errorf("%+v", st)
	}
	if err := os.Remove(configPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(configPath()+".weg", configPath()); err != nil {
		t.Fatal(err)
	}
	if _, wait := s.step(); wait != 0 || fake.polls != polls+1 {
		t.Errorf("danach: Pause %v, %d Anfragen", wait, fake.polls-polls)
	}
}

func TestPauseEndsWhenTheSettingsChange(t *testing.T) {
	defer useAppDir(t)()
	signedInConfig(t)
	c, _ := readConfig()
	old := pause
	defer func() { pause = old }()
	checks := 0
	pause = func(time.Duration) {
		checks++
		if checks == 3 {
			updateConfig(func(c *Config) error { c.Secret = "neu"; return nil })
		}
	}
	start := time.Now()
	waitForChange(c, time.Minute)
	if checks != 3 || time.Since(start) > 10*time.Second {
		t.Fatalf("%d Prüfungen in %v", checks, time.Since(start))
	}
}

func releasedSource(t *testing.T, dir string) string {
	c, err := updateConfig(func(c *Config) error { return addFolder(c, dir, true) })
	if err != nil {
		t.Fatal(err)
	}
	(&scanner{}).ensure(c, false)
	if len(getSources()) != 1 {
		t.Fatalf("%d Datenbanken in %s", len(getSources()), dir)
	}
	return getSources()[0].ID
}

type sentResult struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

func answered(t *testing.T, tool, args string) sentResult {
	var sent []sentResult
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var one sentResult
		json.NewDecoder(r.Body).Decode(&one)
		sent = append(sent, one)
		w.WriteHeader(204)
	}))
	defer srv.Close()
	answer(srv.Client(), &Config{Server: srv.URL, Secret: "s"}, call{ID: "1", Tool: tool, Args: json.RawMessage(args)})
	if len(sent) != 1 || sent[0].ID != "1" {
		t.Fatalf("%d Antworten: %+v", len(sent), sent)
	}
	return sent[0]
}

func TestLongProblemsStillReachReplado(t *testing.T) {
	defer useAppDir(t)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, dir+"/KUNDEN.DBF", customers("Hans Meier").encode())
	source := releasedSource(t, dir)
	sent := answered(t, "query", `{"source":"`+source+`","table":"`+strings.Repeat("ü", 3000)+`"}`)
	if n := len([]rune(sent.Error)); n != maxErrorText || !strings.HasPrefix(sent.Error, "Tabelle ") {
		t.Fatalf("Meldung mit %d Zeichen", n)
	}
}

func TestUnsendableValuesBecomeAMessage(t *testing.T) {
	if _, err := sendable(map[string]interface{}{"rows": math.Inf(1)}); err == nil {
		t.Error("ein nicht übertragbares Ergebnis gilt als gesendet")
	}
	if b, err := sendable(map[string]interface{}{"rows": 1.5}); err != nil || string(b) != `{"rows":1.5}` {
		t.Errorf("%s %v", b, err)
	}
}

func TestRemovedFolderIsNoLongerRead(t *testing.T) {
	defer useAppDir(t)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, dir+"/KUNDEN.DBF", customers("Hans Meier").encode())
	source := releasedSource(t, dir)
	args := `{"source":"` + source + `","text":"Meier"}`
	if sent := answered(t, "search", args); !strings.Contains(string(sent.Result), "Hans Meier") {
		t.Fatalf("freigegeben: %+v", sent)
	}
	remove := func() {
		if _, err := updateConfig(func(c *Config) error { removeFolder(c, dir); return nil }); err != nil {
			t.Error(err)
		}
	}
	defer withoutCache()()
	removed := false
	readAt = func(f *os.File, p []byte, off int64) (int, error) {
		if !removed {
			removed = true
			remove()
		}
		return f.ReadAt(p, off)
	}
	defer func() { readAt = (*os.File).ReadAt }()
	tableCache.expire(filepath.Join(dir, "KUNDEN.DBF"), tableCache.lastID)
	if sent := answered(t, "search", args); !removed || sent.Error == "" || sent.Result != nil {
		t.Errorf("während des Lesens entfernt (%v): %+v", removed, sent)
	}
	if sent := answered(t, "search", args); !strings.Contains(sent.Error, "nicht mehr freigegeben") || sent.Result != nil {
		t.Errorf("vorher entfernt: %+v", sent)
	}
	for _, e := range readProtocol(2) {
		if e.Rows != 0 || e.Error == "" {
			t.Errorf("Protokoll: %+v", e)
		}
	}
	if err := os.Remove(configPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(configPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if sent := answered(t, "search", args); !strings.Contains(sent.Error, "lassen sich gerade nicht lesen") || sent.Result != nil {
		t.Errorf("ohne lesbare Einstellungen: %+v", sent)
	}
}

func TestPartlyReadSearchIsNotedInTheProtocol(t *testing.T) {
	defer useAppDir(t)()
	dir := tempDir(t)
	defer os.RemoveAll(dir)
	writeFile(t, dir+"/KUNDEN.DBF", customers("Hans Meier").encode())
	writeFile(t, dir+"/DEFEKT.DBF", halfOf(customers("x", "y", "z")))
	answered(t, "search", `{"source":"`+releasedSource(t, dir)+`","text":"Meier"}`)
	if e := readProtocol(1)[0]; e.Rows != 1 || !strings.HasPrefix(e.Error, "Tabelle DEFEKT: nur ") {
		t.Fatalf("%+v", e)
	}
}
