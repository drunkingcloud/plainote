package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	mcpDefaultProtocolVersion = "2025-03-26"
	mcpMaxLineBytes           = 1024 * 1024 // 1 MB per JSON-RPC message
	mcpDefaultSearchLimit     = 50
	mcpMaxSearchLimit         = 200
)

var mcpSupportedProtocols = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

var mcpSafeFilenameRe = regexp.MustCompile(`[^\p{L}\p{N}_\-]+`)

// MCPOptions configures the built-in zero-dependency MCP Server.
type MCPOptions struct {
	DataDir            string
	DefaultVaultDir    string
	ExplicitVaultDir   string // If set via -vault, operate directly on this vault.
	DevicePrefix       string
	Platform           string
	InstanceFile       string  // Path to instance.url for detecting running desktop Plainote.
	ReadOnly           bool    // When true, only read-only tools are exposed and write calls are rejected.
	DirectServer       *Server // Optional pre-built Server (mainly for tests or embedded usage).
	OverrideDesktopURL string  // Optional fixed desktop URL (for testing online proxy mode).
}

// MCPServer implements a zero-dependency Model Context Protocol server over JSON-RPC 2.0 stdio.
// It exposes only a strict whitelist of non-destructive / reversible Plainote operations.
type MCPServer struct {
	opts       MCPOptions
	httpClient *http.Client

	mu            sync.Mutex
	directSrv     *Server
	ownsDirectSrv bool
}

// NewMCPServer creates a new MCPServer instance.
func NewMCPServer(opts MCPOptions) *MCPServer {
	if opts.DevicePrefix == "" {
		opts.DevicePrefix = "mcp"
	}
	return &MCPServer{
		opts:       opts,
		httpClient: &http.Client{Timeout: 65 * time.Second},
		directSrv:  opts.DirectServer,
	}
}

// Close releases any lazily initialized offline Server resources.
func (m *MCPServer) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ownsDirectSrv && m.directSrv != nil {
		m.directSrv.Close()
		m.directSrv = nil
		m.ownsDirectSrv = false
	}
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type mcpToolDef struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	InputSchema map[string]any     `json:"inputSchema"`
	Annotations mcpToolAnnotations `json:"annotations"`
	Write       bool               `json:"-"`
}

type mcpToolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpToolResult struct {
	Content []mcpToolContent `json:"content"`
	IsError bool             `json:"isError,omitempty"`
}

// Serve runs the JSON-RPC 2.0 loop reading newline-delimited messages from in and writing responses to out.
func (m *MCPServer) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	reader := bufio.NewReaderSize(in, 64*1024)
	var writeMu sync.Mutex

	writeResp := func(resp jsonRPCResponse) error {
		b, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err = out.Write(b)
		return err
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		line, err := readLineLimited(reader, mcpMaxLineBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			if errors.Is(err, errLineTooLong) {
				_ = writeResp(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &jsonRPCError{Code: -32600, Message: "request line exceeds 1MB limit"},
				})
				continue
			}
			return err
		}

		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}

		var req jsonRPCRequest
		if err := json.Unmarshal(trimmed, &req); err != nil {
			if werr := writeResp(jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &jsonRPCError{Code: -32700, Message: "parse error: " + err.Error()},
			}); werr != nil {
				return werr
			}
			continue
		}

		if req.JSONRPC != "2.0" || req.Method == "" {
			if len(req.ID) > 0 && string(req.ID) != "null" {
				if werr := writeResp(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Error:   &jsonRPCError{Code: -32600, Message: "invalid JSON-RPC 2.0 request"},
				}); werr != nil {
					return werr
				}
			}
			continue
		}

		// Notifications have no id and must not receive a response.
		isNotification := len(bytes.TrimSpace(req.ID)) == 0
		resp := m.handleRequest(ctx, req)
		if isNotification || resp == nil {
			continue
		}
		if werr := writeResp(*resp); werr != nil {
			return werr
		}
	}
}

var errLineTooLong = errors.New("line too long")

func readLineLimited(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			// Drain remainder of the oversized line.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			return nil, errLineTooLong
		}
		buf = append(buf, frag...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) > 0 {
				return buf, nil
			}
			return nil, err
		}
		return buf, nil
	}
}

