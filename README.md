# Plainote

> 纯文本、文件即真源、聊天式日记笔记软件（Windows + Android 双端自用，内置 Chrome 剪藏扩展与零依赖 MCP Server）。

Plainote 使用 **Go 零依赖共享核心**，将每天的笔记直接保存为普通文件夹里的 `yyyy-MM-dd.md` Markdown 文件，主打轻量、长久可读与本地优先：

- **纯文本与多库隔离**：Markdown v2 锚点格式、多标签页并排打开多库、顶部一键快切、回复引用跳转、换边落盘、30 天回收站与墓碑。
- **WebDAV 增量同步 + 端到端加密（E2EE）**：单清单增量三方消息级合并、4 位 PIN 加密跨设备配对码、Joplin 风格 AES-256-GCM 端到端加密（附独立离线解密脚本 `scripts/decrypt_e2ee.py`）。
- **应用内一键升级**：GitHub Actions 自动构建与发布，Windows 原地热替换自动重启、Android 应用内校验覆盖安装。
- **Chrome / Edge 划词剪藏**：`chrome-extension/` 零配置直连本地 `127.0.0.1:19527`，自动清洗 Markdown 围栏与来源链接。
- **内置零依赖 MCP Server（`-mcp`）**：12 个安全白名单工具（只读检索 + 可逆笔记操作/防覆盖备份/新建库/安全合并同步），彻底隔离高危操作，双模自动适配在线桌面端与离线直连。

## AI 客户端接入（MCP Server）

在 Claude Desktop / Claude Code / Cursor / Windsurf / Command Code 等支持 MCP 的客户端中添加（将路径替换为本机实际存放的 Release 文件路径）：

```json
{
  "mcpServers": {
    "plainote": {
      "type": "stdio",
      "command": "C:\\Path\\To\\Plainote-windows-amd64.exe",
      "args": ["-mcp"]
    }
  }
}
```

- **只读模式**：若只需 AI 检索而不允许写入，将 `args` 改为 `["-mcp", "-read-only"]` 或 `["mcp", "readonly"]`。
- **无短横线子命令别名（CLI 友好）**：同时支持 `["mcp"]` 与 `["mcp", "readonly"]`（`main` 分支已支持，下个版本生效），可避免部分 CLI 客户端在使用 `add ... -- <exe> -mcp` 时误吞 `-` 开头参数；当前 `v0.9.1` 建议直接编辑 JSON 配置（无 UTF-8 BOM）或使用 `add-json`。
- **连通验证**：可先运行 `Plainote-windows-amd64.exe -h` 核对参数；向 `-mcp` 进程 `stdin` 发送 JSON-RPC `initialize` → `notifications/initialized` → `tools/list`，预期返回 `serverInfo.name = "Plainote"` 与 12 个安全白名单工具（`-read-only` 模式下为 4 个只读工具）。

## 核心文档

- [产品与数据格式规格（SPEC）](docs/SPEC.md) — 数据格式 v2、多库规则、WebDAV/E2EE 同步协议、剪藏与 MCP 安全边界的唯一真相源
- [工程架构与构建指南（ARCHITECTURE）](docs/ARCHITECTURE.md) — 代码布局、双端运行机制、自更新/MCP 原理与打包命令
- [版本变更记录（CHANGELOG）](docs/CHANGELOG.md) — 每次发版的改动、Git Tag 与 Android `versionCode` 追踪
- [问题清单与迭代计划（ROADMAP）](docs/ROADMAP.md) — 已修问题、边界备忘与后续路线图
- [踩坑记录与工程红线（PITFALLS）](docs/PITFALLS.md) — 格式、自更新、MCP、Android、WebDAV/E2EE 与发版防回归清单

## 快速验证与构建

```bash
# 运行全部核心、同步、E2EE、剪藏、MCP 与自更新测试
go test -v ./...

# 生成 Windows 图标资源（.ico + .syso）
python3 scripts/gen_win_icon.py

# 编译 Windows 单文件
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/Plainote-windows-amd64.exe ./cmd/plainote-win

# 编译 Android 签名 APK（需 ANDROID_HOME）
bash android/build_apk.sh
```
