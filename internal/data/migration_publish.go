package data

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/YoooClaw/cli/internal/fsutil"
)

func sourceDir(dir, hash string) string { return filepath.Join(dir, "blobs", hash[:2]) }

func legacyName(o Object) string {
	var meta struct{ Kind string }
	_ = json.Unmarshal(o.Meta, &meta)
	m := Metadata{Name: o.Name, Meta: o.Meta, CapturedAt: o.CapturedAt}
	if meta.Kind == "" && o.Name == "" && o.Format == "text" {
		m.Meta = json.RawMessage(`{"kind":"text"}`)
	}
	if m.CapturedAt == nil {
		m.CapturedAt = &o.CreatedAt
	}
	return recordFileName(m)
}

func (x index) shared(hash, id string) bool {
	if len(x.Invalid) > 0 {
		refs := map[string]bool{}
		if x.protectInvalid(refs) || refs[blobPath(hash)] {
			return true
		}
	}
	for _, o := range x.Objects {
		if o.SHA256 == hash && o.ID != id {
			return true
		}
	}
	for other, p := range x.Migration.Pending {
		if other != id && p.Hash == hash {
			return true
		}
	}
	return false
}

// Count only in-flight workspace reservations, never completed history. A
// malformed journal must not block unrelated records.
func (u *Uploads) workspaceReservations() int64 {
	entries, _ := os.ReadDir(u.dir)
	var total int64
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".part")
		if !hashRE.MatchString(id) {
			continue
		}
		path := filepath.Join(u.dir, id+".json")
		if rejectSymlink(u.store.Dir, path) != nil {
			continue
		}
		b, err := os.ReadFile(path)
		var j uploadJournal
		if err == nil && json.Unmarshal(b, &j) == nil && j.Workspace && j.Status.State == "uploading" && j.Request.SizeBytes > 0 {
			total += j.Request.SizeBytes
		}
	}
	return total
}

func (m *recordMover) allocate(r *os.Root, o Object) (string, error) {
	used, bytes, err := recordUsage(r)
	if err != nil {
		return "", err
	}
	if o.SizeBytes > m.Config.QuotaBytes-bytes-m.reserved {
		return "", insufficient
	}
	for id, p := range m.x.Migration.Pending {
		if id != o.ID {
			used[strings.ToLower(p.Name)] = true
		}
	}
	base := legacyName(o)
	for i := 0; ; i++ {
		name, err := recordCandidate(base, i)
		if err != nil {
			return "", err
		}
		if !used[strings.ToLower(name)] {
			return name, nil
		}
	}
}

