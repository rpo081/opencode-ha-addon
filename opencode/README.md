# OpenCode für Home Assistant

Dieses Add-on verbindet Home Assistant mit einem beliebigen, erreichbaren **OpenCode-V2-Server** – wie ein weiteres gepaartes Gerät. Die offizielle OpenCode-Weboberfläche des Servers erscheint danach direkt in der Home-Assistant-Sidebar. Der Server muss nicht in Home Assistant laufen und das Add-on benötigt weder einen OpenCode-Hintergrunddienst noch API-Schlüssel für Modelle.

## Funktionen

- **Echte Pairing-Sitzung:** löst einen Link aus `opencode pair` bzw. `opencode pair --remote` gegen das offizielle Session-Token ein.
- **Passwort-Fallback:** für Server ohne nutzbaren Pairing-Link, zum Beispiel `opencode serve` mit `OPENCODE_PASSWORD`.
- **Offizielle Oberfläche:** die UI kommt direkt vom gekoppelten Server und passt sich so automatisch an dessen Version und Plugins an.
- **Vollständig durchgereicht:** SSE-Events, Terminal-WebSockets, Uploads und Downloads laufen über Home-Assistant-Ingress.
- **Sicher:** kein veröffentlichter Port, keine Supervisor- oder Core-API-Rechte, nur für HA-Administratoren, Token bleibt serverseitig im Add-on.
- **Eigenes CA-Zertifikat:** optional für OpenCode-Server mit selbstsigniertem HTTPS.

## Schnellstart

1. Add-on installieren und starten.
2. In der Sidebar **OpenCode** öffnen.
3. Auf dem OpenCode-Server `opencode pair` (oder `opencode pair --remote`) ausführen.
4. Link im Add-on einfügen – bei einem `127.0.0.1`-Link zusätzlich die vom Add-on erreichbare Server-URL angeben – und **Koppeln** wählen.

Vollständige Anleitung, Optionen und Fehlerbehebung stehen in der Registerkarte **Dokumentation** (`DOCS.md`).

## Voraussetzungen

- Home Assistant OS oder Home Assistant Supervised, Version **2026.12** oder neuer
- OpenCode **V2** mit aktivierter Weboberfläche
- Netzwerkverbindung vom Add-on zum OpenCode-Server
