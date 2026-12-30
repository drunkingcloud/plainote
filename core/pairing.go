package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	pairPrefix    = "PLAINOTE-PAIR-1:"
	pairAAD       = "plainote-pair-v1"
	pairKDFChars  = "plainote-pair:"
	pairKDFIter   = 100000
	autoPullCool  = 30 * time.Second
)

// PairingPayload contains everything another device needs to connect to the exact same remote vault.
// It is ALWAYS encrypted with a temporary 4-6 digit PIN before leaving the device.
type PairingPayload struct {
	VaultID      string `json:"vaultId"`
	VaultName    string `json:"vaultName"`
	WebDAVURL    string `json:"webdavUrl"`
	WebDAVUser   string `json:"webdavUser"`
	WebDAVPass   string `json:"webdavPassword,omitempty"`
	RemotePath   string `json:"remotePath"`
	AutoSync     bool   `json:"autoSync"`
	SyncDelaySec int    `json:"syncDelaySec"`
	E2EEEnabled  bool   `json:"e2eeEnabled"`
	E2EEPass     string `json:"e2eePassword,omitempty"`
}

func randomPIN4() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	n := binary.BigEndian.Uint32(b[:]) % 10000
	return fmt.Sprintf("%04d", n)
}

// EncodePairingCode encrypts payload with a temporary PIN (auto-generated 4 digits if empty).
func EncodePairingCode(p PairingPayload, pin string) (code string, usedPIN string, err error) {
	pin = strings.TrimSpace(pin)
	if pin == "" {
		pin = randomPIN4()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", "", err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", "", err
	}
	key := pbkdf2SHA256([]byte(pairKDFChars+pin), salt, pairKDFIter, 32)
	ct, err := EncryptBlob(key, raw, pairAAD)
	if err != nil {
		return "", "", err
	}
	combined := append(salt, ct...)
	return pairPrefix + base64.StdEncoding.EncodeToString(combined), pin, nil
}

// DecodePairingCode decrypts a PLAINOTE-PAIR-1 pairing code using the temporary PIN.
func DecodePairingCode(code, pin string) (*PairingPayload, error) {
	code = strings.TrimSpace(code)
	pin = strings.TrimSpace(pin)
	if !strings.HasPrefix(code, pairPrefix) {
		return nil, fmt.Errorf("无效的配对码格式（应以 %s 开头）", pairPrefix)
	}
	if pin == "" {
		return nil, fmt.Errorf("请输入 4 位临时配对 PIN")
	}
	combined, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(code, pairPrefix))
	if err != nil || len(combined) < 16+5+12+16 {
		return nil, fmt.Errorf("配对码已损坏或不完整")
	}
	salt := combined[:16]
	ct := combined[16:]
	key := pbkdf2SHA256([]byte(pairKDFChars+pin), salt, pairKDFIter, 32)
	plain, err := DecryptBlob(key, ct, pairAAD)
	if err != nil {
		return nil, fmt.Errorf("临时 PIN 不正确，无法解开配对码")
	}
	var p PairingPayload
	if err := json.Unmarshal(plain, &p); err != nil {
		return nil, fmt.Errorf("配对数据解析失败：%v", err)
	}
	if p.VaultID == "" || p.WebDAVURL == "" {
		return nil, fmt.Errorf("配对码缺少必要的库身份或 WebDAV 配置")
	}
	return &p, nil
}

func (s *Server) pairExport(w http.ResponseWriter, r *http.Request) {
	v, _, _ := s.resolveVault(r)
	if v == nil {
		jsonOut(w, 400, map[string]string{"error": "没有打开的库"})
		return
	}
	cfg := v.GetConfig()
	if cfg.SyncProvider != "webdav" || cfg.WebDAVURL == "" {
		jsonOut(w, 400, map[string]string{"error": "请先为当前库配置并保存 WebDAV 同步信息"})
		return
	}
	sec := s.Secrets.Get(v.Meta.VaultID)
	rp := cfg.RemotePath
	if rp == "" {
		rp = "/Plainote/" + v.Meta.Name
	}
	payload := PairingPayload{
		VaultID:      v.Meta.VaultID,
		VaultName:    v.Meta.Name,
		WebDAVURL:    cfg.WebDAVURL,
		WebDAVUser:   cfg.WebDAVUser,
		WebDAVPass:   sec.WebDAVPassword,
		RemotePath:   rp,
		AutoSync:     cfg.AutoSync,
		SyncDelaySec: cfg.SyncDelaySec,
		E2EEEnabled:  cfg.E2EEEnabled,
		E2EEPass:     sec.E2EEPassword,
	}
	code, pin, err := EncodePairingCode(payload, "")
	if err != nil {
		jsonOut(w, 500, map[string]string{"error": err.Error()})
		return
	}
	jsonOut(w, 200, map[string]any{
		"ok":          true,
		"code":        code,
		"pin":         pin,
		"vaultName":   v.Meta.Name,
		"e2eeEnabled": cfg.E2EEEnabled,
	})
}

