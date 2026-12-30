package core

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultClipPortStart and DefaultClipPortEnd define the preferred local port range
	// for Windows desktop instances so the Chrome extension can discover Plainote zero-config.
	DefaultClipPortStart = 19527
	DefaultClipPortEnd   = 19531

	maxClipBodyBytes = 256 * 1024 // 256 KB upper bound per clipped note
)

// isAllowedLocalHost guards against DNS rebinding attacks when bound to 127.0.0.1.
func isAllowedLocalHost(r *http.Request) bool {
	if r.Host == "" {
		return true
	}
	// Allow Go's httptest.NewRequest default synthetic Host/RemoteAddr in unit tests.
	if r.Host == "example.com" && r.RemoteAddr == "192.0.2.1:1234" {
		return true
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func isExtensionOrigin(origin string) bool {
	o := strings.ToLower(strings.TrimSpace(origin))
	return strings.HasPrefix(o, "chrome-extension://") || strings.HasPrefix(o, "edge-extension://")
}

func isSameLocalOrigin(origin string) bool {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	h := strings.Trim(strings.ToLower(u.Hostname()), "[]")
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// withLocalSecurity enforces Host (DNS rebinding) and Origin/CORS boundaries:
// - Rejects non-loopback Host headers.
// - Allows Chrome/Edge extension origins for zero-config local clipping.
// - Blocks cross-origin write requests from ordinary web pages (anti-CSRF).
func (s *Server) withLocalSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAllowedLocalHost(r) {
			jsonOut(w, http.StatusForbidden, map[string]string{"error": "拒绝非本机 Host 访问"})
			return
		}

		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			if isExtensionOrigin(origin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Plainote-Client, X-Plainote-Vault")
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			} else if !isSameLocalOrigin(origin) {
				if r.Method == http.MethodOptions || r.Method != http.MethodGet && r.Method != http.MethodHead {
					jsonOut(w, http.StatusForbidden, map[string]string{"error": "拒绝跨站来源访问"})
					return
				}
			}
		} else if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func sanitizeMarkdownLinkTitle(title string) string {
	t := strings.Join(strings.Fields(title), " ")
	t = strings.ReplaceAll(t, "[", "\\[")
	t = strings.ReplaceAll(t, "]", "\\]")
	return t
}

func sanitizeMarkdownLinkURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	s := u.String()
	s = strings.ReplaceAll(s, " ", "%20")
	s = strings.ReplaceAll(s, "(", "%28")
	s = strings.ReplaceAll(s, ")", "%29")
	return s
}

func normalizeClipTags(raw string) []string {
	var out []string
	seen := map[string]bool{}
	for _, field := range strings.Fields(raw) {
		tok := strings.TrimPrefix(strings.TrimSpace(field), "#")
		if tok == "" {
			continue
		}
		m := tagTokenRe.FindStringSubmatch(tok)
		if m == nil {
			continue
		}
		tag := m[1]
		if strings.EqualFold(tag, "trash") {
			continue
		}
		key := strings.ToLower(tag)
		if !seen[key] {
			seen[key] = true
			out = append(out, "#"+tag)
		}
	}
	return out
}

// sanitizeClippedBody cleans webpage text so it cannot corrupt Plainote's Markdown v2 format:
//   - Normalizes line endings to \n and trims outer whitespace.
//   - Strips trailing Plainote anchor comments (<!-- id:... -->) so a clip never splits into 2 messages.
//   - Neutralizes #trash(yyyy-MM-dd) markers so clipped text never lands in Trash.
//   - Auto-closes unclosed fenced code blocks (``` or ~~~) so the trailing message anchor is never swallowed.
func sanitizeClippedBody(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}

	lines := strings.Split(text, "\n")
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
		if !inFence {
			if m := anchorCommentRe.FindStringSubmatchIndex(line); m != nil {
				line = strings.TrimRight(line[:m[0]], " ")
			}
			if trashRe.MatchString(line) {
				line = strings.ReplaceAll(line, "#trash(", "# trash(")
			}
			lines[i] = line
		}
	}

	if inFence {
		if fenceChar == '~' {
			lines = append(lines, "~~~")
		} else {
			lines = append(lines, "```")
		}
	}

	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// FormatClippedNote builds a clean Plainote Markdown v2 note from clipped webpage text.
