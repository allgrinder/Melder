# Melder

Meldungen über eine Admin-Webseite veröffentlichen und sofort per Push als
Windows-Benachrichtigung anzeigen. Kein Polling: Clients halten eine
Server-Sent-Events-Verbindung offen und werden bei neuen Meldungen sofort
benachrichtigt.

```
server/   Go-Server (Docker): SSE-Endpunkt, SQLite, Admin-Webseite
client/   Go-Client für Windows 10/11 (Tray, Benachrichtigungen, Autostart)
```

## Server

### Funktionsweise

- **SQLite ist der Speicher**, der Stream nur die Benachrichtigung. Jede
  Meldung erhält eine fortlaufende ID, die zugleich die SSE-Event-ID ist.
- `GET /events` mit `Authorization: Bearer <client-token>` öffnet den Stream.
  Ein Client, der mit `Last-Event-ID` neu verbindet, bekommt alle verpassten
  Meldungen nachgeliefert (höchstens `MELDER_REPLAY_MAX`, die neuesten),
  danach ein `ready`-Event. Ein Client **ohne** `Last-Event-ID` bekommt keine
  Historie, aber über `ready` den aktuellen Stand.
- Heartbeat `: ping` alle 30 s. Jeder Schreibvorgang hat eine Frist von 10 s;
  schlägt er fehl, wird die Verbindung sofort entfernt.
- Pro Verbindung gibt es eine Warteschlange mit 16 Plätzen. Das Verteilen
  wartet nie: Ist eine Warteschlange voll, wird dieser Client getrennt und
  holt beim Neuverbinden per `Last-Event-ID` nach.
- Wird ein Token gesperrt, werden seine offenen Verbindungen sofort getrennt.

#### Stream-Format

```
retry: 5000

id: 41
event: message
data: {"id":41,"title":"…","body":"…","priority":"high","created_at":"2026-12-11T10:49:31Z"}

id: 41
event: ready
data: {"last_id":41,"replayed":1}

: ping
```

`priority` ist `low`, `normal` oder `high`. Clients speichern die `id` jedes
Events und senden sie beim Neuverbinden als `Last-Event-ID`.

#### Antwortcodes von `/events`

| Code | Bedeutung |
|------|-----------|
| 200  | Stream offen |
| 400  | `Last-Event-ID` ist keine Zahl |
| 401  | Token fehlt, ist unbekannt oder gesperrt |
| 429  | zu viele Neuverbindungen für dieses Token bzw. zu viele Fehlanmeldungen von dieser IP (`Retry-After` beachten) |
| 503  | maximale Verbindungszahl erreicht (`Retry-After: 30`) |

### Docker-Image

Das Image wird bei jedem Push von GitHub Actions gebaut und veröffentlicht
(amd64 und arm64):

```
ghcr.io/allgrinder/melder-server:latest
```

Schnellstart ohne Compose:

```bash
docker run -d --name melder --restart unless-stopped -p 8080:8080 -v melder-data:/data -e MELDER_ADMIN_PASSWORD='MeinSicheresPasswort' -e TZ=Europe/Berlin ghcr.io/allgrinder/melder-server:latest
```

Der Container startet als root, übergibt `/data` an `PUID:PGID`
(Standard `65532:65532`) und gibt die root-Rechte **vor** allem anderen
dauerhaft ab; `PUID=0` wird abgelehnt.

### Inbetriebnahme mit Docker Compose

```bash
cd server
cp .env.example .env
```

In `.env` entweder ein Passwort setzen (`MELDER_ADMIN_PASSWORD=…`, wird beim
Start gehasht) oder – besser – einen bcrypt-Hash:

```bash
docker run --rm -i ghcr.io/allgrinder/melder-server:latest hash-password <<< 'MeinSicheresPasswort'
```

Den Hash **in einfachen Anführungszeichen** eintragen, sonst interpretiert
Compose die `$`-Zeichen:

```
MELDER_ADMIN_PASSWORD_HASH='$2a$12$…'
```

Starten (zieht das fertige Image; `docker compose build` baut stattdessen
lokal):

```bash
docker compose up -d
```

Die Admin-Webseite ist danach unter `http://127.0.0.1:8080/` erreichbar.
Dort unter **Clients** ein Token pro Rechner anlegen. Das Token wird nur
einmal angezeigt; in der Datenbank liegt nur sein SHA-256-Hash.

Die Datenbank liegt im Volume `melder_melder-data` (`/data/melder.db`).
Sicherung im laufenden Betrieb, z. B.:

```bash
docker run --rm -v melder_melder-data:/data -v "$PWD":/backup alpine sh -c 'apk add -q sqlite && sqlite3 /data/melder.db ".backup /backup/melder-backup.db"'
```

