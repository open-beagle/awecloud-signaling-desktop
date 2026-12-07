//go:build darwin

package app

import (
	"strings"
	"testing"
)

func TestRepairMacOSHTTPSBridgeRejectsNonInstalledExecutable(t *testing.T) {
	err := repairMacOSHTTPSBridge()
	if err == nil || !strings.Contains(err.Error(), "请先使用完整安装包") {
		t.Fatalf("expected installed-bundle guard before administrator prompt, got %v", err)
	}
}
