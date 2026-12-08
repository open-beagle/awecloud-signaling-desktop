#!/bin/bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

if [ "$(uname -s)" != "Darwin" ]; then
    echo "This internal builder requires macOS" >&2
    exit 1
fi
INTERNAL_BUILD_NUMBER="${1:-}"
ARCH="${2:-arm64}"
if [ "$ARCH" != "arm64" ] && [ "$ARCH" != "amd64" ]; then
    echo "Supported architectures: arm64, amd64" >&2
    exit 1
fi
if [[ ! "$INTERNAL_BUILD_NUMBER" =~ ^[1-9][0-9]*$ ]] || [ "$INTERNAL_BUILD_NUMBER" -le 5 ]; then
    echo "Usage: bash scripts/build-macos-internal-update.sh <incrementing-build-number-greater-than-5> [arm64|amd64]" >&2
    exit 1
fi
FORMAL_VERSION="$(tr -d '\r\n' < version)"
if ! [[ "$FORMAL_VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "Invalid formal version file" >&2
    exit 1
fi

export LOCAL_TEST_BUILD=true
export RELEASE_ARTIFACTS=false
export RELEASE_PACKAGE_ONLY=false
export INTERNAL_BUILD_NUMBER
export PLATFORMS="darwin/${ARCH}"
export GOARCH="$ARCH"
export BUILD_VERSION="$FORMAL_VERSION"
OUTPUT="build/bin/signal_desktop-1.0.${INTERNAL_BUILD_NUMBER}-darwin-${ARCH}-internal-unsigned.pkg"
ZIP_OUTPUT="build/bin/signal_desktop-1.0.${INTERNAL_BUILD_NUMBER}-darwin-${ARCH}-internal.zip"
if [ -e "$OUTPUT" ] || [ -e "$ZIP_OUTPUT" ]; then
    echo "Refusing to overwrite existing internal build: $OUTPUT or $ZIP_OUTPUT" >&2
    exit 1
fi
bash scripts/build.sh

BUILD_VERSION="1.0.${INTERNAL_BUILD_NUMBER}"
PKG_VERSION="$BUILD_VERSION"
export BUILD_VERSION PKG_VERSION
bash scripts/package-macos-local-installer.sh build/bin/awecloud-signaling-desktop.zip "$OUTPUT"
cp build/bin/awecloud-signaling-desktop.zip "$ZIP_OUTPUT"
echo "Internal build ${BUILD_VERSION}; formal version file remains ${FORMAL_VERSION}"
