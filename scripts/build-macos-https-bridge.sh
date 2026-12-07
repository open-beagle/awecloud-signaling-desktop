#!/bin/bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

if [ "$(uname -s)" != "Darwin" ]; then
    echo "This helper must be built on macOS" >&2
    exit 1
fi

ARCH="$(go env GOARCH)"
OUTPUT="${1:-${ROOT_DIR}/build/bin/beagle-signal.https-bridge-darwin-${ARCH}}"
mkdir -p "$(dirname "$OUTPUT")"
CGO_ENABLED=1 go build -trimpath -ldflags='-s -w' -o "$OUTPUT" ./cmd/httpsbridge
echo "$OUTPUT"
