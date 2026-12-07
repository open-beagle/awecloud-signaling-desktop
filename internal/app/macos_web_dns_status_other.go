//go:build !darwin

package app

func macOSWebDNSStatus(_ *App) *MacOSWebDNSStatus {
	return &MacOSWebDNSStatus{Reason: "仅适用于 macOS"}
}
