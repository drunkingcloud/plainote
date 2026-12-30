# Plainote 工程架构与双端构建指南

> 最后更新：2026-12-30（对应版本 v0.9.1）

---

## 1. 目录结构

```text
plainote/
  go.mod                        Go 1.23+，零外部第三方依赖
  .github/workflows/
    release.yml                 推送 v* Tag 自动跑测、编译 Windows/Android/扩展并发布 Release
  core/                         双端共享核心包（纯 Go 零外部依赖）
    model.go                    数据结构（Message/VaultMeta/VaultConfig/SyncBase 等）
    format.go                   Markdown v2 解析、序列化、标签/待办/引用状态机
    vault.go                    单库内存增量缓存（含 rev 级缓存）、原子写、换边落盘、30 天清理与墓碑
    merge.go                    2-way / 3-way 消息合并、墓碑应用、zip 备份导入导出
    manager.go                  多库注册表、并发 opened 池、VaultKey 路由与安全护栏
    secrets.go                  本机私有凭据存储（secrets.json，mode 0600）
    sync_transport.go           可插拔传输接口（WebDAV 首发，后续可插 S3/R2）
    webdav.go                   纯 Go WebDAV 客户端（坚果云/群晖/Nextcloud 适配）
    sync_engine.go              单清单增量 + 三方消息级同步引擎
    e2ee.go                     零依赖端到端加密核心（PBKDF2-HMAC-SHA256 + AES-256-GCM PLNE1）
    e2ee_handlers.go            Joplin 风格 E2EE 状态与启用/解锁/改密/停用 HTTP 接口
    pairing.go                  4 位临时 PIN 加密的跨设备同步配对码编解码
    updater.go                  应用内版本检查（latest.json）与 Windows 原地热替换核心
    updater_windows.go          Windows 独立控制台拉起（CREATE_NEW_CONSOLE）与 PID 退出等待
    updater_other.go            非 Windows 平台构建桩与进程退出等待
    clipper.go                  本地 Host/Origin 防护中间件、Markdown 剪藏清洗与 /api/clip 接口
    mcp.go                      内置零依赖 MCP Server（JSON-RPC 2.0 stdio，双模自动适配 + 12 个白名单工具）
    server.go                   HTTP API、严格库路由（X-Plainote-Strict-Vault）、防抖自动同步、SSE 热重载
    ui.html                     响应式双端界面（内嵌进二进制）
    favicon.png                 64x64 网页图标（内嵌进二进制）
    *_test.go                   核心/同步/性能/E2EE/配对码/剪藏/MCP/自更新全套自动化测试
  cmd/
    plainote-win/               Windows 单文件入口（固定端口 19527、单实例、-mcp/-read-only、-replace-pid、PowerShell 选目录）
    plainote-android-bin/       Android 无头 Go 核心入口（含 Android CA 证书与 DNS 适配）
  chrome-extension/             Chrome / Edge Manifest V3 划词剪藏扩展（零构建依赖）
  android/
    app/src/main/
      AndroidManifest.xml       com.plainote.app，MANAGE_EXTERNAL_STORAGE + ACTION_SEND + REQUEST_INSTALL_PACKAGES
      java/com/plainote/app/
        MainActivity.java       权限引导、WindowInsets 安全区、启动 libplainotecore.so、WebView 桥接、应用内安装
        ApkFileProvider.java    应用内覆盖升级 APK 的 ContentProvider
      res/mipmap-*/ic_launcher.png              多分辨率 Icon P Monogram 桌面图标
    build_apk.sh                离线确定性 APK 构建与签名脚本（无需下载 Gradle/Maven）
  scripts/
    gen_win_icon.py             生成多尺寸 plainote.ico 与 amd64 COFF .syso 资源
    decrypt_e2ee.py             独立离线 E2EE 应急解密脚本
  assets/
    icon-p-monogram.jpg         正式图标原图
    plainote.ico                Windows 多尺寸图标
  dist/                         编译产物（.gitignore 忽略，不进 Git）
```

---

## 2. 双端共享核心运行原理