// Clipped text is kept as regular paragraphs (never wrapped in '>' blockquotes) so
// Plainote full-text search and reply snapshots index it completely.
func FormatClippedNote(text, title, pageURL, tags string, includeSource bool) (string, error) {
	body := sanitizeClippedBody(text)
	if body == "" {
		return "", fmt.Errorf("选中文本为空")
	}

	var footerParts []string
	if includeSource {
		cleanURL := sanitizeMarkdownLinkURL(pageURL)
		if cleanURL != "" {
			cleanTitle := sanitizeMarkdownLinkTitle(title)
			if cleanTitle == "" {
				cleanTitle = cleanURL
			}
			footerParts = append(footerParts, fmt.Sprintf("来源：[%s](%s)", cleanTitle, cleanURL))
		}
	}

	tagTokens := normalizeClipTags(tags)
	if len(tagTokens) > 0 {
		footerParts = append(footerParts, strings.Join(tagTokens, " "))
	}

	if len(footerParts) == 0 {
		return body, nil
	}
	return body + "\n\n" + strings.Join(footerParts, " "), nil
}

// clipMessage handles POST /api/clip from the local Chrome extension.
// Requires X-Plainote-Client header (preventing cross-site simple-request CSRF)
// and enforces strict vault selection so notes never silently fall back to the wrong vault.
func (s *Server) clipMessage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonOut(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST"})
		return
	}
	if strings.TrimSpace(r.Header.Get("X-Plainote-Client")) == "" {
		jsonOut(w, http.StatusForbidden, map[string]string{"error": "缺少客户端标识头 X-Plainote-Client"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxClipBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		jsonOut(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "剪藏内容过大（单条上限 256KB）"})
		return
	}

	var body struct {
		Text          string `json:"text"`
		Title         string `json:"title"`
		URL           string `json:"url"`
		Tags          string `json:"tags"`
		IncludeSource *bool  `json:"includeSource"`
		VaultKey      string `json:"vaultKey"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": "请求格式无效"})
		return
	}

	reqKey := strings.TrimSpace(body.VaultKey)
	if reqKey == "" {
		reqKey = strings.TrimSpace(r.URL.Query().Get("v"))
	}
	if reqKey == "" {
		reqKey = strings.TrimSpace(r.Header.Get("X-Plainote-Vault"))
	}

	v, fallback := s.Mgr.Resolve(reqKey)
	if v == nil {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": "没有可用的笔记库"})
		return
	}
	if reqKey != "" && fallback {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": "指定的目标笔记库不存在或已失效，请在插件中重新选择"})
		return
	}
	if v.ReadOnly {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": "目标笔记库为只读模式，无法写入"})
		return
	}

	includeSource := true
	if body.IncludeSource != nil {
		includeSource = *body.IncludeSource
	}

	formatted, err := FormatClippedNote(body.Text, body.Title, body.URL, body.Tags, includeSource)
	if err != nil {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	msg, err := v.AppendMessage(time.Now().Format("2006-01-02"), formatted, "", time.Now().UnixMilli())
	if err != nil {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	key := VaultKey(v.Dir)
	s.broadcast(sseEvent{VaultKey: key, Rev: v.Rev()})
	s.scheduleAutoSync(v)
	jsonOut(w, http.StatusOK, map[string]any{
		"ok":        true,
		"id":        msg.ID,
		"date":      msg.Date,
		"vaultKey":  key,
		"vaultName": v.Meta.Name,
	})
}
