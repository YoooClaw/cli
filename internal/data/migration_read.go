package data

import (
	"os"
	"strings"
)

// The mapping, not the existence of a filename, retires the old ID. Never
// fall back to an uncleared blob after the user edits or deletes the target.
func (s *Store) legacyGet(id, scope string, offset int64, limit int) (Object, []byte, bool, error) {
	w := s.Workspace
	if w == nil || w.Identity == "" || !uuidRE.MatchString(id) || scope != "" && scope != w.Label {
		return Object{}, nil, false, nil
	}
	x, err := s.workspaceIndex()
	if err != nil {
		return Object{}, nil, true, err
	}
	a, ok := x.Legacy[id]
	missing := Error("NOT_FOUND", "record not found")
	original := x.Files[a.ID]
	if !ok {
		// During restart the rename may be durable before its receipt.
		// Only trust the staged inode and digest, never a matching name.
		old, e := s.read()
		if e != nil {
			return Object{}, nil, true, e
		}
		if !old.Migration.matches(w) {
			return Object{}, nil, false, nil
		}
		p, pending := old.Migration.Pending[id]
		obj, exists := old.object(id)
		if !pending || !exists || obj.ClientLabel != w.Label || !safeRecord(p.Name) || p.Hash != obj.SHA256 {
			return Object{}, nil, false, nil
		}
		a = legacyRecord{w.Identity, workspaceID(p.Name), p.Hash, p.Target, obj.CreatedAt}
		o, b, e := s.workspaceRead(a.ID, offset, limit, &a)
		if e != nil {
			if !p.Move || s.originalAtSource(obj, p) {
				return Object{}, nil, false, nil
			}
			return Object{}, nil, true, e
		}
		obj.BlobPath = ""
		obj.Name = p.Name
		obj.Preview = o.Preview
		obj.recordInfo = o.recordInfo
		return obj, b, true, nil
	}
	if a.Owner != w.Identity || original.ClientLabel != w.Label || original.SHA256 != a.SHA256 {
		return Object{}, nil, true, missing
	}
	o, b, err := s.workspaceRead(a.ID, offset, limit, &a)
	if err != nil {
		return Object{}, nil, true, err
	}
	o.ID = id
	return o, b, true, nil
}

func (s *Store) originalAtSource(o Object, p migrationIntent) bool {
	path, err := s.Path(o)
	if err != nil {
		return false
	}
	i, err := os.Lstat(path)
	return err == nil && migrationFileID(i) == p.Source
}

func (x recordIndex) aliases() map[string]string {
	ids := make(map[string]string, len(x.Legacy))
	for id, a := range x.Legacy {
		ids[a.ID] = id
	}
	return ids
}

func (x recordIndex) original(w *Workspace, id string, info os.FileInfo, aliases map[string]string) Object {
	o := x.Files[id]
	if old := aliases[id]; old != "" && !x.Legacy[old].matches(w, o, info) {
		return Object{}
	}
	return o
}

// Capture the directory, receipts and private candidates at one publication
// boundary. Expensive page hydration and full text search run after unlocking.
func (s *Store) recordSnapshot(includePrivate bool) (*os.Root, []Object, map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Offline readers don't share the daemon's in-process mutex. Capture private
	// candidates first so a concurrent publication can retire them via its receipt.
	var old index
	var err error
	legacy := s.Workspace.Identity != "" && (s.Workspace.Cache == nil || !s.Workspace.Cache.migrated.Load())
	if includePrivate || legacy || s.Workspace.PrivateWrites {
		old, err = s.read()
		if err != nil {
			return nil, nil, nil, err
		}
	}
	x, err := s.workspaceIndex()
	if err != nil {
		return nil, nil, nil, err
	}
	aliases := x.aliases()
	r, err := s.Workspace.root(false)
	var items []Object
	if err == nil {
		items, err = s.records(r, x, aliases)
		if err != nil {
			r.Close()
			return nil, nil, nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, nil, nil, err
	}
	st := old.Migration
	if !includePrivate && !s.Workspace.PrivateWrites && (!legacy || st != nil && (!st.matches(s.Workspace) || st.Status == "completed")) {
		return r, items, aliases, nil
	}
	skip := map[string]bool{}
	if !includePrivate {
		prefix := recordKey(s.Workspace.Label, "oss-import:")
		for k, id := range old.Keys {
			if strings.HasPrefix(k, prefix) {
				skip[id] = true
			}
		}
	}
	for _, o := range old.Objects {
		if !includePrivate && (o.Source != RecordSource || o.ClientLabel != s.Workspace.Label || skip[o.ID]) {
			continue
		}
		if _, ok := x.Legacy[o.ID]; ok {
			continue
		}
		if st.matches(s.Workspace) && r != nil {
			// A crash may have made the entry visible before the alias was saved.
			if p, ok := st.Pending[o.ID]; ok && safeRecord(p.Name) {
				if info, e := r.Lstat(p.Name); e == nil && migrationFileID(info) == p.Target {
					continue
				}
			}
		}
		items = append(items, o)
	}
	return r, items, aliases, nil
}

// Retry of an inline write racing migration must reuse the original record.
func (s *Store) legacyReplay(label, key, hash string) (*Object, error) {
	if s.Workspace.Identity == "" || key == "" || s.Workspace.Cache != nil && s.Workspace.Cache.MigrationComplete() {
		return nil, nil
	}
	x, err := s.read()
	if err != nil {
		return nil, err
	}
	if x.Migration != nil && !x.Migration.matches(s.Workspace) {
		return nil, nil
	}
	id := x.Keys[recordKey(label, key)]
	if id == "" {
		id = x.Keys[recordKey(label, "upload:"+uploadID(key, label))]
	}
	o, ok := x.object(id)
	if !ok || o.ClientLabel != label || o.Source != RecordSource {
		return nil, nil
	}
	if o.SHA256 != hash {
		return nil, Error("IDEMPOTENCY_CONFLICT", "key already used for different content")
	}
	return &o, nil
}
