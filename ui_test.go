package main

import (
	"bytes"
	"encoding/json"
	"html"
	"io/ioutil"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fillProtocol() {
	record(Entry{Kind: "anmeldung", Text: "Angemeldet"})
	record(Entry{Kind: "ordner", Text: "Ordner freigegeben"})
	for i := 0; i < 30; i++ {
		record(Entry{Kind: "abfrage", Tool: "query", Table: "Kunden" + strconv.Itoa(i), Rows: i})
	}
	record(Entry{Kind: "abfrage", Tool: "search", Table: "Artikel", Error: "Tabelle gesperrt"})
}

func TestProtocolFilterSortsEntries(t *testing.T) {
	defer useAppDir(t)()
	fillProtocol()
	record(Entry{Kind: "abfrage", Tool: "search", Rows: 3, Error: "Tabelle ALT: die Datei ist beschädigt"})
	record(Entry{Kind: "einlesen", Text: "1 Datenbank in 2 Ordnern", Error: "Nicht lesbar: /daten"})
	cases := map[string]int{"": 35, "abfragen": 32, "fehler": 3, "einrichtung": 3, "unbekannt": 35}
	for filter, want := range cases {
		got, more := readProtocolPage(filter, 100)
		if len(got) != want || more {
			t.Errorf("Filter %q: %d Einträge, mehr=%v, erwartet %d", filter, len(got), more, want)
		}
	}
	errors, _ := readProtocolPage("fehler", 10)
	if errors[2].Error != "Tabelle gesperrt" {
		t.Errorf("Fehlerfilter liefert %+v", errors)
	}
}

func TestProtocolPageNewestFirstWithMore(t *testing.T) {
	defer useAppDir(t)()
	fillProtocol()
	page, more := readProtocolPage("abfragen", 25)
	if len(page) != 25 || !more {
		t.Fatalf("Seite: %d Einträge, mehr=%v", len(page), more)
	}
	if page[0].Table != "Artikel" || page[1].Table != "Kunden29" {
		t.Errorf("Neuester Eintrag zuerst erwartet, bekam %q und %q", page[0].Table, page[1].Table)
	}
	rest, more := readProtocolPage("abfragen", 31)
	if len(rest) != 31 || more {
		t.Errorf("Zweite Seite: %d Einträge, mehr=%v", len(rest), more)
	}
}

func callUI(u *uiServer, path string, body interface{}) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req.Host = strings.TrimPrefix(u.origin, "http://")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: u.cookieName(), Value: u.session})
	rec := httptest.NewRecorder()
	u.ServeHTTP(rec, req)
	return rec
}

func newVisitor(t *testing.T) *http.Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar}
}

func visit(t *testing.T, visitor *http.Client, address string) (string, *http.Response) {
	resp, err := visitor.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), resp
}

func mayAsk(t *testing.T, visitor *http.Client, origin string) bool {
	resp, err := visitor.Post(origin+"/api/ping", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func TestAddressOpensThePageExactlyOnce(t *testing.T) {
	u, srv := newUI(t)
	defer srv.Close()
	u.key, u.session = newToken(), ""
	address := srv.URL + "/?t=" + u.key
	first, second, stranger := newVisitor(t), newVisitor(t), newVisitor(t)
	visit(t, stranger, srv.URL+"/?t="+newToken())
	visit(t, stranger, srv.URL+"/?t=")
	page, resp := visit(t, first, address)
	if !strings.Contains(page, `id="setup"`) || resp.Request.URL.String() != srv.URL+"/" {
		t.Fatalf("die Seite steht unter %s", resp.Request.URL)
	}
	visit(t, second, address)
	if !mayAsk(t, first, srv.URL) || mayAsk(t, second, srv.URL) || mayAsk(t, stranger, srv.URL) {
		t.Error("nur wer die Adresse zuerst öffnet, darf die Seite benutzen")
	}
	if visit(t, first, address); !mayAsk(t, first, srv.URL) {
		t.Error("nach erneutem Öffnen im selben Browser ist die Seite abgelaufen")
	}
}

func TestKeyIsTradedForAStrictCookie(t *testing.T) {
	u, srv := newUI(t)
	defer srv.Close()
	key := newToken()
	u.key, u.session = key, ""
	req := httptest.NewRequest("GET", "/?t="+key, nil)
	req.Host = strings.TrimPrefix(srv.URL, "http://")
	rec := httptest.NewRecorder()
	u.ServeHTTP(rec, req)
	parts := strings.Split(rec.Header().Get("Set-Cookie"), "; ")
	if len(parts) != 4 || strings.Join(parts[1:], "; ") != "Path=/; HttpOnly; SameSite=Strict" {
		t.Fatalf("Cookie: %v", parts)
	}
	if value := strings.TrimPrefix(parts[0], u.cookieName()+"="); len(value) != 64 || value == key || u.key != "" {
		t.Errorf("Schlüssel nicht getauscht: %s", parts[0])
	}
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != srv.URL+"/" {
		t.Errorf("Weiterleitung %d nach %q", rec.Code, rec.Header().Get("Location"))
	}
	if other, second := newUI(t); other.cookieName() == u.cookieName() {
		second.Close()
		t.Error("zwei offene Einrichtungsseiten verdrängen sich")
	} else {
		second.Close()
	}
}

func TestOnlyOneOfManySimultaneousVisitorsGetsIn(t *testing.T) {
	u := &uiServer{key: newToken()}
	key, in := u.key, int32(0)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if u.redeem(key) != "" {
				atomic.AddInt32(&in, 1)
			}
		}()
	}
	wg.Wait()
	if in != 1 || u.redeem(key) != "" || u.redeem("") != "" {
		t.Fatalf("%d-mal eingelassen", in)
	}
}

