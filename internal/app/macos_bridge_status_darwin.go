//go:build darwin

package app

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/httpsbridge"
)

const macOSHTTPSBridgeLabel = "com.open-beagle.signal-https-bridge"

func macOSHTTPSBridgeStatus() *MacOSHTTPSBridgeStatus {
	status := &MacOSHTTPSBridgeStatus{Supported: true}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/bin/launchctl", "print", "system/"+macOSHTTPSBridgeLabel).Output()
	if err == nil {
		status.ServiceRegistered = registeredHTTPSBridge(output)
	}
	status.LocalBridgeReady = httpsbridge.Ready() == nil
	status.Ready = status.ServiceRegistered && status.LocalBridgeReady
	switch {
	case err != nil:
		status.Reason = "无法读取本机 HTTPS 辅助服务注册状态"
	case !status.ServiceRegistered:
		status.Reason = "本机 HTTPS 辅助服务配置与预期不符"
	case !status.LocalBridgeReady:
		status.Reason = "辅助服务已注册，本机桥接或 Desktop 路由尚未就绪"
	}
	return status
}

func registeredHTTPSBridge(output []byte) bool {
	required := map[string]bool{}
	for _, line := range []string{
		"system/" + macOSHTTPSBridgeLabel + " = {",
		"path = /Library/LaunchDaemons/" + macOSHTTPSBridgeLabel + ".plist",
		"program = /Library/PrivilegedHelperTools/" + macOSHTTPSBridgeLabel,
		"username = nobody",
		"node name = 127.0.0.1",
		"service name = 443",
	} {
		required[line] = false
	}
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if _, ok := required[line]; ok {
			required[line] = true
		}
	}
	for _, seen := range required {
		if !seen {
			return false
		}
	}
	return true
}
