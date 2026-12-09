# Laser Upload

Verteilter Upload großer Drehs (z. B. 800 GB Clips) in Kunden-Ordner auf Google Drive, von mehreren Rechnern gleichzeitig oder nacheinander. Ohne Doppelungen, mit Prüfsummen-Abgleich am Ende.

- **Dashboard:** https://upload.laser-studios.de (nur Konten von laser-studios.de)
- **Agent:** PowerShell + rclone auf jedem Windows-Rechner, aktualisiert sich selbst aus den GitHub-Releases

## So funktioniert es

1. Am Rechner mit den Daten: *Laser Upload* → **2 Neues Projekt**: Quellordner und Drive-Link des Kunden. Der Agent liest die Dateiliste und teilt sie in Pakete von ca. 4 GB.
2. Weitere Rechner (Büro, Hotel, Laptop): **3 Mitmachen**, Ort der Daten auf diesem Rechner angeben (NAS über Tailscale, externe Platte, Teilkopie). Ein Rechner übernimmt nur Pakete, die er vollständig hat.
3. Überall **1 Hochladen**. Jeder Rechner reserviert das nächste freie Paket, lädt es direkt zu Google hoch, prüft jede Datei per MD5 gegen Drive und meldet es als fertig.
4. Im Dashboard: Fortschritt pro Datei und Rechner, am Ende **Abschlussprüfung** (alle Dateien da, Größe, Prüfsumme, keine Duplikate).

## Koordination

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

## Neuer Rechner

Dashboard → *Rechner hinzufügen* → `LaserUpload-Setup.cmd` herunterladen und doppelklicken. Installiert nach `%LOCALAPPDATA%\LaserUpload`, legt eine Verknüpfung auf den Desktop und richtet die Google-Anmeldung ein (rclone-Remote `ws`, vorher wird `rclone.conf` gesichert).

## Neue Version veröffentlichen

`agent/VERSION` erhöhen und pushen. Der Workflow prüft die Syntax und erstellt das Release, die Rechner holen es sich innerhalb einer Stunde.

## Keine Geheimnisse im Repo

`docs/config.js` enthält nur die öffentliche Web-Client-ID. Der Desktop-Client liegt im eigenen Drive, die Anmeldedaten von rclone bleiben auf jedem Rechner.
