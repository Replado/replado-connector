package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"io/ioutil"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pollTimeout   = 75 * time.Second
	resultTimeout = 60 * time.Second
	fullRescan    = 6 * time.Hour
	soonRescan    = time.Minute
	idlePause     = 5 * time.Second
	maxPause      = 5 * time.Minute
	changeCheck   = 2 * time.Second
	logoutTimeout = 10 * time.Second
	signedOutCode = "connector_abgemeldet"
	maxResponse   = 4 << 20
	maxErrorText  = 900
)

type Status struct {
	LastContact string   `json:"last_contact,omitempty"`
	LastError   string   `json:"last_error,omitempty"`
	Rejected    bool     `json:"rejected,omitempty"`
	ScannedAt   string   `json:"scanned_at,omitempty"`
	Sources     int      `json:"sources"`
	Unreadable  []string `json:"unreadable,omitempty"`
	Version     string   `json:"version"`
}

var statusMu sync.Mutex

func statusPath() string { return filepath.Join(appDir(), "status.json") }

func writeStatus(change func(s *Status)) {
	statusMu.Lock()
	defer statusMu.Unlock()
	s := readStatusLocked()
	change(&s)
	s.Version = version
	b, _ := json.Marshal(s)
	os.MkdirAll(appDir(), 0700)
	ioutil.WriteFile(statusPath(), b, 0600)
}

func readStatus() Status {
	statusMu.Lock()
	defer statusMu.Unlock()
	return readStatusLocked()
}

