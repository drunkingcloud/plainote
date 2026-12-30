package core

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed ui.html
var uiHTML []byte

//go:embed favicon.png
var faviconPNG []byte

type ServerOptions struct {
	Platform   string // "windows", "android", "linux"
	DirPicker  func(title string) (string, error)
	DefaultDir string
}

type SyncStatus struct {
	State       string `json:"state"` // idle / syncing / ok / error
	LastSyncAt  int64  `json:"lastSyncAt,omitempty"`
	LastSummary string `json:"lastSummary,omitempty"`
	LastError   string `json:"lastError,omitempty"`
}

type vaultSyncCtrl struct {
	busy   bool
	timer  *time.Timer
	status SyncStatus
}

type sseEvent struct {
	VaultKey      string `json:"v"`
	Rev           uint64 `json:"rev"`
	VaultsChanged bool   `json:"vaultsChanged,omitempty"`
}

type Server struct {
	Mgr     *VaultManager
	Secrets *SecretStore
	Opts    ServerOptions

	subMu sync.Mutex
	subs  map[chan sseEvent]struct{}
	stop  chan struct{}

	syncMu    sync.Mutex
	syncCtrls map[string]*vaultSyncCtrl // vaultKey -> controller
	dekCache  map[string]cachedDEK      // vaultKey -> unlocked DEK
}

func NewServer(mgr *VaultManager, opts ServerOptions) *Server {
	s := &Server{
		Mgr:       mgr,
		Secrets:   NewSecretStore(mgr.DataDir),
		Opts:      opts,
		subs:      map[chan sseEvent]struct{}{},
		stop:      make(chan struct{}),
		syncCtrls: map[string]*vaultSyncCtrl{},
		dekCache:  map[string]cachedDEK{},
	}
	go s.watchLoop()
	return s
}

func (s *Server) Close() {
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	s.syncMu.Lock()
	for _, c := range s.syncCtrls {
		if c.timer != nil {
			c.timer.Stop()
		}
	}
	s.syncMu.Unlock()
}

func (s *Server) watchLoop() {
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	lastRevs := map[string]uint64{}
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			for _, v := range s.Mgr.OpenedVaults() {
				if v == nil {
					continue
				}
				changed := v.Refresh()
				if !v.ReadOnly {
					if merged := v.MergeExternalConflictFiles(); merged > 0 {
						changed = true
					}
				}
				key := VaultKey(v.Dir)
				rev := v.Rev()
				if changed || lastRevs[key] != rev {
					lastRevs[key] = rev
					s.broadcast(sseEvent{VaultKey: key, Rev: rev})
				}
			}
		}
	}
}

func (s *Server) broadcast(ev sseEvent) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (s *Server) resolveVault(r *http.Request) (*Vault, string, bool) {
	reqKey := strings.TrimSpace(r.URL.Query().Get("v"))
	if reqKey == "" {
		reqKey = strings.TrimSpace(r.Header.Get("X-Plainote-Vault"))
	}
	v, fallback := s.Mgr.Resolve(reqKey)
	if v == nil {
		return nil, "", fallback
	}
	return v, VaultKey(v.Dir), fallback
}

func (s *Server) resolveVaultStrict(r *http.Request) (*Vault, string, bool, error) {
	reqKey := strings.TrimSpace(r.URL.Query().Get("v"))
	if reqKey == "" {
		reqKey = strings.TrimSpace(r.Header.Get("X-Plainote-Vault"))
	}
	v, fallback := s.Mgr.Resolve(reqKey)
	if v == nil {
		return nil, "", fallback, fmt.Errorf("没有可用的笔记库")
	}
	if r.Header.Get("X-Plainote-Strict-Vault") == "1" && reqKey != "" && fallback {
		return nil, "", true, fmt.Errorf("指定的目标笔记库不存在或已失效")
	}
	return v, VaultKey(v.Dir), fallback, nil
}