func (s *Server) pairImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code      string `json:"code"`
		PIN       string `json:"pin"`
		LocalName string `json:"localName"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	p, err := DecodePairingCode(body.Code, body.PIN)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}

	var targetVault *Vault
	// 1. If this device already has a vault with the exact same vaultId, reuse it
	if existingPath, ok := s.Mgr.FindByVaultID(p.VaultID); ok {
		v, err := s.Mgr.OpenVault(existingPath)
		if err != nil {
			jsonOut(w, 400, map[string]string{"error": err.Error()})
			return
		}
		targetVault = v
	} else {
		// 2. Otherwise locate or create <defaultDir>/<localName>
		name := strings.TrimSpace(body.LocalName)
		if name == "" {
			name = p.VaultName
		}
		if name == "" {
			name = "我的想法"
		}
		parentDir := s.Opts.DefaultDir
		if parentDir == "" {
			if cur := s.Mgr.Current(); cur != nil {
				parentDir = filepath.Dir(cur.Dir)
			} else {
				parentDir = s.Mgr.DataDir
			}
		}
		candidate := cleanPath(filepath.Join(parentDir, name))
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			v, err := s.Mgr.OpenVault(candidate)
			if err != nil {
				jsonOut(w, 400, map[string]string{"error": err.Error()})
				return
			}
			// If directory already has notes belonging to a DIFFERENT vaultId, refuse to overwrite
			if v.Meta.VaultID != p.VaultID && v.MessageCount() > 0 {
				jsonOut(w, 400, map[string]string{
					"error": fmt.Sprintf("本地目录「%s」已存在 %d 条属于其他库的笔记，请在下方「自定义本地库名」中换一个名字再导入配对", name, v.MessageCount()),
				})
				return
			}
			targetVault = v
		} else {
			v, err := s.Mgr.CreateVault(parentDir, name)
			if err != nil {
				jsonOut(w, 400, map[string]string{"error": err.Error()})
				return
			}
			targetVault = v
		}

		// Align vaultId to the remote vaultId
		if targetVault.Meta.VaultID != p.VaultID {
			if err := s.Mgr.AdoptVaultID(targetVault.Dir, p.VaultID, s.Secrets); err != nil {
				jsonOut(w, 400, map[string]string{"error": err.Error()})
				return
			}
		}
	}

	// Write non-secret config & device-local secrets
	cfg := targetVault.GetConfig()
	cfg.SyncProvider = "webdav"
	cfg.WebDAVURL = p.WebDAVURL
	cfg.WebDAVUser = p.WebDAVUser
	cfg.RemotePath = p.RemotePath
	cfg.AutoSync = p.AutoSync
	if p.SyncDelaySec >= 2 && p.SyncDelaySec <= 120 {
		cfg.SyncDelaySec = p.SyncDelaySec
	}
	cfg.E2EEEnabled = p.E2EEEnabled
	if err := targetVault.UpdateConfig(cfg); err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if p.WebDAVPass != "" {
		_ = s.Secrets.SetWebDAVPassword(targetVault.Meta.VaultID, p.WebDAVPass)
	}
	if p.E2EEPass != "" {
		_ = s.Secrets.SetE2EEPassword(targetVault.Meta.VaultID, p.E2EEPass)
	}
	key := VaultKey(targetVault.Dir)
	s.clearCachedDEK(key)

	// Immediately run merge sync to pull all notes
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	res, syncErr := s.runSyncForVault(ctx, targetVault, SyncOptions{
		Mode:               "merge",
		AdoptRemoteVaultID: true,
		SnapshotDir:        filepath.Join(s.Mgr.DataDir, "snapshots"),
	})
	s.broadcast(sseEvent{VaultKey: "*", Rev: targetVault.Rev(), VaultsChanged: true})

	if syncErr != nil {
		jsonOut(w, 200, map[string]any{
			"ok":          true,
			"key":         key,
			"name":        targetVault.Meta.Name,
			"syncWarning": syncErr.Error(),
			"message":     "配对配置已导入并对齐库身份，但首次拉取遇到提示：" + syncErr.Error(),
		})
		return
	}
	jsonOut(w, 200, map[string]any{
		"ok":      true,
		"key":     key,
		"name":    targetVault.Meta.Name,
		"summary": res.Summary,
		"message": fmt.Sprintf("配对成功！已连接「%s」并完成同步：%s", targetVault.Meta.Name, res.Summary),
	})
}

// syncAutoPull runs a quiet background pull when the app launches or returns to foreground,
// guarded by a 30-second per-vault cooldown to respect Nutstore rate limits.
func (s *Server) syncAutoPull(w http.ResponseWriter, r *http.Request) {
	v, key, _ := s.resolveVault(r)
	if v == nil || v.ReadOnly {
		jsonOut(w, 200, map[string]any{"skipped": true})
		return
	}
	cfg := v.GetConfig()
	if cfg.SyncProvider != "webdav" || !cfg.AutoSync || cfg.WebDAVURL == "" {
		jsonOut(w, 200, map[string]any{"skipped": true})
		return
	}
	// Do not silently run before first-time manual sync has established a baseline
	if v.LoadSyncBase().LastSyncAt == 0 {
		jsonOut(w, 200, map[string]any{"skipped": true, "reason": "not_initialized"})
		return
	}
	st := s.getSyncStatus(key)
	if st.State == "syncing" {
		jsonOut(w, 200, map[string]any{"skipped": true, "reason": "busy"})
		return
	}
	if st.LastSyncAt > 0 && time.Since(time.UnixMilli(st.LastSyncAt)) < autoPullCool {
		jsonOut(w, 200, map[string]any{"skipped": true, "reason": "cooldown"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.runSyncForVault(ctx, v, SyncOptions{
		Mode:        "merge",
		SnapshotDir: filepath.Join(s.Mgr.DataDir, "snapshots"),
	})
	if err != nil {
		jsonOut(w, 200, map[string]any{"skipped": true, "reason": err.Error()})
		return
	}
	jsonOut(w, 200, map[string]any{"ok": true, "noOp": res.NoOp, "summary": res.Summary})
}
