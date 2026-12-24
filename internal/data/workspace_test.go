package data

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YoooClaw/cli/internal/config"
)

func workspaceStore(t *testing.T) *Store {
	t.Helper()
	s := New(t.TempDir(), config.DataSection{})
	s.Workspace = &Workspace{Dir: filepath.Join(t.TempDir(), "Context"), Label: "owner", Cache: &RecordCache{}}
	return s
}

func TestWorkspaceConcurrentRetry(t *testing.T) {
	s := workspaceStore(t)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprint(i % 3)
			_, err := s.Put(strings.NewReader(key), Metadata{Name: "a/b\\c.txt", Source: RecordSource, IdempotencyKey: key}, "owner")
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	entries, err := os.ReadDir(s.Workspace.Dir)
	if err != nil || len(entries) != 3 {
		t.Fatal(entries, err)
	}
	for _, file := range entries {
		if !strings.HasPrefix(file.Name(), "a_b_c") {
			t.Fatal(file.Name())
		}
	}
	fresh := New(s.Dir, s.Config)
	fresh.Workspace = &Workspace{Dir: s.Workspace.Dir, Label: "owner"}
	for i := range 3 {
		key := fmt.Sprint(i)
		o, err := fresh.Resolve(key, "owner")
		if err != nil || o == nil || o.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(key))) {
			t.Fatal(o, err)
		}
	}
	if _, err = s.Put(strings.NewReader("changed"), Metadata{Name: "test", Source: RecordSource, IdempotencyKey: "0"}, "owner"); err == nil {
		t.Fatal("reused key")
	}
}

func TestWorkspacePublicationRecovery(t *testing.T) {
	for _, published := range []bool{false, true} {
		t.Run(fmt.Sprint(published), func(t *testing.T) {
			s := workspaceStore(t)
			r, err := s.Workspace.root(true)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			tmp := ".yc-upload-test"
			name := "doc.pdf"
			if err = r.WriteFile(tmp, []byte("ok"), 0600); err != nil {
				t.Fatal(err)
			}
			o := Object{ID: workspaceID(name), ClientLabel: "owner", Name: name, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("ok"))), SizeBytes: 2, Source: RecordSource}
			x, err := s.workspaceIndex()
			if err != nil {
				t.Fatal(err)
			}
			x.Pending = &pendingRecord{Temp: tmp, Key: recordKey("owner", "k"), Object: o}
			if err = s.saveRecords(x); err != nil {
				t.Fatal(err)
			}
			if published {
				err = r.Link(tmp, name)
			} else {
				err = r.WriteFile(name, []byte("ok"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Resolve("k", "owner")
			if err != nil || (got != nil) != published {
				t.Fatal(got, err)
			}
			if _, err = r.Lstat(tmp); !os.IsNotExist(err) {
				t.Fatal("staging file remains")
			}
			p, err := s.Put(strings.NewReader("ok"), Metadata{Name: name, Source: RecordSource, IdempotencyKey: "k"}, "owner")
			if err != nil || p.Deduped != published || (p.Data.Name == name) != published {
				t.Fatal(p, err)
			}
		})
	}
}

func TestWorkspaceExternalRecords(t *testing.T) {
	s := workspaceStore(t)
	r, err := s.Workspace.root(true)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	name := "2026-12-16-120000 (1).md"
	if err = r.WriteFile(name, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	id := workspaceID(name)
	got, err := s.Show(id, "owner")
	if err != nil || got.Preview == nil || *got.Preview != "one" || got.CapturedAt == nil || !got.CapturedAt.Equal(time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)) {
		t.Fatal(got, err)
	}
	if err = r.WriteFile("temp", []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = r.Chtimes("temp", got.CreatedAt, got.CreatedAt); err != nil {
		t.Fatal(err)
	}
	if err = r.Rename("temp", name); err != nil {
		t.Fatal(err)
	}
	c, err := s.Content(id, "owner", 1, ChunkBytes*2)
	if err != nil || !c.EOF || c.NextOffset != 3 || c.ContentBase64 != "d28=" || c.SHA256 == got.SHA256 {
		t.Fatal(c, err)
	}
	if _, err = s.Content(id, "other", 0, 1); err == nil {
		t.Fatal("cross client")
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err = r.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err = r.Symlink("other", name); err != nil {
		t.Fatal(err)
	}
	if err = r.WriteFile("other", []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Show(id, "owner"); err != nil {
		t.Fatal(err)
	}
	if c, err := s.Content(id, "owner", 0, 1); err != nil || c.ContentBase64 != "cw==" {
		t.Fatal(err, c)
	}
	if err := r.Symlink("../external", "escape"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Show(workspaceID("escape"), "owner"); err == nil {
		t.Fatal("followed external symlink")
	}
	other := workspaceStore(t)
	if err = os.Symlink(s.Workspace.Dir, other.Workspace.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err = other.List(Filter{Source: RecordSource}); err == nil {
		t.Fatal("followed symlink root")
	}
	if _, err = other.Put(strings.NewReader("x"), Metadata{Source: RecordSource, Name: "y"}, "owner"); err == nil {
		t.Fatal("wrote via symlink root")
	}
}

func TestLocalContextSearch(t *testing.T) {
	s := workspaceStore(t)
	s.Workspace.Identity = "owner"
	if err := os.Mkdir(s.Workspace.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := "2026-12-21-120000.md"
	if err := os.WriteFile(filepath.Join(s.Workspace.Dir, name), []byte("preview-token"+strings.Repeat("x", 2100)+"end-token"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		source, query string
		want          int
	}{
		{"", "preview-token", 1}, {"", "end-token", 0}, {RecordSource, "end-token", 1}, {"cli", "preview-token", 0},
	} {
		page, err := s.ListLocal(Filter{Source: tc.source, Query: tc.query})
		if err != nil || len(page.Items) != tc.want {
			t.Errorf("%+v: %v, %d items", tc, err, len(page.Items))
		}
	}
}

func TestLongRecordNamesAndLargePages(t *testing.T) {
	s := workspaceStore(t)
	name := strings.Repeat("合同", 130) + ".pdf"
	for i := 0; i < 2; i++ {
		saved, err := s.Put(strings.NewReader("data"), Metadata{Name: name, Source: RecordSource}, "owner")
		if err != nil || len(saved.Data.Name) > 255 || !strings.HasSuffix(saved.Data.Name, ".pdf") || saved.Data.Title != name {
			t.Fatal(saved, err)
		}
	}
	page, err := s.ListLocal(Filter{Source: RecordSource, Limit: 50000})
	if err != nil || len(page.Items) != 2 || page.Items[0].ID == page.Items[1].ID {
		t.Fatal(err, page)
	}
}
