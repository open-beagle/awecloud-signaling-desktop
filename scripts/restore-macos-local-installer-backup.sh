#!/bin/bash
# Restore only product files saved by the local macOS package preinstall hook.
# This does not change resolver files, user data, or another application's service.
set -euo pipefail

LABEL="com.open-beagle.signal-https-bridge"
DNS_LABEL="com.open-beagle.signal-dns-helper"
APP="/Applications/Signal Desktop.app"
TARGET="/Library/PrivilegedHelperTools/$LABEL"
PLIST="/Library/LaunchDaemons/$LABEL.plist"
DNS_TARGET="/Library/PrivilegedHelperTools/$DNS_LABEL"
DNS_PLIST="/Library/LaunchDaemons/$DNS_LABEL.plist"
BACKUP_PARENT="/Library/Application Support/Signal Desktop"
BACKUP_ROOT="$BACKUP_PARENT/Installer Backups"

usage() {
    echo "Usage: sudo bash scripts/restore-macos-local-installer-backup.sh --check|--restore preinstall.XXXXXXXX" >&2
    exit 2
}

[ "$#" -eq 2 ] || usage
MODE="$1"
BACKUP_NAME="$2"
case "$MODE" in --check|--restore) ;; *) usage ;; esac
[[ "$BACKUP_NAME" =~ ^preinstall\.[A-Za-z0-9]{8}$ ]] || usage
if [ "$(uname -s)" != "Darwin" ] || [ "$(id -u)" -ne 0 ]; then
    echo "Run as root on macOS after checking the selected backup name." >&2
    exit 1
fi

