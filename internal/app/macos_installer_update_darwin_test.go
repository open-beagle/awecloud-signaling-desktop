//go:build darwin

package app

import (
	"testing"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/launcheripc"
	"github.com/stretchr/testify/require"
)

func TestMacUpdateRequiresFreshManifestBeforeExit(t *testing.T) {
	a := New()
	_, err := a.ApplyDesktopUpdate(&launcheripc.UpdateApplyRequest{SchemaVersion: 1, RequestID: "test", TargetVersion: "1.2.3"})
	require.ErrorContains(t, err, "重新检查更新")
}
