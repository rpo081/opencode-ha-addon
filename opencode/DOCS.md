# OpenCode – Dokumentation

Dieses Add-on macht einen beliebigen, erreichbaren **OpenCode-V2-Server** in Home Assistant nutzbar – wie ein weiteres gepaartes Gerät. Es hostet selbst keinen OpenCode-Server und benötigt keine Modell-API-Schlüssel. Stattdessen löst es einen offiziellen Pairing-Link gegen ein Session-Token ein und reicht die offizielle OpenCode-Weboberfläche des Servers über Home Assistant Ingress durch.

## Voraussetzungen

- **Home Assistant OS** oder **Home Assistant Supervised** (Add-ons sind in Home Assistant Container/Core nicht verfügbar)
- Home Assistant **2026.12.0** oder neuer
- **OpenCode V2** mit aktivierter Weboberfläche
- Der OpenCode-Server muss **vom Add-on-Container aus** per HTTP oder HTTPS erreichbar sein
- Architektur `amd64` oder `aarch64`

## Installation

### Aus einem Git-Repository

1. Dieses Repository zu einem Git-Host deiner Wahl pushen (z. B. GitHub oder Gitea).
2. In Home Assistant: **Einstellungen → Apps → App-Store → ⋮ → Repositories** öffnen.
3. Die Repository-URL hinzufügen und den App-Store neu laden.
4. **OpenCode** installieren und starten.

Das Add-on hat kein vorgefertigtes Image hinterlegt und wird beim Installieren auf dem Gerät gebaut. Der erste Build dauert einige Minuten.

### Lokal ohne Git

1. Den Ordner `opencode/` aus diesem Repository nach `/addons/opencode/` auf dem Home Assistant Host kopieren (z. B. über das Samba- oder SSH-Add-on).
2. Die lokalen Add-ons neu laden, zum Beispiel mit `ha addons reload` im Terminal-Add-on.
3. **OpenCode** unter **Lokale Add-ons** installieren und starten.

### Sidebar-Eintrag

Das Add-on ist standardmäßig nur für Administratoren sichtbar. Aktiviere auf der Add-on-Seite **In der Seitenleiste anzeigen**, damit **OpenCode** in der linken Navigation erscheint.

## OpenCode-Server vorbereiten

### Pairing-Link (empfohlen)

Auf dem Rechner, auf dem OpenCode läuft:

```bash
opencode pair
```

Die Ausgabe enthält einen Einmal-Link und einen QR-Code:

```text
Open a link to connect. Links work once and expire in 5 minutes.

http://192.168.1.20:49374/auth/connect/…
```

Der Link ist **5 Minuten gültig** und kann **nur einmal** verwendet werden. Für Pairing muss der gemeinsame OpenCode-Hintergrunddienst aktiv sein; bei deaktiviertem Dienst (`opencode service set disabled true`) ist `opencode pair` nicht verfügbar.

#### Server-Reichweite

Der Pairing-Link enthält den Host, den OpenCode für sich selbst kennt. Das Add-on läuft in einem Container und kann Folgendes **nicht** erreichen:

- `127.0.0.1`, `localhost` oder `::1` des Rechners, auf dem OpenCode läuft
- Hostnamen, die nur auf deinem Client auflösbar sind

Möglichkeiten:

- **LAN:** OpenCode auf allen Schnittstellen lauschen lassen. Beim gemeinsamen Hintergrunddienst:
  ```bash
  opencode service set hostname 0.0.0.0
  opencode service start
  ```
  Danach im Add-on den Link einfügen und im Feld **Server-URL** die LAN-Adresse eintragen, zum Beispiel `http://192.168.1.20:49374`. Eine Server-URL im Formular überschreibt immer den Host aus dem Link.
- **Von außerhalb:** `opencode pair --remote` erstellt über OpenTunnel eine erreichbare Adresse. Der Server wird dafür öffentlich exponiert; der Zugriff bleibt durch das Server-Passwort geschützt. Der erzeugte Link kann direkt eingefügt werden.
- **Eigener Reverse Proxy / Tunnel:** Die öffentliche Basis-URL im Feld **Server-URL** eintragen und den Pairing-Code bzw. den Link einfügen. Ein Pfadpräfix wie `https://example.com/opencode` wird unterstützt.

Bei einem reinen Code ohne Link ist die Server-URL immer erforderlich. Das Add-on akzeptiert außerdem die JSON-Ausgabe des QR-Codes (`{"code":"…","urls":[…]}`, z. B. aus der OpenCode-CLI-Ausgabe kopiert).

### Passwort-Anmeldung (Fallback)

