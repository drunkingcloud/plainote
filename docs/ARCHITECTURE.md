# Plainote 工程架构与双端构建指南

> 最后更新：2026-12-29（对应版本 v0.5.2）

---

## 1. 目录结构

```text
plainote/
  go.mod                        Go 1.23+，零外部第三方依赖
  core/                         双端共享核心包
    model.go                    数据结构（Message/VaultMeta/VaultConfig/SyncBase 等）
    format.go                   Markdown v2 解析、序列化、标签/待办/引用状态机
    vault.go                    单库内存增量缓存、原子写、换边落盘、30 天清理与墓碑
    merge.go                    2-way / 3-way 消息合并、墓碑应用、zip 备份导入导出
    manager.go                  多库注册表、并发 opened 池、VaultKey 路由与安全护栏
    secrets.go                  本机私有凭据存储（secrets.json，mode 0600）
    sync_transport.go           可插拔传输接口（WebDAV 首发，后续可插 S3/R2）
    webdav.go                   纯 Go WebDAV 客户端（坚果云/群晖/Nextcloud 适配）
    sync_engine.go              单清单增量 + 三方消息级同步引擎
    server.go                   HTTP API、按库防抖自动同步、精准 SSE 热重载
    ui.html                     响应式双端界面（内嵌进二进制）
    favicon.png                 64x64 网页图标（内嵌进二进制）
    core_test.go                格式/多库/并发路由/兜底清理回归测试
    sync_test.go                内置 Mock WebDAV 服务器端到端集成测试
  cmd/
    plainote-win/               Windows 单文件入口（防多开 + PowerShell 原生选目录 + .syso 图标）
    plainote-android-bin/       Android 无头 Go 核心入口（含 Android CA 证书与 DNS 适配）
  android/
    app/src/main/
      AndroidManifest.xml       com.plainote.app，MANAGE_EXTERNAL_STORAGE + ACTION_SEND
      java/com/plainote/app/MainActivity.java   权限引导、启动 libplainotecore.so、WebView 桥接
      res/mipmap-*/ic_launcher.png              多分辨率 Icon P Monogram 桌面图标
    build_apk.sh                离线确定性 APK 构建与签名脚本（无需下载 Gradle/Maven）
  scripts/
    gen_win_icon.py             生成多尺寸 plainote.ico 与 amd64 COFF .syso 资源
  assets/
    icon-p-monogram.jpg         正式图标原图
    plainote.ico                Windows 多尺寸图标
  dist/                         编译产物（.gitignore 忽略，不进 Git）
```

---

## 2. 双端共享核心运行原理

### Windows 端
- `cmd/plainote-win` 编译为纯 Go 单文件 `.exe`（`CGO_ENABLED=0`，无运行时依赖）。
- 启动时监听 `127.0.0.1:0` 并自动打开系统默认浏览器；通过 `%APPDATA%\Plainote\instance.url` 实现单实例防多开。
- 文件夹选择器通过无 CGO 的 PowerShell `System.Windows.Forms.FolderBrowserDialog` 调用系统原生弹窗。

### Android 端
- `cmd/plainote-android-bin` 以 `CGO_ENABLED=0 GOOS=linux` 分别交叉编译 `arm64-v8a`、`armeabi-v7a`、`x86_64` 静态 ELF，伪装为 `jniLibs/<abi>/libplainotecore.so`（配合 `android:extractNativeLibs="true"`，符合 Android 10+ W^X 执行规范）。
- **Android HTTPS WebDAV 适配**：
  - `MainActivity` 启动前通过 `ConnectivityManager` 读取系统 DNS IP，以 `-dns` 参数传给 Go 核心；Go 核心设置 `net.DefaultResolver`（优先系统 DNS + `223.5.5.5` / `119.29.29.29` / `8.8.8.8` 兜底），解决 Android 无 `/etc/resolv.conf` 的问题。
  - Go 核心启动时自动探测 `/apex/com.android.conscrypt/cacerts` 或 `/system/etc/security/cacerts` 并设置 `SSL_CERT_DIR`，解决 TLS 根证书校验问题。
- `MainActivity` 通过 `JavascriptInterface`（`PlainoteNative`）提供目录选择、zip 导出、剪贴板复制，并接收系统 `ACTION_SEND` 文本分享。

---

## 3. 构建与发布命令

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
