//go:build darwin

package app

// macOS initial resolver authorization belongs to the explicit permissions
// action, not a background login or resource-refresh callback.
func allowAutomaticDNSElevation() bool { return false }
