#!/bin/bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

if [ "$(uname -s)" != "Darwin" ]; then
    echo "macOS is required" >&2
    exit 1
fi
if [ "${LOCAL_TEST_BUILD:-false}" != "true" ]; then
    echo "This script is only for local test builds. Use package-macos-distribution.sh for a reviewed internal release." >&2
    exit 1
fi

ARCH="$(go env GOARCH)"
MACH_ARCH="$ARCH"
if [ "$ARCH" = "amd64" ]; then MACH_ARCH="x86_64"; fi
FORMAL_VERSION="$(tr -d '\r\n' < version)"
BUILD_VERSION="${BUILD_VERSION:-${FORMAL_VERSION}-local-bridge}"
PKG_VERSION="${PKG_VERSION:-${FORMAL_VERSION#v}}"
APP_ZIP="${1:-$ROOT_DIR/build/bin/awecloud-signaling-desktop.zip}"
OUTPUT="${2:-$ROOT_DIR/build/bin/signal_desktop-${BUILD_VERSION}-darwin-${ARCH}-local.pkg}"
if [ ! -f "$APP_ZIP" ] || [ -L "$APP_ZIP" ]; then
    echo "Expected App zip is missing or is a symlink: $APP_ZIP" >&2
    exit 1
fi
if [[ ! "$BUILD_VERSION" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || [[ ! "$PKG_VERSION" =~ ^[0-9]+(\.[0-9]+)*$ ]]; then
    echo "Invalid local build or package version" >&2
    exit 1
fi

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT
mkdir -p "$WORK_DIR/extracted" "$WORK_DIR/payload/Applications" "$WORK_DIR/payload/Library/PrivilegedHelperTools" "$WORK_DIR/payload/Library/LaunchDaemons"
ditto -x -k "$APP_ZIP" "$WORK_DIR/extracted"
APP="$WORK_DIR/extracted/Signal Desktop.app"
if [ ! -d "$APP" ] || [ -L "$APP" ]; then
    echo "App zip does not contain the expected bundle" >&2
    exit 1
fi
ACTUAL_VERSION="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$APP/Contents/Info.plist")"
ACTUAL_BUILD="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleVersion' "$APP/Contents/Info.plist")"
ACTUAL_LABEL="$(/usr/libexec/PlistBuddy -c 'Print :SignalBuildLabel' "$APP/Contents/Info.plist")"
ACTUAL_ID="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$APP/Contents/Info.plist")"
if [ "$ACTUAL_BUILD" != "$PKG_VERSION" ] || [ "$ACTUAL_LABEL" != "$BUILD_VERSION" ] || [ "$ACTUAL_ID" != "com.awecloud.signaling.desktop" ] ||
   { [ -n "${INTERNAL_BUILD_NUMBER:-}" ] && [ "$ACTUAL_VERSION" != "${FORMAL_VERSION#v}" ]; }; then
    echo "App identity/version does not match the requested local package" >&2
    exit 1
fi
if [ "$(lipo -archs "$APP/Contents/MacOS/awecloud-signaling-desktop")" != "$MACH_ARCH" ]; then
    echo "App architecture does not match the requested package" >&2
    exit 1
fi
codesign --verify --deep --strict "$APP"
MAC_UPDATER="$APP/Contents/Resources/signal-mac-updater"
if [ ! -f "$MAC_UPDATER" ] || [ -L "$MAC_UPDATER" ] ||
   [ "$(lipo -archs "$MAC_UPDATER")" != "$MACH_ARCH" ]; then
    echo "App bundle does not contain its architecture-matched update coordinator" >&2
    exit 1
fi
codesign --verify --strict "$MAC_UPDATER"
ditto "$APP" "$WORK_DIR/payload/Applications/Signal Desktop.app"

HELPER="$WORK_DIR/payload/Library/PrivilegedHelperTools/com.open-beagle.signal-https-bridge"
HELPER_SOURCE="$APP/Contents/Resources/https-bridge/com.open-beagle.signal-https-bridge"
PLIST_SOURCE="$APP/Contents/Resources/https-bridge/com.open-beagle.signal-https-bridge.plist"
REPAIR_SOURCE="$APP/Contents/Resources/https-bridge/repair-https-bridge.sh"
if [ ! -f "$HELPER_SOURCE" ] || [ -L "$HELPER_SOURCE" ] || [ ! -f "$PLIST_SOURCE" ] || [ -L "$PLIST_SOURCE" ] ||
   [ ! -f "$REPAIR_SOURCE" ] || [ -L "$REPAIR_SOURCE" ]; then
    echo "App bundle does not contain its version-matched HTTPS bridge" >&2
    exit 1
