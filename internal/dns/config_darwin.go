//go:build darwin

package dns

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/open-beagle/awecloud-signaling-desktop/internal/privilege"
)

const resolverDir = "/etc/resolver"
const resolverFile = "beagle"                        // 域名后缀
const resolverHeader = "# Added by Signal Desktop\n" // 文件标记，用于清理时识别

func macOSResolverContent(port int) string {
	return fmt.Sprintf("%snameserver 127.0.0.1\nport %d\n", resolverHeader, port)
}

// RecommendedListenAddr 返回 macOS 平台推荐的 DNS 监听地址
// macOS 默认只有 127.0.0.1 可用（127.0.0.2 需要手动添加 loopback alias）
// 使用 127.0.0.1:15353 高端口，通过 /etc/resolver 的 port 指令转发
func RecommendedListenAddr() string {
	return "127.0.0.1:15353"
}

// RecommendedPort 返回 macOS 平台推荐的 DNS 监听端口
func RecommendedPort() int {
	return 15353
}

// IsSystemDNSConfigured 检查 macOS /etc/resolver/<suffix> 是否已指向本地端口
func IsSystemDNSConfigured(suffix string, _ string) bool {
	label := strings.TrimPrefix(NormalizeManagedSuffix(suffix), ".")
	data, err := os.ReadFile(filepath.Join(resolverDir, label))
	if err != nil {
		return false
	}
	return strings.Contains(string(data), "nameserver 127.0.0.1")
}

// AreManagedHostsConfigured 检查系统 /etc/hosts 是否已包含指定受管域名映射
func AreManagedHostsConfigured(entries []ManagedHostEntry) bool {
	clean := SanitizeManagedHostEntries(entries)
	if len(clean) == 0 {
		return false
	}
	raw, err := os.ReadFile("/etc/hosts")
	if err != nil {
		return false
	}
	return HasManagedHostsEntries(string(raw), clean)
}

// EnsureProxifierSuffixBypass 非 Windows 平台无需处理 Windows Proxifier 配置
func EnsureProxifierSuffixBypass(_ string) (bool, error) {
	return false, nil
}

// ConfigureSystemDNSWithHosts 配置系统 DNS（macOS 通过 /etc/resolver/<label> 原生支持按后缀端口分流）
func ConfigureSystemDNSWithHosts(suffix string, listenIP string, port int, entries []ManagedHostEntry, allowElevation bool, forcePrompt bool) error {
	return ConfigureSystemDNSWithHostsAndDomains(suffix, listenIP, port, entries, nil, allowElevation, forcePrompt)
}

// ConfigureSystemDNSWithHostsAndDomains 一次性写入私有后缀与公网加速域名的 /etc/resolver/<name> 文件（不写 /etc/hosts）
func ConfigureSystemDNSWithHostsAndDomains(suffix string, _ string, port int, _ []ManagedHostEntry, acceleratedDomains []string, allowElevation bool, _ bool) error {
	label := strings.TrimPrefix(NormalizeManagedSuffix(suffix), ".")
	targets := []string{label}
	if label != resolverFile {
		targets = append(targets, resolverFile)
	}
	targets = append(targets, SanitizeAcceleratedDomains(acceleratedDomains)...)

	content := macOSResolverContent(port)
	missing := make([]string, 0, len(targets))
	for _, name := range targets {
		p := filepath.Join(resolverDir, name)
		if existing, err := os.ReadFile(p); err == nil && string(existing) == content {
			continue
		}
		missing = append(missing, p)
	}
	if len(missing) == 0 {
		return nil
	}
	if !allowElevation {
		return fmt.Errorf("macOS resolver 尚未配置完成 (%d 个待写入)", len(missing))
	}

	cmds := make([]string, 0, len(missing)+1)
	cmds = append(cmds, fmt.Sprintf("mkdir -p %s", resolverDir))
	for _, p := range missing {
		cmds = append(cmds, fmt.Sprintf("printf '%%s' '%s' > %s", content, p))
	}
	if _, err := privilege.RunWithPrivilege(strings.Join(cmds, " && ")); err != nil {
		return fmt.Errorf("写入 macOS resolver 失败（需要管理员权限）: %w", err)
	}

	log.Printf("[DNS] macOS DNS 配置已写入 %d 个 resolver 文件 (port=%d)", len(missing), port)
	return nil
}

