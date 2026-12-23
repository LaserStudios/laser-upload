# Laser Upload

Große Drehs mit wenigen Klicks verschicken: Ordner ins Fenster ziehen, **Cloudflare** oder **Google Drive** anklicken, fertig.

- **App für Windows 10 und 11:** https://download.laser-studios.de (Ordner `app/`, Go mit Fenster über Wails)
- **Server bei Cloudflare:** Anmeldung, Uploadliste, Speicher und Kundenseite (Ordner `server/`, ein Worker mit Durable Object und R2 in der EU)

## Neuer Rechner

`LaserUpload.exe` herunterladen, doppelklicken, Passwort eingeben. Die App installiert sich ohne Administrator, legt ein Symbol auf den Desktop und aktualisiert sich selbst. Google-Anmeldung und rclone sind auf dem Rechner nicht nötig.

## Was beim Hochladen passiert

| | Cloudflare | Google Drive |
|---|---|---|
| Kunde bekommt | Downloadlink, auf Wunsch mit Passwort | Dateien in seinem Drive-Ordner |
| Nach einem Abbruch | weiter ab dem letzten fertigen 64-MB-Teil | weiter ab dem letzten Byte, das Google gespeichert hat (Sitzung gilt eine Woche) |
| Prüfung | MD5 bis 64 MB, darüber die Größe jedes Teils und der Datei | MD5 jeder Datei |
| Grenzen | 928 GB pro Datei | 750 GB pro Tag und Konto, die App wartet und macht weiter |
| Löschen | per Knopf oder nach einer Frist | nur der Eintrag in der Liste, nie die Dateien |

Jeder angemeldete Rechner sieht alle Uploads. Über **Hier mitmachen** lädt ein zweiter Rechner mit denselben Dateien mit oder macht dort weiter, wo der erste aufgehört hat. Der Server vergibt jede Datei nur einmal. Meldet sich ein Rechner 10 Minuten nicht, werden seine Dateien wieder frei.

## Wo liegen Zugänge?

- Das Passwort liegt als Secret bei Cloudflare. Ein Rechner tauscht es einmal gegen einen eigenen Schlüssel, der mit dem Windows-Konto verschlüsselt ist und sich in den Einstellungen sperren lässt.
- Der Google-Zugang liegt auf dem Server. Rechner bekommen nur Zugänge, die nach einer Stunde ablaufen.
- Im Repo stehen keine Geheimnisse.

## Einrichten (einmal)

1. Bei Cloudflare **R2** aktivieren.
2. Bei Cloudflare ein API-Token mit der Vorlage **Edit Cloudflare Workers** für das Konto und die Zone laser-studios.de anlegen.
3. In GitHub unter *Settings → Secrets and variables → Actions* `CLOUDFLARE_API_TOKEN` und `APP_PASSWORD` (mindestens 12 Zeichen) eintragen.
4. Unter *Actions* den Workflow **Deploy server** starten.
5. In der App unter *Einstellungen* einmal Google Drive verbinden, am einfachsten auf einem Rechner, auf dem rclone schon mit der eigenen Client-ID angemeldet ist.

Ein neues Passwort gilt, sobald das Secret geändert und **Deploy server** noch einmal gelaufen ist. Angemeldete Rechner bleiben angemeldet.

## Entwickeln

```
cd server && npm ci && npm run test:server
cd app && go run .                                                  # Oberfläche im Browser
cd app && TEST_SERVER=http://127.0.0.1:8787 go test ./...           # Abbruch, Fortsetzen, zweiter Rechner
app/build.sh                                                        # LaserUpload.exe
```

Neue App-Version: `app/VERSION` erhöhen und nach `main` bringen.

---

# Bisheriger Agent

Der PowerShell-Agent (`agent/`) und das Dashboard (`docs/`) laufen unverändert weiter.

Verteilter Upload großer Drehs (z. B. 800 GB Clips) in Kunden-Ordner auf Google Drive, von mehreren Rechnern gleichzeitig oder nacheinander. Ohne Doppelungen, mit Prüfsummen-Abgleich am Ende.

- **Dashboard:** https://upload.laser-studios.de (nur Konten von laser-studios.de)
- **Agent:** PowerShell + rclone auf jedem Windows-Rechner, aktualisiert sich selbst aus den GitHub-Releases

### So funktioniert es

1. Am Rechner mit den Daten: *Laser Upload* → **2 Neues Projekt**: Quellordner und Drive-Link des Kunden. Der Agent liest die Dateiliste und teilt sie in Pakete von ca. 4 GB.
2. Weitere Rechner (Büro, Hotel, Laptop): **3 Mitmachen**, Ort der Daten auf diesem Rechner angeben (NAS über Tailscale, externe Platte, Teilkopie). Ein Rechner übernimmt nur Pakete, die er vollständig hat.
3. Überall **1 Hochladen**. Jeder Rechner reserviert das nächste freie Paket, lädt es direkt zu Google hoch, prüft jede Datei per MD5 gegen Drive und meldet es als fertig.
4. Im Dashboard: Fortschritt pro Datei und Rechner, am Ende **Abschlussprüfung** (alle Dateien da, Größe, Prüfsumme, keine Duplikate).

### Koordination

Alles liegt im eigenen Workspace-Drive im Ordner `_laser-upload` (nicht beim Kunden):

```
_laser-upload/
  config.json                      Desktop-Client für neue Rechner (vom Dashboard geschrieben)
  machines/<RECHNER>.json          Lebenszeichen jedes Rechners (alle 30 s)
  projects/<id>/project.json       Name, Kundenordner, Unterordner
  projects/<id>/manifest.json      Dateiliste mit Größen, in Pakete aufgeteilt
  projects/<id>/claim-<n>-<RECHNER>.json   Reservierung eines Pakets (alle 2 min erneuert)
  projects/<id>/done-<n>.json      Paket fertig, mit MD5 jeder Datei
  projects/<id>/check.json         letzte Abschlussprüfung
```

Reservierung: Rechner schreibt seine Marke, wartet 4 s und liest alle Marken des Pakets. Die älteste frische Marke gewinnt, die anderen ziehen sich zurück. Marken ohne Erneuerung seit 10 min gelten als verwaist (Rechner aus, Netz weg) und das Paket wird wieder frei.

Google erlaubt **750 GB Upload pro Konto und Tag**. Da alle Rechner mit demselben Konto hochladen, gilt das Limit gemeinsam. Der Agent wartet dann und macht automatisch weiter.

### Neuer Rechner

Dashboard → *Rechner hinzufügen* → `LaserUpload-Setup.cmd` herunterladen und doppelklicken. Installiert nach `%LOCALAPPDATA%\LaserUpload`, legt eine Verknüpfung auf den Desktop und richtet die Google-Anmeldung ein (rclone-Remote `ws`, vorher wird `rclone.conf` gesichert).

### Neue Version veröffentlichen

`agent/VERSION` erhöhen und pushen. Der Workflow prüft die Syntax und erstellt das Release, die Rechner holen es sich innerhalb einer Stunde.

### Keine Geheimnisse im Repo

`docs/config.js` enthält nur die öffentliche Web-Client-ID. Der Desktop-Client liegt im eigenen Drive, die Anmeldedaten von rclone bleiben auf jedem Rechner.
