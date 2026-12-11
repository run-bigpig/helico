#!/bin/sh
set -eu

repo=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
cd "$repo"
arch=${1:-$(go env GOARCH)}
case "$arch" in
  amd64|arm64) ;;
  *) echo "Supported Linux architectures: amd64, arm64" >&2; exit 2 ;;
esac

mkdir -p bin
stage=$(mktemp -d "$repo/bin/.helico-bridge.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
bundle="$stage/helico-bridge-linux-$arch"
mkdir -p "$bundle/www"
cp build/remote-access/README.md build/remote-access/Dockerfile "$bundle/"

if [ -n "${PNPM:-}" ]; then
  "$PNPM" --filter @helico/mobile-wails run build:web
else
  corepack pnpm --filter @helico/mobile-wails run build:web
fi
test -s packages/mobile-wails/frontend/dist-web/index.html
cp -R packages/mobile-wails/frontend/dist-web/. "$bundle/www/"
GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -o "$bundle/helico-bridge" ./cmd/helico-bridge

archive="helico-bridge-linux-$arch.tar.gz"
tar -C "$stage" -czf "$stage/$archive" "helico-bridge-linux-$arch"
mv "$stage/$archive" "$repo/bin/$archive"
printf '%s\n' "$repo/bin/$archive"
