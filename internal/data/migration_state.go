package data

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// Migration state lives in the same atomic write as the object list. In
// particular, an upload committed after the first pass cannot miss the queue.
type migrationState struct {
	Owner     string
	Label     string
	Directory string
	Status    string
	Queue     map[string]bool
	Failed    map[string]migrationFailure
	Pending   map[string]migrationIntent
}

type migrationFailure struct {
	Phase    string
	Reason   string
	Attempts int
	RetryAt  time.Time `json:",omitzero"`
}

type fileIdentity struct{ Device, Inode uint64 }

type migrationIntent struct {
	Name, Temp, Hash, Key string
	Source, Target        fileIdentity
	Move                  bool
	Size                  int64
}

type legacyRecord struct {
	Owner, ID, SHA256 string
	Target            fileIdentity
	CreatedAt         time.Time
}

func (m *migrationState) matches(w *Workspace) bool {
	return m != nil && w != nil && w.Identity != "" && m.Owner == w.Identity && m.Label == w.Label && m.Directory == w.Dir
}

func (m *migrationState) enqueue(o Object, key string) {
	if m == nil || o.Source != RecordSource || o.ClientLabel != m.Label || strings.HasPrefix(key, "oss-import:") {
		return
	}
	if m.Queue == nil {
		m.Queue = make(map[string]bool)
	}
	m.Queue[o.ID] = true
	m.Status = "running"
}

func (m *migrationState) protects(id string) bool {
	if m == nil {
		return false
	}
	_, ok := m.Pending[id]
	return ok
}

func (x index) object(id string) (Object, bool) {
	for _, o := range x.Objects {
		if o.ID == id {
			return o, true
		}
	}
	return Object{}, false
}

func (x index) requestKey(o Object) string {
	prefix := o.ClientLabel + "\x00"
	for k, v := range x.Keys {
		if v == o.ID && strings.HasPrefix(k, prefix) {
			return strings.TrimPrefix(k, prefix)
		}
	}
	return ""
}

func validStoredObject(o Object) bool {
	return uuidRE.MatchString(o.ID) && hashRE.MatchString(o.SHA256) && o.BlobPath == blobPath(o.SHA256) && o.SizeBytes >= 0
}

// Decode individual entries only on the corruption path. Never discard invalid
// bytes or let them authorize a path, a deletion, or a request replay.
func readIsolatedIndex(b []byte) (index, error) {
	x := index{Version: 1, Keys: map[string]string{}}
	v := struct {
		*index
		Raw []json.RawMessage `json:"objects"`
	}{index: &x}
	if err := json.Unmarshal(b, &v); err != nil {
		return x, err
	}
	if x.Version != 1 {
		return x, fmt.Errorf("unsupported data index version")
	}
	if x.Keys == nil {
		x.Keys = map[string]string{}
	}
	for _, raw := range v.Raw {
		var o Object
		if json.Unmarshal(raw, &o) != nil || !validStoredObject(o) {
			x.Invalid = append(x.Invalid, raw)
			continue
		}
		x.Objects = append(x.Objects, o)
	}
	return x, nil
}

func (x index) encode() ([]byte, error) {
	if len(x.Invalid) == 0 {
		return json.Marshal(x)
	}
	raw := make([]json.RawMessage, 0, len(x.Objects)+len(x.Invalid))
	for _, o := range x.Objects {
		b, err := json.Marshal(o)
		if err != nil {
			return nil, err
		}
		raw = append(raw, b)
	}
	return json.Marshal(struct {
		index
		Raw []json.RawMessage `json:"objects"`
	}{x, append(raw, x.Invalid...)})
}

func (x index) protectBlobs(refs map[string]bool) {
	if x.Migration != nil {
		for _, p := range x.Migration.Pending {
			if hashRE.MatchString(p.Hash) {
				refs[blobPath(p.Hash)] = true
			}
		}
	}
}

func invalidID(b []byte) string { return fmt.Sprintf("invalid:%x", sha256.Sum256(b)) }

func (a legacyRecord) matches(w *Workspace, o Object, info os.FileInfo) bool {
	return w != nil && w.Identity != "" && w.Identity == a.Owner && a.ID == o.ID && a.SHA256 == o.SHA256 && o.ClientLabel == w.Label && info != nil && a.Target == migrationFileID(info) && info.ModTime().Equal(a.CreatedAt) && info.Size() == o.SizeBytes
}

func (m *migrationState) complete() bool {
	return m != nil && m.Status == "completed" && len(m.Queue)+len(m.Pending)+len(m.Failed) == 0
}

// Only valid, canonical references can reserve a particular blob. If both
// hints are missing we cannot prove any last reference, so defer reclamation.
func (x index) protectInvalid(refs map[string]bool) bool {
	for _, raw := range x.Invalid {
		var o struct {
			SHA256   string
			BlobPath string
		}
		_ = json.Unmarshal(raw, &o)
		known := false
		if hashRE.MatchString(o.SHA256) {
			refs[blobPath(o.SHA256)] = true
			known = true
		}
		if len(o.BlobPath) > 64 {
			h := o.BlobPath[len(o.BlobPath)-64:]
			if hashRE.MatchString(h) && o.BlobPath == blobPath(h) {
				refs[o.BlobPath] = true
				known = true
			}
		}
		if !known {
			return true
		}
	}
	return false
}
