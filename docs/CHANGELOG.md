# Plainote 版本变更记录（CHANGELOG）

每次发版出包时同步追加本文件并打 Git Tag。

---

## v0.9.3（2026-12-30）— `tag: v0.9.3` / Android `versionCode=12`

### 改进：大弹窗笔记编辑、双端双击直接编辑与操作栏精简
- **独立大弹窗编辑器（`core/ui.html`）**：替代原先挤在气泡内部的 `74px` 迷你编辑框；Windows 端居中大弹窗（`min(820px, 94vw) × min(74dvh, 660px)`），Android 端全宽弹性全高布局（`flex: 1; min-height: 0`）配合 `WindowInsets` 自动避让软键盘、固定底部「取消 / 保存」按钮。支持 `Enter` 换行、`Ctrl+Enter` 保存、`Esc` 取消、未保存修改二次确认防误丢、无改动保存不污染 `mtime` 与同步、编辑期间延迟 SSE/自动拉取刷新。
- **双端双击直接编辑（`core/ui.html`）**：Windows 端支持左键双击气泡正文直接打开编辑弹窗（自动清除双击选词）；Android 端通过自定义触摸双击判定（过滤滑动、多指、长按选词与合成 `dblclick` 重复触发）实现双击笔记直接编辑。自动过滤按钮、链接、标签、待办复选框与引用块，只读库与回收站笔记禁止直接编辑。
- **移除冗余 `⇄` 换边按钮（`core/ui.html`）**：操作栏精简为 `回复 / 编辑 / 复制 / 删除`；底层 Markdown v2 解析与同步仍宽容兼容历史笔记中的 `side:l/r` 字段。
- **Android 返回键/侧滑手势优先关闭弹窗（`MainActivity.java` + `core/ui.html`）**：编辑弹窗、同步/库管理/更新弹窗或侧边栏展开时，系统返回优先关闭浮层（编辑有未保存修改时触发防误丢提示），不再直接退到后台。

---

## v0.9.2（2026-12-30）— `tag: v0.9.2` / Android `versionCode=11`

### 改进：MCP Server 支持无短横线子命令别名
- **兼容 `mcp` / `mcp readonly` 子命令（`cmd/plainote-win/main.go`）**：除原有 `-mcp` / `-read-only` 外，新增无短横线子命令别名 `Plainote-windows-amd64.exe mcp` 与 `Plainote-windows-amd64.exe mcp readonly`（亦兼容 `read-only`），避免部分 CLI 客户端（如 `cmdc mcp add ... -- <exe> -mcp`）吞掉 `-` 开头参数；新增 `cmd/plainote-win/main_test.go` 单测覆盖。

---

## v0.9.1（2026-12-30）— `tag: v0.9.1` / Android `versionCode=10`

### 修复：Windows 原地自更新后自动重启失效
- **消除单实例防多开竞态（`core/updater.go`、`cmd/plainote-win/main.go`）**：旧进程替换 `.exe` 后以独立新控制台（`CREATE_NEW_CONSOLE`）拉起新版并透传 `-replace-pid=<oldPID>`（保留用户原有启动参数），同时校验启动错误并在失败时自动回滚旧文件。
- **新版平滑接管端口与清理 `.old`**：新版收到 `-replace-pid` 后跳过单实例拦截，先通过 `WaitForProcessExit` 等待旧进程彻底退出释放 `19527` 端口与文件锁，再带重试清理 `.old` 并正常绑定端口、写入 `instance.url` 打开浏览器。
- **退出前清理旧 `instance.url`（`core/server.go`）**：`updateApply` 在 `os.Exit(0)` 前主动删除旧 `instance.url`，避免残留失效地址。
- 新增 `core/updater_test.go` 回归测试。

---

## v0.9.0（2026-12-30）— `tag: v0.9.0` / Android `versionCode=9`

### 新增：内置零依赖 MCP Server（`-mcp`，AI 安全接入）
- **纯 Go 零依赖 MCP 协议实现（`core/mcp.go`）**：基于 JSON-RPC 2.0 over stdio，复用单文件二进制启动（`Plainote.exe -mcp`），支持 `-read-only` 纯只读模式。
- **双模自动适配**：自动探测本地 `instance.url`——桌面版在线时通过 `X-Plainote-Strict-Vault: 1` 联动运行中实例（实时 SSE 刷新 + 自动触发 WebDAV 防抖同步 + 单写者无冲突），桌面版离线时自动降级直连 `core.VaultManager`。
- **12 个安全白名单工具（彻底隔离高危操作）**：
  - 只读（4）：`list_vaults`、`list_tags`、`search_notes`（支持关键词/标签/日期区间/回收站/待办筛选）、`get_day_raw`。
  - 可逆安全写（8）：`add_note`、`edit_note`、`toggle_todo`、`trash_note`（仅软删）、`restore_note`、`export_backup`（默认输出至 `DataDir/backups`，支持 `outputDir`，`O_EXCL` 永不覆盖已有文件）、`create_vault`、`sync_now`（仅限安全三方 `merge` 合并同步）。
  - 彻底屏蔽物理删库、清空回收站、读写 `secrets.json`/配对码、停用 E2EE、破坏性覆盖同步与自更新。
