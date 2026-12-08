//go:build darwin

// The per-user coordinator stays alive while Installer replaces the App bundle.
// It never elevates itself or installs files: the macOS Installer owns
// the administrator authorization and the package's pre/post-install scripts.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/macupdate"
)

func main() {
	pkg := flag.String("pkg", "", "verified installer path")
	sha := flag.String("sha256", "", "expected package digest")
	version := flag.String("version", "", "target version")
	oldVersion := flag.String("old-version", "", "previous version")
	team := flag.String("team", "", "current distribution identity")
	oldPID := flag.Int("old-pid", 0, "Desktop process to wait for")
	readyFD := flag.Uint("ready-fd", 0, "private parent readiness descriptor")
	flag.Parse()
	if err := run(*pkg, *sha, *version, *oldVersion, *team, *oldPID, *readyFD); err != nil {
		fmt.Fprintln(os.Stderr, "Signal Desktop update:", err)
		os.Exit(1)
	}
}

func run(pkg, sha, version, oldVersion, team string, oldPID int, readyFD uint) error {
	// The package is held in a private 0700 staging directory. Never remove a
	// caller-supplied path; only remove our own predictable staged file on success.
	if filepath.Base(pkg) != "installer.pkg" {
		return fmt.Errorf("unexpected staged installer filename")
	}
	if err := macupdate.VerifyPackage(pkg, sha, team); err != nil {
		return err
	}
	if err := macupdate.VerifyPackageVersion(pkg, version); err != nil {
		return err
	}
	if !macupdate.IsNewerVersion(oldVersion, version) {
		return fmt.Errorf("target is not newer than the previous APP")
	}
	if readyFD != 3 {
		return fmt.Errorf("missing private coordinator handshake")
	}
	ready := os.NewFile(uintptr(readyFD), "desktop-update-ready")
	if ready == nil {
		return fmt.Errorf("cannot access coordinator handshake")
	}
	if _, err := ready.Write([]byte("READY\n")); err != nil {
		return err
	}
	if err := ready.Close(); err != nil {
		return err
	}
	if err := macupdate.WaitForExit(oldPID, 60*time.Second); err != nil {
		return err
	}
	cmd := macupdate.InstallerCommand(pkg)
	if err := cmd.Start(); err != nil {
		if macupdate.VerifyInstalled(oldVersion, team) == nil {
			_ = macupdate.LaunchApp()
		}
		return fmt.Errorf("could not open macOS Installer: %w", err)
	}
	installerDone := make(chan error, 1)
	go func() { installerDone <- cmd.Wait() }()
	deadline := time.NewTimer(30 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if err := macupdate.VerifyInstalled(version, team); err == nil {
			if err := macupdate.LaunchApp(); err != nil {
				return fmt.Errorf("installed but could not restart Desktop: %w", err)
			}
			_ = os.Remove(pkg)
			_ = os.Remove(filepath.Dir(pkg))
			return nil
		}
		select {
		case <-ticker.C:
		case err := <-installerDone:
			for attempt := 0; attempt < 5; attempt++ {
				if verifyErr := macupdate.VerifyInstalled(version, team); verifyErr == nil {
					if launchErr := macupdate.LaunchApp(); launchErr != nil {
						return launchErr
					}
					_ = os.Remove(pkg)
					_ = os.Remove(filepath.Dir(pkg))
					return nil
				}
				time.Sleep(2 * time.Second)
			}
			// Only relaunch if the previous APP and its receipt are still valid.
			// A partial installation is left for the controlled recovery procedure.
			if macupdate.VerifyInstalled(oldVersion, team) == nil {
				_ = macupdate.LaunchApp()
			}
			return fmt.Errorf("installer closed without a verified update (exit: %v)", err)
		case <-deadline.C:
			return fmt.Errorf("installer timed out; staged package retained for recovery")
		}
	}
}
