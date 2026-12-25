package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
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
	cases := map[string]int{"": 33, "abfragen": 30, "fehler": 1, "einrichtung": 2, "unbekannt": 33}
	for filter, want := range cases {
		got, more := readProtocolPage(filter, 100)
		if len(got) != want || more {
			t.Errorf("Filter %q: %d Einträge, mehr=%v, erwartet %d", filter, len(got), more, want)
		}
	}
	errors, _ := readProtocolPage("fehler", 10)
	if errors[0].Error != "Tabelle gesperrt" {
		t.Errorf("Fehlerfilter liefert %+v", errors[0])
	}
}

func TestProtocolPageNewestFirstWithMore(t *testing.T) {
	defer useAppDir(t)()
	fillProtocol()
	page, more := readProtocolPage("abfragen", 25)
	if len(page) != 25 || !more {
		t.Fatalf("Seite: %d Einträge, mehr=%v", len(page), more)
	}
	if page[0].Table != "Kunden29" {
		t.Errorf("Neuester Eintrag zuerst erwartet, bekam %q", page[0].Table)
	}
	rest, more := readProtocolPage("abfragen", 30)
	if len(rest) != 30 || more {
		t.Errorf("Zweite Seite: %d Einträge, mehr=%v", len(rest), more)
	}
}

func callUI(u *uiServer, path string, body interface{}) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req.Host = strings.TrimPrefix(u.origin, "http://")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Replado-Token", u.token)
	rec := httptest.NewRecorder()
	u.ServeHTTP(rec, req)
	return rec
}

func TestUILogActionFiltersAndPages(t *testing.T) {
	defer useAppDir(t)()
	fillProtocol()
	u := &uiServer{token: newToken(), origin: "http://127.0.0.1:1234"}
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
	u := &uiServer{token: newToken(), origin: "http://127.0.0.1:1234"}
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

func TestHiddenElementsAreAlsoHiddenByTheScript(t *testing.T) {
	for _, tag := range regexp.MustCompile(`<[^>]*\shidden>`).FindAllString(uiHTML, -1) {
		id := regexp.MustCompile(`id="([^"]+)"`).FindStringSubmatch(tag)
		if id == nil {
			t.Errorf("%s hat keine Kennung", tag)
			continue
		}
		if !strings.HasPrefix(id[1], "view-") && !strings.Contains(uiJS, "show($('"+id[1]+"'),") {
			t.Errorf("%s bleibt in Internet Explorer 7 und 8 sichtbar", tag)
		}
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
	rec := callUI(&uiServer{token: newToken(), origin: "http://127.0.0.1:1234"}, "/api/state", nil)
	var state struct {
		Connected bool      `json:"connected"`
		Autostart autostart `json:"autostart"`
		Status    Status    `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil || !state.Connected || !state.Status.Rejected || state.Autostart.Text == "" {
		t.Errorf("%+v %v", state, err)
	}
}
