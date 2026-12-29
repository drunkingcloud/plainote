package core

// MetaDirName is the hidden directory inside every Plainote vault folder.
const MetaDirName = ".plainote"

// LegacyMetaDirName is read automatically if opening an older mynd vault.
const LegacyMetaDirName = ".mynd"

// Message represents a single chat-style note stored in a daily yyyy-MM-dd.md file.
type Message struct {
	ID          string   `json:"id"`
	Date        string   `json:"date"`
	TS          int64    `json:"ts"`
	MTime       int64    `json:"mtime,omitempty"`
	Dev         string   `json:"dev,omitempty"`
	Side        string   `json:"side,omitempty"` // "", "l", or "r"
	Text        string   `json:"text"`
	Trashed     bool     `json:"trashed"`
	TrashDate   string   `json:"trashDate,omitempty"`
	Todo        int      `json:"todo"` // -1 none, 0 open, 1 done
	Tags        []string `json:"tags"`
	RefID       string   `json:"refId,omitempty"`
	RefSnapshot string   `json:"refSnapshot,omitempty"`
	RefState    string   `json:"refState,omitempty"` // ok / edited / trashed / missing
	RefCount    int      `json:"refCount,omitempty"`
}

// Segment represents either a parsed message or non-message raw text in a daily md file.
type Segment struct {
	Raw string
	Msg *Message
}

// VaultMeta is stored at <vault>/.plainote/vault.json and travels with the vault folder.
type VaultMeta struct {
	VaultID   string `json:"vaultId"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"createdAt"`
	FormatVer int    `json:"formatVersion"`
}

// VaultConfig is stored at <vault>/.plainote/config.json and travels with the vault folder.
// Sensitive credentials (e.g. WebDAV passwords) are NEVER stored here.
type VaultConfig struct {
	SyncProvider string `json:"syncProvider,omitempty"` // "", "webdav"
	WebDAVURL    string `json:"webdavUrl,omitempty"`    // e.g. https://dav.jianguoyun.com/dav/
	WebDAVUser   string `json:"webdavUser,omitempty"`
	RemotePath   string `json:"remotePath,omitempty"` // e.g. /Plainote/我的想法
	AutoSync     bool   `json:"autoSync,omitempty"`
	SyncDelaySec int    `json:"syncDelaySec,omitempty"`  // 2..120, default 15
	E2EEEnabled  bool   `json:"e2eeEnabled,omitempty"`   // true when end-to-end encryption is active for this vault
	TrashDays    int    `json:"trashDays,omitempty"`     // default 30
	TombstoneDay int    `json:"tombstoneDays,omitempty"` // default 90
}

// Tombstone records a permanently purged message ID so offline devices do not resurrect it during sync.
type Tombstone struct {
	ID        string `json:"id"`
	Date      string `json:"date,omitempty"`
	DeletedAt int64  `json:"deletedAt"`
	PurgeAt   int64  `json:"purgeAt"`
	Dev       string `json:"dev,omitempty"`
}

// TombstoneFile is stored at <vault>/.plainote/tombstones.json.
type TombstoneFile struct {
	Items map[string]Tombstone `json:"items"`
}

// SyncBaseFile is stored locally at <vault>/.plainote/sync-base.local.json (never synced)
// to support 3-way merge without false conflicts on one-sided edits.
type SyncBaseFile struct {
	LastSyncAt int64             `json:"lastSyncAt"`
	RemoteRev  int64             `json:"remoteRev"`
	DayHashes  map[string]string `json:"dayHashes,omitempty"` // date -> sha256 of last synced day file
	Hashes     map[string]string `json:"hashes"`              // msgID -> content hash at last sync
}

// RegistryEntry is one vault entry in the app-global registry.
type RegistryEntry struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	VaultID    string `json:"vaultId"`
	LastOpened int64  `json:"lastOpened"`
}

// VaultRegistry is stored globally in app data (e.g. %APPDATA%/Plainote/vaults.json).
type VaultRegistry struct {
	CurrentPath string          `json:"currentPath"`
	DeviceID    string          `json:"deviceId"`
	Vaults      []RegistryEntry `json:"vaults"`
}

// VaultSummary is returned to the UI for the vault management dialog and quick switcher.
type VaultSummary struct {
	Key             string `json:"key"`
	Path            string `json:"path"`
	Name            string `json:"name"`
	VaultID         string `json:"vaultId"`
	Count           int    `json:"count"`
	Current         bool   `json:"current"`
	Missing         bool   `json:"missing"`
	ReadOnly        bool   `json:"readOnly"`
	DuplicateCopy   bool   `json:"duplicateCopy"`
	DuplicateOfPath string `json:"duplicateOfPath,omitempty"`
}

// MergeItem describes one message outcome during zip import or sync merge.
type MergeItem struct {
	ID       string `json:"id"`
	Date     string `json:"date"`
	Action   string `json:"action"` // added / updated / skipped / conflict / deleted
	Local    string `json:"local,omitempty"`
	Incoming string `json:"incoming,omitempty"`
	Reason   string `json:"reason,omitempty"`
}
