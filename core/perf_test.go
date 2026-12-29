package core

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLargeVaultPerformance(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping large vault stress test in short mode")
	}

	const (
		numDays    = 1000
		msgsPerDay = 30 // 30,000 messages total
	)

	root := t.TempDir()
	vaultDir := filepath.Join(root, "压测大库")
	if err := os.MkdirAll(vaultDir, 0755); err != nil {
		t.Fatal(err)
	}

	tags := []string{"#工作", "#灵感", "#生活", "#读书", "#技术", "#复盘", "#架构", "#随想"}
	startDate := time.Date(2024, 4, 1, 8, 0, 0, 0, time.UTC)
	var totalBytes int64
	var prevID string

	tGen := time.Now()
	for d := 0; d < numDays; d++ {
		dayTime := startDate.AddDate(0, 0, d)
		dateStr := dayTime.Format("2006-01-02")
		var b strings.Builder
		b.WriteString("# " + dateStr + "\n\n")
		for m := 0; m < msgsPerDay; m++ {
			id := fmt.Sprintf("%08x%08x", d+1, m+1)
			ts := dayTime.Add(time.Duration(m*15) * time.Minute).UnixMilli()
			tag := tags[(d+m)%len(tags)]
			if m%10 == 5 && prevID != "" {
				b.WriteString(fmt.Sprintf("> ↩ 第 %d 天的思考记录，关于本地优先笔记架构 <!-- ref:%s -->\n", d, prevID))
			}
			b.WriteString(fmt.Sprintf("第 %d 天第 %d 条日记：记录一下今天的进展与想法，纯文本 Markdown 长久可靠 %s <!-- id:%s ts:%d dev:win-perf -->\n\n",
				d+1, m+1, tag, id, ts))
			prevID = id
		}
		data := []byte(b.String())
		totalBytes += int64(len(data))
		if err := os.WriteFile(filepath.Join(vaultDir, dateStr+".md"), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	genDur := time.Since(tGen)

	// 1. Cold startup & full index build
	tOpen := time.Now()
	v, err := OpenOrInitVault(vaultDir, "win-perf")
	if err != nil {
		t.Fatal(err)
	}
	openDur := time.Since(tOpen)
	if got := v.MessageCount(); got != numDays*msgsPerDay {
		t.Fatalf("expected %d messages, got %d", numDays*msgsPerDay, got)
	}

	// 2. Warm incremental Refresh (0 files changed)
	tRef0 := time.Now()
	if v.Refresh() {
		t.Fatalf("expected no changes on warm refresh")
	}
	ref0Dur := time.Since(tRef0)

	// 3. Append a new message & verify latency
	tAppend := time.Now()
	_, err = v.AppendMessage("2026-12-29", "压测新增的一条实时消息 #压测", "", time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	appendDur := time.Since(tAppend)

	// 4. Full HTTP /api/state (paginated 100), tag filter, and keyword full-text search
	mgr, err := NewVaultManager(filepath.Join(root, "appdata"), vaultDir, "win")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(mgr, ServerOptions{Platform: "linux"})
	defer srv.Close()
	handler := srv.Handler()

	measureHTTP := func(url string) time.Duration {
		t0 := time.Now()
		req := httptest.NewRequest("GET", url, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("GET %s returned %d: %s", url, rec.Code, rec.Body.String())
		}
		return time.Since(t0)
	}

	stateDur := measureHTTP("/api/state?limit=100")
	tagDur := measureHTTP("/api/state?tag=%E5%B7%A5%E4%BD%9C&limit=100")
	searchDur := measureHTTP("/api/state?q=%E6%9E%B6%E6%9E%84&limit=100")

	t.Logf("30,000 msgs / 1,000 days (%.2f MB md) generated in %v", float64(totalBytes)/(1024*1024), genDur)
	t.Logf("  Cold Open + Full Index : %v", openDur)
	t.Logf("  Warm Refresh (0 diff)  : %v", ref0Dur)
	t.Logf("  Append 1 Message       : %v", appendDur)
	t.Logf("  HTTP /api/state (100)  : %v", stateDur)
	t.Logf("  HTTP /api/state #tag   : %v", tagDur)
	t.Logf("  HTTP /api/state search : %v", searchDur)
}
