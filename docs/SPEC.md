# Plainote 产品与数据格式规格（活文档）

> 最后更新：2026-12-29（对应版本 v0.5.2）  
> 本文为 Plainote 的**唯一真相源（Single Source of Truth）**，每次修改格式、同步协议或核心行为时同步更新。

---

## 1. 产品定位与范围

- **核心原则**：纯文本、文件 > 应用、本地优先、多库隔离。
- **目标平台**：Windows 64 位单文件 `.exe` + Android 侧载签名 `.apk`（包名 `com.plainote.app`，支持 Android 8.0+）。
- **明确不做**：照片/视频/语音等多媒体管理、应用商店分发、账号云服务、计费、图谱、合辑、待办/高光一级入口。
- **品牌与图标**：名称 `Plainote`，正式图标为 `assets/icon-p-monogram.jpg`（小写 `p` 负空间对话气泡 + 浅绿圆点）。

---

## 2. 库文件夹结构（拷走即完整）

```text
我的想法/
  2026-12-29.md              每日笔记（真源，一天一个文件、多条消息）
  .plainote/
    vault.json               库身份：vaultId、库名、创建时间戳、formatVersion
    config.json              本库非敏感配置（WebDAV 地址/账号/远端路径/自动同步延迟等）
    tombstones.json          90 天删除墓碑（随同步传播，防离线设备复活已删笔记）
    sync-base.local.json     本机上次同步基线哈希（仅本地，永不上传、不进备份 zip）
  conflicts/                 导入或同步冲突副本（永不静默覆盖本地）
```

> **兼容旧库**：打开包含旧 `.mynd/` 目录的文件夹时，会自动读取 `.mynd/vault.json` 与 `config.json` 并迁移至 `.plainote/`；导入旧安卓/mynd 备份 zip 时忽略 `.refs.json` / `meta.json` / `media/*`，纯文本一条不少。

---

## 3. Markdown 数据格式 v2

### 3.1 消息锚点（可扩展 KV 注释）

```markdown
# 2026-12-29

今天想到一个点子 #灵感 <!-- id:0123456789abcdef ts:1766998800000 m:1766999100000 dev:win-a1b2 side:l -->
```

- `id`：新消息为 **16 位 hex**（64-bit 随机）；解析器向后兼容 **8–32 位 hex**。
- `ts`：创建时间戳（Unix 毫秒）。
- `m`：最后修改时间戳（仅在编辑/换边/删/恢复后写入，新发消息省略）。
- `dev`：设备短码（如 `win-a1b2` / `and-c3d4`）。
- `side`：气泡换边持久化状态（`l` 或 `r`）；未手动点过 `⇄` 时省略，默认遵循「今天在右、历史在左」。

### 3.2 解析边界规则

- **代码块隔离**：扫描锚点、`#标签` 与 `- [ ]` 待办时，跳过 ```` ``` ```` 和 `~~~` 围栏代码块内部。
- **标题保护**：只有与文件名日期一致的 `# yyyy-MM-dd` 视为文件头，正文开头的 `# 标题` 原样保留。
- **标签边界**：`#标签` 前面必须是行首或空白字符（避免 URL 锚点 `https://a.com#x` 和 `C#` 误触发），且排除 `#trash(...)`。
- **回复引用**：`> ↩ 快照文字 <!-- ref:目标id -->`（兼容 8–32 位 hex）；快照净化剥离锚点注释与标记；4 种状态 `ok` / `edited` / `trashed`（折叠快照）/ `missing`；引用行内标签与待办不计入本条；引用严禁跨库。
- **回收站与墓碑**：软删除追加 `#trash(yyyy-MM-dd)`；超过 30 天自动彻底清理并写入 `.plainote/tombstones.json` 保留 90 天。

---

## 4. 多库架构与并发路由

- **默认库位置**：
  - Windows：`%USERPROFILE%\Documents\Plainote\我的想法`（与 `.exe` 所在目录解耦，升级换新版 `.exe` 不丢库）。
  - Android：`/storage/emulated/0/Documents/Plainote/我的想法`（授权「所有文件访问权限」后；未授权可临时降级应用私有目录）。
