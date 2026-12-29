package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type cachedDay struct {
	modTime int64
	size    int64
	segs    []Segment
}

// Vault manages a single Plainote folder with an incremental in-memory index.
type Vault struct {
	Dir      string
	DeviceID string
	Meta     VaultMeta
	Config   VaultConfig
	ReadOnly bool

	mu        sync.Mutex
	days      map[string]cachedDay
	rev       uint64
	loaded    bool
	cachedRev uint64
	cachedAll []Message
}

// OpenOrInitVault opens a vault folder, initializing .plainote/vault.json if missing (when writable).
// If an older .mynd/ directory exists without .plainote/, its metadata is read seamlessly.
func OpenOrInitVault(dir, deviceID string) (*Vault, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("路径不是文件夹: %s", abs)
	}

	v := &Vault{
		Dir:      abs,
		DeviceID: deviceID,
		days:     map[string]cachedDay{},
	}
	v.ReadOnly = !isDirWritable(abs)

	metaPath := filepath.Join(abs, MetaDirName, "vault.json")
	legacyMetaPath := filepath.Join(abs, LegacyMetaDirName, "vault.json")
	if b, err := os.ReadFile(metaPath); err == nil {
		_ = json.Unmarshal(b, &v.Meta)
	} else if b, err := os.ReadFile(legacyMetaPath); err == nil {
		_ = json.Unmarshal(b, &v.Meta)
		if !v.ReadOnly {
			_ = v.saveMeta()
		}
	}
	if v.Meta.VaultID == "" {
		v.Meta = VaultMeta{
			VaultID:   NewVaultID(),
			Name:      filepath.Base(abs),
			CreatedAt: time.Now().UnixMilli(),
			FormatVer: 2,
		}
		if !v.ReadOnly {
			_ = v.saveMeta()
		}
	}
	if v.Meta.Name == "" {
		v.Meta.Name = filepath.Base(abs)
	}

	cfgPath := filepath.Join(abs, MetaDirName, "config.json")
	legacyCfgPath := filepath.Join(abs, LegacyMetaDirName, "config.json")
	if b, err := os.ReadFile(cfgPath); err == nil {
		_ = json.Unmarshal(b, &v.Config)
	} else if b, err := os.ReadFile(legacyCfgPath); err == nil {
		_ = json.Unmarshal(b, &v.Config)
	}
	v.normalizeConfig()
	if !v.ReadOnly {
		if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
			_ = v.saveConfig()
		}
	}

	v.Refresh()
	if !v.ReadOnly {
		v.PurgeExpiredTrash(time.Now())
	}
	return v, nil
}

func (v *Vault) normalizeConfig() {
	if v.Config.TrashDays <= 0 {
		v.Config.TrashDays = 30
	}
	if v.Config.TombstoneDay <= 0 {
		v.Config.TombstoneDay = 90
	}
	if v.Config.SyncDelaySec < 2 {
		v.Config.SyncDelaySec = 15
	}
	if v.Config.SyncDelaySec > 120 {
		v.Config.SyncDelaySec = 120
	}
}

func isDirWritable(dir string) bool {
	probe := filepath.Join(dir, ".plainote_write_probe_"+NewID()[:6])
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0644)
	if err != nil {
		return false
	}
	_ = f.Close()
	_ = os.Remove(probe)
	return true
}

func writeAtomic(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, content, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (v *Vault) saveMeta() error {
	b, _ := json.MarshalIndent(v.Meta, "", "  ")
	return writeAtomic(filepath.Join(v.Dir, MetaDirName, "vault.json"), append(b, '\n'))
}

func (v *Vault) saveConfig() error {
	v.normalizeConfig()
	b, _ := json.MarshalIndent(v.Config, "", "  ")
	return writeAtomic(filepath.Join(v.Dir, MetaDirName, "config.json"), append(b, '\n'))
}

// UpdateConfig updates and saves non-secret vault config into .plainote/config.json.
func (v *Vault) UpdateConfig(cfg VaultConfig) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return fmt.Errorf("当前库为只读模式，无法保存配置")
	}
	v.Config = cfg
	return v.saveConfig()
}

// GetConfig returns a copy of the vault's config.
func (v *Vault) GetConfig() VaultConfig {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.Config
}

func (v *Vault) dayPath(date string) string {
	return filepath.Join(v.Dir, date+".md")
}

