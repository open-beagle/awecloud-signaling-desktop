// Package dns 提供本地 DNS 服务器，拦截 .beagle 域名解析
// 监听 127.0.0.1:15353，将 .beagle 域名解析为 VIP 地址（127.1.x.x）
// 非 .beagle 域名转发到上游 DNS
package dns

import (
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// ResolveFunc 域名解析回调函数
// 输入域名（不含末尾点），返回 VIP 地址和是否成功
type ResolveFunc func(domain string) (vip string, ok bool)

// Server 本地 DNS 服务器
type Server struct {
	listenAddr  string
	boundIP     string
	boundPort   int
	conn        *net.UDPConn
	resolve     ResolveFunc
	upstreamDNS string // 上游 DNS 地址（用于转发非受管内网域名）

	suffixMu           sync.RWMutex
	domainSuffix       string
	acceleratedDomains map[string]struct{}

	stopCh chan struct{}
	wg     sync.WaitGroup
}

// NewServer 创建 DNS 服务器
func NewServer(listenAddr string, resolve ResolveFunc) *Server {
	return &Server{
		listenAddr:   listenAddr,
		resolve:      resolve,
		upstreamDNS:  "223.5.5.5:53",
		domainSuffix: ".beagle",
		stopCh:       make(chan struct{}),
	}
}

// SetDomainSuffix 动态设置当前受管内网域名根后缀（同时始终兼容 .beagle）
func (s *Server) SetDomainSuffix(suffix string) {
	trimmed := strings.ToLower(strings.TrimSpace(suffix))
	trimmed = strings.TrimSuffix(trimmed, ".")
	if trimmed != "" && !strings.HasPrefix(trimmed, ".") {
		trimmed = "." + trimmed
	}
	if trimmed == "" || trimmed == "." {
		trimmed = ".beagle"
	}
	s.suffixMu.Lock()
	s.domainSuffix = trimmed
	s.suffixMu.Unlock()
}

// DomainSuffix 返回当前主受管域名根后缀
func (s *Server) DomainSuffix() string {
	s.suffixMu.RLock()
	defer s.suffixMu.RUnlock()
	if s.domainSuffix == "" {
		return ".beagle"
	}
	return s.domainSuffix
}

// SetAcceleratedDomains 动态设置已授权的公网 HTTPS 加速域名集合（仅用于系统 DNS / NRPT 分流，不写 hosts）
func (s *Server) SetAcceleratedDomains(domains []string) {
	clean := SanitizeAcceleratedDomains(domains)
	next := make(map[string]struct{}, len(clean))
	for _, d := range clean {
		next[d] = struct{}{}
	}
	s.suffixMu.Lock()
	s.acceleratedDomains = next
	s.suffixMu.Unlock()
}

// AcceleratedDomains returns a sorted copy of the locally synced HTTPS
// domains. Reading this snapshot does not fetch resources or alter routing.
func (s *Server) AcceleratedDomains() []string {
	s.suffixMu.RLock()
	domains := make([]string, 0, len(s.acceleratedDomains))
	for domain := range s.acceleratedDomains {
		domains = append(domains, domain)
	}
	s.suffixMu.RUnlock()
	sort.Strings(domains)
	return domains
}

func (s *Server) matchesAcceleratedDomain(domain string) bool {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	s.suffixMu.RLock()
	_, ok := s.acceleratedDomains[lower]
	s.suffixMu.RUnlock()
	return ok
}

func (s *Server) matchesManagedSuffix(domain string) bool {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if strings.HasSuffix(lower, ".beagle") {
		return true
	}
	s.suffixMu.RLock()
	suffix := s.domainSuffix
	s.suffixMu.RUnlock()
	return suffix != "" && strings.HasSuffix(lower, suffix)
}

// ListenAddr 返回实际绑定生效的 UDP 监听地址
func (s *Server) ListenAddr() string {
	if s.boundIP != "" && s.boundPort > 0 {
		return fmt.Sprintf("%s:%d", s.boundIP, s.boundPort)
	}
	return s.listenAddr
}

// ListenIP 返回实际绑定的本地回环 IP
func (s *Server) ListenIP() string {
	if s.boundIP != "" {
		return s.boundIP
	}
	host, _, err := net.SplitHostPort(s.listenAddr)
	if err == nil && host != "" {
		return host
	}
	return "127.0.0.2"
}

// ListenPort 返回实际绑定的 UDP 端口
func (s *Server) ListenPort() int {
	if s.boundPort > 0 {
		return s.boundPort
	}
	return RecommendedPort()
}

// Start 启动 DNS 服务器（若 127.0.0.2:53 被同机其他实例占用，自动顺延尝试 127.0.0.3..127.0.0.9:53）
func (s *Server) Start() error {
	candidates := []string{s.listenAddr}
	if host, port, err := net.SplitHostPort(s.listenAddr); err == nil && host == "127.0.0.2" && port == "53" {
		for lastOctet := 3; lastOctet <= 9; lastOctet++ {
			candidates = append(candidates, fmt.Sprintf("127.0.0.%d:53", lastOctet))
		}
	}

	var conn *net.UDPConn
	var lastErr error
	for _, candidate := range candidates {
		addr, err := net.ResolveUDPAddr("udp", candidate)
		if err != nil {
			lastErr = fmt.Errorf("解析监听地址失败: %w", err)
			continue
		}
		c, err := net.ListenUDP("udp", addr)
		if err != nil {
			lastErr = err
			continue
		}
		conn = c
		s.listenAddr = candidate
		if udpAddr, ok := c.LocalAddr().(*net.UDPAddr); ok && udpAddr != nil {
			s.boundIP = udpAddr.IP.String()
			s.boundPort = udpAddr.Port
		}
		break
	}
	if conn == nil {
		return fmt.Errorf("监听 DNS 端口失败: %w", lastErr)
	}

	s.conn = conn
	log.Printf("[DNS] 本地 DNS 服务器已启动: %s", s.ListenAddr())

	s.wg.Add(1)
	go s.serve()

	return nil
}

// Stop 停止 DNS 服务器
func (s *Server) Stop() {
	close(s.stopCh)
	if s.conn != nil {
		s.conn.Close()
	}
	s.wg.Wait()
	log.Printf("[DNS] 本地 DNS 服务器已停止")
}

// CanaryDomainForSuffix 返回用于端到端检测系统 DNS 是否真实路由至本地 DNS 服务的金丝雀域名
func CanaryDomainForSuffix(suffix string) string {
	return "_dns-check" + NormalizeManagedSuffix(suffix)
}

func isCanaryCheckDomain(domain string) bool {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	return strings.HasPrefix(lower, "_dns-check.")
}

// serve 处理 DNS 请求
func (s *Server) serve() {
	defer s.wg.Done()

	buf := make([]byte, 1500)
	for {
		select {
		case <-s.stopCh:
			return
		default:
		}

		n, remoteAddr, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-s.stopCh:
				return
			default:
				log.Printf("[DNS] 读取请求失败: %v", err)
				continue
			}
		}

		// 异步处理请求
		packet := make([]byte, n)
		copy(packet, buf[:n])
		go s.handleQuery(packet, remoteAddr)
	}
}