- **全局注册表**：Windows `%APPDATA%\Plainote\vaults.json` / Android 应用私有目录 `plainote-data/vaults.json`。
- **启动兜底**：若注册表内**所有**库路径均已失效（例如清理过旧目录），自动清除失效幽灵项并干净初始化 1 个默认库；若仍有其他可用库，失效库保留「路径失效 → 重新定位」入口。
- **并发与路由**：
  - 单进程缓存池 `opened[vaultKey]`，其中 `vaultKey = sha256(lower(cleanPath))[:12]`，可区分同 `vaultId` 副本且不暴露绝对路径。
  - Windows 支持 `/?v=<vaultKey>` 多标签页并排同时打开多个库；每个库拥有独立的内存索引、WebDAV 同步锁、防抖定时器与精准 SSE 广播。
  - 切库时强制清空 `replyTo` 防跨库引用，并按库暂存未发送草稿。
- **安全护栏**：禁止库套库；至少保留 1 个库；同 `vaultId` 副本弹窗警告并提供「另存为新库」；只读目录明示只读打开；删除库文件夹必须二次确认。

---

## 5. WebDAV 同步协议（模块化，可插拔）

- **凭据隔离**：WebDAV 应用密码仅存于设备本地私有目录 `secrets.json`（按 `vaultId` 索引，搬家改路径不丢密码），永不进库目录、永不上传。
- **单清单增量（省请求、适配坚果云限流）**：
  - 远端维护 `<remotePath>/.plainote/manifest.json`（含 `vaultId`、`rev`、每日 `.md` 的 `sha256`、`tombstonesSha256`）。
  - 无变化时每次同步仅 **1 次 HTTP GET**，避开坚果云 30 分钟 600 次请求与单目录 750 项限制。
- **三方消息级合并**：
  - 结合本地 `.plainote/sync-base.local.json`：仅远端修改 → 自动快进 `updated`；仅本地修改 → 跳过拉取直接上传；两端都改同一条 → 保留本地并写 `conflicts/` 报冲突。
  - 墓碑双向传播：远端已彻底删除且本地未改则本地同步删除；本地已改则保留本地并报冲突。
- **防串库与防覆盖**：
  - 核对本地与远端 `vaultId`，不一致时中止并提醒。
  - 支持 `If-Match` 的服务端（Nextcloud/群晖）使用条件写；坚果云等不支持的自动降级为上传前复查远端清单 ETag/Rev。
  - 首次接入支持只读「差异预览」与三选一（消息级合并 / 保留本地 / 用远端），并在首次同步或覆盖前自动保存本地 zip 快照到 `snapshots/`。

---

## 6. 端到端加密（E2EE，按库可选，Joplin 风格管理）

- **本地依然明文，远端全密文**：开启后，本地目录仍保持普通 `yyyy-MM-dd.md`，上传到 WebDAV 的每日笔记（`yyyy-MM-dd.md.enc`）、墓碑（`tombstones.json.enc`）与清单（`manifest.json.enc`）均使用 **AES-256-GCM** 加密，云服务商无法读取任何内容。
- **主密码与主密钥分离**：随机生成 256-bit 数据主密钥（DEK，指纹为 `sha256(DEK)[:8]`），通过 **PBKDF2-HMAC-SHA256（600,000 次迭代）** 派生 KEK 包裹 DEK 存入远端 `.plainote/e2ee.json`。修改主密码仅重包该文件，无需重传历史笔记。
- **PLNE1 密文信封与防调包**：格式为 `"PLNE1" || 12B Nonce || AES-256-GCM(plaintext, AAD=相对路径)`，绑定相对路径防止密文文件被调包。附带独立应急离线解密脚本 `scripts/decrypt_e2ee.py`。
- **严格防混用保护**：若远端存在 `e2ee.json` 而本机未解锁，系统自动拦截同步并在「端到端加密」页提示输入主密码解锁，绝不上传明文污染密文库；主密码仅存本机 `secrets.json`，永不上传。
