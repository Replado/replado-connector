# Replado Connector

Ein kleines Programm für Windows, macOS und Linux. Es macht Daten alter Software, die nur auf einem PC im
Unternehmen läuft (zum Beispiel eine Warenwirtschaft wie Topfakt), für die KI von
[Replado](https://replado.com) abfragbar. Die Datenbank wird dabei nie hochgeladen. Der Connector beantwortet nur
einzelne Fragen und liest dabei nur.

## Grundsätze

- **Nur lesen.** Der Connector öffnet Dateien nur zum Lesen und ändert nichts.
- **Nur freigegebene Ordner.** Er durchsucht nicht den ganzen Rechner, sondern nur die Ordner, die ein
  Administrator ausgewählt hat. Ganze Laufwerke, Benutzer- und Systemordner und Ordner, die sie enthalten, lassen sich
  nicht freigeben, eine Freigabe auf einem anderen Rechner wie `\\Server\Topfakt` schon. Verknüpfungen in einem
  freigegebenen Ordner folgt der Connector nicht. Eine entfernte Freigabe gilt schon für die nächste Antwort nicht mehr.
- **Bestätigung je Ordner.** Vor der Freigabe zeigt der Connector, was er im Ordner gefunden hat. Der
  Administrator bestätigt mit einem Haken, dass die Lizenz der Software das Auslesen durch ein anderes Programm
  erlaubt. Text, Zeitpunkt und Person speichert Replado.
- **Verbindung nur nach außen.** Der Connector baut die Verbindung selbst auf (HTTPS, Long-Polling). Am PC
  oder in der Firewall muss nichts geöffnet werden.
- **Kontrolle.** Ein Protokoll zeigt jede Abfrage mit Tabelle und Zeilenzahl, aber ohne Inhalte. In Replado
  kann ein Administrator jede Datenbank sperren, das Einlesen neu anstoßen oder den PC entfernen.

## Einrichtung

**Wohin?** Auf den Rechner, auf dem die Daten der Software liegen, und am besten auf einen, der immer läuft:
einen Server, ein NAS mit Linux oder den Büro-PC mit dem Datenordner. Ist der Connector aus, wartet Replado mit der
Frage und holt sie automatisch nach, sobald er wieder läuft. Auf den einzelnen Arbeitsplätzen wird er nicht gebraucht.

1. Die passende Datei aus den [Releases](../../releases/latest) laden:

   | Datei | System |
   |---|---|
   | `Replado-Connector.exe` | Windows 7, 8, 8.1, 10, 11 |
   | `Replado-Connector-Vista.exe` | Windows Vista |
   | `Replado-Connector-macOS.zip` | macOS 10.13 und neuer, Intel und Apple-Chip |
   | `replado-connector-linux-amd64.tar.gz`, `…-arm64.tar.gz` | Linux ab Kernel 3.2 |

   `SHA256SUMS.txt` enthält die Prüfsummen.
2. Starten. Im Browser öffnet sich die Einrichtung. Sie ist nur auf diesem PC erreichbar (`127.0.0.1`, zufälliger
   Port). Der Schlüssel in der Adresse gilt genau einmal und wird gegen ein Cookie getauscht, das nur dieser Browser hat.
   Unter Linux weist die Seite außerdem andere Benutzer desselben Rechners ab.
3. Mit der Adresse des eigenen Replado, E-Mail und Passwort anmelden. Das geht nur als Administrator. Ist die
   Zwei-Faktor-Anmeldung aktiv, fragt der Connector nach dem Code.
4. Den Datenordner der Software wählen, auf **Prüfen** klicken, die Lizenz bestätigen und den Ordner freigeben.

Nach der Anmeldung richtet sich der Connector als Hintergrunddienst des Benutzers ein, ohne Administratorrechte:

| System | Ort | Er startet |
|---|---|---|
| Windows | `%LOCALAPPDATA%\Replado` | bei der Anmeldung an Windows (`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`) |
| macOS | `~/Library/Application Support/Replado` | bei der Anmeldung am Mac (LaunchAgent `com.replado.connector`) |
| Linux mit Bildschirm | `~/.config/replado-connector` | bei der Anmeldung (systemd-Benutzerdienst, sonst XDG-Autostart) |
| Linux ohne Bildschirm | `~/.config/replado-connector` | mit dem Rechner, auch ohne Anmeldung (systemd mit `enable-linger`, sonst cron `@reboot`) |

Ob und wann er startet, steht auf der Einrichtungsseite unter „Automatischer Start“ und in `replado-connector status`.
Fehlt der Eintrag oder ist er abgeschaltet, sagt der Connector das und richtet ihn auf Knopfdruck neu ein.
Öffnet jemand später noch einmal eine ältere heruntergeladene Datei (ab 0.6.0), bleibt die neuere installierte Fassung.

Unter Windows zeigt ein Symbol neben der Uhr, ob der Connector mit Replado verbunden ist (farbig) oder nicht (grau).
Ein Klick öffnet die Einrichtung, ein Rechtsklick zeigt den Zustand und „Connector beenden“. Die Einrichtung ist außerdem
im Startmenü unter „Replado Connector“ zu finden. Unter macOS und Linux öffnet sie sich im Terminal mit dem installierten
Programm (Ort siehe Tabelle). Den fertigen Befehl zeigt die Einrichtungsseite nach der Anmeldung.

### Ohne Bildschirm (Linux-Server)

```
replado-connector login --server https://replado.firma.de --email admin@firma.de
replado-connector folder-add /srv/warenwirtschaft/daten            # zeigt Fund und Bestätigungstext
replado-connector folder-add /srv/warenwirtschaft/daten --lizenz-bestaetigt
replado-connector status
replado-connector log
```

Das Passwort kommt aus der Eingabe oder aus `REPLADO_PASSWORD`. Der Connector gibt es nicht an andere Programme oder den
Hintergrunddienst weiter. `replado-connector` ohne Angabe öffnet die Einrichtung im Browser, ein unbekannter Befehl zeigt
alle Befehle.

Die Befehle bitte ohne `sudo` mit dem Benutzer ausführen, unter dem der Connector läuft. Ein Aufruf als root schadet
nicht: Einstellungen, Protokoll und Programm gehören danach weiter dem Besitzer des Ordners.

Der Connector läuft danach auch, wenn niemand angemeldet ist, und startet mit dem Rechner. Dafür schaltet er
`loginctl enable-linger` für den eigenen Benutzer ein. Erlaubt der Rechner das nicht ohne Administrator, sagt der
Connector es und nennt den Befehl, der noch fehlt. Ohne systemd trägt er sich mit `@reboot` in cron ein; vorhandene
Einträge bleiben, wie sie sind. `uninstall` entfernt den Eintrag wieder. Den Dauerbetrieb des Benutzers schaltet
`loginctl disable-linger` aus, falls ihn kein anderes Programm braucht. Wurde der Connector vor Version 0.6.0
eingerichtet, genügt einmal `~/.config/replado-connector/replado-connector install`.

### Ohne Anmeldung (Windows-Server)

Unter Windows startet der Connector erst, wenn sich der Benutzer anmeldet. Auf einem Server, an dem sich selten jemand
anmeldet, übernimmt die Windows-Aufgabenplanung den Start:

1. Den Connector wie oben einrichten, mit dem Benutzerkonto, unter dem er laufen soll.
2. In Windows die **Aufgabenplanung** öffnen und rechts auf **Aufgabe erstellen** klicken.
3. Allgemein: Name „Replado Connector“ eintragen und **Unabhängig von der Benutzeranmeldung ausführen** wählen. Das
   Benutzerkonto bleibt, wie es ist.
4. Trigger: **Neu** und dann **Beim Start** wählen.
5. Aktionen: **Neu**, als Programm `replado-connector.exe` aus `%LOCALAPPDATA%\Replado` mit vollem Pfad und als Argument
   `serve` eintragen. Die Einrichtungsseite zeigt den fertigen Pfad.
6. Einstellungen: den Haken entfernen, der die Aufgabe nach 3 Tagen beendet.
7. Mit OK speichern und das Windows-Kennwort eingeben.

Meldet sich später jemand an, bleibt es bei dem einen Connector, ein zweiter beendet sich sofort. Das Symbol neben der
Uhr fehlt dann, die Einrichtung öffnet sich weiter über das Startmenü. Liegen die Daten auf einem anderen Rechner, den
Ordner als `\\Server\Freigabe` freigeben. Verbundene Netzlaufwerke wie `Z:` gibt es ohne Anmeldung nicht. Wer `Z:\` selbst
auswählt, gibt deshalb die Freigabe dahinter frei. Wer den Connector später entfernt, löscht zuerst diese Aufgabe.

## Formate

- Paradox (`.DB`) ab Version 3.0: Topfakt und viele Programme mit der Borland Database Engine. Alle Feldtypen außer
  Bildern und anderen Binärdaten. Von Memo-Feldern nur der Anfang, der in der Tabelle selbst steht. Passwortgeschützte
  Tabellen werden erkannt, aber nicht gelesen.
- dBase III bis V, FoxPro, Clipper (`.DBF`), auch lange Textfelder aus Clipper, noch ohne Memo-Dateien.

Der Connector liest Satz für Satz und lädt große Tabellen nie ganz in den Speicher. Bis zu 64 MB kleinerer Tabellen
hält er zwei Minuten bereit, damit mehrere Fragen hintereinander schnell gehen.

Die alte Software hat Vorrang: Eine Datei ist nur offen, solange er liest, meist weniger als eine Zehntelsekunde am Stück.
Danach bleibt sie ebenso lange zu, bei knapper Zeit ein Viertel davon. So kommt ein Programm an die Reihe, das eine
Tabelle zum Reorganisieren allein öffnen will.

Eine Antwort dauert höchstens 25 Sekunden. Kleine Tabellen liest eine Suche zuerst, damit sie den Kunden auch dann findet,
wenn eine große Tabelle auf einem langsamen Netzlaufwerk nicht in diese Zeit passt. Bei einer sortierten Abfrage, etwa
nach dem neuesten Beleg, kommt eine Meldung statt eines halben Ergebnisses. Am schnellsten ist der Connector auf dem
Rechner, auf dem die Daten liegen.

Passt die Satzlänge einer Tabelle nicht zu ihren Feldern, liest er sie nicht, statt falsche Werte zu liefern. Ist eine
Tabelle beschädigt oder gesperrt, nennt er sie mit Namen und sucht in den übrigen weiter. Hat die alte Software eine
Hilfstabelle gelöscht, fehlt nichts, und er liest den Ordner nach etwa einer Minute neu ein. Ist ein ganzer Ordner gerade
nicht erreichbar, versucht er es nach einer Minute wieder, danach in größeren Abständen.

## Werkzeuge für die KI

`describe_table`, `query` (Filter `eq`, `ne`, `contains`, `gt`, `gte`, `lt`, `lte`, Sortierung, Limit) und
`search` (Volltext). Replado prüft jeden Aufruf vorher: Die Quelle muss in einem freigegebenen Ordner liegen und
darf nicht gesperrt sein, die Tabelle muss es geben, das Limit ist höchstens 50 Zeilen. Der Connector prüft
dasselbe noch einmal.

Konnte er eine Tabelle nicht oder nicht ganz lesen, steht sie im Ergebnis unter `errors` (Tabelle und Grund). Findet
eine Suche nach einem Wort nichts und war dabei nicht alles lesbar, antwortet er mit einem Fehler. Bei mehreren Wörtern
kommt ein leeres Ergebnis mit `errors`, weil Replado dann von selbst jedes Wort einzeln sucht. Eine Abfrage mit `order_by`
antwortet nur, wenn er die Tabelle ganz lesen konnte.

## Protokoll zwischen Connector und Replado

Alle Anfragen gehen vom Connector aus, `POST` mit JSON, nach der Anmeldung mit `Authorization: Bearer <zugang>`.
Replado speichert den Zugang nur als Hash.

| Pfad | Anfrage | Antwort |
|---|---|---|
| `/api/connector/v1/login` | `email`, `password`, `code?`, `previous_id`, `machine`, `os`, `arch`, `version`, `tools` | `connector_id`, `secret`, `known` |
| `/api/connector/v1/poll` | `version`, `os`, `sources?`, `folders?` | nach höchstens 25 s: `calls`, `rescan?`, `known?` |
| `/api/connector/v1/result` | `id`, `result` oder `error` | 204 |
| `/api/connector/v1/update` | `version`, `target` | `allowed` |
| `/api/connector/v1/logout` | | 204 |

`sources` und `folders` kommen nur mit, wenn sich etwas geändert hat. `known` enthält Beschreibungen bekannter Software,
damit die KI die Tabellen versteht.

Meldet sich derselbe Rechner neu an, schickt er seine bisherige `connector_id` als `previous_id` mit. Replado führt den
Eintrag dann weiter, der alte Zugang gilt sofort nicht mehr. Feste Kundenzuordnungen, gesperrte Datenbanken und der
Schalter für Updates bleiben so erhalten. Kennt er noch keine, schickt er `previous_id` leer mit und bekommt einen eigenen
Eintrag, auch wenn ein anderer Rechner genauso heißt. Nur wenn das Feld fehlt (Connector vor 0.6.0), erkennt Replado den
Rechner am Namen. Eine ältere Replado-Version legt bei jeder Anmeldung einen neuen Eintrag an. Den bisherigen meldet der
Connector dann ab.

401 mit der Kopfzeile `X-Replado-Code: connector_abgemeldet` heißt: Der Connector wurde in Replado entfernt. Nur dann
verwirft er seinen Zugang. Jedes andere 401, etwa von einem Proxy, gilt als vorübergehende Störung: Er behält den
Zugang, versucht es weiter und bietet auf der Einrichtungsseite **Neu anmelden** an. Die freigegebenen Ordner bleiben
in beiden Fällen erhalten.

Die Einstellungen stehen in `connector.json` neben dem Programm. Der Connector ersetzt die Datei immer als Ganzes und
erst, wenn die neue auf der Festplatte steht. Lässt sie sich nicht lesen, speichert er nichts. Ist sie beschädigt, nimmt
er die vollständige Fassung, die ein unterbrochenes Speichern als `connector.json.neu` hinterlassen hat. Gibt es keine,
bittet er um eine neue Anmeldung. Die beschädigte Datei hebt er als `connector.json.defekt` auf.

## Updates

Der installierte Connector sucht drei Minuten nach dem Start und danach alle sechs Stunden nach einer neuen Version:

1. Er lädt `update.json` und `update.json.sig` aus dem neuesten Release auf GitHub. Weiterleitungen sind nur zu
   `github.com` und `*.githubusercontent.com` erlaubt.
2. Er prüft die Signatur (ECDSA P-256 mit SHA-256) gegen den öffentlichen Schlüssel in `updater.go`. Ohne gültige
   Signatur passiert nichts. Den privaten Schlüssel hat nur der Herausgeber.
3. Ist die Version neuer, fragt er Replado (`/api/connector/v1/update`). Der Admin kann automatische Updates je PC
   unter Datenquellen abschalten. Replado vermerkt jedes Update im Audit-Log.
4. Er lädt die passende Datei, vergleicht ihre SHA-256-Prüfsumme mit `update.json`, schreibt sie vollständig auf die
   Festplatte, startet sie probeweise mit `version` und tauscht sie erst dann aus. Die vorige Version bleibt als `.alt`
   liegen.
5. Er startet neu und vermerkt das Update in seinem Protokoll.

## Entwicklung

Der Code nutzt nur die Standardbibliothek und läuft mit Go 1.10 (für Vista) bis zur aktuellen Version.
Funktionen neuer als Go 1.10 bitte nicht verwenden.

| Paket | gebaut mit | Grund |
|---|---|---|
| Windows Vista | Go 1.10 | letzte Fassung für Vista |
| Windows 7 bis 11, macOS | Go 1.20 | letzte Fassung für Windows 7 und 8 und für macOS 10.13 |
| Linux | aktuelles Go | bekommt weiter Sicherheitsupdates, mit allen Schutzgrenzen dieser Fassung (`godebug.go`) |

Die genauen Fassungen stehen oben im `Makefile` und in `.github/workflows/tests.yml`. GitHub prüft damit jeden Push und
zusätzlich unter Windows.

```
make test        # go vet und Tests mit Race-Prüfung
make test-alt    # dieselben Tests in Docker mit allen Go-Fassungen, aus denen die Pakete entstehen
make all         # Tests und alle Pakete nach dist/
make release     # test-alt und all, dazu update.json und Signatur (Schlüssel in ~/.replado/connector-update-key.pem)
```

`make release` bricht ab, solange nicht alles committet ist. Es prüft, baut und signiert in einem frischen Klon des
letzten Commits und kopiert erst das fertige Ergebnis nach `dist/`. Was sich währenddessen im Ordner ändert, kommt nicht
mit hinein. `make sign` allein signiert nichts.

Zu einem Release gehören alle Dateien aus `dist/`, auch `update.json` und `update.json.sig`.

Zum Ausprobieren ohne Replado:

```
go build -o rc . && ./rc scan /pfad/zu/daten
./rc call query '{"source":"<id>","table":"Kunden","limit":3}' --path /pfad/zu/daten
./rc mcp /pfad/zu/daten
```

## Lizenz

MIT, siehe [LICENSE](LICENSE).
