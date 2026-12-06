package proxy

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSNIRouterRoutesMultipleDomainsOverSinglePort(t *testing.T) {
	// 两个独立的远端 TLS 后端，验证不解密透传且按 SNI 精确分流
	backendA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "backend-a:"+r.Host)
	}))
	defer backendA.Close()

	backendB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "backend-b:"+r.Host)
	}))
	defer backendB.Close()

	router := NewSNIRouter(func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}, nil)
	router.port = 0 // 测试使用随机可用端口，避免依赖系统 443 权限

	ip, err := router.EnsureStarted()
	if err != nil {
		t.Fatalf("EnsureStarted failed: %v", err)
	}
	defer router.Stop()

	if ip != DefaultHTTPSListenIP {
		t.Fatalf("expected primary listen IP %s, got %s", DefaultHTTPSListenIP, ip)
	}

	router.SetRoute("qnap.sc.verdantflare.ai", strings.TrimPrefix(backendA.URL, "https://"))
	router.SetRoute("studio.dev.verdantflare.ai", strings.TrimPrefix(backendB.URL, "https://"))

	if router.RouteCount() != 2 {
		t.Fatalf("expected 2 routes, got %d", router.RouteCount())
	}

	doRequest := func(host string) string {
		t.Helper()
		client := &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					ServerName:         host,
					InsecureSkipVerify: true, // httptest 自签证书
				},
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, network, router.ListenAddr())
				},
			},
		}
		resp, err := client.Get("https://" + host + "/")
		if err != nil {
			t.Fatalf("GET %s failed: %v", host, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	if got := doRequest("qnap.sc.verdantflare.ai"); got != "backend-a:qnap.sc.verdantflare.ai" {
		t.Fatalf("unexpected backend A response: %q", got)
	}
	if got := doRequest("studio.dev.verdantflare.ai"); got != "backend-b:studio.dev.verdantflare.ai" {
		t.Fatalf("unexpected backend B response: %q", got)
	}
}

func TestSNIRouterFallbackWhenPrimaryBusy(t *testing.T) {
	// 占用 127.0.0.1 的一个端口，验证冲突时自动回退到 fallbackIP 且触发一次 prepareAlias
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen blocker failed: %v", err)
	}
	defer blocker.Close()
	busyPort := blocker.Addr().(*net.TCPAddr).Port

	aliasCalls := 0
	var aliasTarget string
	router := NewSNIRouter(func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}, func(ip string) error {
		aliasCalls++
		aliasTarget = ip
		return nil
	})
	router.port = busyPort

	ip, err := router.EnsureStarted()
	if err != nil {
		t.Fatalf("EnsureStarted fallback failed: %v", err)
	}
	defer router.Stop()

	if ip != FallbackHTTPSListenIP {
		t.Fatalf("expected fallback IP %s, got %s", FallbackHTTPSListenIP, ip)
	}
	if aliasCalls != 1 || aliasTarget != FallbackHTTPSListenIP {
		t.Fatalf("expected prepareAlias called once for %s, got calls=%d target=%s", FallbackHTTPSListenIP, aliasCalls, aliasTarget)
	}
}
