package data

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const RecordSource = "harness-records"

var (
	recordName = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-\d{6}(?: \(\d+\))?\.md$`)
	recordID   = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// Workspace is bound to one authorized desktop owner. Only records use
// this directory. Generic objects, uploads in progress and receipts stay private.
type Workspace struct {
	// Binds legacy UUID reads, receipt replays and manual migration to the owner.
	Identity      string
	Dir           string
	Label         string
	Cache         *RecordCache
	PrivateWrites bool // Multi-key uploads stay in the sender’s private store.
}

type RecordCache struct {
	migrated atomic.Bool
	mu       sync.Mutex
	entries  map[string]fileDigest
}

func (c *RecordCache) MigrationComplete() bool { return c.migrated.Load() }
func (c *RecordCache) LegacyCommitted()        { c.migrated.Store(false) }

type fileDigest struct {
	info    os.FileInfo
	sha     string
	preview *string
}

func (s *Store) workspaceSource(source string) bool {
	return s.Workspace != nil && !s.Workspace.PrivateWrites && source == RecordSource
}

func workspaceID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:8])
}

// Pin the directory, then check that we opened the same non-link entry we inspected.
func (w *Workspace) root(create bool) (*os.Root, error) {
	if create {
		if err := os.Mkdir(w.Dir, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	info, err := os.Lstat(w.Dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, Error("INVALID_PARAMS", "invalid Context directory")
	}
	r, err := os.OpenRoot(w.Dir)
	if err != nil {
		return nil, err
	}
	dir, err := r.Stat(".")
	if err != nil || !os.SameFile(info, dir) {
		r.Close()
		return nil, Error("NOT_FOUND", "Context directory changed")
	}
	return r, nil
}

func safeRecord(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && filepath.Base(name) == name && utf8.ValidString(name)
}

func openRecord(r *os.Root, name string) (*os.File, os.FileInfo, error) {
	if !filepath.IsLocal(name) || !fs.ValidPath(filepath.ToSlash(name)) {
		return nil, nil, os.ErrNotExist
	}
	before, err := r.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, os.ErrNotExist
	}
	f, err := r.Open(name)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, os.ErrNotExist
	}
	return f, info, nil
}

func unchanged(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (w *Workspace) digest(f *os.File, info os.FileInfo, force bool) (fileDigest, error) {
	c := w.Cache
	if c != nil && !force {
		c.mu.Lock()
		d := c.entries[info.Name()]
		c.mu.Unlock()
		if unchanged(d.info, info) {
			return d, nil
		}
	}
	d := fileDigest{info: info}
	h := sha256.New()
	// Read exactly the observed version; do not follow a concurrently growing file.
	reader := io.NewSectionReader(f, 0, info.Size())
	prefix := make([]byte, min(info.Size(), 2048))
	if _, err := io.ReadFull(reader, prefix); err != nil {
		return d, err
	}
	h.Write(prefix)
	if _, err := io.Copy(h, reader); err != nil {
		return d, err
	}
	if after, err := f.Stat(); err != nil || !unchanged(info, after) {
		return d, Error("RECORD_CONFLICT", "record changed while reading")
	}
	d.sha = hex.EncodeToString(h.Sum(nil))
	if recordName.MatchString(info.Name()) {
		text := strings.ToValidUTF8(string(prefix), "")
		d.preview = &text
	}
	if c != nil {
		c.mu.Lock()
		if c.entries == nil || len(c.entries) >= 512 {
			c.entries = make(map[string]fileDigest)
		}
		c.entries[info.Name()] = d
		c.mu.Unlock()
	}
	return d, nil
}

func recordMedia(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".md" {
		return "text/markdown"
	}
	t, _, _ := mime.ParseMediaType(mime.TypeByExtension(ext))
	if t == "" {
		return "application/octet-stream"
	}
	return t
}

func (w *Workspace) describe(name string, info os.FileInfo, original Object) Object {
	o := original
	if o.Name != name || o.ClientLabel != w.Label {
		media := recordMedia(name)
		o = Object{
			SchemaVersion: 1, Name: name, ID: workspaceID(name), MediaType: media,
			Format: classify(media, "", name), Source: RecordSource, ClientLabel: w.Label,
			Meta: json.RawMessage(`{"kind":"file"}`),
		}
		if recordName.MatchString(name) {
			o.Meta = json.RawMessage(`{"kind":"text"}`)
			if t, err := time.ParseInLocation("2006-01-02-150405", name[:17], time.Local); err == nil {
				o.CapturedAt = &t
			}
		}
	}
	o.CreatedAt = info.ModTime()
	o.SizeBytes = info.Size()
	return o
}

func (o Object) workspacePath() string {
	if o.recordPath != "" {
		return o.recordPath
	}
	return o.Name
}

// Use the slash-separated relative path for stable IDs. Only the basename
// goes on the wire. Follow file links inside Context, never directory links.
func (w *Workspace) walk(r *os.Root, x recordIndex, wanted string, visit func(string, string, os.FileInfo)) error {
	base, err := filepath.EvalSymlinks(w.Dir)
	if err != nil {
		return err
	}
	foreign := map[fileIdentity]bool{}
	for _, o := range x.Files {
		if o.ClientLabel != w.Label && safeRecord(o.Name) {
			if info, e := r.Lstat(o.Name); e == nil {
				foreign[migrationFileID(info)] = true
			}
		}
	}
	delete(foreign, fileIdentity{})
	return fs.WalkDir(r.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			if rel == "." {
				return err
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !utf8.ValidString(rel) || strings.HasPrefix(d.Name(), ".yc-upload-") || strings.HasPrefix(d.Name(), ".yc-migrate-") {
			return nil
		}
		id := workspaceID(rel)
		if wanted != "" && wanted != id {
			return nil
		}
		name := filepath.FromSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			target, e := filepath.EvalSymlinks(filepath.Join(base, name))
			if e != nil {
				return nil
			}
			name, e = filepath.Rel(base, target)
			if e != nil || !filepath.IsLocal(name) {
				return nil
			}
		}
		if strings.HasPrefix(filepath.Base(name), ".yc-upload-") || strings.HasPrefix(filepath.Base(name), ".yc-migrate-") {
			return nil
		}
		for _, key := range []string{id, workspaceID(filepath.ToSlash(name))} {
			if owner := x.Files[key].ClientLabel; owner != "" && owner != w.Label {
				return nil
			}
		}
		info, e := r.Lstat(name)
		if e != nil || !info.Mode().IsRegular() || foreign[migrationFileID(info)] {
			return nil
		}
		visit(rel, name, info)
		if wanted != "" {
			return fs.SkipAll
		}
		return nil
	})
}

func workspaceNames(r *os.Root) ([]string, error) {
	dir, err := r.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.Readdirnames(-1)
}

func (s *Store) records(r *os.Root, x recordIndex, aliases map[string]string) ([]Object, error) {
	var items []Object
	err := s.Workspace.walk(r, x, "", func(rel, name string, info os.FileInfo) {
		id := workspaceID(rel)
		original := x.original(s.Workspace, id, info, aliases)
		if original.ID == "" {
			delete(aliases, id)
		}
		o := s.Workspace.describe(filepath.Base(rel), info, original)
		o.ID, o.recordPath = id, name
		items = append(items, o)
	})
	return items, err
}

// For metadata searches only sample the same prefix used by digest. Hash
// the whole file only if it lands on the requested page.
func previewContains(root *os.Root, name, query string) bool {
	f, _, err := openRecord(root, name)
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 2048))
	return err == nil && strings.Contains(strings.ToLower(strings.ToValidUTF8(string(b), "")), strings.ToLower(query))
}

// File metadata is cheap to sort and filter. Only hash the selected page.
func (w *Workspace) hydrate(r *os.Root, o *Object, force bool) error {
	f, info, err := openRecord(r, o.workspacePath())
	if err != nil {
		return err
	}
	defer f.Close()
	d, err := w.digest(f, info, force)
	if err != nil {
		return err
	}
	o.SizeBytes, o.CreatedAt, o.SHA256, o.Preview = info.Size(), info.ModTime(), d.sha, d.preview
	return nil
}

func (s *Store) workspaceGet(id string, offset int64, limit int) (Object, []byte, error) {
	return s.workspaceRead(id, offset, limit, nil)
}
func (s *Store) workspaceRead(id string, offset int64, limit int, alias *legacyRecord) (Object, []byte, error) {
	var o Object
	w := s.Workspace
	missing := Error("NOT_FOUND", "record not found")
	r, err := w.root(false)
	if err != nil {
		return o, nil, missing
	}
	defer r.Close()
	x, err := s.workspaceIndex()
	if err != nil {
		return o, nil, err
	}
	var name, display string
	var selected os.FileInfo
	err = w.walk(r, x, id, func(rel, target string, i os.FileInfo) { name, display, selected = target, filepath.Base(rel), i })
	if err != nil || name == "" {
		return o, nil, missing
	}
	f, info, err := openRecord(r, name)
	if err != nil {
		return o, nil, missing
	}
	defer f.Close()
	if !unchanged(selected, info) {
		return o, nil, missing
	}
	if alias != nil && (migrationFileID(info) != alias.Target || !info.ModTime().Equal(alias.CreatedAt)) {
		return o, nil, missing
	}
	if offset > info.Size() {
		return o, nil, Error("INVALID_PARAMS", "offset exceeds object size")
	}
	d, err := w.digest(f, info, false)
	if err != nil {
		return o, nil, err
	}
	if alias != nil && d.sha != alias.SHA256 {
		return o, nil, missing
	}
	if limit == 0 {
		original := x.original(w, id, info, x.aliases())
		if original.SHA256 != d.sha {
			original = Object{}
		}
		o = w.describe(display, info, original)
		o.ID, o.recordPath = id, name
		o.recordInfo = info
	} else {
		o.ID, o.SizeBytes = id, info.Size()
	}
	o.SHA256, o.Preview = d.sha, d.preview
	b := make([]byte, min(int64(limit), info.Size()-offset))
	if _, err = f.ReadAt(b, offset); err != nil && !(errors.Is(err, io.EOF) && len(b) == 0) {
		return o, nil, err
	}
	if after, err := f.Stat(); err != nil || !unchanged(info, after) {
		return o, nil, Error("RECORD_CONFLICT", "record changed while reading")
	}
	return o, b, nil
}

// OpenLocal opens the exact regular file seen by Show. In particular, never
// resolve a workspace name through the private blob store by content hash.
func (s *Store) OpenLocal(o Object) (*os.File, error) {
	if o.BlobPath != "" {
		path, err := s.Path(o)
		if err != nil {
			return nil, err
		}
		return os.Open(path)
	}
	if s.Workspace == nil || o.recordInfo == nil {
		return nil, Error("NOT_FOUND", "record not opened by Show")
	}
	root, err := s.Workspace.root(false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, info, err := openRecord(root, o.workspacePath())
	if err != nil {
		return nil, err
	}
	if !unchanged(o.recordInfo, info) {
		f.Close()
		return nil, Error("RECORD_CONFLICT", "record changed while opening")
	}
	return f, nil
}

// RecordFilesByName uses the same migration-aware snapshot as ListLocal.
// Match before hashing so a share never has to search other files' contents.
func (s *Store) RecordFilesByName(name, label string) ([]Object, error) {
	var root *os.Root
	var items []Object
	var err error
	if s.Workspace != nil && s.Workspace.Label == label {
		root, items, _, err = s.recordSnapshot(true)
	} else {
		x, e := s.read()
		if e != nil {
			return nil, e
		}
		items = x.Objects
	}
	if err != nil {
		return nil, err
	}
	if root != nil {
		defer root.Close()
	}
	var matches []Object
	for _, o := range items {
		if o.Name != name || o.Source != RecordSource || o.ClientLabel != label {
			continue
		}
		if o.BlobPath == "" {
			if root == nil || s.Workspace.hydrate(root, &o, false) != nil {
				return nil, Error("FILE_ACCESS_DENIED", "Cannot read the selected file")
			}
		}
		matches = append(matches, o)
	}
	return matches, nil
}
