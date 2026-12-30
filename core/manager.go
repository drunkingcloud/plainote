package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// VaultKey computes a short, deterministic key from a canonical vault path.
// Using path hash (instead of vaultId) uniquely identifies duplicate vaultId copies
// without exposing raw filesystem paths in URLs.
func VaultKey(path string) string {
	return SHA256Hex([]byte(strings.ToLower(cleanPath(path))))[:12]
}

// VaultManager manages the global vault registry and a concurrent pool of opened Vault instances.
type VaultManager struct {
	DataDir      string
	DevicePrefix string

	mu      sync.Mutex
	reg     VaultRegistry
	current *Vault
	opened  map[string]*Vault // vaultKey -> *Vault
}

func NewVaultManager(dataDir, defaultVaultDir, devicePrefix string) (*VaultManager, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, err
	}
	if devicePrefix == "" {
		devicePrefix = "dev"
	}
	m := &VaultManager{
		DataDir:      dataDir,
		DevicePrefix: devicePrefix,
		opened:       map[string]*Vault{},
	}
	m.loadRegistry()
	if m.reg.DeviceID == "" {
		m.reg.DeviceID = NewDeviceID(devicePrefix)
		_ = m.saveRegistry()
	}

	if defaultVaultDir != "" && len(m.reg.Vaults) == 0 {
		if err := os.MkdirAll(defaultVaultDir, 0755); err != nil {
			return nil, err
		}
		if _, err := m.OpenVault(defaultVaultDir); err != nil {
			return nil, err
		}
		return m, nil
	}

	if m.reg.CurrentPath != "" {
		if v, err := m.openOrReuseLocked(m.reg.CurrentPath); err == nil {
			m.current = v
			return m, nil
		}
	}
	for _, e := range m.reg.Vaults {
		if v, err := m.openOrReuseLocked(e.Path); err == nil {
			m.current = v
			m.reg.CurrentPath = e.Path
			_ = m.saveRegistry()
			return m, nil
		}
	}
	// None of the registered vaults exist on disk anymore; prune stale entries
	// so fresh bootstrap always starts cleanly with 1 valid vault (no zombie missing entry).
	if len(m.reg.Vaults) > 0 {
		m.reg.Vaults = nil
		m.reg.CurrentPath = ""
		_ = m.saveRegistry()
	}
	if defaultVaultDir == "" {
		defaultVaultDir = filepath.Join(dataDir, "我的想法")
	}
	if err := os.MkdirAll(defaultVaultDir, 0755); err != nil {
		return nil, err
	}
	if _, err := m.OpenVault(defaultVaultDir); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *VaultManager) openOrReuseLocked(dir string) (*Vault, error) {
	target := cleanPath(dir)
	key := VaultKey(target)
	if existing, ok := m.opened[key]; ok {
		return existing, nil
	}
	v, err := OpenOrInitVault(target, m.reg.DeviceID)
	if err != nil {
		return nil, err
	}
	m.opened[key] = v
	return v, nil
}

func (m *VaultManager) regPath() string {
	return filepath.Join(m.DataDir, "vaults.json")
}

func (m *VaultManager) loadRegistry() {
	b, err := os.ReadFile(m.regPath())
	if err == nil {
		_ = json.Unmarshal(b, &m.reg)
	}
}

func (m *VaultManager) saveRegistry() error {
	b, _ := json.MarshalIndent(m.reg, "", "  ")
	return writeAtomic(m.regPath(), append(b, '\n'))
}

func cleanPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return filepath.Clean(abs)
}