func (m *recordMover) publish(r, src *os.Root, f *os.File, info os.FileInfo, o Object, p migrationIntent, w recordIndex) error {
	var err error
	m.reserved = m.upload.workspaceReservations()
	p.Name, err = m.allocate(r, o)
	if err != nil {
		return err
	}
	dst, err := r.Open(".")
	if err != nil {
		return err
	}
	defer dst.Close()
	di, err := dst.Stat()
	if err != nil {
		return err
	}
	if !m.x.shared(p.Hash, o.ID) && exclusiveFile(info) && p.Source.Device == migrationFileID(di).Device {
		dir, err := src.Open(".")
		if err != nil {
			return err
		}
		defer dir.Close()
		p.Target, p.Move = p.Source, true
		m.x.Migration.Pending[o.ID] = p
		if err = m.persist(); err != nil {
			return err
		}
		if !m.current() {
			return uncertain
		}
		before, err := src.Lstat(p.Hash)
		if err != nil || !unchanged(before, info) || !exclusiveFile(before) {
			return uncertain
		}
		if err = src.Chtimes(p.Hash, o.CreatedAt, o.CreatedAt); err != nil {
			return err
		}
		err = moveRecord(dir, p.Hash, dst, p.Name)
		if err == nil {
			if err = dst.Sync(); err != nil {
				return err
			}
			if err = dir.Sync(); err != nil {
				return err
			}
			m.result.Moved++
			return m.finish(r, o.ID, o, p, w)
		}
		if !errors.Is(err, syscall.EXDEV) && !errors.Is(err, syscall.ENOSYS) && !errors.Is(err, syscall.EOPNOTSUPP) && !os.IsExist(err) {
			return err
		}
		now, e := src.Lstat(p.Hash)
		if e != nil || !os.SameFile(now, info) {
			return uncertain
		}
		delete(m.x.Migration.Pending, o.ID)
		if os.IsExist(err) {
			return err
		}
		info = now
		p.Move = false
	}
	if err = fsutil.RequireSpace(m.Workspace.Dir, p.Size+m.reserved); err != nil {
		return insufficient
	}
	p.Temp = ".yc-migrate-" + rand.Text()
	tmp, err := r.OpenFile(p.Temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer tmp.Close()
	ti, err := tmp.Stat()
	if err != nil {
		return err
	}
	p.Target = migrationFileID(ti)
	m.x.Migration.Pending[o.ID] = p
	if err = m.persist(); err != nil {
		_ = removeTemp(r, p)
		return err
	}
	// An interrupted copy leaves only a private staging name. Never expose
	// a partial file and never hold up an upload while streaming the bytes.
	m.unlock()
	copyErr := m.stream(tmp, f, p)
	m.lock()
	if err = m.load(); err != nil {
		m.fatal = err
		return err
	}
	if m.x.Migration == nil || m.x.Migration.Pending[o.ID] != p {
		m.fatal = uncertain
		return uncertain
	}
	if copyErr != nil {
		if removeTemp(r, p) == nil {
			delete(m.x.Migration.Pending, o.ID)
		}
		return copyErr
	}
	now, err := src.Lstat(p.Hash)
	cur, ok := m.x.object(o.ID)
	if err != nil || !unchanged(info, now) || !ok || cur.SHA256 != p.Hash || cur.ClientLabel != o.ClientLabel || cur.Source != RecordSource {
		return uncertain
	}
	rootInfo, err := os.Lstat(m.Workspace.Dir)
	if err != nil || !os.SameFile(di, rootInfo) {
		return uncertain
	}
	w, err = m.readReceipts(r)
	if err != nil {
		return err
	}
	if _, ok := w.Keys[p.Key]; p.Key != "" && ok {
		return conflict
	}
	m.reserved = m.upload.workspaceReservations()
	name, err := m.allocate(r, o)
	if err != nil {
		if removeTemp(r, p) == nil {
			delete(m.x.Migration.Pending, o.ID)
		}
		return err
	}
	if name != p.Name {
		p.Name = name
		m.x.Migration.Pending[o.ID] = p
		if err = m.persist(); err != nil {
			return err
		}
	}
	tmpInfo, err := r.Lstat(p.Temp)
	if err != nil || !os.SameFile(ti, tmpInfo) || tmpInfo.Size() != p.Size || !exclusiveFile(tmpInfo) {
		return uncertain
	}
	if err = r.Chtimes(p.Temp, o.CreatedAt, o.CreatedAt); err != nil {
		return err
	}
	if !m.current() {
		return uncertain
	}
	if err = r.Link(p.Temp, p.Name); err != nil {
		if os.IsExist(err) && removeTemp(r, p) == nil {
			delete(m.x.Migration.Pending, o.ID)
		}
		return err
	}
	if err = dst.Sync(); err != nil {
		return err
	}
	m.result.Copied++
	return m.finish(r, o.ID, o, p, w)
}

type migrationReader struct {
	mover *recordMover
	file  *os.File
}

func (r migrationReader) Read(b []byte) (int, error) {
	if err := r.mover.ctx.Err(); err != nil {
		return 0, err
	}
	return r.file.Read(b)
}
func (m *recordMover) stream(dst, src *os.File, p migrationIntent) error {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(migrationReader{m, src}, p.Size+1))
	if err != nil {
		return err
	}
	if n != p.Size || hex.EncodeToString(h.Sum(nil)) != p.Hash {
		return mismatch
	}
	if err = dst.Sync(); err != nil {
		return err
	}
	return dst.Close()
}

func removeTemp(r *os.Root, p migrationIntent) error {
	if p.Temp == "" {
		return nil
	}
	if !strings.HasPrefix(p.Temp, ".yc-migrate-") || filepath.Base(p.Temp) != p.Temp {
		return uncertain
	}
	info, err := r.Lstat(p.Temp)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || migrationFileID(info) != p.Target {
		return uncertain
	}
	return r.Remove(p.Temp)
}

