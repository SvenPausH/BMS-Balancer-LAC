#!/bin/sh
# Baut die Downloads eines Releases nach dist/.
set -eu
cd "$(dirname "$0")/.."
rm -rf dist
mkdir dist

for arch in amd64 arm64 armv7; do
  name=bms-balancer-linux-$arch
  mkdir "dist/$name"
  (
    cd server
    CGO_ENABLED=0 GOOS=linux GOARCH=${arch%v7} GOARM=7 \
      go build -trimpath -ldflags "-s -w" -o "../dist/$name/bms-balancer" .
  )
  cp -r LICENSE LIZENZEN.md lizenzen "dist/$name/"
  cp "$(go env GOROOT)/LICENSE" "dist/$name/lizenzen/Go-LICENSE.txt"
  tar -C dist --owner=0 --group=0 --numeric-owner -czf "dist/$name.tar.gz" "$name"
  rm -r "dist/$name"
done
cd dist
sha256sum -- *.tar.gz > SHA256SUMS
cat SHA256SUMS
