#!/bin/bash
# Build a complete internal installer for first-time macOS users.
# The App is ad-hoc signed for integrity; the PKG is not Apple notarized.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

if [ "$(uname -s)" != "Darwin" ] || [ "${LOCAL_TEST_BUILD:-false}" = "true" ]; then
    echo "macOS distribution requires macOS and cannot use LOCAL_TEST_BUILD." >&2
    exit 1
fi

VERSION="${BUILD_VERSION:?BUILD_VERSION is required}"
ARCH="${1:?Usage: package-macos-distribution.sh arm64|amd64 [app.zip] [output.pkg]}"
case "$ARCH" in arm64|amd64) ;; *) echo "Unsupported macOS architecture: $ARCH" >&2; exit 1 ;; esac
MACH_ARCH="$ARCH"
if [ "$ARCH" = "amd64" ]; then MACH_ARCH="x86_64"; fi
PKG_VERSION="${VERSION#v}"
if ! [[ "$PKG_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "macOS version must be major.minor.patch (optionally prefixed by v)." >&2
    exit 1
fi

APP_ZIP="${2:-$ROOT_DIR/build/bin/signal_desktop-${VERSION}-darwin-${ARCH}.zip}"
OUTPUT="${3:-$ROOT_DIR/build/bin/signal_desktop-${VERSION}-darwin-${ARCH}.pkg}"
if [ ! -f "$APP_ZIP" ] || [ -L "$APP_ZIP" ]; then
    echo "App archive is missing or is a symlink." >&2
    exit 1
fi
if [ -e "$OUTPUT" ] || [ -L "$OUTPUT" ]; then
    echo "Refusing to overwrite an existing distribution artifact: $OUTPUT" >&2
    exit 1
fi

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT
mkdir -p "$WORK_DIR/extracted" "$WORK_DIR/payload/Applications" \
    "$WORK_DIR/payload/Library/PrivilegedHelperTools" \
    "$WORK_DIR/payload/Library/LaunchDaemons"
ditto -x -k "$APP_ZIP" "$WORK_DIR/extracted"
APP="$WORK_DIR/extracted/Signal Desktop.app"
if [ ! -d "$APP" ] || [ -L "$APP" ] || [ -n "$(find "$APP" -type l -print -quit)" ]; then
    echo "The App archive has an unexpected or symlinked bundle." >&2
    exit 1
fi
PLIST="$APP/Contents/Info.plist"
MAIN="$APP/Contents/MacOS/awecloud-signaling-desktop"
BRIDGE_DIR="$APP/Contents/Resources/https-bridge"
LABEL="com.open-beagle.signal-https-bridge"
HELPER="$BRIDGE_DIR/$LABEL"
HELPER_PLIST="$BRIDGE_DIR/$LABEL.plist"
REPAIR="$BRIDGE_DIR/repair-https-bridge.sh"
DNS_LABEL="com.open-beagle.signal-dns-helper"
DNS_DIR="$APP/Contents/Resources/dns-helper"
DNS_HELPER="$DNS_DIR/$DNS_LABEL"
DNS_PLIST="$DNS_DIR/$DNS_LABEL.plist"
MAC_UPDATER="$APP/Contents/Resources/signal-mac-updater"
for file in "$PLIST" "$MAIN" "$HELPER" "$HELPER_PLIST" "$REPAIR" "$DNS_HELPER" "$DNS_PLIST" "$MAC_UPDATER"; do
    if [ ! -f "$file" ] || [ -L "$file" ]; then
        echo "Incomplete App bundle: $file" >&2
        exit 1
    fi
done
if [ "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$PLIST")" != "com.awecloud.signaling.desktop" ] ||
   [ "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$PLIST")" != "$PKG_VERSION" ] ||
   [ "$(/usr/libexec/PlistBuddy -c 'Print :SignalBuildLabel' "$PLIST")" != "$VERSION" ] ||
   [ "$(lipo -archs "$MAIN")" != "$MACH_ARCH" ] || [ "$(lipo -archs "$HELPER")" != "$MACH_ARCH" ] || [ "$(lipo -archs "$DNS_HELPER")" != "$MACH_ARCH" ] || [ "$(lipo -archs "$MAC_UPDATER")" != "$MACH_ARCH" ]; then
    echo "App identity, version or architecture does not match this package." >&2
    exit 1
fi
cmp packaging/macos/com.open-beagle.signal-https-bridge.plist "$HELPER_PLIST"
cmp "packaging/macos/$DNS_LABEL.plist" "$DNS_PLIST"
cmp packaging/macos/repair-https-bridge.sh "$REPAIR"
bash -n "$REPAIR"
codesign --verify --deep --strict "$APP"
codesign --verify --strict "$HELPER"
codesign --verify --strict "$DNS_HELPER"
codesign --verify --strict "$MAC_UPDATER"
app_signature="$(codesign -dv --verbose=4 "$APP" 2>&1)"
helper_signature="$(codesign -dv --verbose=4 "$HELPER" 2>&1)"
dns_signature="$(codesign -dv --verbose=4 "$DNS_HELPER" 2>&1)"
updater_signature="$(codesign -dv --verbose=4 "$MAC_UPDATER" 2>&1)"
for signature in "$app_signature" "$helper_signature" "$dns_signature" "$updater_signature"; do
    if ! grep -q 'Signature=adhoc' <<< "$signature"; then
        echo "App, helper and updater must be ad-hoc signed for integrity." >&2
        exit 1
    fi
done
plutil -lint "$HELPER_PLIST" >/dev/null
plutil -lint "$DNS_PLIST" >/dev/null

ditto "$APP" "$WORK_DIR/payload/Applications/Signal Desktop.app"
ditto "$HELPER" "$WORK_DIR/payload/Library/PrivilegedHelperTools/$LABEL"
install -m 0644 "$HELPER_PLIST" "$WORK_DIR/payload/Library/LaunchDaemons/$LABEL.plist"
ditto "$DNS_HELPER" "$WORK_DIR/payload/Library/PrivilegedHelperTools/$DNS_LABEL"
install -m 0644 "$DNS_PLIST" "$WORK_DIR/payload/Library/LaunchDaemons/$DNS_LABEL.plist"
RECOVERY="scripts/restore-macos-local-installer-backup.sh"
bash -n "$RECOVERY"
RECOVERY_DIR="$WORK_DIR/payload/Library/Application Support/Signal Desktop/Recovery"
mkdir -p "$RECOVERY_DIR"
install -m 0755 "$RECOVERY" "$RECOVERY_DIR/restore-macos-local-installer-backup.sh"
for script in packaging/macos/pkg-scripts/preinstall packaging/macos/pkg-scripts/postinstall packaging/macos/pkg-scripts/activate-https-bridge; do
    bash -n "$script"
done

pkgbuild --root "$WORK_DIR/payload" \
    --component-plist packaging/macos/signal-desktop-components.plist \
    --scripts packaging/macos/pkg-scripts \
    --identifier com.open-beagle.signal-desktop \
    --version "$PKG_VERSION" \
    --install-location / \
    --ownership recommended \
    "$WORK_DIR/unsigned.pkg"
bash scripts/test-macos-pkg-layout.sh "$WORK_DIR/unsigned.pkg"

mkdir -p "$(dirname "$OUTPUT")"
mv "$WORK_DIR/unsigned.pkg" "$OUTPUT"
shasum -a 256 "$OUTPUT"
echo "Unsigned, not notarized internal macOS installer: $OUTPUT"
