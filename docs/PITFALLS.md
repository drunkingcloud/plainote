# Plainote 踩坑记录与工程红线（PITFALLS）

> 最后更新：2026-12-30（对应版本 v0.9.1）  
> 记录开发与双端实测中踩过的隐蔽工程坑。每次迭代或重构前快速扫一遍，避免重复踩坑。

---

## 1. Markdown v2 格式与解析

- **追加 `#标签` 不能拼在同一行**
  - 根因：若正文以闭合代码块围栏（```` ``` ```` 或 `~~~`）结尾，同行拼接 ` #tag` 会粘成 ```` ``` #tag ````，导致标签解析失效。
  - 铁律：自动追加标签或页脚（剪藏、MCP）必须先换行（`\n` 或 `\n\n`）。
- **扫描锚点 / 标签 / 待办必须跳过代码块与引用行**
  - 根因：代码片段内的 `#include`、`- [ ]` 或伪 `<!-- id:... -->` 会污染索引或把一条消息劈成两条。
  - 铁律：所有正文扫描必须维护 `inFence` 状态并跳过引用行（`>`）；外部输入（剪藏、MCP）统一走 `sanitizeClippedBody` 剥离伪锚点、中和 `#trash(...)` 并闭合残缺围栏。
- **气泡换边（`FlipSide`）不能改写 `mtime`**
  - 根因：视觉换边若更新 `m:` 字段，前端会把消息误标为「已编辑」。
  - 铁律：`FlipSide` 仅更新 `side:`，保持 `mtime` 不变（仍递增 `rev` 参与三方同步）。

---

## 2. 多库与外部入口路由

- **Windows 默认库目录不能放在 `.exe` 同级目录**
  - 根因：换目录升级新版 `.exe` 会生成新库并留下失效旧库幽灵项。
  - 铁律：默认父目录固定在 `%USERPROFILE%\Documents\Plainote`；启动时若注册表内**所有**路径均已失效，先清空幽灵项再初始化 1 个干净默认库。
- **外部写入口（Chrome 剪藏、MCP）严禁静默回退默认库**
  - 根因：UI 用的 `resolveVault` 在 `v` 失效时会回退到当前默认库，外部自动化传错 `vaultKey` 会静默串库写入或误删。
  - 铁律：剪藏与 MCP 必须携带 `X-Plainote-Strict-Vault: 1`（或离线调用 `resolveDirectVaultStrict`），`vaultKey` 不存在/失效时直接报错拒绝。
- **新库初始化不写假引导笔记**
  - 根因：双端首次各自生成假引导笔记会导致 `vaultId` 冲突与假合并冲突。
  - 铁律：新库保持干净 0 条；空库接入远端时自动采纳远端 `vaultId` 并迁移本机 `secrets.json` 密码。

---

## 3. Windows 桌面端与自更新

- **原地自更新重启不能直接无参 `cmd.Start()`**
  - 根因：旧进程在返回 HTTP 200 后还要短暂存活再 `os.Exit(0)`，此时 `instance.url` 和 `/api/health` 仍有效；无参启动的新版会命中 `checkExistingInstance` 误判「已有实例」直接自杀，随后旧进程也退出，导致新旧双亡。且默认继承父控制台，旧窗口关闭易连带异常。
  - 铁律：旧进程必须用 `CREATE_NEW_CONSOLE` 拉起新版并透传 `-replace-pid=<旧PID>`，退出前主动删 `instance.url`；新版收到 `-replace-pid` 跳过单实例检查、调用 `WaitForProcessExit` 等旧进程彻底释放 `19527` 端口与 `.old` 文件锁后，再重试清理 `.old` 并接管端口。
- **不要指望 `os.Exit(0)` 触发 `defer`**
  - 根因：`updateApply` 里用 `os.Exit(0)` 退出，会跳过 `main.go` 中的 `defer os.Remove(instanceFile)`。
  - 铁律：退出前需要清理的状态（如 `instance.url`）必须显式调用，不能依赖 `defer`。