func (v *Vault) Rev() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.rev
}

func (v *Vault) Refresh() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.refreshLocked()
}

func (v *Vault) refreshLocked() bool {
	entries, err := os.ReadDir(v.Dir)
	if err != nil {
		return false
	}
	changed := false
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.IsDir() || !IsDayFile(e.Name()) {
			continue
		}
		date := strings.TrimSuffix(e.Name(), ".md")
		seen[date] = true
		info, err := e.Info()
		if err != nil {
			continue
		}
		mt := info.ModTime().UnixNano()
		sz := info.Size()
		if cur, ok := v.days[date]; ok && cur.modTime == mt && cur.size == sz {
			continue
		}
		b, err := os.ReadFile(v.dayPath(date))
		if err != nil {
			continue
		}
		v.days[date] = cachedDay{
			modTime: mt,
			size:    sz,
			segs:    ParseDay(date, string(b)),
		}
		changed = true
	}
	for date := range v.days {
		if !seen[date] {
			delete(v.days, date)
			changed = true
		}
	}
	if !v.loaded {
		v.loaded = true
		changed = true
	}
	if changed {
		v.rev++
	}
	return changed
}

func (v *Vault) AllMessages() []Message {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.allMessagesLocked()
}

// AllMessagesAnnotated returns a cached, sorted, ref-annotated read-only slice of all messages.
// Rebuilt only when the vault revision changes, making /api/state fast even at 30,000+ notes.
func (v *Vault) AllMessagesAnnotated() []Message {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.loaded {
		v.refreshLocked()
	}
	if v.cachedAll != nil && v.cachedRev == v.rev {
		return v.cachedAll
	}
	all := v.allMessagesLocked()
	AnnotateRefs(all)
	v.cachedAll = all
	v.cachedRev = v.rev
	return all
}

func (v *Vault) allMessagesLocked() []Message {
	if !v.loaded {
		v.refreshLocked()
	}
	var dates []string
	for d := range v.days {
		dates = append(dates, d)
	}
	sort.Strings(dates)

	var out []Message
	for _, d := range dates {
		for _, s := range v.days[d].segs {
			if s.Msg != nil {
				out = append(out, *s.Msg)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].TS != out[j].TS {
			return out[i].TS < out[j].TS
		}
		return out[i].Date < out[j].Date
	})
	return out
}

func (v *Vault) DayList() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	var dates []string
	for d := range v.days {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	return dates
}

func (v *Vault) MessageCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.loaded {
		v.refreshLocked()
	}
	n := 0
	for _, cd := range v.days {
		for _, s := range cd.segs {
			if s.Msg != nil && !s.Msg.Trashed {
				n++
			}
		}
	}
	return n
}

func (v *Vault) localIndexLocked() map[string]Message {
	all := v.allMessagesLocked()
	idx := make(map[string]Message, len(all))
	for _, m := range all {
		idx[m.ID] = m
	}
	return idx
}

func (v *Vault) saveDayLocked(date string, segs []Segment) error {
	if v.ReadOnly {
		return fmt.Errorf("当前库为只读模式，无法写入")
	}
	content := RenderDay(date, segs)
	path := v.dayPath(date)
	if err := writeAtomic(path, []byte(content)); err != nil {
		return err
	}
	info, err := os.Stat(path)
	var mt, sz int64
	if err == nil {
		mt = info.ModTime().UnixNano()
		sz = info.Size()
	}
	v.days[date] = cachedDay{modTime: mt, size: sz, segs: segs}
	v.rev++
	return nil
}

// DayBytes returns raw bytes of a daily file on disk (or rendered bytes).
func (v *Vault) DayBytes(date string) ([]byte, error) {
	return os.ReadFile(v.dayPath(date))
}

// WriteDayBytes atomically writes raw bytes for a daily file and updates memory cache.
func (v *Vault) WriteDayBytes(date string, data []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return fmt.Errorf("当前库为只读模式，无法写入")
	}
	path := v.dayPath(date)
	if err := writeAtomic(path, data); err != nil {
		return err
	}
	info, _ := os.Stat(path)
	var mt, sz int64
	if info != nil {
		mt = info.ModTime().UnixNano()
		sz = info.Size()
	}
	v.days[date] = cachedDay{modTime: mt, size: sz, segs: ParseDay(date, string(data))}
	v.rev++
	return nil
}