func (m *MCPServer) handleRequest(ctx context.Context, req jsonRPCRequest) *jsonRPCResponse {
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		ver := mcpDefaultProtocolVersion
		if mcpSupportedProtocols[params.ProtocolVersion] {
			ver = params.ProtocolVersion
		}
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ver,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "Plainote",
					"version": AppVersion,
				},
			},
		}

	case "notifications/initialized", "notifications/cancelled":
		return nil

	case "ping":
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}

	case "tools/list":
		defs := m.visibleTools()
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": defs,
			},
		}

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			return &jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &jsonRPCError{Code: -32602, Message: "invalid tools/call params"},
			}
		}
		res := m.callTool(ctx, params.Name, params.Arguments)
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}

	default:
		return &jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func mcpToolCatalog() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "list_vaults",
			Description: "List all registered Plainote vaults with their vaultKey, name, note count, current flag, readOnly and missing status.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true},
		},
		{
			Name:        "list_tags",
			Description: "List all #tags and their counts in a Plainote vault.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"vaultKey": map[string]any{"type": "string", "description": "Optional target vault key from list_vaults; omits to use the current default vault."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true},
		},
		{
			Name:        "search_notes",
			Description: "Search and filter Plainote notes by keyword, tag, date or date range, trash status, and todo status.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"vaultKey":     map[string]any{"type": "string", "description": "Optional target vault key; omits to use the current default vault."},
					"query":        map[string]any{"type": "string", "description": "Case-insensitive full-text keyword."},
					"tag":          map[string]any{"type": "string", "description": "Filter by tag name (with or without leading #)."},
					"date":         map[string]any{"type": "string", "description": "Filter by exact date (yyyy-MM-dd)."},
					"dateFrom":     map[string]any{"type": "string", "description": "Inclusive start date (yyyy-MM-dd)."},
					"dateTo":       map[string]any{"type": "string", "description": "Inclusive end date (yyyy-MM-dd)."},
					"includeTrash": map[string]any{"type": "boolean", "description": "If true, search trashed notes instead of active notes."},
					"todo":         map[string]any{"type": "string", "enum": []string{"open", "done", "any"}, "description": "Filter by todo checkbox status."},
					"limit":        map[string]any{"type": "integer", "description": "Maximum number of newest matching notes to return (default 50, max 200)."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true},
		},
		{
			Name:        "get_day_raw",
			Description: "Read the raw Markdown content of a specific day (yyyy-MM-dd) in a Plainote vault.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"vaultKey": map[string]any{"type": "string", "description": "Optional target vault key."},
					"date":     map[string]any{"type": "string", "description": "Target date in yyyy-MM-dd format (defaults to today)."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true},
		},
		{
			Name:        "add_note",
			Description: "Add a new plain-text Markdown note to a Plainote vault (with automatic Markdown v2 sanitization).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"text"},
				"properties": map[string]any{
					"vaultKey": map[string]any{"type": "string", "description": "Optional target vault key; strict match (no silent fallback)."},
					"text":     map[string]any{"type": "string", "description": "Markdown note content (max 256KB)."},
					"tags":     map[string]any{"type": "string", "description": "Optional space-separated tags to append (e.g. '#idea #work')."},
					"refId":    map[string]any{"type": "string", "description": "Optional note ID in the same vault to reply/quote."},
					"date":     map[string]any{"type": "string", "description": "Optional date (yyyy-MM-dd); defaults to today."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false},
			Write:       true,
		},
		{
			Name:        "edit_note",
			Description: "Edit the text of an existing note by ID (preserves anchor metadata and trash status).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "text"},
				"properties": map[string]any{
					"vaultKey": map[string]any{"type": "string", "description": "Optional target vault key; strict match."},
					"id":       map[string]any{"type": "string", "description": "Target note ID."},
					"text":     map[string]any{"type": "string", "description": "New Markdown note content (max 256KB)."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: true},
			Write:       true,
		},
		{
			Name:        "toggle_todo",
			Description: "Toggle the first Markdown todo checkbox (- [ ] <-> - [x]) in a note by ID.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"vaultKey": map[string]any{"type": "string", "description": "Optional target vault key; strict match."},
					"id":       map[string]any{"type": "string", "description": "Target note ID."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false},
			Write:       true,
		},
		{
			Name:        "trash_note",
			Description: "Soft-delete a note by moving it to Trash (#trash(yyyy-MM-dd)). Reversible for 30 days via restore_note.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"vaultKey": map[string]any{"type": "string", "description": "Optional target vault key; strict match."},
					"id":       map[string]any{"type": "string", "description": "Target note ID."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: true},
			Write:       true,
		},
		{
			Name:        "restore_note",
			Description: "Restore a soft-deleted note from Trash by ID.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"vaultKey": map[string]any{"type": "string", "description": "Optional target vault key; strict match."},
					"id":       map[string]any{"type": "string", "description": "Target note ID."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: true},
			Write:       true,
		},
		{
			Name:        "export_backup",
			Description: "Export a full .zip backup of a Plainote vault (excludes local secrets and sync-base) to a new file without overwriting existing files.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"vaultKey":  map[string]any{"type": "string", "description": "Optional target vault key; strict match."},
					"outputDir": map[string]any{"type": "string", "description": "Optional destination directory; defaults to Plainote's DataDir/backups."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false},
			Write:       true,
		},
		{
			Name:        "create_vault",
			Description: "Create a new empty Plainote vault folder and register it (enforces anti-nesting and filename safety).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"name"},
				"properties": map[string]any{
					"name":      map[string]any{"type": "string", "description": "Name of the new vault."},
					"parentDir": map[string]any{"type": "string", "description": "Optional parent folder; omits to place alongside existing vaults."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false},
			Write:       true,
		},
		{
			Name:        "sync_now",
			Description: "Trigger a safe 3-way merge WebDAV sync for a vault (never performs destructive overwrite; creates pre-sync snapshot automatically).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"vaultKey": map[string]any{"type": "string", "description": "Optional target vault key; strict match."},
				},
			},
			Annotations: mcpToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: true},
			Write:       true,
		},
	}
}

