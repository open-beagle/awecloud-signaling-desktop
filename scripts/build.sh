#!/bin/bash

# Desktop 构建脚本 (Wails v3)

set -e

# 颜色输出
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m' # No Color

# 切换到脚本所在目录的上级目录（desktop/）
cd "$(dirname "$0")/.."

if [ "${RELEASE_PACKAGE_ONLY:-false}" = "true" ]; then
    exec bash "./scripts/package-release.sh"
fi

# 正式包仍从 .env 读取；本地测试总是复用已保存的 Desktop 控制面地址，
# 即使工作树有 .env，也不向未公证的测试包注入正式发行地址。
if [ "${LOCAL_TEST_BUILD:-false}" = "true" ]; then
    BUILD_ADDRESS=""
else
    if [ ! -f ".env" ]; then
        echo "Error: desktop/.env is required for packaging" >&2
        exit 1
    fi
    set -a
    # shellcheck disable=SC1091
    . "./.env"
    set +a
    if [ -z "${SIGNALING_ADDRESS:-}" ]; then
        echo "Error: SIGNALING_ADDRESS is required in desktop/.env" >&2
        exit 1
    fi
    BUILD_ADDRESS="${SIGNALING_ADDRESS}"
fi

# 读取版本号
if [ -z "$BUILD_VERSION" ]; then
    if [ -f "version" ]; then
        BUILD_VERSION=$(cat version | tr -d '\n\r')
    else
        BUILD_VERSION="dev"
    fi
fi

# Keep macOS bundle versions numeric for Installer. The local test label remains
# visible in the app's own compiled version and in a separate Info.plist key.
MACOS_BUNDLE_VERSION="${BUILD_VERSION#v}"
if [ "${LOCAL_TEST_BUILD:-false}" = "true" ]; then
    MACOS_BUNDLE_VERSION="${MACOS_BUNDLE_VERSION%%-*}"