func isValidDateStr(s string) bool {
	if len(s) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func toggleFirstTodo(text string) string {
	lines := strings.Split(text, "\n")
	for _, pair := range [][2]string{{"- [ ]", "- [x]"}, {"- [x]", "- [ ]"}, {"- [X]", "- [ ]"}} {
		inFence := false
		var fenceChar byte
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if ok, ch := isFenceLine(trimmed); ok {
				if !inFence {
					inFence = true
					fenceChar = ch
				} else if ch == fenceChar {
					inFence = false
				}
				continue
			}
			if inFence || strings.HasPrefix(trimmed, ">") {
				continue
			}
			if strings.Contains(line, pair[0]) {
				lines[i] = strings.Replace(line, pair[0], pair[1], 1)
				return strings.Join(lines, "\n")
			}
		}
	}
	return text
}

func (s *Server) getOrCreateCtrlLocked(vaultKey string) *vaultSyncCtrl {
	c, ok := s.syncCtrls[vaultKey]
	if !ok {
		c = &vaultSyncCtrl{status: SyncStatus{State: "idle"}}
		s.syncCtrls[vaultKey] = c
	}
	return c
}

func (s *Server) stopCtrl(vaultKey string) {
	s.syncMu.Lock()
	if c, ok := s.syncCtrls[vaultKey]; ok {
		if c.timer != nil {
			c.timer.Stop()
		}
		delete(s.syncCtrls, vaultKey)
	}
	s.syncMu.Unlock()
}

func (s *Server) getSyncStatus(vaultKey string) SyncStatus {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if c, ok := s.syncCtrls[vaultKey]; ok {
		return c.status
	}
	return SyncStatus{State: "idle"}
}

func (s *Server) setSyncStatus(v *Vault, st SyncStatus) {
	key := VaultKey(v.Dir)
	s.syncMu.Lock()
	s.getOrCreateCtrlLocked(key).status = st
	s.syncMu.Unlock()
	s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})
}

func (s *Server) scheduleAutoSync(v *Vault) {
	if v == nil || v.ReadOnly {
		return
	}
	cfg := v.GetConfig()
	if cfg.SyncProvider != "webdav" || !cfg.AutoSync || cfg.WebDAVURL == "" {
		return
	}
	delay := time.Duration(cfg.SyncDelaySec) * time.Second
	if delay < 2*time.Second {
		delay = 15 * time.Second
	}
	key := VaultKey(v.Dir)
	s.syncMu.Lock()
	ctrl := s.getOrCreateCtrlLocked(key)
	if ctrl.timer != nil {
		ctrl.timer.Stop()
	}
	ctrl.timer = time.AfterFunc(delay, func() {
		target, fallback := s.Mgr.Resolve(key)
		if target == nil || fallback {
			return
		}
		_, _ = s.runSyncForVault(context.Background(), target, SyncOptions{
			Mode:        "merge",
			SnapshotDir: filepath.Join(s.Mgr.DataDir, "snapshots"),
		})
	})
	s.syncMu.Unlock()
}

func (s *Server) buildTransport(v *Vault, overrideURL, overridePath, overrideUser, overridePass string) (Transport, error) {
	cfg := v.GetConfig()
	u := strings.TrimSpace(overrideURL)
	if u == "" {
		u = cfg.WebDAVURL
	}
	rp := strings.TrimSpace(overridePath)
	if rp == "" {
		rp = cfg.RemotePath
	}
	if rp == "" {
		rp = "/Plainote/" + v.Meta.Name
	}
	usr := strings.TrimSpace(overrideUser)
	if usr == "" {
		usr = cfg.WebDAVUser
	}
	pwd := overridePass
	if pwd == "" {
		pwd = s.Secrets.Get(v.Meta.VaultID).WebDAVPassword
	}
	return NewWebDAVTransport(u, rp, usr, pwd)
}

