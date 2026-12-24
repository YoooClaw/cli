package data

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"regexp"
)

// ChunkBytes bounds both memory and JSON Relay frames independently of object size.
const ChunkBytes = 256 << 10

// IsTextRecord shares the legacy fallback between search and sharing. A
// named text attachment is a file unless the App marked it as a message.
func (o Object) IsTextRecord() bool {
	var meta struct {
		Kind string `json:"kind"`
	}
	// Attachments can have UTF-8 previews too. Without a kind, treat named
	// objects as files and only unnamed plain text as message bodies.
	if len(o.Meta) > 0 {
		_ = json.Unmarshal(o.Meta, &meta)
	}
	return meta.Kind == "text" || (meta.Kind == "" && o.Name == "" && o.Format == "text")
}

// recordMatches runs only after checking visibility and metadata filters.
func (s *Store) recordMatches(o Object, query *regexp.Regexp, root *os.Root) (bool, error) {
	if query.MatchString(o.Title) {
		return true, nil
	}
	if !o.IsTextRecord() {
		return query.MatchString(o.Name), nil
	}
	if o.Preview != nil {
		found := query.MatchString(*o.Preview)
		if found || int64(len(*o.Preview)) == o.SizeBytes {
			return found, nil
		}
	}

	// Stream from the beginning so a match can span the preview boundary.
	var file *os.File
	var err error
	if root != nil {
		file, _, err = openRecord(root, o.workspacePath())
	} else {
		path, e := s.Path(o)
		if e != nil {
			return false, e
		}
		file, err = os.Open(path)
	}
	if err != nil {
		return false, Error("NOT_FOUND", "record content unavailable")
	}
	defer file.Close()
	body := &io.LimitedReader{R: file, N: o.SizeBytes}
	found := query.MatchReader(bufio.NewReader(body))
	if !found && body.N != 0 {
		return false, Error("INTEGRITY_MISMATCH", "stored content is incomplete")
	}
	return found, nil
}

// Resolve only searches the authenticated writer's idempotency namespace.
func (s *Store) Resolve(key, label string) (*Object, error) {
	if key == "" || len(key) > 256 {
		return nil, Error("INVALID_PARAMS", "idempotencyKey is required (maximum 256 bytes)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Workspace != nil && label == s.Workspace.Label {
		if o, err := s.workspaceResolve(key, label); err != nil || o != nil {
			return o, err
		}
	}
	x, err := s.read()
	if err != nil {
		return nil, err
	}
	id := x.Keys[label+"\x00"+key]
	for _, o := range x.Objects {
		if o.ID == id && o.ClientLabel == label {
			return &o, nil
		}
	}
	return nil, nil
}

type ContentChunk struct {
	ID            string `json:"id"`
	SHA256        string `json:"sha256"`
	SizeBytes     int64  `json:"sizeBytes"`
	Offset        int64  `json:"offset"`
	NextOffset    int64  `json:"nextOffset"`
	EOF           bool   `json:"eof"`
	ContentBase64 string `json:"contentBase64"`
}

// Content is an immutable, bounded range. Never exposes a local pathname.
func (s *Store) Content(id, scope string, offset int64, limit int) (ContentChunk, error) {
	if s.Workspace != nil && recordID.MatchString(id) {
		limit = min(limit, ChunkBytes)
	}
	if offset < 0 || limit < 1 || limit > ChunkBytes {
		return ContentChunk{}, Error("INVALID_PARAMS", "invalid content range")
	}
	if s.Workspace != nil && recordID.MatchString(id) && (scope == "" || scope == s.Workspace.Label) {
		o, b, err := s.workspaceGet(id, offset, limit)
		if err != nil {
			return ContentChunk{}, err
		}
		next := offset + int64(len(b))
		return ContentChunk{o.ID, o.SHA256, o.SizeBytes, offset, next, next == o.SizeBytes, base64.StdEncoding.EncodeToString(b)}, nil
	}
	// Serialize with delete/GC so the selected object remains readable during the range.
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, b, ok, err := s.legacyGet(id, scope, offset, limit); ok {
		if err != nil {
			return ContentChunk{}, err
		}
		next := offset + int64(len(b))
		return ContentChunk{id, o.SHA256, o.SizeBytes, offset, next, next == o.SizeBytes, base64.StdEncoding.EncodeToString(b)}, nil
	}
	o, err := s.privateShow(id, scope)
	if err != nil {
		return ContentChunk{}, err
	}
	if scope != "" && o.ClientLabel != scope {
		return ContentChunk{}, Error("NOT_FOUND", "object not found")
	}
	if offset > o.SizeBytes {
		return ContentChunk{}, Error("INVALID_PARAMS", "offset exceeds object size")
	}
	path, err := s.Path(o)
	if err != nil {
		return ContentChunk{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return ContentChunk{}, err
	}
	defer f.Close()
	size := min(int64(limit), o.SizeBytes-offset)
	b := make([]byte, size)
	if _, err = f.ReadAt(b, offset); err != nil && !(err == io.EOF && size == 0) {
		return ContentChunk{}, Error("INTEGRITY_MISMATCH", "stored content is incomplete")
	}
	next := offset + size
	return ContentChunk{o.ID, o.SHA256, o.SizeBytes, offset, next, next == o.SizeBytes, base64.StdEncoding.EncodeToString(b)}, nil
}

// Resolve returns only the caller's task; URLs and submitted metadata stay private.
func (s *Imports) Resolve(key, label string) (*ImportStatus, error) {
	if key == "" || len(key) > 256 {
		return nil, Error("INVALID_PARAMS", "idempotencyKey is required (maximum 256 bytes)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if j.Label == label && j.Request.IdempotencyKey == key {
			if j.Identity != s.identity(label) {
				return nil, Error("IMPORT_UNAVAILABLE", "client credentials changed")
			}
			status := j.Status
			return &status, nil
		}
	}
	return nil, nil
}
