package core

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// WebDAVTransport implements Transport over standard WebDAV (Nutstore, Synology NAS, Nextcloud, etc.).
type WebDAVTransport struct {
	BaseURL    string
	RemotePath string
	Username   string
	Password   string
	Client     *http.Client
	Caps       TransportCaps
}

// NewWebDAVTransport creates a WebDAVTransport with automatic server-quirk detection (e.g. Nutstore).
func NewWebDAVTransport(baseURL, remotePath, username, password string) (*WebDAVTransport, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return nil, fmt.Errorf("WebDAV 服务器地址不能为空")
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		baseURL = "https://" + baseURL
	}
	if _, err := url.Parse(baseURL); err != nil {
		return nil, fmt.Errorf("WebDAV 地址格式无效: %v", err)
	}

	caps := TransportCaps{SupportsIfMatch: true, MaxListItems: 0}
	lower := strings.ToLower(baseURL)
	if strings.Contains(lower, "jianguoyun.com") || strings.Contains(lower, "nutstore") {
		// Nutstore free tier: no reliable If-Match conditional PUT, 750 items/list limit, 600 req/30min
		caps.SupportsIfMatch = false
		caps.MaxListItems = 750
	}

	return &WebDAVTransport{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		RemotePath: strings.Trim(strings.ReplaceAll(remotePath, "\\", "/"), "/"),
		Username:   username,
		Password:   password,
		Client:     &http.Client{Timeout: 30 * time.Second},
		Caps:       caps,
	}, nil
}

func (w *WebDAVTransport) Capabilities() TransportCaps {
	return w.Caps
}

// buildURL joins BaseURL + RemotePath + relPath with proper per-segment percent-encoding (safe for Chinese names).
func (w *WebDAVTransport) buildURL(relPath string, trailingSlash bool) string {
	var segs []string
	for _, s := range strings.Split(w.RemotePath, "/") {
		if s != "" {
			segs = append(segs, url.PathEscape(s))
		}
	}
	for _, s := range strings.Split(strings.Trim(strings.ReplaceAll(relPath, "\\", "/"), "/"), "/") {
		if s != "" && s != "." {
			segs = append(segs, url.PathEscape(s))
		}
	}
	u := w.BaseURL
	if len(segs) > 0 {
		u += "/" + strings.Join(segs, "/")
	}
	if trailingSlash && !strings.HasSuffix(u, "/") {
		u += "/"
	}
	return u
}

func (w *WebDAVTransport) doWithRetry(ctx context.Context, method, targetURL string, body []byte, headers map[string]string) (*http.Response, error) {
	backoffs := []time.Duration{0, 600 * time.Millisecond, 1800 * time.Millisecond}
	var lastErr error
	for attempt, wait := range backoffs {
		if wait > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		var bodyReader io.Reader
		if body != nil {
			bodyReader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
		if err != nil {
			return nil, err
		}
		if w.Username != "" || w.Password != "" {
			req.SetBasicAuth(w.Username, w.Password)
		}
		req.Header.Set("User-Agent", "Plainote/0.5")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := w.Client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			_ = resp.Body.Close()
			lastErr = ErrRateLimited
			if attempt == len(backoffs)-1 {
				return nil, ErrRateLimited
			}
			continue
		}
		return resp, nil
	}
	return nil, lastErr
}

