# Melder

Meldungen über eine Admin-Webseite veröffentlichen und sofort per Push als
Windows-Benachrichtigung anzeigen. Kein Polling: Clients halten eine
Server-Sent-Events-Verbindung offen und werden bei neuen Meldungen sofort
benachrichtigt.

```
server/   Go-Server (Docker): SSE-Endpunkt, SQLite, Admin-Webseite
client/   Go-Client für Windows 10/11 (Tray, Toasts, Autostart) – folgt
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

### Inbetriebnahme mit Docker Compose

```bash
cd server
cp .env.example .env
```

Passwort-Hash für den Admin erzeugen (das Passwort wird über stdin gelesen):

```bash
docker compose build
```

```bash
docker compose run --rm -T melder hash-password <<< 'MeinSicheresPasswort'
```

Den ausgegebenen Hash in `.env` eintragen, **in einfachen Anführungszeichen**,
sonst interpretiert Compose die `$`-Zeichen:

```
MELDER_ADMIN_PASSWORD_HASH='$2a$12$…'
```

Starten:

```bash
docker compose up -d
```

Die Admin-Webseite ist danach unter `http://127.0.0.1:8080/` erreichbar.
Dort unter **Clients** ein Token pro Rechner anlegen. Das Token wird nur
einmal angezeigt; in der Datenbank liegt nur sein SHA-256-Hash.

Die Datenbank liegt im Volume `melder-data` (`/data/melder.db`). Sicherung
im laufenden Betrieb, z. B.:

```bash
docker run --rm -v melder_melder-data:/data -v "$PWD":/backup alpine sh -c 'apk add -q sqlite && sqlite3 /data/melder.db ".backup /backup/melder-backup.db"'
```

### Konfiguration (Umgebungsvariablen)

| Variable | Standard | Bedeutung |
|----------|----------|-----------|
| `MELDER_ADMIN_PASSWORD_HASH` | – (Pflicht) | bcrypt-Hash des Admin-Passworts; alternativ `MELDER_ADMIN_PASSWORD_HASH_FILE` (z. B. Docker-Secret) |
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

## Client

Folgt.