- **本地 HTTP 安全边界**
  - 根因：固定监听 `127.0.0.1:19527` 后，恶意网页可能通过 DNS Rebinding 或跨站表单发起本地写请求。
  - 铁律：保持 `withLocalSecurity` 校验 `Host`（仅本机回环）与 `Origin`（仅本机与 `chrome-extension://` / `edge-extension://`），`/api/clip` 强制校验 `X-Plainote-Client`。

---

## 4. MCP Server（AI 接入）

- **`-mcp` 模式下 `stdout` 必须绝对洁净**
  - 根因：MCP Stdio 协议以换行分隔的 JSON-RPC 2.0 报文复用 `stdout`，任何 `fmt.Println` 调试输出都会直接导致客户端解析崩溃。
  - 铁律：`-mcp` 分支严禁向 `os.Stdout` 写非协议内容，所有日志与错误只写 `os.Stderr`，且不得启动 HTTP 监听或打开浏览器。
- **严格隔离高危操作与防覆盖备份**
  - 铁律：MCP 仅暴露可逆/安全白名单工具，永不暴露 `DeleteVault`/`RemoveVault`/`secrets.json`/配对码/停用 E2EE/破坏性覆盖同步；`export_backup` 必须使用 `O_CREATE|O_EXCL` 保证永不覆盖已有文件；`sync_now` 写死 `mode: "merge"`。

---

## 5. Android 端适配

- **Go 静态二进制无法直接做 HTTPS WebDAV**
  - 根因：Android 无 `/etc/resolv.conf` 且 CA 证书不在标准 Linux 路径。
  - 铁律：`MainActivity` 通过 `ConnectivityManager` 传 `-dns` 给 Go 核心（内置公共 DNS 兜底）；Go 核心探测 `/apex/com.android.conscrypt/cacerts` 与 `/system/etc/security/cacerts` 设置 `SSL_CERT_DIR`。
- **Android 10+ W^X 执行限制与 Android 15 沉浸栏重叠**
  - 铁律：三架构静态 Go 二进制必须伪装为 `jniLibs/<abi>/libplainotecore.so` 并设置 `android:extractNativeLibs="true"`；`MainActivity` 必须接入 `WindowInsets` 安全区留白。
- **Android WebView 编辑弹窗软键盘挤压与双击事件冲突**
  - 根因：`WindowInsets` 在软键盘弹起时会把 WebView 高度压到 ~380px，固定高度编辑框会把「保存」按钮顶出屏幕；此外 WebView 下原生 `dblclick` 不可靠且可能与触摸事件双重触发，且 `MainActivity.onBackPressed` 默认直接退后台。
  - 铁律：移动端编辑弹窗使用弹性全高布局（`height: 100%` + `textarea { flex: 1; min-height: 0 }`）确保头尾按钮永不被键盘遮挡；双击编辑在移动端用 `touchend`（`passive: false`）自定义判定并过滤滑动/长按/交互元素，同时与 `dblclick` 做 500ms 去重；SSE / `auto-pull` 在编辑弹窗打开期间必须延迟刷新；Android 返回键通过 `window.plainoteHandleBack()` 优先关闭弹窗/抽屉。

---

## 6. WebDAV 同步、E2EE 与发版

- **坚果云免费版限流与协议差异**
  - 根因：不支持 `If-Match` 条件写，且有每 30 分钟 600 次请求 / 单目录 750 项限制。
  - 铁律：坚持单清单增量（无变化仅 1 次 GET），不支持 `If-Match` 时自动降级上传前复查远端清单，前台自动拉取保持 30 秒每库冷却。
- **E2EE 严禁明文降级上传**
  - 铁律：只要远端存在 `e2ee.json` 而本机未解锁，必须硬拦截同步；主密码仅存本机 `secrets.json`，永不进库目录或同步。
- **发版与更新检查红线**
  - 铁律：`dist/plainote-release.jks` 永不提交进 Git；发版必须同步更新 `core/updater.go`、`AndroidManifest.xml`（`versionCode` 严格递增）、`chrome-extension/manifest.json`、`docs/CHANGELOG.md`、`docs/ROADMAP.md`；推送 `v*` Tag 后需等 Actions 完成且 GitHub `releases/latest` 边缘缓存刷新（约 1–3 分钟）。