- **严格护栏与回归测试（`core/mcp_test.go`）**：严格 `vaultKey` 校验禁止静默串库、Markdown 锚点/围栏/`#trash` 清洗、单条 256KB 上限；新增协议握手、离线全生命周期、只读拦截、在线代理与安全合并同步单测。

---

## v0.8.0（2026-12-30）— `tag: v0.8.0` / Android `versionCode=8`

### 新增：Chrome 网页划词剪藏扩展（零配置直连本地）
- **Windows 固定端口优先（`cmd/plainote-win`）**：启动时优先绑定 `127.0.0.1:19527`（冲突自动顺延 `19528–19531`，最后回退随机端口；支持 `-port` 指定），让浏览器扩展免注册表、零配置发现本地 Plainote。
- **剪藏接口与本地安全边界（`core/clipper.go`）**：
  - 新增 `POST /api/clip`（256KB 上限、强制校验 `X-Plainote-Client` 头、严格目标库模式防止失效/只读库静默串库、写入后自动触发 SSE 刷新与 WebDAV 防抖同步）。
  - 新增本地 `Host`（防 DNS Rebinding）与 `Origin`（仅放行本机与 `chrome-extension://` / `edge-extension://`，拦截普通网页跨站写请求）防护中间件。
  - Markdown v2 剪藏清洗：保持普通正文以兼容全文搜索、自动闭合残缺代码块围栏（```` ``` ```` / `~~~`）、剥离伪锚点与 `#trash(...)` 标记、转义标题与 URL。
- **Chrome / Edge 划词剪藏扩展（`chrome-extension/`，Manifest V3 零构建依赖）**：支持划词快捷按钮开关（Shadow DOM 样式隔离、排除输入框与本地页）、右键菜单与 `Alt+Shift+S` 快捷键、目标笔记库选择、默认标签与来源链接开关；本地未启动时直接提示先启动 Plainote。
- **发版打包（`.github/workflows/release.yml`）**：发版流水线自动打包 `Plainote-chrome-clipper.zip` 一并附在 GitHub Release。

---

## v0.7.1（2026-12-30）— `tag: v0.7.1` / Android `versionCode=7`

### 修复与体验大升级
- **修复 Android 15 状态栏与导航栏重叠**：`MainActivity` 接入 `WindowInsets`（`systemBars() | displayCutout() | ime()`）安全区留白，并通过 `PlainoteNative.setThemeDark` 让状态栏/导航栏颜色与明暗主题联动。
- **跨设备一键同步配对码（4 位临时 PIN 加密）**：电脑端生成 `PLAINOTE-PAIR-1:...` 密文配对码 + 4 位临时 PIN；手机粘贴配对码并输 PIN，1 秒自动对齐 `vaultId`、配置 WebDAV、解锁 E2EE 并完成首次拉取，告别手机手敲长地址和密码。
- **解决双端默认库 `vaultId` 冲突**：新库启动不再往 `.md` 写假引导笔记（保持干净 0 条）；空库接入远端时自动采纳远端 `vaultId`（并自动迁移本机 `secrets.json` 密码），非空库提供一键「确认是同一库：对齐身份并合并」按钮。
- **前台/启动自动拉取同步**：打开应用或切回前台自动静默检查同步（内置 30 秒每库冷却，尊重坚果云限流）。

---

## v0.7.0（2026-12-30）— `tag: v0.7.0` / Android `versionCode=6`

### 新增：应用内一键升级 + GitHub Actions 自动发版
- **GitHub Releases 自动发布流水线（`.github/workflows/release.yml`）**：推送 `v*` 标签自动跑测试、编译 Windows `.exe`（带图标）与 Android 签名 `.apk`、生成含 SHA256 校验码的 `latest.json` 并发布 Release。
- **Windows 原地热替换自更新（`core/updater.go`）**：应用内检查更新、下载并校验 SHA256、重命名旧 exe 为 `.old`、就地替换并自动重启新版（下次启动自动清理 `.old`），不丢任何笔记与配置。
- **Android 应用内覆盖安装（`ApkFileProvider.java` + `MainActivity.installUpdate`）**：应用内下载新版 APK、校验 SHA256 并通过 `ContentProvider` 调起系统安装器直接覆盖更新。
- **侧边栏版本与静默检查**：启动时静默检查新版，有新版时高亮提示。

---

## v0.6.0（2026-12-29）— `tag: v0.6.0` / Android `versionCode=5`