func (m *MCPServer) visibleTools() []mcpToolDef {
	all := mcpToolCatalog()
	if !m.opts.ReadOnly {
		return all
	}
	out := make([]mcpToolDef, 0, len(all))
	for _, t := range all {
		if !t.Write {
			out = append(out, t)
		}
	}
	return out
}

func mcpOK(payload any) mcpToolResult {
	b, _ := json.MarshalIndent(payload, "", "  ")
	return mcpToolResult{
		Content: []mcpToolContent{{Type: "text", Text: string(b)}},
	}
}

func mcpErr(err error) mcpToolResult {
	msg := "unknown error"
	if err != nil {
		msg = err.Error()
	}
	return mcpToolResult{
		Content: []mcpToolContent{{Type: "text", Text: msg}},
		IsError: true,
	}
}

func (m *MCPServer) callTool(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	var def *mcpToolDef
	for _, t := range mcpToolCatalog() {
		if t.Name == name {
			cp := t
			def = &cp
			break
		}
	}
	if def == nil {
		return mcpErr(fmt.Errorf("未知或不允许的工具：%s", name))
	}
	if def.Write && m.opts.ReadOnly {
		return mcpErr(fmt.Errorf("当前 MCP Server 处于只读模式（-read-only），已拒绝写操作：%s", name))
	}

	desktopURL := m.probeDesktopURL(ctx)
	var (
		res any
		err error
	)
	switch name {
	case "list_vaults":
		res, err = m.toolListVaults(ctx, desktopURL)
	case "list_tags":
		res, err = m.toolListTags(ctx, desktopURL, rawArgs)
	case "search_notes":
		res, err = m.toolSearchNotes(ctx, desktopURL, rawArgs)
	case "get_day_raw":
		res, err = m.toolGetDayRaw(ctx, desktopURL, rawArgs)
	case "add_note":
		res, err = m.toolAddNote(ctx, desktopURL, rawArgs)
	case "edit_note":
		res, err = m.toolEditNote(ctx, desktopURL, rawArgs)
	case "toggle_todo":
		res, err = m.toolMessageAction(ctx, desktopURL, rawArgs, "toggle-todo")
	case "trash_note":
		res, err = m.toolMessageAction(ctx, desktopURL, rawArgs, "trash")
	case "restore_note":
		res, err = m.toolMessageAction(ctx, desktopURL, rawArgs, "restore")
	case "export_backup":
		res, err = m.toolExportBackup(ctx, desktopURL, rawArgs)
	case "create_vault":
		res, err = m.toolCreateVault(ctx, desktopURL, rawArgs)
	case "sync_now":
		res, err = m.toolSyncNow(ctx, desktopURL, rawArgs)
	default:
		err = fmt.Errorf("未知工具：%s", name)
	}
	if err != nil {
		return mcpErr(err)
	}
	return mcpOK(res)
}

func (m *MCPServer) probeDesktopURL(ctx context.Context) string {
	if strings.TrimSpace(m.opts.OverrideDesktopURL) != "" {
		return strings.TrimRight(strings.TrimSpace(m.opts.OverrideDesktopURL), "/")
	}
	if m.opts.DirectServer != nil || strings.TrimSpace(m.opts.ExplicitVaultDir) != "" {
		return ""
	}
	if strings.TrimSpace(m.opts.InstanceFile) == "" {
		return ""
	}
	b, err := os.ReadFile(m.opts.InstanceFile)
	if err != nil {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(string(b)), "/")
	if base == "" {
		return ""
	}
	pctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, base+"/api/health", nil)
	if err != nil {
		return ""
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return ""
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return base
	}
	return ""
}

