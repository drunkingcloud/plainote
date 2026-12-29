package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

type cachedDEK struct {
	keyID     string
	updatedAt int64
	dek       []byte
}

func (s *Server) getCachedDEK(vaultKey string, meta *E2EEMeta) []byte {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if s.dekCache == nil {
		return nil
	}
	c, ok := s.dekCache[vaultKey]
	if !ok || c.keyID != meta.KeyID || c.updatedAt != meta.UpdatedAt {
		return nil
	}
	return c.dek
}

func (s *Server) setCachedDEK(vaultKey string, meta *E2EEMeta, dek []byte) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if s.dekCache == nil {
		s.dekCache = map[string]cachedDEK{}
	}
	cp := make([]byte, len(dek))
	copy(cp, dek)
	s.dekCache[vaultKey] = cachedDEK{keyID: meta.KeyID, updatedAt: meta.UpdatedAt, dek: cp}
}

func (s *Server) clearCachedDEK(vaultKey string) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	delete(s.dekCache, vaultKey)
}

// resolveEffectiveTransport inspects remote .plainote/e2ee.json and enforces strict anti-mixup protection.
// If remote is encrypted and local is unlocked, wraps rawTr in EncryptedTransport.
// If remote is encrypted and local is locked, returns ErrE2EELocked / ErrE2EEBadPassword to prevent plaintext leaks.
func (s *Server) resolveEffectiveTransport(ctx context.Context, v *Vault, rawTr Transport) (Transport, *E2EEMeta, error) {
	key := VaultKey(v.Dir)
	meta, _, err := LoadRemoteE2EEMeta(ctx, rawTr)
	if err != nil {
		return nil, nil, err
	}
	cfg := v.GetConfig()

	if meta == nil {
		if cfg.E2EEEnabled {
			return nil, nil, fmt.Errorf("本库已开启端到端加密，但远端未找到 e2ee.json，已阻止明文同步。请在「端到端加密」页重新启用或停用")
		}
		return rawTr, nil, nil
	}

	// Remote IS encrypted: ensure local has unlocked DEK
	if dek := s.getCachedDEK(key, meta); dek != nil {
		return NewEncryptedTransport(rawTr, dek), meta, nil
	}
	pwd := s.Secrets.Get(v.Meta.VaultID).E2EEPassword
	if pwd == "" {
		return nil, meta, fmt.Errorf("远端已启用端到端加密（密钥 #%s），请先在「端到端加密」页输入主密码解锁，已阻止明文同步", meta.KeyID)
	}
	dek, err := UnwrapDEK(meta, pwd)
	if err != nil {
		return nil, meta, fmt.Errorf("本机保存的主密码无法解锁远端密钥 #%s，请在「端到端加密」页重新输入主密码", meta.KeyID)
	}
	s.setCachedDEK(key, meta, dek)
	if !cfg.E2EEEnabled && !v.ReadOnly {
		cfg.E2EEEnabled = true
		_ = v.UpdateConfig(cfg)
	}
	return NewEncryptedTransport(rawTr, dek), meta, nil
}

