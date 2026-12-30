#!/bin/sh
# Baut die ESP32-Firmware nach dist/. Braucht: pip install platformio esptool
set -eu
cd "$(dirname "$0")/.."
version=$(sed -n 's/^#define FW_VERSION "\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)"$/\1/p' esp32-gateway/src/main.cpp)
[ -n "$version" ] || { echo "keine Version der Form 1.2.3 in esp32-gateway/src/main.cpp gefunden" >&2; exit 1; }
pio run -d esp32-gateway
build=esp32-gateway/.pio/build/gateway
core=${PLATFORMIO_CORE_DIR:-$HOME/.platformio}/packages/framework-arduinoespressif32
mkdir -p dist
# Für das Update über das Go-Programm oder die Webseite des ESP32
cp "$build/firmware.bin" "dist/esp32-firmware-$version.bin"
# Für das erste Aufspielen per Kabel ab Adresse 0
python3 -m esptool --chip esp32 merge_bin --flash_mode dio --flash_freq 40m --flash_size 4MB \
  -o "dist/esp32-gateway-$version-komplett.bin" \
  0x1000 "$build/bootloader.bin" 0x8000 "$build/partitions.bin" \
  0xe000 "$core/tools/partitions/boot_app0.bin" 0x10000 "dist/esp32-firmware-$version.bin"
# Das Go-Programm erkennt die Datei an diesem Text.
grep -aq "BMS-GATEWAY-FIRMWARE=$version" "dist/esp32-firmware-$version.bin"
name=esp32-firmware-lizenzen
mkdir "dist/$name"
cp LICENSE esp32-gateway/LICENSE-EXCEPTION.txt LIZENZEN.md lizenzen/esp32-firmware.txt \
  lizenzen/Apache-2.0.txt lizenzen/LGPL-2.1.txt "dist/$name/"
tar -C dist --owner=0 --group=0 --numeric-owner -czf "dist/$name.tar.gz" "$name"
rm -r "dist/$name"
ls -l dist
