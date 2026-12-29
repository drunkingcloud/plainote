package core

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseDayKeepsHeadingNote(t *testing.T) {
	segs := ParseDay("2026-12-26", "# 2026-12-26\n\n# 我的标题\n正文 <!-- id:abcd1234 ts:1000 -->\n")
	var msgs []Message
	for _, s := range segs {
		if s.Msg != nil {
			msgs = append(msgs, *s.Msg)
		}
	}
	if len(msgs) != 1 || msgs[0].Text != "# 我的标题\n正文" {
		t.Fatalf("标题笔记被吞: %+v", msgs)
	}
}

func TestClassifyDuplicateIDInPackage(t *testing.T) {
	items := Classify(map[string]Message{}, []Message{
		{ID: "abcd1234", Date: "2026-12-26", Text: "第一条"},
		{ID: "abcd1234", Date: "2026-12-26", Text: "第一条"},
		{ID: "abcd1234", Date: "2026-12-26", Text: "改过的"},
	}, nil)
	want := []string{"added", "skipped", "conflict"}
	for i, w := range want {
		if items[i].Action != w {
			t.Fatalf("item %d = %s, want %s", i, items[i].Action, w)
		}
	}
}

func TestRefParseAndQuoteExclusion(t *testing.T) {
	m := &Message{ID: "11111111", Text: "> ↩ 原文 #旧标签 - [ ] 旧待办 <!-- ref:abcd1234 -->\n我的回复 #新标签"}
	Enrich(m)
	if m.RefID != "abcd1234" {
		t.Fatalf("RefID=%q", m.RefID)
	}
	if len(m.Tags) != 1 || m.Tags[0] != "新标签" {
		t.Fatalf("引用块标签被误吞: %v", m.Tags)
	}
	if m.Todo != -1 {
		t.Fatalf("引用块待办被误吞: %d", m.Todo)
	}
}

func TestAnnotateRefsStates(t *testing.T) {
	all := []Message{
		{ID: "aaaa0001", Text: "原文内容"},
		{ID: "aaaa0002", Text: "会被删的"},
		{ID: "bbbb0001", Text: "> ↩ 原文内容 <!-- ref:aaaa0001 -->\n回复"},
		{ID: "bbbb0002", Text: "> ↩ 旧快照 <!-- ref:aaaa0001 -->\n回复"},
		{ID: "bbbb0003", Text: "> ↩ 会被删的 <!-- ref:aaaa0002 -->\n回复"},
		{ID: "bbbb0004", Text: "> ↩ 不存在的 <!-- ref:deadbeef -->\n回复"},
	}
	for i := range all {
		Enrich(&all[i])
	}
	all[1].Trashed = true
	AnnotateRefs(all)
	want := map[string]string{"bbbb0001": "ok", "bbbb0002": "edited", "bbbb0003": "trashed", "bbbb0004": "missing"}
	for _, m := range all {
		if w, ok := want[m.ID]; ok && m.RefState != w {
			t.Fatalf("%s state=%s want %s", m.ID, m.RefState, w)
		}
	}
	if all[0].RefCount != 2 {
		t.Fatalf("RefCount=%d want 2", all[0].RefCount)
	}
}

func TestMakeSnapshotSanitizes(t *testing.T) {
	s := MakeSnapshot("> ↩ 旧引用 <!-- ref:abcd1234 -->\n正文 **加粗** <!-- id:abcd1234 ts:1 --> #trash(2026-01-01)")
	if s != "正文 加粗" {
		t.Fatalf("snapshot=%q", s)
	}
}

func TestFormatV2RoundTripAndCodeFenceSafety(t *testing.T) {
	raw := "# 2026-12-29\n\n" +
		"测试代码块与锚点：\n```html\n<!-- id:deadbeef ts:999 -->\n#假标签\n```\n看 https://example.com#section 和 C# 语言 #真标签 <!-- id:0123456789abcdef ts:1700000000000 m:1700000005000 dev:win-1a2b side:l -->\n"
	segs := ParseDay("2026-12-29", raw)
	var msgs []Message
	for _, s := range segs {
		if s.Msg != nil {
			msgs = append(msgs, *s.Msg)
		}
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 msg, got %d", len(msgs))
	}
	m := msgs[0]
	if m.ID != "0123456789abcdef" || m.TS != 1700000000000 || m.MTime != 1700000005000 || m.Dev != "win-1a2b" || m.Side != "l" {
		t.Fatalf("parsed metadata mismatch: %+v", m)
	}
	if len(m.Tags) != 1 || m.Tags[0] != "真标签" {
		t.Fatalf("tags mismatch: %v", m.Tags)
	}
}

