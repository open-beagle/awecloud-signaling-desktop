#!/bin/bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
LABEL="com.open-beagle.signal-https-bridge"
TARGET="/Library/PrivilegedHelperTools/${LABEL}"
PLIST="/Library/LaunchDaemons/${LABEL}.plist"
SOURCE="${1:?Usage: sudo bash scripts/install-macos-https-bridge.sh /path/to/built-helper}"

if [ "$(uname -s)" != "Darwin" ] || [ "$(id -u)" -ne 0 ]; then
    echo "Run as root on macOS after reviewing the helper binary and SHA-256." >&2
    exit 1
fi
if [ ! -f "$SOURCE" ] || [ -L "$SOURCE" ]; then
    echo "Helper binary is missing or is a symlink: $SOURCE" >&2
    exit 1
fi
if [ -e "$TARGET" ] || [ -e "$PLIST" ]; then
    echo "Existing helper installation found. Refusing to overwrite it." >&2
    exit 1
fi

install -d -o root -g wheel -m 0755 /Library/PrivilegedHelperTools
install -o root -g wheel -m 0755 "$SOURCE" "$TARGET"
install -o root -g wheel -m 0644 "$ROOT_DIR/packaging/macos/${LABEL}.plist" "$PLIST"
if ! launchctl bootstrap system "$PLIST"; then
    rm -f "$PLIST" "$TARGET"
    echo "launchd bootstrap failed; only this new helper and plist were removed." >&2
    exit 1
fi
echo "Installed ${LABEL}; Desktop must remain an ordinary-user process."
