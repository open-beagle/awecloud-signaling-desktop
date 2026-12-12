//go:build darwin

package macupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/version"
)

const AppPath = "/Applications/Signal Desktop.app"
const appExecutable = AppPath + "/Contents/MacOS/awecloud-signaling-desktop"
const coordinatorExecutable = AppPath + "/Contents/Resources/signal-mac-updater"
const installerApp = "/System/Library/CoreServices/Installer.app"
const helperPath = "/Library/PrivilegedHelperTools/com.open-beagle.signal-https-bridge"
const dnsHelperPath = "/Library/PrivilegedHelperTools/com.open-beagle.signal-dns-helper"
const internalTeam = "INTERNAL"
const unsignedTeam = "UNSIGNED"
const internalReceipt = "com.open-beagle.signal-desktop.local-bridge"
const formalReceipt = "com.open-beagle.signal-desktop"

var teamPattern = regexp.MustCompile(`(?m)^TeamIdentifier=([A-Z0-9]+)$`)
var teamIDPattern = regexp.MustCompile(`^[A-Z0-9]{10}$`)
var versionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

func CurrentTeam() (string, error) {
	current, err := os.Executable()
	if err != nil {
		return "", err
	}
	current, err = filepath.EvalSymlinks(current)
	if err != nil || filepath.Clean(current) != appExecutable {
		return "", errors.New("请先安装 Signal Desktop 完整安装包")
	}
	if version.IsInternalDevBuild() {
		if err := verifyAdHocCode(AppPath); err != nil {
			return "", fmt.Errorf("当前内部 APP 完整性校验失败: %w", err)
		}
		return internalTeam, nil
	}
	output, err := exec.Command("/usr/bin/codesign", "--verify", "--deep", "--strict", AppPath).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("当前 APP 签名验证失败: %s: %w", output, err)
	}
	output, err = exec.Command("/usr/bin/codesign", "-dv", "--verbose=4", AppPath).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("无法读取当前 APP 签名: %w", err)
	}
	if strings.Contains(string(output), "Signature=adhoc") {
		return unsignedTeam, nil
	}
	match := teamPattern.FindSubmatch(output)
	if len(match) != 2 || !strings.Contains(string(output), "Authority=Developer ID Application:") {
		return "", errors.New("当前 APP 的代码签名类型不受支持")
	}
	return string(match[1]), nil
}

func VerifyPackage(path, digest, team string) error {
	if team == internalTeam && !version.IsInternalDevBuild() ||
		team == unsignedTeam && version.IsInternalDevBuild() ||
		team != internalTeam && team != unsignedTeam && !teamIDPattern.MatchString(team) {
		return errors.New("invalid distribution identity")
	}
	if len(digest) != 64 {
		return errors.New("invalid package digest")
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return errors.New("installer package is missing or writable by other users")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, file)
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), digest) {
		return errors.New("installer SHA-256 mismatch")
	}
	if team == internalTeam || team == unsignedTeam {
		// Manifest origin and SHA-256 provide integrity, not independent
		// publisher authentication for an unsigned internal distribution.
		return nil
	}
	output, err := exec.Command("/usr/sbin/pkgutil", "--check-signature", path).CombinedOutput()
	if err != nil || !strings.Contains(string(output), "Developer ID Installer:") || !strings.Contains(string(output), "("+team+")") {
		return fmt.Errorf("installer identity does not match current Apple team: %s", output)
	}
	output, err = exec.Command("/usr/sbin/spctl", "--assess", "--type", "install", "--verbose=4", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("macOS rejected installer package: %s: %w", output, err)
	}
	return nil
}

