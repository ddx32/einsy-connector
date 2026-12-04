#!/bin/sh
# Lays out this machine's release of the module in bin/release: module.yaml,
# this platform's binary and checksums.txt, which is what
# `prusa-connect-local module add -from` and core.modules_local read.
# GOOS and GOARCH in the environment cross-build, e.g. GOOS=linux GOARCH=arm.
set -e

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

OUT=${1:-bin/release}
BINARY="einsy_$(go env GOOS)_$(go env GOARCH)$(go env GOEXE)"
BUNDLE=bin/bundle

mkdir -p bin "$BUNDLE"
cp module.yaml "$BUNDLE"/
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "bin/$BINARY" .
sh .core/extensions/scripts/pack-release.sh "$BUNDLE" "bin/$BINARY" "$OUT"
echo "OK    $OUT"
