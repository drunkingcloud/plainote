package core

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type ImportReport struct {
	Added     int         `json:"added"`
	Updated   int         `json:"updated"`
	Skipped   int         `json:"skipped"`
	Conflicts int         `json:"conflicts"`
	Deleted   int         `json:"deleted,omitempty"`
	Ignored   int         `json:"ignored"`
	Items     []MergeItem `json:"items"`
}

func Classify(local map[string]Message, incoming []Message, base map[string]string) []MergeItem {
	var items []MergeItem
	seen := map[string]Message{}
	for _, inc := range incoming {
		if inc.ID == "" {
			continue
		}
		if first, dup := seen[inc.ID]; dup {
			if MessageContentHash(first) == MessageContentHash(inc) {
				items = append(items, MergeItem{ID: inc.ID, Date: inc.Date, Action: "skipped"})
			} else {
				items = append(items, MergeItem{
					ID: inc.ID, Date: inc.Date, Action: "conflict",
					Local: first.Text, Incoming: inc.Text, Reason: "导入包内重复 ID 且内容不同",
				})
			}
			continue
		}
		seen[inc.ID] = inc
		loc, ok := local[inc.ID]
		if !ok {
			items = append(items, MergeItem{ID: inc.ID, Date: inc.Date, Action: "added", Incoming: inc.Text})
			continue
		}
		locHash := MessageContentHash(loc)
		incHash := MessageContentHash(inc)
		if locHash == incHash {
			items = append(items, MergeItem{ID: inc.ID, Date: inc.Date, Action: "skipped"})
			continue
		}
		if base != nil {
			if baseHash, hasBase := base[inc.ID]; hasBase {
				if locHash == baseHash && incHash != baseHash {
					items = append(items, MergeItem{
						ID: inc.ID, Date: inc.Date, Action: "updated",
						Local: loc.Text, Incoming: inc.Text, Reason: "仅远端修改，自动快进",
					})
					continue
				}
				if incHash == baseHash && locHash != baseHash {
					items = append(items, MergeItem{ID: inc.ID, Date: inc.Date, Action: "skipped", Reason: "仅本地修改"})
					continue
				}
			}
		}
		items = append(items, MergeItem{
			ID: inc.ID, Date: inc.Date, Action: "conflict",
			Local: loc.Text, Incoming: inc.Text, Reason: "两端内容不一致，保留本地并写冲突副本",
		})
	}
	return items
}

func (v *Vault) applyIncomingLocked(incoming []Message, base map[string]string) (ImportReport, []MergeItem, error) {
	local := v.localIndexLocked()
	items := Classify(local, incoming, base)

	incByID := map[string]Message{}
	for _, m := range incoming {
		if _, ok := incByID[m.ID]; !ok {
			incByID[m.ID] = m
		}
	}

	rep := ImportReport{Items: items}
	addByDate := map[string][]Message{}
	updateByID := map[string]Message{}

	for _, it := range items {
		switch it.Action {
		case "added":
			rep.Added++
			addByDate[it.Date] = append(addByDate[it.Date], incByID[it.ID])
		case "updated":
			rep.Updated++
			updateByID[it.ID] = incByID[it.ID]
		case "skipped":
			rep.Skipped++
		case "conflict":
			rep.Conflicts++
			dir := filepath.Join(v.Dir, "conflicts")
			_ = os.MkdirAll(dir, 0755)
			inc := incByID[it.ID]
			inc.Text = it.Incoming
			_ = os.WriteFile(
				filepath.Join(dir, it.Date+"-"+it.ID+".md"),
				[]byte("# 冲突副本（导入/同步时与本地不一致，本地已保留）\n\n"+Serialize(&inc)+"\n"),
				0644,
			)
		}
	}

	if len(updateByID) > 0 {
		for date, cd := range v.days {
			changed := false
			segs := append([]Segment{}, cd.segs...)
			for i, s := range segs {
				if s.Msg != nil {
					if upd, ok := updateByID[s.Msg.ID]; ok {
						Enrich(&upd)
						segs[i] = Segment{Raw: Serialize(&upd), Msg: &upd}
						changed = true
					}
				}
			}
			if changed {
				if err := v.saveDayLocked(date, segs); err != nil {
					return rep, items, err
				}
			}
		}
	}

	for date, msgs := range addByDate {
		segs := append([]Segment{}, v.days[date].segs...)
		for i := range msgs {
			m := msgs[i]
			Enrich(&m)
			segs = append(segs, Segment{Raw: Serialize(&m), Msg: &m})
		}
		sort.SliceStable(segs, func(i, j int) bool {
			if segs[i].Msg == nil || segs[j].Msg == nil {
				return segs[i].Msg == nil
			}
			return segs[i].Msg.TS < segs[j].Msg.TS
		})
		if err := v.saveDayLocked(date, segs); err != nil {
			return rep, items, err
		}
	}

	return rep, items, nil
}

