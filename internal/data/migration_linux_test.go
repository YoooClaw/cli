package data

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YoooClaw/cli/internal/fsutil"
)

func TestRecordMigrationCrossDevice(t *testing.T) {
	legacy, s := migrationStores(t)
	root, err := os.MkdirTemp("/dev/shm", "yc-migrate-")
	if err != nil {
		t.Skip(err)
	}
	defer os.RemoveAll(root)
	if fsutil.RequireSpace(root, 1024) != nil {
		t.Skip("second mount lacks the disk reserve")
	}
	a, _ := os.Stat(s.Dir)
	b, _ := os.Stat(root)
	if migrationFileID(a).Device == migrationFileID(b).Device {
		t.Skip("no second filesystem")
	}
	s.Workspace.Dir = filepath.Join(root, "Context")
	old := put(t, legacy, []byte("across devices"), Metadata{Name: "doc", Source: RecordSource}, "owner").Data
	path, _ := legacy.Path(old)
	if r := runMigration(t, s); r.Failed != 0 || r.Copied != 1 {
		t.Fatal(r)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("old blob retained")
	}
	if v, e := os.ReadFile(filepath.Join(s.Workspace.Dir, "doc")); e != nil || string(v) != "across devices" {
		t.Fatal(e, string(v))
	}
}

func TestRecordMigrationHundredMixed(t *testing.T) {
	legacy, s := migrationStores(t)
	var rows []Object
	for i := range 100 {
		raw := fmt.Sprintf("data-%03d", i)
		if i == 50 {
			raw = strings.Repeat("z", 2048)
		}
		o := put(t, legacy, []byte(raw), Metadata{Source: RecordSource, Name: fmt.Sprintf("file-%03d", i)}, "owner").Data
		rows = append(rows, o)
	}
	missing, _ := legacy.Path(rows[0])
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	s.Config.QuotaBytes = 1024
	m := recordMover{Store: s, upload: NewUploads(s), ctx: context.Background()}
	if _, err := m.plan(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.Workspace.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	unresolved := rows[25]
	path, _ := legacy.Path(unresolved)
	info, _ := os.Stat(path)
	m.x.Migration.Pending[unresolved.ID] = migrationIntent{Hash: unresolved.SHA256, Name: unresolved.Name, Source: migrationFileID(info), Target: migrationFileID(info), Size: unresolved.SizeBytes, Move: true}
	if err := os.WriteFile(filepath.Join(s.Workspace.Dir, unresolved.Name), []byte("web"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.persist(); err != nil {
		t.Fatal(err)
	}
	r := runMigration(t, s)
	if r.Moved != 97 || r.Failed != 3 || r.Reasons["missing"] != 1 || r.Reasons["insufficient_space"] != 1 || r.Reasons["unconfirmed_publication"] != 1 {
		t.Fatal(r)
	}
	if r = runMigration(t, s); r.Moved+r.Copied+r.Recovered != 0 || r.Failed != 3 {
		t.Fatal("restart replayed batch", r)
	}
	if _, err := os.Stat(filepath.Join(s.Workspace.Dir, rows[99].Name)); err != nil {
		t.Fatal(err)
	}
}
