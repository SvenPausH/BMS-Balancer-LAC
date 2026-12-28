# BMS-Balancer-LAC

BMS – Balancer Log and Configure: liest Akkus mit Gobel-RN150-BMS (RS485) und
Neey-Balancer (Bluetooth) aus und zeigt alles auf einer Weboberfläche.

```
RN150 ──RS485──┐
               ├── ESP32 (Gateway) ──WLAN── Go-Programm ── Browser
Neey ─Bluetooth┘
```

Der ESP32 reicht nur Daten durch. Protokolle, Auswertung und Oberfläche stecken
im Go-Programm.

**Stand: Schritt 1, nur lesen.** Das Go-Programm enthält keine Schreibbefehle.
Mit echter Hardware ist noch nichts getestet, nur mit Beispieldaten und einer
Simulation.

| Schritt | Inhalt | Stand |
|---|---|---|
| 1 | RN150 und Neey lesen und anzeigen | fertig, Test an der Hardware offen |
| 2 | MQTT und InfluxDB | offen |
| 3 | Neey einstellen | offen |
| 4 | RN150 einstellen | offen |
| 5 | weitere BMS | offen |

## Erst einmal ohne Hardware ansehen

```
cd server
go run . -demo 4
```

Danach http://localhost:8080 öffnen. Die Demo simuliert vier Akkus mit Balancern.

## 1. ESP32 vorbereiten

### Anschluss

| RS485-Adapter | ESP32 |
|---|---|
| VCC | 3,3 V (nicht 5 V, die Eingänge des ESP32 vertragen nur 3,3 V) |
| GND | GND |
| TXD (Ausgang des Adapters) | RX-Pin, Vorgabe GPIO16 |
| RXD (Eingang des Adapters) | TX-Pin, Vorgabe GPIO17 |
| A / B | wie bisher am BMS |

- Bei manchen Adaptern sind TXD und RXD aus Sicht des Gegenübers beschriftet.
  Kommt keine Antwort, die beiden Leitungen tauschen.
- Die Vorgabe entspricht der ersten seriellen Schnittstelle der BSC-Firmware.
  Sind die Leitungen woanders angeschlossen, trägst du die Pins später auf der
  Webseite des Gateways ein.
- **Achtung Relais:** Beim baugleich aussehenden Modul mit 7–30 V schaltet GPIO16
  das Relais ([Quelle](https://devices.esphome.io/devices/ESP32-Relay-X1)). Ob das
  auch für das Modul mit 7–60 V gilt, ist nicht geprüft. Klackert das Relais im
  Takt der Abfrage, die Leitung zum Beispiel auf GPIO26 legen und dort eintragen.
  Bei neuer Verdrahtung gleich GPIO26 (RX) und GPIO27 (TX) nehmen.
- Es darf nur ein Gerät am RS485 fragen. Das BSC also vorher abklemmen.

### Firmware übertragen

1. In VS Code die Erweiterung **PlatformIO IDE** installieren.
2. Den Ordner `esp32-gateway` öffnen.
3. Einen USB-Seriell-Adapter (3,3-V-Pegel) an den Programmieranschluss des Moduls
   stecken: TX an RX, RX an TX, GND an GND. GPIO0 beim Einschalten auf GND halten
   (Taster IO0), damit der Chip in den Programmiermodus geht.
4. In PlatformIO **Upload** wählen, danach neu starten.

Das überschreibt die BSC-Firmware samt Einstellungen. Wer zurück will, sollte die
BSC-Einstellungen vorher exportieren oder einen zweiten ESP32 nehmen.

Spätere Versionen lassen sich ohne Kabel über die Webseite des Gateways einspielen
(Datei `.pio/build/gateway/firmware.bin`).

### WLAN einrichten

1. Mit dem WLAN `BMS-Gateway-XXXX` verbinden, Passwort `bmsgateway`.
2. http://192.168.4.1/setup öffnen, Benutzer `admin`, Passwort `bmsgateway`.
3. WLAN, bei Bedarf Pins, und ein eigenes Passwort eintragen, speichern.
4. Die neue IP-Adresse steht im Router. Am besten dort fest vergeben.

Ist das WLAN länger als eine Minute weg, öffnet das Gateway wieder sein eigenes
WLAN. Taster IO0 sechs Sekunden halten löscht alle Einstellungen.

## 2. Go-Programm starten

**Als einzelnes Programm:** `go build` im Ordner `server`, dann starten. Die
Einstellungen liegen im Unterordner `data`.

**Mit Docker:** im Hauptordner `docker compose up -d --build`.

Die Oberfläche läuft auf Port 8080. Sie hat noch kein Passwort und gehört deshalb
nur ins Heimnetz, nicht ins Internet.

## 3. Einrichten

Unter „Einrichten“:

1. IP-Adresse des ESP32 speichern.
2. **BMS suchen.** Das Programm probiert zwei Protokolle und alle Adressen durch.
3. **Balancer suchen**, übernehmen und dem passenden Akku zuordnen. Die Handy-App
   muss dabei geschlossen sein.
4. Alles speichern.

Unter „BMS-Einstellungen“ liest das Programm alle Einstellungsblöcke des RN150 und
speichert sie auf Wunsch als Textdatei. Damit lässt sich der noch unbekannte Aufbau
entschlüsseln.

## Gobel-Software über das Gateway

Mit „Abfrage pausieren“ wird der RS485-Port (TCP 2485, transparent) frei. Ein
Programm für virtuelle COM-Ports kann sich dort verbinden, unter Linux zum Beispiel:

```
socat pty,link=/tmp/bms,raw tcp:IP-DES-ESP32:2485
```

Der Port hat kein Passwort. Wer im selben Netz ist, kann darüber mit dem BMS reden
und es auch verstellen.

## Zuverlässigkeit

- Hängt die Firmware länger als 90 Sekunden, startet der Watchdog den ESP32 neu.
  Der Grund des letzten Neustarts steht auf der seriellen Konsole.
- Das Gateway verbindet immer nur einen Neey, liest ihn und trennt wieder.
- Nach 15 Minuten ohne WLAN startet es neu.

## Entwickeln

```
cd server && go vet ./... && go test ./...
```

Ein neues BMS ist eine Datei in `server/internal/bms`, die `Driver` erfüllt, und
ein Eintrag in `Drivers`. Quellen und Lizenzen: [LIZENZEN.md](LIZENZEN.md).
