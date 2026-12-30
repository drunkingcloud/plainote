package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	remoteManifestPath   = MetaDirName + "/manifest.json"
	remoteTombstonesPath = MetaDirName + "/tombstones.json"
)

// ManifestDay stores content fingerprint of one daily yyyy-MM-dd.md file.
type ManifestDay struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// RemoteManifest is stored at <remotePath>/.plainote/manifest.json for single-GET incremental sync.
type RemoteManifest struct {
	VaultID          string                 `json:"vaultId"`
	VaultName        string                 `json:"vaultName"`
	Rev              int64                  `json:"rev"`
	UpdatedAt        int64                  `json:"updatedAt"`
	UpdatedBy        string                 `json:"updatedBy,omitempty"`
	Days             map[string]ManifestDay `json:"days"`
	TombstonesSHA256 string                 `json:"tombstonesSha256,omitempty"`
}

// SyncPreview summarizes what will happen before committing a sync (especially first-time setup).
type SyncPreview struct {
	FirstTime       bool   `json:"firstTime"`
	RemoteEmpty     bool   `json:"remoteEmpty"`
	RemoteVaultID   string `json:"remoteVaultId,omitempty"`
	RemoteVaultName string `json:"remoteVaultName,omitempty"`
	LocalVaultID    string `json:"localVaultId"`
	VaultMismatch   bool   `json:"vaultMismatch"`
	LocalEmpty      bool   `json:"localEmpty"`
	LocalDays       int    `json:"localDays"`
	RemoteDays      int    `json:"remoteDays"`
	ToUpload        int    `json:"toUpload"`
	ToDownload      int    `json:"toDownload"`
	ToMerge         int    `json:"toMerge"`
	Summary         string `json:"summary"`
}

// SyncOptions controls how Sync executes.
type SyncOptions struct {
	Mode               string // "merge" (default), "keep_local", "use_remote"
	ForceVaultMismatch bool
	AdoptRemoteVaultID bool
	OnAdoptVaultID     func(newVaultID string) error
	SnapshotDir        string // where to save pre-sync local zip snapshot
}

// SyncResult is returned after a sync run.
type SyncResult struct {
	Mode         string      `json:"mode"`
	NoOp         bool        `json:"noOp"`
	UploadedDays int         `json:"uploadedDays"`
	Downloaded   int         `json:"downloadedDays"`
	Added        int         `json:"added"`
	Updated      int         `json:"updated"`
	Deleted      int         `json:"deleted"`
	Conflicts    int         `json:"conflicts"`
	SnapshotPath string      `json:"snapshotPath,omitempty"`
	Items        []MergeItem `json:"items,omitempty"`
	SyncedAt     int64       `json:"syncedAt"`
	Summary      string      `json:"summary"`
}

// SyncEngine coordinates incremental manifest sync between a Vault and any Transport.
type SyncEngine struct {
	Vault     *Vault
	Transport Transport
}

func NewSyncEngine(v *Vault, t Transport) *SyncEngine {
	return &SyncEngine{Vault: v, Transport: t}
}

func (e *SyncEngine) loadRemoteManifest(ctx context.Context) (*RemoteManifest, string, error) {
	b, etag, err := e.Transport.Get(ctx, remoteManifestPath)
	if errors.Is(err, ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var m RemoteManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, etag, fmt.Errorf("远端 manifest.json 解析失败: %v", err)
	}
	if m.Days == nil {
		m.Days = map[string]ManifestDay{}
	}
	return &m, etag, nil
}

func (e *SyncEngine) localDayHashes() map[string]ManifestDay {
	out := map[string]ManifestDay{}
	for _, d := range e.Vault.DayList() {
		b, err := e.Vault.DayBytes(d)
		if err != nil {
			continue
		}
		out[d] = ManifestDay{SHA256: SHA256Hex(b), Size: int64(len(b))}
	}
	return out
}

