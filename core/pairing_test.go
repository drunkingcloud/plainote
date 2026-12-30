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

func TestPairingCodeEndToEndEncryptedSync(t *testing.T) {
	mock := &mockWebDAV{
		user:  "bob",
		pass:  "dav-secret",
		dirs:  map[string]bool{"/": true, "/dav": true},
		files: map[string]mockFile{},
	}
	webdavSrv := httptest.NewServer(http.HandlerFunc(mock.serve))
	defer webdavSrv.Close()

	root := t.TempDir()
	remotePath := "/Plainote/我的想法"
	secretNote := "电脑端写下的机密想法 #配对测试"

	// Device A (PC): create vault, write note, configure WebDAV + E2EE
	dirA := filepath.Join(root, "pc", "我的想法")
	mgrA, err := NewVaultManager(filepath.Join(root, "dataA"), dirA, "win")
	if err != nil {
		t.Fatal(err)
	}
	vA := mgrA.Current()
	if vA.MessageCount() != 0 {
		t.Fatalf("expected clean 0-note initial vault, got %d", vA.MessageCount())
	}
	_, _ = vA.AppendMessage("2026-12-30", secretNote, "", 1700000010000)
	_ = vA.UpdateConfig(VaultConfig{
		SyncProvider: "webdav",
		WebDAVURL:    webdavSrv.URL + "/dav",
		WebDAVUser:   "bob",
		RemotePath:   remotePath,
		AutoSync:     true,
		SyncDelaySec: 15,
	})
	srvA := NewServer(mgrA, ServerOptions{Platform: "windows", DefaultDir: filepath.Join(root, "pc")})
	defer srvA.Close()
	_ = srvA.Secrets.SetWebDAVPassword(vA.Meta.VaultID, "dav-secret")

	postJSON := func(h http.Handler, path string, payload any) (int, map[string]any) {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	hA := srvA.Handler()
	if code, out := postJSON(hA, "/api/e2ee/enable", map[string]string{"password": "e2ee-master-pass"}); code != 200 {
		t.Fatalf("enable E2EE failed: %+v", out)
	}

	// Export PIN-encrypted pairing code from Device A
	code, pairResp := postJSON(hA, "/api/sync/pair/export", map[string]any{})
	if code != 200 {
		t.Fatalf("pair export failed: %+v", pairResp)
	}
	pairCode := pairResp["code"].(string)
	pairPIN := pairResp["pin"].(string)
	if !strings.HasPrefix(pairCode, "PLAINOTE-PAIR-1:") || len(pairPIN) != 4 {
		t.Fatalf("unexpected pairing format: code=%s pin=%s", pairCode[:20], pairPIN)
	}

	// Device B (fresh Android phone with a completely different random vaultId!)
	phoneParent := filepath.Join(root, "phone")
	dirB := filepath.Join(phoneParent, "我的想法")
	mgrB, err := NewVaultManager(filepath.Join(root, "dataB"), dirB, "and")
	if err != nil {
		t.Fatal(err)
	}
	srvB := NewServer(mgrB, ServerOptions{Platform: "android", DefaultDir: phoneParent})
	defer srvB.Close()
	hB := srvB.Handler()

	// Wrong PIN must be rejected
	if code, _ := postJSON(hB, "/api/sync/pair/import", map[string]string{"code": pairCode, "pin": "9999"}); code == 200 {
		t.Fatalf("expected wrong PIN to fail")
	}

	// Right PIN: adopts Device A's vaultId, migrates secrets, unlocks E2EE, and pulls encrypted note!
	code, impResp := postJSON(hB, "/api/sync/pair/import", map[string]string{"code": pairCode, "pin": pairPIN})
	if code != 200 || impResp["syncWarning"] != nil {
		t.Fatalf("pair import failed: code=%d resp=%+v", code, impResp)
	}

	vB := mgrB.Current()
	if vB.Meta.VaultID != vA.Meta.VaultID {
		t.Fatalf("expected vaultId %s after pairing, got %s", vA.Meta.VaultID, vB.Meta.VaultID)
	}
	found := false
	for _, m := range vB.AllMessages() {
		if strings.Contains(m.Text, secretNote) {
			found = true
		}
	}
	if !found {
		t.Fatalf("Device B did not receive decrypted note via pairing code")
	}

	// Immediate auto-pull should be skipped by 30s cooldown
	_, pullResp := postJSON(hB, "/api/sync/auto-pull", map[string]any{})
	if pullResp["skipped"] != true || pullResp["reason"] != "cooldown" {
		t.Fatalf("expected auto-pull cooldown skip, got %+v", pullResp)
	}
}