func (w *WebDAVTransport) TestConnection(ctx context.Context) error {
	// Test root or base URL with PROPFIND Depth: 0
	target := w.BaseURL + "/"
	resp, err := w.doWithRetry(ctx, "PROPFIND", target, nil, map[string]string{"Depth": "0"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	// Fallback: try OPTIONS on BaseURL
	resp2, err := w.doWithRetry(ctx, http.MethodOptions, target, nil, nil)
	if err != nil {
		return fmt.Errorf("WebDAV 连接失败: HTTP %d", resp.StatusCode)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode == http.StatusUnauthorized || resp2.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	if resp2.StatusCode >= 200 && resp2.StatusCode < 300 {
		return nil
	}
	return fmt.Errorf("WebDAV 连接失败: HTTP %d", resp.StatusCode)
}

func (w *WebDAVTransport) Stat(ctx context.Context, relPath string) (*RemoteInfo, error) {
	u := w.buildURL(relPath, false)
	resp, err := w.doWithRetry(ctx, "PROPFIND", u, nil, map[string]string{"Depth": "0"})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("PROPFIND %s: HTTP %d", relPath, resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	infos := parseMultistatus(body)
	if len(infos) == 0 {
		return &RemoteInfo{Path: relPath, Name: path.Base(relPath)}, nil
	}
	info := infos[0]
	info.Path = relPath
	if info.Name == "" {
		info.Name = path.Base(relPath)
	}
	return &info, nil
}

func (w *WebDAVTransport) Get(ctx context.Context, relPath string) ([]byte, string, error) {
	u := w.buildURL(relPath, false)
	resp, err := w.doWithRetry(ctx, http.MethodGet, u, nil, nil)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", ErrNotFound
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, "", ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("GET %s: HTTP %d", relPath, resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	return data, cleanETag(resp.Header.Get("ETag")), nil
}

func (w *WebDAVTransport) Put(ctx context.Context, relPath string, data []byte, ifMatchETag string) (string, error) {
	u := w.buildURL(relPath, false)
	headers := map[string]string{
		"Content-Type": "application/octet-stream",
	}
	if strings.HasSuffix(relPath, ".md") {
		headers["Content-Type"] = "text/markdown; charset=utf-8"
	} else if strings.HasSuffix(relPath, ".json") {
		headers["Content-Type"] = "application/json; charset=utf-8"
	}
	if ifMatchETag != "" && w.Caps.SupportsIfMatch {
		headers["If-Match"] = `"` + cleanETag(ifMatchETag) + `"`
	}
	resp, err := w.doWithRetry(ctx, http.MethodPut, u, data, headers)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPreconditionFailed {
		return "", ErrPreconditionFailed
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return "", fmt.Errorf("PUT %s: HTTP %d %s", relPath, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return cleanETag(resp.Header.Get("ETag")), nil
}

func (w *WebDAVTransport) Delete(ctx context.Context, relPath string) error {
	u := w.buildURL(relPath, false)
	resp, err := w.doWithRetry(ctx, http.MethodDelete, u, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("DELETE %s: HTTP %d", relPath, resp.StatusCode)
	}
	return nil
}

func (w *WebDAVTransport) MkdirAll(ctx context.Context, relDir string) error {
	// Ensure RemotePath segments first, then relDir segments
	var allSegs []string
	for _, s := range strings.Split(w.RemotePath, "/") {
		if s != "" {
			allSegs = append(allSegs, s)
		}
	}
	for _, s := range strings.Split(strings.Trim(strings.ReplaceAll(relDir, "\\", "/"), "/"), "/") {
		if s != "" && s != "." {
			allSegs = append(allSegs, s)
		}
	}
	cur := w.BaseURL
	for _, s := range allSegs {
		cur += "/" + url.PathEscape(s)
		resp, err := w.doWithRetry(ctx, "MKCOL", cur+"/", nil, nil)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusCreated, http.StatusOK, http.StatusNoContent,
			http.StatusMethodNotAllowed, http.StatusMovedPermanently, http.StatusConflict:
			// Created or already exists
		case http.StatusUnauthorized, http.StatusForbidden:
			return ErrUnauthorized
		default:
			if resp.StatusCode >= 400 {
				return fmt.Errorf("MKCOL %s: HTTP %d", s, resp.StatusCode)
			}
		}
	}
	return nil
}

func (w *WebDAVTransport) List(ctx context.Context, relDir string) ([]RemoteInfo, error) {
	u := w.buildURL(relDir, true)
	resp, err := w.doWithRetry(ctx, "PROPFIND", u, nil, map[string]string{"Depth": "1"})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("PROPFIND %s: HTTP %d", relDir, resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	parsed := parseMultistatus(body)
	if len(parsed) == 0 {
		return nil, nil
	}
	// First response in Depth:1 PROPFIND is the directory itself; skip it by matching decoded href suffix
	reqURL, _ := url.Parse(u)
	reqPath := strings.TrimRight(reqURL.Path, "/")
	var out []RemoteInfo
	for i, item := range parsed {
		decHref, err := url.PathUnescape(item.Path)
		if err != nil {
			decHref = item.Path
		}
		cleanHref := strings.TrimRight(decHref, "/")
		if i == 0 && (cleanHref == reqPath || strings.HasSuffix(cleanHref, reqPath)) {
			continue
		}
		name := path.Base(cleanHref)
		if name == "" || name == "." || name == "/" {
			continue
		}
		item.Name = name
		if relDir != "" {
			item.Path = strings.Trim(relDir, "/") + "/" + name
		} else {
			item.Path = name
		}
		out = append(out, item)
	}
	return out, nil
}

func cleanETag(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "W/")
	return strings.Trim(s, `"`)
}

// parseMultistatus parses WebDAV 207 Multi-Status XML regardless of namespace prefix (D:, d:, DAV:, default).
func parseMultistatus(data []byte) []RemoteInfo {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out []RemoteInfo
	var cur *RemoteInfo
	var inTag string

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if name == "response" {
				cur = &RemoteInfo{}
			} else if cur != nil {
				if name == "collection" {
					cur.IsDir = true
				}
				inTag = name
			}
		case xml.CharData:
			if cur == nil || inTag == "" {
				continue
			}
			val := strings.TrimSpace(string(t))
			if val == "" {
				continue
			}
			switch inTag {
			case "href":
				cur.Path += val
			case "getetag":
				cur.ETag = cleanETag(val)
			case "getcontentlength":
				cur.Size, _ = strconv.ParseInt(val, 10, 64)
			case "getlastmodified":
				if tm, err := http.ParseTime(val); err == nil {
					cur.ModTime = tm
				}
			}
		case xml.EndElement:
			name := strings.ToLower(t.Name.Local)
			if name == "response" && cur != nil {
				out = append(out, *cur)
				cur = nil
			}
			if name == inTag {
				inTag = ""
			}
		}
	}
	return out
}