func (m *MCPServer) getDirectServer() (*Server, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.directSrv != nil {
		return m.directSrv, nil
	}
	dataDir := m.opts.DataDir
	if dataDir == "" {
		if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
			dataDir = filepath.Join(cfg, "Plainote")
		} else {
			return nil, fmt.Errorf("无法确定 Plainote 配置目录，请通过 -data-dir 指定")
		}
	}
	defaultVault := m.opts.ExplicitVaultDir
	if defaultVault == "" {
		defaultVault = m.opts.DefaultVaultDir
	}
	if defaultVault == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			defaultVault = filepath.Join(home, "Documents", "Plainote", "我的想法")
		}
	}
	mgr, err := NewVaultManager(dataDir, defaultVault, m.opts.DevicePrefix)
	if err != nil {
		return nil, fmt.Errorf("初始化离线笔记库失败：%w", err)
	}
	if m.opts.ExplicitVaultDir != "" {
		if _, err := mgr.OpenVault(m.opts.ExplicitVaultDir); err != nil {
			return nil, fmt.Errorf("打开指定库失败：%w", err)
		}
	}
	srv := NewServer(mgr, ServerOptions{
		Platform:   m.opts.Platform,
		DefaultDir: filepath.Dir(defaultVault),
	})
	m.directSrv = srv
	m.ownsDirectSrv = true
	return srv, nil
}

func (m *MCPServer) resolveDirectVaultStrict(srv *Server, reqKey string) (*Vault, string, error) {
	reqKey = strings.TrimSpace(reqKey)
	v, fallback := srv.Mgr.Resolve(reqKey)
	if v == nil {
		return nil, "", fmt.Errorf("没有可用的笔记库")
	}
	if reqKey != "" && fallback {
		return nil, "", fmt.Errorf("指定的目标笔记库不存在或已失效：%s", reqKey)
	}
	v.Refresh()
	return v, VaultKey(v.Dir), nil
}

func (m *MCPServer) desktopRequest(ctx context.Context, method, fullURL string, payload any) ([]byte, http.Header, error) {
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Plainote-Client", "plainote-mcp")
	req.Header.Set("X-Plainote-Strict-Vault", "1")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("连接运行中的 Plainote 失败：%w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.Header, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &errObj) == nil && errObj.Error != "" {
			return nil, resp.Header, errors.New(errObj.Error)
		}
		return nil, resp.Header, fmt.Errorf("Plainote 返回 HTTP %d", resp.StatusCode)
	}
	return data, resp.Header, nil
}

func sanitizeMCPText(raw string) (string, error) {
	if len(raw) > maxClipBodyBytes {
		return "", fmt.Errorf("笔记内容过大（单条上限 256KB）")
	}
	clean := sanitizeClippedBody(raw)
	if clean == "" {
		return "", fmt.Errorf("笔记内容为空")
	}
	return clean, nil
}

func appendMCPTags(body, rawTags string) string {
	tokens := normalizeClipTags(rawTags)
	if len(tokens) == 0 {
		return body
	}
	lower := strings.ToLower(body)
	var extra []string
	for _, t := range tokens {
		if !strings.Contains(lower, strings.ToLower(t)) {
			extra = append(extra, t)
		}
	}
	if len(extra) == 0 {
		return body
	}
	return body + "\n" + strings.Join(extra, " ")
}

func (m *MCPServer) toolListVaults(ctx context.Context, desktopURL string) (any, error) {
	if desktopURL != "" {
		data, _, err := m.desktopRequest(ctx, http.MethodGet, desktopURL+"/api/vaults", nil)
		if err != nil {
			return nil, err
		}
		var out struct {
			Vaults []VaultSummary `json:"vaults"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, err
		}
		return map[string]any{"mode": "online", "vaults": out.Vaults}, nil
	}
	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	curKey := ""
	if cur := srv.Mgr.Current(); cur != nil {
		curKey = VaultKey(cur.Dir)
	}
	return map[string]any{"mode": "offline", "vaults": srv.Mgr.ListVaults(curKey)}, nil
}

func (m *MCPServer) toolListTags(ctx context.Context, desktopURL string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		VaultKey string `json:"vaultKey"`
	}
	_ = json.Unmarshal(rawArgs, &args)

	if desktopURL != "" {
		q := url.Values{}
		q.Set("limit", "1")
		if strings.TrimSpace(args.VaultKey) != "" {
			q.Set("v", strings.TrimSpace(args.VaultKey))
		}
		data, _, err := m.desktopRequest(ctx, http.MethodGet, desktopURL+"/api/state?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var st struct {
			Vault struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"vault"`
			Tags []struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
			} `json:"tags"`
		}
		if err := json.Unmarshal(data, &st); err != nil {
			return nil, err
		}
		return map[string]any{
			"mode":      "online",
			"vaultKey":  st.Vault.Key,
			"vaultName": st.Vault.Name,
			"tags":      st.Tags,
		}, nil
	}

	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	v, key, err := m.resolveDirectVaultStrict(srv, args.VaultKey)
	if err != nil {
		return nil, err
	}
	all := v.AllMessagesAnnotated()
	counts := map[string]int{}
	for _, msg := range all {
		if msg.Trashed {
			continue
		}
		for _, t := range msg.Tags {
			counts[t]++
		}
	}
	type tagInfo struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	tags := make([]tagInfo, 0, len(counts))
	for name, c := range counts {
		tags = append(tags, tagInfo{Name: name, Count: c})
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].Count != tags[j].Count {
			return tags[i].Count > tags[j].Count
		}
		return tags[i].Name < tags[j].Name
	})
	return map[string]any{
		"mode":      "offline",
		"vaultKey":  key,
		"vaultName": v.Meta.Name,
		"tags":      tags,
	}, nil
}

