# Quellen und Lizenzen

- **bsc_fw** (github.com/shining-man/bsc_fw, MIT, Copyright (c) 2022 tobias; Treiber
  `GobelBms.cpp` und `GobelBms_PC200.cpp` Copyright (c) 2023 dirk): Grundlage für
  `server/internal/bms/pace.go` und Hinweise für `rn.go`. Text: `lizenzen/bsc_fw-MIT.txt`.
  Ebenso Grundlage, in Go neu umgesetzt: `JbdBms.cpp` (`jbd.go`), `JkBms.cpp` und
  `JkInverterBms.cpp` (`jk.go`), `SeplosBms.cpp` und `SylcinBms.cpp` (`seplos.go`),
  `SeplosBmsV3.cpp` (`seplosv3.go`), `DalyBms.cpp` (`daly.go`), alle Copyright (c) 2022
  tobias, `JkInverterBms.cpp` und `SeplosBmsV3.cpp` auch 2024 tobias, `SylcinBms.cpp`
  auch Copyright (c) 2023 nsc2001. Die Beispieldaten für Sylcin in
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
- **NimBLE-Arduino** (Apache-2.0) wird beim Bauen der Firmware geladen.
