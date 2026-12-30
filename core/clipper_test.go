package core

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatClippedNoteEdgeCases(t *testing.T) {
	// 1. Plain text + source link sanitization + tag normalization (and searchable via BodyText).
	got, err := FormatClippedNote(
		"这是一段重要资讯\r\n第二行内容",
		"深度文章 [2026]\n专栏",
		"https://example.com/a (1)/test?x=1",
		"资讯 #AI #trash #ai",
		true,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.HasPrefix(got, ">") {
		t.Fatalf("clipped text must not be wrapped in blockquote: %q", got)
	}
	if !strings.Contains(BodyText(got), "这是一段重要资讯") {
		t.Fatalf("BodyText must retain clipped text for search, got: %q", BodyText(got))
	}
	if !strings.Contains(got, `来源：[深度文章 \[2026\] 专栏](https://example.com/a%20%281%29/test?x=1)`) {
		t.Fatalf("source link not sanitized properly: %q", got)
	}
	if !strings.Contains(got, "#资讯 #AI") || strings.Contains(got, "#trash") {
		t.Fatalf("tags not normalized properly: %q", got)
	}

	// 2. Unclosed code fence must be auto-closed so ParseDay never swallows the message anchor.
	unclosed := "看这段代码：\n```go\nfmt.Println(\"hi\")"
	formattedFence, err := FormatClippedNote(unclosed, "Go 笔记", "https://go.dev", "#开发", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	msg := &Message{ID: NewID(), Date: "2026-12-30", TS: 1767000000000, Text: formattedFence}
	rendered := RenderDay("2026-12-30", []Segment{{Raw: Serialize(msg), Msg: msg}})
	segs := ParseDay("2026-12-30", rendered)
	msgCount := 0
	for _, s := range segs {
		if s.Msg != nil {
			msgCount++
		}
	}
	if msgCount != 1 {
		t.Fatalf("expected exactly 1 parsed message after auto-closing fence, got %d\nrendered:\n%s", msgCount, rendered)
	}

	// 3. Embedded Plainote anchor comment and #trash(...) must be neutralized.
	tricky := "原文带锚点 <!-- id:0123456789abcdef ts:12345 -->\n以及 #trash(2026-12-30) 字样"
	cleanTricky, err := FormatClippedNote(tricky, "", "", "", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	msg2 := &Message{ID: NewID(), Date: "2026-12-30", TS: 1767000000001, Text: cleanTricky}
	Enrich(msg2)
	if msg2.Trashed {
		t.Fatalf("clipped text containing #trash(...) must not be marked trashed: %q", cleanTricky)
	}
	segs2 := ParseDay("2026-12-30", RenderDay("2026-12-30", []Segment{{Raw: Serialize(msg2), Msg: msg2}}))
	msgCount2 := 0
	for _, s := range segs2 {
		if s.Msg != nil {
			msgCount2++
		}
	}
	if msgCount2 != 1 {
		t.Fatalf("embedded anchor comment split message into %d segments", msgCount2)
	}

	// 4. Non-HTTP(S) URLs are ignored; empty text returns error.
	noJS, err := FormatClippedNote("正文", "标题", "javascript:alert(1)", "", true)
	if err != nil || strings.Contains(noJS, "javascript:") {
		t.Fatalf("non-http URL should be stripped, got %q (err=%v)", noJS, err)
	}
	if _, err := FormatClippedNote("   \n\t ", "标题", "https://example.com", "", true); err == nil {
		t.Fatalf("expected error for empty clipped text")
	}
}

func TestClipEndpointAndSecurity(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	defaultVaultDir := filepath.Join(tmp, "vaults", "默认库")
	mgr, err := NewVaultManager(dataDir, defaultVaultDir, "win")
	if err != nil {
		t.Fatalf("NewVaultManager failed: %v", err)
	}
	infoVault, err := mgr.CreateVault(filepath.Join(tmp, "vaults"), "资讯库")
	if err != nil {
		t.Fatalf("CreateVault failed: %v", err)
	}
	infoKey := VaultKey(infoVault.Dir)
	// Switch back to default vault as current.
	if _, err := mgr.OpenVault(defaultVaultDir); err != nil {
		t.Fatalf("OpenVault default failed: %v", err)
	}

	srv := NewServer(mgr, ServerOptions{Platform: "windows"})
	defer srv.Close()
	h := srv.Handler()

	// 1. DNS rebinding Host header is rejected.
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Host = "evil.example.com"
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-local Host, got %d", rec.Code)
	}

	// 2. Cross-origin webpage POST is rejected (anti-CSRF).
	req = httptest.NewRequest(http.MethodPost, "/api/clip", strings.NewReader(`{"text":"spam"}`))
	req.Host = "127.0.0.1:19527"
	req.Header.Set("Origin", "https://evil.com")
	req.Header.Set("X-Plainote-Client", "chrome-clipper")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for webpage cross-origin POST, got %d", rec.Code)
	}

	// 3. Chrome extension preflight OPTIONS succeeds.
	req = httptest.NewRequest(http.MethodOptions, "/api/clip", nil)
	req.Host = "127.0.0.1:19527"
	req.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for extension OPTIONS, got %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "chrome-extension://abcdefghijklmnop" {
		t.Fatalf("missing ACAO header for extension origin: %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}

	// 4. Missing X-Plainote-Client header is rejected.
	req = httptest.NewRequest(http.MethodPost, "/api/clip", strings.NewReader(`{"text":"hello"}`))
	req.Host = "127.0.0.1:19527"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when X-Plainote-Client missing, got %d", rec.Code)
	}

	// 5. Strict vault check: invalid vaultKey must fail, not silently write to default vault.
	req = httptest.NewRequest(http.MethodPost, "/api/clip", strings.NewReader(`{"text":"hello","vaultKey":"deadbeef0000"}`))
	req.Host = "127.0.0.1:19527"
	req.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	req.Header.Set("X-Plainote-Client", "chrome-clipper")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing target vaultKey, got %d (%s)", rec.Code, rec.Body.String())
	}
	if len(mgr.Current().AllMessages()) != 0 {
		t.Fatalf("default vault should remain untouched when strict vaultKey fails")
	}

	// 6. Oversized body (>256KB) is rejected with 413.
	huge := map[string]string{"text": strings.Repeat("a", 300*1024)}
	hb, _ := json.Marshal(huge)
	req = httptest.NewRequest(http.MethodPost, "/api/clip", bytes.NewReader(hb))
	req.Host = "127.0.0.1:19527"
	req.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	req.Header.Set("X-Plainote-Client", "chrome-clipper")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized clip, got %d", rec.Code)
	}

	// 7. Valid clip to specific second vault ("资讯库") succeeds and is searchable.
	payload, _ := json.Marshal(map[string]any{
		"text":          "Chrome 划词剪藏测试文本",
		"title":         "测试网页",
		"url":           "https://news.example.com/1",
		"tags":          "#资讯",
		"includeSource": true,
		"vaultKey":      infoKey,
	})
	req = httptest.NewRequest(http.MethodPost, "/api/clip", bytes.NewReader(payload))
	req.Host = "127.0.0.1:19527"
	req.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	req.Header.Set("X-Plainote-Client", "chrome-clipper")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid clip, got %d (%s)", rec.Code, rec.Body.String())
	}

	if len(mgr.Current().AllMessages()) != 0 {
		t.Fatalf("default vault should still have 0 messages")
	}
	msgs := infoVault.AllMessages()
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message in 资讯库, got %d", len(msgs))
	}
	if !strings.Contains(msgs[0].Text, "Chrome 划词剪藏测试文本") || !strings.Contains(msgs[0].Text, "来源：[测试网页](https://news.example.com/1) #资讯") {
		t.Fatalf("unexpected clipped note content: %q", msgs[0].Text)
	}

	// Verify /api/health returns currentVault info for extension discovery.
	req = httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Host = "127.0.0.1:19527"
	req.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"app":"Plainote"`) || !strings.Contains(rec.Body.String(), `"currentVault"`) {
		t.Fatalf("unexpected /api/health response: %d %s", rec.Code, rec.Body.String())
	}
}