func isNestedPath(a, b string) bool {
	a = strings.ToLower(cleanPath(a))
	b = strings.ToLower(cleanPath(b))
	if a == b {
		return false
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(a, b+sep) || strings.HasPrefix(b, a+sep)
}

func (m *VaultManager) Current() *Vault {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

// Resolve returns the Vault for the given vaultKey (opening it lazily into the shared pool if registered).
// If key is empty, returns Current(). Returns (vault, fallbackUsed).
func (m *VaultManager) Resolve(key string) (*Vault, bool) {
	key = strings.TrimSpace(key)
	m.mu.Lock()
	defer m.mu.Unlock()

	if key == "" {
		return m.current, false
	}
	if v, ok := m.opened[key]; ok {
		return v, false
	}
	for _, e := range m.reg.Vaults {
		if VaultKey(e.Path) == key {
			if v, err := m.openOrReuseLocked(e.Path); err == nil {
				return v, false
			}
			break
		}
	}
	return m.current, true
}

// OpenedVaults returns a snapshot of all currently loaded Vault instances (for multi-vault hot reload).
func (m *VaultManager) OpenedVaults() []*Vault {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Vault, 0, len(m.opened))
	for _, v := range m.opened {
		out = append(out, v)
	}
	return out
}

func (m *VaultManager) CreateVault(parentDir, name string) (*Vault, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("库名不能为空")
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) {
		return nil, fmt.Errorf("库名包含非法字符")
	}
	if strings.TrimSpace(parentDir) == "" {
		if m.current != nil {
			parentDir = filepath.Dir(m.current.Dir)
		} else {
			parentDir = m.DataDir
		}
	}
	target := cleanPath(filepath.Join(parentDir, name))

	m.mu.Lock()
	for _, e := range m.reg.Vaults {
		if isNestedPath(target, e.Path) {
			m.mu.Unlock()
			return nil, fmt.Errorf("不允许库套库：%s 与已有库 %s 存在包含关系", target, e.Path)
		}
	}
	m.mu.Unlock()

	if err := os.MkdirAll(target, 0755); err != nil {
		return nil, err
	}
	v, err := m.OpenVault(target)
	if err != nil {
		return nil, err
	}
	if v.Meta.Name != name && !v.ReadOnly {
		v.Meta.Name = name
		_ = v.saveMeta()
		m.mu.Lock()
		for i := range m.reg.Vaults {
			if strings.EqualFold(m.reg.Vaults[i].Path, target) {
				m.reg.Vaults[i].Name = name
			}
		}
		_ = m.saveRegistry()
		m.mu.Unlock()
	}
	return v, nil
}

func (m *VaultManager) OpenVault(dir string) (*Vault, error) {
	target := cleanPath(dir)

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, e := range m.reg.Vaults {
		if isNestedPath(target, e.Path) {
			return nil, fmt.Errorf("不允许库套库：%s 与已有库 %s 存在包含关系", target, e.Path)
		}
	}

	v, err := m.openOrReuseLocked(target)
	if err != nil {
		return nil, err
	}

	now := time.Now().UnixMilli()
	found := false
	for i := range m.reg.Vaults {
		if strings.EqualFold(cleanPath(m.reg.Vaults[i].Path), target) {
			m.reg.Vaults[i].Path = target
			m.reg.Vaults[i].Name = v.Meta.Name
			m.reg.Vaults[i].VaultID = v.Meta.VaultID
			m.reg.Vaults[i].LastOpened = now
			found = true
			break
		}
	}
	if !found {
		m.reg.Vaults = append(m.reg.Vaults, RegistryEntry{
			Path:       target,
			Name:       v.Meta.Name,
			VaultID:    v.Meta.VaultID,
			LastOpened: now,
		})
	}
	m.reg.CurrentPath = target
	m.current = v
	_ = m.saveRegistry()
	return v, nil
}

func (m *VaultManager) ForkVault(path, newName string) (*Vault, error) {
	target := cleanPath(path)
	m.mu.Lock()
	v, err := m.openOrReuseLocked(target)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if v.ReadOnly {
		return nil, fmt.Errorf("库为只读，无法重新签发库身份")
	}
	v.Meta.VaultID = NewVaultID()
	if strings.TrimSpace(newName) != "" {
		v.Meta.Name = strings.TrimSpace(newName)
	}
	if err := v.saveMeta(); err != nil {
		return nil, err
	}
	return m.OpenVault(target)
}

// FindByVaultID returns the registered path of an existing local vault with the given vaultId, if any.
func (m *VaultManager) FindByVaultID(vaultID string) (string, bool) {
	if vaultID == "" {
		return "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.reg.Vaults {
		if e.VaultID == vaultID {
			if st, err := os.Stat(e.Path); err == nil && st.IsDir() {
				return e.Path, true
			}
		}
	}
	return "", false
}

// AdoptVaultID aligns a local vault's vaultId to match an existing remote vault,
// migrating device-local secrets and resetting stale sync-base so multi-device sync links cleanly.
func (m *VaultManager) AdoptVaultID(vaultPath, newVaultID string, secrets *SecretStore) error {
	newVaultID = strings.TrimSpace(newVaultID)
	if newVaultID == "" {
		return fmt.Errorf("无效的远端 vaultId")
	}
	target := cleanPath(vaultPath)

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, e := range m.reg.Vaults {
		if e.VaultID == newVaultID && !strings.EqualFold(cleanPath(e.Path), target) {
			if st, err := os.Stat(e.Path); err == nil && st.IsDir() {
				return fmt.Errorf("本机已存在该库（%s），请直接切换到该库，无需重复绑定", e.Path)
			}
		}
	}

	v, err := m.openOrReuseLocked(target)
	if err != nil {
		return err
	}
	if v.ReadOnly {
		return fmt.Errorf("当前库为只读，无法对齐库身份")
	}
	oldID := v.Meta.VaultID
	if oldID == newVaultID {
		return nil
	}
	if secrets != nil {
		if err := secrets.Migrate(oldID, newVaultID); err != nil {
			return fmt.Errorf("迁移本机同步密码失败：%v", err)
		}
	}
	v.Meta.VaultID = newVaultID
	if err := v.saveMeta(); err != nil {
		return err
	}
	// Reset stale sync-base so 3-way merge starts cleanly against the adopted remote
	_ = v.SaveSyncBase(SyncBaseFile{DayHashes: map[string]string{}, Hashes: map[string]string{}})

	for i := range m.reg.Vaults {
		if strings.EqualFold(cleanPath(m.reg.Vaults[i].Path), target) {
			m.reg.Vaults[i].VaultID = newVaultID
		}
	}
	return m.saveRegistry()
}

