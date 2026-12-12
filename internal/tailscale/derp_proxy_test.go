package tailscale

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"tailscale.com/net/tshttpproxy"
)

func TestConfigureDERPProxyBypassPreservesOtherProxies(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7890")
	t.Setenv("https_proxy", "http://127.0.0.1:7890")
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	t.Setenv("no_proxy", "localhost,127.0.0.1")
	defer tshttpproxy.InvalidateCache()
	configureDERPProxyBypass()
	configureDERPProxyBypass()
	if got := strings.Count(strings.ToLower(strings.Join([]string{os.Getenv("NO_PROXY"), os.Getenv("no_proxy")}, ",")), nonStandardDERPHost); got != 2 {
		t.Fatalf("DERP host must appear once in each NO_PROXY variant, got %d", got)
	}
	proxyFor := func(host string) *url.URL {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "https://"+host+"/derp", nil)
		if err != nil {
			t.Fatal(err)
		}
		proxy, err := tshttpproxy.ProxyFromEnvironment(req)
		if err != nil {
			t.Fatal(err)
		}
		return proxy
	}
	if proxy := proxyFor(nonStandardDERPHost); proxy != nil {
		t.Fatalf("nonstandard DERP must bypass the broken proxy path: %s", proxy)
	}
	if proxy := proxyFor("headscale.verdantflare.ai"); proxy == nil || proxy.Host != "127.0.0.1:7890" {
		t.Fatalf("control plane proxy changed: %v", proxy)
	}
}