### Unraid

Das Template liegt in [`unraid/melder.xml`](unraid/melder.xml).

**Variante A – Template-Repository (empfohlen, bekommt Updates des Templates):**
*Docker* → unten *Template repositories* → diese Zeile ergänzen und
*Save* klicken:

```
https://github.com/allgrinder/Melder
```

Danach *Add Container* → Template **Melder** auswählen.

**Variante B – Datei kopieren:** im Unraid-Terminal

```bash
curl -fsSL -o /boot/config/plugins/dockerMan/templates-user/my-Melder.xml https://raw.githubusercontent.com/allgrinder/Melder/HEAD/unraid/melder.xml
```

und dann *Docker* → *Add Container* → Template **Melder**.

Im Formular mindestens **Admin-Passwort** setzen (oder unter *Show more
settings* einen Hash). Daten landen in `/mnt/user/appdata/melder` und gehören
`99:100` (nobody:users). Die WebUI öffnet direkt `/admin/`. Für Zugriff von
außen einen Reverse-Proxy mit TLS davorschalten (z. B. Nginx Proxy Manager
oder SWAG) und dort für `/events` die Einstellungen aus „Betrieb hinter
Nginx“ übernehmen; in Nginx Proxy Manager unter *Advanced*:

```nginx
location /events {
    proxy_pass http://IP-DES-UNRAID:8080;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_set_header X-Real-IP $remote_addr;
    proxy_buffering off;
    proxy_read_timeout 1h;
}
```

und im Template *Header mit echter Client-IP* = `X-Real-IP`.

Hinweis: Das Image hat keine Shell; die *Console* im Unraid-Menü funktioniert
deshalb nicht (nicht nötig).

### Konfiguration (Umgebungsvariablen)

