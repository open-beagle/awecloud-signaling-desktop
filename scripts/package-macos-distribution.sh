#!/bin/bash
# Build a complete, signed and notarized installer for first-time macOS users.
# Never use this script for the ad-hoc LOCAL_TEST_BUILD candidate.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

if [ "$(uname -s)" != "Darwin" ] || [ "${LOCAL_TEST_BUILD:-false}" = "true" ]; then
    echo "Formal macOS distribution requires macOS and cannot use LOCAL_TEST_BUILD." >&2
    exit 1
fi

VERSION="${BUILD_VERSION:?BUILD_VERSION is required}"
ARCH="${1:?Usage: package-macos-distribution.sh arm64|amd64 [app.zip] [output.pkg]}"
case "$ARCH" in arm64|amd64) ;; *) echo "Unsupported macOS architecture: $ARCH" >&2; exit 1 ;; esac
MACH_ARCH="$ARCH"
if [ "$ARCH" = "amd64" ]; then MACH_ARCH="x86_64"; fi
PKG_VERSION="${VERSION#v}"
if ! [[ "$PKG_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "Formal macOS version must be major.minor.patch (optionally prefixed by v)." >&2
    exit 1
fi

APP_ZIP="${2:-$ROOT_DIR/build/bin/signal_desktop-${VERSION}-darwin-${ARCH}.zip}"
OUTPUT="${3:-$ROOT_DIR/build/bin/signal_desktop-${VERSION}-darwin-${ARCH}.pkg}"
INSTALLER_ID="${MACOS_INSTALLER_SIGNING_IDENTITY:?MACOS_INSTALLER_SIGNING_IDENTITY is required}"
NOTARY_KEY="${MACOS_NOTARY_KEY_PATH:?MACOS_NOTARY_KEY_PATH is required}"
NOTARY_KEY_ID="${MACOS_NOTARY_KEY_ID:?MACOS_NOTARY_KEY_ID is required}"
NOTARY_ISSUER_ID="${MACOS_NOTARY_ISSUER_ID:?MACOS_NOTARY_ISSUER_ID is required}"
if [ ! -f "$APP_ZIP" ] || [ -L "$APP_ZIP" ] || [ ! -f "$NOTARY_KEY" ] || [ -L "$NOTARY_KEY" ]; then
    echo "App archive or Notary API key is missing or is a symlink." >&2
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
MAC_UPDATER="$APP/Contents/Resources/signal-mac-updater"
for file in "$PLIST" "$MAIN" "$HELPER" "$HELPER_PLIST" "$REPAIR" "$MAC_UPDATER"; do
    if [ ! -f "$file" ] || [ -L "$file" ]; then
        echo "Incomplete App bundle: $file" >&2
        exit 1
    fi
done
if [ "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$PLIST")" != "com.awecloud.signaling.desktop" ] ||
   [ "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$PLIST")" != "$PKG_VERSION" ] ||
   [ "$(/usr/libexec/PlistBuddy -c 'Print :SignalBuildLabel' "$PLIST")" != "$VERSION" ] ||
   [ "$(lipo -archs "$MAIN")" != "$MACH_ARCH" ] || [ "$(lipo -archs "$HELPER")" != "$MACH_ARCH" ] || [ "$(lipo -archs "$MAC_UPDATER")" != "$MACH_ARCH" ]; then
    echo "App identity, version or architecture does not match this package." >&2
    exit 1
fi
cmp packaging/macos/com.open-beagle.signal-https-bridge.plist "$HELPER_PLIST"
cmp packaging/macos/repair-https-bridge.sh "$REPAIR"
bash -n "$REPAIR"
codesign --verify --deep --strict "$APP"
codesign --verify --strict "$HELPER"
codesign --verify --strict "$MAC_UPDATER"
app_signature="$(codesign -dv --verbose=4 "$APP" 2>&1)"
helper_signature="$(codesign -dv --verbose=4 "$HELPER" 2>&1)"
updater_signature="$(codesign -dv --verbose=4 "$MAC_UPDATER" 2>&1)"
for signature in "$app_signature" "$helper_signature" "$updater_signature"; do
    if ! grep -q 'Authority=Developer ID Application:' <<< "$signature" ||
       ! grep -q 'flags=.*(runtime)' <<< "$signature" ||
       ! grep -q '^TeamIdentifier=[A-Z0-9][A-Z0-9]*$' <<< "$signature"; then
        echo "App and helper must have hardened-runtime Developer ID Application signatures." >&2
        exit 1
    fi
done
app_team="$(sed -n 's/^TeamIdentifier=//p' <<< "$app_signature" | head -n 1)"
helper_team="$(sed -n 's/^TeamIdentifier=//p' <<< "$helper_signature" | head -n 1)"
updater_team="$(sed -n 's/^TeamIdentifier=//p' <<< "$updater_signature" | head -n 1)"
if [ "$app_team" != "$helper_team" ] || [ "$app_team" != "$updater_team" ]; then
    echo "App, helper and updater must be signed by the same Apple team." >&2
    exit 1
fi
plutil -lint "$HELPER_PLIST" >/dev/null

ditto "$APP" "$WORK_DIR/payload/Applications/Signal Desktop.app"
ditto "$HELPER" "$WORK_DIR/payload/Library/PrivilegedHelperTools/$LABEL"
install -m 0644 "$HELPER_PLIST" "$WORK_DIR/payload/Library/LaunchDaemons/$LABEL.plist"
RECOVERY="scripts/restore-macos-local-installer-backup.sh"
bash -n "$RECOVERY"
RECOVERY_DIR="$WORK_DIR/payload/Library/Application Support/Signal Desktop/Recovery"
mkdir -p "$RECOVERY_DIR"
install -m 0755 "$RECOVERY" "$RECOVERY_DIR/restore-macos-local-installer-backup.sh"
for script in packaging/macos/pkg-scripts/preinstall packaging/macos/pkg-scripts/postinstall; do
    bash -n "$script"
done

pkgbuild --root "$WORK_DIR/payload" \
    --scripts packaging/macos/pkg-scripts \
    --identifier com.open-beagle.signal-desktop \
    --version "$PKG_VERSION" \
    --install-location / \
    --ownership recommended \
    "$WORK_DIR/unsigned.pkg"
productsign --sign "$INSTALLER_ID" "$WORK_DIR/unsigned.pkg" "$WORK_DIR/signed.pkg"
pkgutil --check-signature "$WORK_DIR/signed.pkg"

submission="$(xcrun notarytool submit "$WORK_DIR/signed.pkg" \
    --key "$NOTARY_KEY" --key-id "$NOTARY_KEY_ID" --issuer "$NOTARY_ISSUER_ID" \
    --wait --output-format json)"
if [ "$(jq -r '.status // empty' <<< "$submission")" != "Accepted" ]; then
    echo "Apple notarization did not accept the package." >&2
    jq '{id,status,message}' <<< "$submission" >&2
    exit 1
fi
xcrun stapler staple "$WORK_DIR/signed.pkg"
xcrun stapler validate "$WORK_DIR/signed.pkg"
spctl --assess --type install --verbose=4 "$WORK_DIR/signed.pkg"
pkgutil --check-signature "$WORK_DIR/signed.pkg"

mkdir -p "$(dirname "$OUTPUT")"
mv "$WORK_DIR/signed.pkg" "$OUTPUT"
shasum -a 256 "$OUTPUT"
echo "Signed, notarized macOS installer: $OUTPUT"