### 新增：端到端加密（E2EE，Joplin 风格管理）
- **零依赖密码学核心（`core/e2ee.go`）**：PBKDF2-HMAC-SHA256（600,000 次迭代）+ AES-256-GCM（`PLNE1` 信封，相对路径作为 AAD 防调包）+ 主密码与 256-bit 随机主密钥分离（改密无需重传历史笔记）。
- **透明加密传输层（`EncryptedTransport`）**：保留日期文件名（`yyyy-MM-dd.md.enc`、`manifest.json.enc`），本地依然纯明文 `.md`，云服务商无法读取任何笔记与清单内容。
- **Joplin 风格「端到端加密」管理界面**：同步弹窗新增独立标签页，清晰呈现未启用 / 已启用已解锁（含密钥指纹）/ 远端已加密待解锁状态，支持启用加密（自动清理远端旧明文）、新设备解锁、修改主密码、停用加密；顶部同步按钮带 `🔒` 标识。
- **严格防混用保护与应急脚本**：未解锁时自动阻止明文同步；新增独立离线解密脚本 `scripts/decrypt_e2ee.py` 与全流程集成测试 `core/e2ee_test.go`（14/14 全绿）。

---

## v0.5.3（2026-12-29）— `tag: v0.5.3` / Android `versionCode=4`

### 性能优化
- **30,000 条大库缓存提速 3~5 倍**：新增按 `Vault.rev` 缓存的 `AllMessagesAnnotated()`，避免每次 `/api/state` 重复排序与重算引用状态。实测 30,000 条 / 1,000 天（5.11 MB md）下：`#标签` 筛选 `51ms -> 10.9ms`、全文搜索 `92ms -> 34.1ms`、发消息 `0.13ms`。
- 新增 `core/perf_test.go`（`TestLargeVaultPerformance`）作为持续性能回归基准。

### 体验修复
- **换边不误标「已编辑」**：`FlipSide` 仅更新 `side` 而不改写 `mtime`，避免视觉换边后气泡时间旁显示「已编辑」（仍正常参与三方同步）。
- **切回「全部笔记 / 回收站」同步清空搜索框**：修复点「全部笔记」清除标签筛选后，搜索输入框残留旧 `#标签` 文字的问题。

---

## v0.5.2（2026-12-29）— `tag: v0.5.2` / Android `versionCode=3`

### 修复
- **修复初始启动出现两个库且其一「路径失效」的问题**：
  - Windows 默认库父目录从 `.exe` 同级目录改为稳定的 `%USERPROFILE%\Documents\Plainote\我的想法`，升级或移动 `.exe` 不再产生失效旧库。
  - 启动时若注册表中所有库路径在磁盘上均已不存在，自动清理失效幽灵项再初始化默认库，保证初始永远干净只有 1 个可用库。
- 新增单测 `TestBootstrapPrunesStaleMissingVaults`（共 11 组全绿）。

### 文档
- 建立项目 `README.md` 与 `docs/` 四份活文档（`SPEC.md` / `ARCHITECTURE.md` / `CHANGELOG.md` / `ROADMAP.md`）。

---

## v0.5.1（2026-12-29）— `tag: v0.5.1` (`1e81505`) / Android `versionCode=2`

### 新增
- **单进程多库并开（Windows）**：引入基于路径短哈希的 `VaultKey`（`/?v=<key>`），支持点击 `↗` 在浏览器新标签页并排同时打开多个库；每个库独立内存索引、独立 WebDAV 同步锁与防抖定时器、精准 SSE 广播。
- **双端顶部一键快切库**：主界面顶部栏新增库切换胶囊，手机端单手 1 秒切库；切库自动清空跨库 `replyTo`、按库保留输入框草稿；跨标签删库自动平滑回退。
- **Windows `.exe` 正式图标**：新增 `scripts/gen_win_icon.py`，将多尺寸 Icon P Monogram 嵌入 PE `.rsrc` 资源段。

---

## v0.5.0（2026-12-29）— `tag: v0.5.0` (`6007e12`) / Android `versionCode=1`

### 新增
- 正式定名 **Plainote**（包名 `com.plainote.app`，库隐藏目录 `.plainote/`，自动兼容旧 `.mynd/`）。
- 正式启用 **Icon P Monogram** 图标（Android 多分辨率 `mipmap` + 网页 Favicon）。
- **纯文本核心 v2**：16 位 hex ID、可扩展 KV 锚点（`m:` / `dev:` / `side:` 换边落盘）、代码块与标签边界保护、30 天回收站自动清理 + 90 天墓碑。
- **WebDAV 同步引擎**：零依赖 WebDAV 传输层（坚果云/群晖/Nextcloud 预设）、单清单增量同步、三方消息级合并、防串库校验、差异预览三选一、同步前自动快照、本机隔离凭据存储、编辑停顿防抖自动同步。
- **Android 原生壳**：申请「所有文件访问权限」、内置三架构 Go 核心、系统 DNS & CA 证书自动适配、系统文本分享接收。
