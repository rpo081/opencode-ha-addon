# Changelog

## 1.0.0

Erste Version.

- Kopplung mit einem OpenCode-V2-Server per Pairing-Link, Pairing-Code oder QR-JSON
- Alternative Anmeldung mit Server-Passwort
- Offizielle OpenCode-Weboberfläche über Home-Assistant-Ingress, inklusive SSE, WebSockets und Uploads
- Einrichtung auf Deutsch und Englisch, abhängig von der Browsersprache
- Verbindung verwalten, neu koppeln und trennen; automatische Reparaturseite bei abgelehnter Sitzung
- Verständliche Offline-Seite bei nicht erreichbarem Server
- Optionales eigenes CA-Zertifikat unter `/ssl`
- Persistenter Zustand in `/data` mit Dateirechten `0600`, inklusive Home-Assistant-Backups
- Laufzeit-Service-Worker ersetzt den cachenden OpenCode-Service-Worker, damit Reparatur- und Offline-Seiten unter Ingress immer sichtbar bleiben
