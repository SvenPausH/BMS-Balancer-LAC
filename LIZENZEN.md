# Quellen und Lizenzen

BMS-Balancer-LAC, Copyright (C) 2026 SvenPausH, steht unter der GNU General Public
License, Version 3. Text: `LICENSE`.

Die folgenden Quellen behalten ihre eigenen Lizenzen. MIT, BSD und Apache-2.0 erlauben die
Verwendung in einem Programm unter GPL v3, solange ihre Hinweise erhalten bleiben.

- **bsc_fw** (github.com/shining-man/bsc_fw, MIT, Copyright (c) 2022 tobias; Treiber
  `GobelBms.cpp` und `GobelBms_PC200.cpp` Copyright (c) 2023 dirk): Grundlage für
  `server/internal/bms/pace.go` und Hinweise für `rn.go`. Text: `lizenzen/bsc_fw-MIT.txt`.
  Ebenso Grundlage, in Go neu umgesetzt: `JbdBms.cpp` (`jbd.go`), `JkBms.cpp` und
  `JkInverterBms.cpp` (`jk.go`), `SeplosBms.cpp` und `SylcinBms.cpp` (`seplos.go`),
  `SeplosBmsV3.cpp` (`seplosv3.go`), `DalyBms.cpp` (`daly.go`), alle Copyright (c) 2022
  tobias, `JkInverterBms.cpp` und `SeplosBmsV3.cpp` auch 2024 tobias, `SylcinBms.cpp`
  auch Copyright (c) 2023 nsc2001. Ebenso `Pylontech.cpp` (`pylontech.go`, Copyright (c)
  2022 tobias), ergänzt nach der Protokollbeschreibung von Pylontech (RS485, V3.3), aus der
  auch die Beispieldaten im Test stammen. Die Textausgabe der
  Console (`pylonconsole.go`) ist selbst geschrieben, nach veröffentlichten Ausgaben echter
  Akkus und der Anleitung der ESPHome-Komponente `pylontech`, ohne deren Code. Die Beispieldaten für Sylcin in
  `server/internal/bms/drivers_test.go` stammen aus `SylcinBms.cpp`.
- **Gobel-Power-RN-BMS-RS485-ModBus** (github.com/fancyui, Apache-2.0): Beschreibung
  und Beispieldaten des RN-Protokolls. Text: `lizenzen/Apache-2.0.txt`.
- **esphome-jk-bms** (github.com/syssi, Apache-2.0): Feldaufbau der Neey-Balancer und
  Schreibbefehle, Mitschnitte in `server/internal/neey/*_test.go`, in Go neu umgesetzt.
  Text: `lizenzen/Apache-2.0.txt`.
- **esphome-jk-bms, esphome-jbd-bms, esphome-seplos-bms, esphome-daly-bms** (alle
  github.com/syssi, Apache-2.0): Feldaufbau der Protokolle zum Abgleich; Mitschnitte und
  Beispiele aus deren Beschreibungen in `server/internal/bms/drivers_test.go`.
  Text: `lizenzen/Apache-2.0.txt`.
- **Go** (Laufzeit und Standardbibliothek, BSD mit drei Klauseln) steckt im fertigen
  Programm. Text im Release und im Container: `lizenzen/Go-LICENSE.txt`.
- **Fertige ESP32-Firmware**: Beim Bauen kommen **NimBLE-Arduino** (Apache-2.0),
  **Arduino-Core für den ESP32** (LGPL-2.1 oder später, einzelne Teile Apache-2.0 und MIT)
  und **ESP-IDF** (Apache-2.0, einzelne Teile BSD und MIT) dazu. Die Funk-Bibliotheken von
  Espressif darin stehen ebenfalls unter Apache-2.0, es gibt sie aber nur fertig übersetzt.
  Dafür hat die Firmware eine Zusatzerlaubnis zur GPL v3:
  `esp32-gateway/LICENSE-EXCEPTION.txt`. Hinweise und Quellen: `lizenzen/esp32-firmware.txt`,
  Text der LGPL: `lizenzen/LGPL-2.1.txt`, im Release zusammen in
  `esp32-firmware-lizenzen.tar.gz`.