fi
if ! [[ "$MACOS_BUNDLE_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    echo "Error: macOS Bundle version must be numeric major.minor.patch" >&2
    exit 1
fi
MACOS_MARKETING_VERSION="$MACOS_BUNDLE_VERSION"
INTERNAL_DEV_BUILD=false
if [ -n "${INTERNAL_BUILD_NUMBER:-}" ]; then
    if [ "${LOCAL_TEST_BUILD:-false}" != "true" ] || [[ ! ",${PLATFORMS:-}," == *",darwin/"* ]] ||
       [[ ! "$INTERNAL_BUILD_NUMBER" =~ ^[1-9][0-9]*$ ]] || [ "$INTERNAL_BUILD_NUMBER" -le 5 ]; then
        echo "Error: INTERNAL_BUILD_NUMBER requires local macOS build and integer > 5" >&2
        exit 1
    fi
    MACOS_MARKETING_VERSION="1.0.5"
    MACOS_BUNDLE_VERSION="1.0.${INTERNAL_BUILD_NUMBER}"
    BUILD_VERSION="${MACOS_BUNDLE_VERSION}"
    INTERNAL_DEV_BUILD=true
fi

MACOS_FORMAL_RELEASE=false
if [ "${RELEASE_ARTIFACTS:-false}" = "true" ] && [ "${LOCAL_TEST_BUILD:-false}" != "true" ] && [[ ",${PLATFORMS:-}," == *",darwin/"* ]]; then
    MACOS_FORMAL_RELEASE=true
    if [ -z "${MACOS_APP_SIGNING_IDENTITY:-}" ]; then
        echo "Error: macOS formal release requires MACOS_APP_SIGNING_IDENTITY" >&2
        exit 1
    fi
fi

GIT_COMMIT=$(git rev-parse --short HEAD 2>/dev/null || echo "unknown")
if [ -n "$(git status --porcelain 2>/dev/null)" ]; then
    GIT_COMMIT="${GIT_COMMIT}-dirty"
fi
BUILD_NUMBER=$(git rev-list --count HEAD 2>/dev/null || echo "0")
COMMIT_TIME=$(git show -s --format=%cI HEAD 2>/dev/null || echo "unknown")

# 目标平台
PLATFORMS="${PLATFORMS:-windows/amd64}"  # 默认仅构建 Windows amd64
# 可选值：linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64

OUTPUT_DIR="./build/bin"

echo -e "${GREEN}========================================${NC}"
echo -e "${GREEN}AWECloud Signaling Desktop Builder${NC}"
echo -e "${GREEN}========================================${NC}"
echo ""
echo "Version:      ${BUILD_VERSION}"
echo "Build Number: ${BUILD_NUMBER}"
if [ "${LOCAL_TEST_BUILD:-false}" = "true" ] && [ -z "${BUILD_ADDRESS}" ]; then
    echo "Environment:  local test (saved Desktop config; no release server injected)"
else
    echo "Environment:  .env loaded"
fi
echo "Git Commit:   ${GIT_COMMIT}"
echo "Commit Time:  ${COMMIT_TIME}"
echo "Platforms:    ${PLATFORMS}"
echo ""

# 检查 Node.js 是否安装
if ! command -v node &> /dev/null; then
    echo -e "${RED}Error: node command not found${NC}"
    echo "Please install Node.js first: https://nodejs.org/"
    exit 1
fi

# installLinuxDeps 检查 Linux 构建依赖
installLinuxDeps() {
    echo -e "${YELLOW}Checking Linux build dependencies...${NC}"

    if ! pkg-config --exists gtk4 2>/dev/null; then
        echo -e "${RED}Error: GTK4 development files not found${NC}" >&2
        echo "Install libgtk-4-dev before building for Linux" >&2
        return 1
    fi

    if ! pkg-config --exists webkitgtk-6.0 2>/dev/null; then
        echo -e "${RED}Error: WebKitGTK 6.0 development files not found${NC}" >&2
        echo "Install libwebkitgtk-6.0-dev before building for Linux" >&2
        return 1
    fi

    echo -e "${GREEN}✓ Linux build dependencies OK${NC}"
}

# installWindowsDeps 安装Windows交叉编译依赖
installWindowsDeps() {
    echo -e "${YELLOW}Checking Windows cross-compilation dependencies...${NC}"
    
    # Windows 交叉编译不需要 CGO，所以不需要 MinGW
    echo -e "${GREEN}✓ Windows cross-compilation dependencies OK${NC}"
}

# generateWindowsResources 生成 Windows 资源文件（图标嵌入）
generateWindowsResources() {
    local ARCH="$1"
    echo -e "${YELLOW}Generating Windows resources (icon embedding)...${NC}"
    
    # 检查 go-winres 是否安装
    if ! command -v go-winres &> /dev/null; then
        echo -e "${YELLOW}Installing go-winres...${NC}"
        go install github.com/tc-hib/go-winres@latest
    fi
    
    # 创建 winres 目录
    mkdir -p winres
    
    # 复制图标文件
    if [ -f "build/windows/icon.ico" ]; then
        cp "build/windows/icon.ico" "winres/icon.ico"
    elif [ -f "build/appicon.png" ]; then
        cp "build/appicon.png" "winres/icon.png"
    fi
    
    # 生成正确的 manifest 文件（替换模板变量）
    cat > "winres/app.manifest" << 'EOF'
<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly manifestVersion="1.0" xmlns="urn:schemas-microsoft-com:asm.v1" xmlns:asmv3="urn:schemas-microsoft-com:asm.v3">
    <assemblyIdentity type="win32" name="com.awecloud.signaling.desktop" version="1.0.0.0" processorArchitecture="*"/>
    <dependency>
        <dependentAssembly>
            <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
        </dependentAssembly>
    </dependency>
    <asmv3:application>
        <asmv3:windowsSettings>
            <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
            <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">permonitorv2,permonitor</dpiAwareness>
        </asmv3:windowsSettings>
    </asmv3:application>
</assembly>
EOF
    
    # 创建 winres.json 配置文件
    cat > "winres/winres.json" << EOF
{
    "RT_GROUP_ICON": {
        "APP": {
            "0000": "icon.ico"
        }
    },
    "RT_MANIFEST": {
        "#1": {
            "0000": "app.manifest"
        }
    },
    "RT_VERSION": {
        "#1": {
            "0000": {
                "fixed": {
                    "file_version": "${BUILD_VERSION}.${BUILD_NUMBER}",
                    "product_version": "${BUILD_VERSION}.${BUILD_NUMBER}"
                },
                "info": {
                    "0409": {
                        "CompanyName": "AWECloud",
                        "FileDescription": "AWECloud Signaling Desktop",
                        "FileVersion": "${BUILD_VERSION}",
                        "InternalName": "awecloud-signaling-desktop",
                        "LegalCopyright": "Copyright © 2025 AWECloud. All rights reserved.",
                        "OriginalFilename": "awecloud-signaling-desktop.exe",
                        "ProductName": "Signaling Desktop",
                        "ProductVersion": "${BUILD_VERSION}"
                    }
                }
            }
        }
    }
}
EOF
    
    # Go only links .syso files from the package being built. Generate one for
    # each Windows executable so both Desktop and Launcher receive the icon.
    local RESOURCE_PREFIX
    for RESOURCE_PREFIX in cmd/desktop/rsrc cmd/launcher/rsrc; do
        echo "Running: go-winres make --arch ${ARCH} --out ${RESOURCE_PREFIX}"
        go-winres make --arch "${ARCH}" --out "${RESOURCE_PREFIX}" || return 1

        if [ ! -f "${RESOURCE_PREFIX}_windows_${ARCH}.syso" ]; then
            echo -e "${RED}✗ Failed to generate Windows resources: ${RESOURCE_PREFIX}${NC}"
            return 1
        fi
    done
    echo -e "${GREEN}✓ Windows resources generated for Desktop and Launcher${NC}"
}

# cleanWindowsResources 清理 Windows 资源文件
cleanWindowsResources() {
    rm -f cmd/desktop/rsrc_windows_*.syso cmd/launcher/rsrc_windows_*.syso
    rm -rf winres
}

# checkMacOSDeps 检查macOS构建环境
checkMacOSDeps() {
    if [[ "$OSTYPE" == "darwin"* ]]; then
        echo -e "${GREEN}✓ Building on macOS${NC}"
        export CGO_ENABLED=1
    else
        echo -e "${YELLOW}╔════════════════════════════════════════════════════════════╗${NC}"
        echo -e "${YELLOW}║  macOS 交叉编译不支持                                      ║${NC}"
        echo -e "${YELLOW}║  Wails 需要 CGO 调用 macOS 原生框架（Cocoa/WebKit）        ║${NC}"
        echo -e "${YELLOW}║  请在 macOS 机器上构建，或使用 GitHub Actions              ║${NC}"
        echo -e "${YELLOW}╚════════════════════════════════════════════════════════════╝${NC}"
        return 1
    fi
}

# 安装前端依赖（当 @wailsio/runtime 版本变化时自动重新安装）
echo -e "${YELLOW}Checking frontend dependencies...${NC}"
EXPECTED_WAILS_RUNTIME=$(node -p "require('./frontend/package.json').dependencies['@wailsio/runtime']" 2>/dev/null || echo "")
INSTALLED_WAILS_RUNTIME=$(node -p "require('./frontend/node_modules/@wailsio/runtime/package.json').version" 2>/dev/null || echo "")
if [ ! -d "frontend/node_modules" ] || [ "$EXPECTED_WAILS_RUNTIME" != "$INSTALLED_WAILS_RUNTIME" ]; then
    echo -e "${YELLOW}Installing frontend dependencies (expected @wailsio/runtime=${EXPECTED_WAILS_RUNTIME}, installed=${INSTALLED_WAILS_RUNTIME})...${NC}"
    npm install --prefix frontend
else
    echo "Frontend dependencies up to date (@wailsio/runtime=${INSTALLED_WAILS_RUNTIME}), skipping..."
fi

# 发布构建使用已提交的绑定，避免在 CI 中编译完整的 Wails CLI。
if [ ! -d "frontend/bindings" ]; then
    echo -e "${RED}Error: frontend/bindings is required${NC}"
    echo "Regenerate it with: wails3 generate bindings -clean=true ./cmd/desktop"
    exit 1
fi
echo -e "${GREEN}✓ Using frontend/bindings${NC}"

# 构建前端（在 bindings 准备完成之后）
echo -e "${YELLOW}Building frontend...${NC}"
npm run build --prefix frontend

# 创建输出目录
mkdir -p "${OUTPUT_DIR}"

# 解析平台列表
IFS=',' read -ra PLATFORM_ARRAY <<< "$PLATFORMS"

# 构建每个平台
for PLATFORM in "${PLATFORM_ARRAY[@]}"; do
    # 解析平台和架构
    IFS='/' read -r OS ARCH <<< "$PLATFORM"
    
    echo ""
    echo -e "${GREEN}========================================${NC}"
    echo -e "${GREEN}Building for ${OS}/${ARCH}${NC}"
    echo -e "${GREEN}========================================${NC}"
    
    # 根据平台检查依赖
    case "$OS" in
        linux)
            installLinuxDeps
            ;;
        windows)
            installWindowsDeps
            generateWindowsResources "${ARCH}"
            ;;
        darwin)
            if ! checkMacOSDeps; then
                echo -e "${YELLOW}Skipping macOS build${NC}"
                continue
            fi
            ;;
    esac
    
    # Local builds use a stable path. Release builds retain platform and version
    # in the filename so multi-platform artifacts cannot overwrite each other.
    if [ "${RELEASE_ARTIFACTS:-false}" = "true" ]; then
        OUTPUT_NAME="signal_desktop-${BUILD_VERSION}-${OS}-${ARCH}"
        LAUNCHER_NAME="beagle-signal.launcher-${BUILD_VERSION}-${OS}-${ARCH}"
        if [ "$OS" = "windows" ]; then
            OUTPUT_NAME="${OUTPUT_NAME}.exe"
            LAUNCHER_NAME="${LAUNCHER_NAME}.exe"
            BUILD_OUTPUT="${OUTPUT_DIR}/${OUTPUT_NAME}"
        elif [ "$OS" = "darwin" ]; then
            OUTPUT_NAME="${OUTPUT_NAME}.zip"
            BUILD_OUTPUT="${OUTPUT_DIR}/signal_desktop-${BUILD_VERSION}-${OS}-${ARCH}"
        else
            BUILD_OUTPUT="${OUTPUT_DIR}/${OUTPUT_NAME}"
        fi
    elif [ "$OS" = "windows" ]; then
        OUTPUT_NAME="awecloud-signaling-desktop.exe"
        LAUNCHER_NAME="beagle-signal.launcher.exe"
        BUILD_OUTPUT="${OUTPUT_DIR}/${OUTPUT_NAME}"
    elif [ "$OS" = "darwin" ]; then
        OUTPUT_NAME="awecloud-signaling-desktop.zip"
        LAUNCHER_NAME="beagle-signal.launcher"
        BUILD_OUTPUT="${OUTPUT_DIR}/awecloud-signaling-desktop"
    else
        OUTPUT_NAME="awecloud-signaling-desktop"
        LAUNCHER_NAME="beagle-signal.launcher"
        BUILD_OUTPUT="${OUTPUT_DIR}/${OUTPUT_NAME}"
    fi
    
    # 构建 ldflags
    LDFLAGS="-w -s"
    # Windows: 添加 -H windowsgui 隐藏控制台窗口
    if [ "$OS" = "windows" ]; then
        LDFLAGS="${LDFLAGS} -H windowsgui"
    fi
    # 注入版本信息到 version 包
    LDFLAGS="${LDFLAGS} -X 'github.com/open-beagle/awecloud-signaling-desktop/internal/version.Version=${BUILD_VERSION}'"
    LDFLAGS="${LDFLAGS} -X 'github.com/open-beagle/awecloud-signaling-desktop/internal/version.GitCommit=${GIT_COMMIT}'"
    LDFLAGS="${LDFLAGS} -X 'github.com/open-beagle/awecloud-signaling-desktop/internal/version.BuildTime=${COMMIT_TIME}'"
    LDFLAGS="${LDFLAGS} -X 'github.com/open-beagle/awecloud-signaling-desktop/internal/version.BuildNumber=${BUILD_NUMBER}'"
    LDFLAGS="${LDFLAGS} -X 'github.com/open-beagle/awecloud-signaling-desktop/internal/version.InternalDevBuild=${INTERNAL_DEV_BUILD}'"
    if [ -n "${BUILD_ADDRESS}" ]; then
        LDFLAGS="${LDFLAGS} -X 'github.com/open-beagle/awecloud-signaling-desktop/internal/config.buildAddress=${BUILD_ADDRESS}'"
    fi
    
    # 设置环境变量
    export GOOS="${OS}"
    export GOARCH="${ARCH}"
    
    # Windows 不需要 CGO
    if [ "$OS" = "windows" ]; then
        export CGO_ENABLED=0
    else
        export CGO_ENABLED=1
    fi
    
    # 执行构建 App
    echo "Building App for ${OS}/${ARCH}: ${BUILD_OUTPUT}"
    go build -tags production -trimpath -ldflags "${LDFLAGS}" -o "${BUILD_OUTPUT}" ./cmd/desktop

    # 执行构建 Launcher
    LAUNCHER_OUTPUT="${OUTPUT_DIR}/${LAUNCHER_NAME}"
    echo "Building Launcher for ${OS}/${ARCH}: ${LAUNCHER_OUTPUT}"
    go build -tags production -trimpath -ldflags "${LDFLAGS}" -o "${LAUNCHER_OUTPUT}" ./cmd/launcher
    
    # 检查构建结果
    if [ -f "${BUILD_OUTPUT}" ]; then
        echo -e "${GREEN}✓ Build successful: ${BUILD_OUTPUT}${NC}"
        
        # Windows: 清理资源文件
        if [ "$OS" = "windows" ]; then
            cleanWindowsResources
        fi
        
        # macOS: 打包为 .app.zip
        if [ "$OS" = "darwin" ]; then
            echo -e "${YELLOW}Packaging macOS .app bundle...${NC}"
            
            APP_BUNDLE_NAME="Signal Desktop.app"
            ZIP_NAME="${OUTPUT_NAME}"
            
            # 创建 .app 目录结构
            rm -rf "${OUTPUT_DIR}/${APP_BUNDLE_NAME}"
            mkdir -p "${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/MacOS"
            mkdir -p "${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/Resources"
            
            # 复制可执行文件
            cp "${BUILD_OUTPUT}" "${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/MacOS/awecloud-signaling-desktop"
            
            # 创建 Info.plist
            cat > "${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/Info.plist" << EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleName</key>
    <string>Signal Desktop</string>
    <key>CFBundleExecutable</key>
    <string>awecloud-signaling-desktop</string>
    <key>CFBundleIdentifier</key>
    <string>com.awecloud.signaling.desktop</string>
    <key>CFBundleVersion</key>
    <string>${MACOS_BUNDLE_VERSION}</string>
    <key>CFBundleShortVersionString</key>
    <string>${MACOS_MARKETING_VERSION}</string>
    <key>SignalBuildLabel</key>
    <string>${BUILD_VERSION}</string>
    <key>CFBundleIconFile</key>
    <string>iconfile</string>
    <key>LSMinimumSystemVersion</key>
    <string>10.13.0</string>
    <key>NSHighResolutionCapable</key>
    <true/>
    <key>NSHumanReadableCopyright</key>
    <string>Copyright © 2025 AWECloud. All rights reserved.</string>
