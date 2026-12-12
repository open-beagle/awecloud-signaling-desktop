//go:build darwin

package main

import (
	"log"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/dnshelper"
)

func main() {
	if err := dnshelper.Serve(); err != nil {
		log.Fatal(err)
	}
}
