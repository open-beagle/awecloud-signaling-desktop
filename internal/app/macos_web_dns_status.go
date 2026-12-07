package app

// MacOSWebDNSStatus reports only local system DNS routing for the currently
// synced, authorized HTTPS domains. It does not describe P2P or Agent health.
type MacOSWebDNSStatus struct {
	Supported         bool   `json:"supported"`
	DomainCount       int    `json:"domain_count"`
	ConfiguredDomains int    `json:"configured_domains"`
	LocalDNSReady     bool   `json:"local_dns_ready"`
	Ready             bool   `json:"ready"`
	Reason            string `json:"reason"`
}

// GetMacOSWebDNSStatus is read-only and does not request administrator rights.
func (a *App) GetMacOSWebDNSStatus() *MacOSWebDNSStatus {
	return macOSWebDNSStatus(a)
}
