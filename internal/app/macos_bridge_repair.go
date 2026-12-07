package app

// RepairMacOSHTTPSBridge performs only the fixed, user-initiated local helper
// action. The UI cannot supply a shell command, path, address, or port.
func (a *App) RepairMacOSHTTPSBridge() (*MacOSHTTPSBridgeStatus, error) {
	if err := repairMacOSHTTPSBridge(); err != nil {
		return a.GetMacOSHTTPSBridgeStatus(), err
	}
	return a.GetMacOSHTTPSBridgeStatus(), nil
}
