package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/data"
)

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
	stop := s.startRecordMigration()
	defer stop()
	wait := func(name string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("no migrated %s", name)
	}
	wait("old.txt")
	got := recordData(t, recordCall(t, s, "default", "data.get", map[string]string{"id": result.Data.ID}, true))
	if got["id"] != result.Data.ID || got["blobPath"] != nil {
		t.Fatal(got)
	}
	meta.Name, meta.IdempotencyKey = "late.txt", "late"
	if _, err = s.dataStore().Put(strings.NewReader("another"), meta, "default"); err != nil {
		t.Fatal(err)
	}
	wait("late.txt")
	page := recordData(t, recordCall(t, s, "default", "data.list", map[string]any{"source": data.RecordSource}, true))
	if len(page["items"].([]any)) != 2 {
		t.Fatal(page)
	}
}

func TestRecordMigrationDisabled(t *testing.T) {
	s, dir := newWorkspaceServer(t)
	enabled := false
	s.cfg.Data.ContextRecords = &enabled
	if _, err := s.dataStore().Put(strings.NewReader("history"), data.Metadata{Source: data.RecordSource}, "a"); err != nil {
		t.Fatal(err)
	}
	s.wakeRecordMigration = func() {}
	s.migrateRecords(t.Context())
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("disabled workspace created")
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