func (s *Server) runSyncForVault(ctx context.Context, v *Vault, opts SyncOptions) (*SyncResult, error) {
	key := VaultKey(v.Dir)
	s.syncMu.Lock()
	ctrl := s.getOrCreateCtrlLocked(key)
	if ctrl.busy {
		s.syncMu.Unlock()
		return nil, fmt.Errorf("当前库正在同步中，请稍候")
	}
	ctrl.busy = true
	ctrl.status = SyncStatus{State: "syncing", LastSummary: "正在同步…"}
	s.syncMu.Unlock()
	s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})

	defer func() {
		s.syncMu.Lock()
		if c, ok := s.syncCtrls[key]; ok {
			c.busy = false
		}
		s.syncMu.Unlock()
	}()

	rawTr, err := s.buildTransport(v, "", "", "", "")
	if err != nil {
		s.setSyncStatus(v, SyncStatus{State: "error", LastError: err.Error()})
		return nil, err
	}
	tr, _, err := s.resolveEffectiveTransport(ctx, v, rawTr)
	if err != nil {
		s.setSyncStatus(v, SyncStatus{State: "error", LastError: err.Error()})
		return nil, err
	}
	if opts.OnAdoptVaultID == nil {
		opts.OnAdoptVaultID = func(newVaultID string) error {
			if err := s.Mgr.AdoptVaultID(v.Dir, newVaultID, s.Secrets); err != nil {
				return err
			}
			s.clearCachedDEK(key)
			s.broadcast(sseEvent{VaultKey: "*", Rev: v.Rev(), VaultsChanged: true})
			return nil
		}
	}
	engine := NewSyncEngine(v, tr)
	res, err := engine.Sync(ctx, opts)
	if err != nil {
		s.setSyncStatus(v, SyncStatus{State: "error", LastError: err.Error()})
		return nil, err
	}
	s.setSyncStatus(v, SyncStatus{
		State:       "ok",
		LastSyncAt:  res.SyncedAt,
		LastSummary: res.Summary,
	})
	return res, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(uiHTML)
	})
	serveFavicon := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(faviconPNG)
	}
	mux.HandleFunc("/favicon.png", serveFavicon)
	mux.HandleFunc("/favicon.ico", serveFavicon)
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{
			"ok":       true,
			"app":      "Plainote",
			"version":  AppVersion,
			"platform": s.Opts.Platform,
		}
		if v := s.Mgr.Current(); v != nil {
			resp["currentVault"] = map[string]any{
				"key":      VaultKey(v.Dir),
				"name":     v.Meta.Name,
				"readOnly": v.ReadOnly,
			}
		}
		jsonOut(w, 200, resp)
	})
	mux.HandleFunc("/api/events", s.events)
	mux.HandleFunc("/api/state", s.state)
	mux.HandleFunc("/api/messages", s.postMessage)
	mux.HandleFunc("/api/messages/", s.messageAction)
	mux.HandleFunc("/api/clip", s.clipMessage)
	mux.HandleFunc("/api/vaults", s.listVaults)
	mux.HandleFunc("/api/vaults/create", s.createVault)
	mux.HandleFunc("/api/vaults/open", s.openVault)
	mux.HandleFunc("/api/vaults/switch", s.switchVault)
	mux.HandleFunc("/api/vaults/fork", s.forkVault)
	mux.HandleFunc("/api/vaults/relocate", s.relocateVault)
	mux.HandleFunc("/api/vaults/remove", s.removeVault)
	mux.HandleFunc("/api/vaults/delete", s.deleteVault)
	mux.HandleFunc("/api/vaults/import-zip", s.importZipVault)
	mux.HandleFunc("/api/pick-dir", s.pickDir)
	mux.HandleFunc("/api/sync/config", s.syncConfig)
	mux.HandleFunc("/api/sync/test", s.syncTest)
	mux.HandleFunc("/api/sync/preview", s.syncPreview)
	mux.HandleFunc("/api/sync/run", s.syncRun)
	mux.HandleFunc("/api/sync/auto-pull", s.syncAutoPull)
	mux.HandleFunc("/api/sync/pair/export", s.pairExport)
	mux.HandleFunc("/api/sync/pair/import", s.pairImport)
	mux.HandleFunc("/api/e2ee/status", s.e2eeStatus)
	mux.HandleFunc("/api/e2ee/enable", s.e2eeEnable)
	mux.HandleFunc("/api/e2ee/unlock", s.e2eeUnlock)
	mux.HandleFunc("/api/e2ee/change-password", s.e2eeChangePassword)
	mux.HandleFunc("/api/e2ee/disable", s.e2eeDisable)
	mux.HandleFunc("/api/update/check", s.updateCheck)
	mux.HandleFunc("/api/update/apply", s.updateApply)
	mux.HandleFunc("/api/export", s.exportZip)
	mux.HandleFunc("/api/import", s.importZip)
	mux.HandleFunc("/api/simulate", s.simulate)
	mux.HandleFunc("/api/raw", s.raw)
	return s.withLocalSecurity(mux)
}