func VerifyPackageVersion(path, version string) error {
	if !versionPattern.MatchString(version) {
		return errors.New("invalid installer target version")
	}
	dir, err := os.MkdirTemp("", "signal-pkg-info-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	output, err := exec.Command("/usr/bin/xar", "-x", "-f", path, "-C", dir, "PackageInfo").CombinedOutput()
	if err != nil {
		return fmt.Errorf("cannot inspect installer metadata: %s: %w", output, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "PackageInfo"))
	if err != nil {
		return err
	}
	var info struct {
		XMLName    xml.Name `xml:"pkg-info"`
		Identifier string   `xml:"identifier,attr"`
		Version    string   `xml:"version,attr"`
	}
	if err := xml.Unmarshal(data, &info); err != nil {
		return err
	}
	expectedID := formalReceipt
	if versionInternal() {
		expectedID = internalReceipt
	}
	if info.Identifier != expectedID || info.Version != version {
		return fmt.Errorf("installer metadata does not match Signal Desktop %s", version)
	}
	return nil
}

func BundleVersion() (string, error) {
	key := "CFBundleShortVersionString"
	if versionInternal() {
		key = "CFBundleVersion"
	}
	output, err := exec.Command("/usr/libexec/PlistBuddy", "-c", "Print :"+key, AppPath+"/Contents/Info.plist").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func IsNewerVersion(current, target string) bool {
	if !versionPattern.MatchString(current) || !versionPattern.MatchString(target) {
		return false
	}
	left, right := strings.Split(current, "."), strings.Split(target, ".")
	for i := range left {
		a, _ := strconv.Atoi(left[i])
		b, _ := strconv.Atoi(right[i])
		if b != a {
			return b > a
		}
	}
	return false
}

func VerifyInstalled(version, team string) error {
	if !versionPattern.MatchString(version) {
		return errors.New("invalid target version")
	}
	actual, err := BundleVersion()
	if err != nil || actual != version {
		return fmt.Errorf("installed version not ready: %s", actual)
	}
	if team == internalTeam || team == unsignedTeam {
		if !versionInternal() {
			if team != unsignedTeam {
				return errors.New("internal install verification is disabled")
			}
		} else if team != internalTeam {
			return errors.New("unsigned stable verification is disabled for dev builds")
		}
		if err := verifyAdHocCode(AppPath); err != nil {
			return err
		}
		if err := verifyAdHocCode(coordinatorExecutable); err != nil {
			return err
		}
	} else {
		output, err := exec.Command("/usr/bin/codesign", "--verify", "--deep", "--strict", AppPath).CombinedOutput()
		if err != nil {
			return fmt.Errorf("installed APP signature invalid: %s: %w", output, err)
		}
		output, err = exec.Command("/usr/bin/codesign", "-dv", "--verbose=4", AppPath).CombinedOutput()
		if err != nil || !strings.Contains(string(output), "TeamIdentifier="+team) || !strings.Contains(string(output), "Authority=Developer ID Application:") {
			return errors.New("installed APP identity differs from current Apple team")
		}
	}
	receipt := formalReceipt
	if team == internalTeam {
		receipt = internalReceipt
	}
	output, err := exec.Command("/usr/sbin/pkgutil", "--pkg-info", receipt).Output()
	if err != nil || !strings.Contains(string(output), "version: "+version) {
		return errors.New("installer receipt for target version is not ready")
	}
	output, err = exec.Command("/usr/bin/codesign", "--verify", "--strict", helperPath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("installed HTTPS helper signature invalid: %s: %w", output, err)
	}
	if team == internalTeam || team == unsignedTeam {
		if err := verifyAdHocCode(helperPath); err != nil {
			return err
		}
	} else {
		output, err = exec.Command("/usr/bin/codesign", "-dv", "--verbose=4", helperPath).CombinedOutput()
		if err != nil || !strings.Contains(string(output), "TeamIdentifier="+team) {
			return errors.New("installed HTTPS helper identity differs from current Apple team")
		}
	}
	if output, err = exec.Command("/bin/launchctl", "print", "system/com.open-beagle.signal-https-bridge").CombinedOutput(); err != nil {
		return fmt.Errorf("HTTPS helper is not registered: %s: %w", output, err)
	}
	// Pre-DNS-helper releases must remain verifiable for cancellation/rollback.
	// The APP signature check above covers the presence of this bundled resource
	// for releases that carry it.
	if _, statErr := os.Stat(AppPath + "/Contents/Resources/dns-helper/com.open-beagle.signal-dns-helper"); os.IsNotExist(statErr) {
		return nil
	} else if statErr != nil {
		return statErr
	}
	output, err = exec.Command("/usr/bin/codesign", "--verify", "--strict", dnsHelperPath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("installed DNS helper signature invalid: %s: %w", output, err)
	}
	if team == internalTeam || team == unsignedTeam {
		if err := verifyAdHocCode(dnsHelperPath); err != nil {
			return err
		}
	} else {
		output, err = exec.Command("/usr/bin/codesign", "-dv", "--verbose=4", dnsHelperPath).CombinedOutput()
		if err != nil || !strings.Contains(string(output), "TeamIdentifier="+team) {
			return errors.New("installed DNS helper identity differs from current Apple team")
		}
	}
	if output, err = exec.Command("/bin/launchctl", "print", "system/com.open-beagle.signal-dns-helper").CombinedOutput(); err != nil {
		return fmt.Errorf("DNS helper is not registered: %s: %w", output, err)
	}
	return nil
}

func versionInternal() bool { return version.IsInternalDevBuild() }

func verifyAdHocCode(path string) error {
	output, err := exec.Command("/usr/bin/codesign", "--verify", "--deep", "--strict", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ad-hoc code integrity invalid: %s: %w", output, err)
	}
	output, err = exec.Command("/usr/bin/codesign", "-dv", "--verbose=4", path).CombinedOutput()
	if err != nil || !strings.Contains(string(output), "Signature=adhoc") {
		return errors.New("internal build requires ad-hoc signed code")
	}
	return nil
}

func WaitForExit(pid int, timeout time.Duration) error {
	if pid <= 1 {
		return errors.New("invalid old Desktop PID")
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil && !errors.Is(err, syscall.EPERM) {
			return err
		}
		time.Sleep(300 * time.Millisecond)
	}
	return errors.New("old Desktop did not exit")
}

func CoordinatorPath() string { return coordinatorExecutable }
func LaunchApp() error        { return exec.Command("/usr/bin/open", "-a", AppPath).Run() }
func InstallerCommand(path string) *exec.Cmd {
	return exec.Command("/usr/bin/open", "-W", "-n", "-a", installerApp, path)
}
