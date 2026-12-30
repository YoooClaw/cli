package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/relay"
)

func migrationRequest(s *server, modify func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/data/migrate-context", strings.NewReader("{}"))
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Authorization", "Bearer owner")
	r.Header.Set("Content-Type", "application/json")
	if modify != nil {
		modify(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestRecordMigrationDaemon(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	file := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	s.credentialSet = creds.CredentialSet{Entries: []creds.ApiKeyEntry{{Label: "default", Key: "test", Source: "file"}}, Location: file}
	meta := data.Metadata{Name: "old.txt", Source: data.RecordSource, IdempotencyKey: "one"}
	result, err := s.dataStore().Put(strings.NewReader("history"), meta, "default")
	if err != nil {
		t.Fatal(err)
	}
	initCache := func() {
		t.Helper()
		s.recordCache = new(data.RecordCache)
		if err := s.dataStore().InitWithRecordCache(s.recordCache); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, want string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if want == "" && os.IsNotExist(err) {
			return
		}
		if err != nil || string(b) != want {
			t.Fatalf("%s: %q %v", name, b, err)
		}
	}
	run := func(want int) {
		t.Helper()
		w := migrationRequest(s, nil)
		var got struct {
			Status                        string
			Moved, Copied, Failed, Queued int
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Status != "completed" || got.Moved+got.Copied != want || got.Failed+got.Queued != 0 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	readOld := func() {
		t.Helper()
		got := recordData(t, recordCall(t, s, "default", "data.get", map[string]string{"id": result.Data.ID}, true))
		if got["id"] != result.Data.ID || got["blobPath"] != nil {
			t.Fatal(got)
		}
	}
	initCache()
	readOld()
	check("old.txt", "")
	run(1)
	initCache()
	check("old.txt", "history")
	readOld()
	meta.Name, meta.IdempotencyKey = "late.txt", "late"
	if _, err = s.dataStore().Put(strings.NewReader("another"), meta, "default"); err != nil {
		t.Fatal(err)
	}
	page := recordData(t, recordCall(t, s, "default", "data.list", map[string]any{"source": data.RecordSource}, true))
	if len(page["items"].([]any)) != 2 {
		t.Fatal(page)
	}
	initCache()
	check("late.txt", "")
	run(1)
	check("late.txt", "another")
	run(0)
	readOld()
}

func TestRecordMigrationGuards(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:1234" },
		func(r *http.Request) { r.Header.Set(relay.InternalHTTPHeader, "1") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer key-a") },
		func(r *http.Request) { r.Header.Set("Origin", "https://example.org") },
	} {
		w := migrationRequest(s, change)
		if w.Code != 403 && w.Code != 401 && w.Code != 404 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	s.recordMigrationActive.Store(true)
	if s.updateIdle(time.Now().Add(time.Hour)) || migrationRequest(s, nil).Code != 409 {
		t.Fatal("concurrent migration or update allowed")
	}
	s.recordMigrationActive.Store(false)
	*s.cfg.Data.ContextRecords = false
	if migrationRequest(s, nil).Code != 409 {
		t.Fatal("disabled workspace accepted")
	}
	*s.cfg.Data.ContextRecords = true
	s.credentialSet.Entries = append(s.credentialSet.Entries, creds.ApiKeyEntry{Label: "b", Key: "key-b"})
	if migrationRequest(s, nil).Code != 409 {
		t.Fatal("multiple accounts accepted")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("workspace created")
	}
}

func TestRecordMigrationWuyingHostDetection(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "opt/wuying-agent-runner/bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	if wuyingRecordHost(root) {
		t.Fatal("empty install directory enabled migration")
	}
	runner := filepath.Join(bin, "wuying-agent-runner")
	if err := os.Symlink("../runner", runner); err != nil {
		t.Fatal(err)
	}
	if wuyingRecordHost(root) {
		t.Fatal("broken runner link enabled migration")
	}
	if err := os.WriteFile(filepath.Join(bin, "../runner"), []byte("runner"), 0755); err != nil {
		t.Fatal(err)
	}
	if !wuyingRecordHost(root) {
		t.Fatal("installed Wuying runner not detected")
	}
	legacy := t.TempDir()
	if err := os.MkdirAll(filepath.Join(legacy, "opt/ac-linux-agent"), 0755); err != nil {
		t.Fatal(err)
	}
	if !wuyingRecordHost(legacy) {
		t.Fatal("legacy Wuying image not detected")
	}
}