Wenn kein nutzbarer Pairing-Link erzeugt werden kann, zum Beispiel bei einem eigenständigen Server:

```bash
OPENCODE_PASSWORD="ein-langes-geheimnis" \
  opencode serve --hostname 0.0.0.0 --port 4096
```

Im Add-on den Reiter **Passwort** wählen und Server-URL sowie Passwort eingeben. Ohne `OPENCODE_PASSWORD` erzeugt `opencode serve` bei jedem Start ein neues Passwort.

## Koppeln

1. **OpenCode** in der Home-Assistant-Sidebar öffnen.
2. Auf dem Server `opencode pair` (oder `opencode pair --remote`) ausführen.
3. Den Link unter **Pairing-Link oder Code** einfügen.
4. Falls der Link auf `127.0.0.1` zeigt oder der Host vom Add-on aus nicht erreichbar ist: die erreichbare **Server-URL** eintragen.
5. **Koppeln** wählen.

Nach erfolgreicher Prüfung landet das Add-on direkt in der OpenCode-Oberfläche. Unter **OpenCode-Verbindung verwalten** (kleiner Reiter am rechten Bildschirmrand) siehst du Server-URL, erkannte OpenCode-Version, Anmeldeart und Zeitpunkt der Kopplung.

## Bedienung und Verwaltung

- **Öffnen:** Der Sidebar-Eintrag bzw. **Open Web UI** öffnet die offizielle OpenCode-Oberfläche des gekoppelten Servers.
- **Verwalten:** Am rechten Rand der OpenCode-Oberfläche befindet sich ein kleiner Reiter mit Schiebereglern-Symbol. Er öffnet die Verwaltungsseite des Add-ons.
- **Neu koppeln:** Ersetzt die bestehende Verbindung durch einen neuen Server oder eine neue Sitzung.
- **Verbindung trennen:** Vergisst Server-URL und Zugangsdaten im Add-on. Die Sitzung auf dem OpenCode-Server bleibt gültig, bis du dort das Server-Passwort änderst.
- **Abgelehnte Sitzung:** Ändert sich das Server-Passwort, werden alle Pairing-Sitzungen und Passwort-Anmeldungen ungültig. Beim nächsten Öffnen erscheint die Reparaturseite; ein neuer Pairing-Link genügt.
- **Server nicht erreichbar:** Ist der Server vorübergehend aus, zeigt das Add-on eine Offline-Seite mit **Erneut versuchen** und **Verbindung verwalten**. Die Kopplung bleibt dabei erhalten.

## Konfiguration

Das Add-on hat eine optionale Einstellung:

| Option | Typ | Standard | Beschreibung |
| --- | --- | --- | --- |
| `ca_certificate` | Zeichenkette | leer | Pfad **innerhalb von `/ssl`** zu einer PEM-CA-Datei für einen HTTPS-OpenCode-Server mit eigener Zertifizierungsstelle, z. B. `/ssl/opencode-ca.pem`. |

Beispiel:

```yaml
ca_certificate: /ssl/opencode-ca.pem
```

Vorgehen bei selbstsigniertem HTTPS:

1. Die CA-Datei (PEM) nach `/ssl/opencode-ca.pem` kopieren, zum Beispiel über das Samba- oder SSH-Add-on.
2. In der Add-on-Konfiguration `ca_certificate` auf diesen Pfad setzen und speichern.
3. Add-on starten bzw. neu starten und die Server-URL mit `https://…` verwenden.

Die Datei wird beim Start des Add-ons geladen und zu den System-CAs hinzugefügt. Pfade außerhalb von `/ssl`, Symlinks aus `/ssl` heraus und ungültige PEM-Dateien führen zu einem Startfehler. Eine unsichere Option zum Abschalten der Zertifikatsprüfung gibt es bewusst nicht. `/ssl` wird nur lesend eingebunden.

## Wie es funktioniert

