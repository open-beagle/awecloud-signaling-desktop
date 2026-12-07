package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/httpsbridge"
)

const (
	// DefaultHTTPSListenIP 是浏览器看到的本地 HTTPS 入口地址。
	DefaultHTTPSListenIP = "127.0.0.1"
	// FallbackHTTPSListenIP 是非 macOS 平台的备用本地入口。
	FallbackHTTPSListenIP = "127.1.0.44"
	// HTTPSListenPort 标准 HTTPS 监听端口
	HTTPSListenPort = 443
)

var errSNIPeekDone = errors.New("sni peek complete")

// SNIRouter 单入口本地 HTTPS TLS SNI 无解密透传路由器。
// 所有授权的 HTTPS 加速域名共享同一个本地 443 入口（优先 127.0.0.1，冲突回退 127.1.0.44），
// 仅读取明文 TLS ClientHello 中的 SNI 域名并原样四层透传到对应远端 AgentIP:Port，
// 既消除 macOS 多 VIP 的 lo0 alias 障碍，又完整保留远端端口级零信任隔离与证书托管。
type SNIRouter struct {
	dial         DialFunc
	prepareAlias func(ip string) error
	primaryIP    string
	fallbackIP   string
	port         int

	startMu     sync.Mutex
	mu          sync.RWMutex
	listenIP    string
	listener    net.Listener
	routes      map[string]string // normalized domain -> remoteAddr (AgentIP:Port)
	activeConns map[net.Conn]struct{}

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewSNIRouter 创建单入口 TLS SNI 路由器。
func NewSNIRouter(dial DialFunc, prepareAlias func(ip string) error) *SNIRouter {
	ctx, cancel := context.WithCancel(context.Background())
	return &SNIRouter{
		dial:         dial,
		prepareAlias: prepareAlias,
		primaryIP:    DefaultHTTPSListenIP,
		fallbackIP:   localRouterFallbackIP,
		port:         localRouterListenPort,
		routes:       make(map[string]string),
		activeConns:  make(map[net.Conn]struct{}),
		ctx:          ctx,
		cancel:       cancel,
	}
}

func normalizeSNIDomain(domain string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
}

// EnsureStarted 按需启动单入口 443 监听（优先 127.0.0.1，冲突时回退 127.1.0.44）。
func (r *SNIRouter) EnsureStarted() (string, error) {
	r.startMu.Lock()
	defer r.startMu.Unlock()

	r.mu.RLock()
	if r.listener != nil && r.listenIP != "" {
		ip := r.listenIP
		r.mu.RUnlock()
		return ip, nil
	}
	r.mu.RUnlock()

	primaryAddr := fmt.Sprintf("%s:%d", r.primaryIP, r.port)
	ln, err := net.Listen("tcp", primaryAddr)
	actualIP := r.primaryIP
	if err != nil {
		log.Printf("[SNIRouter] 优先监听 %s 失败（可能端口冲突），尝试回退 %s:%d: %v", primaryAddr, r.fallbackIP, r.port, err)
		if r.prepareAlias != nil && r.fallbackIP != "" && r.fallbackIP != "127.0.0.1" {
			if aliasErr := r.prepareAlias(r.fallbackIP); aliasErr != nil {
				log.Printf("[SNIRouter] 回退 VIP alias(%s) 预配置警告: %v", r.fallbackIP, aliasErr)
			}
		}
		if r.fallbackIP == "" {
			return "", fmt.Errorf("监听 %s 失败: %w", primaryAddr, err)
		}
		fallbackAddr := fmt.Sprintf("%s:%d", r.fallbackIP, r.port)
		ln, err = net.Listen("tcp", fallbackAddr)
		if err != nil {
			return "", fmt.Errorf("监听 %s 与回退地址 %s 均失败: %w", primaryAddr, fallbackAddr, err)
		}
		actualIP = r.fallbackIP
	}

	r.mu.Lock()
	r.listener = ln
	r.listenIP = actualIP
	r.mu.Unlock()

	r.wg.Add(1)
	go r.acceptLoop(ln)

	log.Printf("[SNIRouter] 单入口 HTTPS SNI 透传已启动: %s", ln.Addr().String())
	return actualIP, nil
}

// ListenIP 返回当前已绑定的本地监听 IP（未启动时为空）。
func (r *SNIRouter) ListenIP() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.listenIP
}

// ListenAddr 返回当前监听完整地址（仅用于日志与测试）。
func (r *SNIRouter) ListenAddr() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.listener == nil {
		return ""
	}
	return r.listener.Addr().String()
}

// SetRoute 注册或更新单个 HTTPS 域名的远端透传目标。
func (r *SNIRouter) SetRoute(domain, remoteAddr string) {
	key := normalizeSNIDomain(domain)
	if key == "" || strings.TrimSpace(remoteAddr) == "" {
		return
	}
	r.mu.Lock()
	r.routes[key] = strings.TrimSpace(remoteAddr)
	r.mu.Unlock()
}

// HasRoute 判断域名是否已注册到单入口 SNI 路由表。
func (r *SNIRouter) HasRoute(domain string) bool {
	key := normalizeSNIDomain(domain)
	r.mu.RLock()
	_, ok := r.routes[key]
	r.mu.RUnlock()
	return ok
}

// RouteCount 返回当前注册的 HTTPS 加速域名数。
func (r *SNIRouter) RouteCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.routes)
}

// RouteRemoteHost 返回指定域名对应的远端 Agent IP（如 100.64.0.9），未注册时返回空。
func (r *SNIRouter) RouteRemoteHost(domain string) string {
	key := normalizeSNIDomain(domain)
	r.mu.RLock()
	remoteAddr := r.routes[key]
	r.mu.RUnlock()
	if remoteAddr == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return remoteAddr
}

