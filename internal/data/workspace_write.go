package data

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/fsutil"
)

type recordReceipt struct {
	ID     string
	SHA256 string
}
type pendingRecord struct {
	Temp   string
	Key    string
	Object Object
}
type recordIndex struct {
	Legacy  map[string]legacyRecord `json:",omitempty"`
	Files   map[string]Object
	Keys    map[string]recordReceipt
	Pending *pendingRecord
}

func (s *Store) workspaceIndex() (recordIndex, error) {
	x := recordIndex{Files: map[string]Object{}, Keys: map[string]recordReceipt{}}
	path := filepath.Join(s.Dir, "context-records.json")
	if err := rejectSymlink(s.Dir, path); err != nil {
		if os.IsNotExist(err) {
			return x, nil
		}
		return x, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return x, err
	}
	if json.Unmarshal(b, &x) != nil || x.Files == nil || x.Keys == nil {
		return x, Error("WRITE_FAILED", "invalid record index")
	}
	return x, nil
}

func (s *Store) saveRecords(x recordIndex) error {
	b, err := json.Marshal(x)
	if err != nil {
		return err
	}
	return writeIndex(filepath.Join(s.Dir, "context-records.json"), b)
}

// Keep a private intent until both the new directory entry and its receipt
// are durable. A crash between Link and save can be reconciled by inode,
// without claiming a file that happened to have the same name or content.
func (s *Store) reconcileRecord(r *os.Root, x *recordIndex) error {
	p := x.Pending
	if p == nil {
		return nil
	}
	o := p.Object
	if !strings.HasPrefix(p.Temp, ".yc-upload-") || filepath.Base(p.Temp) != p.Temp || !safeRecord(o.Name) || o.ID != workspaceID(o.Name) {
		return Error("WRITE_FAILED", "invalid pending record")
	}
	temp, err := r.Lstat(p.Temp)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	dest, err := r.Lstat(o.Name)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if temp != nil && temp.Mode().IsRegular() && dest != nil && os.SameFile(temp, dest) {
		x.Files[o.ID] = o
		if p.Key != "" {
			x.Keys[p.Key] = recordReceipt{o.ID, o.SHA256}
		}
	}
	x.Pending = nil
	if err := s.saveRecords(*x); err != nil {
		return err
	}
	if temp != nil {
		return r.Remove(p.Temp)
	}
	return nil
}

func (s *Store) readReceipts(r *os.Root) (recordIndex, error) {
	x, err := s.workspaceIndex()
	if err == nil {
		err = s.reconcileRecord(r, &x)
	}
	return x, err
}

func recordKey(label, key string) string {
	if key == "" {
		return ""
	}
	return label + "\x00" + key
}

func (s *Store) workspaceResolve(key, label string) (*Object, error) {
	x, err := s.workspaceIndex()
	if err != nil {
		return nil, err
	}
	k := recordKey(label, key)
	if _, ok := x.Keys[k]; !ok && x.Pending == nil {
		return nil, nil
	}
	r, err := s.Workspace.root(false)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if err = s.reconcileRecord(r, &x); err != nil {
		return nil, err
	}
	return s.receipt(r, x, k)
}

func (s *Store) receipt(r *os.Root, x recordIndex, key string) (*Object, error) {
	v, ok := x.Keys[key]
	if !ok {
		return nil, nil
	}
	o, ok := x.Files[v.ID]
	if !ok || o.ClientLabel != s.Workspace.Label || o.SHA256 != v.SHA256 {
		return nil, nil
	}
	size := o.SizeBytes
	if err := s.Workspace.hydrate(r, &o, true); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if o.SizeBytes != size || o.SHA256 != v.SHA256 {
		return nil, nil
	}
	return &o, nil
}

func recordFileName(m Metadata) string {
	var meta struct {
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal(m.Meta, &meta)
	if meta.Kind == "text" {
		t := time.Now()
		if m.CapturedAt != nil {
			t = m.CapturedAt.Local()
		}
		return t.Format("2006-01-02-150405") + ".md"
	}
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < 32 {
			return '_'
		}
		return r
	}, m.Name))
	if strings.Trim(name, ".") == "" {
		return "文件"
	}
	if strings.HasPrefix(name, ".") {
		name = "_" + name
	}
	return name
}

