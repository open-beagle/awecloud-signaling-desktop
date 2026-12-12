package tailscale

import (
	"os"
	"strings"

	"tailscale.com/net/tshttpproxy"
)

// Tailscale v1.92.5's DERP proxy CONNECT path always targets port 443, even
// when the DERP map specifies another port. Region 901 serves DERP on 8443;
// leave proxy use for control-plane and all other hosts unchanged.
const nonStandardDERPHost = "derp.verdantflarehub.com"

func configureDERPProxyBypass() {
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		current := strings.TrimSpace(os.Getenv(key))
		if containsNoProxyHost(current, nonStandardDERPHost) {
			continue
		}
		if current != "" {
			current += ","
		}
		_ = os.Setenv(key, current+nonStandardDERPHost)
	}
	// tshttpproxy caches the process proxy environment. Login may happen after
	// other requests, so invalidate only its cache before starting tsnet.
	tshttpproxy.InvalidateCache()
}

func containsNoProxyHost(list, host string) bool {
	for _, item := range strings.Split(list, ",") {
		if strings.EqualFold(strings.TrimSpace(item), host) {
			return true
		}
	}
	return false
}