// Stop 关闭监听器并清理所有路由。
func (r *SNIRouter) Stop() {
	r.cancel()

	r.mu.Lock()
	if r.listener != nil {
		_ = r.listener.Close()
		r.listener = nil
	}
	for c := range r.activeConns {
		_ = c.Close()
	}
	r.activeConns = make(map[net.Conn]struct{})
	r.listenIP = ""
	r.routes = make(map[string]string)
	r.mu.Unlock()

	r.wg.Wait()
	log.Printf("[SNIRouter] 单入口 HTTPS SNI 透传已停止")
}

func (r *SNIRouter) acceptLoop(ln net.Listener) {
	defer r.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-r.ctx.Done():
				return
			default:
				if ne, ok := err.(net.Error); ok && ne.Temporary() {
					time.Sleep(50 * time.Millisecond)
					continue
				}
				return
			}
		}
		r.wg.Add(1)
		go r.handleConn(conn)
	}
}

func (r *SNIRouter) handleConn(clientConn net.Conn) {
	defer r.wg.Done()
	r.mu.Lock()
	r.activeConns[clientConn] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.activeConns, clientConn)
		r.mu.Unlock()
		_ = clientConn.Close()
	}()

	_ = clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var first [1]byte
	if _, err := io.ReadFull(clientConn, first[:]); err != nil {
		return
	}
	if first[0] == httpsbridge.RouterProbeRequest[0] {
		rest := make([]byte, len(httpsbridge.RouterProbeRequest)-1)
		if _, err := io.ReadFull(clientConn, rest); err == nil && string(append(first[:], rest...)) == httpsbridge.RouterProbeRequest {
			_, _ = io.WriteString(clientConn, httpsbridge.RouterProbeReply)
		}
		return
	}
	_ = clientConn.SetReadDeadline(time.Time{})
	peekConn := &prefixedConn{Conn: clientConn, reader: io.MultiReader(bytes.NewReader(first[:]), clientConn)}
	sni, clientHelloBytes, err := peekClientHelloSNI(peekConn, 5*time.Second)
	if err != nil {
		log.Printf("[SNIRouter] 读取 TLS ClientHello SNI 失败: %v", err)
		return
	}

	key := normalizeSNIDomain(sni)
	r.mu.RLock()
	remoteAddr, ok := r.routes[key]
	r.mu.RUnlock()
	if !ok {
		log.Printf("[SNIRouter] 未授权或未注册的 SNI 域名: %q", sni)
		return
	}

	dialCtx, cancel := context.WithTimeout(r.ctx, 15*time.Second)
	defer cancel()

	remoteConn, err := r.dial(dialCtx, "tcp", remoteAddr)
	if err != nil {
		log.Printf("[SNIRouter] 连接远端失败 (%s → %s): %v", key, remoteAddr, err)
		return
	}
	defer remoteConn.Close()

	if len(clientHelloBytes) > 0 {
		if _, err := remoteConn.Write(clientHelloBytes); err != nil {
			log.Printf("[SNIRouter] 回放 ClientHello 失败 (%s → %s): %v", key, remoteAddr, err)
			return
		}
	}

	var copyWG sync.WaitGroup
	copyWG.Add(2)

	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(remoteConn, clientConn)
		closeWriteConn(remoteConn)
	}()

	go func() {
		defer copyWG.Done()
		_, _ = io.Copy(clientConn, remoteConn)
		closeWriteConn(clientConn)
	}()

	copyWG.Wait()
}

type prefixedConn struct {
	net.Conn
	reader io.Reader
}

func (c *prefixedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func closeWriteConn(c net.Conn) {
	type halfCloser interface {
		CloseWrite() error
	}
	if hc, ok := c.(halfCloser); ok {
		_ = hc.CloseWrite()
		return
	}
	_ = c.Close()
}

// peekClientHelloSNI 利用 Go 标准库 tls.Server 解析明文 ClientHello 提取 SNI，
// 零手工字节偏移解析、支持 TLS 1.2/1.3 及大包分片，且不发送任何服务端响应字节。
func peekClientHelloSNI(conn net.Conn, timeout time.Duration) (string, []byte, error) {
	if timeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(timeout))
		defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	}

	var buf bytes.Buffer
	var sni string
	peekConn := &readOnlyPeekConn{
		reader: io.TeeReader(conn, &buf),
		conn:   conn,
	}

	tlsServer := tls.Server(peekConn, &tls.Config{
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			sni = hello.ServerName
			return nil, errSNIPeekDone
		},
	})
	err := tlsServer.Handshake()
	if sni == "" {
		if err != nil && !errors.Is(err, errSNIPeekDone) {
			return "", buf.Bytes(), err
		}
		return "", buf.Bytes(), errors.New("TLS ClientHello 缺少 SNI ServerName")
	}
	return sni, buf.Bytes(), nil
}

type readOnlyPeekConn struct {
	reader io.Reader
	conn   net.Conn
}

func (c *readOnlyPeekConn) Read(p []byte) (int, error)         { return c.reader.Read(p) }
func (c *readOnlyPeekConn) Write(p []byte) (int, error)        { return 0, io.ErrClosedPipe }
func (c *readOnlyPeekConn) Close() error                       { return nil }
func (c *readOnlyPeekConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *readOnlyPeekConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *readOnlyPeekConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *readOnlyPeekConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *readOnlyPeekConn) SetWriteDeadline(t time.Time) error { return nil }
