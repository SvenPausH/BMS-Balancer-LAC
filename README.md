# BMS-Balancer-LAC

**Datenlogger für LiFePO4-Akkus mit Refinergy RN150 (RS485, auch in Akkus von Gobel Power)
und Neey-Balancer (Bluetooth).** Ein ESP32 reicht die Daten durch, ein Go-Programm zeigt
sie auf einer Weboberfläche, schreibt sie in InfluxDB (für Grafana) und sendet sie per MQTT,
auf Wunsch auch an Home Assistant. Neey-Balancer stellt es auch ein. Es läuft auf PC und
Raspberry Pi, mit Docker oder als einzelnes Programm. BMS-Balancer-LAC steht für
BMS – Balancer Log and Configure.

*English: Self-hosted battery logger for LiFePO4 packs with a Refinergy RN150 BMS (RS485, also
used in Gobel Power batteries) and Neey active balancers (Bluetooth). An ESP32 acts as the
gateway, a Go program provides the web UI and sends data to InfluxDB (for Grafana) and MQTT,
optionally with Home Assistant discovery. Neey balancers can also be configured, every BMS is
read-only. Drivers for other BMS types are untested on real hardware, see the
[list](#unterstützte-bms). The web UI is available in English and German and can be
[translated](server/internal/app/web/lang/README.md) into other languages. This documentation is
in German.*

![Weboberfläche mit Ladestand, Strom, Temperaturen und Zellspannungen von zwei simulierten Akkus](docs/bilder/oberflaeche-demo.png)

```
RN150 ──RS485──┐
               ├── ESP32 (Gateway) ──WLAN── Go-Programm ── Browser
Neey ─Bluetooth┘
```

> **Achtung, wenig getestet:** Nur das RN150 und der Neey-Balancer laufen bisher an
> echter Hardware. Alle anderen BMS sind nach fremden Beschreibungen gebaut und wurden
> noch nie an einem echten Gerät ausprobiert. Verlass dich bei ihnen nicht auf die
> angezeigten Werte, bevor du sie mit der App des Herstellers verglichen hast. Stimmt
> etwas nicht, hilft eine [Debug-Aufzeichnung](#fehler-melden-debug-aufzeichnung).

Der ESP32 reicht nur Daten durch. Protokolle, Auswertung und Oberfläche stecken
im Go-Programm.

**Stand: Schritt 4, dazu Schritt 5.** Neey-Balancer lassen sich einstellen,
BMS liest das Programm nur. Das Schreiben am RN150 ist vorbereitet, aber gesperrt. Zwei RN150 und zwei Neey-Balancer (GW-24S4EB, EK-24S4EB)
werden an echter Hardware gelesen.

| Schritt | Inhalt | Stand |
|---|---|---|
| 1 | RN150 und Neey lesen und anzeigen | fertig |
| 2 | MQTT und InfluxDB | fertig, mit InfluxDB 1.8, 2.7 und 3 Core sowie Mosquitto getestet |
| 3 | Neey einstellen | fertig, an echter Hardware bestätigt |
| 4 | RN150 einstellen | möglich, ab Werk gesperrt |
| 5 | weitere BMS | nur lesen, mit Beispieldaten geprüft, an keinem echten BMS getestet |

## Unterstützte BMS

| BMS | Baudrate im ESP32 | Adressen | Stand |
|---|---|---|---|
| Refinergy RN (RN150) | 9600 | 0 bis 16 | an echter Hardware bestätigt |
| PACE PC200 (V2.5) | 9600 | 0 bis 16 | ungetestet |
| JBD (Jiabaida) | 9600 | keine, nur ein BMS am Bus | ungetestet |
| JK | 115200 | keine, nur ein BMS am Bus | ungetestet |
| JK Inverter (PB-Reihe) | 115200 | 1 bis 15 | ungetestet |
| Seplos (V2) | 19200 | 0 bis 15 | ungetestet |
| Seplos V3 | 19200 | 0 bis 15 | ungetestet |
| DALY | 9600 | nur das erste BMS | ungetestet |
| Sylcin | 9600 | 1 bis 15 | ungetestet |
| Pylontech über Console (US5000 und andere) | 115200 | alle gemeinsam über den Hauptakku | ungetestet |
| Pylontech über RS485 (US2000, US3000, US5000) | 115200 oder 9600 | 1 bis 13, weitere Gruppen je 16 höher | ungetestet |

„Ungetestet“ heißt: Das Programm rechnet Mitschnitte oder Beispiele aus den
Beschreibungen richtig um, lief aber noch an keinem echten BMS dieses Typs. Für DALY
und JK Inverter gab es nicht einmal einen Mitschnitt, dort sind auch die Prüfdaten
nachgebaut. Vergleiche die Werte deshalb zuerst mit der App des Herstellers. Bekannte
offene Punkte: Bei JK deuten zwei Quellen einige Warnungen verschieden, dann stehen
beide Bedeutungen da. Bei Seplos V3 ab 300 A könnte der Strom um den Faktor 10 zu
klein angezeigt werden. Alle Treiber senden nur Lesebefehle.

### Pylontech anschließen

Es gibt zwei Wege. Beide werden nur am Hauptakku angeschlossen und liefern die Werte aller
Akkus. Hauptakku ist der, dessen „Link Port 0“ frei ist. Hochvolt-Akkus von Pylontech
werden nicht unterstützt.

**Über „Console“ (Empfehlung):** Der Anschluss ist für die Wartung gedacht. CAN und RS485
bleiben für den Wechselrichter frei. Die Console ist RS232, der RS485-Wandler passt hier
also nicht. Nötig ist ein RS232-Wandler für 3,3 V mit dem Chip MAX3232. Die Firmware des
ESP32 bleibt gleich, der Anschluss heißt dort weiterhin RS485. **Den ESP32 nie direkt
anschließen**, RS232 hat für ihn viel zu hohe Spannungen.

| Console, RJ45-Buchse | RS232-Seite des Wandlers |
|---|---|
| Pin 3 (Akku sendet) | Empfangseingang, oft RXD oder R1IN |
| Pin 6 (Akku empfängt) | Sendeausgang, oft TXD oder T1OUT |
| Pin 8 | GND |
| alle anderen | frei lassen (Pin 4 und 5 wecken den Akku) |

Die andere Seite des Wandlers kommt an den ESP32: VCC an 3,3 V, GND an GND, der Ausgang
des Wandlers an den RX-Pin und sein Eingang an den TX-Pin. Die Belegung gilt für US5000,
US2000C und US3000C. Ältere US2000 und US2000B haben eine kleinere RJ11-Buchse: Pin 3
sendet, Pin 2 empfängt, Pin 4 ist GND. Quellen:
[Handbuch des US5000](https://www.solar4rvs.com.au/assets/brochures/PYL-US5000B.pdf) und
[ESPHome](https://esphome.io/components/pylontech.html). Diese Module sind nicht
galvanisch getrennt, der ESP32 bekommt deshalb am besten ein eigenes USB-Netzteil.

An der Console darf nichts anderes gleichzeitig hängen. Das Programm sendet dort nur die
Anzeigebefehle `pwr`, `bat` und `stat`, alle anderen sind im Code gesperrt. Was das BMS als
Störung meldet, steht in seinen eigenen Worten da, zum Beispiel „Spannung: OV“.

**Über „RS485“:** Hier passt der übliche RS485-Wandler: Pin 7 ist A, Pin 8 ist B. Steht am
Hauptakku der erste kleine Schalter (DIP 1) unten, gelten 115200 Baud, oben 9600. Fragt schon
ein Wechselrichter die Akkus über RS485 ab, darf der ESP32 nicht gleichzeitig fragen. Mit
einem Wechselrichter an CAN gibt es diesen Konflikt nicht. Den Ladestand sendet das BMS auf
diesem Weg nicht, das Programm rechnet ihn aus Rest- und Gesamtkapazität aus.

## Erst einmal ohne Hardware ansehen

Das fertige Programm für Linux aus dem [neuesten Release](https://github.com/SvenPausH/BMS-Balancer-LAC/releases/latest)
herunterladen. Welches passt, zeigt `uname -m`:

| `uname -m` | Datei |
|---|---|
| `x86_64` (normaler PC) | `bms-balancer-linux-amd64.tar.gz` |
| `aarch64` (Raspberry Pi, 64 Bit) | `bms-balancer-linux-arm64.tar.gz` |
| `armv7l` (Raspberry Pi, 32 Bit) | `bms-balancer-linux-armv7.tar.gz` |

Im Ordner mit der Datei:

```
tar xzf bms-balancer-linux-amd64.tar.gz
cd bms-balancer-linux-amd64
./bms-balancer -demo 4
```

Danach http://localhost:8080 öffnen. Die Demo simuliert vier Akkus mit Balancern.
Strg+C beendet das Programm. Wer Go installiert hat, kann stattdessen im Ordner
`server` auch `go run . -demo 4` aufrufen.

## 1. ESP32 vorbereiten

### Anschluss

| RS485-Adapter | ESP32 |
|---|---|
| VCC | 3,3 V (nicht 5 V, die Eingänge des ESP32 vertragen nur 3,3 V) |
| GND | GND |
| TXD (Ausgang des Adapters) | RX-Pin, bei der Platine ESP32_Relay X1 GPIO35 |
| RXD (Eingang des Adapters) | TX-Pin, bei der Platine ESP32_Relay X1 GPIO33 |
| A / B | wie bisher am BMS |

- Bei manchen Adaptern sind TXD und RXD aus Sicht des Gegenübers beschriftet.
  Kommt keine Antwort, die beiden Leitungen tauschen.
- **Pins eintragen:** Ab Firmware 0.3.1 gibt es keine Vorgabe mehr. Ein frisch bespielter
  ESP32 lässt den RS485-Anschluss aus, bis beide Pins eingetragen sind: auf seiner
  Webseite oder nach dem festen Verbinden im Go-Programm unter „Einrichten“. Schon
  gespeicherte Pins bleiben beim Update erhalten.
- **Achtung Relais:** Auf der Platine ESP32_Relay X1 hängt an GPIO16 das Relais, auch bei
  der Ausführung V1.2 mit 7–60 V. Dort RX 35 und TX 33 eintragen, nie 16. Firmware bis
  0.3.0 nahm nach dem ersten Aufspielen 16 und 17 an. Dann kann das Relais klackern und der
  ESP32 immer wieder neu starten. Abhilfe: aktuelle Firmware per Kabel aufspielen.
- Es darf nur ein Gerät am RS485 fragen. Das BSC also vorher abklemmen.
- Refinergy RN150 mit mehreren RS485-Buchsen: Laut Praxistest hängen B und C am selben Bus,
  über den die Akkus auch untereinander reden. A ist davon getrennt und deshalb ruhiger.

### Linux auf den USB-Seriell-Adapter vorbereiten

Nur einmal nötig, Beispiel für Debian, Ubuntu und Mint:

```
sudo apt install python3-venv git
sudo usermod -aG dialout $USER
```

Danach ab- und wieder anmelden, sonst fehlt das Recht auf den Anschluss. Unter Arch
heißt die Gruppe `uucp`. Mit eingestecktem Adapter zeigt `ls /dev/ttyUSB* /dev/ttyACM*`
den Anschluss, meist `/dev/ttyUSB0`. Erscheint er nicht oder verschwindet sofort
wieder, hilft `sudo dmesg | tail`. Steht dort `brltty`, belegt der Dienst für
Braillezeilen den Adapter. Wer keine Braillezeile nutzt, kann das Paket `brltty`
entfernen. Meldet PlatformIO fehlende udev-Regeln, steht die Lösung in der
[PlatformIO-Anleitung](https://docs.platformio.org/en/latest/core/installation/udev-rules.html).

### Firmware übertragen

**Mit der fertigen Datei**, ohne VS Code: `esp32-gateway-….-komplett.bin` aus dem
[neuesten Release](https://github.com/SvenPausH/BMS-Balancer-LAC/releases/latest) laden. Den
USB-Seriell-Adapter anschließen wie unten in Schritt 3, dann:

```
python3 -m venv ~/esptool
~/esptool/bin/pip install esptool==4.8.1
~/esptool/bin/esptool.py --port /dev/ttyUSB0 --baud 460800 write_flash 0x0 esp32-gateway-*-komplett.bin
```

**Selbst gebaut:**

1. In VS Code die Erweiterung **PlatformIO IDE** installieren.
2. Den Ordner `esp32-gateway` öffnen.
3. Einen USB-Seriell-Adapter (3,3-V-Pegel) an den Programmieranschluss des Moduls
   stecken: TX an RX, RX an TX, GND an GND. GPIO0 beim Einschalten auf GND halten
   (Taster IO0), damit der Chip in den Programmiermodus geht.
4. In PlatformIO **Upload** wählen, danach neu starten. Der Anschluss wird von selbst
   gefunden. Sind mehrere da, in `platformio.ini` zum Beispiel
   `upload_port = /dev/ttyUSB0` ergänzen.

Das überschreibt die BSC-Firmware samt Einstellungen. Wer zurück will, sichert vorher den
ganzen Chip: [ESP32 mit BSC-Firmware umstellen](docs/bsc-umflashen.md).

Spätere Versionen spielt das Go-Programm ohne Kabel ein, sobald beide
[fest verbunden](#esp32-fest-verbinden) sind. Ohne feste Verbindung geht es über die Webseite
des Gateways, mit `esp32-firmware-….bin` aus dem Release.

### WLAN einrichten

1. Mit dem WLAN `BMS-Gateway-XXXX` verbinden, Passwort `bmsgateway`.
2. http://192.168.4.1/setup öffnen, Benutzer `admin`, Passwort `bmsgateway`.
3. WLAN, die beiden RS485-Pins und ein eigenes Passwort eintragen, speichern. Die Pins gehen
   auch später im Go-Programm.
4. Die neue IP-Adresse steht im Router. Am besten dort fest vergeben.

Ist das WLAN länger als eine Minute weg, öffnet das Gateway wieder sein eigenes
WLAN. Den Taster IO0 (BOOT) im Betrieb 25 Sekunden halten löscht alle Einstellungen.

## 2. Go-Programm starten

### Mit Docker

Der fertige Container liegt bei GitHub, für PC und Raspberry Pi (64 und 32 Bit). Einen
Ordner anlegen, die [docker-compose.yml](docker-compose.yml) hineinladen und starten:

```
mkdir -p ~/docker/bms-balancer/data
cd ~/docker/bms-balancer
wget https://raw.githubusercontent.com/SvenPausH/BMS-Balancer-LAC/main/docker-compose.yml
docker compose up -d
```

Meldet Docker, dass es `docker compose` nicht kennt, ist noch das ältere Compose
installiert, zum Beispiel bei Debian 12. Dann heißen alle Befehle hier `docker-compose`, mit
Bindestrich. Die Datei ist dieselbe.

Nach einem Neustart des Rechners läuft er von selbst wieder. **Aktualisieren**, im selben
Ordner:

```
docker compose pull
docker compose up -d
```

Fragt das ältere `docker-compose` dabei „Continue with the new image?“ oder bricht es mit
einem Fehler ab, vorher `docker-compose down` aufrufen. Die Daten bleiben dabei erhalten.

**Daten:** Einstellungen, Protokoll und Sicherungen liegen im Ordner `data` neben der
`docker-compose.yml`. Wer den ganzen Ordner sichert, hat alles. Darin stehen auch die
Passwörter für InfluxDB und MQTT im Klartext.

**Rechte:** `data` muss vor dem ersten Start da sein und dem Benutzer gehören, der in der
`docker-compose.yml` unter `user` steht. `1000:1000` ist meist der erste Benutzer des
Rechners, die eigenen Nummern zeigt `id`. Steht im Protokoll (`docker logs bms-balancer`)
„permission denied“, hat Docker den Ordner selbst angelegt. Das behebt:

```
sudo chown -R 1000:1000 data
docker compose restart
```

Wer bei einer bestimmten Version bleiben will, ersetzt in der `docker-compose.yml` das
`latest` durch deren Nummer.

**Vom einzelnen Programm zu Docker wechseln:** das Programm beenden, seinen Ordner `data`
neben die `docker-compose.yml` legen und den Container starten.

**Von der früheren `compose.yaml` umsteigen:** Sie hat die Daten in einem Docker-Volume
abgelegt. So kommen sie in den Ordner `data`, ohne `sudo` im Ordner mit der neuen
`docker-compose.yml` ausgeführt:

```
docker stop bms-balancer-lac-bms-balancer-1
docker cp bms-balancer-lac-bms-balancer-1:/data/. data/
docker rm bms-balancer-lac-bms-balancer-1
docker compose up -d
```

Liegt die alte `compose.yaml` im selben Ordner, muss sie vorher weg, sonst nimmt Docker
weiter diese. Das alte Volume bleibt als Reserve liegen. Läuft alles, löscht es
`docker volume rm bms-balancer-lac_bms-data`.

### Als einzelnes Programm

Dieselbe Datei wie oben ohne `-demo` starten: `./bms-balancer`. Die Einstellungen liegen im
Unterordner `data` des Ordners, aus dem du startest. Zum Aktualisieren das Programm beenden,
die Datei `bms-balancer` durch die aus dem [neuesten Release](https://github.com/SvenPausH/BMS-Balancer-LAC/releases/latest)
ersetzen und wieder starten. Der Ordner `data` bleibt, wie er ist.

Die Oberfläche läuft auf Port 8080. Sie ist nicht verschlüsselt und gehört nur ins
Heimnetz, nicht ins Internet. Passwörter dafür: siehe „Passwortschutz“.

Sie erscheint in der Sprache des Browsers, auf Deutsch oder Englisch, sonst auf Englisch.
Umschalten geht oben rechts, jeder Browser merkt sich seine Wahl. Gespeicherte
Protokolldateien und die Namen in InfluxDB, MQTT und Home Assistant bleiben deutsch
beziehungsweise unverändert. Eine weitere Sprache ist nur eine Datei, siehe
[Anleitung zum Übersetzen](server/internal/app/web/lang/README.md).

## 3. Einrichten

Unter „Einrichten“:

1. IP-Adresse des ESP32 eintragen und auf „Verbinden“ drücken, siehe
   [ESP32 fest verbinden](#esp32-fest-verbinden).
2. **BMS suchen.** Ohne Auswahl probiert das Programm RN150 und PACE PC200 mit allen
   Adressen durch. Andere BMS vorher unter „BMS-Typ“ wählen und unter „RS485-Anschluss des
   ESP32“ die passende Baudrate einstellen. Ohne feste Verbindung steht sie auf der Webseite
   des ESP32 („Einstellungen und Update“).
3. **Balancer suchen**, übernehmen und dem passenden Akku zuordnen. Die Handy-App
   muss dabei geschlossen sein.
4. Alles speichern.

Unter „BMS-Verlauf“ liest das Programm die Einträge, die das RN150 selbst gespeichert hat
(bis zu 500), wie „History records“ in der Gobel-Software: Zeit, Spannung, Strom,
Kapazität, Zellen, Temperaturen, Alarme, Schutz und Störungen. Beim ersten Mal dauert das
einige Minuten, die normale Abfrage läuft dabei weiter. Speichern lässt sich der Verlauf als
CSV-Datei. Der Befehl steht nicht in der Protokollbeschreibung und ist aus der
Gobel-Software abgelesen. Er liest nur.

Gelesene Einträge merkt sich das Programm im Ordner `data`, auch wenn das BMS sie längst
überschrieben hat. „Neue Einträge lesen“ holt nur, was seitdem dazugekommen ist, „Alle neu
lesen“ geht den ganzen Speicher des BMS durch. Wer einem Problem nachgeht, schaltet auf der
Seite „Einmal am Tag von selbst lesen“ ein. Ab Werk ist das aus.

Ebenfalls dort steht, wie lange das Programm gelesene Einträge aufbewahrt: 3 Monate, 1 Jahr
(ab Werk) oder für immer. Ältere löscht es beim nächsten Lesen, aber nie Einträge, die noch
im BMS stehen. Tabelle und CSV-Datei lassen sich auf einen Zeitraum von/bis einschränken.

Unter „BMS-Einstellungen“ liest das Programm alle Einstellungsblöcke des RN150 und
speichert sie auf Wunsch als Textdatei. Die Seite ist aufgeteilt wie die Gobel-Software
(RfnBMS Tools 1.01.02), mit denselben Bezeichnungen und Einheiten. Was die Gobel-Software
nicht zeigt, steht getrennt darunter. „(vermutet)“ heißt: aus Lage und Wert geschlossen,
nicht belegt. Bytes mit unklarer Bedeutung zeigt es roh an.

Auch die Einstellungen merkt sich das Programm. Nach einem Neustart zeigt es die zuletzt
gelesenen und dazu, von wann sie sind. Vom BMS liest es sie nur auf Knopfdruck neu.

Verlauf und Einstellungen gehören zur Seriennummer des BMS, nicht zur Adresse. Wird ein BMS
getauscht oder die Reihenfolge geändert, erscheinen sie weiter beim richtigen Akku. Die
Dateien heißen `bms-verlauf-….json` und `bms-einstellungen-….json`. Darin stehen auch
Seriennummern.

### ESP32 fest verbinden

> Noch neu: Das Verbinden und das Firmware-Update über das Go-Programm klappen an einem echten
> ESP32. WLAN-Wechsel und das Lösen am Gerät sind bisher nur im Emulator geprüft.

Ab Firmware 0.2.0. Das Programm sieht nach, was unter der IP-Adresse antwortet, und fragt:
„Dauerhaft verbinden?“ Dann tauschen beide einen Schlüssel aus. Abtippen muss ihn niemand. Hat
die Webseite des ESP32 ein eigenes Passwort, fragt das Programm danach.

Danach gilt:

- Die Webseite des ESP32 zeigt nur noch an. Einstellungen und Firmware-Update gehen dort nicht
  mehr, und die Datenports nehmen nur noch dieses Go-Programm an.
- WLAN, RS485-Pins, Baudrate und Firmware ändert man im Go-Programm unter „Einrichten“.
- Bekommt der ESP32 eine neue IP-Adresse, meldet er sich selbst beim Go-Programm. Das geht auch
  mit Docker, solange der Server seine Adresse behält. Ändert sich nur die Adresse des Servers,
  lernt der ESP32 sie bei der nächsten Verbindung. Ändern sich beide, die neue Adresse des ESP32
  eintragen und speichern. Der Schlüssel bleibt gültig.
- **WLAN wechseln:** Der ESP32 probiert das neue WLAN erst aus. Erreichen sich beide darüber
  nicht, nimmt er nach spätestens vier Minuten wieder das alte. Das neue WLAN muss dabei schon
  laufen. Ist das alte weg, bevor der ESP32 umgestellt ist, muss man ihn am Gerät lösen.
- **Firmware:** Das Programm sucht einmal am Tag auf GitHub nach neuer Firmware und nach einer
  neuen Version von sich selbst und zeigt beides oben rechts und unter „Einrichten“ an. Das lässt
  sich dort abschalten. Eingespielt wird nur auf Knopfdruck. Wer eine Datei von Hand auswählt,
  sieht vorher deren Version und die laufende und muss bestätigen. Fremde Dateien, zum Beispiel
  von Tasmota, lehnt das Programm ab. Kann sich das Go-Programm
  danach nicht wieder anmelden, kehrt der ESP32 nach fünf Minuten zur alten Firmware zurück.

Der Schlüssel steht in `data/config.json`. Wer den Ordner `data` sichert, sichert ihn mit.

**Lösen** geht im Go-Programm oder am Gerät:

- den Taster BOOT (IO0) **im Betrieb** 10 Sekunden halten und loslassen. Beim Einschalten
  gedrückt, geht der Chip dagegen in den Programmiermodus.
- ohne Taster: fünfmal hintereinander den Strom für etwa 4 Sekunden einschalten, dazwischen
  einige Sekunden aus. Der Taster EN (Reset) wirkt wie Strom aus und an. Läuft der ESP32
  länger als 10 Sekunden, beginnt das Zählen von vorn.

Am Gerät gelöst, gilt auf der Webseite wieder das Standardpasswort `bmsgateway`. WLAN und Pins
bleiben. Im Go-Programm danach auf „Neu verbinden“ drücken.

### Neustarts und SOC-Sprünge

Das Programm meldet auf der Seite „Akkus“, wenn ein BMS neu gestartet ist oder sich der
Ladestand stärker geändert hat, als der gemessene Strom erklärt. Zeitpunkt und Ladestand
davor und danach stehen dauerhaft in `data/bms-ereignisse.jsonl`, die letzten 50 in der
Oberfläche.

Einen Neustart erkennt es beim RN150 an zwei von drei Anzeichen innerhalb einer Minute:
keine Antwort, „Daten ungültig“ bei den Messwerten, beide Stromgrenzen auf 0. Fragt das
Programm gerade nicht ab, sieht es auch nichts. Sprünge über eine Lücke von mehr als
10 Minuten meldet es nicht.

### RN150 einstellen

Ab Werk liest das Programm nur. Ändern geht erst, wenn beides eingeschaltet ist:

1. **Hauptschalter:** In der `docker-compose.yml` unter `environment:` die Zeile
   `BMS_WRITE: "yes"` eintragen und `docker-compose up -d` ausführen. Ohne Docker das
   Programm so starten: `BMS_WRITE=yes ./bms-balancer`
2. **Haken je Akku:** Unter „BMS-Einstellungen“ den Akku wählen und „Ändern bei … erlauben“
   ankreuzen.

Danach gibt das Programm die Werte an jedem Akku stufenweise frei:

1. **Uhr stellen.** Das ändert keine Schutzwerte.
2. **SOC-Alarm** (Block „Ladestand niedrig“), sobald die Uhr nachweislich gestellt ist.
3. **Balancing, Spannungs- und Temperaturschutz** mit Alarm, Schutz, Verzögerung,
   Rückkehr und Freigabestrom, sobald der SOC-Alarm geändert und
   richtig zurückgelesen ist.

An einem echten RN150 sind die Uhr, der SOC-Alarm, die Startdifferenz und je ein Alarmwert
der Blöcke Zelle und Akku Über-/Unterspannung sowie Temperatur Laden und Entladen
geschrieben und richtig zurückgelesen. Die Schutzwerte stehen in denselben Blöcken, sind
dort aber noch nicht einzeln geändert worden. Version 0.7.0 nicht zum Schreiben benutzen.

Bei jedem Schreiben liest das Programm den Block frisch, vergleicht ihn mit der Anzeige,
prüft Grenzen und Reihenfolge der Werte, sichert den alten Stand und liest danach den
ganzen Block zurück. In den Stufen 1 und 2 vergleicht es auch die übrigen Einstellungen.
Steht danach etwas Unerwartetes im BMS, sperrt es das Schreiben für diesen Akku.

Die Sicherungen liegen in `data/bms-sicherungen.jsonl`. Gesperrt bleiben Stromgrenzen,
Kurzschlussschutz, Akku-Aufbau, Kommunikation, Wechselrichter, Kalibrierung und alle
Werte mit unklarer Bedeutung.

### Neey-Balancer einstellen

Unter „Neey-Einstellungen“ stehen die Werte jedes Balancers mit ihren Grenzen. So wird
geschrieben:

1. Werte ändern, „Änderungen prüfen“. Die Seite stellt alt und neu gegenüber.
2. „Jetzt in den Balancer schreiben“. Das Programm liest den Balancer frisch aus und
   bricht ab, wenn dort inzwischen etwas anderes steht. Es sichert die alten Werte,
   schreibt nur die geänderten und liest danach zur Kontrolle neu.
3. Das Ergebnis zeigt je Einstellung, was jetzt wirklich im Balancer steht.

Die Sicherungen liegen in `data/neey-sicherungen.jsonl`. Die Seite kann sie wieder ins
Formular laden. Beschreibbar sind GW-/EK-24S4EB und EK-24S10EB, andere Modelle zeigt das
Programm nur an.

### Neeys dauerhaft verbinden

> Noch neu: An einem echten ESP32 mit zwei Neeys klappt das Verbinden, Erfahrung im
> Dauerbetrieb fehlt noch.

Ein Neey nimmt nur eine Bluetooth-Verbindung an. Ab Firmware 0.3.0 hält der ESP32 deshalb alle
eingetragenen Neeys dauerhaft verbunden. Solange die Verbindung steht, kommt niemand sonst mit
der Handy-App an sie heran. Das gilt auch, wenn das Go-Programm gerade nicht läuft. Reißt eine
Verbindung ab, baut der ESP32 sie sofort wieder auf.

- **Handy-App benutzen:** Unter „Neey-Einstellungen“ auf „Bluetooth 10 Minuten freigeben“
  drücken. So lange liest das Programm keine Neey-Werte. Danach verbindet der ESP32 von selbst
  wieder, mit „Jetzt wieder verbinden“ auch früher. Vorher die Handy-App schließen.
- **Bis zu vier Neeys** hält ein ESP32 dauerhaft. Bei mehr als vier hält er die ersten drei und
  liest die übrigen abwechselnd. Diese sind dazwischen frei.
- **Kein vollständiger Schutz:** Ohne Strom, beim Neustart des ESP32 und direkt nach einem
  Abriss sind die Neeys kurz frei.
- **Zweiter ESP32:** Zwei ESP32 können denselben Neey nicht gleichzeitig halten. Beim Umzug auf
  einen anderen ESP32 gibt das Programm die Neeys am alten frei, sofern es ihn noch erreicht.
  Sonst den alten ausschalten.

Mit älterer Firmware liest das Programm wie bisher: verbinden, lesen, trennen.

## 4. InfluxDB und MQTT

Beides ist unter „Einrichten“ einzeln einschaltbar, mit oder ohne Anmeldung. Der
Status steht direkt darüber. Gespeicherte Passwörter zeigt die Oberfläche nicht mehr
an. Sie stehen unverschlüsselt in `data/config.json`, lesbar nur für den Benutzer,
unter dem das Programm läuft.

### InfluxDB

Unterstützt werden 1.x, 2.x und 3. In 1.x und 2.x muss es die Datenbank oder den
Bucket schon geben, in 1.x zum Beispiel mit:

```
influx -execute 'CREATE DATABASE bms'
```

Ist die Anmeldung in 1.x eingeschaltet, reicht dem Programm ein Benutzer mit
Schreibrecht:

```
CREATE USER bms WITH PASSWORD 'eigenes-passwort'
GRANT WRITE ON bms TO bms
```

Geschrieben wird nur, wenn es neue Werte gibt. Fällt die Datenbank aus, hebt das
Programm bis zu 20 MB Messwerte im Arbeitsspeicher auf und liefert sie nach.

| Measurement | Tags | Felder (Auswahl) |
|---|---|---|
| `bms_pack` | `pack`, `name` | `voltage`, `current`, `power`, `soc`, `soh`, `remaining_ah`, `cycles`, `cell_min`, `cell_max`, `cell_diff`, `charge_mos`, `discharge_mos`, `warnings`, `protections` |
| `bms_cell` | `pack`, `name`, `cell` | `voltage` |
| `bms_temp` | `pack`, `name`, `sensor` | `temperature` |
| `bms_event` | `pack`, `kind` (`restart`, `soc_jump`) | `text`, `soc_before`, `soc_after`, `remaining_before_ah`, `remaining_after_ah` |
| `neey` | `pack`, `name`, `mac` | `voltage`, `current`, `balancing`, `status`, `temperature_1`, `cell_diff` |
| `neey_cell` | `pack`, `name`, `mac`, `cell` | `voltage`, `resistance` (Ohm) |

Beispiel für Grafana mit InfluxQL, alle Zellspannungen von Akku 1:

```
SELECT mean("voltage") FROM "bms_cell" WHERE "pack" = '1' AND $timeFilter GROUP BY time($__interval), "cell" fill(none)
```

Neustarts des BMS und SOC-Sprünge lassen sich in Grafana als Markierung („Annotation“)
über jede Kurve legen, mit `text` als Textfeld:

```
SELECT "text" FROM "bms_event" WHERE $timeFilter
```

Ein neuer Name für einen Akku beginnt in Grafana eine neue Linie. Wer über `pack`
statt über `name` auswertet, merkt davon nichts.

### MQTT

| Thema | Inhalt |
|---|---|
| `bms-balancer/pack/1` | alle Werte des Akkus mit Adresse 1 als JSON |
| `bms-balancer/neey/aabbccddeeff` | alle Werte dieses Balancers als JSON |
| `bms-balancer/status` | `online` oder `offline` |

Der Anfang `bms-balancer` ist einstellbar. Der Broker eines Victron Cerbo GX geht
auch. Themen mit `N/`, `R/` und `W/` lehnt das Programm ab, weil sie der
Victron-Anlage gehören. Ist am Cerbo das Netzwerkprofil „Secured“ oder „Weak“
eingestellt, braucht es TLS, Port 8883, einen beliebigen Benutzernamen, das dort
gesetzte Passwort und den Haken für selbst signierte Zertifikate
([Quelle](https://community.victronenergy.com/t/cerbo-mqtt-webui-network-security-profile-configuration/34112)).

### Home Assistant

Mit dem Haken „Akkus und Neeys in Home Assistant anlegen“ unter „6. MQTT“ erscheinen
alle Geräte mit ihren Messwerten von selbst in Home Assistant (MQTT Discovery). Der
Haken ist normalerweise aus.

1. In Home Assistant die Integration „MQTT“ einrichten. Wer noch keinen Broker hat,
   nimmt zum Beispiel das Add-on „Mosquitto broker“.
2. Hier unter „6. MQTT“ denselben Broker eintragen, beide Haken setzen, speichern.
3. Jeder Akku und jeder Neey steht danach als Gerät unter „Einstellungen“,
   „Geräte & Dienste“, „MQTT“.

- **Nur Anzeige:** Schalten oder einstellen lässt sich aus Home Assistant nichts.
- **Vorzeichen:** Beim RN150 sind Strom und Leistung beim Entladen negativ.
- **Nicht verfügbar:** So zeigt Home Assistant die Werte, wenn das Programm nicht läuft
  oder ein Gerät einige Minuten nicht antwortet (mindestens 2 Minuten, bei
  längeren Abständen mehr).
- **Haken wieder aus:** Die Geräte verschwinden aus Home Assistant. Ist der Broker dabei
  nicht erreichbar, bleiben sie stehen und lassen sich dort von Hand löschen.
- Der Anfang der Discovery-Themen muss in Home Assistant auf der Vorgabe
  `homeassistant` stehen. Das „Thema“ hier darf davon abweichen.

## 5. Passwortschutz

Ohne Einstellung ist alles offen. Der Schutz hat zwei unabhängige Teile.

**Oberfläche** („Einrichten“, Punkt 7): Ansehen und Konfigurieren lassen sich einzeln
mit einem Passwort schützen, auch mit verschiedenen. Das Passwort zum Konfigurieren
erlaubt auch das Ansehen. Ist nur das Ansehen geschützt, darf jeder Angemeldete auch
konfigurieren. Gespeichert werden nur Prüfwerte (PBKDF2). Passwort vergessen: das
Programm beenden, einmal mit `-reset-password` starten (und demselben `-data`, falls
verwendet), danach normal starten. Mit Docker im Ordner mit der `docker-compose.yml`:

```
docker compose run --rm bms-balancer -reset-password
docker compose restart
```

**ESP32:** Am einfachsten [fest verbinden](#esp32-fest-verbinden), dann ist der Schutz
eingeschaltet. Der Schlüssel geht dabei nie durchs Netz, WLAN-Passwort und Befehle gehen
verschlüsselt. Der Rest dieses Abschnitts gilt nur ohne feste Verbindung.

Von Hand (Firmware ab 0.1.4): Ohne Schlüssel kann jeder im Heimnetz an der Oberfläche
vorbei über die Ports 2485 und 2486 mit BMS und Balancern reden. So wird er
eingerichtet:

1. Auf der Webseite des Gateways unter „Einstellungen und Update“ einen Schlüssel mit
   12 bis 64 Zeichen eintragen. Das Standardpasswort dieser Seite muss dabei durch ein
   eigenes ersetzt werden.
2. Denselben Schlüssel im Go-Programm unter „Einrichten“, Punkt 1 eintragen.

Der Schlüssel geht nur beim Eintragen durchs Netz, bei der Anmeldung nicht. Die Daten
danach sind nicht verschlüsselt. Das schützt gegen fremde Zugriffe, nicht gegen
jemanden, der den Netzwerkverkehr selbst verändern kann.

## Gobel-Software über das Gateway

Die Gobel-Software läuft nur unter Windows. Bis das Go-Programm das Einstellen selbst
kann, lässt sie sich voraussichtlich auch über das Gateway nutzen: „Abfrage
pausieren“ gibt den RS485-Port frei (TCP 2485, transparent). Auf dem Windows-Rechner
braucht es dafür ein Programm, das einen virtuellen COM-Port mit diesem TCP-Port
verbindet. Das ist noch nicht getestet. Der Weg über den bisherigen
USB-RS485-Adapter funktioniert weiter, solange das Gateway pausiert ist.

**Mithören:** Hängt die Gobel-Software über ihren eigenen Adapter am selben RS485 wie der
ESP32, zeichnet „Einrichten“, Punkt 2, „Mithören starten“ ihre Befehle und die Antworten
der BMS auf. Das Programm sendet dabei nichts. Zählt die Anzeige keine Nachrichten der
Gobel-Software, hängt deren Adapter nicht am selben Bus. Der Mitschnitt liegt nur im
Arbeitsspeicher, also vor dem Beenden speichern.

Das geht mit jedem BMS und der Software seines Herstellers. Erklärt werden die Nachrichten
nur beim RN150. Bei anderen BMS stehen die Rohdaten in der Datei, getrennt nach Sendepausen.

Eigene Linux-Werkzeuge kommen so an den Bus:

```
socat pty,link=/tmp/bms,raw tcp:IP-DES-ESP32:2485
```

Das geht nur ohne Schlüssel im ESP32. Dann kann allerdings jeder im selben Netz über
den Port mit dem BMS reden und es auch verstellen.

## Protokoll

Die Seite „Protokoll“ zählt gestörte Abfragen und zeigt die letzten Ereignisse samt
empfangenen Rohdaten. „Protokoll speichern“ liefert alles als Textdatei. Auf der
Festplatte liegt es in `data/protokoll.txt` und wird auf etwa 4 MB begrenzt. Fehler
erscheinen zusätzlich auf der Konsole. Die gespeicherte Datei enthält keine erkannten
Seriennummern, Bluetooth- oder IP-Adressen. In `data/protokoll.txt` selbst stehen sie noch.

## Fehler melden: Debug-Aufzeichnung

Zeigt ein BMS oder Neey-Balancer falsche Werte oder antwortet er nicht, hilft eine
Aufzeichnung, das Programm zu verbessern. Sie hält alle Nachrichten über RS485 und
Bluetooth fest und dazu, was das Programm daraus gelesen hat.

1. Seite „Protokoll“, „Aufzeichnung starten“. Zum Starten ist das Recht zum
   Konfigurieren nötig.
2. Das tun, was nicht klappt: BMS suchen, Akkus ansehen, laden oder entladen. Beim RN150
   auch einmal die BMS-Einstellungen lesen.
3. Genaue Bezeichnung des Geräts, den Fehler und die richtigen Werte aus der App des
   Herstellers eintragen. Ohne Vergleichswerte lässt sich ein Fehler oft nicht finden.
4. „Debug-Datei speichern“, kurz durchsehen und an ein neues
   [Issue auf GitHub](https://github.com/SvenPausH/BMS-Balancer-LAC/issues/new) anhängen.

Nicht in der Datei stehen Passwörter, Schlüssel und eigene Namen der Geräte. Bluetooth-
und IP-Adressen werden durch Nummern ersetzt, Seriennummern und BMS-Passwörter in den
Rohdaten durch `XX`. Bei einem unbekannten BMS kann das Programm eine Seriennummer
übersehen, deshalb bitte vor dem Veröffentlichen hineinsehen.

Die Aufzeichnung endet nach der gewählten Zeit von selbst, ist auf etwa 4 MB begrenzt
und liegt nur im Arbeitsspeicher. Nach einem Neustart des Programms ist sie weg.

## Zuverlässigkeit

- Mehrere Akkus reden am RS485 auch untereinander: Der Hauptakku fragt die
  anderen selbst ab. Das Programm liest diese Antworten mit und fragt nur, was
  dabei fehlt. Eigene Fragen legt es in die Pausen, in denen der Hauptakku nach
  weiteren Akkus sucht. Stoßen zwei Abfragen zusammen, wiederholt es die eigene.
- Hängt die Firmware länger als 90 Sekunden, startet der Watchdog den ESP32 neu.
  Der Grund des letzten Neustarts steht als Klartext auf der Seite "Protokoll".
- Nach 15 Minuten ohne WLAN startet es neu.
- Hat der ESP32 keinen Strom mehr, merkt das Programm das auch am RS485 nach etwa 20 Sekunden
  (ab 0.10.0, vorher bis zu 16 Minuten).

Firmware ab 0.3.2:

- WLAN und Bluetooth teilen sich im ESP32 eine Antenne. Antworten vom RS485 schickt das
  Gateway deshalb gebündelt statt fast Byte für Byte. Mit den Neeys tauscht es sich nur
  alle 150 bis 200 ms aus und wertet erst 10 Sekunden Stille als Abriss.
- Den Grund eines Abrisses schreibt das Go-Programm ins Protokoll.

Firmware ab 0.3.1:

- Ohne eingetragene Pins bleibt der RS485-Anschluss aus.

Firmware ab 0.3.0:

- Bis zu vier Neeys bleiben dauerhaft verbunden. Antwortet ein Neey nicht, versucht es der
  ESP32 in wachsenden Abständen bis 30 Sekunden. Wird der Speicher knapp, baut er keine neue
  Verbindung auf. Hängt das Bluetooth, startet er sich neu. Wie oft eine Verbindung abgerissen
  ist, steht auf seiner Webseite.

Firmware ab 0.2.0:

- Gibt es mehrere Access Points mit demselben WLAN-Namen, nimmt das Gateway den stärksten. Ist
  der Empfang zwei Minuten lang schwächer als -72 dBm, sucht es und wechselt, wenn ein anderer
  mindestens 10 dB stärker ist. Danach sucht es frühestens nach 15 Minuten wieder.

Firmware ab 0.1.5:

- Im Betrieb schreibt das Gateway nichts in den Flash, nur beim Speichern der Einstellungen
  und beim Update. Ab 0.2.0 kommen dazu: zwei kurze Einträge nach jedem Einschalten, die das
  Lösen über den Strom möglich machen (in einem eigenen Bereich, getrennt von den
  Einstellungen), und eine neue Adresse des Go-Programms. Gespeicherte Einstellungen liest es zur Kontrolle zurück.
- Eine über die Webseite eingespielte Firmware läuft zuerst auf Probe. Stürzt sie ab oder
  findet sie das WLAN nicht, kommt beim nächsten Start die vorige zurück. Das klappt nur
  mit dem Bootloader des Gateways, also wenn es einmal per Kabel aufgespielt wurde. Nach dem Update den
  Strom deshalb etwa zwei Minuten lang nicht abschalten.
- Die Statusseite zeigt den größten freien Speicherblock. Liegt er eine Minute lang unter
  10 kB, startet das Gateway geordnet neu.
- Meldet sich 15 Minuten lang weder Go-Programm noch Browser, baut es das WLAN neu auf.

## Entwickeln

```
cd server && go vet ./... && go test ./...
```

Container selbst bauen: `docker build -t ghcr.io/svenpaush/bms-balancer-lac:latest .`

**Neue Version veröffentlichen:** die Nummer in `server/main.go` erhöhen und auf `main`
bringen. GitHub testet dann, baut den Container und legt das Release samt Tag an
(`.github/workflows/release.yml`). Änderungen ohne neue Nummer werden nur getestet. Das Release
enthält immer auch die ESP32-Firmware. Wurde an ihr etwas geändert, vorher `FW_VERSION` in
`esp32-gateway/src/main.cpp` erhöhen, sonst bemerkt das Go-Programm das Update nicht.

Ein neues BMS ist eine Datei in `server/internal/bms`, die `Driver` erfüllt, und
ein Eintrag in `Drivers`. Quellen und Lizenzen: [LIZENZEN.md](LIZENZEN.md).

## Lizenz

Copyright (C) 2026 SvenPausH

BMS-Balancer-LAC steht unter der [GNU General Public License, Version 3](LICENSE). Du darfst
das Programm nutzen, ändern und weitergeben, auch gegen Geld. Wer es weitergibt, auch
verändert, muss den Quellcode unter derselben Lizenz mitgeben. Es gibt keine Garantie, auch
nicht für Schäden an Akkus oder Geräten.

Für die ESP32-Firmware gilt zusätzlich eine [Erlaubnis](esp32-gateway/LICENSE-EXCEPTION.txt):
Sie darf mit den Funk-Bibliotheken von Espressif weitergegeben werden, obwohl es deren
Quellcode nicht gibt. Wer an der Firmware mitarbeitet, stellt seinen Beitrag unter dieselben
Bedingungen.

Übernommene Teile und ihre Lizenzen stehen in [LIZENZEN.md](LIZENZEN.md).