// RemoveDay deletes a daily file on disk and from cache.
func (v *Vault) RemoveDay(date string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return fmt.Errorf("当前库为只读模式")
	}
	_ = os.Remove(v.dayPath(date))
	delete(v.days, date)
	v.rev++
	return nil
}

func (v *Vault) AppendMessage(date, text, refID string, ts int64) (Message, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return Message{}, fmt.Errorf("当前库为只读模式，无法写入")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return Message{}, fmt.Errorf("内容为空")
	}
	if refID != "" {
		idx := v.localIndexLocked()
		target, ok := idx[refID]
		if !ok {
			return Message{}, fmt.Errorf("被引用的笔记不在当前库")
		}
		text = fmt.Sprintf("> ↩ %s <!-- ref:%s -->\n%s", MakeSnapshot(target.Text), refID, text)
	}
	msg := Message{
		ID:   NewID(),
		Date: date,
		TS:   ts,
		Dev:  v.DeviceID,
		Text: text,
	}
	Enrich(&msg)
	segs := append([]Segment{}, v.days[date].segs...)
	segs = append(segs, Segment{Raw: Serialize(&msg), Msg: &msg})
	if err := v.saveDayLocked(date, segs); err != nil {
		return Message{}, err
	}
	return msg, nil
}

func (v *Vault) MutateMessage(id string, fn func(m *Message) error) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return fmt.Errorf("当前库为只读模式，无法写入")
	}
	for date, cd := range v.days {
		for i, s := range cd.segs {
			if s.Msg != nil && s.Msg.ID == id {
				cp := *s.Msg
				if err := fn(&cp); err != nil {
					return err
				}
				cp.MTime = time.Now().UnixMilli()
				if v.DeviceID != "" {
					cp.Dev = v.DeviceID
				}
				Enrich(&cp)
				segs := append([]Segment{}, cd.segs...)
				segs[i] = Segment{Raw: Serialize(&cp), Msg: &cp}
				return v.saveDayLocked(date, segs)
			}
		}
	}
	return fmt.Errorf("找不到消息 %s", id)
}

func (v *Vault) FlipSide(id, today string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return "", fmt.Errorf("当前库为只读模式，无法写入")
	}
	for date, cd := range v.days {
		for i, s := range cd.segs {
			if s.Msg != nil && s.Msg.ID == id {
				cp := *s.Msg
				curRight := cp.Date == today
				if cp.Side == "r" {
					curRight = true
				} else if cp.Side == "l" {
					curRight = false
				}
				if curRight {
					cp.Side = "l"
				} else {
					cp.Side = "r"
				}
				if v.DeviceID != "" {
					cp.Dev = v.DeviceID
				}
				Enrich(&cp)
				segs := append([]Segment{}, cd.segs...)
				segs[i] = Segment{Raw: Serialize(&cp), Msg: &cp}
				if err := v.saveDayLocked(date, segs); err != nil {
					return "", err
				}
				return cp.Side, nil
			}
		}
	}
	return "", fmt.Errorf("找不到消息 %s", id)
}

func (v *Vault) LoadTombstones() TombstoneFile {
	tf := TombstoneFile{Items: map[string]Tombstone{}}
	b, err := os.ReadFile(filepath.Join(v.Dir, MetaDirName, "tombstones.json"))
	if err != nil {
		b, err = os.ReadFile(filepath.Join(v.Dir, LegacyMetaDirName, "tombstones.json"))
	}
	if err == nil {
		_ = json.Unmarshal(b, &tf)
		if tf.Items == nil {
			tf.Items = map[string]Tombstone{}
		}
	}
	return tf
}

func (v *Vault) saveTombstones(tf TombstoneFile) error {
	b, _ := json.MarshalIndent(tf, "", "  ")
	return writeAtomic(filepath.Join(v.Dir, MetaDirName, "tombstones.json"), append(b, '\n'))
}

// LoadSyncBase reads local-only 3-way sync baseline (.plainote/sync-base.local.json).
func (v *Vault) LoadSyncBase() SyncBaseFile {
	sb := SyncBaseFile{
		DayHashes: map[string]string{},
		Hashes:    map[string]string{},
	}
	b, err := os.ReadFile(filepath.Join(v.Dir, MetaDirName, "sync-base.local.json"))
	if err == nil {
		_ = json.Unmarshal(b, &sb)
		if sb.DayHashes == nil {
			sb.DayHashes = map[string]string{}
		}
		if sb.Hashes == nil {
			sb.Hashes = map[string]string{}
		}
	}
	return sb
}

