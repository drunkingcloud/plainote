package core

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestE2EECryptoAndAADTamperDetection(t *testing.T) {
	meta, dek, err := NewE2EEMeta("my-secret-pass", 2000)
	if err != nil {
		t.Fatal(err)
	}
	// Wrong password fails
	if _, err := UnwrapDEK(meta, "wrong-pass"); err == nil {
		t.Fatalf("expected error on wrong password")
	}
	// Right password recovers identical DEK
	dek2, err := UnwrapDEK(meta, "my-secret-pass")
	if err != nil || !bytes.Equal(dek, dek2) {
		t.Fatalf("DEK unwrap mismatch")
	}

	// Encrypt & decrypt with path AAD
	plain := []byte("机密日记内容：只有我自己能看 #私密")
	ct, err := EncryptBlob(dek, plain, "2026-12-29.md")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("机密日记")) {
		t.Fatalf("ciphertext leaked plaintext!")
	}
	dec, err := DecryptBlob(dek, ct, "2026-12-29.md")
	if err != nil || !bytes.Equal(dec, plain) {
		t.Fatalf("decrypt failed: %v", err)
	}
	// File-swap attack (wrong AAD) must fail
	if _, err := DecryptBlob(dek, ct, "2026-12-28.md"); err == nil {
		t.Fatalf("expected AAD mismatch failure on swapped filename")
	}
	// Bit-flip tamper must fail
	tampered := append([]byte{}, ct...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := DecryptBlob(dek, tampered, "2026-12-29.md"); err == nil {
		t.Fatalf("expected GCM auth failure on tampered ciphertext")
	}

	// RewrapDEK changes master password while keeping identical DEK & KeyID
	meta2, dek3, err := RewrapDEK(meta, "my-secret-pass", "new-strong-pass")
	if err != nil {
		t.Fatal(err)
	}
	if meta2.KeyID != meta.KeyID || !bytes.Equal(dek3, dek) {
		t.Fatalf("RewrapDEK altered DEK or KeyID")
	}
	if _, err := UnwrapDEK(meta2, "my-secret-pass"); err == nil {
		t.Fatalf("old password should no longer work after RewrapDEK")
	}
	if dek4, err := UnwrapDEK(meta2, "new-strong-pass"); err != nil || !bytes.Equal(dek4, dek) {
		t.Fatalf("new password failed to unwrap DEK")
	}
}

