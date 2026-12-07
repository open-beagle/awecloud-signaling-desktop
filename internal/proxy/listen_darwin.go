//go:build darwin

package proxy

const (
	// macOS 浏览器入口 443 由受控辅助服务持有，Desktop 只绑定非特权回环端口。
	localRouterListenPort = 18443
	localRouterFallbackIP = ""
)
