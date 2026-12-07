//go:build !darwin

package app

func macOSHTTPSBridgeStatus() *MacOSHTTPSBridgeStatus {
	return &MacOSHTTPSBridgeStatus{Reason: "仅适用于 macOS"}
}