func jsonOut(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan sseEvent, 8)
	s.subMu.Lock()
	s.subs[ch] = struct{}{}
	s.subMu.Unlock()
	defer func() {
		s.subMu.Lock()
		delete(s.subs, ch)
		s.subMu.Unlock()
	}()

	_, _ = fmt.Fprintf(w, "event: ready\ndata: ok\n\n")
	flusher.Flush()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case ev := <-ch:
			b, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "event: reload\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	v, key, fallback, err := s.resolveVaultStrict(r)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	v.Refresh()
	q := r.URL.Query()
	all := v.AllMessagesAnnotated()

	stats := map[string]int{"total": 0, "trash": 0}
	tagCounts := map[string]int{}
	dayCounts := map[string]int{}

	for _, m := range all {
		if m.Trashed {
			stats["trash"]++
			continue
		}
		stats["total"]++
		dayCounts[m.Date]++
		for _, t := range m.Tags {
			tagCounts[t]++
		}
	}

	filter := q.Get("filter")
	dateFilter := q.Get("date")
	tagFilter := q.Get("tag")
	refBy := q.Get("refby")
	kw := strings.ToLower(strings.TrimSpace(q.Get("q")))

	if strings.HasPrefix(kw, "#") && !strings.ContainsAny(kw, " \t") && tagFilter == "" {
		tagFilter = strings.TrimPrefix(kw, "#")
		kw = ""
	}

	var matched []Message
	for _, m := range all {
		if filter == "trash" {
			if !m.Trashed {
				continue
			}
		} else {
			if m.Trashed {
				continue
			}
		}
		if dateFilter != "" && m.Date != dateFilter {
			continue
		}
		if tagFilter != "" {
			found := false
			for _, t := range m.Tags {
				if strings.EqualFold(t, tagFilter) {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if refBy != "" && m.RefID != refBy {
			continue
		}
		if kw != "" {
			if !strings.Contains(strings.ToLower(BodyText(m.Text)), kw) {
				continue
			}
		}
		matched = append(matched, m)
	}

	totalMatched := len(matched)
	limit := 100
	if l, err := strconv.Atoi(q.Get("limit")); err == nil && l > 0 && l <= 5000 {
		limit = l
	}
	if targetID := q.Get("locate"); targetID != "" {
		for idx, m := range matched {
			if m.ID == targetID {
				need := totalMatched - idx + 10
				if need > limit {
					limit = need
				}
				break
			}
		}
	}
	hasMore := false
	msgs := matched
	if len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
		hasMore = true
	}
	if msgs == nil {
		msgs = []Message{}
	}

	type dayInfo struct {
		Date  string `json:"date"`
		Count int    `json:"count"`
	}
	type monthInfo struct {
		Month string    `json:"month"`
		Count int       `json:"count"`
		Days  []dayInfo `json:"days"`
	}
	monthMap := map[string]*monthInfo{}
	var monthKeys []string
	allDays := v.DayList()
	for i := len(allDays) - 1; i >= 0; i-- {
		d := allDays[i]
		c := dayCounts[d]
		if c == 0 {
			continue
		}
		ym := d[:7]
		mi, ok := monthMap[ym]
		if !ok {
			mi = &monthInfo{Month: ym}
			monthMap[ym] = mi
			monthKeys = append(monthKeys, ym)
		}
		mi.Count += c
		mi.Days = append(mi.Days, dayInfo{Date: d, Count: c})
	}
	months := make([]monthInfo, 0, len(monthKeys))
	for _, ym := range monthKeys {
		months = append(months, *monthMap[ym])
	}

	type tagInfo struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	tags := make([]tagInfo, 0, len(tagCounts))
	for name, c := range tagCounts {
		tags = append(tags, tagInfo{Name: name, Count: c})
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].Count != tags[j].Count {
			return tags[i].Count > tags[j].Count
		}
		return tags[i].Name < tags[j].Name
	})

	vaultList := s.Mgr.ListVaults(key)
	dupCopy := false
	for _, vs := range vaultList {
		if vs.Key == key {
			dupCopy = vs.DuplicateCopy
			break
		}
	}

	cfg := v.GetConfig()
	jsonOut(w, 200, map[string]any{
		"vault": map[string]any{
			"key":           key,
			"name":          v.Meta.Name,
			"path":          v.Dir,
			"vaultId":       v.Meta.VaultID,
			"readOnly":      v.ReadOnly,
			"duplicateCopy": dupCopy,
			"syncEnabled":   cfg.SyncProvider == "webdav" && cfg.WebDAVURL != "",
			"e2eeEnabled":   cfg.E2EEEnabled,
		},
		"vaultFallback": fallback,
		"vaults":        vaultList,
		"syncStatus":    s.getSyncStatus(key),
		"today":          time.Now().Format("2006-01-02"),
		"appVersion":     AppVersion,
		"appVersionCode": AppVersionCode,
		"platform":       s.Opts.Platform,
		"canPickDir":    s.Opts.DirPicker != nil,
		"defaultDir":    s.Opts.DefaultDir,
		"rev":           v.Rev(),
		"stats":         stats,
		"months":        months,
		"tags":          tags,
		"messages":      msgs,
		"totalMatched":  totalMatched,
		"hasMore":       hasMore,
	})
}

