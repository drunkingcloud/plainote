# Plainote 版本变更记录（CHANGELOG）

每次发版出包时同步追加本文件并打 Git Tag。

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
