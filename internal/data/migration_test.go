//go:build linux || darwin

package data

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func migrationStores(t *testing.T) (*Store, *Store) {
	t.Helper()
	s := workspaceStore(t)
	s.Workspace.Identity = "owner-scope"
	return New(s.Dir, s.Config), s
}

func runMigration(t *testing.T, s *Store) MigrationResult {
	t.Helper()
	r, err := s.MigrateRecords(context.Background(), RecordMigration{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRecordMigrationMoveAndReplay(t *testing.T) {
	legacy, s := migrationStores(t)
	when := time.Date(2025, 5, 20, 12, 14, 16, 0, time.Local)
	meta := Metadata{Source: RecordSource, CapturedAt: &when, Title: "title", IdempotencyKey: "message", Meta: json.RawMessage(`{"kind":"text","batchId":"old"}`)}
	body := strings.Repeat("字", 1100) + "find-me"
	old := put(t, legacy, []byte(body), meta, "owner").Data
	path, err := legacy.Path(old)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	if r := put(t, s, []byte(body), meta, "owner"); r.Data.ID != old.ID || !r.Deduped {
		t.Fatal("duplicate before move", r)
	}
	first, err := s.Content(old.ID, "owner", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(s.Workspace.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	web := filepath.Join(s.Workspace.Dir, "2025-05-20-121416.md")
	if err = os.WriteFile(web, []byte("web"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := runMigration(t, s); r.Moved != 1 || r.Failed != 0 {
		t.Fatalf("%+v", r)
	}
	dest := filepath.Join(s.Workspace.Dir, "2025-05-20-121416 (1).md")
	after, err := os.Stat(dest)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("expected same inode", err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("source retained")
	}
	if b, _ := os.ReadFile(web); string(b) != "web" {
		t.Fatal("overwrote web")
	}
	page, err := s.List(Filter{Source: RecordSource, RecordQuery: "find-me"})
	if err != nil || len(page.Items) != 1 || page.Items[0].Title != "title" || !page.Items[0].CreatedAt.Equal(old.CreatedAt) {
		t.Fatal(page, err)
	}
	target := page.Items[0]
	got, err := s.Show(old.ID, "owner")
	if err != nil || got.ID != old.ID || got.SHA256 != old.SHA256 {
		t.Fatal(got, err)
	}
	next, err := s.Content(old.ID, "owner", first.NextOffset, ChunkBytes)
	rest, _ := base64.StdEncoding.DecodeString(next.ContentBase64)
	if err != nil || string(rest) != body[10:] || next.ID != old.ID {
		t.Fatal("range", err)
	}
	if _, err = s.Content(old.ID, "other", 0, 1); err == nil {
		t.Fatal("cross scope")
	}
	if r := put(t, s, []byte(body), meta, "owner"); !r.Deduped || r.Data.ID != target.ID {
		t.Fatal("duplicate after move")
	}
	if err = os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(dest, []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Show(old.ID, "owner"); err == nil {
		t.Fatal("old ID points at replacement")
	}
	if current, e := s.Show(target.ID, "owner"); e != nil || current.Title != "" {
		t.Fatal("stale metadata", current, e)
	}
	if _, err = s.Put(strings.NewReader(body), meta, "owner"); err == nil {
		t.Fatal("retried deleted record")
	}
	os.Remove(dest)
	file := filepath.Join(s.Dir, "index.json")
	a, _ := os.Stat(file)
	r := runMigration(t, s)
	b, _ := os.Stat(file)
	if !os.SameFile(a, b) || r.Moved+r.Copied != 0 {
		t.Fatal("rerun rewrote completed index", r)
	}
	if _, err = os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("resurrected")
	}
}

func TestRecordMigrationSharedAndIndependentFailures(t *testing.T) {
	legacy, s := migrationStores(t)
	store := func(name, body string) Object {
		return put(t, legacy, []byte(body), Metadata{Name: name, Source: RecordSource}, "owner").Data
	}
	missing := store("missing", "missing")
	store("a.pdf", "duplicate")
	private := put(t, legacy, []byte("shared"), Metadata{}, "another").Data
	store("shared", "shared")
	store("a.pdf", "duplicate")
	store("too-large", strings.Repeat("x", 200))
	store("last", "small")
	other := put(t, legacy, []byte("other"), Metadata{Source: RecordSource}, "another").Data
	imported := put(t, legacy, []byte("oss"), Metadata{Source: RecordSource, IdempotencyKey: "oss-import:task"}, "owner").Data
	path, _ := legacy.Path(missing)
	os.Remove(path)
	s.Config.QuotaBytes = 100
	r := runMigration(t, s)
	if r.Moved != 2 || r.Copied != 2 || r.Failed != 2 || r.Reasons["missing"] != 1 || r.Reasons["insufficient_space"] != 1 {
		t.Fatalf("%+v", r)
	}
	x, err := legacy.read()
	if err != nil || x.Migration.Status != "completed_with_errors" || len(x.Migration.Pending) != 0 {
		t.Fatal(x.Migration, err)
	}
	for _, o := range []Object{private, other, imported} {
		if _, err = legacy.Content(o.ID, o.ClientLabel, 0, 1); err != nil {
			t.Fatal(err)
		}
	}
	for n, want := range map[string]string{"a.pdf": "duplicate", "a (1).pdf": "duplicate", "last": "small", "shared": "shared"} {
		if b, e := os.ReadFile(filepath.Join(s.Workspace.Dir, n)); e != nil || string(b) != want {
			t.Fatal(n, e)
		}
	}
	if err = os.WriteFile(filepath.Join(s.Workspace.Dir, "shared"), []byte("edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if v, _ := legacy.Content(private.ID, "another", 0, 6); v.ContentBase64 != base64.StdEncoding.EncodeToString([]byte("shared")) {
		t.Fatal("shared inode")
	}
	if r := runMigration(t, s); r.Copied+r.Moved != 0 || r.Failed != 2 {
		t.Fatal("unexpected retry result", r)
	}
	s.Config.QuotaBytes = 1000
	if r := runMigration(t, s); r.Moved != 1 || r.Failed != 1 {
		t.Fatal(r)
	}
}

func TestRecordMigrationRetriesOldWorkerFailure(t *testing.T) {
	legacy, s := migrationStores(t)
	o := put(t, legacy, []byte("restored"), Metadata{Name: "old.txt", Source: RecordSource}, "owner").Data
	// Simulate the persisted state of an older daemon waiting for its timer.
	x, err := legacy.read()
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]any{
		"Owner": s.Workspace.Identity, "Label": s.Workspace.Label, "Directory": s.Workspace.Dir,
		"Status": "completed_with_errors", "Queue": map[string]bool{}, "Pending": map[string]migrationIntent{},
		"Failed": map[string]any{o.ID: map[string]any{"Reason": "missing", "Attempts": 1, "RetryAt": time.Now().Add(time.Hour)}},
	}
	b, err := json.Marshal(map[string]any{"version": x.Version, "objects": x.Objects, "idempotencyKeys": x.Keys, "contextMigrationV1": state})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy.Dir, "index.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if r := runMigration(t, s); r.Status != "completed" || r.Moved+r.Copied != 1 || r.Failed != 0 {
		t.Fatal(r)
	}
	if v, err := s.Content(o.ID, "owner", 0, 8); err != nil || v.ContentBase64 != base64.StdEncoding.EncodeToString([]byte("restored")) {
		t.Fatal(v, err)
	}
}

func TestRecordMigrationPagination(t *testing.T) {
	legacy, s := migrationStores(t)
	for i := range 6 {
		put(t, legacy, []byte(fmt.Sprintf("body%d", i)), Metadata{Source: RecordSource, Title: "needle", Name: fmt.Sprintf("%d.txt", i)}, "owner")
	}
	x, _ := legacy.read()
	for i := range x.Objects {
		x.Objects[i].CreatedAt = time.Unix(123456789, 0)
	}
	if err := legacy.save(x); err != nil {
		t.Fatal(err)
	}
	f := Filter{Source: RecordSource, Scope: "owner", RecordQuery: "needle", Limit: 2}
	seen := map[string]bool{}
	for page := 0; page < 3; page++ {
		p, err := s.List(f)
		if err != nil || len(p.Items) != 2 {
			t.Fatal(page, p, err)
		}
		for _, o := range p.Items {
			seen[o.SHA256] = true
		}
		f.Cursor = p.NextCursor
		if page == 0 {
			runMigration(t, s)
		}
	}
	if len(seen) != 6 || f.Cursor != "" {
		t.Fatal(seen, f)
	}
}

func TestRecordMigrationLateUpload(t *testing.T) {
	legacy, s := migrationStores(t)
	u := NewUploads(legacy)
	req := uploadRequest([]byte("ok"), "late")
	req.Source = RecordSource
	st, err := u.Begin(req, "owner", s.Workspace.Identity)
	if err != nil {
		t.Fatal(err)
	}
	runMigration(t, s)
	if _, err = os.Stat(s.Workspace.Dir); !os.IsNotExist(err) {
		t.Fatal("empty pass created directory")
	}
	u = NewUploads(s)
	if _, err = u.Chunk(st.UploadID, "owner", s.Workspace.Identity, 0, []byte("ok")); err != nil {
		t.Fatal(err)
	}
	done, err := u.Commit(st.UploadID, "owner", s.Workspace.Identity)
	if err != nil {
		t.Fatal(err)
	}
	if r := runMigration(t, s); r.Moved != 1 {
		t.Fatal(r)
	}
	got, err := s.Resolve("late", "owner")
	if err != nil || got == nil || got.ID == done.ObjectID || got.SHA256 != req.SHA256 {
		t.Fatal(got, err)
	}
	if _, err = s.Content(done.ObjectID, "owner", 0, 1); err != nil {
		t.Fatal(err)
	}
	if again, e := u.Commit(st.UploadID, "owner", s.Workspace.Identity); e != nil || again.ObjectID != done.ObjectID {
		t.Fatal(again, e)
	}
}

func TestRecordMigrationMalformedIndex(t *testing.T) {
	legacy, s := migrationStores(t)
	bad := put(t, legacy, []byte("bad"), Metadata{Source: RecordSource}, "owner").Data
	good := put(t, legacy, []byte("good"), Metadata{Source: RecordSource}, "owner").Data
	x, _ := legacy.read()
	x.Objects[0].BlobPath = "../../escape"
	if err := legacy.save(x); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Init(); err != nil {
		t.Fatal(err)
	}
	if r := runMigration(t, s); r.Moved != 1 || r.Failed != 1 {
		t.Fatal(r)
	}
	if legacy.Check() == nil {
		t.Fatal("diagnostic lost")
	}
	if _, err := legacy.Path(bad); err != nil {
		t.Fatal("lost untrusted blob", err)
	}
	if _, err := s.Show(good.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Show(bad.ID, "owner"); err == nil {
		t.Fatal("read invalid record")
	}
}

func TestRecordMigrationInterruptedPublications(t *testing.T) {
	legacy, s := migrationStores(t)
	var rows []Object
	for i := range 5 {
		name := fmt.Sprintf("%d.txt", i)
		rows = append(rows, put(t, legacy, []byte(name), Metadata{Name: name, Source: RecordSource}, "owner").Data)
	}
	m := recordMover{Store: s, upload: NewUploads(s), ctx: context.Background()}
	if _, err := m.plan(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.Workspace.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash at multiple points, with two unrelated files at
	// reserved names, an unacknowledged move, and a copy awaiting cleanup.
	st := m.x.Migration
	w, _ := s.workspaceIndex()
	w.Legacy = map[string]legacyRecord{}
	for i, o := range rows[:4] {
		path, _ := legacy.Path(o)
		info, _ := os.Stat(path)
		dst := filepath.Join(s.Workspace.Dir, o.Name)
		p := migrationIntent{Name: o.Name, Hash: o.SHA256, Size: o.SizeBytes, Source: migrationFileID(info), Target: migrationFileID(info), Move: true}
		switch i {
		case 0, 1:
			if err := os.WriteFile(dst, []byte("unrelated"), 0600); err != nil {
				t.Fatal(err)
			}
		case 2:
			if err := os.Chtimes(path, o.CreatedAt, o.CreatedAt); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path, dst); err != nil {
				t.Fatal(err)
			}
		case 3:
			if err := os.WriteFile(dst, []byte(o.Name), 0600); err != nil {
				t.Fatal(err)
			}
			target, _ := os.Stat(dst)
			p.Target = migrationFileID(target)
			p.Move = false
			w.Legacy[o.ID] = legacyRecord{s.Workspace.Identity, workspaceID(o.Name), o.SHA256, p.Target, target.ModTime()}
			cur := o
			cur.ID, cur.BlobPath, cur.CreatedAt = workspaceID(o.Name), "", target.ModTime()
			w.Files[cur.ID] = cur
			delete(st.Queue, o.ID)
			m.x.Objects = append(m.x.Objects[:3], m.x.Objects[4:]...)
		}
		st.Pending[o.ID] = p
	}
	if err := m.persist(); err != nil {
		t.Fatal(err)
	}
	if err := s.saveRecords(w); err != nil {
		t.Fatal(err)
	}
	cache := new(RecordCache)
	if err := legacy.InitWithRecordCache(cache); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Path(rows[3]); err != nil {
		t.Fatal("startup GC deleted pending source")
	}
	if _, err := s.Content(rows[2].ID, "owner", 0, 1); err != nil {
		t.Fatal("unreadable before recovery", err)
	}
	r := runMigration(t, s)
	if r.Recovered != 2 || r.Moved != 1 || r.Failed != 2 {
		t.Fatal(r)
	}
	x, _ := legacy.read()
	if len(x.Migration.Pending) != 2 || len(x.Objects) != 2 || len(x.Migration.Queue) != 0 {
		t.Fatal(x.Migration)
	}
	if _, err := legacy.Path(rows[3]); err == nil {
		t.Fatal("pending source not reclaimed")
	}
	for _, o := range rows[:2] {
		b, _ := os.ReadFile(filepath.Join(s.Workspace.Dir, o.Name))
		if string(b) != "unrelated" {
			t.Fatal("overwritten")
		}
		if _, err := legacy.Path(o); err != nil {
			t.Fatal(err)
		}
	}
	if r = runMigration(t, s); r.Moved+r.Copied+r.Recovered != 0 {
		t.Fatal("reprocessed", r)
	}
	put(t, legacy, []byte("new"), Metadata{Name: "new", Source: RecordSource}, "owner")
	if r = runMigration(t, s); r.Moved != 1 || r.Failed != 2 {
		t.Fatal("blocked late addition", r)
	}
}

func TestRecordMigrationOwnershipAndCancellation(t *testing.T) {
	legacy, s := migrationStores(t)
	s.Workspace.Label = "default"
	for i := range 3 {
		put(t, legacy, []byte(fmt.Sprint(i)), Metadata{Source: RecordSource}, "default")
	}
	before := time.Now().Add(-time.Hour)
	r, err := s.MigrateRecords(context.Background(), RecordMigration{})
	if err != nil || r.Reasons["unverified_owner"] != 3 {
		t.Fatal(r, err)
	}
	if _, err = os.Stat(s.Workspace.Dir); !os.IsNotExist(err) {
		t.Fatal("unverified files exposed")
	}
	s.Workspace.Identity = "different"
	if _, err = s.MigrateRecords(context.Background(), RecordMigration{BoundSince: before}); err == nil {
		t.Fatal("changed credentials inherited old batch")
	}
	legacy, s = migrationStores(t)
	for i := range 4 {
		put(t, legacy, []byte(fmt.Sprint(i)), Metadata{Source: RecordSource}, "owner")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err = s.MigrateRecords(ctx, RecordMigration{Current: func() bool {
		files, _ := os.ReadDir(s.Workspace.Dir)
		if len(files) >= 2 {
			cancel()
			return false
		}
		return true
	}})
	if err != context.Canceled {
		t.Fatal(err)
	}
	if err = legacy.Init(); err != nil {
		t.Fatal(err)
	}
	r = runMigration(t, s)
	if r.Moved != 2 || r.Failed != 0 {
		t.Fatal(r)
	}
	cache := new(RecordCache)
	if err = legacy.InitWithRecordCache(cache); err != nil || !cache.MigrationComplete() {
		t.Fatal("completion marker lost", err)
	}
	files, _ := os.ReadDir(s.Workspace.Dir)
	if len(files) != 4 {
		t.Fatal(files)
	}
}

func TestLocalListAndReadAcrossMigration(t *testing.T) {
	legacy, s := migrationStores(t)
	priv := put(t, legacy, []byte("same"), Metadata{Name: "saved.txt", Source: "cli"}, "local").Data
	old := put(t, legacy, []byte("same"), Metadata{Name: "uploaded.txt", Source: RecordSource, Title: "unique upload", Tags: []string{"sample"}}, "owner").Data
	first, err := s.ListLocal(Filter{Limit: 1})
	if err != nil || len(first.Items) != 1 || first.Items[0].ID != old.ID || first.NextCursor == "" {
		t.Fatal(first, err)
	}
	if r := runMigration(t, s); r.Copied != 1 {
		t.Fatal(r)
	}
	second, err := s.ListLocal(Filter{Limit: 1, Cursor: first.NextCursor})
	if err != nil || len(second.Items) != 1 || second.Items[0].ID != priv.ID || second.NextCursor != "" {
		t.Fatal(second, err)
	}
	if _, err := s.ListLocal(Filter{Limit: 1, Source: RecordSource, Cursor: first.NextCursor}); err == nil {
		t.Fatal("cursor accepted across filters")
	}
	app, err := s.List(Filter{})
	if err != nil || len(app.Items) != 1 || app.Items[0].ID != priv.ID {
		t.Fatal("gateway source omitted", app, err)
	}
	combined, err := s.ListLocal(Filter{})
	if err != nil || len(combined.Items) != 2 || combined.Items[0].ID == old.ID || combined.Items[1].ID != priv.ID {
		t.Fatal(combined, err)
	}
	migrated := combined.Items[0]
	if migrated.Title != old.Title || !migrated.CreatedAt.Equal(old.CreatedAt) {
		t.Fatal(migrated)
	}
	for _, id := range []string{old.ID, migrated.ID} {
		obj, err := s.Show(id, "")
		if err != nil {
			t.Fatal(err)
		}
		f, err := s.OpenLocal(obj)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(f)
		f.Close()
		if err != nil || string(body) != "same" || f.Name() != filepath.Join(s.Workspace.Dir, old.Name) {
			t.Fatal(f.Name(), err)
		}
	}
	// A receipt can be durable while the source is still indexed.
	x, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	x.Objects = append(x.Objects, old)
	if err = s.save(x); err != nil {
		t.Fatal(err)
	}
	filtered, err := s.ListLocal(Filter{Tags: []string{"sample"}})
	if err != nil || len(filtered.Items) != 1 || filtered.Items[0].ID != migrated.ID {
		t.Fatal(filtered, err)
	}
	saved, err := s.Show(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(s.Workspace.Dir, old.Name)
	if err := os.Rename(file, file+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenLocal(saved); err == nil {
		t.Fatal("opened replacement")
	}
	if _, err := s.Show(old.ID, ""); err == nil {
		t.Fatal("followed stale receipt")
	}
}
