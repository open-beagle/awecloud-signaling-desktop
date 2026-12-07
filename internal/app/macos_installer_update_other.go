//go:build !darwin

package app

import "github.com/open-beagle/awecloud-signaling-desktop/internal/launcheripc"

func (a *App) applyMacOSInstallerUpdate(*launcheripc.UpdateApplyRequest) (*launcheripc.UpdateAccepted, error) {
	panic("Mac installer update called on another platform")
}
