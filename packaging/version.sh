#!/bin/sh
# Gibt die Versionsnummer aus server/main.go aus. Nur dort wird sie gepflegt.
set -eu
v=$(sed -n 's/^var version = "\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)"$/\1/p' "$(dirname "$0")/../server/main.go")
[ -n "$v" ] || { echo "keine Version der Form 1.2.3 in server/main.go gefunden" >&2; exit 1; }
echo "$v"
