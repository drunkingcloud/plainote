# Plainote

> 纯文本、文件即真源、聊天式日记笔记软件（Windows + Android 双端自用）。

Plainote 使用 **Go 零依赖共享核心**，将每天的笔记直接保存为普通文件夹里的 `yyyy-MM-dd.md` Markdown 文件，支持多库隔离、多标签页并排打开、顶部一键快切、引用跳转、换边落盘以及 WebDAV 单清单增量三方同步。

## 核心文档

- [产品与数据格式规格（SPEC）](docs/SPEC.md) — 数据格式 v2、多库规则与 WebDAV 同步协议的唯一真相源
- [工程架构与构建指南（ARCHITECTURE）](docs/ARCHITECTURE.md) — 代码布局、双端运行机制、图标嵌入与签名打包命令
- [版本变更记录（CHANGELOG）](docs/CHANGELOG.md) — 每次发版的改动、Git Tag 与 Android `versionCode` 追踪
- [问题清单与迭代计划（ROADMAP）](docs/ROADMAP.md) — 已修问题、边界备忘与后续路线图

## 快速验证与构建

```bash
# 运行全部核心与 WebDAV 集成测试
go test -v ./...

# 生成 Windows 图标资源（.ico + .syso）
python3 scripts/gen_win_icon.py

# 编译 Windows 单文件
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/Plainote-windows-amd64.exe ./cmd/plainote-win

# 编译 Android 签名 APK（需 ANDROID_HOME）
bash android/build_apk.sh
```
