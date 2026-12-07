//go:build darwin

package app

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/privilege"
)

const installedDesktopExecutable = "/Applications/Signal Desktop.app/Contents/MacOS/awecloud-signaling-desktop"
const installedBridgeRepairScript = "/Applications/Signal Desktop.app/Contents/Resources/https-bridge/repair-https-bridge.sh"

func repairMacOSHTTPSBridge() error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("无法确认当前客户端安装位置: %w", err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil || filepath.Clean(executable) != installedDesktopExecutable {
		return fmt.Errorf("请先使用完整安装包将 Signal Desktop 安装到“应用程序”目录")
	}
	_, err = privilege.RunWithPrivilege("/bin/bash '" + installedBridgeRepairScript + "'")
	if err != nil {
		return fmt.Errorf("安装或修复本机 HTTPS 辅助服务失败: %w", err)
	}
	return nil
}