fi
cmp "$ROOT_DIR/packaging/macos/com.open-beagle.signal-https-bridge.plist" "$PLIST_SOURCE"
cmp "$ROOT_DIR/packaging/macos/repair-https-bridge.sh" "$REPAIR_SOURCE"
bash -n "$REPAIR_SOURCE"
codesign --verify --strict "$HELPER_SOURCE"
ditto "$HELPER_SOURCE" "$HELPER"
if [ "$(lipo -archs "$HELPER")" != "$MACH_ARCH" ]; then
    echo "Helper architecture does not match the requested package" >&2
    exit 1
fi
codesign --verify --strict "$HELPER"
install -m 0644 "$PLIST_SOURCE" "$WORK_DIR/payload/Library/LaunchDaemons/com.open-beagle.signal-https-bridge.plist"
plutil -lint "$WORK_DIR/payload/Library/LaunchDaemons/com.open-beagle.signal-https-bridge.plist"

DNS_LABEL="com.open-beagle.signal-dns-helper"
DNS_SOURCE="$APP/Contents/Resources/dns-helper/$DNS_LABEL"
DNS_PLIST_SOURCE="$APP/Contents/Resources/dns-helper/$DNS_LABEL.plist"
if [ ! -f "$DNS_SOURCE" ] || [ -L "$DNS_SOURCE" ] || [ ! -f "$DNS_PLIST_SOURCE" ] || [ -L "$DNS_PLIST_SOURCE" ]; then
    echo "App bundle does not contain its DNS helper" >&2
    exit 1
fi
cmp "$ROOT_DIR/packaging/macos/$DNS_LABEL.plist" "$DNS_PLIST_SOURCE"
if [ "$(lipo -archs "$DNS_SOURCE")" != "$MACH_ARCH" ]; then
    echo "DNS helper architecture does not match the requested package" >&2
    exit 1
fi
codesign --verify --strict "$DNS_SOURCE"
ditto "$DNS_SOURCE" "$WORK_DIR/payload/Library/PrivilegedHelperTools/$DNS_LABEL"
install -m 0644 "$DNS_PLIST_SOURCE" "$WORK_DIR/payload/Library/LaunchDaemons/$DNS_LABEL.plist"
plutil -lint "$WORK_DIR/payload/Library/LaunchDaemons/$DNS_LABEL.plist"

RECOVERY_SOURCE="$ROOT_DIR/scripts/restore-macos-local-installer-backup.sh"
RECOVERY_DIR="$WORK_DIR/payload/Library/Application Support/Signal Desktop/Recovery"
if [ ! -f "$RECOVERY_SOURCE" ] || [ -L "$RECOVERY_SOURCE" ]; then
    echo "The local installer recovery tool is missing or symlinked" >&2
    exit 1
fi
bash -n "$RECOVERY_SOURCE"
mkdir -p "$RECOVERY_DIR"
install -m 0755 "$RECOVERY_SOURCE" "$RECOVERY_DIR/restore-macos-local-installer-backup.sh"

mkdir -p "$(dirname "$OUTPUT")"
pkgbuild \
    --root "$WORK_DIR/payload" \
    --component-plist "$ROOT_DIR/packaging/macos/signal-desktop-components.plist" \
    --scripts "$ROOT_DIR/packaging/macos/pkg-scripts" \
    --identifier "com.open-beagle.signal-desktop.local-bridge" \
    --version "$PKG_VERSION" \
    --install-location / \
    --ownership recommended \
    "$WORK_DIR/unsigned.pkg"
bash scripts/test-macos-pkg-layout.sh "$WORK_DIR/unsigned.pkg"
mv "$WORK_DIR/unsigned.pkg" "$OUTPUT"
pkgutil --check-signature "$OUTPUT" || true
shasum -a 256 "$APP_ZIP" "$OUTPUT"
echo "Local-only unsigned installer: $OUTPUT"
