# Plainote 项目开发纪律（仅对本仓库生效）

> 本文件随 Plainote 仓库版本控制，仅在当前项目内生效，不污染全局配置。

## 1. 开工前必读
动手改代码前，先快速阅读以下活文档了解全貌，**不要猜测实现**：
- `docs/SPEC.md` — 产品与数据格式规格（唯一真相源）
- `docs/ARCHITECTURE.md` — 工程架构与双端构建
- `docs/PITFALLS.md` — 历史踩坑记录与工程红线
- `docs/CHANGELOG.md` — 版本变更历史
- `docs/ROADMAP.md` — 问题追踪与迭代计划

## 2. 不可妥协的工程红线
1. **`core/` 保持纯 Go 零外部第三方依赖**（`go.mod` 不引入外部包）。
2. **专注纯文本，不做多媒体**（照片/视频/语音管理、账号云服务、计费等均不做）。
3. **凭据与密钥永不进 Git / 永不进库目录**：`dist/plainote-release.jks`、`secrets.json`、WebDAV/E2EE 密码严禁提交或随库同步。
4. **外部写入口严禁静默串库**：Chrome 剪藏、MCP Server 等必须走严格 `vaultKey` 校验，且只暴露安全/可逆操作。
5. **`-mcp` 模式 `stdout` 绝对洁净**：仅输出 JSON-RPC 2.0 报文，所有日志走 `stderr`。

## 3. 每轮代码改动后必做清单
1. **跑全量测试**：执行 `go test -count=1 ./...` 确保全绿；若涉及 Windows 平台代码或构建标签，额外执行 `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./cmd/plainote-win` 校验交叉编译。
2. **同步更新迭代文档**：更新 `docs/CHANGELOG.md` 与 `docs/ROADMAP.md`。
3. **同步更新规格与架构文档**：若改动涉及数据格式、同步/E2EE 协议、HTTP/MCP 接口、安全边界或目录结构，同步更新 `docs/SPEC.md`、`docs/ARCHITECTURE.md` 及 `README.md`。
4. **沉淀踩坑记录**：若排查或修复了隐蔽问题、竞态、平台差异或新增工程红线，补充到 `docs/PITFALLS.md`。

## 4. 发版前必做清单（仅在用户明确要求发版时执行）
1. **同步更新 3 处版本号**：
   - `core/updater.go`（`AppVersion`、`AppVersionCode` 递增）
   - `android/app/src/main/AndroidManifest.xml`（`android:versionName`、`android:versionCode` 递增）
   - `chrome-extension/manifest.json`（`version`）
2. **定稿文档版本**：将 `docs/CHANGELOG.md` 和 `docs/ROADMAP.md` 版本号与 Tag 对齐。
3. **干净提交并推送 Tag**：检查 `git status` 确认无 `.jks` 或临时产物，提交至 `main` 并推送 `v*` Tag 触发 `.github/workflows/release.yml` 自动构建发布。
