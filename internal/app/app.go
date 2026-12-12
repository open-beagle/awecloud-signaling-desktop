package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/banner"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/client"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/config"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/containerroute"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/diagnostics"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/dns"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/launcher"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/launcheripc"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/proxy"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/rdp"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/serviceroute"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/tailscale"
	appVersion "github.com/open-beagle/awecloud-signaling-desktop/internal/version"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/vip"
)

// App struct
type App struct {
	mainApp      *application.App
	mainWindow   *application.WebviewWindow
	appIcon      []byte
	shutdownOnce sync.Once

	desktopClient      *client.DesktopClient
	tsManager          *tailscale.Manager
	authResult         *client.AuthResult
	loginWindow        *application.WebviewWindow // 兼容保留字段
	pendingLoginClient *client.DesktopClient      // 当前等待默认浏览器回调的临时 gRPC 客户端
	loginWaitCancelled bool                       // 用户是否主动取消浏览器登录等待
	loginMutex         sync.Mutex                 // 保护登录等待与窗口状态

	// ZTNA: DNS 劫持 + VIP 分配 + 本地代理
	dnsServer         *dns.Server
	vipAllocator      *vip.Allocator
	networkCfg        *vip.NetworkConfig // VIP 网络配置（macOS loopback alias 管理）
	proxyManager      *proxy.Manager
	httpsRouter       *proxy.SNIRouter       // 单入口本地 HTTPS TLS SNI 无解密透传路由器
	svcProxyMgr       *proxy.SVCProxyManager // K8S Service gRPC 代理管理器
	containerRoutes   *containerroute.Manager
	serviceRoutes     *serviceroute.Manager
	rdpDetector       *rdp.Detector
	rdpDetectorCancel context.CancelFunc
	rdpInbound        *rdp.InboundGate
	rdpOutbound       *rdp.OutboundManager

	tenantMutex            sync.Mutex
	tenantOperationMutex   sync.Mutex
	portPreferenceMutex    sync.RWMutex
	activeTenantID         string
	allowedAccountDomains  map[string]struct{}
	allowedTenantDomains   map[string]struct{}
	lastSyncedHTTPSDomains string
	tenantResources        []*client.ResourceInfo
	updateMutex            sync.Mutex
	updateManifest         *launcher.PublicManifest
	updateCheckedAt        time.Time
	updateExit             func()
}

// NewApp creates a new App application struct
func New() *App {
	return &App{}
}

// SetRuntime attaches the Wails application resources used by window and tray actions.
func (a *App) SetRuntime(mainApp *application.App, mainWindow *application.WebviewWindow, appIcon []byte) {
	a.mainApp = mainApp
	a.mainWindow = mainWindow
	a.appIcon = appIcon
	if mainApp != nil {
		mainApp.OnShutdown(a.shutdown)
	}
}

// Startup initializes the desktop service after the Wails runtime is ready.
func (a *App) Startup() {
	log.SetOutput(&logWriter{})
	log.SetFlags(0) // 移除默认的时间戳，使用自定义格式

	// 打印启动横幅
	banner.Print()

	cfg, err := config.Load()
	if err != nil {
		log.Printf("Failed to load config: %v", err)
		return
	}

	config.GlobalConfig = cfg
	log.Printf("Using server address: %s", config.GlobalConfig.ServerAddress)

	a.setupSystemTray()
	log.Printf("System tray started")
}

func (a *App) setupSystemTray() {
	if a.mainApp == nil {
		log.Printf("[App] mainApp is nil, cannot setup system tray")
		return
	}

	systray := a.mainApp.SystemTray.New()
	systray.SetIcon(a.appIcon)

	menu := a.mainApp.NewMenu()
	menu.Add("显示窗口").OnClick(func(ctx *application.Context) {
		if a.mainWindow != nil {
			a.mainWindow.Show()
			a.mainWindow.Focus()
		}
	})
	menu.AddSeparator()
	menu.Add("退出").OnClick(func(ctx *application.Context) {
		a.shutdown()
		a.mainApp.Quit()
	})
	systray.SetMenu(menu)

	systray.OnClick(func() {
		if a.mainWindow != nil {
			a.mainWindow.Show()
			a.mainWindow.Focus()
		}
	})

	systray.OnRightClick(func() {
		systray.OpenMenu()
	})
}

func (a *App) shutdown() {
	a.shutdownOnce.Do(a.shutdownRuntime)
}

func (a *App) shutdownRuntime() {
	// 清理 ZTNA 网络栈与 RDP 运行态
	a.stopRDPRuntime()
	a.cleanupZTNA()

	if a.desktopClient != nil {
		a.desktopClient.Stop()
	}
	if a.tsManager != nil {
		a.tsManager.Disconnect()
	}
	log.Printf("Desktop app shutdown")
}

// cleanupZTNA 清理 ZTNA 网络栈
func (a *App) cleanupZTNA() {
	// 清理系统 DNS 配置
	if err := dns.CleanupSystemDNS(); err != nil {
		log.Printf("[App] 清理系统 DNS 失败: %v", err)
	}

	// 停止 DNS 服务器
	if a.dnsServer != nil {
		a.dnsServer.Stop()
		a.dnsServer = nil
	}

	// 停止所有代理
	if a.proxyManager != nil {
		a.proxyManager.StopAll()
		a.proxyManager = nil
	}

	// 停止单入口 HTTPS SNI 透传路由器
	if a.httpsRouter != nil {
		a.httpsRouter.Stop()
		a.httpsRouter = nil
	}

	// 停止所有 SVCProxy 代理
	if a.svcProxyMgr != nil {
		a.svcProxyMgr.StopAll()
		a.svcProxyMgr = nil
	}

	// 停止主控端本地 RDP 代理
	if a.rdpOutbound != nil {
		a.rdpOutbound.StopAll()
		a.rdpOutbound = nil
	}

	// 清理 VIP 网络配置（macOS 上删除 loopback alias）
	if a.networkCfg != nil {
		a.networkCfg.Cleanup()
		a.networkCfg = nil
	}

	// 清空 VIP 分配器
	a.vipAllocator = nil
	a.containerRoutes = nil
	a.serviceRoutes = nil
}

func (a *App) clearTenantContext() {
	a.tenantMutex.Lock()
	a.activeTenantID = ""
	a.allowedAccountDomains = nil
	a.allowedTenantDomains = nil
	a.tenantResources = nil
	a.tenantMutex.Unlock()
	if a.desktopClient != nil {
		a.desktopClient.ClearResourceCaches()
	}
}

// teardownLocalSession removes all locally usable state from the previous
// identity. It intentionally does not alter the persisted login config; the
// caller commits new credentials only after the next authentication succeeds.
func (a *App) teardownLocalSession() {
	a.stopRDPRuntime()
	a.cleanupZTNA()
	if a.tsManager != nil {
		_ = a.tsManager.Disconnect()
		a.tsManager = nil
	}
	if a.desktopClient != nil {
		a.desktopClient.ClearResourceCaches()
		a.desktopClient.Stop()
		a.desktopClient = nil
	}
	a.authResult = nil
	a.clearTenantContext()
}

// Login 使用已保存的凭证自动认证
func (a *App) Login(serverAddr, clientName, clientSecret string, rememberMe bool) error {
	log.Printf("[App] Login: serverAddr=%s, clientName=%s, rememberMe=%v", serverAddr, clientName, rememberMe)
	if a.desktopClient != nil || a.tsManager != nil {
		a.teardownLocalSession()
	}

	config.GlobalConfig.SelectServer(serverAddr)
	config.GlobalConfig.ClientID = clientName
	config.GlobalConfig.RememberMe = rememberMe

	// 创建客户端
	log.Printf("[App] Creating Desktop client for: %s", serverAddr)
	a.desktopClient = client.NewDesktopClient(serverAddr)

	// 设置重连回调
	a.desktopClient.SetReconnectCallback(func(reason client.ReconnectReason, message string) error {
		log.Printf("[App] Reconnect callback: reason=%v, message=%s", reason, message)

		// 用户禁用或凭证无效时，直接退出程序
		if reason == client.ReconnectReasonDisabled || reason == client.ReconnectReasonInvalidCred {
			log.Printf("[App] User disabled or invalid credentials, exiting application")
			os.Exit(0)
			return nil
		}

		return nil
	})

	if err := a.desktopClient.Start(); err != nil {
		return fmt.Errorf("failed to start desktop client: %w", err)
	}
	log.Printf("[App] Desktop client started successfully")

	// 必须有保存的凭证才能使用此方法
	if !config.GlobalConfig.HasValidToken() {
		a.desktopClient.Stop()
		a.desktopClient = nil
		return fmt.Errorf("无有效凭证，请使用 Logto 登录")
	}

	log.Printf("Attempting authentication with saved credentials...")
	// 解析 desktop_id 和 secret
	parts := strings.Split(config.GlobalConfig.DeviceToken, ":")
	if len(parts) != 2 {
		a.desktopClient.Stop()
		a.desktopClient = nil
		return fmt.Errorf("invalid device token format")
	}

	var desktopID uint64
	fmt.Sscanf(parts[0], "%d", &desktopID)
	secret := parts[1]

	a.initRDPRuntimeForClient(a.desktopClient)

	authResult, err := a.desktopClient.Authenticate(desktopID, secret)
	if err != nil {
		a.stopRDPRuntime()
		a.desktopClient.Stop()
		a.desktopClient = nil
		return fmt.Errorf("authentication failed: %w", err)
	}

	a.authResult = authResult
	a.reportLauncherServerHealthy()

	log.Printf("Config: Server=%s, DesktopID=%d",
		config.GlobalConfig.ServerAddress, authResult.DesktopID)
	log.Printf("Authentication successful: %s", authResult.Message)

	// 登录成功后自动初始化隧道
	log.Printf("Initializing tunnel after login...")
	if err := a.initializeTailscale(); err != nil {
		log.Printf("Warning: Failed to initialize tunnel: %v", err)
		// 不返回错误，允许用户继续使用，后续可以重试
	} else {
		log.Printf("Tunnel initialized successfully, IP: %s", a.tsManager.GetIP())
	}

	return nil
}