func (m *MCPServer) toolSearchNotes(ctx context.Context, desktopURL string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		VaultKey     string `json:"vaultKey"`
		Query        string `json:"query"`
		Tag          string `json:"tag"`
		Date         string `json:"date"`
		DateFrom     string `json:"dateFrom"`
		DateTo       string `json:"dateTo"`
		IncludeTrash bool   `json:"includeTrash"`
		Todo         string `json:"todo"` // "", "open", "done", "any"
		Limit        int    `json:"limit"`
	}
	_ = json.Unmarshal(rawArgs, &args)

	if args.Date != "" && !isValidDateStr(args.Date) {
		return nil, fmt.Errorf("date 格式无效，应为 yyyy-MM-dd")
	}
	if args.DateFrom != "" && !isValidDateStr(args.DateFrom) {
		return nil, fmt.Errorf("dateFrom 格式无效，应为 yyyy-MM-dd")
	}
	if args.DateTo != "" && !isValidDateStr(args.DateTo) {
		return nil, fmt.Errorf("dateTo 格式无效，应为 yyyy-MM-dd")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = mcpDefaultSearchLimit
	}
	if limit > mcpMaxSearchLimit {
		limit = mcpMaxSearchLimit
	}

	tagFilter := strings.TrimPrefix(strings.TrimSpace(args.Tag), "#")
	kw := strings.ToLower(strings.TrimSpace(args.Query))
	todoFilter := strings.ToLower(strings.TrimSpace(args.Todo))

	var (
		all       []Message
		vaultKey  string
		vaultName string
		mode      string
	)

	if desktopURL != "" {
		mode = "online"
		q := url.Values{}
		q.Set("limit", "5000")
		if strings.TrimSpace(args.VaultKey) != "" {
			q.Set("v", strings.TrimSpace(args.VaultKey))
		}
		if args.IncludeTrash {
			q.Set("filter", "trash")
		}
		if args.Date != "" {
			q.Set("date", args.Date)
		}
		if tagFilter != "" {
			q.Set("tag", tagFilter)
		}
		if kw != "" {
			q.Set("q", kw)
		}
		data, _, err := m.desktopRequest(ctx, http.MethodGet, desktopURL+"/api/state?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var st struct {
			Vault struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"vault"`
			Messages []Message `json:"messages"`
		}
		if err := json.Unmarshal(data, &st); err != nil {
			return nil, err
		}
		vaultKey = st.Vault.Key
		vaultName = st.Vault.Name
		all = st.Messages
	} else {
		mode = "offline"
		srv, err := m.getDirectServer()
		if err != nil {
			return nil, err
		}
		v, key, err := m.resolveDirectVaultStrict(srv, args.VaultKey)
		if err != nil {
			return nil, err
		}
		vaultKey = key
		vaultName = v.Meta.Name
		all = v.AllMessagesAnnotated()
	}

	var matched []Message
	for _, msg := range all {
		if args.IncludeTrash {
			if !msg.Trashed {
				continue
			}
		} else if msg.Trashed {
			continue
		}
		if args.Date != "" && msg.Date != args.Date {
			continue
		}
		if args.DateFrom != "" && msg.Date < args.DateFrom {
			continue
		}
		if args.DateTo != "" && msg.Date > args.DateTo {
			continue
		}
		if tagFilter != "" {
			found := false
			for _, t := range msg.Tags {
				if strings.EqualFold(t, tagFilter) {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if kw != "" && !strings.Contains(strings.ToLower(BodyText(msg.Text)), kw) {
			continue
		}
		switch todoFilter {
		case "open":
			if msg.Todo != 0 {
				continue
			}
		case "done":
			if msg.Todo != 1 {
				continue
			}
		}
		matched = append(matched, msg)
	}

	totalMatched := len(matched)
	truncated := false
	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
		truncated = true
	}
	if matched == nil {
		matched = []Message{}
	}
	return map[string]any{
		"mode":         mode,
		"vaultKey":     vaultKey,
		"vaultName":    vaultName,
		"totalMatched": totalMatched,
		"truncated":    truncated,
		"notes":        matched,
	}, nil
}

func (m *MCPServer) toolGetDayRaw(ctx context.Context, desktopURL string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		VaultKey string `json:"vaultKey"`
		Date     string `json:"date"`
	}
	_ = json.Unmarshal(rawArgs, &args)

	date := strings.TrimSpace(args.Date)
	if date == "" {
		date = time.Now().Format("2006-01-02")
	} else if !isValidDateStr(date) {
		return nil, fmt.Errorf("date 格式无效，应为 yyyy-MM-dd")
	}

	if desktopURL != "" {
		q := url.Values{}
		q.Set("date", date)
		if strings.TrimSpace(args.VaultKey) != "" {
			q.Set("v", strings.TrimSpace(args.VaultKey))
		}
		data, _, err := m.desktopRequest(ctx, http.MethodGet, desktopURL+"/api/raw?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"mode":     "online",
			"vaultKey": strings.TrimSpace(args.VaultKey),
			"date":     date,
			"markdown": string(data),
		}, nil
	}

	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	v, key, err := m.resolveDirectVaultStrict(srv, args.VaultKey)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"mode":      "offline",
		"vaultKey":  key,
		"vaultName": v.Meta.Name,
		"date":      date,
		"markdown":  v.RawDay(date),
	}, nil
}

func (m *MCPServer) toolAddNote(ctx context.Context, desktopURL string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		VaultKey string `json:"vaultKey"`
		Text     string `json:"text"`
		Tags     string `json:"tags"`
		RefID    string `json:"refId"`
		Date     string `json:"date"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("参数格式无效：%w", err)
	}
	clean, err := sanitizeMCPText(args.Text)
	if err != nil {
		return nil, err
	}
	clean = appendMCPTags(clean, args.Tags)

	date := strings.TrimSpace(args.Date)
	if date == "" {
		date = time.Now().Format("2006-01-02")
	} else if !isValidDateStr(date) {
		return nil, fmt.Errorf("date 格式无效，应为 yyyy-MM-dd")
	}

	if desktopURL != "" {
		u := desktopURL + "/api/messages"
		if strings.TrimSpace(args.VaultKey) != "" {
			u += "?v=" + url.QueryEscape(strings.TrimSpace(args.VaultKey))
		}
		data, _, err := m.desktopRequest(ctx, http.MethodPost, u, map[string]any{
			"text":  clean,
			"refId": strings.TrimSpace(args.RefID),
			"date":  date,
		})
		if err != nil {
			return nil, err
		}
		var msg Message
		_ = json.Unmarshal(data, &msg)
		return map[string]any{
			"ok":       true,
			"mode":     "online",
			"vaultKey": strings.TrimSpace(args.VaultKey),
			"note":     msg,
		}, nil
	}

	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	v, key, err := m.resolveDirectVaultStrict(srv, args.VaultKey)
	if err != nil {
		return nil, err
	}
	msg, err := v.AppendMessage(date, clean, strings.TrimSpace(args.RefID), time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":        true,
		"mode":      "offline",
		"vaultKey":  key,
		"vaultName": v.Meta.Name,
		"note":      msg,
	}, nil
}