func (s *Server) postMessage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonOut(w, 405, map[string]string{"error": "仅支持 POST"})
		return
	}
	v, key, _, err := s.resolveVaultStrict(r)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	var body struct {
		Text  string `json:"text"`
		RefID string `json:"refId"`
		Date  string `json:"date"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	date := strings.TrimSpace(body.Date)
	if date == "" {
		date = time.Now().Format("2006-01-02")
	} else if !isValidDateStr(date) {
		jsonOut(w, 400, map[string]string{"error": "日期格式无效，应为 yyyy-MM-dd"})
		return
	}
	msg, err := v.AppendMessage(date, body.Text, body.RefID, time.Now().UnixMilli())
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})
	s.scheduleAutoSync(v)
	jsonOut(w, 200, msg)
}

func (s *Server) messageAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonOut(w, 405, map[string]string{"error": "仅支持 POST"})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) != 4 {
		jsonOut(w, 404, map[string]string{"error": "路径不对"})
		return
	}
	id, act := parts[2], parts[3]
	var body struct {
		Text string `json:"text"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	v, key, _, err := s.resolveVaultStrict(r)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	switch act {
	case "trash":
		err = v.MutateMessage(id, func(m *Message) error {
			if strings.Contains(m.Text, "#trash(") {
				return nil
			}
			m.Text = strings.TrimRight(m.Text, " ") + " #trash(" + time.Now().Format("2006-01-02") + ")"
			return nil
		})
	case "restore":
		err = v.MutateMessage(id, func(m *Message) error {
			m.Text = strings.TrimSpace(trashRe.ReplaceAllString(m.Text, ""))
			return nil
		})
	case "toggle-todo":
		err = v.MutateMessage(id, func(m *Message) error {
			m.Text = toggleFirstTodo(m.Text)
			return nil
		})
	case "edit":
		newText := strings.TrimSpace(body.Text)
		if newText == "" {
			jsonOut(w, 400, map[string]string{"error": "内容为空"})
			return
		}
		err = v.MutateMessage(id, func(m *Message) error {
			if tm := trashRe.FindString(m.Text); tm != "" && !strings.Contains(newText, "#trash(") {
				m.Text = newText + tm
			} else {
				m.Text = newText
			}
			return nil
		})
	case "flip":
		var side string
		side, err = v.FlipSide(id, time.Now().Format("2006-01-02"))
		if err == nil {
			s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})
			s.scheduleAutoSync(v)
			jsonOut(w, 200, map[string]any{"ok": true, "side": side})
			return
		}
	default:
		jsonOut(w, 404, map[string]string{"error": "未知操作"})
		return
	}
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})
	s.scheduleAutoSync(v)
	jsonOut(w, 200, map[string]bool{"ok": true})
}

