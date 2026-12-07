//go:build !darwin

package app

import "fmt"

func repairMacOSHTTPSBridge() error {
	return fmt.Errorf("仅 macOS 支持本机 HTTPS 辅助服务授权")
}
