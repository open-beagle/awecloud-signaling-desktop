//go:build darwin

package macupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/version"

	"github.com/stretchr/testify/require"
)

func TestVerifyPackageVersionRejectsWrongVersion(t *testing.T) {
	if _, err := exec.LookPath("pkgbuild"); err != nil {
		t.Skip("pkgbuild unavailable")
	}
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "placeholder"), []byte("test"), 0600))
	pkg := filepath.Join(t.TempDir(), "test.pkg")
	output, err := exec.Command("pkgbuild", "--root", root,
		"--identifier", "com.open-beagle.signal-desktop", "--version", "1.2.3", pkg).CombinedOutput()
	require.NoError(t, err, string(output))
	require.NoError(t, VerifyPackageVersion(pkg, "1.2.3"))
	require.ErrorContains(t, VerifyPackageVersion(pkg, "1.2.4"), "does not match")
	require.ErrorContains(t, VerifyPackageVersion(pkg, "1.2.3-bad"), "invalid installer target version")
}

func TestMacInstallerRequiresHigherVersion(t *testing.T) {
	require.True(t, IsNewerVersion("1.2.3", "1.2.4"))
	require.True(t, IsNewerVersion("1.9.9", "2.0.0"))
	require.False(t, IsNewerVersion("1.2.3", "1.2.3"))
	require.False(t, IsNewerVersion("1.2.3", "1.2.2"))
	require.False(t, IsNewerVersion("1.2.3-local", "1.2.4"))
}

func TestInternalInstallerUsesBuildVersionAndLocalReceipt(t *testing.T) {
	previous := version.InternalDevBuild
	version.InternalDevBuild = "true"
	t.Cleanup(func() { version.InternalDevBuild = previous })
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "placeholder"), []byte("test"), 0600))
	pkg := filepath.Join(t.TempDir(), "internal.pkg")
	output, err := exec.Command("pkgbuild", "--root", root, "--identifier", internalReceipt, "--version", "1.0.198", pkg).CombinedOutput()
	require.NoError(t, err, string(output))
	data, err := os.ReadFile(pkg)
	require.NoError(t, err)
	digest := sha256.Sum256(data)
	require.NoError(t, VerifyPackage(pkg, hex.EncodeToString(digest[:]), internalTeam))
	require.NoError(t, VerifyPackageVersion(pkg, "1.0.198"))
	require.ErrorContains(t, VerifyPackageVersion(pkg, "1.0.199"), "does not match")
	require.ErrorContains(t, VerifyPackage(pkg, hex.EncodeToString(make([]byte, 32)), internalTeam), "SHA-256 mismatch")
	version.InternalDevBuild = "false"
	require.ErrorContains(t, VerifyPackage(pkg, hex.EncodeToString(digest[:]), internalTeam), "invalid distribution identity")
}

func TestUnsignedStableInstallerUsesFormalReceipt(t *testing.T) {
	previous := version.InternalDevBuild
	version.InternalDevBuild = "false"
	t.Cleanup(func() { version.InternalDevBuild = previous })
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "placeholder"), []byte("test"), 0600))
	pkg := filepath.Join(t.TempDir(), "stable.pkg")
	output, err := exec.Command("pkgbuild", "--root", root,
		"--identifier", formalReceipt, "--version", "1.0.6", pkg).CombinedOutput()
	require.NoError(t, err, string(output))
	data, err := os.ReadFile(pkg)
	require.NoError(t, err)
	digest := sha256.Sum256(data)
	require.NoError(t, VerifyPackage(pkg, hex.EncodeToString(digest[:]), unsignedTeam))
	require.NoError(t, VerifyPackageVersion(pkg, "1.0.6"))
	require.ErrorContains(t, VerifyPackage(pkg, hex.EncodeToString(make([]byte, 32)), unsignedTeam), "SHA-256 mismatch")
	version.InternalDevBuild = "true"
	require.ErrorContains(t, VerifyPackage(pkg, hex.EncodeToString(digest[:]), unsignedTeam), "invalid distribution identity")
}