BACKUP_DIR="$BACKUP_ROOT/$BACKUP_NAME"
secure_mode() {
    local mode
    mode="$(stat -f '%Lp' "$1")"
    [[ "$mode" =~ ^[0-7]{3,4}$ ]] && (( (8#$mode & 0022) == 0 ))
}
for dir in "$BACKUP_PARENT" "$BACKUP_ROOT" "$BACKUP_DIR"; do
    if [ -L "$dir" ] || [ ! -d "$dir" ] || [ "$(stat -f '%u' "$dir")" != "0" ] || ! secure_mode "$dir"; then
        echo "Missing or unsafe backup directory: $dir" >&2
        exit 1
    fi
done
BACKUP_APP="$BACKUP_DIR/Signal Desktop.app"
BACKUP_TARGET="$BACKUP_DIR/$LABEL"
BACKUP_PLIST="$BACKUP_DIR/$LABEL.plist"
BACKUP_DNS_TARGET="$BACKUP_DIR/$DNS_LABEL"
BACKUP_DNS_PLIST="$BACKUP_DIR/$DNS_LABEL.plist"

app_id() { /usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$1/Contents/Info.plist" 2>/dev/null || true; }
plist_value() { /usr/libexec/PlistBuddy -c "Print $2" "$1" 2>/dev/null || true; }
check_app() {
    local path="$1"
    if [ -L "$path" ] || [ ! -d "$path" ] || [ "$(app_id "$path")" != "com.awecloud.signaling.desktop" ]; then
        echo "Unexpected Signal Desktop bundle: $path" >&2
        exit 1
    fi
    codesign --verify --deep --strict "$path"
}
check_helper() {
    local binary="$1" plist="$2"
    if [ -L "$binary" ] || [ -L "$plist" ] || [ ! -f "$binary" ] || [ ! -f "$plist" ]; then
        echo "Incomplete or symlinked HTTPS helper pair." >&2
        exit 1
    fi
    if [ "$(plist_value "$plist" :Label)" != "$LABEL" ] ||
       [ "$(plist_value "$plist" :ProgramArguments:0)" != "$TARGET" ] ||
       [ "$(plist_value "$plist" :UserName)" != "nobody" ] ||
       [ "$(plist_value "$plist" :Sockets:https:SockNodeName)" != "127.0.0.1" ] ||
       [ "$(plist_value "$plist" :Sockets:https:SockServiceName)" != "443" ]; then
        echo "Unexpected HTTPS helper service configuration." >&2
        exit 1
    fi
    codesign --verify --strict "$binary"
    plutil -lint "$plist" >/dev/null
}
check_dns_helper() {
    local binary="$1" plist="$2"
    if [ -L "$binary" ] || [ -L "$plist" ] || [ ! -f "$binary" ] || [ ! -f "$plist" ]; then
        echo "Incomplete or symlinked DNS helper pair." >&2
        exit 1
    fi
    if [ "$(plist_value "$plist" :Label)" != "$DNS_LABEL" ] ||
       [ "$(plist_value "$plist" :ProgramArguments:0)" != "$DNS_TARGET" ]; then
        echo "Unexpected DNS helper service configuration." >&2
        exit 1
    fi
    codesign --verify --strict "$binary"
    plutil -lint "$plist" >/dev/null
}

if [ -e "$BACKUP_APP" ] || [ -L "$BACKUP_APP" ]; then
    check_app "$BACKUP_APP"
fi
if [ -e "$BACKUP_TARGET" ] || [ -L "$BACKUP_TARGET" ] || [ -e "$BACKUP_PLIST" ] || [ -L "$BACKUP_PLIST" ]; then
    check_helper "$BACKUP_TARGET" "$BACKUP_PLIST"
fi
if [ -e "$BACKUP_DNS_TARGET" ] || [ -L "$BACKUP_DNS_TARGET" ] || [ -e "$BACKUP_DNS_PLIST" ] || [ -L "$BACKUP_DNS_PLIST" ]; then
    check_dns_helper "$BACKUP_DNS_TARGET" "$BACKUP_DNS_PLIST"
fi
if [ ! -e "$BACKUP_APP" ] && [ ! -e "$BACKUP_PLIST" ]; then
    echo "Selected backup has no previous product files." >&2
    exit 1
fi
if [ -e "$APP" ] || [ -L "$APP" ]; then
    check_app "$APP"
fi
if [ -e "$TARGET" ] || [ -L "$TARGET" ] || [ -e "$PLIST" ] || [ -L "$PLIST" ]; then
    check_helper "$TARGET" "$PLIST"
fi
if [ -e "$DNS_TARGET" ] || [ -L "$DNS_TARGET" ] || [ -e "$DNS_PLIST" ] || [ -L "$DNS_PLIST" ]; then
    check_dns_helper "$DNS_TARGET" "$DNS_PLIST"
fi
if pgrep -f '^/Applications/Signal Desktop.app/Contents/MacOS/awecloud-signaling-desktop$' >/dev/null; then
    echo "Quit Signal Desktop before restoring its previous version." >&2
    exit 1
fi

echo "Validated product backup: $BACKUP_NAME"
echo "Previous app: $([ -e "$BACKUP_APP" ] && echo yes || echo no); previous helper: $([ -e "$BACKUP_PLIST" ] && echo yes || echo no)"
echo "Previous DNS helper: $([ -e "$BACKUP_DNS_PLIST" ] && echo yes || echo no)"
if [ "$MODE" = "--check" ]; then
    exit 0
fi

# Keep the replaced candidate files for diagnosis and possible manual recovery.
QUARANTINE="$(mktemp -d "$BACKUP_DIR/replaced.XXXXXXXX")"
chmod 0700 "$QUARANTINE"
on_error() {
    echo "Restore incomplete. Previous backup remains at $BACKUP_DIR; replaced files remain at $QUARANTINE. Do not start Desktop until an administrator resolves this." >&2
}
trap on_error ERR

if launchctl print "system/$LABEL" >/dev/null 2>&1; then
    launchctl bootout "system/$LABEL"
fi
if launchctl print "system/$DNS_LABEL" >/dev/null 2>&1; then
    launchctl bootout "system/$DNS_LABEL"
fi
if [ -e "$APP" ]; then mv "$APP" "$QUARANTINE/Signal Desktop.app"; fi
if [ -e "$TARGET" ]; then mv "$TARGET" "$QUARANTINE/$LABEL"; fi
if [ -e "$PLIST" ]; then mv "$PLIST" "$QUARANTINE/$LABEL.plist"; fi
if [ -e "$DNS_TARGET" ]; then mv "$DNS_TARGET" "$QUARANTINE/$DNS_LABEL"; fi
if [ -e "$DNS_PLIST" ]; then mv "$DNS_PLIST" "$QUARANTINE/$DNS_LABEL.plist"; fi

if [ -e "$BACKUP_APP" ]; then
    ditto "$BACKUP_APP" "$APP"
    codesign --verify --deep --strict "$APP"
fi
if [ -e "$BACKUP_PLIST" ]; then
    install -o root -g wheel -m 0755 "$BACKUP_TARGET" "$TARGET"
    install -o root -g wheel -m 0644 "$BACKUP_PLIST" "$PLIST"
    check_helper "$TARGET" "$PLIST"
    launchctl bootstrap system "$PLIST"
    launchctl print "system/$LABEL" >/dev/null
fi
if [ -e "$BACKUP_DNS_PLIST" ]; then
    install -o root -g wheel -m 0755 "$BACKUP_DNS_TARGET" "$DNS_TARGET"
    install -o root -g wheel -m 0644 "$BACKUP_DNS_PLIST" "$DNS_PLIST"
    check_dns_helper "$DNS_TARGET" "$DNS_PLIST"
    launchctl bootstrap system "$DNS_PLIST"
    launchctl print "system/$DNS_LABEL" >/dev/null
fi
trap - ERR
echo "Previous product files restored. Replaced candidate files retained at $QUARANTINE."
echo "Verify Desktop launch, resolver state and browser access before deleting any backup."
