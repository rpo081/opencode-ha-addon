# OpenCode Home Assistant Add-on

[![Open your Home Assistant instance and add this add-on repository](https://my.home-assistant.io/badges/supervisor_add_addon_repository.svg)](https://my.home-assistant.io/redirect/supervisor_add_addon_repository/?repository_url=https%3A%2F%2Fgithub.com%2Frpo081%2Fopencode-ha-addon)

Repository: <https://github.com/rpo081/opencode-ha-addon>

Ein Home-Assistant-Add-on, mit dem du **jeden erreichbaren OpenCode-V2-Server** wie ein gepaartes Gerät in Home Assistant nutzt. Die offizielle OpenCode-Weboberfläche des Servers erscheint in der Home-Assistant-Sidebar – inklusive SSE-Events, Terminal-WebSockets und Datei-Uploads.

```text
Browser (Home Assistant / Companion App)
   │ HTTPS + HA-Anmeldung
   ▼
Home Assistant Ingress
   ▼
OpenCode-Add-on (Go)
   ├─ nicht gekoppelt → Einrichtungsseite
   └─ gekoppelt       → Reverse Proxy + Token-Injektion
                          │ HTTP(S), SSE, WebSockets, Uploads
                          ▼
                 beliebiger OpenCode-V2-Server
```

## Funktionen

- **Echtes Pairing:** löst Links aus `opencode pair` bzw. `opencode pair --remote` gegen das offizielle Session-Token ein, wie ein gepaartes Gerät.
- **Passwort-Fallback:** für Server ohne nutzbaren Pairing-Link, etwa `opencode serve` mit `OPENCODE_PASSWORD`.
- **Immer passende Oberfläche:** die UI wird direkt vom Server geladen und passt sich an dessen Version, Modelle und Plugins an.
- **Verwaltung in der App:** ein kleiner Reiter am rechten Rand der OpenCode-Oberfläche führt zu Status, Neu-Koppeln und Trennen.
- **Klare Fehlerfälle:** eigene Reparaturseite bei abgelehnter Sitzung, Offline-Seite bei nicht erreichbarem Server, verständliche Meldungen auf Deutsch und Englisch.
- **Sicher by Design:** nur Ingress, kein veröffentlichter Port, keine HA-API-Rechte, nur für Administratoren, Token bleibt im Add-on.
- **Persistent:** Kopplung und Einstellungen liegen in `/data` und werden in Home-Assistant-Backups aufgenommen.
- **Eigenes CA-Zertifikat:** Unterstützung für selbstsigniertes HTTPS über `/ssl`.

## Installation

Voraussetzungen: Home Assistant OS oder Supervised, Home Assistant **2026.12+**, OpenCode **V2** mit Weboberfläche, Architektur `amd64` oder `aarch64`.

### Variante A: Git-Repository (empfohlen)

1. In Home Assistant **Einstellungen → Apps → App-Store → ⋮ → Repositories** öffnen. Der Button oben öffnet diesen Dialog bereits mit der richtigen URL.
2. Die Repository-URL `https://github.com/rpo081/opencode-ha-addon` hinzufügen und den App-Store neu laden.
3. **OpenCode** installieren, starten und auf der Add-on-Seite **In der Seitenleiste anzeigen** aktivieren.

### Variante B: Lokal ohne Git

1. Den Ordner [`opencode/`](opencode/) nach `/addons/opencode/` auf dem Home-Assistant-Host kopieren (Samba- oder SSH-Add-on).
2. Im Terminal-Add-on `ha addons reload` ausführen.
3. **OpenCode** unter **Lokale Add-ons** installieren und starten.

Das Add-on hat kein vorgefertigtes Image hinterlegt und wird beim Installieren auf dem Gerät gebaut. Der erste Build dauert einige Minuten.

## Koppeln

1. Auf dem OpenCode-Server `opencode pair` ausführen. Der Link ist einmalig gültig und läuft nach 5 Minuten ab.
2. In der Home-Assistant-Sidebar **OpenCode** öffnen.
3. Link bzw. Code einfügen und **Koppeln** wählen.
4. Zeigt der Link auf `127.0.0.1` oder ist sein Host vom Add-on aus nicht erreichbar, zusätzlich die erreichbare **Server-URL** eintragen, zum Beispiel `http://192.168.1.20:49374`.

Für Zugriff von außerhalb ohne eigenes VPN/Reverse-Proxy:

```bash
opencode pair --remote
```

Der Server wird dabei über OpenTunnel öffentlich erreichbar gemacht und bleibt durch das Server-Passwort geschützt. Alternativ kannst du im Reiter **Passwort** Server-URL und Passwort eines `opencode serve`-Servers verwenden.

Die vollständige Anleitung, Optionen und Fehlerbehebung stehen in [`opencode/DOCS.md`](opencode/DOCS.md).

## Verwaltung

- **Öffnen:** Sidebar-Eintrag **OpenCode** oder **Open Web UI** am Add-on.
- **Verwalten:** kleiner Reiter mit Schiebereglern am rechten Rand der OpenCode-Oberfläche.
- **Neu koppeln:** öffnet die Einrichtungsseite; eine erfolgreiche Kopplung ersetzt die bestehende Verbindung.
- **Trennen:** löscht nur die lokale Verbindung. Die Sitzung auf dem Server bleibt bis zur Änderung des Server-Passworts gültig.
- **Reparatur:** Nach einer Passwortänderung auf dem Server erscheint beim nächsten Öffnen automatisch die Neu-Koppeln-Ansicht.

## Konfiguration

| Option | Standard | Beschreibung |
| --- | --- | --- |
| `ca_certificate` | leer | Optionaler Pfad innerhalb von `/ssl` zu einer PEM-CA-Datei für selbstsigniertes HTTPS, z. B. `/ssl/opencode-ca.pem`. |

## Sicherheit in Kürze

- Das Add-on ist ausschließlich über Home Assistant Ingress erreichbar; es werden keine Ports veröffentlicht und keine Host- oder Supervisor-Rechte angefordert.
- `panel_admin: true`: Der Supervisor lässt nur Home-Assistant-Administratoren auf das Panel.
- Das Session-Token wird ausschließlich im Add-on unter `/data/state.json` (Rechte `0600`) gespeichert und nie an den Browser ausgeliefert. Es ist Bestandteil von Home-Assistant-Backups.
- Browser-Cookies (inklusive Home-Assistant-Sitzungscookies) und HA-Benutzerkopfzeilen werden nicht an den OpenCode-Server weitergegeben.
- Der Pairing-Code wird weder geloggt noch in Fehlermeldungen ausgegeben.
- Das Add-on cached die OpenCode-Oberfläche nicht selbst; der cachende Service Worker von OpenCode wird durch einen Handler-losen Ersatz ersetzt, damit Reparatur- und Offline-Seiten unter dem sich ändernden Ingress-Pfad zuverlässig funktionieren.

## Grenzen

- Nur OpenCode V2 mit Weboberfläche; V1 wird nicht unterstützt.
- Eine aktive Serververbindung pro Add-on.
- Keine HA-Sensoren, Dienste oder Push-Benachrichtigungen.
- Kein Offline-Betrieb der OpenCode-Oberfläche; bei nicht erreichbarem Server erscheint die Add-on-Offline-Seite.
- Die HTML-Injektion für den Verwaltungsreiter setzt voraus, dass die OpenCode-CSP gleich-originäres Skript erlaubt (in 2.6.7 der Fall). Die Verwaltungsseite ist notfalls direkt unter `<Ingress-URL>/_opencode/` erreichbar.
- Getestet mit OpenCode **2.6.7**.

## Entwicklung

```bash
cd opencode
docker run --rm -v "$PWD":/src -w /src golang:1.25-alpine sh -c 'go vet ./... && go test ./...'
docker build -t opencode-ha:dev .
```

Aufbau des Add-ons:

| Pfad | Inhalt |
| --- | --- |
| `opencode/main.go` | Start, Optionen, CA-Prüfung, HTTP-Server |
| `opencode/internal/addon/state.go` | Persistenter Verbindungszustand, atomare Dateispeicherung |
| `opencode/internal/addon/pairing.go` | URL-/Pairing-Parsing, Token-Austausch, Serverprüfung, TLS |
| `opencode/internal/addon/server.go` | Add-on-API, Einrichtungsseite, Routing, Ingress-Pfad |
| `opencode/internal/addon/proxy.go` | Reverse Proxy, Header-Bereinigung, Fehlerseiten, HTML-Injektion |
| `opencode/web/` | Eingebettete Einrichtungs-, Offline-Seite und Verwaltungs-Skript |
| `opencode/rootfs/` | S6-Service für das Home-Assistant-Base-Image |

## Lizenz

MIT – siehe [`LICENSE`](LICENSE).