### Windows 端
- `cmd/plainote-win` 编译为纯 Go 单文件 `.exe`（`CGO_ENABLED=0`，无运行时依赖）。
- 启动时优先监听 `127.0.0.1:19527`（冲突顺延 `19528–19531`，最后回退随机端口；支持 `-port` 指定），并自动打开系统默认浏览器；通过 `%APPDATA%\Plainote\instance.url` 实现单实例防多开。
- 文件夹选择器通过无 CGO 的 PowerShell `System.Windows.Forms.FolderBrowserDialog` 调用系统原生弹窗。
- **应用内原地自更新**：旧进程替换 `.exe` 后，通过 `CREATE_NEW_CONSOLE` 拉起新版并透传 `-replace-pid=<旧PID>`，随后删除 `instance.url` 并退出；新版收到 `-replace-pid` 后跳过单实例拦截，等待旧进程彻底退出释放 `19527` 端口与 `.old` 文件锁，再清理 `.old` 并正常接管端口。
- **内置 MCP Server**：支持 `Plainote.exe -mcp`（可选 `-read-only`）以 JSON-RPC 2.0 stdio 模式运行，不占端口不弹浏览器；自动探测 `instance.url` 在桌面端在线时走 HTTP 严格库代理（联动 SSE 与 WebDAV 自动同步），离线时直接操作本地 `VaultManager`。

### Android 端
- `cmd/plainote-android-bin` 以 `CGO_ENABLED=0 GOOS=linux` 分别交叉编译 `arm64-v8a`、`armeabi-v7a`、`x86_64` 静态 ELF，伪装为 `jniLibs/<abi>/libplainotecore.so`（配合 `android:extractNativeLibs="true"`，符合 Android 10+ W^X 执行规范）。
- **Android HTTPS WebDAV 适配**：
  - `MainActivity` 启动前通过 `ConnectivityManager` 读取系统 DNS IP，以 `-dns` 参数传给 Go 核心；Go 核心设置 `net.DefaultResolver`（优先系统 DNS + `223.5.5.5` / `119.29.29.29` / `8.8.8.8` 兜底），解决 Android 无 `/etc/resolv.conf` 的问题。
  - Go 核心启动时自动探测 `/apex/com.android.conscrypt/cacerts` 或 `/system/etc/security/cacerts` 并设置 `SSL_CERT_DIR`，解决 TLS 根证书校验问题。
- **Android 15 适配与原生桥接**：接入 `WindowInsets` 安全区留白并与明暗主题联动状态栏/导航栏颜色；通过 `PlainoteNative` 提供目录选择、zip 导出、剪贴板复制、系统 `ACTION_SEND` 文本分享接收以及 `ApkFileProvider` 应用内下载校验与覆盖安装。

---

## 3. 构建与发布命令

### 自动发版（推荐）
同步更新 `core/updater.go`、`android/app/src/main/AndroidManifest.xml`、`chrome-extension/manifest.json` 版本号以及 `docs/CHANGELOG.md` / `docs/ROADMAP.md` 后，推送 `v*` Git Tag 即可触发 `.github/workflows/release.yml` 自动跑测、打包 Windows `.exe`、Android 签名 `.apk`、`Plainote-chrome-clipper.zip` 与 `latest.json` 并发布 GitHub Release。

### 本地手动构建

```bash
# 1. 跑全量测试
go test -v ./...

# 2. 更新 Windows 图标（仅换图标时需要）
python3 scripts/gen_win_icon.py

# 3. 编译 Windows 单文件 exe
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" \
  -o dist/Plainote-windows-amd64.exe ./cmd/plainote-win

# 4. 编译 Android 三架构 Go 核心
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" \
  -o android/app/src/main/jniLibs/arm64-v8a/libplainotecore.so ./cmd/plainote-android-bin
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -ldflags="-s -w" \
  -o android/app/src/main/jniLibs/armeabi-v7a/libplainotecore.so ./cmd/plainote-android-bin
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" \
  -o android/app/src/main/jniLibs/x86_64/libplainotecore.so ./cmd/plainote-android-bin

# 5. 构建并签名 Android APK（使用固定密钥 dist/plainote-release.jks）
bash android/build_apk.sh
```

> **签名密钥须知**：`dist/plainote-release.jks` 不提交进 Git，请单独妥善备份。后续升级 APK 时只需递增 `AndroidManifest.xml` 中的 `android:versionCode` 并沿用同一把密钥，手机即可直接覆盖安装不丢数据。