| Variable | Standard | Bedeutung |
|----------|----------|-----------|
| `MELDER_ADMIN_PASSWORD_HASH` | – | bcrypt-Hash des Admin-Passworts; alternativ `MELDER_ADMIN_PASSWORD_HASH_FILE` (z. B. Docker-Secret). Hat Vorrang. |
| `MELDER_ADMIN_PASSWORD` | – | Klartext-Passwort (mind. 8 Zeichen), wird beim Start gehasht. Eines von beiden ist Pflicht. |
| `PUID` / `PGID` | `65532` | Benutzer/Gruppe, unter dem der Server läuft und dem `/data` gehört (Unraid: `99`/`100`) |
| `MELDER_ADMIN_USER` | `admin` | Admin-Benutzername |
| `MELDER_ADDR` | `:8080` | Listen-Adresse |
| `MELDER_DB_PATH` | `/data/melder.db` | SQLite-Datei |
| `MELDER_MAX_CONNECTIONS` | `1000` | max. gleichzeitige Stream-Verbindungen |
| `MELDER_MAX_MESSAGE_BYTES` | `4096` | max. Größe von Titel + Text (Titel zusätzlich max. 200 Zeichen) |
| `MELDER_QUEUE_SIZE` | `16` | Warteschlange pro Verbindung |
| `MELDER_HEARTBEAT` | `30s` | Abstand der `: ping`-Kommentare |
| `MELDER_WRITE_TIMEOUT` | `10s` | Frist pro Schreibvorgang |
| `MELDER_REPLAY_MAX` | `200` | max. nachgelieferte Meldungen pro Verbindung |
| `MELDER_RECONNECT_BURST` / `_INTERVAL` | `5` / `10s` | Neuverbindungen pro Token: 5 sofort, danach eine je 10 s |
| `MELDER_AUTHFAIL_BURST` / `_INTERVAL` | `10` / `30s` | Fehlanmeldungen (Admin und Stream) pro IP |
| `MELDER_TRUSTED_PROXY_HEADER` | – | z. B. `X-Real-IP`: Client-IP aus diesem Header lesen (nur hinter eigenem Proxy setzen!) |
| `MELDER_SESSION_TTL` | `12h` | Gültigkeit der Admin-Sitzung |
| `MELDER_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `TZ` | `Europe/Berlin` (Compose) | Zeitzone für Anzeige und Logs |

### Betrieb hinter Nginx

SSE braucht ungepufferte, langlebige Verbindungen. Der Server sendet zwar
`X-Accel-Buffering: no`, trotzdem sollte der `/events`-Block explizit so
konfiguriert sein:

```nginx
server {
    listen 443 ssl;
    http2 on;
    server_name melder.example.org;
    # ssl_certificate … / ssl_certificate_key …

    location = /events {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;

        proxy_buffering off;          # Events sofort weiterreichen
        proxy_cache off;
        proxy_read_timeout 1h;        # deutlich > Heartbeat (30 s)
        proxy_send_timeout 1h;
    }

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        client_max_body_size 64k;
    }
}
```

Dazu in `.env`: `MELDER_TRUSTED_PROXY_HEADER=X-Real-IP`. Das Admin-Cookie
wird automatisch als `Secure` gesetzt, wenn `X-Forwarded-Proto: https`
ankommt. Der Server sollte von außen **nur** über Nginx erreichbar sein (die
Compose-Datei veröffentlicht den Port deshalb nur auf `127.0.0.1`).

### Automatische Builds (GitHub Actions)

- `.github/workflows/server-image.yml`: Tests, dann Image nach
  `ghcr.io/allgrinder/melder-server` (`latest` vom Standard-Branch,
  `1.2.3`/`1.2` bei Tags `v1.2.3`, außerdem `sha-…`).
- `.github/workflows/client.yml`: Tests, dann `melder.exe` als Artefakt am
  Workflow-Lauf; bei Tags `v*` zusätzlich als GitHub-Release.

### Entwicklung und Tests

```bash
cd server
go test -race ./...
```

```bash
MELDER_DB_PATH=./dev.db MELDER_ADMIN_PASSWORD_HASH="$(go run ./cmd/melder-server hash-password <<< 'entwicklung')" go run ./cmd/melder-server
```

Die Tests decken unter anderem ab: Broadcast an alle Clients in
Reihenfolge, nicht blockierendes Verteilen, Trennen bei voller
Warteschlange und anschließendes Nachholen, Trennen beim Sperren, Entfernen
abgerissener Verbindungen, Last-Event-ID-Nachlieferung (inkl. Obergrenze und
lückenloser, duplikatfreier Übergabe zum Live-Betrieb), Heartbeat, alle
Grenzen (401/429/503) sowie einen End-to-End-Durchlauf durch die
Admin-Webseite.

## Client (Windows 10/11)

Ein kleines Hintergrundprogramm (`melder.exe`, ca. 6–7 MB, keine
Installation von Laufzeitumgebungen nötig) ohne Konsolenfenster:

- **Tray-Icon** mit Status per Farbe: grün = verbunden, orange = verbinde …,
  grau = getrennt, rot = Token ungültig/gesperrt bzw. nicht eingerichtet.
- **Menü** (Rechts- oder Linksklick): Status, *Letzte Meldungen* (die 10
  neuesten, Klick zeigt den vollständigen Text), *Autostart* an/aus,
  *Neu verbinden* (lädt auch die Konfiguration neu), *Konfiguration öffnen*,
  *Logdatei öffnen*, *Beenden*.
- **Benachrichtigungen** über die Windows-Infobereich-API; Windows 10/11 zeigt
  sie als normale Benachrichtigung an (inkl. Info-Center). Priorität *hoch*
  mit Warnsymbol, *niedrig* ohne Ton. Klick auf die Benachrichtigung zeigt den
  ganzen Text. Werden nach einer Pause mehr als 3 Meldungen nachgeliefert,
  erscheint eine Sammelmeldung statt einer Flut.
- **Verbindung**: hält eine SSE-Verbindung offen (kein Polling). Bei Abbruch
  neuer Versuch nach 1 s, 2 s, 4 s … bis 5 min, jeweils mit Zufallsanteil;
  `Retry-After` des Servers wird beachtet, bei gesperrtem Token wird nur alle
  10 min erneut versucht. **Watchdog**: 90 s ohne Daten (auch ohne Heartbeat)
  = Verbindung tot, neu verbinden.
- **Standby/Ruhezustand**: Nach dem Aufwachen wird sofort neu verbunden
  (Windows-Meldung `WM_POWERBROADCAST` und zusätzlich Erkennung von
  Zeitsprüngen, die auch bei „Modern Standby“ greift).
- **Last-Event-ID** wird in der `config.json` gespeichert; verpasste Meldungen
  holt der Client beim Verbinden nach.
- **Nur eine Instanz** pro Benutzer (Named Mutex).
- **Logdatei** `%APPDATA%\Meldungen\melder.log`, max. 1 MB (plus `melder.log.1`).

### Installation

Aus dem Build-Ergebnis (`dist/`) `melder.exe`, `install.cmd` und
`uninstall.cmd` auf den Rechner kopieren (z. B. Netzlaufwerk oder USB-Stick)
und als normaler Benutzer ausführen – Adminrechte sind nicht nötig:

```bat
install.cmd 192.168.1.50 mld_DasTokenAusDerAdminSeite
```

Als Server-Adresse genügt die IP (oder der Name) des Servers: `192.168.1.50`
wird zu `http://192.168.1.50:8080`, `192.168.1.50:9000` zu
`http://192.168.1.50:9000`. Mit Reverse-Proxy und TLS die volle Adresse
angeben, z. B. `https://melder.example.org`. Im LAN ohne TLS wird das Token
unverschlüsselt übertragen – für den Zugriff über das Internet immer HTTPS
verwenden.