func TestFlipSidePersistsAndLegacyMyndMigration(t *testing.T) {
	dir := t.TempDir()
	// Simulate an existing .mynd vault
	_ = os.MkdirAll(filepath.Join(dir, LegacyMetaDirName), 0755)
	_ = os.WriteFile(filepath.Join(dir, LegacyMetaDirName, "vault.json"), []byte(`{"vaultId":"legacy0011223344","name":"旧库"}`), 0644)

	v, err := OpenOrInitVault(dir, "win-test")
	if err != nil {
		t.Fatal(err)
	}
	if v.Meta.VaultID != "legacy0011223344" || v.Meta.Name != "旧库" {
		t.Fatalf("legacy .mynd migration failed: %+v", v.Meta)
	}

	today := "2026-12-29"
	msg, err := v.AppendMessage(today, "测试换边持久化", "", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	side, err := v.FlipSide(msg.ID, today)
	if err != nil || side != "l" {
		t.Fatalf("expected side=l, got %q err=%v", side, err)
	}
	v2, _ := OpenOrInitVault(dir, "win-test")
	all := v2.AllMessages()
	if len(all) != 1 || all[0].Side != "l" || all[0].MTime != 0 {
		t.Fatalf("side not persisted or MTime unexpectedly set: %+v", all)
	}
}

func TestMultiVaultManagerAndZipIdempotence(t *testing.T) {
	root := t.TempDir()
	mgr, err := NewVaultManager(filepath.Join(root, "appdata"), filepath.Join(root, "想法库"), "win")
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.RemoveVault(filepath.Join(root, "想法库")); err == nil {
		t.Fatalf("expected error removing last vault")
	}
	if _, err := mgr.CreateVault(filepath.Join(root, "想法库"), "子库"); err == nil {
		t.Fatalf("expected nested vault rejection")
	}
	v2, err := mgr.CreateVault(root, "杂资讯")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = v2.AppendMessage("2026-12-29", "杂资讯内容 #资讯", "", 1700000001000)

	var buf bytes.Buffer
	if err := v2.ExportZip(&buf); err != nil {
		t.Fatal(err)
	}
	rep, err := v2.ImportZip(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Added != 0 || rep.Conflicts != 0 {
		t.Fatalf("idempotent re-import failed: %+v", rep)
	}

	// Copy folder -> detect duplicate vaultId -> fork resolves it
	dupDir := filepath.Join(root, "杂资讯副本")
	_ = os.MkdirAll(filepath.Join(dupDir, MetaDirName), 0755)
	metaBytes, _ := os.ReadFile(filepath.Join(v2.Dir, MetaDirName, "vault.json"))
	_ = os.WriteFile(filepath.Join(dupDir, MetaDirName, "vault.json"), metaBytes, 0644)
	if _, err := mgr.OpenVault(dupDir); err != nil {
		t.Fatal(err)
	}
	foundDup := false
	for _, s := range mgr.ListVaults("") {
		if strings.EqualFold(s.Path, dupDir) && s.DuplicateCopy {
			foundDup = true
		}
	}
	if !foundDup {
		t.Fatalf("expected duplicateCopy warning")
	}
	if _, err := mgr.ForkVault(dupDir, "独立副本"); err != nil {
		t.Fatal(err)
	}
	if purged := v2.PurgeExpiredTrash(time.Now()); purged != 0 {
		t.Fatalf("unexpected purge: %d", purged)
	}
}

func TestMultiVaultConcurrentRoutingAndFallback(t *testing.T) {
	root := t.TempDir()
	mgr, err := NewVaultManager(filepath.Join(root, "appdata"), filepath.Join(root, "库A"), "win")
	if err != nil {
		t.Fatal(err)
	}
	vA := mgr.Current()
	vB, err := mgr.CreateVault(root, "库B")
	if err != nil {
		t.Fatal(err)
	}
	keyA := VaultKey(vA.Dir)
	keyB := VaultKey(vB.Dir)
	if keyA == keyB {
		t.Fatalf("expected distinct vault keys")
	}

	// Resolve both vaults concurrently via their keys
	rA, fbA := mgr.Resolve(keyA)
	rB, fbB := mgr.Resolve(keyB)
	if fbA || fbB || rA.Dir != vA.Dir || rB.Dir != vB.Dir {
		t.Fatalf("concurrent resolve failed: A=%v(%v) B=%v(%v)", rA.Dir, fbA, rB.Dir, fbB)
	}

	// Writes stay strictly isolated
	_, _ = rA.AppendMessage("2026-12-29", "只在库A", "", 1700000001000)
	_, _ = rB.AppendMessage("2026-12-29", "只在库B", "", 1700000002000)
	if rA.MessageCount() == 0 || rB.MessageCount() != 1 {
		t.Fatalf("unexpected counts: A=%d B=%d", rA.MessageCount(), rB.MessageCount())
	}

	// Removing vault B releases it and Resolve(keyB) gracefully falls back
	if err := mgr.RemoveVault(vB.Dir); err != nil {
		t.Fatal(err)
	}
	fbVault, fbUsed := mgr.Resolve(keyB)
	if !fbUsed || fbVault.Dir != vA.Dir {
		t.Fatalf("expected graceful fallback to A, got dir=%s fb=%v", fbVault.Dir, fbUsed)
	}
}

func TestBootstrapPrunesStaleMissingVaults(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "appdata")
	oldDir := filepath.Join(root, "old-v050", "我的想法")
	newDir := filepath.Join(root, "Documents", "Plainote", "我的想法")

	mgr1, err := NewVaultManager(dataDir, oldDir, "win")
	if err != nil {
		t.Fatal(err)
	}
	if len(mgr1.ListVaults("")) != 1 {
		t.Fatalf("expected 1 vault initially")
	}
	// User deletes old unpacked folder and launches new exe pointing to stable defaultDir
	_ = os.RemoveAll(filepath.Join(root, "old-v050"))

	mgr2, err := NewVaultManager(dataDir, newDir, "win")
	if err != nil {
		t.Fatal(err)
	}
	list := mgr2.ListVaults("")
	if len(list) != 1 || list[0].Missing || list[0].Path != newDir {
		t.Fatalf("expected exactly 1 clean vault at %s, got %+v", newDir, list)
	}
}
