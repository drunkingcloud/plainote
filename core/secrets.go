package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// SecretStore stores sensitive credentials (e.g. WebDAV app passwords) strictly in
// the device-local app data directory (never inside any vault folder, never synced).
type SecretStore struct {
	path string
	mu   sync.Mutex
	data map[string]VaultSecret
}

type VaultSecret struct {
	WebDAVPassword string `json:"webdavPassword,omitempty"`
	E2EEPassword   string `json:"e2eePassword,omitempty"`
}

func NewSecretStore(appDataDir string) *SecretStore {
	s := &SecretStore{
		path: filepath.Join(appDataDir, "secrets.json"),
		data: map[string]VaultSecret{},
	}
	s.load()
	return s
}

func (s *SecretStore) load() {
	b, err := os.ReadFile(s.path)
	if err == nil {
		_ = json.Unmarshal(b, &s.data)
		if s.data == nil {
			s.data = map[string]VaultSecret{}
		}
	}
}

func (s *SecretStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s.data, "", "  ")
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *SecretStore) Get(vaultID string) VaultSecret {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[vaultID]
}

func (s *SecretStore) SetWebDAVPassword(vaultID, password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sec := s.data[vaultID]
	sec.WebDAVPassword = password
	s.data[vaultID] = sec
	return s.saveLocked()
}

func (s *SecretStore) HasWebDAVPassword(vaultID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[vaultID].WebDAVPassword != ""
}

func (s *SecretStore) SetE2EEPassword(vaultID, password string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sec := s.data[vaultID]
	sec.E2EEPassword = password
	s.data[vaultID] = sec
	return s.saveLocked()
}

func (s *SecretStore) HasE2EEPassword(vaultID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[vaultID].E2EEPassword != ""
}

// Migrate copies saved credentials from oldVaultID to newVaultID when adopting a remote vault identity.
func (s *SecretStore) Migrate(oldVaultID, newVaultID string) error {
	if oldVaultID == "" || newVaultID == "" || oldVaultID == newVaultID {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	oldSec, ok := s.data[oldVaultID]
	if !ok {
		return nil
	}
	cur := s.data[newVaultID]
	if cur.WebDAVPassword == "" {
		cur.WebDAVPassword = oldSec.WebDAVPassword
	}
	if cur.E2EEPassword == "" {
		cur.E2EEPassword = oldSec.E2EEPassword
	}
	s.data[newVaultID] = cur
	return s.saveLocked()
}
