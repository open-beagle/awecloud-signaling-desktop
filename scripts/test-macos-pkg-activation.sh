#!/bin/bash
# Regression test for first-install and upgrade launchd activation, without root.
set -euo pipefail
. "$(dirname "$0")/../packaging/macos/pkg-scripts/activate-https-bridge"

test_state="$(mktemp -d)"
trap 'rm -rf "$test_state"' EXIT
launchctl() {
    case "$1" in
        print)
            if [ -e "$test_state/registered" ]; then
                if [ -e "$test_state/running" ]; then
                    printf '\tstate = running\n'
                else
                    printf '\tstate = spawn scheduled\n'
                fi
            else
                return 1
            fi
            ;;
        bootout)
            [ "$2" = system/com.test.bridge ]
            echo bootout >> "$test_state/operations"
            if [ -e "$test_state/fail-bootout" ]; then return 1; fi
            rm -f "$test_state/registered" "$test_state/running"
            ;;
        bootstrap)
            [ "$2" = system ] && [ "$3" = /test/bridge.plist ]
            echo bootstrap >> "$test_state/operations"
            if [ -e "$test_state/fail-bootstrap" ]; then return 1; fi
            touch "$test_state/registered"
            ;;
        kickstart)
            [ "$2" = -k ] && [ "$3" = system/com.test.bridge ]
            echo kickstart >> "$test_state/operations"
            if [ -e "$test_state/fail-kickstart" ]; then return 1; fi
            touch "$test_state/running"
            ;;
        *) echo "Unexpected launchctl operation: $1" >&2; return 1 ;;
    esac
}
sleep() { :; }

activate_installed_service com.test.bridge /test/bridge.plist
activate_installed_service com.test.bridge /test/bridge.plist
printf 'bootstrap\nkickstart\nbootout\nbootstrap\nkickstart\n' | cmp - "$test_state/operations"
touch "$test_state/fail-kickstart"
if activate_installed_service com.test.bridge /test/bridge.plist 2>/dev/null; then
    echo "Failed kickstart unexpectedly passed" >&2
    exit 1
fi
rm -f "$test_state/fail-kickstart" "$test_state/registered" "$test_state/running"
touch "$test_state/fail-bootstrap"
if activate_installed_service com.test.bridge /test/bridge.plist 2>/dev/null; then
    echo "Failed bootstrap unexpectedly passed" >&2
    exit 1
fi
rm -f "$test_state/fail-bootstrap"
touch "$test_state/registered" "$test_state/fail-bootout"
if activate_installed_service com.test.bridge /test/bridge.plist 2>/dev/null; then
    echo "Failed bootout unexpectedly passed" >&2
    exit 1
fi
echo "macOS PKG helper activation: first install and upgrade passed"