// ApplyTombstones removes locally-unchanged messages that appear in remote tombstones.
// If a tombstoned message was edited locally since base, it is kept locally and reported as conflict.
func (v *Vault) ApplyTombstones(tombs map[string]Tombstone, base map[string]string) (deleted int, conflicts []MergeItem) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly || len(tombs) == 0 {
		return 0, nil
	}
	for date, cd := range v.days {
		var kept []Segment
		changed := false
		for _, s := range cd.segs {
			if s.Msg != nil {
				if _, dead := tombs[s.Msg.ID]; dead {
					if base != nil {
						if bh, ok := base[s.Msg.ID]; ok && bh != MessageContentHash(*s.Msg) {
							// Locally modified after last sync vs remotely purged -> keep local, report conflict
							conflicts = append(conflicts, MergeItem{
								ID: s.Msg.ID, Date: date, Action: "conflict",
								Local: s.Msg.Text, Reason: "本地已修改但远端已彻底删除，已保留本地版本",
							})
							kept = append(kept, s)
							continue
						}
					}
					deleted++
					changed = true
					continue
				}
			}
			kept = append(kept, s)
		}
		if changed {
			_ = v.saveDayLocked(date, kept)
		}
	}
	return deleted, conflicts
}

func (v *Vault) ExportZip(w io.Writer) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	zw := zip.NewWriter(w)
	defer zw.Close()

	return filepath.Walk(v.Dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(v.Dir, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "conflicts/") ||
			strings.HasSuffix(rel, ".tmp") ||
			strings.HasSuffix(rel, ".local.json") ||
			strings.HasPrefix(rel, "media/") {
			return nil
		}
		base := filepath.Base(rel)
		if !IsDayFile(base) && !strings.HasPrefix(rel, MetaDirName+"/") {
			return nil
		}
		fw, err := zw.Create(rel)
		if err != nil {
			return nil
		}
		f, err := os.Open(path)
		if err == nil {
			_, _ = io.Copy(fw, f)
			_ = f.Close()
		}
		return nil
	})
}

func (v *Vault) ImportZip(data []byte) (ImportReport, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ImportReport{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ReadOnly {
		return ImportReport{}, os.ErrPermission
	}

	var incoming []Message
	ignored := 0
	var incomingTombs *TombstoneFile

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := filepath.ToSlash(f.Name)
		base := filepath.Base(name)
		rc, err := f.Open()
		if err != nil {
			continue
		}
		content, _ := io.ReadAll(rc)
		_ = rc.Close()

		switch {
		case IsDayFile(base):
			date := strings.TrimSuffix(base, ".md")
			for _, seg := range ParseDay(date, string(content)) {
				if seg.Msg != nil {
					incoming = append(incoming, *seg.Msg)
				}
			}
		case strings.HasSuffix(name, "/tombstones.json"):
			var tf TombstoneFile
			if json.Unmarshal(content, &tf) == nil && tf.Items != nil {
				incomingTombs = &tf
			}
		default:
			ignored++
		}
	}

	if incomingTombs != nil {
		tf := v.LoadTombstones()
		for id, tb := range incomingTombs.Items {
			if _, exists := tf.Items[id]; !exists {
				tf.Items[id] = tb
			}
		}
		_ = v.saveTombstones(tf)
	}

	rep, _, err := v.applyIncomingLocked(incoming, nil)
	rep.Ignored = ignored
	return rep, err
}

func (v *Vault) SimulateFork(today string) ([]MergeItem, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	all := v.allMessagesLocked()
	var alive []Message
	for _, m := range all {
		if !m.Trashed {
			alive = append(alive, m)
		}
	}
	if len(alive) < 2 {
		return nil, os.ErrInvalid
	}
	var incoming []Message
	for i, m := range alive {
		switch i {
		case 0:
			m.Text += "（另一端改过这一条）"
		case 1:
			m.Text += " #trash(" + today + ")"
		}
		incoming = append(incoming, m)
	}
	incoming = append(incoming, Message{
		ID:   NewID(),
		Date: today,
		TS:   alive[len(alive)-1].TS + 1000,
		Text: "手机端刚刚记的：地铁上想到一个点子 #灵感",
	})
	return Classify(v.localIndexLocked(), incoming, nil), nil
}