func TestPageSaysHowToOpenItAgain(t *testing.T) {
	defer useAppDir(t)()
	u := &uiServer{session: newToken(), origin: "http://127.0.0.1:1234"}
	page := func() string {
		req := httptest.NewRequest("GET", "/", nil)
		req.Host = "127.0.0.1:1234"
		rec := httptest.NewRecorder()
		u.ServeHTTP(rec, req)
		return html.UnescapeString(rec.Body.String())
	}
	if hint := `data-reopen="mit der heruntergeladenen Datei"`; !strings.Contains(page(), hint) || u.state()["reopen"] != "mit der heruntergeladenen Datei" {
		t.Error("vor der Installation fehlt der Hinweis auf die heruntergeladene Datei")
	}
	writeFile(t, installedTarget(), []byte("programm"))
	hint := reopenInstalled()
	if !strings.Contains(page(), `data-reopen="`+hint+`"`) || u.state()["reopen"] != hint {
		t.Errorf("nach der Installation fehlt %q", hint)
	}
	if onWindows := runtime.GOOS == "windows"; strings.Contains(hint, "Symbol neben der Uhr") != onWindows || strings.Contains(hint, installedTarget()) == onWindows {
		t.Errorf("falscher Hinweis für %s: %s", runtime.GOOS, hint)
	}
	if strings.Contains(uiJS+uiHTML, "Symbol neben der Uhr") {
		t.Error("die Seite nennt das Symbol auf jedem System")
	}
}

func TestMissingAutostartCanBeSetUpFromThePage(t *testing.T) {
	defer useAppDir(t)()
	signedInConfig(t)
	calls := 0
	u := &uiServer{session: newToken(), origin: "http://127.0.0.1:1234", repair: func() error { calls++; return nil }}
	if rec := callUI(u, "/api/autostart", nil); rec.Code != http.StatusOK || calls != 1 || !strings.Contains(rec.Body.String(), `"autostart":{`) {
		t.Errorf("%d nach %d Aufrufen: %s", rec.Code, calls, rec.Body.String())
	}
	u.repair = func() error { return errf("kein Platz") }
	if rec := callUI(u, "/api/autostart", nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "ließ sich nicht einrichten: kein Platz") {
		t.Errorf("%d: %s", rec.Code, rec.Body.String())
	}
}

func TestInstallCommandNamesAProgramThatExists(t *testing.T) {
	defer useAppDir(t)()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if command := installCommand(); command != quoted(self)+" install" {
		t.Errorf("vor der Installation: %s", command)
	}
	writeFile(t, installedTarget(), []byte("programm"))
	if command := installCommand(); command != quoted(installedTarget())+" install" {
		t.Errorf("nach der Installation: %s", command)
	}
}

