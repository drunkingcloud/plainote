package core

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// mockWebDAV is a minimal RFC 4918 WebDAV server for integration testing.
type mockWebDAV struct {
	mu    sync.Mutex
	user  string
	pass  string
	dirs  map[string]bool
	files map[string]mockFile
}

type mockFile struct {
	data []byte
	etag string
}

func newMockWebDAV(user, pass string) *httptest.Server {
	m := &mockWebDAV{
		user:  user,
		pass:  pass,
		dirs:  map[string]bool{"/": true, "/dav": true},
		files: map[string]mockFile{},
	}
	return httptest.NewServer(http.HandlerFunc(m.serve))
}

func (m *mockWebDAV) serve(w http.ResponseWriter, r *http.Request) {
	u, p, ok := r.BasicAuth()
	if !ok || u != m.user || p != m.pass {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	clean := "/" + strings.Trim(r.URL.Path, "/")

	m.mu.Lock()
	defer m.mu.Unlock()

	switch r.Method {
	case "OPTIONS":
		w.Header().Set("DAV", "1, 2")
		w.WriteHeader(http.StatusOK)
	case "MKCOL":
		m.dirs[clean] = true
		w.WriteHeader(http.StatusCreated)
	case "PROPFIND":
		if _, isDir := m.dirs[clean]; !isDir {
			if f, isFile := m.files[clean]; isFile {
				w.WriteHeader(http.StatusMultiStatus)
				fmt.Fprintf(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:getetag>"%s"</d:getetag><d:getcontentlength>%d</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`, r.URL.Path, f.etag, len(f.data))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><D:multistatus xmlns:D="DAV:">`)
		fmt.Fprintf(&b, `<D:response><D:href>%s</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop></D:propstat></D:response>`, r.URL.Path)
		if r.Header.Get("Depth") == "1" {
			prefix := clean + "/"
			if clean == "/" {
				prefix = "/"
			}
			for fp, f := range m.files {
				if strings.HasPrefix(fp, prefix) && !strings.Contains(strings.TrimPrefix(fp, prefix), "/") {
					fmt.Fprintf(&b, `<D:response><D:href>%s</D:href><D:propstat><D:prop><D:getetag>"%s"</D:getetag><D:getcontentlength>%d</D:getcontentlength></D:prop></D:propstat></D:response>`, fp, f.etag, len(f.data))
				}
			}
		}
		b.WriteString(`</D:multistatus>`)
		_, _ = w.Write([]byte(b.String()))
	case http.MethodGet:
		f, exists := m.files[clean]
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"`+f.etag+`"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(f.data)
	case http.MethodPut:
		if im := cleanETag(r.Header.Get("If-Match")); im != "" {
			if cur, exists := m.files[clean]; exists && cur.etag != im {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		body, _ := io.ReadAll(r.Body)
		etag := SHA256Hex(body)[:16]
		m.files[clean] = mockFile{data: body, etag: etag}
		w.Header().Set("ETag", `"`+etag+`"`)
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		delete(m.files, clean)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func TestWebDAVEndToEndThreeWaySyncAndGuards(t *testing.T) {
	srv := newMockWebDAV("alice", "secret123")
	defer srv.Close()

	ctx := context.Background()
	root := t.TempDir()
	remotePath := "/Plainote/我的想法"

	// Device A creates a vault and writes 2 notes
	dirA := filepath.Join(root, "devA")
	_ = os.MkdirAll(dirA, 0755)
	vA, err := OpenOrInitVault(dirA, "win-aaaa")
	if err != nil {
		t.Fatal(err)
	}
	m1, _ := vA.AppendMessage("2026-12-29", "第一条笔记 #工作", "", 1700000001000)
	_, _ = vA.AppendMessage("2026-12-29", "第二条笔记 #生活", "", 1700000002000)

	trA, err := NewWebDAVTransport(srv.URL+"/dav", remotePath, "alice", "secret123")
	if err != nil {
		t.Fatal(err)
	}
	if err := trA.TestConnection(ctx); err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}

	engA := NewSyncEngine(vA, trA)
	prev, err := engA.Preview(ctx)
	if err != nil || !prev.RemoteEmpty || prev.ToUpload != 1 {
		t.Fatalf("unexpected initial preview: %+v err=%v", prev, err)
	}

	snapDir := filepath.Join(root, "snaps")
	resA, err := engA.Sync(ctx, SyncOptions{Mode: "merge", SnapshotDir: snapDir})
	if err != nil || resA.UploadedDays != 1 || resA.SnapshotPath == "" {
		t.Fatalf("initial push failed: %+v err=%v", resA, err)
	}

	// Second sync immediately should be a fast NoOp
	resNoOp, err := engA.Sync(ctx, SyncOptions{Mode: "merge"})
	if err != nil || !resNoOp.NoOp {
		t.Fatalf("expected NoOp on second sync, got %+v err=%v", resNoOp, err)
	}

	// Device B starts with same vaultId (e.g. cloned/linked to same remote) and pulls
	dirB := filepath.Join(root, "devB")
	_ = os.MkdirAll(filepath.Join(dirB, MetaDirName), 0755)
	metaBytes, _ := os.ReadFile(filepath.Join(dirA, MetaDirName, "vault.json"))
	_ = os.WriteFile(filepath.Join(dirB, MetaDirName, "vault.json"), metaBytes, 0644)
	vB, _ := OpenOrInitVault(dirB, "and-bbbb")
	trB, _ := NewWebDAVTransport(srv.URL+"/dav", remotePath, "alice", "secret123")
	engB := NewSyncEngine(vB, trB)

	resB, err := engB.Sync(ctx, SyncOptions{Mode: "merge"})
	if err != nil || resB.Added != 2 {
		t.Fatalf("Device B pull failed: %+v err=%v", resB, err)
	}

	// One-sided edit on Device B -> sync -> Device A syncs -> should fast-forward (Updated=1, Conflicts=0)
	_ = vB.MutateMessage(m1.ID, func(m *Message) error {
		m.Text = "第一条笔记（手机改过） #工作"
		return nil
	})
	if _, err := engB.Sync(ctx, SyncOptions{Mode: "merge"}); err != nil {
		t.Fatal(err)
	}
	resA2, err := engA.Sync(ctx, SyncOptions{Mode: "merge"})
	if err != nil || resA2.Updated != 1 || resA2.Conflicts != 0 {
		t.Fatalf("expected 3-way fast-forward on A, got %+v err=%v", resA2, err)
	}

	// True conflict: both A and B edit m1 differently
	_ = vA.MutateMessage(m1.ID, func(m *Message) error {
		m.Text = "电脑改的版本"
		return nil
	})
	_ = vB.MutateMessage(m1.ID, func(m *Message) error {
		m.Text = "手机改的版本"
		return nil
	})
	if _, err := engB.Sync(ctx, SyncOptions{Mode: "merge"}); err != nil {
		t.Fatal(err)
	}
	resAConflict, err := engA.Sync(ctx, SyncOptions{Mode: "merge"})
	if err != nil || resAConflict.Conflicts != 1 {
		t.Fatalf("expected 1 conflict on A, got %+v err=%v", resAConflict, err)
	}
	// Verify local A preserved its own version and wrote conflicts/
	if entries, _ := os.ReadDir(filepath.Join(dirA, "conflicts")); len(entries) != 1 {
		t.Fatalf("expected 1 conflict file in conflicts/, got %d", len(entries))
	}

	// Device C with a DIFFERENT vaultId should be blocked by vaultId guard
	dirC := filepath.Join(root, "devC")
	_ = os.MkdirAll(dirC, 0755)
	vC, _ := OpenOrInitVault(dirC, "win-cccc")
	trC, _ := NewWebDAVTransport(srv.URL+"/dav", remotePath, "alice", "secret123")
	engC := NewSyncEngine(vC, trC)
	if _, err := engC.Sync(ctx, SyncOptions{Mode: "merge"}); err == nil {
		t.Fatalf("expected vaultId mismatch error for unrelated vault C")
	}

	// Tombstone propagation: A trashes & purges an old note -> syncs -> B syncs -> removed on B
	oldMsg, _ := vA.AppendMessage("2026-10-01", "过期笔记 #trash(2026-10-01)", "", 1690000000000)
	if _, err := engA.Sync(ctx, SyncOptions{Mode: "merge"}); err != nil {
		t.Fatal(err)
	}
	if _, err := engB.Sync(ctx, SyncOptions{Mode: "merge"}); err != nil {
		t.Fatal(err)
	}
	vA.PurgeExpiredTrash(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	if _, err := engA.Sync(ctx, SyncOptions{Mode: "merge"}); err != nil {
		t.Fatal(err)
	}
	resBTomb, err := engB.Sync(ctx, SyncOptions{Mode: "merge"})
	if err != nil || resBTomb.Deleted != 1 {
		t.Fatalf("expected tombstone deletion on B, got %+v err=%v", resBTomb, err)
	}
	for _, m := range vB.AllMessages() {
		if m.ID == oldMsg.ID {
			t.Fatalf("purged message %s resurrected on B!", oldMsg.ID)
		}
	}
}