func recordCandidate(name string, n int) (string, error) {
	if n == 0 && len(name) <= 255 {
		return name, nil
	}
	ext := filepath.Ext(name)
	if len(ext) > 64 || ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	tail := ext
	if n > 0 {
		tail = fmt.Sprintf(" (%d)%s", n, ext)
	}
	if len(name) > 255 {
		sum := sha256.Sum256([]byte(name))
		tail = "-" + hex.EncodeToString(sum[:6]) + tail
	}
	for len(stem) > 0 && len(stem)+len(tail) > 255 {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	if stem == "" {
		return "", Error("INVALID_PARAMS", "record name too long")
	}
	return stem + tail, nil
}

func (s *Store) validateMetadata(m *Metadata) error {
	if !s.workspaceSource(m.Source) {
		return validate(m)
	}
	// The generic blob store strips parent components. Context uses the Web naming rules.
	name := recordFileName(*m)
	if len(name) > 255 && m.Title == "" {
		m.Title = name
	}
	m.Name = ""
	if err := validate(m); err != nil {
		return err
	}
	m.Name = name
	return nil
}

func (s *Store) publishRecord(reader io.Reader, m Metadata, label string, limit int64, expected *UploadRequest) (PutResult, error) {
	var result PutResult
	if label != s.Workspace.Label {
		return result, Error("NOT_FOUND", "record not found")
	}
	if err := fsutil.EnsureDir(s.Dir, 0700); err != nil {
		return result, err
	}
	if err := rejectSymlink(s.Dir, s.Dir); err != nil {
		return result, err
	}
	r, err := s.Workspace.root(true)
	if err != nil {
		return result, err
	}
	defer r.Close()
	x, err := s.readReceipts(r)
	if err != nil {
		return result, err
	}
	key := recordKey(label, m.IdempotencyKey)
	tmp := ".yc-upload-" + rand.Text()
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return result, err
	}
	keep := false
	defer func() {
		f.Close()
		if !keep {
			r.Remove(tmp)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(h, f), io.LimitReader(reader, limit+1))
	if err != nil {
		return result, err
	}
	if n > limit {
		return result, Error("TOO_LARGE", "record exceeds ingestion limit")
	}
	hash := hex.EncodeToString(h.Sum(nil))
	if expected != nil && (hash != expected.SHA256 || n != expected.SizeBytes) {
		return result, Error("RECORD_CONFLICT", "upload size or SHA-256 mismatch")
	}
	if _, ok := x.Keys[key]; ok {
		old, err := s.receipt(r, x, key)
		if err != nil {
			return result, err
		}
		if old == nil || old.SHA256 != hash {
			return result, Error("IDEMPOTENCY_CONFLICT", "record changed or key already used")
		}
		return PutResult{OK: true, Data: *old, Deduped: true}, nil
	}
	if old, err := s.legacyReplay(label, m.IdempotencyKey, hash); err != nil {
		return result, err
	} else if old != nil {
		return PutResult{OK: true, Data: *old, Deduped: true}, nil
	}
	if err = f.Sync(); err != nil {
		return result, err
	}
	if err = f.Close(); err != nil {
		return result, err
	}
	used, bytes, err := recordUsage(r)
	if err != nil {
		return result, err
	}
	if n > s.Config.QuotaBytes-bytes {
		return result, Error("QUOTA_EXCEEDED", "insufficient record quota")
	}
	for i := 0; ; i++ {
		name, err := recordCandidate(m.Name, i)
		if err != nil {
			return result, err
		}
		if used[strings.ToLower(name)] {
			continue
		}
		media := strings.TrimSpace(m.MIME)
		if media == "" {
			media = recordMedia(name)
		}
		o := Object{
			SchemaVersion: 1, ID: workspaceID(name), Name: name, Title: m.Title,
			MediaType: media, DeclaredType: m.MIME, Format: classify(media, m.MIME, name),
			SizeBytes: n, SHA256: hash, Source: m.Source, ClientLabel: label,
			Meta: m.Meta, Tags: m.Tags, Note: m.Note, CreatedAt: time.Now(), CapturedAt: m.CapturedAt,
		}
		x.Pending = &pendingRecord{Temp: tmp, Key: key, Object: o}
		if err = s.saveRecords(x); err != nil {
			return result, err
		}
		// Both names live on the same volume. Link never overwrites a concurrent Web upload.
		if err = r.Link(tmp, name); os.IsExist(err) {
			continue
		} else if err != nil {
			return result, err
		}
		keep = true
		if err = syncDirectory(s.Workspace.Dir); err != nil {
			return result, err
		}
		if err = s.reconcileRecord(r, &x); err != nil {
			return result, err
		}
		if err = s.Workspace.hydrate(r, &o, false); err != nil {
			return result, err
		}
		if o.SHA256 != hash {
			return result, Error("RECORD_CONFLICT", "published record changed")
		}
		return PutResult{OK: true, Data: o}, nil
	}
}

func recordUsage(r *os.Root) (map[string]bool, int64, error) {
	names, err := workspaceNames(r)
	if err != nil {
		return nil, 0, err
	}
	used := map[string]bool{}
	var bytes int64
	for _, name := range names {
		used[strings.ToLower(name)] = true
		if !safeRecord(name) {
			continue
		}
		info, e := r.Lstat(name)
		if e != nil && !os.IsNotExist(e) {
			return nil, 0, e
		}
		if info != nil && info.Mode().IsRegular() {
			bytes += info.Size()
		}
	}
	return used, bytes, nil
}

func (w *Workspace) bytesUsed() (int64, error) {
	r, err := w.root(false)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer r.Close()
	_, size, err := recordUsage(r)
	return size, err
}
