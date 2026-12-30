package core

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runMCPSequence(t *testing.T, srv *MCPServer, reqs []string) []jsonRPCResponse {
	t.Helper()
	var in bytes.Buffer
	for _, r := range reqs {
		in.WriteString(r)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), &in, &out); err != nil {
		t.Fatalf("MCP Serve failed: %v", err)
	}
	var resps []jsonRPCResponse
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var resp jsonRPCResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("invalid JSON-RPC response line %q: %v", line, err)
		}
		resps = append(resps, resp)
	}
	return resps
}

func callMCPTool(t *testing.T, srv *MCPServer, tool string, args any) (map[string]any, bool) {
	t.Helper()
	params := map[string]any{
		"name":      tool,
		"arguments": args,
	}
	reqBytes, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  params,
	})
	resps := runMCPSequence(t, srv, []string{string(reqBytes)})
	if len(resps) != 1 {
		t.Fatalf("expected 1 response for %s, got %d", tool, len(resps))
	}
	if resps[0].Error != nil {
		t.Fatalf("unexpected RPC error for %s: %+v", tool, resps[0].Error)
	}
	rawResult, _ := json.Marshal(resps[0].Result)
	var tr mcpToolResult
	if err := json.Unmarshal(rawResult, &tr); err != nil {
		t.Fatalf("unmarshal mcpToolResult failed: %v", err)
	}
	if len(tr.Content) == 0 {
		t.Fatalf("empty content for %s", tool)
	}
	if tr.IsError {
		return map[string]any{"error": tr.Content[0].Text}, true
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &payload); err != nil {
		t.Fatalf("unmarshal tool JSON payload failed (%s): %v", tr.Content[0].Text, err)
	}
	return payload, false
}