// IsAcceleratedDomainsConfigured 检查所有公网加速域名的 /etc/resolver 文件是否已就绪
func IsAcceleratedDomainsConfigured(domains []string, _ string) bool {
	for _, d := range SanitizeAcceleratedDomains(domains) {
		data, err := os.ReadFile(filepath.Join(resolverDir, d))
		if err != nil || !strings.Contains(string(data), "nameserver 127.0.0.1") {
			return false
		}
	}
	return true
}

// IsMacOSWebResolverConfigured strictly checks one exact HTTPS resolver
// against the active local DNS port. This is read-only and never elevates.
func IsMacOSWebResolverConfigured(domain string, port int) bool {
	clean := SanitizeAcceleratedDomains([]string{domain})
	if len(clean) != 1 || port <= 0 || port > 65535 {
		return false
	}
	path := filepath.Join(resolverDir, clean[0])
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && string(data) == macOSResolverContent(port)
}

// ConfigureSystemDNS 配置系统 DNS，将 .beagle 域名指向本地 DNS 服务器
func ConfigureSystemDNS(port int) error {
	return ConfigureSystemDNSForSuffix(".beagle", "127.0.0.1", port, true, false)
}

// ConfigureSystemDNSForSuffix 按动态品牌后缀写入 macOS /etc/resolver/<label>
func ConfigureSystemDNSForSuffix(suffix string, _ string, port int, allowElevation bool, _ bool) error {
	label := strings.TrimPrefix(NormalizeManagedSuffix(suffix), ".")
	content := macOSResolverContent(port)
	resolverPath := filepath.Join(resolverDir, label)

	if existing, err := os.ReadFile(resolverPath); err == nil && string(existing) == content {
		return nil
	}
	if !allowElevation {
		return fmt.Errorf("resolver %s 尚未配置", resolverPath)
	}

	// 通过 osascript 提权创建目录和写入文件
	cmd := fmt.Sprintf("mkdir -p %s && printf '%%s' '%s' > %s",
		resolverDir, content, resolverPath)
	if _, err := privilege.RunWithPrivilege(cmd); err != nil {
		return fmt.Errorf("创建 %s 失败（需要管理员权限）: %w", resolverPath, err)
	}

	log.Printf("[DNS] macOS DNS 配置已写入: %s (port=%d)", resolverPath, port)
	return nil
}

// CleanupSystemDNS 清理系统 DNS 配置
// 扫描 /etc/resolver/*，只删除带有 Signal Desktop 标记的文件（含后缀与公网加速域名，退出后立即恢复公网解析）
func CleanupSystemDNS() error {
	entries, err := os.ReadDir(resolverDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取 macOS resolver 目录失败: %w", err)
	}

	toRemove := make([]string, 0)
	for _, entry := range entries {
		if !safeManagedResolverName(entry.Name()) || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			continue
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != 0 {
			continue
		}
		p := filepath.Join(resolverDir, entry.Name())
		data, readErr := os.ReadFile(p)
		if readErr == nil && strings.HasPrefix(string(data), resolverHeader) {
			toRemove = append(toRemove, p)
		}
	}
	if len(toRemove) == 0 {
		return nil
	}

	quoted := make([]string, 0, len(toRemove))
	for _, path := range toRemove {
		quoted = append(quoted, quoteShellArg(path))
	}
	cmd := "rm -f " + strings.Join(quoted, " ")
	if _, err := privilege.RunWithPrivilege(cmd); err != nil {
		return fmt.Errorf("删除 macOS resolver 文件失败: %w", err)
	}

	log.Printf("[DNS] macOS DNS 配置已清理 (%d 个文件)", len(toRemove))
	return nil
}

func safeManagedResolverName(name string) bool {
	return managedSuffixLabelRegexp.MatchString(name) || managedFQDNRegexp.MatchString(name)
}

func quoteShellArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