func (m *VaultManager) ImportZipAsVault(parentDir, name string, zipBytes []byte) (*Vault, ImportReport, error) {
	v, err := m.CreateVault(parentDir, name)
	if err != nil {
		return nil, ImportReport{}, err
	}
	rep, err := v.ImportZip(zipBytes)
	return v, rep, err
}

func (m *VaultManager) SwitchVault(path string) (*Vault, error) {
	return m.OpenVault(path)
}

func (m *VaultManager) RelocateVault(oldPath, newPath string) (*Vault, error) {
	oldClean := cleanPath(oldPath)
	newClean := cleanPath(newPath)

	m.mu.Lock()
	delete(m.opened, VaultKey(oldClean))
	for i := range m.reg.Vaults {
		if strings.EqualFold(cleanPath(m.reg.Vaults[i].Path), oldClean) {
			m.reg.Vaults = append(m.reg.Vaults[:i], m.reg.Vaults[i+1:]...)
			break
		}
	}
	_ = m.saveRegistry()
	m.mu.Unlock()

	return m.OpenVault(newClean)
}

func (m *VaultManager) RemoveVault(path string) error {
	target := cleanPath(path)
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.reg.Vaults) <= 1 {
		return fmt.Errorf("至少需要保留一个库")
	}
	idx := -1
	for i, e := range m.reg.Vaults {
		if strings.EqualFold(cleanPath(e.Path), target) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("未找到该库")
	}
	delete(m.opened, VaultKey(target))
	m.reg.Vaults = append(m.reg.Vaults[:idx], m.reg.Vaults[idx+1:]...)
	if strings.EqualFold(cleanPath(m.reg.CurrentPath), target) {
		next := m.reg.Vaults[0]
		if v, err := m.openOrReuseLocked(next.Path); err == nil {
			m.current = v
			m.reg.CurrentPath = next.Path
		}
	}
	return m.saveRegistry()
}

func (m *VaultManager) DeleteVault(path string) error {
	target := cleanPath(path)
	if err := m.RemoveVault(target); err != nil {
		return err
	}
	return os.RemoveAll(target)
}

// ListVaults returns summaries of all registered vaults, marking activeKey (or currentPath if empty) as Current.
func (m *VaultManager) ListVaults(activeKey string) []VaultSummary {
	m.mu.Lock()
	entries := append([]RegistryEntry{}, m.reg.Vaults...)
	curKey := VaultKey(m.reg.CurrentPath)
	if activeKey != "" {
		curKey = activeKey
	}
	openedSnap := make(map[string]*Vault, len(m.opened))
	for k, v := range m.opened {
		openedSnap[k] = v
	}
	devID := m.reg.DeviceID
	m.mu.Unlock()

	firstByVaultID := map[string]string{}
	out := make([]VaultSummary, 0, len(entries))
	for _, e := range entries {
		p := cleanPath(e.Path)
		k := VaultKey(p)
		sum := VaultSummary{
			Key:     k,
			Path:    p,
			Name:    e.Name,
			VaultID: e.VaultID,
			Current: k == curKey,
		}
		if v, ok := openedSnap[k]; ok {
			sum.Name = v.Meta.Name
			sum.VaultID = v.Meta.VaultID
			sum.Count = v.MessageCount()
			sum.ReadOnly = v.ReadOnly
		} else {
			if st, err := os.Stat(p); err != nil || !st.IsDir() {
				sum.Missing = true
			} else if v, err := OpenOrInitVault(p, devID); err == nil {
				sum.Name = v.Meta.Name
				sum.VaultID = v.Meta.VaultID
				sum.Count = v.MessageCount()
				sum.ReadOnly = v.ReadOnly
			} else {
				sum.Missing = true
			}
		}
		if sum.VaultID != "" {
			if first, dup := firstByVaultID[sum.VaultID]; dup {
				sum.DuplicateCopy = true
				sum.DuplicateOfPath = first
			} else {
				firstByVaultID[sum.VaultID] = p
			}
		}
		out = append(out, sum)
	}
	return out
}