func (s *Server) syncConfig(w http.ResponseWriter, r *http.Request) {
	v, key, _ := s.resolveVault(r)
	if v == nil {
		jsonOut(w, 400, map[string]string{"error": "没有打开的库"})
		return
	}
	if r.Method == http.MethodGet {
		cfg := v.GetConfig()
		if cfg.RemotePath == "" {
			cfg.RemotePath = "/Plainote/" + v.Meta.Name
		}
		jsonOut(w, 200, map[string]any{
			"config":      cfg,
			"hasPassword": s.Secrets.HasWebDAVPassword(v.Meta.VaultID),
			"status":      s.getSyncStatus(key),
			"vaultId":     v.Meta.VaultID,
			"vaultName":   v.Meta.Name,
		})
		return
	}
	var body struct {
		SyncProvider string `json:"syncProvider"`
		WebDAVURL    string `json:"webdavUrl"`
		WebDAVUser   string `json:"webdavUser"`
		WebDAVPass   string `json:"webdavPassword"`
		RemotePath   string `json:"remotePath"`
		AutoSync     bool   `json:"autoSync"`
		SyncDelaySec int    `json:"syncDelaySec"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	cfg := v.GetConfig()
	cfg.SyncProvider = body.SyncProvider
	cfg.WebDAVURL = strings.TrimSpace(body.WebDAVURL)
	cfg.WebDAVUser = strings.TrimSpace(body.WebDAVUser)
	cfg.RemotePath = strings.TrimSpace(body.RemotePath)
	cfg.AutoSync = body.AutoSync
	if body.SyncDelaySec >= 2 && body.SyncDelaySec <= 120 {
		cfg.SyncDelaySec = body.SyncDelaySec
	}
	if err := v.UpdateConfig(cfg); err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if body.WebDAVPass != "" {
		if err := s.Secrets.SetWebDAVPassword(v.Meta.VaultID, body.WebDAVPass); err != nil {
			jsonOut(w, 500, map[string]string{"error": "保存本地密码失败：" + err.Error()})
			return
		}
	}
	s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})
	jsonOut(w, 200, map[string]any{
		"ok":          true,
		"config":      v.GetConfig(),
		"hasPassword": s.Secrets.HasWebDAVPassword(v.Meta.VaultID),
	})
}

func (s *Server) syncTest(w http.ResponseWriter, r *http.Request) {
	v, _, _ := s.resolveVault(r)
	var body struct {
		WebDAVURL  string `json:"webdavUrl"`
		WebDAVUser string `json:"webdavUser"`
		WebDAVPass string `json:"webdavPassword"`
		RemotePath string `json:"remotePath"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	tr, err := s.buildTransport(v, body.WebDAVURL, body.RemotePath, body.WebDAVUser, body.WebDAVPass)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := tr.TestConnection(ctx); err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	caps := tr.Capabilities()
	jsonOut(w, 200, map[string]any{
		"ok":              true,
		"supportsIfMatch": caps.SupportsIfMatch,
		"message":         "WebDAV 连接成功！",
	})
}

func (s *Server) syncPreview(w http.ResponseWriter, r *http.Request) {
	v, _, _ := s.resolveVault(r)
	var body struct {
		WebDAVURL  string `json:"webdavUrl"`
		WebDAVUser string `json:"webdavUser"`
		WebDAVPass string `json:"webdavPassword"`
		RemotePath string `json:"remotePath"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rawTr, err := s.buildTransport(v, body.WebDAVURL, body.RemotePath, body.WebDAVUser, body.WebDAVPass)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	tr, _, err := s.resolveEffectiveTransport(ctx, v, rawTr)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	preview, err := NewSyncEngine(v, tr).Preview(ctx)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	jsonOut(w, 200, preview)
}

func (s *Server) syncRun(w http.ResponseWriter, r *http.Request) {
	v, _, _, err := s.resolveVaultStrict(r)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	var body struct {
		Mode               string `json:"mode"`
		ForceVaultMismatch bool   `json:"forceVaultMismatch"`
		AdoptRemoteVaultID bool   `json:"adoptRemoteVaultId"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	res, err := s.runSyncForVault(ctx, v, SyncOptions{
		Mode:               body.Mode,
		ForceVaultMismatch: body.ForceVaultMismatch,
		AdoptRemoteVaultID: body.AdoptRemoteVaultID,
		SnapshotDir:        filepath.Join(s.Mgr.DataDir, "snapshots"),
	})
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	jsonOut(w, 200, res)
}

func (s *Server) listVaults(w http.ResponseWriter, r *http.Request) {
	_, key, _ := s.resolveVault(r)
	jsonOut(w, 200, map[string]any{
		"vaults":     s.Mgr.ListVaults(key),
		"defaultDir": s.Opts.DefaultDir,
		"canPickDir": s.Opts.DirPicker != nil,
	})
}

func (s *Server) createVault(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ParentDir string `json:"parentDir"`
		Name      string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	v, err := s.Mgr.CreateVault(body.ParentDir, body.Name)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	key := VaultKey(v.Dir)
	s.broadcast(sseEvent{VaultKey: "*", Rev: v.Rev(), VaultsChanged: true})
	jsonOut(w, 200, map[string]any{"ok": true, "key": key, "path": v.Dir, "name": v.Meta.Name})
}

func (s *Server) openVault(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	v, err := s.Mgr.OpenVault(body.Path)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	key := VaultKey(v.Dir)
	s.broadcast(sseEvent{VaultKey: "*", Rev: v.Rev(), VaultsChanged: true})
	jsonOut(w, 200, map[string]any{"ok": true, "key": key, "path": v.Dir, "name": v.Meta.Name, "readOnly": v.ReadOnly})
}

func (s *Server) switchVault(w http.ResponseWriter, r *http.Request) {
	s.openVault(w, r)
}

func (s *Server) forkVault(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	v, err := s.Mgr.ForkVault(body.Path, body.Name)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.broadcast(sseEvent{VaultKey: "*", Rev: v.Rev(), VaultsChanged: true})
	jsonOut(w, 200, map[string]any{"ok": true, "key": VaultKey(v.Dir), "vaultId": v.Meta.VaultID})
}

func (s *Server) relocateVault(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OldPath string `json:"oldPath"`
		NewPath string `json:"newPath"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.stopCtrl(VaultKey(body.OldPath))
	v, err := s.Mgr.RelocateVault(body.OldPath, body.NewPath)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.broadcast(sseEvent{VaultKey: "*", Rev: v.Rev(), VaultsChanged: true})
	jsonOut(w, 200, map[string]any{"ok": true, "key": VaultKey(v.Dir), "path": v.Dir})
}

func (s *Server) removeVault(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.stopCtrl(VaultKey(body.Path))
	if err := s.Mgr.RemoveVault(body.Path); err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.broadcast(sseEvent{VaultKey: "*", Rev: s.Mgr.Current().Rev(), VaultsChanged: true})
	jsonOut(w, 200, map[string]bool{"ok": true})
}

func (s *Server) deleteVault(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.stopCtrl(VaultKey(body.Path))
	if err := s.Mgr.DeleteVault(body.Path); err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.broadcast(sseEvent{VaultKey: "*", Rev: s.Mgr.Current().Rev(), VaultsChanged: true})
	jsonOut(w, 200, map[string]bool{"ok": true})
}

func (s *Server) importZipVault(w http.ResponseWriter, r *http.Request) {
	file, head, err := r.FormFile("file")
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": "没有选择 zip 文件"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": "读取 zip 失败"})
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = strings.TrimSuffix(head.Filename, filepath.Ext(head.Filename))
	}
	parentDir := strings.TrimSpace(r.FormValue("parentDir"))
	v, rep, err := s.Mgr.ImportZipAsVault(parentDir, name, data)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.broadcast(sseEvent{VaultKey: "*", Rev: v.Rev(), VaultsChanged: true})
	jsonOut(w, 200, map[string]any{"ok": true, "key": VaultKey(v.Dir), "path": v.Dir, "name": v.Meta.Name, "report": rep})
}

func (s *Server) pickDir(w http.ResponseWriter, r *http.Request) {
	if s.Opts.DirPicker == nil {
		jsonOut(w, 400, map[string]string{"error": "当前平台不支持服务端弹窗选择，请手动输入路径"})
		return
	}
	var body struct {
		Title string `json:"title"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Title == "" {
		body.Title = "选择 Plainote 库文件夹"
	}
	path, err := s.Opts.DirPicker(body.Title)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	jsonOut(w, 200, map[string]string{"path": path})
}

func (s *Server) exportZip(w http.ResponseWriter, r *http.Request) {
	v, _, _, err := s.resolveVaultStrict(r)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	safeName := regexp.MustCompile(`[^\p{L}\p{N}_\-]+`).ReplaceAllString(v.Meta.Name, "_")
	if safeName == "" {
		safeName = "Plainote"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s-backup-%s.zip", safeName, time.Now().Format("20060102-150405")))
	_ = v.ExportZip(w)
}

func (s *Server) importZip(w http.ResponseWriter, r *http.Request) {
	file, _, err := r.FormFile("file")
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": "没有文件"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": "读取失败"})
		return
	}
	v, key, _ := s.resolveVault(r)
	rep, err := v.ImportZip(data)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": "导入失败：" + err.Error()})
		return
	}
	s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})
	s.scheduleAutoSync(v)
	jsonOut(w, 200, rep)
}

