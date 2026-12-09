#!/bin/bash
# Regression test for first-install and upgrade launchd activation, without root.
set -euo pipefail
. "$(dirname "$0")/../packaging/macos/pkg-scripts/activate-https-bridge"

test_state="$(mktemp -d)"
trap 'rm -rf "$test_state"' EXIT
launchctl() {
    case "$1" in
        print)
            [ -e "$test_state/registered" ]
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
            ;;
        *) echo "Unexpected launchctl operation: $1" >&2; return 1 ;;
    esac
}
sleep() { :; }

activate_https_bridge com.test.bridge /test/bridge.plist
activate_https_bridge com.test.bridge /test/bridge.plist
printf 'bootstrap\nkickstart\n' | cmp - "$test_state/operations"
touch "$test_state/fail-kickstart"
if activate_https_bridge com.test.bridge /test/bridge.plist 2>/dev/null; then
    echo "Failed kickstart unexpectedly passed" >&2
    exit 1
fi
rm "$test_state/fail-kickstart" "$test_state/registered"
touch "$test_state/fail-bootstrap"
if activate_https_bridge com.test.bridge /test/bridge.plist 2>/dev/null; then
    echo "Failed bootstrap unexpectedly passed" >&2
    exit 1
fi
echo "macOS PKG helper activation: first install and upgrade passed"