func TestQuitQuestionTellsWhetherTheConnectorComesBack(t *testing.T) {
	for _, a := range []autostart{{Text: "Der Connector startet, sobald Sie sich an Windows anmelden."}, noAutostart()} {
		if q := quitQuestion(a); !strings.Contains(q, a.Text) || !strings.HasSuffix(q, "\n\nConnector jetzt beenden?") {
			t.Errorf("%q", q)
		}
	}
}

func TestUILogActionFiltersAndPages(t *testing.T) {
	defer useAppDir(t)()
	fillProtocol()
	u := &uiServer{session: newToken(), origin: "http://127.0.0.1:1234"}
	rec := callUI(u, "/api/log", map[string]interface{}{"filter": "fehler"})
	var res struct {
		Entries []Entry `json:"entries"`
		More    bool    `json:"more"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("Antwort %d: %s", rec.Code, rec.Body.String())
	}
	if len(res.Entries) != 1 || res.More {
		t.Errorf("Fehlerfilter: %+v", res)
	}
	rec = callUI(u, "/api/log", map[string]interface{}{})
	json.Unmarshal(rec.Body.Bytes(), &res)
	if len(res.Entries) != 25 || !res.More {
		t.Errorf("Standardseite: %d Einträge, mehr=%v", len(res.Entries), res.More)
	}
}

func TestUIPageHasTabsAndKeepsTheSetupApart(t *testing.T) {
	u := &uiServer{session: newToken(), origin: "http://127.0.0.1:1234"}
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	u.ServeHTTP(rec, req)
	page := rec.Body.String()
	for _, want := range []string{`role="tablist"`, `id="tab-overview"`, `id="tab-folders"`, `id="tab-log"`, `id="log-filter"`, `id="more-log"`, `id="setup"`} {
		if !strings.Contains(page, want) {
			t.Errorf("Seite enthält %s nicht", want)
		}
	}
	if strings.Contains(page, "1. Mit Replado verbinden") {
		t.Error("Die alten nummerierten Schritte sind noch da")
	}
}

var unusableInOldBrowsers = map[string][]string{
	"HTML": {
		`</?(section|main|header|footer|nav|article|aside|figure|details|summary|dialog|template)\b`,
	},
	"CSS": {
		`display:\s*(inline-)?(flex|grid)`, `var\(--`,
	},
	"JavaScript": {
		`(^|[^.\w])JSON\.`, `\.textContent\b`, `\.(forEach|map|filter|reduce|some|every|indexOf|includes|find)\(`,
		`\.(trim|startsWith|endsWith|padStart|bind)\(`, `\.(classList|dataset|children|firstElementChild|innerText)\b`,
		`\.(querySelector|querySelectorAll|getElementsByClassName|closest|remove|append)\(`,
		`\b(Object\.(keys|assign|entries)|Array\.isArray|Date\.now)\(`, `\b(let|const|class|async|await)\s`, `=>`,
		`\b(fetch|Promise)\b`, `,\s*[}\]]`, `\.(delete|default|class|catch|new|return)\b`,
	},
}

func TestPageUsesOnlyWhatOldBrowsersKnow(t *testing.T) {
	parts := map[string]string{"HTML": uiHTML, "CSS": uiCSS, "JavaScript": uiJS}
	for part, patterns := range unusableInOldBrowsers {
		for _, pattern := range patterns {
			if found := regexp.MustCompile("(?m)" + pattern).FindStringIndex(parts[part]); found != nil {
				line := 1 + strings.Count(parts[part][:found[0]], "\n")
				t.Errorf("%s, Zeile %d: %q kennen Internet Explorer 7 und 8 nicht", part, line, strings.TrimSpace(parts[part][found[0]:found[1]]))
			}
		}
	}
}

func TestHiddenElementsAreShownByTheScript(t *testing.T) {
	for _, tag := range regexp.MustCompile(`<[^>]*class="(?:[^"]* )?gone"[^>]*>`).FindAllString(uiHTML, -1) {
		id := regexp.MustCompile(`id="([^"]+)"`).FindStringSubmatch(tag)
		if id == nil {
			t.Errorf("%s hat keine Kennung", tag)
			continue
		}
		if !strings.HasPrefix(id[1], "view-") && !strings.Contains(uiJS, "show($('"+id[1]+"'),") {
			t.Errorf("%s wird vom Skript nie eingeblendet", tag)
		}
	}
}

func TestDisconnectingAsksFirstAndNamesWhatIsLost(t *testing.T) {
	for _, want := range []string{`id="leave" class="card gone" role="group"`, "Die Kunden selbst bleiben", `id="leave-confirm"`, `id="leave-cancel"`} {
		if !strings.Contains(uiHTML, want) {
			t.Errorf("Seite enthält %s nicht", want)
		}
	}
	if strings.Contains(uiJS, "$('logout').onclick = function () { run('logout')") {
		t.Error("ein einzelner Klick trennt die Verbindung")
	}
}

func TestPageOffersANewLoginAndTheAutomaticStart(t *testing.T) {
	for _, want := range []string{`id="login-notice"`, `id="relogin"`, `id="cancel-login"`, `id="unreadable"`, `id="autostart-text"`, `id="autostart-steps"`} {
		if !strings.Contains(uiHTML, want) {
			t.Errorf("Seite enthält %s nicht", want)
		}
	}
	defer useAppDir(t)()
	signedInConfig(t, "/daten")
	writeStatus(func(st *Status) { st.Rejected, st.LastError = true, "abgelehnt" })
	rec := callUI(&uiServer{session: newToken(), origin: "http://127.0.0.1:1234"}, "/api/state", nil)
	var state struct {
		Connected bool      `json:"connected"`
		Autostart autostart `json:"autostart"`
		Status    Status    `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil || !state.Connected || !state.Status.Rejected || state.Autostart.Text == "" {
		t.Errorf("%+v %v", state, err)
	}
}

func TestFieldsAreOnlyFocusedOnceTheyAreDrawn(t *testing.T) {
	if found := strings.Count(uiJS, ".focus()"); found != 1 || !strings.Contains(uiJS, "try { $(id).focus(); } catch (e) {}") {
		t.Fatalf("Der Internet Explorer 7 bricht ab, wenn ein Feld den Fokus bekommt, bevor es zu sehen ist: %d direkte Aufrufe", found)
	}
}

func TestNothingIsHiddenInAWayInternetExplorerForgets(t *testing.T) {
	for part, text := range map[string]string{"HTML": uiHTML, "CSS": uiCSS, "JavaScript": uiJS} {
		if regexp.MustCompile(`\shidden[ >]|\[(hidden|aria-)|'hidden'`).MatchString(text) {
			t.Errorf("%s: Internet Explorer 7 zeichnet nicht neu, wenn sich nur ein Attribut ändert, deshalb gilt die Klasse gone", part)
		}
	}
}

func TestLoginAnswersWhereItIsSeen(t *testing.T) {
	for _, want := range []string{"if (message) window.scrollTo(0, 0);", "if (!('noValidate' in $('login'))) $('login').onkeypress = submitOnEnter;"} {
		if !strings.Contains(uiJS, want) {
			t.Errorf("Im Internet Explorer 7 bleibt die Anmeldung stumm, es fehlt: %s", want)
		}
	}
}

func TestRescanIsShownUntilItIsDone(t *testing.T) {
	asked := time.Date(2026, 12, 26, 23, 3, 0, 0, time.UTC)
	shared := &Config{RescanAt: asked.Unix(), Folders: []Folder{{Path: "/daten", Confirmed: true, Confirmation: confirmationText}}}
	at := func(d time.Duration) Status { return Status{ScannedAt: asked.Add(d).Format(time.RFC3339)} }
	for name, c := range map[string]struct {
		config *Config
		status Status
		after  time.Duration
		want   bool
	}{
		"alter Stand":          {shared, at(-time.Hour), 20 * time.Second, true},
		"noch nie gelesen":     {shared, Status{}, 20 * time.Second, true},
		"in derselben Sekunde": {shared, at(0), time.Second, false},
		"fertig":               {shared, at(5 * time.Second), 20 * time.Second, false},
		"Dienst antwortet nie": {shared, at(-time.Hour), rescanShown + time.Second, false},
		"kein Ordner":          {&Config{RescanAt: asked.Unix()}, Status{}, time.Second, false},
		"nie danach gefragt":   {&Config{Folders: shared.Folders}, Status{}, time.Second, false},
	} {
		if got := rescanning(c.config, c.status, asked.Add(c.after)); got != c.want {
			t.Errorf("%s: %v statt %v", name, got, c.want)
		}
	}
	if !strings.Contains(uiJS, "s.rescanning ? 'Wird neu eingelesen …'") {
		t.Error("Die Seite zeigt nicht an, dass noch eingelesen wird")
	}
}
