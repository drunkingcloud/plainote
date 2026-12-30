package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"plainote/core"
)

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func pickDirNative(title string) (string, error) {
	if runtime.GOOS != "windows" {
		return "", fmt.Errorf("当前系统不支持原生目录弹窗，请手动输入路径")
	}
	safeTitle := strings.ReplaceAll(title, "'", "''")
	script := fmt.Sprintf(`Add-Type -AssemblyName System.Windows.Forms; $f = New-Object System.Windows.Forms.FolderBrowserDialog; $f.Description = '%s'; $f.ShowNewFolderButton = $true; if ($f.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) { Write-Output $f.SelectedPath }`, safeTitle)
	cmd := exec.Command("powershell", "-NoProfile", "-STA", "-Command", script)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("打开文件夹选择器失败：%v", err)
	}
	path := strings.TrimSpace(string(out))
	if path == "" {
		return "", fmt.Errorf("已取消选择")
	}
	return path, nil
}

func checkExistingInstance(instanceFile string) (string, bool) {
	b, err := os.ReadFile(instanceFile)
	if err != nil {
		return "", false
	}
	u := strings.TrimSpace(string(b))
	if u == "" {
		return "", false
	}
	client := &http.Client{Timeout: 600 * time.Millisecond}
	resp, err := client.Get(u + "/api/health")
	if err != nil {
		return "", false
	}
	_ = resp.Body.Close()
	return u, resp.StatusCode == 200
}

func listenLocal(preferredPort int) (net.Listener, error) {
	if preferredPort > 0 {
		return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", preferredPort))
	}
	for p := core.DefaultClipPortStart; p <= core.DefaultClipPortEnd; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

type cliConfig struct {
	vault      string
	dataDir    string
	port       int
	noOpen     bool
	mcp        bool
	readOnly   bool
	replacePID int
}

// parseCLIArgs parses both standard flags (-mcp, -read-only, ...) and hyphen-free
// subcommand aliases ("mcp", "mcp readonly", "mcp read-only") so CLI MCP installers
// that swallow leading '-' arguments work out of the box.
func parseCLIArgs(args []string, errOut io.Writer) (cliConfig, error) {
	var cfg cliConfig
	fs := flag.NewFlagSet("plainote", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&cfg.vault, "vault", "", "可选：直接打开指定笔记库文件夹路径")
	fs.StringVar(&cfg.dataDir, "data-dir", "", "可选：全局配置目录（默认 %APPDATA%/Plainote）")
	fs.IntVar(&cfg.port, "port", 0, "可选：指定本机监听端口（默认优先 19527-19531，冲突时自动顺延）")
	fs.BoolVar(&cfg.noOpen, "no-open", false, "不自动打开浏览器")
	fs.BoolVar(&cfg.mcp, "mcp", false, "以内置 MCP Server（JSON-RPC 2.0 stdio）模式运行，支持无短横线子命令别名 mcp")
	fs.BoolVar(&cfg.readOnly, "read-only", false, "配合 -mcp/mcp 使用：仅暴露只读检索工具（亦可用子命令 mcp readonly）")
	fs.IntVar(&cfg.replacePID, "replace-pid", 0, "内部参数：原地更新重启时等待旧进程退出")

	// Consume leading hyphen-free subcommand aliases before flag parsing so flags after "mcp" still parse.
	rest := args
	if len(rest) > 0 && strings.EqualFold(rest[0], "mcp") {
		cfg.mcp = true
		rest = rest[1:]
		if len(rest) > 0 && (strings.EqualFold(rest[0], "readonly") || strings.EqualFold(rest[0], "read-only")) {
			cfg.readOnly = true
			rest = rest[1:]
		}
	}

	if err := fs.Parse(rest); err != nil {
		return cfg, err
	}

	for _, pos := range fs.Args() {
		if strings.EqualFold(pos, "mcp") {
			cfg.mcp = true
		} else if cfg.mcp && (strings.EqualFold(pos, "readonly") || strings.EqualFold(pos, "read-only")) {
			cfg.readOnly = true
		}
	}
	return cfg, nil
}

func main() {
	cli, err := parseCLIArgs(os.Args[1:], os.Stderr)
	if err != nil {
		if err == flag.ErrHelp {
			os.Exit(0)
		}
		os.Exit(2)
	}

	dataDir := cli.dataDir
	if dataDir == "" {
		if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
			dataDir = filepath.Join(cfg, "Plainote")
		} else {
			exe, _ := os.Executable()
			dataDir = filepath.Join(filepath.Dir(exe), ".plainote-app")
		}
	}
	_ = os.MkdirAll(dataDir, 0755)

	exe, _ := os.Executable()
	defaultParent := filepath.Dir(exe)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		defaultParent = filepath.Join(home, "Documents", "Plainote")
	}
	defaultVault := cli.vault
	if defaultVault == "" {
		defaultVault = filepath.Join(defaultParent, "我的想法")
	}

	instanceFile := filepath.Join(dataDir, "instance.url")

	if cli.mcp {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		mcpSrv := core.NewMCPServer(core.MCPOptions{
			DataDir:          dataDir,
			DefaultVaultDir:  defaultVault,
			ExplicitVaultDir: cli.vault,
			DevicePrefix:     "win",
			Platform:         runtime.GOOS,
			InstanceFile:     instanceFile,
			ReadOnly:         cli.readOnly,
		})
		defer mcpSrv.Close()
		if err := mcpSrv.Serve(ctx, os.Stdin, os.Stdout); err != nil && err != context.Canceled {
			fmt.Fprintln(os.Stderr, "Plainote MCP error:", err)
			os.Exit(1)
		}
		return
	}

	if cli.replacePID > 0 {
		core.WaitForProcessExit(cli.replacePID, 5*time.Second)
	}

	core.CleanupOldBinary()

	if cli.vault == "" && cli.replacePID <= 0 {
		if existingURL, ok := checkExistingInstance(instanceFile); ok {
			fmt.Println("检测到 Plainote 已在运行，直接打开界面：", existingURL)
			if !cli.noOpen {
				openBrowser(existingURL)
			}
			return
		}
	}

	mgr, err := core.NewVaultManager(dataDir, defaultVault, "win")
	if err != nil {
		fmt.Println("初始化库失败：", err)
		os.Exit(1)
	}
	if cli.vault != "" {
		if _, err := mgr.OpenVault(cli.vault); err != nil {
			fmt.Println("打开指定库失败：", err)
			os.Exit(1)
		}
	}

	srv := core.NewServer(mgr, core.ServerOptions{
		Platform:   runtime.GOOS,
		DirPicker:  pickDirNative,
		DefaultDir: defaultParent,
	})
	defer srv.Close()

	ln, err := listenLocal(cli.port)
	if err != nil {
		fmt.Println("启动本地服务失败：", err)
		os.Exit(1)
	}
	url := "http://" + ln.Addr().String()
	_ = os.WriteFile(instanceFile, []byte(url), 0644)
	defer os.Remove(instanceFile)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = os.Remove(instanceFile)
		os.Exit(0)
	}()

	fmt.Println("Plainote 已启动")
	fmt.Println("  界面地址：", url)
	fmt.Println("  当前库：", mgr.Current().Meta.Name, "->", mgr.Current().Dir)
	fmt.Println("  全局配置：", dataDir)
	fmt.Println("  关闭此窗口即可退出。所有笔记都是纯文本 Markdown 文件。")
	if !cli.noOpen {
		openBrowser(url)
	}
	_ = http.Serve(ln, srv.Handler())
}