func readStatusLocked() Status {
	var s Status
	if b, err := ioutil.ReadFile(statusPath()); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

var (
	validHost = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?\.)*[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$|^[0-9a-fA-F:.]+$`)
	validPort = regexp.MustCompile(`^[0-9]{1,5}$`)
)

func isPrivateHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	for _, cidr := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"} {
		_, block, _ := net.ParseCIDR(cidr)
		if block.Contains(ip) {
			return true
		}
	}
	return false
}

func normalizeServer(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errf("Bitte die Adresse Ihres Replado angeben.")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errf("Die Adresse %q ist ungültig.", raw)
	}
	if !validHost.MatchString(u.Hostname()) || (u.Port() != "" && !validPort.MatchString(u.Port())) {
		return "", errf("Die Adresse %q ist ungültig.", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errf("Bitte nur die Adresse angeben, ohne Zugangsdaten oder Zusätze.")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isPrivateHost(u.Hostname()) {
			return "", errf("Ohne Verschlüsselung (http) nur im eigenen Netz erlaubt. Bitte https verwenden.")
		}
	default:
		return "", errf("Die Adresse muss mit https:// beginnen.")
	}
	path := strings.TrimRight(u.Path, "/")
	path = strings.TrimSuffix(path, "/api")
	return u.Scheme + "://" + u.Host + path, nil
}

func certPool() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM([]byte(rootPEM))
	return pool
}

func httpClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     &tls.Config{RootCAs: certPool(), MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 20 * time.Second,
		MaxIdleConns:        2,
		IdleConnTimeout:     90 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func answeredWith(err error, status int, code string) bool {
	e, ok := err.(*apiError)
	return ok && e.status == status && e.code == code
}

const (
	maxStartRetries = 12
	maxStartWait    = 10 * time.Second
)

var (
	startWait = time.Sleep
	pause     = time.Sleep
)

func serverMessage(status int, body []byte) string {
	var r struct {
		Detail interface{} `json:"detail"`
	}
	if json.Unmarshal(body, &r) == nil {
		if s, ok := r.Detail.(string); ok && s != "" {
			return s
		}
	}
	return "Unter dieser Adresse antwortet kein Replado (Status " + strconv.Itoa(status) + "). Bitte die Adresse prüfen."
}

func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp.StatusCode != http.StatusServiceUnavailable {
		return 0, false
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After")))
	if err != nil || seconds < 1 {
		return 0, false
	}
	wait := time.Duration(seconds) * time.Second
	if wait > maxStartWait {
		wait = maxStartWait
	}
	return wait, true
}

func post(cl *http.Client, endpoint, secret string, body, out interface{}) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		status, wait, rb, err := send(cl, endpoint, secret, b)
		if err != nil {
			return err
		}
		if wait > 0 && attempt < maxStartRetries {
			startWait(wait)
			continue
		}
		if status == 204 {
			return nil
		}
		if status/100 != 2 {
			return &apiError{status: status, code: rb.code, msg: serverMessage(status, rb.body)}
		}
		if out != nil && len(rb.body) > 0 {
			if json.Unmarshal(rb.body, out) != nil {
				return errf("Unter dieser Adresse antwortet kein Replado. Bitte die Adresse prüfen.")
			}
		}
		return nil
	}
}

type reply struct {
	body []byte
	code string
}

func send(cl *http.Client, endpoint, secret string, b []byte) (int, time.Duration, reply, error) {
	req, err := http.NewRequest("POST", endpoint, bytes.NewReader(b))
	if err != nil {
		return 0, 0, reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", "de")
	req.Header.Set("User-Agent", "replado-connector/"+version+" ("+runtime.GOOS+")")
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, 0, reply{}, connectError(endpoint, err)
	}
	defer resp.Body.Close()
	rb, err := ioutil.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return 0, 0, reply{}, err
	}
	if len(rb) > maxResponse {
		return 0, 0, reply{}, errf("Die Antwort des Servers ist zu groß")
	}
	wait, _ := retryAfter(resp)
	return resp.StatusCode, wait, reply{body: rb, code: resp.Header.Get("X-Replado-Code")}, nil
}

func connectError(endpoint string, err error) error {
	host := endpoint
	if u, perr := url.Parse(endpoint); perr == nil && u.Host != "" {
		host = u.Hostname()
	}
	text := err.Error()
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return errf("%s antwortet nicht. Bitte prüfen, ob das Gerät mit Replado eingeschaltet und im Netz erreichbar ist.", host)
	}
	switch {
	case strings.Contains(text, "no such host"):
		return errf("Die Adresse %s wurde nicht gefunden. Bitte die Schreibweise prüfen.", host)
	case strings.Contains(text, "x509") || strings.Contains(text, "certificate"):
		return errf("Das Zertifikat von %s wird nicht anerkannt. Bitte die Adresse so eingeben, wie Sie Replado im Browser öffnen.", host)
	case strings.Contains(text, "refused"):
		return errf("Unter %s antwortet kein Replado. Bitte prüfen, ob Replado läuft und ob Adresse und Port stimmen.", host)
	case strings.HasSuffix(host, ".replado.cloud"):
		return errf("Ihr Replado unter %s ist gerade nicht erreichbar. Bitte prüfen, ob das Gerät, auf dem Replado läuft, eingeschaltet und mit dem Internet verbunden ist.", host)
	}
	return errf("Keine Verbindung zu %s. Bitte die Adresse und die Netzwerkverbindung prüfen.", host)
}

var errSecondFactor = errf("Bitte den Code aus Ihrer Authenticator-App eingeben.")

func login(cl *http.Client, server, email, password, code string) (*Config, error) {
	server, err := normalizeServer(server)
	if err != nil {
		return nil, err
	}
	old, err := readConfig()
	damaged := err == errDamagedConfig
	if err != nil && !damaged {
		return nil, err
	}
	host, _ := os.Hostname()
	var r struct {
		ConnectorID string  `json:"connector_id"`
		Secret      string  `json:"secret"`
		Known       []Known `json:"known"`
	}
	body := map[string]interface{}{
		"email": strings.TrimSpace(email), "password": password, "machine": host,
		"os": osVersion(), "arch": runtime.GOARCH, "version": version, "tools": toolDefs,
	}
	if strings.TrimSpace(code) != "" {
		body["code"] = strings.TrimSpace(code)
	}
	if old.ConnectorID != "" {
		body["previous_id"] = old.ConnectorID
	}
	err = post(cl, server+"/api/connector/v1/login", "", body, &r)
	if answeredWith(err, http.StatusUnauthorized, "zwei_faktor") {
		return nil, errSecondFactor
	}
	if err != nil {
		return nil, err
	}
	if r.Secret == "" {
		return nil, errf("Der Server hat keinen Zugang geliefert. Ist die Adresse richtig?")
	}
	if damaged {
		err = setConfigAside()
	}
	c := &Config{}
	if err == nil {
		c, err = updateConfig(func(c *Config) error {
			c.Server, c.Account, c.ConnectorID, c.Secret, c.Known, c.SignedOut = server, strings.TrimSpace(email), r.ConnectorID, r.Secret, r.Known, false
			return nil
		})
	}
	if err != nil {
		endSession(cl, server, r.Secret)
		return nil, err
	}
	writeStatus(func(st *Status) { st.LastContact, st.LastError, st.Rejected = "", "", false })
	if r.ConnectorID != old.ConnectorID {
		endSession(cl, old.Server, old.Secret)
	}
	record(Entry{Kind: "anmeldung", Text: "Angemeldet bei " + server + " als " + strings.TrimSpace(email)})
	return c, nil
}

func endSession(cl *http.Client, server, secret string) {
	if secret == "" {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		post(cl, server+"/api/connector/v1/logout", secret, map[string]string{}, nil)
	}()
	select {
	case <-done:
	case <-time.After(logoutTimeout):
	}
}

func logout(cl *http.Client) error {
	c := loadConfig()
	endSession(cl, c.Server, c.Secret)
	_, err := updateConfig(func(c *Config) error {
		c.Secret, c.ConnectorID, c.Account, c.SignedOut = "", "", "", false
		return nil
	})
	if err != nil {
		return err
	}
	record(Entry{Kind: "abmeldung", Text: "Abgemeldet"})
	return nil
}

type call struct {
	ID   string          `json:"id"`
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args"`
}

type pollAnswer struct {
	Calls  []call  `json:"calls"`
	Known  []Known `json:"known"`
	Rescan bool    `json:"rescan"`
	Update bool    `json:"update"`
}

type scanner struct {
	key      string
	rescanAt int64
	at       time.Time
	wait     time.Duration
	noted    Entry
	reported string
	access   string
}

func folderKey(paths []string) string { return strings.Join(paths, "\n") }

func (s *scanner) ensure(c *Config, force bool) {
	paths := c.confirmedPaths()
	key := folderKey(paths)
	asked := force || key != s.key || c.RescanAt != s.rescanAt
	wait := s.wait
	if atomic.LoadInt32(&tableGone) != 0 && wait > soonRescan {
		wait = soonRescan
	}
	if !asked && time.Since(s.at) < wait {
		return
	}
	setRoots(paths)
	s.key, s.rescanAt, s.at = key, c.RescanAt, time.Now()
	atomic.StoreInt32(&tableGone, 0)
	found := Scan(paths)
	missed := getUnreadable()
	s.wait = nextScan(s.wait, len(missed) > 0)
	writeStatus(func(st *Status) {
		st.ScannedAt = ""
		if len(paths) > 0 {
			st.ScannedAt = time.Now().Format(time.RFC3339)
		}
		st.Sources, st.Unreadable = len(found), missedByName(missed)
	})
	if len(paths) > 0 {
		s.note(asked, len(found), len(paths), missed)
	}
}

func nextScan(last time.Duration, missed bool) time.Duration {
	switch {
	case !missed || last > fullRescan/2 && last < fullRescan:
		return fullRescan
	case last == 0 || last == fullRescan:
		return soonRescan
	}
	return 2 * last
}

func (s *scanner) note(asked bool, sources, folders int, missed []string) {
	e := Entry{Kind: "einlesen", Text: plural(sources, "Datenbank", "Datenbanken") + " in " + plural(folders, "Ordner", "Ordnern")}
	if len(missed) > 0 {
		e.Error = "Nicht lesbar: " + strings.Join(missedByName(missed), ", ")
	}
	if !asked && e == s.noted {
		return
	}
	s.noted = e
	e.Ms = int64(time.Since(s.at) / time.Millisecond)
	record(e)
}

func pollBody(c *Config, s *scanner) map[string]interface{} {
	body := map[string]interface{}{"version": version, "os": osVersion()}
	folders := []Folder{}
	for _, f := range c.Folders {
		if f.Confirmed {
			folders = append(folders, f)
		}
	}
	report := struct {
		Sources []*Source `json:"sources"`
		Folders []Folder  `json:"folders"`
	}{getSources(), folders}
	if report.Sources == nil {
		report.Sources = []*Source{}
	}
	b, _ := json.Marshal(report)
	if string(b) != s.reported || c.Secret != s.access {
		body["sources"] = report.Sources
		body["folders"] = report.Folders
	}
	return body
}

func pollOnce(long, short *http.Client, c *Config, s *scanner) error {
	body := pollBody(c, s)
	var r pollAnswer
	err := post(long, c.Server+"/api/connector/v1/poll", c.Secret, body, &r)
	if err != nil {
		s.reported = ""
		return err
	}
	if _, sent := body["sources"]; sent {
		b, _ := json.Marshal(struct {
			Sources interface{} `json:"sources"`
			Folders interface{} `json:"folders"`
		}{body["sources"], body["folders"]})
		s.reported, s.access = string(b), c.Secret
	}
	writeStatus(func(st *Status) {
		st.LastContact = time.Now().Format(time.RFC3339)
		st.LastError, st.Rejected = "", false
	})
	if len(r.Known) > 0 {
		addKnown(r.Known)
		if _, err := updateConfig(func(cc *Config) error {
			cc.Known = r.Known
			return nil
		}); err != nil {
			log.Printf("Beschreibungen: %v", err)
		}
	}
	if r.Rescan {
		s.ensure(c, true)
		s.reported = ""
	}
	if r.Update {
		go checkForUpdateOnce()
	}
	var wg sync.WaitGroup
	for _, cl := range r.Calls {
		wg.Add(1)
		go func(cl call) {
			defer wg.Done()
			answer(short, c, cl)
		}(cl)
	}
	wg.Wait()
	return nil
}

func answer(cl *http.Client, c *Config, k call) {
	t := time.Now()
	var a struct {
		Source string `json:"source"`
		Table  string `json:"table"`
	}
	json.Unmarshal(k.Args, &a)
	out := map[string]interface{}{"id": k.ID}
	e := Entry{Kind: "abfrage", Tool: k.Tool, Source: a.Source, Table: a.Table}
	res, err := releasedCall(k, a.Source)
	if err == nil {
		out["result"], err = sendable(res)
	}
	if err != nil {
		e.Error = shortened(err.Error(), maxErrorText)
		out["error"] = e.Error
	} else {
		e.Rows, e.Error = rowsOf(res), problemsOf(res)
	}
	e.Ms = int64(time.Since(t) / time.Millisecond)
	record(e)
	for i := 0; i < 3; i++ {
		perr := post(cl, c.Server+"/api/connector/v1/result", c.Secret, out, nil)
		if perr == nil {
			return
		}
		log.Printf("Ergebnis %s: %v", k.ID, perr)
		time.Sleep(2 * time.Second)
	}
}

func releasedCall(k call, source string) (interface{}, error) {
	if !toolAllowed(k.Tool) {
		return nil, errf("Dieses Werkzeug ist über Replado nicht freigegeben")
	}
	if err := checkRelease(source); err != nil {
		return nil, err
	}
	res, err := safeCall(k.Tool, k.Args)
	if err != nil {
		return nil, err
	}
	return res, checkRelease(source)
}

func checkRelease(source string) error {
	c, err := readConfig()
	if err != nil {
		return err
	}
	setRoots(c.confirmedPaths())
	if findSource(source) == nil {
		return errf("Diese Datenbank ist auf dem Rechner nicht oder nicht mehr freigegeben")
	}
	return nil
}

func sendable(res interface{}) (json.RawMessage, error) {
	b, err := json.Marshal(res)
	if err != nil {
		log.Printf("Ergebnis: %v", err)
		return nil, errf("Das Ergebnis enthält Werte, die sich nicht übertragen lassen")
	}
	return b, nil
}

func problemsOf(res interface{}) string {
	m, _ := res.(map[string]interface{})
	problems, _ := m["errors"].(map[string]string)
	return shortened(problemList(problems), maxErrorText)
}

func shortened(text string, max int) string {
	r := []rune(text)
	if len(r) <= max {
		return text
	}
	return string(r[:max-1]) + "…"
}

func toolAllowed(name string) bool {
	switch name {
	case "describe_table", "query", "search":
		return true
	}
	return false
}

type service struct {
	long, short *http.Client
	scanner     *scanner
	failures    uint
}

func runServe() {
	c := loadConfig()
	addKnown(c.Known)
	loadKnownFile(appDir())
	log.Printf("Start %s auf %s", version, osVersion())
	s := &service{long: httpClient(pollTimeout), short: httpClient(resultTimeout), scanner: &scanner{}}
	for {
		c, wait := s.step()
		waitForChange(c, wait)
	}
}

func (s *service) step() (*Config, time.Duration) {
	c, err := readConfig()
	if err != nil {
		return c, s.failed(err, false)
	}
	s.scanner.ensure(c, false)
	if c.Secret == "" {
		return c, idlePause
	}
	err = pollOnce(s.long, s.short, c, s.scanner)
	if err == nil {
		s.failures = 0
		return c, 0
	}
	signedOut := answeredWith(err, http.StatusUnauthorized, signedOutCode)
	if signedOut {
		pause(changeCheck)
	}
	if now, unread := readConfig(); unread == nil && now.Secret != c.Secret {
		return now, 0
	}
	if signedOut {
		if err = endAccess(c); err == nil {
			return c, idlePause
		}
	}
	e, answered := err.(*apiError)
	return c, s.failed(err, answered && e.status == http.StatusUnauthorized)
}

func (s *service) failed(err error, rejected bool) time.Duration {
	log.Printf("Problem: %v", err)
	if rejected && !readStatus().Rejected {
		record(Entry{Kind: "anmeldung", Text: "Anmeldung abgelehnt", Error: err.Error()})
	}
	writeStatus(func(st *Status) { st.LastError, st.Rejected = err.Error(), rejected })
	wait := maxPause
	if s.failures < 6 {
		wait = idlePause << s.failures
	}
	s.failures++
	return wait
}

func endAccess(c *Config) error {
	log.Printf("Zugang ungültig, Connector wurde in Replado entfernt")
	_, err := updateConfig(func(cc *Config) error {
		if cc.Secret == c.Secret {
			cc.Secret, cc.ConnectorID, cc.SignedOut = "", "", true
		}
		return nil
	})
	if err != nil {
		return err
	}
	record(Entry{Kind: "abmeldung", Text: "Replado hat den Zugang beendet. Bitte neu anmelden."})
	writeStatus(func(st *Status) { st.LastError, st.Rejected = "", false })
	return nil
}

func waitForChange(c *Config, wait time.Duration) {
	for until := time.Now().Add(wait); time.Now().Before(until); {
		pause(changeCheck)
		if now, err := readConfig(); err == nil && !reflect.DeepEqual(now, c) {
			return
		}
	}
}

func safeCall(name string, args json.RawMessage) (res interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errf("interner Fehler beim Lesen: %v", r)
		}
	}()
	return callTool(name, args)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return itoa(n) + " " + many
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
