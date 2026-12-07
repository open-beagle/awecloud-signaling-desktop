package app

// MacOSHTTPSBridgeStatus separates installed system-service state from the
// live local bridge/router probe. Neither is a P2P or browser-path verdict.
type MacOSHTTPSBridgeStatus struct {
	Supported         bool   `json:"supported"`
	ServiceRegistered bool   `json:"service_registered"`
	LocalBridgeReady  bool   `json:"local_bridge_ready"`
	Ready             bool   `json:"ready"`
	Reason            string `json:"reason"`
}

// GetMacOSHTTPSBridgeStatus is read-only and never requests administrator
// authorization. The permissions UI can call it before and after an action.
func (a *App) GetMacOSHTTPSBridgeStatus() *MacOSHTTPSBridgeStatus {
	return macOSHTTPSBridgeStatus()
}