// handleQuery 处理单个 DNS 查询
func (s *Server) handleQuery(packet []byte, remoteAddr *net.UDPAddr) {
	// 解析查询域名与 Question 段结束偏移（剥离 EDNS0 OPT 等 Additional 段）
	domain, qtype, questionEnd, err := parseDNSQuestion(packet)
	if err != nil {
		log.Printf("[DNS] 解析查询失败: %v", err)
		return
	}

	// 去掉末尾的点
	domain = strings.TrimSuffix(domain, ".")

	// 检查是否是受管零信任内网域名（含动态品牌后缀与 .beagle）
	// 对所有受管后缀请求均在本地闭环响应，绝不将 AAAA / HTTPS 等查询转发至公网 DNS 造成阻塞或隐私泄露
	if s.matchesManagedSuffix(domain) {
		if qtype != 1 { // 非 A 记录（如 Windows 双栈并发发起的 AAAA qtype=28）直接返回 NODATA
			resp := buildDNSNoData(packet, questionEnd)
			s.conn.WriteToUDP(resp, remoteAddr)
			return
		}
		if isCanaryCheckDomain(domain) {
			resp := buildDNSResponse(packet, questionEnd, "127.0.0.1")
			s.conn.WriteToUDP(resp, remoteAddr)
			return
		}
		vip, ok := s.resolve(domain)
		if ok {
			resp := buildDNSResponse(packet, questionEnd, vip)
			s.conn.WriteToUDP(resp, remoteAddr)
			log.Printf("[DNS] 解析: %s → %s", domain, vip)
			return
		}
		// 域名未注册，返回 NXDOMAIN
		resp := buildDNSNXDomain(packet, questionEnd)
		s.conn.WriteToUDP(resp, remoteAddr)
		log.Printf("[DNS] 域名未注册: %s", domain)
		return
	}

	// 已授权的公网 HTTPS 加速域名（通过系统 NRPT / /etc/resolver 分流至此，不污染 hosts）
	if s.matchesAcceleratedDomain(domain) {
		if targetIP, ok := s.resolve(domain); ok && targetIP != "" {
			if qtype != 1 { // 入口就绪时阻止 IPv6 / HTTPS 记录绕过本地 443
				resp := buildDNSNoData(packet, questionEnd)
				s.conn.WriteToUDP(resp, remoteAddr)
				return
			}
			resp := buildDNSResponse(packet, questionEnd, targetIP)
			s.conn.WriteToUDP(resp, remoteAddr)
			log.Printf("[DNS] 公网加速解析: %s → %s", domain, targetIP)
			return
		}
		// 入口未就绪时所有记录类型都回退公网，不能仅放行 A 而屏蔽 AAAA。
	}

	// 非受管域名，转发到上游 DNS
	resp, err := s.forwardToUpstream(packet)
	if err != nil {
		log.Printf("[DNS] 转发到上游失败: %v", err)
		resp = buildDNSServerFailure(packet, questionEnd)
	}
	s.conn.WriteToUDP(resp, remoteAddr)
}