// finish is idempotent across both durable index writes. Keep the intent
// until the last unlink is durable; GC treats the associated blob as live.
func (m *recordMover) finish(r *os.Root, id string, o Object, p migrationIntent, w recordIndex) error {
	info, err := r.Lstat(p.Name)
	if err != nil || !info.Mode().IsRegular() || migrationFileID(info) != p.Target || info.Size() != p.Size {
		return uncertain
	}
	if p.Temp != "" {
		if err = removeTemp(r, p); err != nil {
			return err
		}
		if err = syncDirectory(m.Workspace.Dir); err != nil {
			return err
		}
	}
	target := workspaceID(p.Name)
	alias, committed := w.Legacy[id]
	if committed {
		if alias.Owner != m.Workspace.Identity || alias.Target != p.Target || alias.ID != target || alias.SHA256 != p.Hash {
			return uncertain
		}
	} else {
		if o.ID == "" {
			return uncertain
		}
		if v, ok := w.Keys[p.Key]; ok && p.Key != "" && (v.ID != target || v.SHA256 != p.Hash) {
			return conflict
		}
		o.Name, o.ID, o.BlobPath = p.Name, target, ""
		o.CreatedAt = info.ModTime()
		w.Files[target] = o
		if p.Key != "" {
			w.Keys[p.Key] = recordReceipt{target, p.Hash}
		}
		if w.Legacy == nil {
			w.Legacy = map[string]legacyRecord{}
		}
		w.Legacy[id] = legacyRecord{m.Workspace.Identity, target, p.Hash, p.Target, info.ModTime()}
		if err = m.saveRecords(w); err != nil {
			m.fatal = err
			return err
		}
	}
	if old, ok := m.x.object(id); ok {
		if old.SHA256 != p.Hash {
			return uncertain
		}
		for i, item := range m.x.Objects {
			if item.ID == id {
				m.x.Objects = append(m.x.Objects[:i], m.x.Objects[i+1:]...)
				break
			}
		}
		for k, v := range m.x.Keys {
			if v == id {
				delete(m.x.Keys, k)
			}
		}
		delete(m.x.Migration.Queue, id)
		if err = m.persist(); err != nil {
			return err
		}
	}
	if p.Move || m.x.shared(p.Hash, id) {
		return nil
	}
	dir := sourceDir(m.Dir, p.Hash)
	if err = rejectSymlink(m.Dir, dir); err != nil {
		return err
	}
	src, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer src.Close()
	before, err := src.Lstat(p.Hash)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !before.Mode().IsRegular() || migrationFileID(before) != p.Source {
		return uncertain
	}
	after, err := r.Lstat(p.Name)
	if err != nil || !unchanged(info, after) {
		return uncertain
	}
	if err = src.Remove(p.Hash); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func (m *recordMover) recover(r *os.Root, id string, o Object, p migrationIntent, w recordIndex) (bool, error) {
	info, err := r.Lstat(p.Name)
	if os.IsNotExist(err) {
		// A surviving original (move) or staging inode (copy) proves this
		// intent can be retired before retrying a never-published item.
		if _, ok := w.Legacy[id]; ok || o.ID == "" {
			return false, uncertain
		}
		path, e := m.Path(o)
		if e != nil {
			return false, uncertain
		}
		src, e := os.Lstat(path)
		if e != nil || !src.Mode().IsRegular() || migrationFileID(src) != p.Source {
			return false, uncertain
		}
		if !p.Move {
			temp, e := r.Lstat(p.Temp)
			if e != nil || !exclusiveFile(temp) {
				return false, uncertain
			}
			if err = removeTemp(r, p); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || migrationFileID(info) != p.Target || info.Size() != p.Size {
		return false, uncertain
	}
	expected := Object{Name: p.Name}
	if err = m.Workspace.hydrate(r, &expected, true); err != nil || expected.SHA256 != p.Hash {
		return false, uncertain
	}
	if err = syncDirectory(m.Workspace.Dir); err != nil {
		return false, err
	}
	if p.Move {
		if err = syncDirectory(sourceDir(m.Dir, p.Hash)); err != nil {
			return false, err
		}
	}
	m.result.Recovered++
	return true, m.finish(r, id, o, p, w)
}
