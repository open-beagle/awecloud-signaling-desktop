# Desktop 图标资源说明

Desktop 使用 VerdantFlare 已批准的透明青焰 VF 图标。品牌原件和使用决策以设计仓库的 `docs/logo/verdantflare-logo.png`、`docs/brand/README.md` 为准；本目录仅存构建所需副本，不单独定义品牌规范。

## 资源位置

- `build/appicon.png`：Desktop 构建源图。
- `build/darwin/icons.icns`：macOS 应用和 Dock 图标。
- `build/windows/icon.ico`、`build/windows/icon.png`：Windows 应用与安装器图标。
- `build/tray/icon.png`、`internal/tray/icon.png`、`internal/tray/icon.ico`：系统托盘图标。
- `frontend/src/assets/logo.png`、`frontend/src/assets/images/logo-universal.png`：应用内图标。

变更品牌原件时，同步以上资源，再运行 `wails3 generate icons -input build/appicon.png -macfilename build/darwin/icons.icns -windowsfilename build/windows/icon.ico`。检查构建后的 macOS APP `Contents/Resources/iconfile.icns` 与登录页图标；Windows 还需检查 EXE、安装器与托盘。更新图标不改变 Bundle ID、可执行文件名或安装路径，避免破坏现有升级和系统授权。