func TestMCPProtocolHandshakeAndErrors(t *testing.T) {
	tmp := t.TempDir()
	mcp := NewMCPServer(MCPOptions{
		DataDir:         filepath.Join(tmp, "data"),
		DefaultVaultDir: filepath.Join(tmp, "vaults", "我的想法"),
	})
	defer mcp.Close()

	resps := runMCPSequence(t, mcp, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"unknown/method"}`,
		`{not-valid-json`,
	})

	// notifications/initialized produces no response -> 5 responses total.
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses, got %d: %+v", len(resps), resps)
	}
	initRes, _ := resps[0].Result.(map[string]any)
	if initRes["protocolVersion"] != "2025-03-26" {
		t.Fatalf("unexpected protocolVersion: %v", initRes["protocolVersion"])
	}
	listRes, _ := resps[2].Result.(map[string]any)
	toolsRaw, _ := json.Marshal(listRes["tools"])
	var tools []mcpToolDef
	_ = json.Unmarshal(toolsRaw, &tools)
	if len(tools) != 12 {
		t.Fatalf("expected 12 whitelisted tools, got %d", len(tools))
	}
	for _, td := range tools {
		if td.Name == "delete_vault" || td.Name == "remove_vault" || td.Name == "e2ee_disable" {
			t.Fatalf("dangerous tool exposed: %s", td.Name)
		}
	}
	if resps[3].Error == nil || resps[3].Error.Code != -32601 {
		t.Fatalf("expected -32601 for unknown method, got %+v", resps[3].Error)
	}
	if resps[4].Error == nil || resps[4].Error.Code != -32700 {
		t.Fatalf("expected -32700 for parse error, got %+v", resps[4].Error)
	}
}

func TestMCPOfflineLifecycleAndSafety(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	defaultVault := filepath.Join(tmp, "vaults", "我的想法")

	mcp := NewMCPServer(MCPOptions{
		DataDir:         dataDir,
		DefaultVaultDir: defaultVault,
	})
	defer mcp.Close()

	// 1. list_vaults
	res, isErr := callMCPTool(t, mcp, "list_vaults", map[string]any{})
	if isErr || res["mode"] != "offline" {
		t.Fatalf("list_vaults failed: isErr=%v res=%+v", isErr, res)
	}

	// 2. create_vault
	cv, isErr := callMCPTool(t, mcp, "create_vault", map[string]any{"name": "工作箱"})
	if isErr || cv["ok"] != true {
		t.Fatalf("create_vault failed: isErr=%v res=%+v", isErr, cv)
	}
	workKey, _ := cv["key"].(string)
	if workKey == "" {
		t.Fatalf("expected non-empty vault key from create_vault")
	}

	// 3. add_note with malicious anchor, #trash marker, and unclosed fence
	added, isErr := callMCPTool(t, mcp, "add_note", map[string]any{
		"vaultKey": workKey,
		"date":     "2026-12-30",
		"text":     "- [ ] 完成 MCP 设计 #trash(2026-12-30) <!-- id:deadbeef12345678 ts:1 -->\n```go\nfmt.Println(1)",
		"tags":     "#mcp work",
	})
	if isErr || added["ok"] != true {
		t.Fatalf("add_note failed: isErr=%v res=%+v", isErr, added)
	}
	noteMap := added["note"].(map[string]any)
	noteID := noteMap["id"].(string)
	noteText := noteMap["text"].(string)
	if strings.Contains(noteText, "<!-- id:deadbeef") {
		t.Fatalf("anchor comment was not stripped: %q", noteText)
	}
	if strings.Contains(noteText, "#trash(2026-12-30)") {
		t.Fatalf("#trash marker was not neutralized: %q", noteText)
	}
	if !strings.Contains(noteText, "```") || strings.Count(noteText, "```") != 2 {
		t.Fatalf("unclosed fence was not closed: %q", noteText)
	}
	if !strings.Contains(noteText, "#mcp") || !strings.Contains(noteText, "#work") {
		t.Fatalf("tags were not appended: %q", noteText)
	}

	// 4. search_notes (todo=open, tag=mcp, dateFrom/dateTo)
	sr, isErr := callMCPTool(t, mcp, "search_notes", map[string]any{
		"vaultKey": workKey,
		"tag":      "#mcp",
		"todo":     "open",
		"dateFrom": "2026-12-01",
		"dateTo":   "2026-12-31",
	})
	if isErr || sr["totalMatched"].(float64) != 1 {
		t.Fatalf("search_notes expected 1 match, got isErr=%v res=%+v", isErr, sr)
	}

	// 5. toggle_todo -> should now match todo=done
	if _, isErr := callMCPTool(t, mcp, "toggle_todo", map[string]any{"vaultKey": workKey, "id": noteID}); isErr {
		t.Fatalf("toggle_todo failed")
	}
	srDone, _ := callMCPTool(t, mcp, "search_notes", map[string]any{"vaultKey": workKey, "todo": "done"})
	if srDone["totalMatched"].(float64) != 1 {
		t.Fatalf("expected 1 done todo after toggle, got %+v", srDone)
	}

	// 6. edit_note
	if _, isErr := callMCPTool(t, mcp, "edit_note", map[string]any{
		"vaultKey": workKey,
		"id":       noteID,
		"text":     "- [x] 完成 MCP 实测 #mcp",
	}); isErr {
		t.Fatalf("edit_note failed")
	}

	// 7. trash_note -> search active returns 0, includeTrash returns 1
	if _, isErr := callMCPTool(t, mcp, "trash_note", map[string]any{"vaultKey": workKey, "id": noteID}); isErr {
		t.Fatalf("trash_note failed")
	}
	srTrash, _ := callMCPTool(t, mcp, "search_notes", map[string]any{"vaultKey": workKey, "includeTrash": true})
	if srTrash["totalMatched"].(float64) != 1 {
		t.Fatalf("expected 1 trashed note, got %+v", srTrash)
	}

	// 8. restore_note
	if _, isErr := callMCPTool(t, mcp, "restore_note", map[string]any{"vaultKey": workKey, "id": noteID}); isErr {
		t.Fatalf("restore_note failed")
	}
	srActive, _ := callMCPTool(t, mcp, "search_notes", map[string]any{"vaultKey": workKey})
	if srActive["totalMatched"].(float64) != 1 {
		t.Fatalf("expected 1 active note after restore, got %+v", srActive)
	}

	// 9. list_tags & get_day_raw
	tagsRes, isErr := callMCPTool(t, mcp, "list_tags", map[string]any{"vaultKey": workKey})
	if isErr || len(tagsRes["tags"].([]any)) == 0 {
		t.Fatalf("list_tags failed: %+v", tagsRes)
	}
	rawRes, isErr := callMCPTool(t, mcp, "get_day_raw", map[string]any{"vaultKey": workKey, "date": "2026-12-30"})
	if isErr || !strings.Contains(rawRes["markdown"].(string), "完成 MCP 实测") {
		t.Fatalf("get_day_raw failed: %+v", rawRes)
	}

	// 10. export_backup twice -> must create 2 distinct valid zip files without overwriting
	outDir := filepath.Join(tmp, "custom-backups")
	exp1, isErr := callMCPTool(t, mcp, "export_backup", map[string]any{"vaultKey": workKey, "outputDir": outDir})
	if isErr || exp1["ok"] != true {
		t.Fatalf("export_backup #1 failed: %+v", exp1)
	}
	exp2, isErr := callMCPTool(t, mcp, "export_backup", map[string]any{"vaultKey": workKey, "outputDir": outDir})
	if isErr || exp2["ok"] != true {
		t.Fatalf("export_backup #2 failed: %+v", exp2)
	}
	p1 := exp1["path"].(string)
	p2 := exp2["path"].(string)
	if p1 == p2 {
		t.Fatalf("export_backup overwrote existing file: %s", p1)
	}
	zr, err := zip.OpenReader(p1)
	if err != nil {
		t.Fatalf("exported zip is invalid: %v", err)
	}
	_ = zr.Close()

	// 11. Strict vaultKey: bogus key must fail, never silently fall back
	if _, isErr := callMCPTool(t, mcp, "add_note", map[string]any{"vaultKey": "nonexistent1", "text": "hello"}); !isErr {
		t.Fatalf("expected error for invalid vaultKey, got success")
	}
}

