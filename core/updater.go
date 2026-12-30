package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const (
	AppVersion       = "0.9.2"
	AppVersionCode   = 11
	DefaultUpdateURL = "https://github.com/drunkingcloud/plainote/releases/latest/download/latest.json"
	ReleasesPageURL  = "https://github.com/drunkingcloud/plainote/releases/latest"
)

type ReleaseAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size,omitempty"`
}

type UpdateManifest struct {
	Version     string        `json:"version"`
	Tag         string        `json:"tag"`
	VersionCode int           `json:"versionCode"`
	Notes       string        `json:"notes"`
	PublishedAt string        `json:"publishedAt,omitempty"`
	Windows     *ReleaseAsset `json:"windows,omitempty"`
	Android     *ReleaseAsset `json:"android,omitempty"`
}

type UpdateCheckResult struct {
	CurrentVersion string          `json:"currentVersion"`
	CurrentCode    int             `json:"currentCode"`
	HasUpdate      bool            `json:"hasUpdate"`
	ReleasesURL    string          `json:"releasesUrl"`
	Latest         *UpdateManifest `json:"latest,omitempty"`
}

// CheckUpdate fetches latest.json from GitHub Releases and compares against current build.
func CheckUpdate(ctx context.Context, manifestURL string) (*UpdateCheckResult, error) {
	if strings.TrimSpace(manifestURL) == "" {
		manifestURL = DefaultUpdateURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Plainote/"+AppVersion)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("检查更新失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return &UpdateCheckResult{
			CurrentVersion: AppVersion,
			CurrentCode:    AppVersionCode,
			HasUpdate:      false,
			ReleasesURL:    ReleasesPageURL,
		}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("检查更新失败：HTTP %d", resp.StatusCode)
	}
	var m UpdateManifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, fmt.Errorf("解析版本清单失败：%v", err)
	}
	hasUpdate := false
	if m.VersionCode > 0 {
		hasUpdate = m.VersionCode > AppVersionCode
	} else if m.Version != "" && m.Version != AppVersion {
		hasUpdate = true
	}
	return &UpdateCheckResult{
		CurrentVersion: AppVersion,
		CurrentCode:    AppVersionCode,
		HasUpdate:      hasUpdate,
		ReleasesURL:    ReleasesPageURL,
		Latest:         &m,
	}, nil
}

// CleanupOldBinary removes leftover .old binary from a previous Windows self-update.
func CleanupOldBinary() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	oldPath := exe + ".old"
	if _, err := os.Stat(oldPath); os.IsNotExist(err) {
		return
	}
	for i := 0; i < 6; i++ {
		if err := os.Remove(oldPath); err == nil || os.IsNotExist(err) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// buildSelfUpdateRestartArgs preserves user CLI flags (e.g. -data-dir, -port, -vault)
// while replacing any stale -replace-pid flag with the current process PID.
func buildSelfUpdateRestartArgs(pid int, origArgs []string) []string {
	out := make([]string, 0, len(origArgs)+1)
	for i := 0; i < len(origArgs); i++ {
		a := origArgs[i]
		if a == "-replace-pid" || a == "--replace-pid" {
			i++ // skip value token
			continue
		}
		if strings.HasPrefix(a, "-replace-pid=") || strings.HasPrefix(a, "--replace-pid=") {
			continue
		}
		out = append(out, a)
	}
	if pid > 0 {
		out = append(out, fmt.Sprintf("-replace-pid=%d", pid))
	}
	return out
}

// ApplyWindowsSelfUpdate downloads the new exe, verifies SHA256, swaps it in-place via rename,
// and launches the updated binary in a detached console with -replace-pid so it waits for
// the old process to exit cleanly before binding the port.
func ApplyWindowsSelfUpdate(ctx context.Context, downloadURL, expectedSHA256 string) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("原地 exe 热替换仅支持 Windows 端")
	}
	if strings.TrimSpace(downloadURL) == "" {
		return fmt.Errorf("缺少新版下载地址")
	}
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("无法定位当前程序路径：%v", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Plainote/"+AppVersion)
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("下载新版失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("下载新版失败：HTTP %d", resp.StatusCode)
	}

	newPath := exePath + ".new"
	out, err := os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return fmt.Errorf("创建临时更新文件失败：%v", err)
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), resp.Body)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(newPath)
		return fmt.Errorf("写入新版文件失败：%v", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(newPath)
		return closeErr
	}

	gotSHA := hex.EncodeToString(h.Sum(nil))
	if exp := strings.ToLower(strings.TrimSpace(expectedSHA256)); exp != "" && gotSHA != exp {
		_ = os.Remove(newPath)
		return fmt.Errorf("文件 SHA256 校验不匹配（期望 %s，实际 %s），已中止更新", exp[:12], gotSHA[:12])
	}

	oldPath := exePath + ".old"
	_ = os.Remove(oldPath)
	if err := os.Rename(exePath, oldPath); err != nil {
		_ = os.Remove(newPath)
		return fmt.Errorf("重命名旧程序失败：%v", err)
	}
	if err := os.Rename(newPath, exePath); err != nil {
		_ = os.Rename(oldPath, exePath)
		return fmt.Errorf("替换为新程序失败：%v", err)
	}

	// Launch updated binary in a detached console with -replace-pid so it skips
	// the single-instance check, waits for this process to exit, cleans .old, and reclaims port 19527.
	cmd := exec.Command(exePath, buildSelfUpdateRestartArgs(os.Getpid(), os.Args[1:])...)
	configureDetachedUpdateCmd(cmd)
	if err := cmd.Start(); err != nil {
		_ = os.Remove(exePath)
		_ = os.Rename(oldPath, exePath)
		return fmt.Errorf("启动新版程序失败：%v", err)
	}
	return nil
}