func (m *MCPServer) toolEditNote(ctx context.Context, desktopURL string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		VaultKey string `json:"vaultKey"`
		ID       string `json:"id"`
		Text     string `json:"text"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("参数格式无效：%w", err)
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, fmt.Errorf("缺少笔记 id")
	}
	clean, err := sanitizeMCPText(args.Text)
	if err != nil {
		return nil, err
	}

	if desktopURL != "" {
		u := fmt.Sprintf("%s/api/messages/%s/edit", desktopURL, url.PathEscape(id))
		if strings.TrimSpace(args.VaultKey) != "" {
			u += "?v=" + url.QueryEscape(strings.TrimSpace(args.VaultKey))
		}
		if _, _, err := m.desktopRequest(ctx, http.MethodPost, u, map[string]any{"text": clean}); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "mode": "online", "id": id, "vaultKey": strings.TrimSpace(args.VaultKey)}, nil
	}

	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	v, key, err := m.resolveDirectVaultStrict(srv, args.VaultKey)
	if err != nil {
		return nil, err
	}
	err = v.MutateMessage(id, func(msg *Message) error {
		if tm := trashRe.FindString(msg.Text); tm != "" && !strings.Contains(clean, "#trash(") {
			msg.Text = clean + tm
		} else {
			msg.Text = clean
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "mode": "offline", "id": id, "vaultKey": key, "vaultName": v.Meta.Name}, nil
}

func (m *MCPServer) toolMessageAction(ctx context.Context, desktopURL string, rawArgs json.RawMessage, act string) (any, error) {
	var args struct {
		VaultKey string `json:"vaultKey"`
		ID       string `json:"id"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("参数格式无效：%w", err)
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, fmt.Errorf("缺少笔记 id")
	}

	if desktopURL != "" {
		u := fmt.Sprintf("%s/api/messages/%s/%s", desktopURL, url.PathEscape(id), act)
		if strings.TrimSpace(args.VaultKey) != "" {
			u += "?v=" + url.QueryEscape(strings.TrimSpace(args.VaultKey))
		}
		if _, _, err := m.desktopRequest(ctx, http.MethodPost, u, map[string]any{}); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "mode": "online", "action": act, "id": id, "vaultKey": strings.TrimSpace(args.VaultKey)}, nil
	}

	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	v, key, err := m.resolveDirectVaultStrict(srv, args.VaultKey)
	if err != nil {
		return nil, err
	}
	switch act {
	case "trash":
		err = v.MutateMessage(id, func(msg *Message) error {
			if strings.Contains(msg.Text, "#trash(") {
				return nil
			}
			msg.Text = strings.TrimRight(msg.Text, " ") + " #trash(" + time.Now().Format("2006-01-02") + ")"
			return nil
		})
	case "restore":
		err = v.MutateMessage(id, func(msg *Message) error {
			msg.Text = strings.TrimSpace(trashRe.ReplaceAllString(msg.Text, ""))
			return nil
		})
	case "toggle-todo":
		err = v.MutateMessage(id, func(msg *Message) error {
			msg.Text = toggleFirstTodo(msg.Text)
			return nil
		})
	default:
		err = fmt.Errorf("不支持的操作：%s", act)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "mode": "offline", "action": act, "id": id, "vaultKey": key, "vaultName": v.Meta.Name}, nil
}

