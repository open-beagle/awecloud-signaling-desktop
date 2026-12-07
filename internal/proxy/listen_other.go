//go:build !darwin

package proxy

const (
	localRouterListenPort = HTTPSListenPort
	localRouterFallbackIP = FallbackHTTPSListenIP
)