func (a *App) initializeTailscale() error {
	if a.tsManager != nil && a.tsManager.IsConnected() {
		log.Printf("[App] Tunnel already connected")
		return nil
	}

	if a.authResult == nil {
		return fmt.Errorf("not authenticated")
	}

	log.Printf("[App] Initializing tunnel client...")

	// 从认证结果获取隧道配置
	tsAuth := a.desktopClient.GetTailscaleAuth(a.authResult)
	log.Printf("[App] Tunnel auth: control_url=%s", tsAuth.ControlURL)

	a.tsManager = tailscale.NewManagerForServer(config.GlobalConfig.ServerAddress)

	hostname := a.authResult.DeviceName
	if hostname == "" {
		// 回退方案：如果没有设备名，使用 desktop-{ID}
		hostname = fmt.Sprintf("desktop-%d", a.authResult.DesktopID)
	}
	if err := a.tsManager.Connect(tsAuth.ControlURL, tsAuth.AuthKey, hostname); err != nil {
		a.tsManager = nil
		return fmt.Errorf("连接隧道失败: %w", err)
	}

	log.Printf("[App] Tunnel connected, IP: %s", a.tsManager.GetIP())

	// 设置隧道状态查询回调（用于心跳重连时获取最新状态）
	a.desktopClient.SetTunnelStatusCallback(func() (string, bool) {
		if a.tsManager != nil && a.tsManager.IsConnected() {
			return a.tsManager.GetIP(), true
		}
		return "", false
	})

	// 更新心跳信息
	a.desktopClient.UpdateHeartbeat(a.tsManager.GetIP(), true)
	a.attachRDPToTunnel()

	// 初始化 ZTNA 网络栈（DNS + VIP + Proxy）
	if err := a.initializeZTNA(); err != nil {
		log.Printf("[App] Warning: ZTNA 初始化失败: %v", err)
		// 不返回错误，基础隧道已连接，ZTNA 是增强功能
	}

	return nil
}

// initializeZTNA 初始化 ZTNA 网络栈（DNS 劫持 + VIP 分配 + 本地代理）
func (a *App) initializeZTNA() error {
	log.Printf("[App] 初始化 ZTNA 网络栈...")

	// 1. 创建 VIP 分配器
	a.vipAllocator = vip.NewAllocator()

	// 1.5 初始化 VIP 网络配置（macOS 上管理 loopback alias）
	a.networkCfg = vip.NewNetworkConfig()
	if err := a.networkCfg.Setup(); err != nil {
		log.Printf("[App] Warning: VIP 网络配置失败: %v", err)
	}

	// 设置 VIP 分配回调（macOS 上按需添加 loopback alias）
	a.vipAllocator.SetOnAllocate(func(vipAddr string) error {
		return a.networkCfg.AddAlias(vipAddr)
	})

	// 2. 创建本地代理管理器（使用 tsnet Dial）
	a.proxyManager = proxy.NewManager(a.tsManager.Dial)
	a.httpsRouter = proxy.NewSNIRouter(a.tsManager.Dial, func(ip string) error {
		if a.networkCfg == nil {
			return nil
		}
		return a.networkCfg.AddAlias(ip)
	})
	a.containerRoutes = containerroute.NewManager(a.vipAllocator, a.proxyManager)

	// 2.5 创建 K8S Service gRPC 代理管理器
	a.svcProxyMgr = proxy.NewSVCProxyManager(a.tsManager.Dial)
	a.serviceRoutes = serviceroute.NewManager(a.vipAllocator, a.svcProxyMgr)

	// 2.6 创建远程桌面主控端本地按需代理管理器
	a.initRDPOutbound()

	// 3. 创建并启动本地 DNS 服务器
	// 使用平台推荐地址：macOS 用 127.0.0.1:15353（macOS 默认无 127.0.0.2），其他平台优先 127.0.0.2:53（冲突时自动顺延 127.0.0.3:53）
	dnsAddr := dns.RecommendedListenAddr()
	activeSuffix := ".beagle"
	if a.desktopClient != nil {
		activeSuffix = a.desktopClient.GetDomainSuffix()
	}

	a.dnsServer = dns.NewServer(dnsAddr, a.resolveDomain)
	a.dnsServer.SetDomainSuffix(activeSuffix)
	if err := a.dnsServer.Start(); err != nil {
		return fmt.Errorf("启动 DNS 服务器失败: %w", err)
	}

	// 4. 配置系统 DNS 与确定性受管 hosts（支持 Proxifier 自动旁路；通配系统解析或受管 hosts 已就绪时零弹窗）
	if err := a.syncSystemDNSAndHosts(activeSuffix, allowAutomaticDNSElevation(), false, true); err != nil {
		log.Printf("[App] Warning: 系统 DNS 配置暂未就绪: %v", err)
		// 不返回错误，前端可一键触发启用或点击远程桌面时自动同步恢复
	}

	log.Printf("[App] ZTNA 网络栈已就绪（DNS=%s, suffix=%s）", a.dnsServer.ListenAddr(), activeSuffix)
	a.emitFrontendEvent("domain:updated", map[string]any{
		"domain_suffix": activeSuffix,
	})
	return nil
}

func (a *App) isDomainAllowed(domain string) bool {
	normalizedDomain := normalizeDomain(domain)
	a.tenantMutex.Lock()
	_, accountAllowed := a.allowedAccountDomains[normalizedDomain]
	_, tenantAllowed := a.allowedTenantDomains[normalizedDomain]
	hasTenantScope := a.activeTenantID != ""
	a.tenantMutex.Unlock()
	return !hasTenantScope || accountAllowed || tenantAllowed
}

// resolveDomain DNS 解析回调：查询 Server → 分配 VIP → 启动代理
func (a *App) resolveDomain(domain string) (string, bool) {
	if a.rdpOutbound != nil {
		if rdpVIP, ok := a.rdpOutbound.ResolveVIP(domain); ok {
			return rdpVIP, true
		}
	}
	if !a.isDomainAllowed(domain) {
		log.Printf("[App] DNS 解析拒绝: 域名不属于当前账号或 Tenant (%s)", domain)
		return "", false
	}
	if a.vipAllocator == nil {
		return "", false
	}
	if a.httpsRouter != nil && a.httpsRouter.HasRoute(domain) {
		if listenIP := a.httpsRouter.ListenIP(); listenIP != "" {
			if err := ensureHTTPSBrowserEntryReady(); err == nil {
				return listenIP, true
			}
		}
	}
	// 先检查是否已有 VIP 映射
	if existingVIP, ok := a.vipAllocator.GetVIP(domain); ok {
		return existingVIP, true
	}

	// 查询 Server 域名解析
	if a.desktopClient == nil {
		log.Printf("[App] DNS 解析失败: 未登录")
		return "", false
	}

	result, err := a.desktopClient.ResolveDomain(domain)
	if err != nil {
		log.Printf("[App] DNS 解析失败 (%s): %v", domain, err)
		return "", false
	}

	if result.DomainType != "ssh" && result.DomainType != "k8sapi" && result.DomainType != "https" {
		log.Printf("[App] DNS 解析拒绝: 不支持的域名类型 %s", result.DomainType)
		return "", false
	}

	remoteAddr := fmt.Sprintf("%s:%d", result.AgentIP, result.TargetPort)

	// HTTPS 加速域名走本地 TLS SNI 无解密透传；macOS 的浏览器 443 入口由受控辅助服务提供。
	if result.DomainType == "https" && a.httpsRouter != nil {
		listenIP, err := a.httpsRouter.EnsureStarted()
		if err != nil {
			log.Printf("[App] 单入口 HTTPS SNI 透传启动失败 (%s → %s): %v", domain, remoteAddr, err)
			return "", false
		}
		if err := ensureHTTPSBrowserEntryReady(); err != nil {
			log.Printf("[App] HTTPS 浏览器入口未就绪 (%s): %v", domain, err)
			return "", false
		}
		a.httpsRouter.SetRoute(domain, remoteAddr)
		log.Printf("[App] HTTPS SNI 路由已注册: %s:%d → %s (domain=%s)",
			listenIP, proxy.HTTPSListenPort, remoteAddr, domain)
		return listenIP, true
	}

	// 分配 VIP（SSH / K8S API 保持每域名独立 VIP）
	vipAddr, err := a.vipAllocator.Allocate(domain)
	if err != nil {
		log.Printf("[App] VIP 分配失败 (%s): %v", domain, err)
		return "", false
	}

	localPort := result.TargetPort
	switch result.DomainType {
	case "ssh":
		localPort = 22
	default:
		localPort = 6443
	}
	target := proxy.Target{
		Domain: domain, VIP: vipAddr, RemoteAddr: remoteAddr, Port: localPort,
		TLS: result.DomainType == "k8sapi",
	}
	if err := a.proxyManager.StartProxy(target); err != nil {
		log.Printf("[App] 代理启动失败 (%s → %s): %v", domain, remoteAddr, err)
	} else {
		log.Printf("[App] 代理已启动: %s:%d → %s (domain=%s, type=%s)",
			vipAddr, localPort, remoteAddr, domain, result.DomainType)
	}

	return vipAddr, true
}