func (m *MCPServer) resolveBackupDir(rawOutputDir string) (string, error) {
	dir := strings.TrimSpace(rawOutputDir)
	if dir == "" {
		base := m.opts.DataDir
		if base == "" {
			if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
				base = filepath.Join(cfg, "Plainote")
			} else {
				return "", fmt.Errorf("无法确定默认备份目录，请传入 outputDir")
			}
		}
		dir = filepath.Join(base, "backups")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("无效的导出目录：%w", err)
	}
	if st, err := os.Stat(abs); err == nil && !st.IsDir() {
		return "", fmt.Errorf("outputDir 必须是文件夹路径：%s", abs)
	}
	if err := os.MkdirAll(abs, 0755); err != nil {
		return "", fmt.Errorf("创建备份目录失败：%w", err)
	}
	return abs, nil
}

// createExclusiveBackupFile creates a brand-new .zip file in dir using O_CREATE|O_EXCL
// so an existing file can never be overwritten.
func createExclusiveBackupFile(dir, vaultName string) (*os.File, string, error) {
	safeName := mcpSafeFilenameRe.ReplaceAllString(strings.TrimSpace(vaultName), "_")
	if safeName == "" {
		safeName = "Plainote"
	}
	ts := time.Now().Format("20060102-150405")
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("%s-backup-%s.zip", safeName, ts)
		if i > 0 {
			name = fmt.Sprintf("%s-backup-%s-%d.zip", safeName, ts, i)
		}
		full := filepath.Join(dir, name)
		f, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			return f, full, nil
		}
		if !os.IsExist(err) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("无法生成唯一的备份文件名")
}

