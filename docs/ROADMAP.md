# Plainote 问题追踪与迭代计划（ROADMAP）

> 最后更新：2026-12-30（对应版本 v0.9.3）

---

## 已解决的问题与需求

- [x] 格式补强 v2（16 位 ID、编辑元数据、换边状态落盘、代码块与标签边界）
- [x] 纯文本聚焦（去除照片/语音多媒体上传与播放依赖，宽容保留旧文本）
- [x] WebDAV 模块化同步引擎（单清单增量、三方消息级合并、坚果云/NAS/Nextcloud 适配、本地凭据隔离）
- [x] 正式更名 Plainote 并设计应用 Icon P Monogram（Android 图标 + 网页 Favicon + Windows `.exe` 图标）
- [x] 单进程多库并发打开（Windows 多标签并排）+ 双端顶部一键快切
- [x] 修复 Windows 换目录升级 `.exe` 导致初始出现双库与「路径失效」幽灵项的问题
- [x] 完成 30,000 条大库压测并上线 `rev` 级内存缓存（筛选 10.9ms / 全文搜索 34ms）
- [x] 完成端到端浏览器实测（8/8 PASS），修复换边误标「已编辑」与清筛选搜索框残留问题
- [x] 上线 Joplin 风格按库端到端加密（AES-256-GCM + PBKDF2-600k + 主密钥分离 + 离线解密脚本）
- [x] 上线 GitHub Releases + Actions 自动发版与 Windows/Android 双端应用内一键原地升级
- [x] 修复 Android 15 状态栏重叠、上线 PIN 加密跨设备配对码、支持采纳远端 `vaultId` 与前台自动拉取
- [x] 上线 Chrome 网页划词剪藏扩展（`chrome-extension/`）与本地固定端口发现、`/api/clip` 严格库路由与 Host/Origin 安全边界
- [x] 上线内置零依赖 MCP Server（`Plainote-windows-amd64.exe -mcp` / `mcp` / `mcp readonly`）：12 个安全白名单工具、双模在线/离线自动适配、严格库校验与防覆盖备份导出
- [x] 修复 Windows 原地自更新后因单实例检测与父控制台继承导致新版未能自动启用的问题（`-replace-pid` + `CREATE_NEW_CONSOLE` + 端口平滑接管）
- [x] 升级双端独立大弹窗笔记编辑器（软键盘安全布局 + 未保存防误丢）、支持 Windows/Android 双击笔记直接编辑、移除操作栏冗余 `⇄` 换边按钮并适配 Android 返回键优先关弹窗

---

## 已知边界与使用备忘

1. **Windows 图标缓存**：用新版 `.exe` 覆盖同名旧文件时，资源管理器可能短暂缓存旧空白图标，改名或刷新桌面即可显示。
2. **坚果云免费版限流**：每月上传 1GB / 下载 3GB、每 30 分钟 600 次请求；Plainote 已采用单清单增量（无变化仅 1 次 GET），建议自动同步延迟保持在 15–60 秒之间。
3. **Android 覆盖升级**：必须使用同一把 `plainote-release.jks` 签名，且 `versionCode` 递增。

---

## 待评估 / 后续迭代（按优先级）

- [ ] **坚果云 / NAS 真实设备同步联调**：根据实测反馈微调 WebDAV 超时、重试与错误提示细节。
- [ ] **Android 后台同步（WorkManager）**：App 切后台或锁屏后定时低频同步，减少打开 App 后的等待。
- [ ] **冲突可视化解决界面**：目前冲突副本保存在 `conflicts/`，后续可在界面内直接对比左右差异并一键「保留本地 / 采纳对方 / 合并保留两条」。
- [ ] **Windows 轻量原生壳（可选）**：如需系统托盘常驻、全局快捷键速记（如 `Alt+Space` 呼出），可在现有 Go 核心上套极薄的 WebView2 窗口壳。
- [ ] **S3 / Cloudflare R2 传输后端（远期）**：实现 `core.Transport` 接口即可接入，同步引擎与界面零改动。