</dict>
</plist>
EOF
            
            # 复制图标（如果存在）
            if [ -f "build/darwin/icons.icns" ]; then
                cp "build/darwin/icons.icns" "${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/Resources/iconfile.icns"
            elif [ -f "build/appicon.png" ]; then
                cp "build/appicon.png" "${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/Resources/iconfile.png"
            fi

            # Both local candidates and formal macOS releases must carry the
            # version-matched helper used by the installer and repair action.
            BRIDGE_RESOURCES="${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/Resources/https-bridge"
            mkdir -p "${BRIDGE_RESOURCES}"
            bash "./scripts/build-macos-https-bridge.sh" "${BRIDGE_RESOURCES}/com.open-beagle.signal-https-bridge" > /dev/null
            if [ "$MACOS_FORMAL_RELEASE" = true ]; then
                codesign --force --options runtime --timestamp --sign "$MACOS_APP_SIGNING_IDENTITY" "${BRIDGE_RESOURCES}/com.open-beagle.signal-https-bridge"
            else
                codesign --force --sign - "${BRIDGE_RESOURCES}/com.open-beagle.signal-https-bridge"
            fi
            cp "./packaging/macos/com.open-beagle.signal-https-bridge.plist" "${BRIDGE_RESOURCES}/com.open-beagle.signal-https-bridge.plist"
            install -m 0755 "./packaging/macos/repair-https-bridge.sh" "${BRIDGE_RESOURCES}/repair-https-bridge.sh"

            MAC_UPDATER="${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/Resources/signal-mac-updater"
            go build -trimpath -ldflags "-w -s -X github.com/open-beagle/awecloud-signaling-desktop/internal/version.InternalDevBuild=${INTERNAL_DEV_BUILD}" -o "${MAC_UPDATER}" ./cmd/macupdater
            if [ "$MACOS_FORMAL_RELEASE" = true ]; then
                codesign --force --options runtime --timestamp --sign "$MACOS_APP_SIGNING_IDENTITY" "${MAC_UPDATER}"
            else
                codesign --force --sign - "${MAC_UPDATER}"
            fi
            
            # 创建 PkgInfo 文件
            echo -n "APPL????" > "${OUTPUT_DIR}/${APP_BUNDLE_NAME}/Contents/PkgInfo"
            
            # Sign nested code first, then the enclosing App. Never silently
            # downgrade a formal distribution to ad-hoc signing.
            if [ "$MACOS_FORMAL_RELEASE" = true ]; then
                codesign --force --options runtime --timestamp --sign "$MACOS_APP_SIGNING_IDENTITY" "${OUTPUT_DIR}/${APP_BUNDLE_NAME}"
            else
                echo -e "${YELLOW}Applying local ad-hoc signature...${NC}"
                codesign --force --sign - "${OUTPUT_DIR}/${APP_BUNDLE_NAME}"
            fi
            codesign --verify --deep --strict "${OUTPUT_DIR}/${APP_BUNDLE_NAME}"

            # 使用 pushd/popd 替代 cd 来避免目录切换问题
            pushd "${OUTPUT_DIR}" > /dev/null
            zip -r "${ZIP_NAME}" "${APP_BUNDLE_NAME}"
            popd > /dev/null
            
            # 清理 .app 目录和原始二进制文件
            rm -rf "${OUTPUT_DIR}/${APP_BUNDLE_NAME}"
            rm -f "${BUILD_OUTPUT}"
            
            echo -e "${GREEN}✓ Output: ${OUTPUT_DIR}/${ZIP_NAME}${NC}"
            FILE_SIZE=$(ls -lh "${OUTPUT_DIR}/${ZIP_NAME}" | awk '{print $5}')
            echo "  File size: ${FILE_SIZE}"
        else
            # 非 macOS: 复制到输出目录并重命名
            if [ "${BUILD_OUTPUT}" != "${OUTPUT_DIR}/${OUTPUT_NAME}" ]; then
                cp "${BUILD_OUTPUT}" "${OUTPUT_DIR}/${OUTPUT_NAME}"
            fi
            echo -e "${GREEN}✓ Output: ${OUTPUT_DIR}/${OUTPUT_NAME}${NC}"
            # 显示文件大小
            FILE_SIZE=$(ls -lh "${OUTPUT_DIR}/${OUTPUT_NAME}" | awk '{print $5}')
            echo "  File size: ${FILE_SIZE}"
        fi
    else
        echo -e "${RED}✗ Build failed for ${OS}/${ARCH}${NC}"
        echo -e "${RED}Expected output: ${BUILD_OUTPUT}${NC}"
        ls -la "${OUTPUT_DIR}/" 2>/dev/null || echo "Output directory not found"
        exit 1
    fi
done

echo ""
echo -e "${GREEN}========================================${NC}"
echo -e "${GREEN}All builds completed successfully!${NC}"
echo -e "${GREEN}========================================${NC}"
echo ""
echo "Output directory: ${OUTPUT_DIR}/"
ls -lh "${OUTPUT_DIR}/"