1. Das Add-on ruft für einen Pairing-Code `GET <server>/auth/connect/<code>` mit `Accept: application/json` auf. Der Server antwortet mit einem signierten Session-Token – genau dem Token, das auch ein offizielles gepaartes Gerät erhält. Alternativ wird das Server-Passwort per HTTP Basic geprüft. Weiterleitungen folgen weder beim Pairing noch bei der Prüfung.
2. Mit `GET /api/info` wird geprüft, ob es sich um einen OpenCode-V2-Server handelt. Ein Abruf der Wurzel `/` stellt sicher, dass eine HTML-Weboberfläche ausgeliefert wird.
3. Das Token wird in `/data/state.json` mit Dateirechten `0600` gespeichert.
4. Für alle weiteren Anfragen fungiert das Add-on als Reverse Proxy zum Server. Es ersetzt die `Authorization`-Kopfzeile durch das gespeicherte Token und entfernt alle Browser-Cookies sowie Home-Assistant-Kopfzeilen (`X-Remote-User-*`, `X-Ingress-*`, `X-Hass-*`, `X-Supervisor-*`), bevor eine Anfrage den Server erreicht.
5. Die Oberfläche selbst wird **vom OpenCode-Server** ausgeliefert. Deshalb passen UI, Plugins und Funktionen immer zur Version des gekoppelten Servers. Das Add-on enthält keine eigene OpenCode-Implementierung und muss bei OpenCode-Updates nicht angepasst werden.
6. SSE-Streams (`/api/event`), Terminal-WebSockets, Uploads und Downloads werden ungepuffert durchgereicht.
7. `Location`-, `Refresh`- und `Content-Location`-Kopfzeilen werden auf den Ingress-Pfad umgeschrieben. Cookies, HSTS, Alt-Svc, Clear-Site-Data, X-Frame-Options und `frame-ancestors` werden aus Antworten entfernt, damit sie nicht auf die Home-Assistant-Domain wirken oder das Einbetten verhindern.
8. In HTML-Dokumente wird ein kleines Skript für den Verwaltungsreiter eingefügt. Dafür wird nur das HTML-Shell-Dokument unkomprimiert angefordert; Assets bleiben komprimiert.
9. Der cachende Service Worker der OpenCode-Weboberfläche wird durch einen gleichnamigen Dienst ohne Fetch-Handler ersetzt. Er übernimmt gegebenenfalls von einem älteren Worker, löscht dessen Caches und lässt danach jede Anfrage direkt an das Add-on durch. So bleiben Reparatur- und Offline-Seiten unter Ingress immer sichtbar und es sammeln sich keine Caches pro Ingress-Sitzung an.

## Sicherheit

- **Nur Ingress:** Das Add-on veröffentlicht keinen Port und läuft nicht im Host-Netzwerk. Es akzeptiert nur Verbindungen vom Supervisor (`172.30.32.2`) und von Loopback. Deshalb und wegen der Mindestversion Home Assistant 2026.12 darf es den vom Supervisor gesetzten Ingress-Pfad (`X-Forwarded-Prefix`) für Links und Weiterleitungen vertrauen.
- **Nur Administratoren:** `panel_admin: true` wird vom Supervisor durchgesetzt; nicht-administrative Home-Assistant-Benutzer erhalten bereits von Home Assistant keinen Zugriff auf das Ingress-Panel.
- **Keine Home-Assistant-Rechte:** Es werden weder `homeassistant_api` noch `hassio_api`, `auth_api` oder Docker-Zugriff angefordert.
- **Eine Verbindung:** Alle Administratoren mit Zugriff auf das Panel teilen sich die eine gekoppelte Sitzung.
- **Token im Add-on:** Das Session-Token bzw. Passwort wird nur im Add-on-Speicher unter `/data/state.json` abgelegt (Besitzer `0600`) und nie an den Browser ausgeliefert. Es ist damit auch Teil von Home-Assistant-Backups; Backups sollten entsprechend geschützt werden. Eine zusätzliche Verschlüsselung mit einem ebenfalls im Add-on liegenden Schlüssel wäre kein echter Schutz und ist daher nicht implementiert.
- **Keine Cookie- oder Header-Weitergabe:** HA-Sitzungscookies und Benutzerkopfzeilen erreichen den OpenCode-Server nicht. Umgekehrt werden `Set-Cookie` und andere sicherheitsrelevante Antwortkopfzeilen des Servers nicht an die Home-Assistant-Domain weitergegeben.
- **Einmal-Code:** Ein Pairing-Link ist ein kurzlebiger Zugangsgeheimwert. Nicht in Logs oder Chats teilen. Das Add-on protokolliert weder Pairing-Code noch Passwort oder Token.
- **Widerruf:** Einzelne Sitzungen lassen sich serverseitig nicht gezielt widerrufen. Das Ändern des OpenCode-Server-Passworts macht alle Pairing-Sitzungen und den Add-on-Token ungültig. „Verbindung trennen“ löscht nur die lokale Kopie.

## Fehlerbehebung