func (m *MCPServer) toolExportBackup(ctx context.Context, desktopURL string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		VaultKey  string `json:"vaultKey"`
		OutputDir string `json:"outputDir"`
	}
	_ = json.Unmarshal(rawArgs, &args)

	outDir, err := m.resolveBackupDir(args.OutputDir)
	if err != nil {
		return nil, err
	}

	if desktopURL != "" {
		// Fetch vault name via /api/state (strict) first, then stream /api/export.
		q := url.Values{}
		q.Set("limit", "1")
		if strings.TrimSpace(args.VaultKey) != "" {
			q.Set("v", strings.TrimSpace(args.VaultKey))
		}
		stData, _, err := m.desktopRequest(ctx, http.MethodGet, desktopURL+"/api/state?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var st struct {
			Vault struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"vault"`
		}
		if err := json.Unmarshal(stData, &st); err != nil {
			return nil, err
		}

		expURL := desktopURL + "/api/export?v=" + url.QueryEscape(st.Vault.Key)
		zipBytes, _, err := m.desktopRequest(ctx, http.MethodGet, expURL, nil)
		if err != nil {
			return nil, err
		}
		f, fullPath, err := createExclusiveBackupFile(outDir, st.Vault.Name)
		if err != nil {
			return nil, err
		}
		n, werr := f.Write(zipBytes)
		cerr := f.Close()
		if werr != nil || cerr != nil {
			_ = os.Remove(fullPath)
			if werr != nil {
				return nil, werr
			}
			return nil, cerr
		}
		return map[string]any{
			"ok":        true,
			"mode":      "online",
			"vaultKey":  st.Vault.Key,
			"vaultName": st.Vault.Name,
			"path":      fullPath,
			"bytes":     n,
		}, nil
	}

	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	v, key, err := m.resolveDirectVaultStrict(srv, args.VaultKey)
	if err != nil {
		return nil, err
	}
	f, fullPath, err := createExclusiveBackupFile(outDir, v.Meta.Name)
	if err != nil {
		return nil, err
	}
	expErr := v.ExportZip(f)
	cerr := f.Close()
	if expErr != nil || cerr != nil {
		_ = os.Remove(fullPath)
		if expErr != nil {
			return nil, expErr
		}
		return nil, cerr
	}
	var size int64
	if st, err := os.Stat(fullPath); err == nil {
		size = st.Size()
	}
	return map[string]any{
		"ok":        true,
		"mode":      "offline",
		"vaultKey":  key,
		"vaultName": v.Meta.Name,
		"path":      fullPath,
		"bytes":     size,
	}, nil
}

func (m *MCPServer) toolCreateVault(ctx context.Context, desktopURL string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Name      string `json:"name"`
		ParentDir string `json:"parentDir"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("参数格式无效：%w", err)
	}
	name := strings.TrimSpace(args.Name)
	if name == "" {
		return nil, fmt.Errorf("库名不能为空")
	}

	if desktopURL != "" {
		data, _, err := m.desktopRequest(ctx, http.MethodPost, desktopURL+"/api/vaults/create", map[string]any{
			"name":      name,
			"parentDir": strings.TrimSpace(args.ParentDir),
		})
		if err != nil {
			return nil, err
		}
		var out map[string]any
		_ = json.Unmarshal(data, &out)
		if out == nil {
			out = map[string]any{"ok": true}
		}
		out["mode"] = "online"
		return out, nil
	}

	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	v, err := srv.Mgr.CreateVault(strings.TrimSpace(args.ParentDir), name)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":   true,
		"mode": "offline",
		"key":  VaultKey(v.Dir),
		"name": v.Meta.Name,
		"path": v.Dir,
	}, nil
}

func (m *MCPServer) toolSyncNow(ctx context.Context, desktopURL string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		VaultKey string `json:"vaultKey"`
	}
	_ = json.Unmarshal(rawArgs, &args)

	if desktopURL != "" {
		u := desktopURL + "/api/sync/run"
		if strings.TrimSpace(args.VaultKey) != "" {
			u += "?v=" + url.QueryEscape(strings.TrimSpace(args.VaultKey))
		}
		// Hardcoded safe merge mode only; never allows destructive overwrite or vault mismatch override.
		data, _, err := m.desktopRequest(ctx, http.MethodPost, u, map[string]any{
			"mode":               "merge",
			"forceVaultMismatch": false,
			"adoptRemoteVaultId": false,
		})
		if err != nil {
			return nil, err
		}
		var out map[string]any
		_ = json.Unmarshal(data, &out)
		if out == nil {
			out = map[string]any{"ok": true}
		}
		out["mode"] = "online"
		return out, nil
	}

	srv, err := m.getDirectServer()
	if err != nil {
		return nil, err
	}
	v, key, err := m.resolveDirectVaultStrict(srv, args.VaultKey)
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	res, err := srv.runSyncForVault(sctx, v, SyncOptions{
		Mode:               "merge",
		ForceVaultMismatch: false,
		AdoptRemoteVaultID: false,
		SnapshotDir:        filepath.Join(srv.Mgr.DataDir, "snapshots"),
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":        true,
		"mode":      "offline",
		"vaultKey":  key,
		"vaultName": v.Meta.Name,
		"result":    res,
	}, nil
}
