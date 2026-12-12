#!/bin/bash
# Assert that the shipped package cannot relocate the app to a stale bundle path.
set -euo pipefail

PKG="${1:?Usage: test-macos-pkg-layout.sh package.pkg}"
if [ ! -f "$PKG" ] || [ -L "$PKG" ]; then
    echo "Expected a regular PKG file." >&2
    exit 1
fi

INSPECT_DIR="$(mktemp -d)"
trap 'rm -rf "$INSPECT_DIR"' EXIT
pkgutil --expand "$PKG" "$INSPECT_DIR/expanded"
PACKAGE_INFO="$INSPECT_DIR/expanded/PackageInfo"
if ! grep -Fq '<bundle path="./Applications/Signal Desktop.app"' "$PACKAGE_INFO"; then
    echo "PKG does not install the expected App bundle." >&2
    exit 1
fi
if [ "$(xmllint --xpath 'count(/pkg-info/relocate/bundle)' "$PACKAGE_INFO")" != "0" ]; then
    echo "PKG still allows App bundle relocation." >&2
    exit 1
fi
if ! lsbom -fls "$INSPECT_DIR/expanded/Bom" | grep -Fq './Applications/Signal Desktop.app/Contents/Info.plist'; then
    echo "PKG payload is missing the App bundle." >&2
    exit 1
fi
if ! lsbom -fls "$INSPECT_DIR/expanded/Bom" | grep -Fq './Library/PrivilegedHelperTools/com.open-beagle.signal-dns-helper'; then
    echo "PKG payload is missing the DNS helper." >&2
    exit 1
fi
if ! lsbom -fls "$INSPECT_DIR/expanded/Bom" | grep -Fq './Library/LaunchDaemons/com.open-beagle.signal-dns-helper.plist'; then
    echo "PKG payload is missing the DNS helper launch daemon." >&2
    exit 1
fi
echo "macOS PKG App layout is fixed under /Applications."