Das Skript kopiert die EXE nach `%LOCALAPPDATA%\Programs\Melder`, trägt
Server und Token ein, richtet den Autostart ein und startet den Client. Ein
erneuter Aufruf (auch ohne Parameter) aktualisiert die EXE.

Entfernen: `uninstall.cmd` (Konfiguration bleibt erhalten) bzw.
`uninstall.cmd /all`.

> **SmartScreen:** Die EXE ist nicht signiert. Beim ersten Start aus einem
> Download zeigt Windows ggf. „Der Computer wurde durch Windows geschützt“ →
> *Weitere Informationen* → *Trotzdem ausführen*. Für den Einsatz in einer
> Firma empfiehlt sich eine Code-Signatur.
>
> **Tray-Symbol** liegt anfangs evtl. im Überlaufbereich (Pfeil `^`) und kann
> per Drag & Drop in die Taskleiste gezogen werden. Erscheinen keine
> Benachrichtigungen, unter *Einstellungen → System → Benachrichtigungen*
> prüfen, ob sie für „Melder“ bzw. „melder.exe“ und generell erlaubt sind
> (auch „Nicht stören“/Fokus-Assistent).

### Kommandozeile

| Aufruf | Wirkung |
|--------|---------|
| `melder.exe` | Client starten (Tray) |
| `melder.exe --server ADRESSE --token TOKEN` | Konfiguration eintragen (Adresse z. B. `192.168.1.50` oder `https://melder.example.org`) |
| `melder.exe --install` | Autostart einrichten (`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, Wert `Melder`) |
| `melder.exe --uninstall` | Autostart entfernen |
| `melder.exe --version` | Version anzeigen |

Die Optionen lassen sich kombinieren und geben ihr Ergebnis im aufrufenden
`cmd`-Fenster aus. Autostart lässt sich außerdem im Tray-Menü umschalten.

### Konfiguration `%APPDATA%\Meldungen\config.json`

```json
{
  "server_url": "https://melder.example.org",
  "token": "mld_…",
  "proxy": "http://proxy.firma.local:8080",
  "last_event_id": 41,
  "recent": [ … ]
}
```

`server_url` und `token` sind Pflicht (`server_url` darf eine bloße IP wie
`192.168.1.50` sein, dann gelten `http://` und Port `8080`), `proxy` ist optional (sonst werden
`HTTPS_PROXY`/`HTTP_PROXY` beachtet). `last_event_id` und `recent` pflegt der
Client selbst. Fehlt die Datei beim ersten Start, legt der Client eine
Vorlage an und öffnet sie im Editor; nach dem Speichern im Tray-Menü
*Neu verbinden* wählen.

### Bauen

Unter Linux/macOS (Cross-Compile, nur Go nötig):

```bash
cd client
./build.sh
```

Ergebnis in `client/dist/`: `melder.exe` (x64), `melder-arm64.exe`,
`install.cmd`, `uninstall.cmd`, `SHA256SUMS`. Die Version kommt aus
`git describe` oder aus `VERSION=1.0.0 ./build.sh`. Ist
[go-winres](https://github.com/tc-hib/go-winres) installiert, bettet das
Skript zusätzlich Programmsymbol und Versionsinfo in die EXE ein (optional).

Unter Windows mit installiertem Go: `build.cmd` (erzeugt `dist\melder.exe`).

Kernoptionen des Builds: `CGO_ENABLED=0 GOOS=windows go build -ldflags "-H=windowsgui"`.

### Tests

```bash
cd client
go test -race ./...
```

Getestet werden u. a. das SSE-Parsing, Live-Empfang, gesammelte
Nachlieferung, Last-Event-ID (auch: abgebrochene Nachlieferung erhöht die ID
nicht), Watchdog, Heartbeat, wachsende Wartezeiten, `Retry-After`, Verhalten
bei gesperrtem Token, sofortiges Neuverbinden, Erkennung des Ruhezustands,
Konfiguration und Logrotation. Unter Linux/macOS startet `go run ./cmd/melder`
denselben Client ohne Tray mit Ausgabe auf der Konsole – praktisch für Tests
gegen einen Server.
