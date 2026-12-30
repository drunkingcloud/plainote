package main

import (
	"context"
	"flag"
	"fmt"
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

func main() {
	vaultFlag := flag.String("vault", "", "可选：直接打开指定笔记库文件夹路径")
	dataDirFlag := flag.String("data-dir", "", "可选：全局配置目录（默认 %APPDATA%/Plainote）")
	portFlag := flag.Int("port", 0, "可选：指定本机监听端口（默认优先 19527-19531，冲突时自动顺延）")
	noOpen := flag.Bool("no-open", false, "不自动打开浏览器")
	mcpFlag := flag.Bool("mcp", false, "以内置 MCP Server（JSON-RPC 2.0 stdio）模式运行，仅暴露安全白名单操作")
	readOnlyFlag := flag.Bool("read-only", false, "配合 -mcp 使用：仅暴露只读检索工具，拒绝所有写操作")
	replacePIDFlag := flag.Int("replace-pid", 0, "内部参数：原地更新重启时等待旧进程退出")
	flag.Parse()

	dataDir := *dataDirFlag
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
	defaultVault := *vaultFlag
	if defaultVault == "" {
		defaultVault = filepath.Join(defaultParent, "我的想法")
	}

	instanceFile := filepath.Join(dataDir, "instance.url")

	if *mcpFlag {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		mcpSrv := core.NewMCPServer(core.MCPOptions{
			DataDir:          dataDir,
			DefaultVaultDir:  defaultVault,
			ExplicitVaultDir: *vaultFlag,
			DevicePrefix:     "win",
			Platform:         runtime.GOOS,
			InstanceFile:     instanceFile,
			ReadOnly:         *readOnlyFlag,
		})
		defer mcpSrv.Close()
		if err := mcpSrv.Serve(ctx, os.Stdin, os.Stdout); err != nil && err != context.Canceled {
			fmt.Fprintln(os.Stderr, "Plainote MCP error:", err)
			os.Exit(1)
		}
		return
	}

	if *replacePIDFlag > 0 {
		core.WaitForProcessExit(*replacePIDFlag, 5*time.Second)
	}

	core.CleanupOldBinary()

	if *vaultFlag == "" && *replacePIDFlag <= 0 {
		if existingURL, ok := checkExistingInstance(instanceFile); ok {
			fmt.Println("检测到 Plainote 已在运行，直接打开界面：", existingURL)
			if !*noOpen {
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
	if *vaultFlag != "" {
		if _, err := mgr.OpenVault(*vaultFlag); err != nil {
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

	ln, err := listenLocal(*portFlag)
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
	if !*noOpen {
		openBrowser(url)
	}
	_ = http.Serve(ln, srv.Handler())
}
