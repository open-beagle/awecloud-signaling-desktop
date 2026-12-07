//go:build darwin

package app

import "github.com/open-beagle/awecloud-signaling-desktop/internal/httpsbridge"

func ensureHTTPSBrowserEntryReady() error { return httpsbridge.Ready() }
