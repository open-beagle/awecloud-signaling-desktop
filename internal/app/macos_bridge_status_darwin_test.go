//go:build darwin

package app

import (
	"strings"
	"testing"
)

func TestRegisteredHTTPSBridgeRequiresFixedSystemServiceAndLoopback(t *testing.T) {
	valid := `system/com.open-beagle.signal-https-bridge = {
	path = /Library/LaunchDaemons/com.open-beagle.signal-https-bridge.plist
	program = /Library/PrivilegedHelperTools/com.open-beagle.signal-https-bridge
	username = nobody
	sockets = {
		"https" = {
			node name = 127.0.0.1
			service name = 443
		}
	}
}`
	if !registeredHTTPSBridge([]byte(valid)) {
		t.Fatal("rejected expected HTTPS bridge service")
	}
	for _, changed := range []struct{ old, new string }{
		{"system/com.open-beagle.signal-https-bridge", "system/other-service"},
		{"/Library/LaunchDaemons/com.open-beagle.signal-https-bridge.plist", "/tmp/other.plist"},
		{"/Library/PrivilegedHelperTools/com.open-beagle.signal-https-bridge", "/tmp/other-helper"},
		{"username = nobody", "username = root"},
		{"node name = 127.0.0.1", "node name = 0.0.0.0"},
		{"service name = 443", "service name = 8443"},
		{"program = /Library/PrivilegedHelperTools/com.open-beagle.signal-https-bridge", "program = /Library/PrivilegedHelperTools/com.open-beagle.signal-https-bridge-evil"},
	} {
		if registeredHTTPSBridge([]byte(strings.Replace(valid, changed.old, changed.new, 1))) {
			t.Fatalf("accepted changed service field %q", changed.old)
		}
	}
}