| Meldung / Problem | Ursache | Lösung |
| --- | --- | --- |
| „Der Pairing-Link ist abgelaufen oder wurde schon verwendet“ | Codes sind einmalig und 5 Minuten gültig | Neuen Link mit `opencode pair` erzeugen |
| „Der Link zeigt auf localhost …“ | Link enthält `127.0.0.1`; das Add-on läuft in einem Container | Erreichbare LAN- oder Public-URL im Feld **Server-URL** eintragen |
| „Der Server ist nicht erreichbar“ | Server lauscht nur auf Loopback, falscher Port/Pfad, Firewall, falscher Hostname | Server auf `0.0.0.0` binden, LAN-IP verwenden, Port/Firewall prüfen; bei anderem Add-on dessen internen Hostnamen oder die Host-IP verwenden |
| „Das TLS-Zertifikat … wird nicht vertraut“ | Selbstsigniertes HTTPS | CA unter `/ssl/opencode-ca.pem` ablegen und Option `ca_certificate` setzen |
| „Der Server leitet um …“ | z. B. HTTP→HTTPS-Weiterleitung | Endgültige URL direkt eintragen, etwa `https://…` |
| „Der Server liefert keine OpenCode-Weboberfläche“ | Kein V2-Server, UI deaktiviert oder API-only-Server | OpenCode V2 mit Weboberfläche verwenden; URL der Weboberfläche eintragen |
| „Der Server hat die Kopplung abgelehnt“ | Server-Passwort wurde geändert | Neu koppeln; ggf. zuerst trennen |
| „Die Anfrage wurde aus Sicherheitsgründen abgelehnt“ | Add-on-API ohne `X-OpenCode-Addon`-Header oder ungültiger Ingress-Zustand | Seite neu laden; Add-on über die Sidebar öffnen |
| Kein Zugriff auf die Sidebar / 403 | Benutzer ist kein Home-Assistant-Administrator | Als Administrator anmelden |
| `opencode pair` nicht verfügbar | Gemeinsamer Hintergrunddienst deaktiviert | `opencode service unset disabled` oder Passwort-Anmeldung verwenden |
| Add-on startet nicht: `parse state` oder `state file … is incomplete` | `/data/state.json` ist beschädigt oder unvollständig | Add-on stoppen, `/data/state.json` löschen, Add-on starten und neu koppeln |
| Add-on startet nicht: `ca_certificate must …` | CA-Pfad liegt außerhalb von `/ssl`, ist kein regulärer Datei oder ein Symlink aus `/ssl` heraus | PEM-Datei direkt unter `/ssl/` ablegen und den Pfad dort eintragen |

Protokolle stehen in Home Assistant unter **Einstellungen → Apps → OpenCode → Protokoll** bereit. Sie enthalten keine Token, Passwörter oder Pairing-Codes.

## Bekannte Grenzen

- Nur **OpenCode V2** mit Weboberfläche; V1 verwendet eine andere API und wird nicht unterstützt.
- Nur **eine** aktive Serververbindung pro Add-on; zum Wechseln neu koppeln.
- Keine eigenen Sensoren, Dienste oder Push-Benachrichtigungen in Home Assistant.
- Das Add-on hostet keinen OpenCode-Server und führt keine Modelle aus.
- Kein Offline-Betrieb der OpenCode-Oberfläche; ohne erreichbaren Server erscheint die Offline-Seite des Add-ons.
- Die Verwaltungs-Schaltfläche wird in die HTML-Oberfläche eingefügt. Ändert eine künftige OpenCode-Version die CSP so, dass kein gleich-originäres Skript mehr erlaubt ist, bleibt die Oberfläche nutzbar, der Reiter könnte dann aber fehlen; die Verwaltungsseite ist weiterhin direkt unter `<Ingress-URL>/_opencode/` erreichbar.
- Getestet mit OpenCode **2.6.7**.

## Entwicklung und Tests

Der Go-Dienst benötigt nur die Standardbibliothek (Go 1.25):

```bash
cd opencode
docker run --rm -v "$PWD":/src -w /src golang:1.25-alpine sh -c 'go vet ./... && go test ./...'
docker build -t opencode-ha:dev .
```

Ablauf der Unit-Tests: URL- und Pairing-Parsing, Zustandsspeicher und Dateirechte, CSRF- und Methodenschutz, Pairing-/Passwort-Ablauf, Fehlerzuordnung, Header- und Cookie-Bereinigung, Weiterleitungsumschreibung, SSE-Streaming, 401-Reparaturzustand, Offline-Seite, HTML-Injektion, Service-Worker-Ersatz und TLS mit eigener CA.

Zusätzlich wurde der Ablauf mit einem echten OpenCode-2.6.7-Server und einem Home-Assistant-Ingress-Simulator geprüft: Koppeln per UI, UI-Start über den Ingress-Pfad, SSE-Stream, PTY-WebSocket, Offline-Seite, Reparaturseite, Neu-Koppeln und Container-Neustart mit erhaltenem Zustand.

## Lizenz

MIT – siehe `LICENSE` im Repository.