// SaveSyncBase writes local-only 3-way sync baseline.
func (v *Vault) SaveSyncBase(sb SyncBaseFile) error {
	if v.ReadOnly {
		return nil
	}
	b, _ := json.MarshalIndent(sb, "", "  ")
	return writeAtomic(filepath.Join(v.Dir, MetaDirName, "sync-base.local.json"), append(b, '\n'))
}

func (v *Vault) PurgeExpiredTrash(now time.Time) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return 0
	}
	trashDays := v.Config.TrashDays
	if trashDays <= 0 {
		trashDays = 30
	}
	tombDays := v.Config.TombstoneDay
	if tombDays <= 0 {
		tombDays = 90
	}

	cutoff := now.AddDate(0, 0, -trashDays)
	tf := v.LoadTombstones()
	purged := 0
	tombChanged := false

	for date, cd := range v.days {
		var kept []Segment
		dayChanged := false
		for _, s := range cd.segs {
			if s.Msg != nil && s.Msg.Trashed && s.Msg.TrashDate != "" {
				if td, err := time.Parse("2006-01-02", s.Msg.TrashDate); err == nil && td.Before(cutoff) {
					tf.Items[s.Msg.ID] = Tombstone{
						ID:        s.Msg.ID,
						Date:      date,
						DeletedAt: td.UnixMilli(),
						PurgeAt:   now.AddDate(0, 0, tombDays).UnixMilli(),
						Dev:       v.DeviceID,
					}
					dayChanged = true
					tombChanged = true
					purged++
					continue
				}
			}
			kept = append(kept, s)
		}
		if dayChanged {
			_ = v.saveDayLocked(date, kept)
		}
	}

	nowMs := now.UnixMilli()
	for id, tb := range tf.Items {
		if tb.PurgeAt > 0 && tb.PurgeAt < nowMs {
			delete(tf.Items, id)
			tombChanged = true
		}
	}
	if tombChanged {
		_ = v.saveTombstones(tf)
	}
	return purged
}

var syncConflictFileRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?:\s*\([^)]*(?:冲突|conflict)[^)]*\)|\.sync-conflict-[^.]+)\.md$`)

func (v *Vault) MergeExternalConflictFiles() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return 0
	}
	entries, err := os.ReadDir(v.Dir)
	if err != nil {
		return 0
	}
	mergedFiles := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := syncConflictFileRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		date := m[1]
		fullPath := filepath.Join(v.Dir, e.Name())
		b, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var incoming []Message
		for _, seg := range ParseDay(date, string(b)) {
			if seg.Msg != nil {
				incoming = append(incoming, *seg.Msg)
			}
		}
		if len(incoming) > 0 {
			_, _, _ = v.applyIncomingLocked(incoming, nil)
		}
		_ = os.Remove(fullPath)
		mergedFiles++
	}
	return mergedFiles
}

func (v *Vault) RawDay(date string) string {
	b, _ := os.ReadFile(v.dayPath(date))
	return string(b)
}

func (v *Vault) SeedIfEmpty() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly || len(v.days) > 0 {
		return
	}
	now := time.Now()
	today := now.Format("2006-01-02")
	ts := now.UnixMilli()
	m1 := Message{
		ID:   NewID(),
		Date: today,
		TS:   ts - 2000,
		Dev:  v.DeviceID,
		Text: "欢迎使用 Plainote。所有笔记都是普通文件夹里的纯文本 Markdown，文件即真源，随时拷走随时打开。 #使用说明",
	}
	Enrich(&m1)
	m2 := Message{
		ID:   NewID(),
		Date: today,
		TS:   ts - 1000,
		Dev:  v.DeviceID,
		Text: fmt.Sprintf("> ↩ %s <!-- ref:%s -->\n试试点上面的引用跳回原文，点气泡上的 ⇄ 换边（持久写入 md），或在右上角「同步」配置 WebDAV 自动同步。", MakeSnapshot(m1.Text), m1.ID),
	}
	Enrich(&m2)
	segs := []Segment{
		{Raw: Serialize(&m1), Msg: &m1},
		{Raw: Serialize(&m2), Msg: &m2},
	}
	_ = v.saveDayLocked(today, segs)
}