func (a *App) Logout() {
	log.Printf("[App] Logout called")

	// 先调用 Server gRPC 注销（安全离场）
	// 在 goroutine 中执行，最多等 3 秒，避免阻塞前端
	if a.desktopClient != nil {
		done := make(chan struct{})
		go func() {
			a.desktopClient.Logout()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			log.Printf("[App] gRPC Logout 超时，跳过")
		}
	}

	// 清理 ZTNA 网络栈与 RDP 运行态
	a.stopRDPRuntime()
	a.cleanupZTNA()

	// 断开隧道（也加超时保护）
	if a.tsManager != nil {
		done := make(chan struct{})
		go func() {
			a.tsManager.Disconnect()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			log.Printf("[App] Tunnel disconnect 超时，跳过")
		}
		a.tsManager = nil
	}

	// 停止 gRPC 客户端
	if a.desktopClient != nil {
		a.desktopClient.Stop()
		a.desktopClient = nil
	}

	a.authResult = nil
	a.clearTenantContext()

	// 清除认证信息（保留服务器地址）
	config.GlobalConfig.ClearToken()
	config.GlobalConfig.ClientID = ""
	config.GlobalConfig.RememberMe = false

	if err := config.GlobalConfig.Save(); err != nil {
		log.Printf("[App] Failed to save config after logout: %v", err)
	} else {
		log.Printf("[App] Config cleared and saved")
	}

	log.Printf("[App] Logout completed")
}

// ServiceInfo 服务信息（用于前端显示）
type ServiceInfo struct {
	InstanceID       uint   `json:"instance_id"`
	InstanceName     string `json:"instance_name"`
	AgentName        string `json:"agent_name"`
	Description      string `json:"description"`
	ServicePort      int    `json:"service_port"`
	ServiceIP        string `json:"service_ip"`
	PreferredPort    int    `json:"preferred_port,omitempty"`
	Status           string `json:"status,omitempty"`
	IsFavorite       bool   `json:"is_favorite"`
	AgentTailscaleIP string `json:"agent_tailscale_ip,omitempty"`
	ListenPort       int    `json:"listen_port,omitempty"`
	TargetAddr       string `json:"target_addr,omitempty"`
	ServiceID        string `json:"service_id,omitempty"` // 服务唯一标识
}

func (a *App) GetServices() ([]*ServiceInfo, error) {
	log.Printf("[App] GetServices called")

	if a.desktopClient == nil {
		log.Printf("[App] GetServices error: not logged in")
		return nil, fmt.Errorf("not logged in")
	}

	// 从客户端获取已授权服务
	authorizedServices := a.desktopClient.GetAuthorizedServices()
	log.Printf("[App] Got %d authorized services", len(authorizedServices))

	// 获取收藏列表
	favoriteIDs, err := a.desktopClient.GetFavoriteServices()
	if err != nil {
		log.Printf("[App] Failed to get favorite services: %v", err)
		favoriteIDs = []string{} // 失败时使用空列表
	}
	favoriteMap := make(map[string]bool)
	for _, id := range favoriteIDs {
		favoriteMap[id] = true
	}

	// 转换为前端格式
	services := make([]*ServiceInfo, 0, len(authorizedServices))
	for i, svc := range authorizedServices {
		// 解析 listen_addr（格式：IP:端口）
		var agentIP string
		var listenPort int
		if svc.ListenAddr != "" {
			parts := strings.Split(svc.ListenAddr, ":")
			if len(parts) == 2 {
				agentIP = parts[0]
				fmt.Sscanf(parts[1], "%d", &listenPort)
			}
		}

		// 服务 ID 就是 svc.Id
		serviceID := svc.Id
		isFavorite := favoriteMap[serviceID]

		services = append(services, &ServiceInfo{
			InstanceID:       uint(i + 1), // 临时使用索引作为ID
			InstanceName:     svc.Name,
			AgentName:        svc.AgentName,
			Description:      "",
			ServicePort:      0,
			ServiceIP:        "",
			Status:           "online",
			IsFavorite:       isFavorite,
			AgentTailscaleIP: agentIP,
			ListenPort:       listenPort,
			TargetAddr:       svc.TargetAddr,
			ServiceID:        serviceID, // 添加服务 ID 字段
		})
	}

	log.Printf("[App] Returning %d services", len(services))
	return services, nil
}

func (a *App) IsAuthenticated() bool {
	return a.desktopClient != nil && a.desktopClient.IsAuthenticated()
}

func (a *App) GetConfig() *config.Config {
	return config.GlobalConfig
}

type VersionInfo struct {
	Version          string `json:"version"`
	MarketingVersion string `json:"marketingVersion"`
	GitCommit        string `json:"gitCommit"`
	CommitTime       string `json:"commitTime"`
	BuildNumber      string `json:"buildNumber"`
}

func (a *App) GetVersion() *VersionInfo {
	return &VersionInfo{
		Version:          appVersion.Version,
		MarketingVersion: appVersion.MarketingVersion,
		GitCommit:        appVersion.GitCommit,
		CommitTime:       appVersion.BuildTime,
		BuildNumber:      appVersion.BuildNumber,
	}
}

type DesktopUpdateState struct {
	CurrentVersion        string                   `json:"current_version"`
	CurrentDisplayVersion string                   `json:"current_display_version"`
	CurrentCommitID       string                   `json:"current_commit_id"`
	CurrentCommitTime     string                   `json:"current_commit_time"`
	CheckedAt             string                   `json:"checked_at"`
	Manifest              *launcher.PublicManifest `json:"manifest"`
}

func (a *App) CheckDesktopUpdate() (*DesktopUpdateState, error) {
	a.updateMutex.Lock()
	defer a.updateMutex.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	updateServerAddress := launcher.ResolveUpdateServerAddress(config.GlobalConfig.ServerAddress)
	manifest, err := launcher.FetchPublicManifest(ctx, updateServerAddress)
	if err != nil {
		a.updateManifest = nil
		a.updateCheckedAt = time.Time{}
		log.Printf("[Updater] Desktop manifest check failed: %v", err)
		return nil, err
	}
	a.updateCheckedAt = time.Now().UTC()
	manifest.Update = launcher.EvaluateDesktopUpdate(appVersion.Version, appVersion.GitCommit, manifest)
	a.updateManifest = manifest
	log.Printf("[Updater] Desktop manifest checked: current=%s@%s target=%s@%s available=%v", appVersion.Version, appVersion.GitCommit, manifest.Release.Version, manifest.Release.CommitID, manifest.Update.Available)
	return &DesktopUpdateState{
		CurrentVersion: appVersion.Version, CurrentCommitID: appVersion.GitCommit,
		CurrentDisplayVersion: appVersion.MarketingVersion,
		CurrentCommitTime:     appVersion.BuildTime, CheckedAt: a.updateCheckedAt.Format(time.RFC3339), Manifest: manifest,
	}, nil
}

func (a *App) ApplyDesktopUpdate(req *launcheripc.UpdateApplyRequest) (*launcheripc.UpdateAccepted, error) {
	if runtime.GOOS == "darwin" {
		return a.applyMacOSInstallerUpdate(req)
	}
	ipcClient, err := launcheripc.NewClientFromEnv()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	accepted, err := ipcClient.ApplyUpdate(ctx, req)
	if err != nil {
		return nil, err
	}
	if !accepted.Accepted || accepted.Phase != "waiting_for_exit" {
		return nil, errors.New("Launcher did not accept the Desktop update handoff")
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		if a.updateExit != nil {
			a.updateExit()
			return
		}
		a.shutdown()
		if a.mainApp != nil {
			a.mainApp.Quit()
		}
	}()
	return accepted, nil
}

