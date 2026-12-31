# ESP32 mit BSC-Firmware auf das Gateway umstellen (Linux)

Die Anleitung sichert zuerst den ganzen Chip. Damit lässt sich das BSC samt Einstellungen
jederzeit zurückspielen. Geprüft sind Speicheraufteilung und Dateien, nicht der Ablauf an
einem Chip mit BSC.

## Vorher prüfen

| Frage | Passt | Passt nicht |
|---|---|---|
| Chip | ESP32 (WROOM-32, WROOM-32E) mit mindestens 4 MB Flash | ESP32-S3, zum Beispiel LilyGO T-Connect |
| RS485-Wandler | schaltet die Richtung selbst um (Anschlüsse VCC, GND, TXD, RXD) | hat DE/RE-Anschlüsse, die am ESP32 hängen: Das kann die Firmware bisher nicht |
| Pins | siehe Tabelle unten, auf der Webseite des Gateways einstellbar | |

Pins der BSC-Hardware laut [Quellcode](https://github.com/shining-man/bsc_fw/blob/main/include/defines.h):

| Schnittstelle im BSC | RX | TX | Richtung (DE/RE) |
|---|---|---|---|
| Serial 0 | 16 | 17 | 18 |
| Serial 1 | 23 | 25 | 2 |
| Serial 2 | 35 | 33 | 3 (Senden), 32 (Empfangen) |

Die passenden Pins trägst du nach dem Aufspielen unter `/setup` ein. Bis dahin bleibt der
RS485-Anschluss aus (ab Firmware 0.3.1).

**Platine ESP32_Relay X1** (ein Relais, zum Beispiel V1.2 mit 7–60 V): An GPIO16 hängt das
Relais, Serial 0 ist dort also nicht nutzbar. Es passt Serial 2 mit RX 35 und TX 33. Für die
erste Übertragung keine Firmware bis 0.3.0 nehmen: Sie benutzt GPIO16 sofort, das Relais kann
klackern und der ESP32 immer wieder neu starten.

Das Gateway steuert kein Relais und kein CAN. Wer das BSC dafür nutzt, darf es nicht ersetzen.

## 1. Vorbereiten

1. Im BSC die Einstellungen exportieren, als zusätzliche Sicherung.
2. Den Stecker am RS485 des BMS stecken lassen, wenn es geht. Beim Umstecken am laufenden Akku
   ist ein RN150 schon einmal neu gestartet und zeigte danach einen falschen Ladestand.
3. Die Stromversorgung des ESP32 vom Akku trennen, **bevor** der USB-Adapter dran ist. Nie
   beide Versorgungen gleichzeitig anschließen.
4. USB-Seriell-Adapter mit 3,3-V-Pegel anschließen: TX an RX, RX an TX, GND an GND. Hat die
   Platine einen eigenen USB-Anschluss, reicht das USB-Kabel.
5. Über die Masse ist der Laptop mit dem Minuspol des Akkus verbunden. Den Laptop deshalb
   während der Arbeit im Akkubetrieb lassen, ohne Netzteil.

Werkzeug einmalig installieren:

```
sudo apt install python3-venv
python3 -m venv ~/esptool
~/esptool/bin/pip install esptool==4.8.1
```

Den Chip in den Programmiermodus bringen: Taster IO0 halten, einschalten oder kurz EN drücken,
IO0 loslassen. Vor jedem der folgenden Befehle wiederholen, falls „Failed to connect“ kommt.

## 2. Chip prüfen

```
~/esptool/bin/esptool.py --port /dev/ttyUSB0 flash_id
```

Dort muss `Chip is ESP32` und `Detected flash size: 4MB` stehen. Bei 8 oder 16 MB in
Schritt 3 statt `0x400000` den Wert `0x800000` oder `0x1000000` nehmen.

## 3. BSC sichern

Zweimal auslesen und vergleichen, je Durchgang etwa zwei Minuten:

```
~/esptool/bin/esptool.py --port /dev/ttyUSB0 --baud 460800 read_flash 0 0x400000 bsc-1.bin
~/esptool/bin/esptool.py --port /dev/ttyUSB0 --baud 460800 read_flash 0 0x400000 bsc-2.bin
cmp bsc-1.bin bsc-2.bin && echo "Sicherung ist gut"
```

Erst weitermachen, wenn „Sicherung ist gut“ erscheint. Bei Abbrüchen `--baud 115200` nehmen.
Die Datei enthält das WLAN-Passwort, also nicht weitergeben.

## 4. Gateway aufspielen

`esp32-gateway-…-komplett.bin` aus dem
[neuesten Release](https://github.com/SvenPausH/BMS-Balancer-LAC/releases/latest) in den Ordner laden.

```
~/esptool/bin/esptool.py --port /dev/ttyUSB0 --baud 460800 erase_flash
~/esptool/bin/esptool.py --port /dev/ttyUSB0 --baud 460800 write_flash 0x0 esp32-gateway-*-komplett.bin
```

Am Ende muss `Hash of data verified.` stehen. Die Datei enthält Bootloader,
Speicheraufteilung und Firmware. `esp32-firmware-….bin` ist nur für das Update über die
Webseite und gehört nicht an die Adresse 0.

## 5. Einrichten

1. USB-Adapter abziehen, dann erst die normale Stromversorgung wieder anschließen.
2. Mit dem WLAN `BMS-Gateway-XXXX` verbinden, Passwort `bmsgateway`, und
   http://192.168.4.1/setup öffnen (Benutzer `admin`, Passwort `bmsgateway`).
3. WLAN, Pins, 9600 Baud und ein eigenes Passwort eintragen. Den Schlüssel nur, wenn er auch
   im Go-Programm steht.
4. Ein bisheriges Test-Gateway vom RS485 trennen oder ausschalten.
5. Im Go-Programm unter „Einrichten“ die Adresse des neuen ESP32 eintragen und speichern.
   Akkus und Balancer bleiben eingerichtet.

## Zurück zum BSC

```
~/esptool/bin/esptool.py --port /dev/ttyUSB0 --baud 460800 write_flash 0x0 bsc-1.bin
```

Danach laufen Firmware, WLAN und Einstellungen wieder wie zum Zeitpunkt der Sicherung.

## Ohne USB über die BSC-Webseite

Die Speicheraufteilung passt: Das Gateway braucht 1,07 MiB, das BSC hat je Firmware 1,5 MiB
Platz (neuere Aufteilung: 1,69 MiB). `esp32-firmware-….bin` ließe sich also unter
`http://<Adresse des BSC>/settings/webota/` hochladen. Zurück ginge es mit der OTA-Datei des
BSC über die Webseite des Gateways.

Trotzdem besser per Kabel. Der Bootloader des BSC bleibt bei diesem Weg auf dem Chip, und er
beherrscht den Rückfall auf die alte Firmware nicht: Stürzt das Gateway beim Start ab, versucht
er es endlos weiter (im Emulator so geprüft), und dann hilft nur noch USB. Das gilt auch für
alle späteren Updates über die Webseite. Außerdem gibt es vorher keine vollständige Sicherung.
Beim Aufspielen per Kabel kommt der passende Bootloader mit, danach funktioniert der Rückfall.
