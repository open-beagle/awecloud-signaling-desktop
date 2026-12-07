#!/bin/bash
set -euo pipefail

LABEL="com.open-beagle.signal-https-bridge"
TARGET="/Library/PrivilegedHelperTools/${LABEL}"
PLIST="/Library/LaunchDaemons/${LABEL}.plist"

if [ "$(uname -s)" != "Darwin" ] || [ "$(id -u)" -ne 0 ]; then
    echo "Run as root on macOS." >&2
    exit 1
fi
if [ ! -f "$PLIST" ] || ! grep -q "/Library/PrivilegedHelperTools/${LABEL}" "$PLIST"; then
    echo "Expected helper plist not found; refusing to remove an unknown service." >&2
    exit 1
fi
launchctl bootout "system/${LABEL}" || true
rm -f "$PLIST" "$TARGET"
echo "Removed ${LABEL}. Restart Desktop to refresh its DNS routes."