// forwardToUpstream 转发查询到上游 DNS
func (s *Server) forwardToUpstream(packet []byte) ([]byte, error) {
	upstreamAddr, err := net.ResolveUDPAddr("udp", s.upstreamDNS)
	if err != nil {
		return nil, err
	}

	conn, err := net.DialUDP("udp", nil, upstreamAddr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	if _, err := conn.Write(packet); err != nil {
		return nil, err
	}

	buf := make([]byte, 1500)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, err
	}

	return buf[:n], nil
}

// parseDNSQuestion 从 DNS 报文中解析查询域名、类型和第一个 Question 结束字节偏移
func parseDNSQuestion(packet []byte) (string, uint16, int, error) {
	if len(packet) < 12 {
		return "", 0, 0, fmt.Errorf("报文太短")
	}

	// 跳过 DNS 头部（12 字节）
	offset := 12
	var parts []string

	for offset < len(packet) {
		length := int(packet[offset])
		if length == 0 {
			offset++
			break
		}
		if (length & 0xc0) == 0xc0 {
			if offset+2 > len(packet) {
				return "", 0, 0, fmt.Errorf("压缩指针越界")
			}
			offset += 2
			break
		}
		offset++
		if offset+length > len(packet) {
			return "", 0, 0, fmt.Errorf("域名标签越界")
		}
		parts = append(parts, string(packet[offset:offset+length]))
		offset += length
	}

	if offset+4 > len(packet) {
		return "", 0, 0, fmt.Errorf("查询类型越界")
	}

	qtype := binary.BigEndian.Uint16(packet[offset : offset+2])
	questionEnd := offset + 4
	domain := strings.Join(parts, ".")

	return domain, qtype, questionEnd, nil
}

// cloneHeaderAndQuestion 仅复制 DNS Header + Question 段并清零 NSCOUNT/ARCOUNT，避免 EDNS0 OPT 附加段破坏段序
func cloneHeaderAndQuestion(query []byte, questionEnd int) []byte {
	if questionEnd < 12 || questionEnd > len(query) {
		questionEnd = len(query)
	}
	resp := make([]byte, questionEnd)
	copy(resp, query[:questionEnd])
	if len(resp) >= 12 {
		resp[4] = 0x00
		resp[5] = 0x01 // QDCOUNT=1
		resp[6] = 0x00
		resp[7] = 0x00 // ANCOUNT=0
		resp[8] = 0x00
		resp[9] = 0x00 // NSCOUNT=0
		resp[10] = 0x00
		resp[11] = 0x00 // ARCOUNT=0
	}
	return resp
}

// buildDNSResponse 构建 DNS A 记录响应
func buildDNSResponse(query []byte, questionEnd int, ip string) []byte {
	parsedIP := net.ParseIP(ip).To4()
	if parsedIP == nil {
		return buildDNSServerFailure(query, questionEnd)
	}

	resp := cloneHeaderAndQuestion(query, questionEnd)

	// 设置响应标志
	resp[2] = 0x81 // QR=1, Opcode=0, AA=1
	resp[3] = 0x80 // RA=1, RCODE=0 (No Error)

	// 设置 Answer Count = 1
	resp[6] = 0x00
	resp[7] = 0x01

	// 追加 Answer 段
	// Name: 指针指向 Question 中的域名（offset 12）
	answer := []byte{
		0xc0, 0x0c, // 名称指针
		0x00, 0x01, // Type: A
		0x00, 0x01, // Class: IN
		0x00, 0x00, 0x00, 0x05, // TTL: 5 秒（支持用户随时切换短域名立即生效）
		0x00, 0x04, // RDLENGTH: 4
	}
	answer = append(answer, parsedIP...)

	return append(resp, answer...)
}

// buildDNSNoData 构建 NODATA 响应（RCODE=0, ANCOUNT=0，用于快速结束双栈 AAAA 查询）
func buildDNSNoData(query []byte, questionEnd int) []byte {
	resp := cloneHeaderAndQuestion(query, questionEnd)
	resp[2] = 0x81 // QR=1, AA=1
	resp[3] = 0x80 // RA=1, RCODE=0 (No Error)
	return resp
}

// buildDNSNXDomain 构建 NXDOMAIN 响应
func buildDNSNXDomain(query []byte, questionEnd int) []byte {
	resp := cloneHeaderAndQuestion(query, questionEnd)
	resp[2] = 0x81 // QR=1, AA=1
	resp[3] = 0x83 // RA=1, RCODE=3 (NXDOMAIN)
	return resp
}

// buildDNSServerFailure 构建 Server Failure 响应
func buildDNSServerFailure(query []byte, questionEnd int) []byte {
	resp := cloneHeaderAndQuestion(query, questionEnd)
	resp[2] = 0x81 // QR=1, AA=1
	resp[3] = 0x82 // RA=1, RCODE=2 (Server Failure)
	return resp
}
