//go:build darwin

package app

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/dns"
)

func macOSWebDNSStatus(a *App) *MacOSWebDNSStatus {
	status := &MacOSWebDNSStatus{Supported: true}
	if a.desktopClient == nil || !a.desktopClient.IsAuthenticated() {
		status.Reason = "登录后检测授权 Web 域名"
		return status
	}
	if a.dnsServer == nil {
		status.Reason = "本地 DNS 服务尚未启动"
		return status
	}
	domains := a.dnsServer.AcceleratedDomains()
	status.DomainCount = len(domains)
	if len(domains) == 0 {
		status.Reason = "授权 Web 域名尚未同步"
		return status
	}
	status.LocalDNSReady = dns.VerifySystemDNSResolution(a.currentDomainSuffix())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--dns").Output()
	if err != nil {
		status.Reason = "无法读取 macOS 系统 DNS 状态"
		return status
	}
	port := a.dnsServer.ListenPort()
	for _, domain := range domains {
		if dns.IsMacOSWebResolverConfigured(domain, port) && scutilHasExactWebResolver(output, domain, port) {
			status.ConfiguredDomains++
		}
	}
	status.Ready = status.LocalDNSReady && status.ConfiguredDomains == status.DomainCount
	switch {
	case !status.LocalDNSReady:
		status.Reason = "本地 DNS 服务未通过系统解析验证"
	case status.ConfiguredDomains != status.DomainCount:
		status.Reason = "部分 Web 域名未完成系统解析配置"
	}
	return status
}

func scutilHasExactWebResolver(output []byte, domain string, port int) bool {
	wantPort := strconv.Itoa(port)
	var active bool
	var seenDomain, seenServer, seenPort bool
	flush := func() bool { return active && seenDomain && seenServer && seenPort }
	for _, raw := range strings.Split(string(output), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "resolver #") {
			if flush() {
				return true
			}
			active = true
			seenDomain, seenServer, seenPort = false, false, false
			continue
		}
		if !active {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch key {
		case "domain":
			seenDomain = value == domain
		case "nameserver[0]":
			seenServer = value == "127.0.0.1"
		case "port":
			seenPort = value == wantPort
		}
	}
	return flush()
}