func TestE2EEWebDAVFullLifecycle(t *testing.T) {
	// Capture raw mockWebDAV storage so we can prove zero plaintext exists on the cloud server
	mock := &mockWebDAV{
		user:  "alice",
		pass:  "davpass",
		dirs:  map[string]bool{"/": true, "/dav": true},
		files: map[string]mockFile{},
	}
	webdavSrv := httptest.NewServer(http.HandlerFunc(mock.serve))
	defer webdavSrv.Close()

	root := t.TempDir()
	remotePath := "/Plainote/私密库"
	secretText := "这是绝密日记内容XYZ98765 #机密"

	// Setup Device A
	dirA := filepath.Join(root, "devA")
	mgrA, err := NewVaultManager(filepath.Join(root, "dataA"), dirA, "win")
	if err != nil {
		t.Fatal(err)
	}
	vA := mgrA.Current()
	_, _ = vA.AppendMessage("2026-12-29", secretText, "", 1700000005000)
	_ = vA.UpdateConfig(VaultConfig{
		SyncProvider: "webdav",
		WebDAVURL:    webdavSrv.URL + "/dav",
		WebDAVUser:   "alice",
		RemotePath:   remotePath,
	})
	srvA := NewServer(mgrA, ServerOptions{Platform: "windows"})
	defer srvA.Close()
	_ = srvA.Secrets.SetWebDAVPassword(vA.Meta.VaultID, "davpass")

	postJSON := func(h http.Handler, path string, payload any) (int, map[string]any) {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	getJSON := func(h http.Handler, path string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	hA := srvA.Handler()

	// 1. Enable E2EE on Device A
	code, resp := postJSON(hA, "/api/e2ee/enable", map[string]string{"password": "master-password-1"})
	if code != 200 {
		t.Fatalf("enable E2EE failed (%d): %+v", code, resp)
	}
	keyID := resp["keyId"].(string)

	// Prove ZERO plaintext leaked to cloud WebDAV server!
	mock.mu.Lock()
	foundEncDay := false
	foundE2EEMeta := false
	for fp, f := range mock.files {
		if strings.Contains(string(f.data), secretText) || strings.Contains(string(f.data), "绝密日记") {
			mock.mu.Unlock()
			t.Fatalf("PLAINTEXT LEAKED ON CLOUD AT %s!", fp)
		}
		if strings.HasSuffix(fp, "2026-12-29.md.enc") {
			foundEncDay = true
		}
		if strings.HasSuffix(fp, ".plainote/e2ee.json") {
			foundE2EEMeta = true
		}
	}
	mock.mu.Unlock()
	if !foundEncDay || !foundE2EEMeta {
		t.Fatalf("expected encrypted day + e2ee.json on remote, got encDay=%v meta=%v", foundEncDay, foundE2EEMeta)
	}

	// 2. Setup Device B with same vaultId (without E2EE password yet)
	dirB := filepath.Join(root, "devB")
	_ = os.MkdirAll(filepath.Join(dirB, MetaDirName), 0755)
	metaBytes, _ := os.ReadFile(filepath.Join(dirA, MetaDirName, "vault.json"))
	_ = os.WriteFile(filepath.Join(dirB, MetaDirName, "vault.json"), metaBytes, 0644)
	mgrB, err := NewVaultManager(filepath.Join(root, "dataB"), dirB, "and")
	if err != nil {
		t.Fatal(err)
	}
	vB := mgrB.Current()
	_ = vB.UpdateConfig(VaultConfig{
		SyncProvider: "webdav",
		WebDAVURL:    webdavSrv.URL + "/dav",
		WebDAVUser:   "alice",
		RemotePath:   remotePath,
	})
	srvB := NewServer(mgrB, ServerOptions{Platform: "android"})
	defer srvB.Close()
	_ = srvB.Secrets.SetWebDAVPassword(vB.Meta.VaultID, "davpass")
	hB := srvB.Handler()

	// Device B status must be "locked" with matching keyId
	_, stB := getJSON(hB, "/api/e2ee/status")
	if stB["state"] != "locked" || stB["keyId"] != keyID {
		t.Fatalf("expected locked state with keyId %s, got %+v", keyID, stB)
	}
	// Device B sync must be BLOCKED while locked
	if code, _ := postJSON(hB, "/api/sync/run", map[string]string{"mode": "merge"}); code == 200 {
		t.Fatalf("expected sync to be blocked while E2EE is locked")
	}

	// Device B unlocks with wrong password -> rejected
	if code, _ := postJSON(hB, "/api/e2ee/unlock", map[string]string{"password": "wrong"}); code == 200 {
		t.Fatalf("expected unlock failure on wrong password")
	}
	// Device B unlocks with right password -> succeeds and syncs plaintext locally
	if code, out := postJSON(hB, "/api/e2ee/unlock", map[string]string{"password": "master-password-1"}); code != 200 {
		t.Fatalf("unlock failed: %+v", out)
	}
	if code, out := postJSON(hB, "/api/sync/run", map[string]string{"mode": "merge"}); code != 200 {
		t.Fatalf("encrypted sync on B failed: %+v", out)
	}
	foundSecretOnB := false
	for _, m := range vB.AllMessages() {
		if strings.Contains(m.Text, secretText) {
			foundSecretOnB = true
		}
	}
	if !foundSecretOnB {
		t.Fatalf("Device B did not receive decrypted note from A")
	}

	// 3. Change Master Password on Device A -> KeyID stays identical
	code, chg := postJSON(hA, "/api/e2ee/change-password", map[string]string{
		"oldPassword": "master-password-1",
		"newPassword": "master-password-2",
	})
	if code != 200 || chg["keyId"] != keyID {
		t.Fatalf("change password failed: %+v", chg)
	}

	// 4. Disable E2EE on Device A -> remote returns to plaintext and e2ee.json is deleted
	code, dis := postJSON(hA, "/api/e2ee/disable", map[string]string{"password": "master-password-2"})
	if code != 200 {
		t.Fatalf("disable E2EE failed: %+v", dis)
	}
	_, stA := getJSON(hA, "/api/e2ee/status")
	if stA["state"] != "disabled" {
		t.Fatalf("expected disabled after e2ee/disable, got %+v", stA)
	}
}
