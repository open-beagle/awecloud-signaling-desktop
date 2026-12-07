package app

import (
	"testing"
	"time"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/config"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/launcher"
	"github.com/stretchr/testify/require"
)

func TestFailedManifestCheckInvalidatesPreviousUpdate(t *testing.T) {
	t.Setenv(launcher.EnvUpdateServerAddress, "http://127.0.0.1:1")
	previousConfig := config.GlobalConfig
	config.GlobalConfig = &config.Config{}
	t.Cleanup(func() { config.GlobalConfig = previousConfig })
	application := &App{
		updateManifest:  &launcher.PublicManifest{},
		updateCheckedAt: time.Now(),
	}
	_, err := application.CheckDesktopUpdate()
	require.Error(t, err)
	require.Nil(t, application.updateManifest)
	require.True(t, application.updateCheckedAt.IsZero())
}
