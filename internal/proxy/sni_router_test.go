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
	"time"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/httpsbridge"
)

func TestSNIRouterHealthProbe(t *testing.T) {
	router := NewSNIRouter(nil, nil)
	router.port = 0
	_, err := router.EnsureStarted()
	if err != nil {
		t.Fatal(err)
	}
	defer router.Stop()
	conn, err := net.Dial("tcp", router.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	_, err = io.WriteString(conn, httpsbridge.RouterProbeRequest)
	if err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, len(httpsbridge.RouterProbeReply))
	if _, err := io.ReadFull(conn, reply); err != nil || string(reply) != httpsbridge.RouterProbeReply {
		t.Fatalf("router health probe reply %q: %v", reply, err)
	}
}

func TestHTTPSBridgeToSNIRouterPreservesTLS(t *testing.T) {
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "via-bridge")
	}))
	defer backend.Close()
	router := NewSNIRouter(func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}, nil)
	router.port = 0
	_, err := router.EnsureStarted()
	if err != nil {
		t.Fatal(err)
	}
	defer router.Stop()
	router.SetRoute("studio.example.com", strings.TrimPrefix(backend.URL, "https://"))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- httpsbridge.Serve(ctx, listener, router.ListenAddr()) }()
	defer func() { cancel(); <-done }()
	bridgeAddr := listener.Addr().String()
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: "studio.example.com", InsecureSkipVerify: true}, // httptest cert
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, bridgeAddr)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	resp, err := client.Get("https://studio.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "via-bridge" {
		t.Fatalf("bridge response %q: %v", body, err)
	}
}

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
	router.fallbackIP = FallbackHTTPSListenIP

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