func (s *Server) simulate(w http.ResponseWriter, r *http.Request) {
	v, _, _ := s.resolveVault(r)
	items, err := v.SimulateFork(time.Now().Format("2006-01-02"))
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": "笔记太少，先写至少 2 条再模拟"})
		return
	}
	jsonOut(w, 200, map[string]any{"items": items})
}

func (s *Server) raw(w http.ResponseWriter, r *http.Request) {
	date := r.URL.Query().Get("date")
	if !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`).MatchString(date) {
		date = time.Now().Format("2006-01-02")
	}
	v, _, _, err := s.resolveVaultStrict(r)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(v.RawDay(date)))
}

func (s *Server) updateCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res, err := CheckUpdate(ctx, DefaultUpdateURL)
	if err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	jsonOut(w, 200, res)
}

func (s *Server) updateApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL    string `json:"url"`
		SHA256 string `json:"sha256"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	if err := ApplyWindowsSelfUpdate(ctx, body.URL, body.SHA256); err != nil {
		jsonOut(w, 400, map[string]string{"error": err.Error()})
		return
	}
	jsonOut(w, 200, map[string]any{"ok": true, "message": "新版已就绪，正在自动重启 Plainote…"})
	go func() {
		time.Sleep(350 * time.Millisecond)
		_ = os.Remove(filepath.Join(s.Mgr.DataDir, "instance.url"))
		os.Exit(0)
	}()
}