func (a *App) reportLauncherServerHealthy() {
	operationID := strings.TrimSpace(os.Getenv(launcheripc.EnvUpdateOperationID))
	if operationID == "" {
		return
	}
	go func() {
		ipcClient, err := launcheripc.NewClientFromEnv()
		if err != nil {
			log.Printf("[Updater] create Launcher health client failed: %v", err)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := ipcClient.SendServerHealthy(ctx, operationID, appVersion.Version); err != nil {
			log.Printf("[Updater] report server healthy failed: %v", err)
			return
		}
		log.Printf("[Updater] Launcher update %s marked server healthy", operationID)
	}()
}

func (a *App) GetWindowTitle() string {
	if appVersion.BuildNumber != "0" && appVersion.BuildNumber != "" {
		return fmt.Sprintf("VerdantFlare Signal %s (Build %s @ %s)", appVersion.Version, appVersion.BuildNumber, formatWindowBuildTime(appVersion.BuildTime))
	}
	return fmt.Sprintf("VerdantFlare Signal %s", appVersion.Version)
}

func formatWindowBuildTime(value string) string {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return value
	}
	return parsed.Format("2006-01-02T15:04:05")
}

type SavedCredentials struct {
	ServerAddress string `json:"server_address"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	RememberMe    bool   `json:"remember_me"`
	HasToken      bool   `json:"has_token"`
}

func (a *App) CheckSavedCredentials() *SavedCredentials {
	log.Printf("[App] CheckSavedCredentials: HasToken=%v, DeviceToken=%s",
		config.GlobalConfig.HasValidToken(),
		maskToken(config.GlobalConfig.DeviceToken))

	serverAddr := config.GlobalConfig.ServerAddress

	if config.GlobalConfig.ClientID == "" {
		return &SavedCredentials{
			ServerAddress: serverAddr,
			ClientID:      "",
			ClientSecret:  "",
			RememberMe:    true,
			HasToken:      false,
		}
	}

	hasToken := config.GlobalConfig.HasValidToken()
	log.Printf("[App] Token status: HasToken=%v, ClientID=%s", hasToken, config.GlobalConfig.ClientID)

	return &SavedCredentials{
		ServerAddress: serverAddr,
		ClientID:      config.GlobalConfig.ClientID,
		ClientSecret:  "",
		RememberMe:    true,
		HasToken:      hasToken,
	}
}

// maskToken 隐藏 token 中间部分，用于日志
func maskToken(token string) string {
	if token == "" {
		return "<empty>"
	}
	if len(token) <= 10 {
		return "***"
	}
	return token[:5] + "***" + token[len(token)-5:]
}

func (a *App) ClearCredentials() error {
	config.GlobalConfig.ClearToken()
	config.GlobalConfig.ClientID = ""
	config.GlobalConfig.ServerAddress = ""
	return config.GlobalConfig.Save()
}

func (a *App) GetLogs() []string {
	return GetRecentLogs(1000)
}

// SetLogLevel 设置日志级别
func (a *App) SetLogLevel(level string) {
	SetLogLevel(level)
	log.Printf("[INFO] Log level changed to: %s", level)
}

// GetLogLevel 获取当前日志级别
func (a *App) GetLogLevel() string {
	return GetLogLevel()
}

func (a *App) HideToTray() {
	log.Printf("[App] HideToTray called")
	if a.mainWindow != nil {
		a.mainWindow.Hide()
	}
}

// TunnelStatus 隧道状态信息
type TunnelStatus struct {
	Connected bool   `json:"connected"`
	IP        string `json:"ip"`
	Hostname  string `json:"hostname"`
	Error     string `json:"error"`
}

// GRPCStatus gRPC 连接状态
type GRPCStatus struct {
	Connected     bool   `json:"connected"`
	ServerAddress string `json:"server_address"`
	Error         string `json:"error"`
}

// GetGRPCStatus 获取 gRPC 连接状态
func (a *App) GetGRPCStatus() *GRPCStatus {
	status := &GRPCStatus{
		Connected:     false,
		ServerAddress: config.GlobalConfig.ServerAddress,
	}

	if a.desktopClient == nil {
		status.Error = "未连接"
		return status
	}

	// 检查认证状态和 gRPC 连接状态
	if !a.desktopClient.IsAuthenticated() {
		status.Error = "未认证"
		return status
	}

	if !a.desktopClient.IsGRPCConnected() {
		status.Error = "gRPC 连接断开"
		return status
	}

	status.Connected = true
	return status
}

// GetTunnelStatus 获取隧道连接状态
func (a *App) GetTunnelStatus() *TunnelStatus {
	status := &TunnelStatus{
		Connected: false,
		IP:        "",
	}

	if a.tsManager == nil {
		status.Error = "隧道未初始化"
		return status
	}

	status.Connected = a.tsManager.IsConnected()
	if status.Connected {
		status.IP = a.tsManager.GetIP()
		if a.authResult != nil {
			status.Hostname = fmt.Sprintf("desktop-%d", a.authResult.DesktopID)
		}
	} else {
		status.Error = "隧道未连接"
	}

	return status
}

// ProxyStatusInfo 代理连接状态信息
type ProxyStatusInfo struct {
	Domain     string `json:"domain"`      // 域名
	VIP        string `json:"vip"`         // 本地 VIP 地址
	Port       int    `json:"port"`        // 监听端口
	RemoteAddr string `json:"remote_addr"` // 远程地址
	Type       string `json:"type"`        // 类型：tcp / svc
	TLS        bool   `json:"tls"`         // 是否 TLS
}

// GetProxyStatus 获取所有本地代理连接状态
func (a *App) GetProxyStatus() []*ProxyStatusInfo {
	var result []*ProxyStatusInfo

	// TCP 代理状态
	if a.proxyManager != nil {
		for _, t := range a.proxyManager.GetStatus() {
			result = append(result, &ProxyStatusInfo{
				Domain:     t.Domain,
				VIP:        t.VIP,
				Port:       t.Port,
				RemoteAddr: t.RemoteAddr,
				Type:       "tcp",
				TLS:        t.TLS,
			})
		}
	}

	// SVCProxy 代理状态
	if a.svcProxyMgr != nil {
		for _, t := range a.svcProxyMgr.GetStatus() {
			result = append(result, &ProxyStatusInfo{
				Domain:     t.Domain,
				VIP:        t.VIP,
				Port:       t.Port,
				RemoteAddr: fmt.Sprintf("%s:%d", t.AgentIP, t.GRPCPort),
				Type:       "svc",
			})
		}
	}

	return result
}

// ReconnectTunnel 重新连接隧道
func (a *App) ReconnectTunnel() error {
	log.Printf("[App] ReconnectTunnel called")

	if a.desktopClient == nil {
		return fmt.Errorf("未登录")
	}

	// 先断开现有连接
	if a.tsManager != nil {
		a.tsManager.Disconnect()
		a.tsManager = nil
	}

	// 重新认证以获取新的 authKey
	log.Printf("[App] Re-authenticating to get new authKey...")
	var authResult *client.AuthResult
	var err error

	if config.GlobalConfig.HasValidToken() {
		// 使用保存的凭证重新认证
		parts := strings.Split(config.GlobalConfig.DeviceToken, ":")
		if len(parts) == 2 {
			var desktopID uint64
			fmt.Sscanf(parts[0], "%d", &desktopID)
			secret := parts[1]
			authResult, err = a.desktopClient.Authenticate(desktopID, secret)
		} else {
			err = fmt.Errorf("invalid device token format")
		}
	} else {
		return fmt.Errorf("无有效凭证，请重新登录")
	}

	if err != nil {
		return fmt.Errorf("重新认证失败: %w", err)
	}

	// 更新 authResult
	a.authResult = authResult

	// 重新初始化隧道
	if err := a.initializeTailscale(); err != nil {
		return fmt.Errorf("重连失败: %w", err)
	}

	log.Printf("[App] Tunnel reconnected, IP: %s", a.tsManager.GetIP())
	return nil
}

func (a *App) ShowFromTray() {
	log.Printf("[App] ShowFromTray called")
	if a.mainWindow != nil {
		a.mainWindow.Show()
		a.mainWindow.Focus()
	}
}

func (a *App) QuitApp() {
	log.Printf("[App] QuitApp called")
	a.shutdown()
	if a.mainApp != nil {
		a.mainApp.Quit()
	}
}

// ToggleFavorite 切换服务收藏状态
func (a *App) ToggleFavorite(serviceID string) (bool, error) {
	log.Printf("[App] ToggleFavorite: serviceID=%s", serviceID)

	if a.desktopClient == nil {
		return false, fmt.Errorf("未登录")
	}

	isFavorite, err := a.desktopClient.ToggleFavorite(serviceID)
	if err != nil {
		return false, err
	}

	log.Printf("[App] Service %s favorite status: %v", serviceID, isFavorite)
	return isFavorite, nil
}

// HostInfo 主机信息
type HostInfo struct {
	HostID   string   `json:"host_id"`
	HostName string   `json:"host_name"`
	TunnelIP string   `json:"tunnel_ip"`
	SSHUsers []string `json:"ssh_users"`
	Status   string   `json:"status"`
	LastSeen string   `json:"last_seen"`
}

// GetHosts 获取已授权主机列表
func (a *App) GetHosts() ([]*HostInfo, error) {
	log.Printf("[App] GetHosts called")

	if a.desktopClient == nil {
		return nil, fmt.Errorf("未登录")
	}

	clientHosts, err := a.desktopClient.GetAuthorizedHosts()
	if err != nil {
		return nil, err
	}

	// 转换为 app.HostInfo 类型
	hosts := make([]*HostInfo, 0, len(clientHosts))
	for _, h := range clientHosts {
		hosts = append(hosts, &HostInfo{
			HostID:   h.HostID,
			HostName: h.HostName,
			TunnelIP: h.TunnelIP,
			SSHUsers: h.SSHUsers,
			Status:   h.Status,
			LastSeen: h.LastSeen,
		})
	}

	log.Printf("[App] Returning %d hosts", len(hosts))
	return hosts, nil
}

// GetHostServices 获取指定主机的服务列表
func (a *App) GetHostServices(hostID string) ([]*ServiceInfo, error) {
	log.Printf("[App] GetHostServices: hostID=%s", hostID)

	if a.desktopClient == nil {
		return nil, fmt.Errorf("未登录")
	}

	services, err := a.desktopClient.GetHostServices(hostID)
	if err != nil {
		return nil, err
	}

	// 获取收藏列表
	favoriteIDs, err := a.desktopClient.GetFavoriteServices()
	if err != nil {
		log.Printf("[App] Failed to get favorite services: %v", err)
		favoriteIDs = []string{}
	}
	favoriteMap := make(map[string]bool)
	for _, id := range favoriteIDs {
		favoriteMap[id] = true
	}

	// 转换为前端格式
	result := make([]*ServiceInfo, 0, len(services))
	for i, svc := range services {
		// 解析 listen_addr（格式：IP:端口）
		var agentIP string
		var listenPort int
		if svc.ListenAddr != "" {
			parts := strings.Split(svc.ListenAddr, ":")
			if len(parts) == 2 {
				agentIP = parts[0]
				fmt.Sscanf(parts[1], "%d", &listenPort)
			}
		}

		serviceID := svc.Id
		isFavorite := favoriteMap[serviceID]

		result = append(result, &ServiceInfo{
			InstanceID:       uint(i + 1),
			InstanceName:     svc.Name,
			AgentName:        svc.AgentName,
			Description:      "",
			ServicePort:      0,
			ServiceIP:        "",
			Status:           "online", // 主机在线则服务在线
			IsFavorite:       isFavorite,
			AgentTailscaleIP: agentIP,
			ListenPort:       listenPort,
			TargetAddr:       svc.TargetAddr,
			ServiceID:        serviceID,
		})
	}

	log.Printf("[App] Returning %d services for host %s", len(result), hostID)
	return result, nil
}

// GetDevices 获取设备列表
func (a *App) GetDevices() ([]*DeviceInfo, error) {
	log.Printf("[App] GetDevices called")

	if a.desktopClient == nil {
		return nil, fmt.Errorf("未登录")
	}

	devices, err := a.desktopClient.GetMyDevices()
	if err != nil {
		return nil, err
	}

	// 转换为前端格式
	result := make([]*DeviceInfo, 0, len(devices))
	for _, d := range devices {
		if converted := clientDeviceToAppDevice(d); converted != nil {
			result = append(result, converted)
		}
	}

	return result, nil
}

// OfflineDevice 让设备下线
func (a *App) OfflineDevice(deviceToken string) error {
	log.Printf("[App] OfflineDevice: deviceToken=%s", deviceToken)

	if a.desktopClient == nil {
		return fmt.Errorf("未登录")
	}

	return a.desktopClient.OfflineDevice(deviceToken)
}

// DeleteDevice 删除设备
func (a *App) DeleteDevice(deviceToken string) error {
	log.Printf("[App] DeleteDevice: deviceToken=%s", deviceToken)

	if a.desktopClient == nil {
		return fmt.Errorf("未登录")
	}

	return a.desktopClient.DeleteDevice(deviceToken)
}

// GetResources 获取可访问的资源列表（SSH / K8S API / K8S Service）
func (a *App) GetResources() ([]*client.ResourceInfo, error) {
	log.Printf("[App] GetResources called")
	a.tenantOperationMutex.Lock()
	defer a.tenantOperationMutex.Unlock()

	if a.desktopClient == nil {
		return nil, fmt.Errorf("未登录")
	}

	a.tenantMutex.Lock()
	tenantID := a.activeTenantID
	a.tenantMutex.Unlock()
	resources, err := a.desktopClient.GetResourcesForTenant(tenantID)
	if err != nil {
		log.Printf("[App] GetResources failed: tenant_id=%q err=%v", tenantID, err)
		return nil, err
	}
	if tenantID == "" {
		// 未选择 Tenant 时只用于发现可选作用域，不建立任何本地路由。
		return resources, nil
	}
	if err := a.applyTenantResources(tenantID, resources); err != nil {
		return nil, err
	}
	a.tenantMutex.Lock()
	a.tenantResources = resources
	a.tenantMutex.Unlock()

	log.Printf("[App] 获取到 %d 个资源", len(resources))
	return resources, nil
}

// SetContainerServiceLocalPort changes only this device's listener port. The
// Kubernetes Service target port remains resource.Port.
func (a *App) SetContainerServiceLocalPort(resourceID string, localPort int) ([]*client.ResourceInfo, error) {
	a.tenantOperationMutex.Lock()
	defer a.tenantOperationMutex.Unlock()

	if a.desktopClient == nil {
		return nil, fmt.Errorf("未登录")
	}
	if localPort < 1 || localPort > 65535 {
		return nil, fmt.Errorf("本地端口必须在 1-65535 之间")
	}
	resourceID = strings.TrimSpace(resourceID)
	if resourceID == "" {
		return nil, fmt.Errorf("资源 ID 不能为空")
	}

	a.tenantMutex.Lock()
	tenantID := a.activeTenantID
	a.tenantMutex.Unlock()
	if tenantID == "" {
		return nil, fmt.Errorf("请先选择 Tenant")
	}
	a.tenantMutex.Lock()
	resources := a.tenantResources
	a.tenantMutex.Unlock()
	var selected *client.ResourceInfo
	for _, resource := range resources {
		if resource != nil && resource.Type == "container_service" && resource.ResourceID == resourceID && resource.TenantID == tenantID {
			selected = resource
			break
		}
	}
	if selected == nil {
		return nil, fmt.Errorf("请先手动获取当前 Tenant 的资源")
	}

	key := containerServicePortPreferenceKey(tenantID, resourceID)
	a.portPreferenceMutex.Lock()
	if config.GlobalConfig.PortPreferences == nil {
		config.GlobalConfig.PortPreferences = make(map[string]int)
	}
	previousPort, hadPreviousPort := config.GlobalConfig.PortPreferences[key]
	config.GlobalConfig.PortPreferences[key] = localPort
	a.portPreferenceMutex.Unlock()

	rollback := func() {
		a.portPreferenceMutex.Lock()
		if hadPreviousPort {
			config.GlobalConfig.PortPreferences[key] = previousPort
		} else {
			delete(config.GlobalConfig.PortPreferences, key)
		}
		a.portPreferenceMutex.Unlock()
		if rollbackErr := a.syncContainerServiceRoutes(resources); rollbackErr != nil {
			log.Printf("[App] 恢复 ContainerService 本地端口失败: %v", rollbackErr)
		}
	}

	if syncErr := a.syncContainerServiceRoutes(resources); selected.LocalError != "" {
		message := selected.LocalError
		rollback()
		return nil, fmt.Errorf("%s", message)
	} else if syncErr != nil {
		log.Printf("[App] 更换本地端口时其他 ContainerService 仍有异常: %v", syncErr)
	}

	a.portPreferenceMutex.RLock()
	err := config.GlobalConfig.Save()
	a.portPreferenceMutex.RUnlock()
	if err != nil {
		rollback()
		return nil, fmt.Errorf("保存本地端口配置失败: %w", err)
	}
	return resources, nil
}

type ResourceTenantInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// GetResourceTenants returns only Tenant identities represented by the
// caller's currently authorized v2 resources. It never installs routes.
func (a *App) GetResourceTenants() ([]ResourceTenantInfo, error) {
	if a.desktopClient == nil {
		return nil, fmt.Errorf("未登录")
	}
	tenants, err := a.desktopClient.ListResourceTenants()
	if err != nil {
		return nil, err
	}
	result := make([]ResourceTenantInfo, 0, len(tenants))
	for _, tenant := range tenants {
		result = append(result, ResourceTenantInfo{ID: tenant.ID, Name: tenant.Name})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Name == result[j].Name {
			return result[i].ID < result[j].ID
		}
		return result[i].Name < result[j].Name
	})
	return result, nil
}

// SwitchResourceTenant changes only the local scope. Resource fetching is an
// explicit administrator action performed later through GetResources.
func (a *App) SwitchResourceTenant(tenantID string) ([]*client.ResourceInfo, error) {
	a.tenantOperationMutex.Lock()
	defer a.tenantOperationMutex.Unlock()
	if a.desktopClient == nil {
		return nil, fmt.Errorf("未登录")
	}
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, fmt.Errorf("Tenant ID 不能为空")
	}
	if err := a.syncContainerSSHRoutes(nil); err != nil {
		return nil, fmt.Errorf("撤销旧 Tenant ContainerSSH 路由: %w", err)
	}
	if err := a.syncContainerServiceRoutes(nil); err != nil {
		return nil, fmt.Errorf("撤销旧 Tenant ContainerService 路由: %w", err)
	}
	a.desktopClient.ClearResourceCaches()
	a.tenantMutex.Lock()
	a.activeTenantID = tenantID
	a.allowedTenantDomains = make(map[string]struct{})
	a.tenantResources = nil
	a.tenantMutex.Unlock()
	return []*client.ResourceInfo{}, nil
}

func tenantResourceDomains(resources []*client.ResourceInfo) map[string]struct{} {
	allowed := make(map[string]struct{})
	for _, resource := range resources {
		if resource != nil {
			if domain := normalizeDomain(resource.Domain); domain != "" {
				allowed[domain] = struct{}{}
			}
		}
	}
	return allowed
}

func normalizeDomain(domain string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
}

func accountDomainNames(domains []*client.DomainInfo) map[string]struct{} {
	allowed := make(map[string]struct{})
	for _, domain := range domains {
		if domain == nil || (domain.Type != "ssh" && domain.Type != "k8sapi") {
			continue
		}
		if name := normalizeDomain(domain.Domain); name != "" {
			allowed[name] = struct{}{}
		}
	}
	return allowed
}

func (a *App) applyTenantResources(tenantID string, resources []*client.ResourceInfo) error {
	for _, resource := range resources {
		if resource != nil && resource.TenantID != tenantID {
			return fmt.Errorf("拒绝跨 Tenant 资源: expected=%s actual=%s", tenantID, resource.TenantID)
		}
	}
	a.tenantMutex.Lock()
	if a.activeTenantID != tenantID {
		a.tenantMutex.Unlock()
		return fmt.Errorf("Tenant 已切换")
	}
	a.allowedTenantDomains = tenantResourceDomains(resources)
	a.tenantMutex.Unlock()
	if err := a.syncContainerSSHRoutes(resources); err != nil {
		return fmt.Errorf("同步 ContainerSSH 路由: %w", err)
	}
	if err := a.syncContainerServiceRoutes(resources); err != nil {
		// 单条 ContainerService 本地监听失败时保留其他可用路由，并通过
		// ResourceInfo.LocalError 交给前端提示用户手动处理。
		log.Printf("[App] ContainerService 部分路由同步失败: %v", err)
	}
	return nil
}

// KubeconfigResult kubeconfig 生成结果
type KubeconfigResult struct {
	Path     string   `json:"path"`     // kubeconfig 文件路径
	Clusters []string `json:"clusters"` // 已配置的集群名称列表
	Count    int      `json:"count"`    // 集群数量
}

// GenerateKubeconfig 保留旧接口，并使用新的安全合并逻辑安装到本机。
func (a *App) GenerateKubeconfig() (*KubeconfigResult, error) {
	domains, err := a.GetDomainList()
	if err != nil {
		return nil, err
	}
	clusterNames := make([]string, 0)
	selectedDomain := ""
	for _, domain := range domains {
		if domain != nil && domain.Type == "k8sapi" && strings.EqualFold(strings.TrimSpace(domain.Status), "online") {
			clusterNames = append(clusterNames, kubeconfigClusterName(domain))
			if selectedDomain == "" {
				selectedDomain = domain.Domain
			}
		}
	}
	if selectedDomain == "" {
		return &KubeconfigResult{Count: 0}, nil
	}
	installed, err := a.InstallKubeconfig(&KubeconfigInstallRequest{Domain: selectedDomain, TargetIDs: []string{"local"}})
	if err != nil {
		return nil, err
	}
	if len(installed.Targets) == 0 || !installed.Targets[0].Success {
		message := "安装 kubeconfig 失败"
		if len(installed.Targets) > 0 && installed.Targets[0].Error != "" {
			message = installed.Targets[0].Error
		}
		return nil, errors.New(message)
	}
	return &KubeconfigResult{Path: installed.Targets[0].Path, Clusters: clusterNames, Count: len(clusterNames)}, nil
}

// CheckVersion 检查版本更新
func (a *App) CheckVersion() (*VersionCheckResult, error) {
	log.Printf("[App] CheckVersion called")
	// TODO: 实现版本检查功能
	return &VersionCheckResult{
		HasUpdate:      false,
		LatestVersion:  appVersion.Version,
		CurrentVersion: appVersion.Version,
		UpdateURL:      "",
	}, nil
}

// DeviceInfo 设备信息
type DeviceInfo struct {
	DeviceToken        string `json:"device_token"`
	DeviceName         string `json:"device_name"`
	OS                 string `json:"os"`
	Arch               string `json:"arch"`
	Hostname           string `json:"hostname"`
	Status             string `json:"status"`
	LastUsedAt         string `json:"last_used_at"`
	CreatedAt          string `json:"created_at"`
	IsCurrent          bool   `json:"is_current"`
	IP                 string `json:"ip"`
	NodeID             uint64 `json:"node_id"`
	RDPMode            string `json:"rdp_mode"`
	RDPAllowShare      bool   `json:"rdp_allow_share"`
	RDPAdminDisabled   bool   `json:"rdp_admin_disabled"`
	RDPLocalReady      bool   `json:"rdp_local_ready"`
	RDPLocalPort       int    `json:"rdp_local_port"`
	RDPTunnelExposed   bool   `json:"rdp_tunnel_exposed"`
	RDPConnectable     bool   `json:"rdp_connectable"`
	OwnerUsername      string `json:"owner_username"`
	IsShared           bool   `json:"is_shared"`
	GrantExpiresAtUnix int64  `json:"grant_expires_at_unix"`
	HostDomainLabel    string `json:"host_domain_label"`
	DeviceDomain       string `json:"device_domain"`
	OwnerDomainLabel   string `json:"owner_domain_label"`
}

// VersionCheckResult 版本检查结果
type VersionCheckResult struct {
	HasUpdate      bool   `json:"has_update"`
	LatestVersion  string `json:"latest_version"`
	CurrentVersion string `json:"current_version"`
	UpdateURL      string `json:"update_url"`
	ReleaseNotes   string `json:"release_notes"`
}

var (
	logBuffer   []string
	logMutex    sync.Mutex
	maxLogLines = 5000
	logLevel    = "INFO" // 默认日志级别：DEBUG, INFO, WARN, ERROR
)

// SetLogLevel 设置日志级别
func SetLogLevel(level string) {
	logMutex.Lock()
	defer logMutex.Unlock()
	logLevel = strings.ToUpper(level)
}

// GetLogLevel 获取当前日志级别
func GetLogLevel() string {
	logMutex.Lock()
	defer logMutex.Unlock()
	return logLevel
}

// shouldLog 判断是否应该输出日志
func shouldLog(level string) bool {
	levels := map[string]int{
		"DEBUG": 0,
		"INFO":  1,
		"WARN":  2,
		"ERROR": 3,
	}

	currentLevel := levels[logLevel]
	msgLevel := levels[strings.ToUpper(level)]

	return msgLevel >= currentLevel
}

func LogToBuffer(message string) {
	logMutex.Lock()
	defer logMutex.Unlock()

	timestamp := time.Now().Format("2006-01-02 15:04:05")
	logLine := fmt.Sprintf("[%s] %s", timestamp, message)

	logBuffer = append(logBuffer, logLine)
	if len(logBuffer) > maxLogLines {
		logBuffer = logBuffer[len(logBuffer)-maxLogLines:]
	}

	log.Println(message)
}

func GetRecentLogs(n int) []string {
	logMutex.Lock()
	defer logMutex.Unlock()

	if n > len(logBuffer) {
		n = len(logBuffer)
	}

	if n == 0 {
		return []string{}
	}

	return logBuffer[len(logBuffer)-n:]
}

type logWriter struct{}

func (w *logWriter) Write(p []byte) (n int, err error) {
	diagnostics.Record("desktop", string(p))
	logMutex.Lock()
	defer logMutex.Unlock()

	message := strings.TrimSuffix(string(p), "\n")

	// 提取日志级别（如果有）并移除已有的级别标记
	level := "INFO"
	cleanMessage := message
	if strings.Contains(message, "[DEBUG]") {
		level = "DEBUG"
		cleanMessage = strings.Replace(cleanMessage, "[DEBUG] ", "", 1)
		cleanMessage = strings.Replace(cleanMessage, "[DEBUG]", "", 1)
	} else if strings.Contains(message, "[WARN]") {
		level = "WARN"
		cleanMessage = strings.Replace(cleanMessage, "[WARN] ", "", 1)
		cleanMessage = strings.Replace(cleanMessage, "[WARN]", "", 1)
	} else if strings.Contains(message, "[ERROR]") {
		level = "ERROR"
		cleanMessage = strings.Replace(cleanMessage, "[ERROR] ", "", 1)
		cleanMessage = strings.Replace(cleanMessage, "[ERROR]", "", 1)
	} else if strings.Contains(message, "[INFO]") {
		level = "INFO"
		cleanMessage = strings.Replace(cleanMessage, "[INFO] ", "", 1)
		cleanMessage = strings.Replace(cleanMessage, "[INFO]", "", 1)
	}

	// 清理消息前后空格
	cleanMessage = strings.TrimSpace(cleanMessage)

	// 检查是否应该输出
	if !shouldLog(level) {
		return len(p), nil
	}

	timestamp := time.Now().Format("2006-01-02 15:04:05")
	logLine := fmt.Sprintf("[%s] [%s] %s", timestamp, level, cleanMessage)

	logBuffer = append(logBuffer, logLine)
	if len(logBuffer) > maxLogLines {
		logBuffer = logBuffer[len(logBuffer)-maxLogLines:]
	}

	fmt.Println(logLine)
	return len(p), nil
}

// CreateLoginSessionResult 创建登录会话结果（暴露给前端）
type CreateLoginSessionResult struct {
	SessionID string `json:"session_id"`
	LoginURL  string `json:"login_url"`
}

// CreateLoginSession 通过 gRPC 创建登录会话
// 返回 session_id 和 login_url（相对路径），前端拼接 server 地址后打开 WebView
func (a *App) CreateLoginSession(serverAddr, usernameHint string) (*CreateLoginSessionResult, error) {
	log.Printf("[App] CreateLoginSession: serverAddr=%s, usernameHint=%s", serverAddr, usernameHint)

	// 创建临时 gRPC 客户端
	tempClient := client.NewDesktopClient(serverAddr)
	if err := tempClient.Start(); err != nil {
		return nil, fmt.Errorf("连接服务器失败: %w", err)
	}
	defer tempClient.Stop()

	// 调用 gRPC CreateLoginSession
	result, err := tempClient.CreateLoginSession(usernameHint)
	if err != nil {
		return nil, fmt.Errorf("创建登录会话失败: %w", err)
	}

	log.Printf("[App] CreateLoginSession 成功: sessionID=%s, loginURL=%s", result.SessionID, result.LoginURL)

	return &CreateLoginSessionResult{
		SessionID: result.SessionID,
		LoginURL:  result.LoginURL,
	}, nil
}

// OpenBrowser 打开浏览器
func (a *App) OpenBrowser(url string) error {
	log.Printf("[App] OpenBrowser: %s", url)
	return openBrowser(url)
}

// OpenLoginWindow 在系统默认浏览器中打开登录授权链接（兼容保留方法签名）
func (a *App) OpenLoginWindow(loginURL string) error {
	log.Printf("[App] OpenLoginWindow -> default browser: %s", loginURL)
	return openBrowser(loginURL)
}

// CloseLoginWindow 取消正在等待的浏览器登录流并关闭遗留窗口
func (a *App) CloseLoginWindow() error {
	log.Printf("[App] CloseLoginWindow / cancel pending login wait")

	a.loginMutex.Lock()
	win := a.loginWindow
	a.loginWindow = nil
	pending := a.pendingLoginClient
	a.pendingLoginClient = nil
	if pending != nil {
		a.loginWaitCancelled = true
	}
	a.loginMutex.Unlock()

	if win != nil {
		win.Close()
	}
	if pending != nil {
		pending.Stop()
	}

	return nil
}

func (a *App) focusMainWindow() {
	if a.mainWindow != nil {
		a.mainWindow.Show()
		a.mainWindow.Focus()
	}
}

// ConnectService 快速连接服务
func (a *App) ConnectService(serviceID string) (string, error) {
	log.Printf("[App] ConnectService: serviceID=%s", serviceID)

	if a.desktopClient == nil {
		return "", fmt.Errorf("未登录")
	}

	// 获取服务列表，找到对应的服务
	services, err := a.GetServices()
	if err != nil {
		return "", err
	}

	var targetService *ServiceInfo
	for _, svc := range services {
		if svc.ServiceID == serviceID {
			targetService = svc
			break
		}
	}

	if targetService == nil {
		return "", fmt.Errorf("服务不存在")
	}

	// 检查服务是否在线
	if targetService.Status != "online" {
		return "", fmt.Errorf("服务离线")
	}

	// 构建连接地址
	address := fmt.Sprintf("%s:%d", targetService.AgentTailscaleIP, targetService.ListenPort)

	// 根据服务名称判断服务类型，生成连接命令
	serviceName := strings.ToLower(targetService.InstanceName)
	var command string

	if strings.Contains(serviceName, "ssh") {
		// SSH 服务
		command = fmt.Sprintf("ssh root@%s -p %d", targetService.AgentTailscaleIP, targetService.ListenPort)
	} else if strings.Contains(serviceName, "mysql") {
		// MySQL 服务
		command = fmt.Sprintf("mysql -h %s -P %d -u root -p", targetService.AgentTailscaleIP, targetService.ListenPort)
	} else if strings.Contains(serviceName, "redis") {
		// Redis 服务
		command = fmt.Sprintf("redis-cli -h %s -p %d", targetService.AgentTailscaleIP, targetService.ListenPort)
	} else if strings.Contains(serviceName, "postgres") || strings.Contains(serviceName, "pg") {
		// PostgreSQL 服务
		command = fmt.Sprintf("psql -h %s -p %d -U postgres", targetService.AgentTailscaleIP, targetService.ListenPort)
	} else if strings.Contains(serviceName, "mongo") {
		// MongoDB 服务
		command = fmt.Sprintf("mongo --host %s --port %d", targetService.AgentTailscaleIP, targetService.ListenPort)
	} else if strings.Contains(serviceName, "http") || strings.Contains(serviceName, "web") ||
		strings.Contains(serviceName, "grafana") || strings.Contains(serviceName, "kibana") {
		// HTTP/HTTPS 服务
		command = fmt.Sprintf("http://%s", address)
	} else {
		// 其他服务，返回地址
		command = address
	}

	log.Printf("[App] Generated connection command: %s", command)
	return command, nil
}

// WaitForLoginResultGRPC 通过 gRPC 双向流等待登录结果
// 此方法建立 gRPC 连接，等待 Server 推送登录结果
// 返回登录成功的凭证信息
type LoginResultGRPC struct {
	Success     bool
	Message     string
	IsDisabled  bool // 用户已禁用/待审批
	DesktopID   uint64
	DeviceToken string
	AuthKey     string
	ServerURL   string
	Username    string
}

func (a *App) WaitForLoginResultGRPC(serverAddr, sessionID, deviceFingerprint string) (*LoginResultGRPC, error) {
	log.Printf("[App] WaitForLoginResultGRPC: serverAddr=%s, sessionID=%s", serverAddr, sessionID)

	// 若上一次仍有未结束的等待连接，先安全释放
	a.loginMutex.Lock()
	stalePending := a.pendingLoginClient
	a.pendingLoginClient = nil
	a.loginWaitCancelled = false
	a.loginMutex.Unlock()
	if stalePending != nil {
		stalePending.Stop()
	}

	// 创建 Desktop 客户端（用于 gRPC 连接）
	desktopClient := client.NewDesktopClient(serverAddr)
	if err := desktopClient.Start(); err != nil {
		return nil, fmt.Errorf("failed to start desktop client: %w", err)
	}
	// 注意：不要在这里 defer Stop()，因为我们需要保留这个客户端用于后续的 API 调用

	a.loginMutex.Lock()
	a.pendingLoginClient = desktopClient
	a.loginWaitCancelled = false
	a.loginMutex.Unlock()

	// 调用 gRPC 方法 WaitForLoginResult
	// 这是一个双向流，我们发送 sessionID，Server 推送登录结果
	result, err := desktopClient.WaitForLoginResult(sessionID, deviceFingerprint)

	a.loginMutex.Lock()
	wasCancelled := a.loginWaitCancelled
	if a.pendingLoginClient == desktopClient {
		a.pendingLoginClient = nil
		a.loginWaitCancelled = false
	}
	a.loginMutex.Unlock()

	if err != nil {
		log.Printf("[App] WaitForLoginResult ended: err=%v, cancelled=%v", err, wasCancelled)
		desktopClient.Stop()
		if wasCancelled {
			return &LoginResultGRPC{
				Success: false,
				Message: "已取消登录等待",
			}, nil
		}
		return nil, fmt.Errorf("wait for login result failed: %w", err)
	}

	if !result.Success {
		log.Printf("[App] Login failed: %s (isDisabled=%v)", result.Message, result.IsDisabled)
		desktopClient.Stop()

		if result.IsDisabled {
			return &LoginResultGRPC{
				Success:    false,
				IsDisabled: true,
				Message:    result.Message,
			}, nil
		}

		return &LoginResultGRPC{
			Success: false,
			Message: result.Message,
		}, nil
	}

	log.Printf("[App] Login successful: desktopID=%d, username=%s", result.DesktopID, result.Username)

	// 清理可能残留的弹窗并前置唤醒主窗口
	_ = a.CloseLoginWindow()
	a.focusMainWindow()

	// 保存 Desktop 客户端（重要：用于后续的 API 调用）
	if a.desktopClient != nil || a.tsManager != nil {
		a.teardownLocalSession()
	}
	a.desktopClient = desktopClient
	a.initRDPRuntimeForClient(a.desktopClient)

	// 使用新获得的凭证在客户端上进行认证
	authResult, err := desktopClient.Authenticate(result.DesktopID, result.DeviceToken)
	if err != nil {
		log.Printf("[App] Failed to authenticate with new credentials: %v", err)
		a.stopRDPRuntime()
		desktopClient.Stop()
		a.desktopClient = nil
		return nil, fmt.Errorf("authentication failed: %w", err)
	}

	log.Printf("[App] Authentication successful with new credentials")

	// 设置重连回调
	a.desktopClient.SetReconnectCallback(func(reason client.ReconnectReason, message string) error {
		log.Printf("[App] Reconnect callback: reason=%v, message=%s", reason, message)

		// 用户禁用或凭证无效时，直接退出程序
		if reason == client.ReconnectReasonDisabled || reason == client.ReconnectReasonInvalidCred {
			log.Printf("[App] User disabled or invalid credentials, exiting application")
			os.Exit(0)
			return nil
		}

		return nil
	})

	// 设置认证结果（重要：这样后续的 API 调用才能识别已登录状态）
	a.authResult = authResult
	a.reportLauncherServerHealthy()

	// 保存凭证
	config.GlobalConfig.ServerAddress = serverAddr
	config.GlobalConfig.ClientID = result.Username
	config.GlobalConfig.DeviceToken = fmt.Sprintf("%d:%s", result.DesktopID, result.DeviceToken)
	if err := config.GlobalConfig.Save(); err != nil {
		log.Printf("[App] Failed to save config: %v", err)
	}

	// 登录成功后自动初始化隧道
	log.Printf("[App] Initializing tunnel after login...")
	if err := a.initializeTailscale(); err != nil {
		log.Printf("[App] Warning: Failed to initialize tunnel: %v", err)
		// 不返回错误，允许用户继续使用，后续可以重试
	} else {
		log.Printf("[App] Tunnel initialized successfully, IP: %s", a.tsManager.GetIP())
	}

	return &LoginResultGRPC{
		Success:     true,
		Message:     result.Message,
		DesktopID:   result.DesktopID,
		DeviceToken: result.DeviceToken,
		AuthKey:     result.AuthKey,
		ServerURL:   result.ServerURL,
		Username:    result.Username,
	}, nil
}

// DomainItem 域名项（用于前端）
type DomainItem struct {
	Domain      string   `json:"domain"`
	Type        string   `json:"type"`
	Status      string   `json:"status"`
	SSHUsers    []string `json:"ssh_users"`
	Region      string   `json:"region"`
	DisplayName string   `json:"display_name,omitempty"`
	ResourceID  string   `json:"resource_id,omitempty"`
}

// GetDomainList 获取域名列表
func (a *App) GetDomainList() ([]*DomainItem, error) {
	log.Printf("[App] GetDomainList called")
	a.tenantOperationMutex.Lock()
	defer a.tenantOperationMutex.Unlock()

	if a.desktopClient == nil {
		return nil, fmt.Errorf("未登录")
	}

	domains, err := a.desktopClient.GetDomainList()
	if err != nil {
		return nil, err
	}

	// SSH 和 Kubernetes API 域名属于当前账号，而不是某个资源 Tenant。
	// 独立保存它们，避免切换或刷新 SVC/Pods 时将其从 DNS 允许列表移除。
	a.tenantMutex.Lock()
	a.allowedAccountDomains = accountDomainNames(domains)
	a.tenantMutex.Unlock()

	// 转换为前端格式，并收集已授权的 HTTPS 加速域名用于按需热同步
	result := make([]*DomainItem, 0, len(domains))
	httpsDomains := make([]string, 0)
	httpsListenIP := ""
	if a.httpsRouter != nil && a.httpsRouter.ListenIP() != "" && ensureHTTPSBrowserEntryReady() == nil {
		httpsListenIP = a.httpsRouter.ListenIP()
	}
	var peerLinks map[string]tailscale.PeerLinkInfo
	if a.tsManager != nil {
		peerLinks = a.tsManager.GetPeerLinkInfos()
	}
	for _, d := range domains {
		item := &DomainItem{
			Domain:   d.Domain,
			Type:     d.Type,
			Status:   d.Status,
			SSHUsers: d.SSHUsers,
			Region:   d.Region,
		}
		if d.Type == "https" {
			normDomain := normalizeDomain(d.Domain)
			if normDomain != "" {
				if idx := strings.IndexByte(normDomain, '.'); idx > 0 {
					item.DisplayName = normDomain[:idx]
				}
				item.ResourceID = httpsListenIP
				item.Region = "standby"
				if a.httpsRouter != nil && len(peerLinks) > 0 {
					if agentIP := a.httpsRouter.RouteRemoteHost(normDomain); agentIP != "" {
						if link, ok := peerLinks[agentIP]; ok {
							switch {
							case link.IsDirect:
								item.Region = "direct"
							case link.Active && link.Relay != "":
								item.Region = "relay:" + link.Relay
							}
						}
					}
				}
				httpsDomains = append(httpsDomains, normDomain)
			}
		}
		result = append(result, item)
	}

	if len(httpsDomains) > 0 && a.dnsServer != nil {
		sort.Strings(httpsDomains)
		a.dnsServer.SetAcceleratedDomains(httpsDomains)
		fingerprint := strings.Join(httpsDomains, ",")
		shouldSync := false
		a.tenantMutex.Lock()
		if fingerprint != a.lastSyncedHTTPSDomains {
			a.lastSyncedHTTPSDomains = fingerprint
			shouldSync = true
		}
		a.tenantMutex.Unlock()

		if shouldSync {
			domainsCopy := append([]string(nil), httpsDomains...)
			go func() {
				for _, domain := range domainsCopy {
					_, _ = a.resolveDomain(domain)
				}
				if !dns.IsAcceleratedDomainsConfigured(domainsCopy, a.dnsServer.ListenIP()) {
					if err := a.syncSystemDNSAndHosts(a.currentDomainSuffix(), allowAutomaticDNSElevation(), false, false); err != nil {
						log.Printf("[App] 热同步 HTTPS 加速域名系统 DNS 规则失败: %v", err)
					}
				}
			}()
		}
	}

	log.Printf("[App] Returning %d domains", len(result))
	return result, nil
}

func (a *App) syncContainerSSHRoutes(resources []*client.ResourceInfo) error {
	if a.containerRoutes == nil {
		return nil
	}
	return a.containerRoutes.Sync(resources)
}

func (a *App) syncContainerServiceRoutes(resources []*client.ResourceInfo) error {
	a.applyContainerServicePortPreferences(resources)
	if a.serviceRoutes == nil {
		return nil
	}
	return a.serviceRoutes.Sync(resources)
}

func (a *App) applyContainerServicePortPreferences(resources []*client.ResourceInfo) {
	a.portPreferenceMutex.RLock()
	defer a.portPreferenceMutex.RUnlock()
	for _, resource := range resources {
		if resource == nil || resource.Type != "container_service" {
			continue
		}
		resource.LocalPort = resource.Port
		if config.GlobalConfig == nil || config.GlobalConfig.PortPreferences == nil {
			continue
		}
		if port := config.GlobalConfig.PortPreferences[containerServicePortPreferenceKey(resource.TenantID, resource.ResourceID)]; port > 0 && port <= 65535 {
			resource.LocalPort = int32(port)
		}
	}
}

func containerServicePortPreferenceKey(tenantID, resourceID string) string {
	return tenantID + ":" + resourceID
}
