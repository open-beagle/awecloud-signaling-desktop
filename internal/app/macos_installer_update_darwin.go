//go:build darwin

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/launcher"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/launcheripc"
	"github.com/open-beagle/awecloud-signaling-desktop/internal/macupdate"
)

func (a *App) applyMacOSInstallerUpdate(req *launcheripc.UpdateApplyRequest) (*launcheripc.UpdateAccepted, error) {
	a.updateMutex.Lock()
	defer a.updateMutex.Unlock()
	if req == nil || req.SchemaVersion != 1 || strings.TrimSpace(req.RequestID) == "" {
		return nil, errors.New("invalid Desktop update request")
	}
	manifest := a.updateManifest
	if manifest == nil || !manifest.Update.Available || manifest.Release.Version != req.TargetVersion || time.Since(a.updateCheckedAt) > 10*time.Minute {
		return nil, errors.New("请重新检查更新后再安装")
	}
	installer := manifest.Artifacts.Installer
	if installer == nil || *installer != req.Artifact {
		return nil, errors.New("当前版本没有匹配的 Mac 完整安装包，请稍后重试")
	}
	currentVersion, err := macupdate.BundleVersion()
	if err != nil {
		return nil, fmt.Errorf("无法读取当前 APP 版本: %w", err)
	}
	targetVersion := strings.TrimPrefix(manifest.Release.Version, "v")
	if !macupdate.IsNewerVersion(currentVersion, targetVersion) {
		return nil, errors.New("Mac 完整安装包的构建版本必须高于已安装版本")
	}
	team, err := macupdate.CurrentTeam()
	if err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp("", "signal-mac-update-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if staging != "" {
			_ = os.RemoveAll(staging)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	result, err := launcher.DownloadAndVerifyArtifact(ctx, staging, installer, nil)
	if err != nil {
		return nil, fmt.Errorf("下载安装包失败: %w", err)
	}
	pkgPath := filepath.Join(staging, "installer.pkg")
	if err := os.Rename(result.PartPath, pkgPath); err != nil {
		return nil, err
	}
	if err := macupdate.VerifyPackage(pkgPath, installer.SHA256, team); err != nil {
		return nil, err
	}
	if err := macupdate.VerifyPackageVersion(pkgPath, targetVersion); err != nil {
		return nil, err
	}
	coordinator := macupdate.CoordinatorPath()
	if info, err := os.Lstat(coordinator); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("当前 APP 缺少 Mac 更新协调程序，请使用完整安装包升级一次")
	}
	cmd := exec.Command(coordinator, "--pkg", pkgPath, "--sha256", installer.SHA256,
		"--version", targetVersion, "--old-version", currentVersion, "--team", team,
		"--old-pid", fmt.Sprintf("%d", os.Getpid()), "--ready-fd", "3")
	readyReader, readyWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer readyReader.Close()
	cmd.ExtraFiles = []*os.File{readyWriter}
	if err := cmd.Start(); err != nil {
		_ = readyWriter.Close()
		return nil, fmt.Errorf("无法启动 Mac 更新协调程序: %w", err)
	}
	_ = readyWriter.Close()
	readyResult := make(chan error, 1)
	go func() {
		message := make([]byte, len("READY\n"))
		_, err := io.ReadFull(readyReader, message)
		if err == nil && string(message) != "READY\n" {
			err = errors.New("invalid coordinator readiness response")
		}
		readyResult <- err
	}()
	select {
	case err := <-readyResult:
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, fmt.Errorf("Mac 更新协调程序未准备好，旧版保持运行: %w", err)
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("Mac 更新协调程序准备超时，旧版保持运行")
	}
	_ = cmd.Process.Release()
	staging = "" // coordinator owns the staged package after successful handoff
	go func() {
		time.Sleep(200 * time.Millisecond)
		if a.updateExit != nil {
			a.updateExit()
			return
		}
		a.shutdown()
		if a.mainApp != nil {
			a.mainApp.Quit()
		}
	}()
	return &launcheripc.UpdateAccepted{OperationID: req.RequestID, Phase: "waiting_for_exit", Accepted: true}, nil
}