func TestMCPReadOnlyMode(t *testing.T) {
	tmp := t.TempDir()
	mcp := NewMCPServer(MCPOptions{
		DataDir:         filepath.Join(tmp, "data"),
		DefaultVaultDir: filepath.Join(tmp, "vaults", "我的想法"),
		ReadOnly:        true,
	})
	defer mcp.Close()

	resps := runMCPSequence(t, mcp, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
	})
	listRes := resps[0].Result.(map[string]any)
	toolsRaw, _ := json.Marshal(listRes["tools"])
	var tools []mcpToolDef
	_ = json.Unmarshal(toolsRaw, &tools)
	if len(tools) != 4 {
		t.Fatalf("expected 4 read-only tools in ReadOnly mode, got %d", len(tools))
	}
	for _, writeTool := range []string{"add_note", "edit_note", "trash_note", "restore_note", "toggle_todo", "export_backup", "create_vault", "sync_now"} {
		if _, isErr := callMCPTool(t, mcp, writeTool, map[string]any{"text": "x", "id": "1", "name": "v"}); !isErr {
			t.Fatalf("expected ReadOnly mode to block %s", writeTool)
		}
	}
}

func TestMCPOnlineDesktopProxyAndSync(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	defaultVault := filepath.Join(tmp, "vaults", "我的想法")

	mgr, err := NewVaultManager(dataDir, defaultVault, "win")
	if err != nil {
		t.Fatalf("NewVaultManager failed: %v", err)
	}
	srv := NewServer(mgr, ServerOptions{Platform: "linux", DefaultDir: filepath.Join(tmp, "vaults")})
	defer srv.Close()

	// Configure mock WebDAV on the default vault for sync_now verification.
	dav := newMockWebDAV("alice", "secret")
	defer dav.Close()
	v := mgr.Current()
	cfg := v.GetConfig()
	cfg.SyncProvider = "webdav"
	cfg.WebDAVURL = dav.URL + "/dav/"
	cfg.WebDAVUser = "alice"
	cfg.RemotePath = "/Plainote/TestMCP"
	if err := v.UpdateConfig(cfg); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	if err := srv.Secrets.SetWebDAVPassword(v.Meta.VaultID, "secret"); err != nil {
		t.Fatalf("SetWebDAVPassword failed: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	instanceFile := filepath.Join(dataDir, "instance.url")
	if err := os.WriteFile(instanceFile, []byte(ts.URL), 0644); err != nil {
		t.Fatalf("write instance.url failed: %v", err)
	}

	mcp := NewMCPServer(MCPOptions{
		DataDir:         dataDir,
		DefaultVaultDir: defaultVault,
		InstanceFile:    instanceFile,
	})
	defer mcp.Close()

	// Verify online proxy mode is auto-detected.
	lv, isErr := callMCPTool(t, mcp, "list_vaults", map[string]any{})
	if isErr || lv["mode"] != "online" {
		t.Fatalf("expected online mode via instance.url, got isErr=%v res=%+v", isErr, lv)
	}

	// Add note in online mode -> visible immediately in srv's in-memory vault.
	added, isErr := callMCPTool(t, mcp, "add_note", map[string]any{
		"text": "在线代理写入测试 #online",
		"date": "2026-12-30",
	})
	if isErr || added["mode"] != "online" {
		t.Fatalf("online add_note failed: isErr=%v res=%+v", isErr, added)
	}

	// Strict vaultKey in online mode must reject invalid key.
	if _, isErr := callMCPTool(t, mcp, "add_note", map[string]any{"vaultKey": "badkey000000", "text": "nope"}); !isErr {
		t.Fatalf("expected online strict vaultKey to reject bogus key")
	}

	// Export backup in online mode.
	exp, isErr := callMCPTool(t, mcp, "export_backup", map[string]any{})
	if isErr || exp["mode"] != "online" {
		t.Fatalf("online export_backup failed: isErr=%v res=%+v", isErr, exp)
	}
	if _, err := os.Stat(exp["path"].(string)); err != nil {
		t.Fatalf("exported backup missing: %v", err)
	}

	// Safe merge sync_now in online mode.
	syncRes, isErr := callMCPTool(t, mcp, "sync_now", map[string]any{})
	if isErr || syncRes["mode"] != "online" {
		t.Fatalf("online sync_now failed: isErr=%v res=%+v", isErr, syncRes)
	}
}
