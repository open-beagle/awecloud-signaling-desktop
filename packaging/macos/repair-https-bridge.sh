#!/bin/bash
# Installed inside the signed App bundle. Called only for a user-initiated
# repair, through the macOS administrator authorization dialog.
set -euo pipefail

LABEL="com.open-beagle.signal-https-bridge"
APP="/Applications/Signal Desktop.app"
RESOURCE_DIR="$APP/Contents/Resources/https-bridge"
SOURCE="$RESOURCE_DIR/$LABEL"
SOURCE_PLIST="$RESOURCE_DIR/$LABEL.plist"
SELF="$RESOURCE_DIR/repair-https-bridge.sh"
TARGET="/Library/PrivilegedHelperTools/$LABEL"
PLIST="/Library/LaunchDaemons/$LABEL.plist"
PRODUCT_DIR="/Library/Application Support/Signal Desktop"
BACKUP_ROOT="$PRODUCT_DIR/Installer Backups"

if [ "$(uname -s)" != "Darwin" ] || [ "$(id -u)" -ne 0 ]; then
    echo "The HTTPS bridge repair requires macOS administrator authorization." >&2
    exit 1
fi

secure_mode() {
    local mode
    mode="$(stat -f '%Lp' "$1")"
    [[ "$mode" =~ ^[0-7]{3,4}$ ]] && (( (8#$mode & 0022) == 0 ))
}
secure_dir() {
    [ ! -L "$1" ] && [ -d "$1" ] &&
        [ "$(stat -f '%u' "$1")" = "0" ] && secure_mode "$1"
}
secure_file() {
    [ ! -L "$1" ] && [ -f "$1" ] &&
        [ "$(stat -f '%u' "$1")" = "0" ] && secure_mode "$1"
}

for dir in "$APP" "$APP/Contents" "$APP/Contents/Resources" "$RESOURCE_DIR"; do
    if ! secure_dir "$dir"; then
        echo "The installed App bundle is not root-owned and protected: $dir" >&2
        exit 1
    fi
done
for file in "$APP/Contents/MacOS/awecloud-signaling-desktop" "$SOURCE" "$SOURCE_PLIST" "$SELF"; do
    if ! secure_file "$file"; then
        echo "The installed App resource is not root-owned and protected: $file" >&2
        exit 1
    fi
done
APP_ID="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$APP/Contents/Info.plist" 2>/dev/null || true)"
if [ "$APP_ID" != "com.awecloud.signaling.desktop" ]; then
    echo "Unexpected App bundle identifier." >&2
    exit 1
fi
codesign --verify --deep --strict "$APP"
codesign --verify --strict "$SOURCE"
plutil -lint "$SOURCE_PLIST" >/dev/null

# The fixed embedded plist is the only service configuration this action can
# install. No command, path, address, or port is accepted from the UI.
plist_value() { /usr/libexec/PlistBuddy -c "Print $2" "$1" 2>/dev/null || true; }
if [ "$(plist_value "$SOURCE_PLIST" :Label)" != "$LABEL" ] ||
   [ "$(plist_value "$SOURCE_PLIST" :ProgramArguments:0)" != "$TARGET" ] ||
   [ "$(plist_value "$SOURCE_PLIST" :UserName)" != "nobody" ] ||
   [ "$(plist_value "$SOURCE_PLIST" :Sockets:https:SockNodeName)" != "127.0.0.1" ] ||
   [ "$(plist_value "$SOURCE_PLIST" :Sockets:https:SockServiceName)" != "443" ]; then
    echo "Unexpected embedded HTTPS bridge service configuration." >&2
    exit 1
fi

HAD_PREVIOUS=false
if [ -e "$TARGET" ] || [ -L "$TARGET" ] || [ -e "$PLIST" ] || [ -L "$PLIST" ]; then
    if ! secure_file "$TARGET" || ! secure_file "$PLIST" || ! cmp -s "$SOURCE_PLIST" "$PLIST"; then
        echo "Refusing to replace an unknown or unsafe HTTPS bridge service." >&2
        exit 1
    fi
    codesign --verify --strict "$TARGET"
    HAD_PREVIOUS=true
elif launchctl print "system/$LABEL" >/dev/null 2>&1 || /usr/bin/nc -z -G 1 127.0.0.1 443 >/dev/null 2>&1; then
    echo "The HTTPS bridge label or local port 443 is held by another service." >&2
    exit 1
fi

for dir in "$PRODUCT_DIR" "$BACKUP_ROOT"; do
    if [ -L "$dir" ] || { [ -e "$dir" ] && ! secure_dir "$dir"; }; then
        echo "Unsafe product backup directory." >&2
        exit 1
    fi
done
install -d -o root -g wheel -m 0700 "$BACKUP_ROOT"
BACKUP_DIR="$(mktemp -d "$BACKUP_ROOT/repair.XXXXXXXX")"
chmod 0700 "$BACKUP_DIR"
if [ "$HAD_PREVIOUS" = true ]; then
    ditto "$TARGET" "$BACKUP_DIR/$LABEL"
    ditto "$PLIST" "$BACKUP_DIR/$LABEL.plist"
fi

restore_on_error() {
    trap - ERR
    set +e
    launchctl bootout "system/$LABEL" >/dev/null 2>&1
    if [ "$HAD_PREVIOUS" = true ]; then
        install -o root -g wheel -m 0755 "$BACKUP_DIR/$LABEL" "$TARGET"
        install -o root -g wheel -m 0644 "$BACKUP_DIR/$LABEL.plist" "$PLIST"
        launchctl bootstrap system "$PLIST" >/dev/null 2>&1
    else
        [ ! -e "$TARGET" ] || mv "$TARGET" "$BACKUP_DIR/failed-$LABEL"
        [ ! -e "$PLIST" ] || mv "$PLIST" "$BACKUP_DIR/failed-$LABEL.plist"
    fi
    echo "HTTPS bridge repair failed; previous files were kept at $BACKUP_DIR. Check the service before retrying." >&2
    exit 1
}
trap restore_on_error ERR

if launchctl print "system/$LABEL" >/dev/null 2>&1; then
    launchctl bootout "system/$LABEL"
fi
install -o root -g wheel -m 0755 "$SOURCE" "$TARGET"
install -o root -g wheel -m 0644 "$SOURCE_PLIST" "$PLIST"
codesign --verify --strict "$TARGET"
cmp "$SOURCE_PLIST" "$PLIST"
launchctl bootstrap system "$PLIST"
launchctl print "system/$LABEL" >/dev/null
trap - ERR
echo "HTTPS bridge service installed. Previous files, if any, remain at $BACKUP_DIR."