// e2eeStatus returns Joplin-style encryption status for the current vault.
func (s *Server) e2eeStatus(w http.ResponseWriter, r *http.Request) {
	v, key, _ := s.resolveVault(r)
	if v == nil {
		jsonOut(w, 400, map[string]string{"error": "没有打开的库"})
		return
	}
	cfg := v.GetConfig()
	if cfg.SyncProvider != "webdav" || cfg.WebDAVURL == "" {
		jsonOut(w, 200, map[string]any{
			"state":            "unconfigured",
			"hasLocalPassword": s.Secrets.HasE2EEPassword(v.Meta.VaultID),
			"message":          "请先在「WebDAV 同步」页配置并保存服务器地址与账号密码。",
		})
		return
	}

	rawTr, err := s.buildTransport(v, "", "", "", "")
	if err != nil {
		jsonOut(w, 200, map[string]any{"state": "error", "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	meta, _, err := LoadRemoteE2EEMeta(ctx, rawTr)
	if err != nil {
		jsonOut(w, 200, map[string]any{"state": "error", "error": err.Error()})
		return
	}
	if meta == nil {
		jsonOut(w, 200, map[string]any{
			"state":            "disabled",
			"localConfigE2EE":  cfg.E2EEEnabled,
			"hasLocalPassword": s.Secrets.HasE2EEPassword(v.Meta.VaultID),
		})
		return
	}

	if dek := s.getCachedDEK(key, meta); dek != nil {
		jsonOut(w, 200, map[string]any{
			"state":            "unlocked",
			"keyId":            meta.KeyID,
			"kdf":              meta.KDF,
			"iterations":       meta.Iterations,
			"createdAt":        meta.CreatedAt,
			"updatedAt":        meta.UpdatedAt,
			"hasLocalPassword": true,
		})
		return
	}
	pwd := s.Secrets.Get(v.Meta.VaultID).E2EEPassword
	if pwd != "" {
		if dek, err := UnwrapDEK(meta, pwd); err == nil {
			s.setCachedDEK(key, meta, dek)
			if !cfg.E2EEEnabled && !v.ReadOnly {
				cfg.E2EEEnabled = true
				_ = v.UpdateConfig(cfg)
			}
			jsonOut(w, 200, map[string]any{
				"state":            "unlocked",
				"keyId":            meta.KeyID,
				"kdf":              meta.KDF,
				"iterations":       meta.Iterations,
				"createdAt":        meta.CreatedAt,
				"updatedAt":        meta.UpdatedAt,
				"hasLocalPassword": true,
			})
			return
		}
	}

	jsonOut(w, 200, map[string]any{
		"state":            "locked",
		"keyId":            meta.KeyID,
		"kdf":              meta.KDF,
		"iterations":       meta.Iterations,
		"createdAt":        meta.CreatedAt,
		"updatedAt":        meta.UpdatedAt,
		"hasLocalPassword": pwd != "",
	})
}

func (s *Server) e2eeEnable(w http.ResponseWriter, r *http.Request) {
	v, key, _ := s.resolveVault(r)
	if v == nil || v.ReadOnly {
		jsonOut(w, 400, map[string]string{"error": "当前库不可写"})
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if len(strings.TrimSpace(body.Password)) < 4 {
		jsonOut(w, 400, map[string]string{"error": "主密码至少需要 4 个字符"})
		return
	}

	rawTr, err := s.buildTransport(v, "", "", "", "")
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	// Check if remote is already encrypted
	if existing, _, err := LoadRemoteE2EEMeta(ctx, rawTr); err != nil {
		jsonOut(w, 400, map[string]string{"error": "检查远端状态失败：" + err.Error()})
		return
	} else if existing != nil {
		jsonOut(w, 400, map[string]string{"error": fmt.Sprintf("远端已存在加密密钥 #%s，请直接输入主密码解锁", existing.KeyID)})
		return
	}

	meta, dek, err := NewE2EEMeta(body.Password, DefaultE2EEIter)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := SaveRemoteE2EEMeta(ctx, rawTr, meta, ""); err != nil {
		jsonOut(w, 400, map[string]string{"error": "上传加密主密钥失败：" + err.Error()})
		return
	}
	if err := s.Secrets.SetE2EEPassword(v.Meta.VaultID, body.Password); err != nil {
		jsonOut(w, 500, map[string]string{"error": "保存本机主密码失败：" + err.Error()})
		return
	}
	s.setCachedDEK(key, meta, dek)
	cfg := v.GetConfig()
	cfg.E2EEEnabled = true
	_ = v.UpdateConfig(cfg)

	// Upload encrypted copy of all local notes + encrypted manifest
	encTr := NewEncryptedTransport(rawTr, dek)
	res, err := NewSyncEngine(v, encTr).Sync(ctx, SyncOptions{
		Mode:               "keep_local",
		ForceVaultMismatch: true,
		SnapshotDir:        filepath.Join(s.Mgr.DataDir, "snapshots"),
	})
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": "加密上传失败：" + err.Error()})
		return
	}

	// Clean up any leftover remote plaintext files so cloud provider cannot read old plaintext
	_ = rawTr.Delete(ctx, remoteManifestPath)
	_ = rawTr.Delete(ctx, remoteTombstonesPath)
	if items, err := rawTr.List(ctx, ""); err == nil {
		for _, it := range items {
			if !it.IsDir && IsDayFile(it.Name) {
				_ = rawTr.Delete(ctx, it.Name)
			}
		}
	}

	s.setSyncStatus(v, SyncStatus{State: "ok", LastSyncAt: res.SyncedAt, LastSummary: "已启用端到端加密并完成加密上传"})
	jsonOut(w, 200, map[string]any{
		"ok":           true,
		"keyId":        meta.KeyID,
		"uploadedDays": res.UploadedDays,
		"snapshotPath": res.SnapshotPath,
		"message":      fmt.Sprintf("已启用端到端加密（密钥 #%s），已加密上传 %d 天笔记并清理远端明文。", meta.KeyID, res.UploadedDays),
	})
}

func (s *Server) e2eeUnlock(w http.ResponseWriter, r *http.Request) {
	v, key, _ := s.resolveVault(r)
	if v == nil {
		jsonOut(w, 400, map[string]string{"error": "没有打开的库"})
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Password == "" {
		jsonOut(w, 400, map[string]string{"error": "请输入主密码"})
		return
	}

	rawTr, err := s.buildTransport(v, "", "", "", "")
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	meta, _, err := LoadRemoteE2EEMeta(ctx, rawTr)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if meta == nil {
		jsonOut(w, 400, map[string]string{"error": "远端未启用端到端加密"})
		return
	}

	dek, err := UnwrapDEK(meta, body.Password)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": ErrE2EEBadPassword.Error()})
		return
	}
	if err := s.Secrets.SetE2EEPassword(v.Meta.VaultID, body.Password); err != nil {
		jsonOut(w, 500, map[string]string{"error": "保存本机密码失败：" + err.Error()})
		return
	}
	s.setCachedDEK(key, meta, dek)
	if !v.ReadOnly {
		cfg := v.GetConfig()
		cfg.E2EEEnabled = true
		_ = v.UpdateConfig(cfg)
	}
	s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})
	jsonOut(w, 200, map[string]any{
		"ok":      true,
		"keyId":   meta.KeyID,
		"message": fmt.Sprintf("解锁成功（密钥 #%s）！现在可以正常加密同步。", meta.KeyID),
	})
}

func (s *Server) e2eeChangePassword(w http.ResponseWriter, r *http.Request) {
	v, key, _ := s.resolveVault(r)
	if v == nil {
		jsonOut(w, 400, map[string]string{"error": "没有打开的库"})
		return
	}
	var body struct {
		OldPassword string `json:"oldPassword"`
		NewPassword string `json:"newPassword"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.OldPassword == "" || len(strings.TrimSpace(body.NewPassword)) < 4 {
		jsonOut(w, 400, map[string]string{"error": "请输入旧主密码与至少 4 位的新主密码"})
		return
	}

	rawTr, err := s.buildTransport(v, "", "", "", "")
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	meta, etag, err := LoadRemoteE2EEMeta(ctx, rawTr)
	if err != nil || meta == nil {
		jsonOut(w, 400, map[string]string{"error": "远端未启用端到端加密或读取失败"})
		return
	}
	newMeta, dek, err := RewrapDEK(meta, body.OldPassword, body.NewPassword)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := SaveRemoteE2EEMeta(ctx, rawTr, newMeta, etag); err != nil {
		jsonOut(w, 400, map[string]string{"error": "更新远端密钥文件失败：" + err.Error()})
		return
	}
	_ = s.Secrets.SetE2EEPassword(v.Meta.VaultID, body.NewPassword)
	s.setCachedDEK(key, newMeta, dek)
	jsonOut(w, 200, map[string]any{
		"ok":      true,
		"keyId":   newMeta.KeyID,
		"message": fmt.Sprintf("主密码已修改（主密钥 #%s 保持不变，无需重传历史笔记）。其他设备下次同步时输入新主密码即可。", newMeta.KeyID),
	})
}

func (s *Server) e2eeDisable(w http.ResponseWriter, r *http.Request) {
	v, key, _ := s.resolveVault(r)
	if v == nil || v.ReadOnly {
		jsonOut(w, 400, map[string]string{"error": "当前库不可写"})
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Password == "" {
		jsonOut(w, 400, map[string]string{"error": "请输入当前主密码以确认停用加密"})
		return
	}

	rawTr, err := s.buildTransport(v, "", "", "", "")
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	meta, _, err := LoadRemoteE2EEMeta(ctx, rawTr)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if meta != nil {
		dek, err := UnwrapDEK(meta, body.Password)
		if err != nil {
			jsonOut(w, 400, map[string]string{"error": ErrE2EEBadPassword.Error()})
			return
		}
		// Final encrypted merge so local has latest notes before switching back to plaintext
		_, _ = NewSyncEngine(v, NewEncryptedTransport(rawTr, dek)).Sync(ctx, SyncOptions{
			Mode:        "merge",
			SnapshotDir: filepath.Join(s.Mgr.DataDir, "snapshots"),
		})
	}

	// Push plaintext to remote
	res, err := NewSyncEngine(v, rawTr).Sync(ctx, SyncOptions{
		Mode:               "keep_local",
		ForceVaultMismatch: true,
	})
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": "恢复明文上传失败：" + err.Error()})
		return
	}

	// Remove remote e2ee.json and .enc files
	_ = rawTr.Delete(ctx, remoteE2EEMetaPath)
	_ = rawTr.Delete(ctx, remoteManifestPath+e2eeEncryptedExt)
	_ = rawTr.Delete(ctx, remoteTombstonesPath+e2eeEncryptedExt)
	if items, err := rawTr.List(ctx, ""); err == nil {
		for _, it := range items {
			if !it.IsDir && strings.HasSuffix(it.Name, ".md"+e2eeEncryptedExt) {
				_ = rawTr.Delete(ctx, it.Name)
			}
		}
	}

	s.clearCachedDEK(key)
	_ = s.Secrets.SetE2EEPassword(v.Meta.VaultID, "")
	cfg := v.GetConfig()
	cfg.E2EEEnabled = false
	_ = v.UpdateConfig(cfg)

	s.setSyncStatus(v, SyncStatus{State: "ok", LastSyncAt: res.SyncedAt, LastSummary: "已停用端到端加密并恢复明文同步"})
	jsonOut(w, 200, map[string]any{
		"ok":      true,
		"message": "已停用端到端加密，远端已恢复为明文 Markdown。",
	})
}