func (e *SyncEngine) saveSnapshot(snapshotDir string) (string, error) {
	if snapshotDir == "" {
		return "", nil
	}
	if err := os.MkdirAll(snapshotDir, 0755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("snapshot-%s-%s.zip", e.Vault.Meta.VaultID[:8], time.Now().Format("20060102-150405"))
	full := filepath.Join(snapshotDir, name)
	f, err := os.Create(full)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := e.Vault.ExportZip(f); err != nil {
		return "", err
	}
	return full, nil
}

// Preview performs a read-only dry run against the remote backend.
func (e *SyncEngine) Preview(ctx context.Context) (*SyncPreview, error) {
	e.Vault.Refresh()
	sb := e.Vault.LoadSyncBase()
	localDays := e.localDayHashes()

	rm, _, err := e.loadRemoteManifest(ctx)
	if err != nil {
		return nil, err
	}

	p := &SyncPreview{
		FirstTime:    sb.LastSyncAt == 0,
		LocalVaultID: e.Vault.Meta.VaultID,
		LocalEmpty:   len(localDays) == 0,
		LocalDays:    len(localDays),
	}

	if rm == nil {
		// Check if remote folder already has raw yyyy-MM-dd.md files without a manifest
		remoteRawDays := 0
		if items, err := e.Transport.List(ctx, ""); err == nil {
			for _, it := range items {
				if !it.IsDir && IsDayFile(it.Name) {
					remoteRawDays++
				}
			}
		}
		p.RemoteEmpty = remoteRawDays == 0
		p.RemoteDays = remoteRawDays
		p.ToUpload = len(localDays)
		p.ToDownload = remoteRawDays
		if p.RemoteEmpty {
			p.Summary = fmt.Sprintf("远端目录为空，首次同步将上传本地 %d 天的笔记。", p.LocalDays)
		} else {
			p.Summary = fmt.Sprintf("远端发现 %d 个未初始化清单的日记文件，建议选择「合并」。", remoteRawDays)
		}
		return p, nil
	}

	p.RemoteVaultID = rm.VaultID
	p.RemoteVaultName = rm.VaultName
	p.RemoteDays = len(rm.Days)
	if rm.VaultID != "" && rm.VaultID != e.Vault.Meta.VaultID {
		p.VaultMismatch = true
	}

	allDates := map[string]bool{}
	for d := range localDays {
		allDates[d] = true
	}
	for d := range rm.Days {
		allDates[d] = true
	}
	for d := range allDates {
		loc, hasLoc := localDays[d]
		rem, hasRem := rm.Days[d]
		baseHash := sb.DayHashes[d]
		switch {
		case hasLoc && !hasRem:
			p.ToUpload++
		case !hasLoc && hasRem:
			p.ToDownload++
		case loc.SHA256 == rem.SHA256:
			// identical
		case baseHash != "" && loc.SHA256 == baseHash:
			p.ToDownload++
		case baseHash != "" && rem.SHA256 == baseHash:
			p.ToUpload++
		default:
			p.ToMerge++
		}
	}

	if p.VaultMismatch {
		p.Summary = fmt.Sprintf("警告：远端属于另一个库「%s」(vaultId: %s)，与当前库不同！请核对远端路径防止串库，或显式选择合并/覆盖。", rm.VaultName, rm.VaultID)
	} else if p.ToUpload == 0 && p.ToDownload == 0 && p.ToMerge == 0 {
		p.Summary = "本地与远端已是最新状态，无需传输。"
	} else {
		p.Summary = fmt.Sprintf("预计上传 %d 天、拉取 %d 天、消息级合并 %d 天。", p.ToUpload, p.ToDownload, p.ToMerge)
	}
	return p, nil
}

// Sync runs a full incremental sync with automatic 1-time retry on concurrent remote modification.
func (e *SyncEngine) Sync(ctx context.Context, opts SyncOptions) (*SyncResult, error) {
	res, err := e.syncOnce(ctx, opts)
	if errors.Is(err, ErrPreconditionFailed) {
		// One automatic retry if another device pushed mid-sync
		return e.syncOnce(ctx, opts)
	}
	return res, err
}

func (e *SyncEngine) syncOnce(ctx context.Context, opts SyncOptions) (*SyncResult, error) {
	if e.Vault.ReadOnly {
		return nil, fmt.Errorf("当前库为只读模式，无法同步")
	}
	if opts.Mode == "" {
		opts.Mode = "merge"
	}
	e.Vault.Refresh()
	sb := e.Vault.LoadSyncBase()
	localDays := e.localDayHashes()

	rm, rmETag, err := e.loadRemoteManifest(ctx)
	if err != nil {
		return nil, err
	}

	// Vault <-> Remote mapping guard (with automatic adoption for empty local vaults or explicit adopt)
	if rm != nil && rm.VaultID != "" && rm.VaultID != e.Vault.Meta.VaultID {
		if (len(localDays) == 0 || opts.AdoptRemoteVaultID) && opts.OnAdoptVaultID != nil {
			if err := opts.OnAdoptVaultID(rm.VaultID); err != nil {
				return nil, err
			}
			sb = e.Vault.LoadSyncBase()
		} else if !opts.ForceVaultMismatch {
			return nil, fmt.Errorf("远端目录属于库「%s」(%s)，与当前库身份不同。如果这就是同一个库，请点击「对齐身份并合并」；否则请更换远端路径以防串库", rm.VaultName, rm.VaultID)
		}
	}

	// Ensure remote folders exist
	if err := e.Transport.MkdirAll(ctx, MetaDirName); err != nil {
		return nil, fmt.Errorf("创建远端目录失败: %v", err)
	}

	res := &SyncResult{Mode: opts.Mode}

	// Pre-sync safety snapshot on first sync or destructive mode
	if (sb.LastSyncAt == 0 || opts.Mode == "use_remote") && opts.SnapshotDir != "" {
		if snap, err := e.saveSnapshot(opts.SnapshotDir); err == nil {
			res.SnapshotPath = snap
		}
	}

	// Handle use_remote mode
	if opts.Mode == "use_remote" {
		if rm == nil {
			return nil, fmt.Errorf("远端没有可恢复的清单数据")
		}
		// Remove local days not on remote
		for d := range localDays {
			if _, ok := rm.Days[d]; !ok {
				_ = e.Vault.RemoveDay(d)
			}
		}
		for d := range rm.Days {
			b, _, err := e.Transport.Get(ctx, d+".md")
			if err != nil {
				return nil, fmt.Errorf("下载 %s.md 失败: %v", d, err)
			}
			if err := e.Vault.WriteDayBytes(d, b); err != nil {
				return nil, err
			}
			res.Downloaded++
		}
		if rm.TombstonesSHA256 != "" {
			if tbBytes, _, err := e.Transport.Get(ctx, remoteTombstonesPath); err == nil {
				var tf TombstoneFile
				if json.Unmarshal(tbBytes, &tf) == nil && tf.Items != nil {
					_ = e.Vault.saveTombstones(tf)
				}
			}
		}
		e.updateSyncBase(rm.Rev)
		res.SyncedAt = time.Now().UnixMilli()
		res.Summary = fmt.Sprintf("已用远端覆盖本地（拉取 %d 天），本地备份已保存。", res.Downloaded)
		return res, nil
	}

	// Fast no-op check for merge mode
	if opts.Mode == "merge" && rm != nil && rm.Rev == sb.RemoteRev && e.localMatchesBase(localDays, sb) {
		res.NoOp = true
		res.SyncedAt = time.Now().UnixMilli()
		res.Summary = "本地与远端均无变化（仅 1 次清单检查）。"
		return res, nil
	}

	// Build working remote manifest
	if rm == nil {
		rm = &RemoteManifest{
			VaultID:   e.Vault.Meta.VaultID,
			VaultName: e.Vault.Meta.Name,
			Rev:       0,
			Days:      map[string]ManifestDay{},
		}
		// Discover any pre-existing raw md files if remote had no manifest yet
		if opts.Mode == "merge" {
			if items, err := e.Transport.List(ctx, ""); err == nil {
				for _, it := range items {
					if !it.IsDir && IsDayFile(it.Name) {
						d := strings.TrimSuffix(it.Name, ".md")
						rm.Days[d] = ManifestDay{SHA256: "unknown", Size: it.Size}
					}
				}
			}
		}
	}

	// 1. Merge tombstones (for merge mode)
	localTombs := e.Vault.LoadTombstones()
	tombBytesLocal, _ := json.MarshalIndent(localTombs, "", "  ")
	localTombSHA := SHA256Hex(tombBytesLocal)

	if opts.Mode == "merge" && rm.TombstonesSHA256 != "" && rm.TombstonesSHA256 != localTombSHA {
		if tbBytes, _, err := e.Transport.Get(ctx, remoteTombstonesPath); err == nil {
			var remoteTombs TombstoneFile
			if json.Unmarshal(tbBytes, &remoteTombs) == nil && remoteTombs.Items != nil {
				delCount, tConflicts := e.Vault.ApplyTombstones(remoteTombs.Items, sb.Hashes)
				res.Deleted += delCount
				res.Conflicts += len(tConflicts)
				res.Items = append(res.Items, tConflicts...)
				for id, tb := range remoteTombs.Items {
					if _, exists := localTombs.Items[id]; !exists {
						localTombs.Items[id] = tb
					}
				}
				_ = e.Vault.saveTombstones(localTombs)
				tombBytesLocal, _ = json.MarshalIndent(localTombs, "", "  ")
				localTombSHA = SHA256Hex(tombBytesLocal)
			}
		}
	}

	// 2. Pull & 3-way message-level merge for remote days that differ
	if opts.Mode == "merge" {
		var datesToPull []string
		for d, remDay := range rm.Days {
			locDay, hasLoc := localDays[d]
			baseHash := sb.DayHashes[d]
			if hasLoc && locDay.SHA256 == remDay.SHA256 {
				continue
			}
			// If remote hasn't changed since last sync, only local changed -> no need to pull
			if baseHash != "" && remDay.SHA256 == baseHash {
				continue
			}
			datesToPull = append(datesToPull, d)
		}
		sort.Strings(datesToPull)

		for _, d := range datesToPull {
			b, _, err := e.Transport.Get(ctx, d+".md")
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("下载 %s.md 失败: %v", d, err)
			}
			res.Downloaded++
			var incoming []Message
			for _, seg := range ParseDay(d, string(b)) {
				if seg.Msg != nil {
					// Skip messages already in local tombstones
					if _, dead := localTombs.Items[seg.Msg.ID]; dead {
						continue
					}
					incoming = append(incoming, *seg.Msg)
				}
			}
			e.Vault.mu.Lock()
			rep, items, mergeErr := e.Vault.applyIncomingLocked(incoming, sb.Hashes)
			e.Vault.mu.Unlock()
			if mergeErr != nil {
				return nil, mergeErr
			}
			res.Added += rep.Added
			res.Updated += rep.Updated
			res.Conflicts += rep.Conflicts
			for _, it := range items {
				if it.Action != "skipped" {
					res.Items = append(res.Items, it)
				}
			}
		}
	}

	// 3. Recompute local hashes after merge & upload changed days
	postLocalDays := e.localDayHashes()
	newManifest := RemoteManifest{
		VaultID:          e.Vault.Meta.VaultID,
		VaultName:        e.Vault.Meta.Name,
		Rev:              rm.Rev + 1,
		UpdatedAt:        time.Now().UnixMilli(),
		UpdatedBy:        e.Vault.DeviceID,
		Days:             map[string]ManifestDay{},
		TombstonesSHA256: rm.TombstonesSHA256,
	}

	var datesToPush []string
	for d, locDay := range postLocalDays {
		newManifest.Days[d] = locDay
		remDay, hasRem := rm.Days[d]
		if opts.Mode == "keep_local" || !hasRem || remDay.SHA256 != locDay.SHA256 {
			datesToPush = append(datesToPush, d)
		}
	}
	sort.Strings(datesToPush)

	// Guard against concurrent modification before writing manifest (for servers without If-Match like Nutstore)
	if !e.Transport.Capabilities().SupportsIfMatch && rmETag != "" {
		if latestRM, latestETag, err := e.loadRemoteManifest(ctx); err == nil && latestRM != nil {
			if (latestETag != "" && latestETag != rmETag) || latestRM.Rev != rm.Rev {
				return nil, ErrPreconditionFailed
			}
		}
	}

	for _, d := range datesToPush {
		b, err := e.Vault.DayBytes(d)
		if err != nil {
			continue
		}
		if _, err := e.Transport.Put(ctx, d+".md", b, ""); err != nil {
			return nil, fmt.Errorf("上传 %s.md 失败: %v", d, err)
		}
		res.UploadedDays++
	}

	// In keep_local mode, delete remote days that don't exist locally
	if opts.Mode == "keep_local" {
		for d := range rm.Days {
			if _, ok := postLocalDays[d]; !ok {
				_ = e.Transport.Delete(ctx, d+".md")
			}
		}
	}

	// Upload tombstones if non-empty and changed
	if len(localTombs.Items) > 0 && localTombSHA != rm.TombstonesSHA256 {
		if _, err := e.Transport.Put(ctx, remoteTombstonesPath, append(tombBytesLocal, '\n'), ""); err != nil {
			return nil, fmt.Errorf("上传 tombstones.json 失败: %v", err)
		}
		newManifest.TombstonesSHA256 = localTombSHA
	}

	// Upload updated manifest if anything was pushed or remote had no manifest
	if res.UploadedDays > 0 || rm.Rev == 0 || newManifest.TombstonesSHA256 != rm.TombstonesSHA256 || opts.Mode == "keep_local" {
		mBytes, _ := json.MarshalIndent(newManifest, "", "  ")
		if _, err := e.Transport.Put(ctx, remoteManifestPath, append(mBytes, '\n'), rmETag); err != nil {
			return nil, fmt.Errorf("更新远端 manifest.json 失败: %w", err)
		}
		e.updateSyncBase(newManifest.Rev)
	} else {
		e.updateSyncBase(rm.Rev)
	}

	res.SyncedAt = time.Now().UnixMilli()
	res.Summary = fmt.Sprintf("同步完成：上传 %d 天，拉取 %d 天（新增 %d / 更新 %d / 删除 %d / 冲突 %d）。",
		res.UploadedDays, res.Downloaded, res.Added, res.Updated, res.Deleted, res.Conflicts)
	return res, nil
}

func (e *SyncEngine) localMatchesBase(localDays map[string]ManifestDay, sb SyncBaseFile) bool {
	if len(localDays) != len(sb.DayHashes) {
		return false
	}
	for d, ld := range localDays {
		if sb.DayHashes[d] != ld.SHA256 {
			return false
		}
	}
	return true
}

func (e *SyncEngine) updateSyncBase(remoteRev int64) {
	dayHashes := map[string]string{}
	for d, md := range e.localDayHashes() {
		dayHashes[d] = md.SHA256
	}
	msgHashes := map[string]string{}
	for _, m := range e.Vault.AllMessages() {
		msgHashes[m.ID] = MessageContentHash(m)
	}
	_ = e.Vault.SaveSyncBase(SyncBaseFile{
		LastSyncAt: time.Now().UnixMilli(),
		RemoteRev:  remoteRev,
		DayHashes:  dayHashes,
		Hashes:     msgHashes,
	})
}
