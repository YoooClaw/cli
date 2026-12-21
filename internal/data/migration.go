package data

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/clientlabel"
)

var ErrMigrationOwnerChanged = errors.New("record migration binding changed")

// RecordMigration is run by the desktop daemon, never by a list request.
type RecordMigration struct {
	// Shared labels alone don't prove ownership of an earlier inline write.
	BoundSince time.Time
	Current    func() bool
}

type MigrationResult struct {
	Moved, Copied, Recovered, Failed int
	Reasons                          map[string]int
	RetryAt                          time.Time
}

type recordMover struct {
	*Store
	upload   *Uploads
	cfg      RecordMigration
	ctx      context.Context
	x        index
	result   MigrationResult
	fatal    error
	reserved int64
}

// Take locks in the upload commit order. Yield both for bulk I/O and
// between records, and reload the index after yielding to another writer.
func (m *recordMover) lock()   { m.upload.mu.Lock(); m.mu.Lock() }
func (m *recordMover) unlock() { m.mu.Unlock(); m.upload.mu.Unlock() }
func (m *recordMover) current() bool {
	return m.ctx.Err() == nil && (m.cfg.Current == nil || m.cfg.Current())
}

func (m *recordMover) persist() error {
	m.fatal = m.save(m.x)
	return m.fatal
}

func (m *recordMover) load() error {
	if !m.current() {
		return context.Canceled
	}
	x, err := m.read()
	if err != nil {
		return err
	}
	if x.Migration == nil && m.x.Migration != nil {
		return errors.New("record migration state lost")
	}
	if st := x.Migration; st != nil {
		if !st.matches(m.Workspace) {
			return ErrMigrationOwnerChanged
		}
		if st.Queue == nil || st.Failed == nil || st.Pending == nil {
			return errors.New("invalid record migration state")
		}
		switch st.Status {
		case "running", "completed", "completed_with_errors":
		default:
			return errors.New("invalid record migration status")
		}
	}
	m.x = x
	return nil
}

func (m *recordMover) plan() ([]string, error) {
	m.lock()
	defer m.unlock()
	if err := m.load(); err != nil {
		return nil, err
	}
	st := m.x.Migration
	if st == nil {
		st = &migrationState{Owner: m.Workspace.Identity, Label: m.Workspace.Label, Directory: m.Workspace.Dir,
			Status: "running", Queue: map[string]bool{}, Failed: map[string]migrationFailure{}, Pending: map[string]migrationIntent{}}
		m.x.Migration = st
		imports := map[string]bool{}
		for k, id := range m.x.Keys {
			if strings.HasPrefix(k, recordKey(st.Label, "oss-import:")) {
				imports[id] = true
			}
		}
		for _, o := range m.x.Objects {
			if !imports[o.ID] {
				st.enqueue(o, "")
			}
		}
		for _, b := range m.x.Invalid {
			st.Failed[invalidID(b)] = migrationFailure{Reason: "invalid_record"}
		}
		if err := m.persist(); err != nil {
			return nil, err
		}
	}
	if st.complete() {
		return nil, nil
	}
	now := time.Now()
	ids := make(map[string]bool)
	for id := range st.Queue {
		ids[id] = true
	}
	for id := range st.Pending {
		ids[id] = true
	}
	for id, f := range st.Failed {
		if !f.RetryAt.IsZero() && !now.Before(f.RetryAt) {
			ids[id] = true
		} else {
			delete(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	// Prioritize crash recovery, then files which can be moved without copying.
	refs := map[string]int{}
	for _, o := range m.x.Objects {
		refs[o.BlobPath]++
	}
	var recovery, move, copyIDs []string
	for id := range ids {
		if st.protects(id) {
			recovery = append(recovery, id)
			delete(ids, id)
		}
	}
	for _, o := range m.x.Objects {
		if !ids[o.ID] {
			continue
		}
		delete(ids, o.ID)
		if refs[o.BlobPath] == 1 {
			move = append(move, o.ID)
		} else {
			copyIDs = append(copyIDs, o.ID)
		}
	}
	for id := range ids {
		recovery = append(recovery, id)
	}
	sort.Strings(recovery)
	return append(append(recovery, move...), copyIDs...), nil
}

func (s *Store) MigrateRecords(ctx context.Context, cfg RecordMigration) (MigrationResult, error) {
	if s.Workspace == nil || s.Workspace.Identity == "" || s.Workspace.Label == "" {
		return MigrationResult{}, errors.New("unbound record workspace")
	}
	m := recordMover{Store: s, upload: NewUploads(s), ctx: ctx, cfg: cfg}
	ids, err := m.plan()
	if err != nil {
		return m.result, err
	}
	for _, id := range ids {
		m.lock()
		err = m.process(id)
		m.unlock()
		if err != nil {
			return m.result, err
		}
	}
	m.lock()
	defer m.unlock()
	if err := m.load(); err != nil {
		return m.result, err
	}
	st := m.x.Migration
	status := "completed"
	if len(st.Failed) > 0 {
		status = "completed_with_errors"
		m.result.Failed = len(st.Failed)
		m.result.Reasons = map[string]int{}
		for _, f := range st.Failed {
			m.result.Reasons[f.Reason]++
			if !f.RetryAt.IsZero() && (m.result.RetryAt.IsZero() || f.RetryAt.Before(m.result.RetryAt)) {
				m.result.RetryAt = f.RetryAt
			}
		}
	}
	if len(st.Queue) > 0 {
		status = "running"
	}
	if st.Status != status {
		st.Status = status
		err = m.persist()
	}
	if err == nil && m.Workspace.Cache != nil {
		m.Workspace.Cache.migrated.Store(status == "completed")
	}
	return m.result, err
}

type itemFailure string

func (f itemFailure) Error() string { return string(f) }

const (
	ownership    itemFailure = "unverified_owner"
	uncertain    itemFailure = "unconfirmed_publication"
	mismatch     itemFailure = "invalid_content"
	insufficient itemFailure = "insufficient_space"
	conflict     itemFailure = "receipt_conflict"
)

func (m *recordMover) process(id string) error {
	if err := m.load(); err != nil {
		return err
	}
	err := m.migrate(id)
	if m.fatal != nil {
		return m.fatal
	}
	if !m.current() {
		return context.Canceled
	}
	st := m.x.Migration
	delete(st.Queue, id)
	if err != nil {
		f := st.Failed[id]
		f.Phase = "prepare"
		if st.protects(id) {
			f.Phase = "publish"
			if _, exists := m.x.object(id); !exists {
				f.Phase = "cleanup"
			}
		}
		f.Attempts++
		f.RetryAt = time.Time{}
		var kind itemFailure
		if errors.As(err, &kind) {
			f.Reason = string(kind)
		} else if os.IsNotExist(err) {
			f.Reason = "missing"
		} else {
			f.Reason = "io"
		}
		// Don't keep a worker spinning on corrupt data or ambiguous publication.
		if kind == insufficient || kind == "" && f.Attempts <= 3 {
			f.RetryAt = time.Now().Add(time.Minute << min(6, f.Attempts-1))
		}
		st.Failed[id] = f
	} else {
		delete(st.Failed, id)
		delete(st.Pending, id)
	}
	return m.persist()
}

func (m *recordMover) requestKey(o Object) (string, error) {
	key := m.x.requestKey(o)
	if strings.HasPrefix(key, "oss-import:") {
		return "", ownership
	}
	if strings.HasPrefix(key, "upload:") {
		j, err := m.upload.read(strings.TrimPrefix(key, "upload:"), o.ClientLabel, m.Workspace.Identity)
		if err != nil || j.Workspace || j.Request.Source != RecordSource || j.Request.SHA256 != o.SHA256 || j.Request.SizeBytes != o.SizeBytes {
			return "", ownership
		}
		// The object may be durable just before the commit journal was written.
		if j.Status.State == "uploading" {
			path, err := m.Path(o)
			if err != nil {
				return "", mismatch
			}
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() != o.SizeBytes {
				return "", mismatch
			}
			j.Status.State = "succeeded"
			j.Status.ObjectID = o.ID
			j.Status.Offset = o.SizeBytes
			j.Status.UpdatedAt = time.Now()
			if err = m.upload.save(j); err != nil {
				return "", err
			}
		}
		if j.Status.State != "succeeded" || j.Status.ObjectID != o.ID {
			return "", conflict
		}
		key = j.Request.IdempotencyKey
	} else if clientlabel.Shared(o.ClientLabel) && (m.cfg.BoundSince.IsZero() || o.CreatedAt.Before(m.cfg.BoundSince)) {
		return "", ownership
	}
	return recordKey(o.ClientLabel, key), nil
}

func (m *recordMover) migrate(id string) error {
	st := m.x.Migration
	o, exists := m.x.object(id)
	p, pending := st.Pending[id]
	if !exists && !pending {
		return nil // removed before publication
	}
	if exists && (o.Source != RecordSource || o.ClientLabel != st.Label) {
		return ownership
	}
	if !pending && m.Config.RetentionDays != nil && *m.Config.RetentionDays > 0 {
		return itemFailure("private_retention")
	}
	if pending && (!hashRE.MatchString(p.Hash) || !safeRecord(p.Name) || !uuidRE.MatchString(id) ||
		(exists && (p.Hash != o.SHA256 || p.Size != o.SizeBytes)) || p.Target == (fileIdentity{}) ||
		(p.Key != "" && !strings.HasPrefix(p.Key, st.Label+"\x00"))) {
		return uncertain
	}
	if !pending {
		key, err := m.requestKey(o)
		if err != nil {
			return err
		}
		p = migrationIntent{Key: key, Hash: o.SHA256, Size: o.SizeBytes}
	}
	r, err := m.Workspace.root(!pending)
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := m.readReceipts(r)
	if err != nil {
		return err
	}
	if pending {
		done, err := m.recover(r, id, o, p, w)
		if done || err != nil {
			return err
		}
		if !exists {
			return uncertain
		}
		delete(st.Pending, id)
		p = migrationIntent{Key: p.Key, Hash: o.SHA256, Size: o.SizeBytes}
	}
	if _, ok := w.Legacy[id]; ok {
		return uncertain
	}
	path := filepath.Join(m.Dir, filepath.FromSlash(o.BlobPath))
	if err = rejectSymlink(m.Dir, path); err != nil {
		return err
	}
	src, err := os.OpenRoot(sourceDir(m.Dir, p.Hash))
	if err != nil {
		return err
	}
	defer src.Close()
	f, info, err := openRecord(src, p.Hash)
	if err != nil {
		return err
	}
	defer f.Close()
	if info.Size() != o.SizeBytes {
		return mismatch
	}
	p.Source = migrationFileID(info)
	if p.Source == (fileIdentity{}) {
		return fmt.Errorf("missing file identity")
	}
	if _, ok := w.Keys[p.Key]; ok && p.Key != "" {
		current, err := m.receipt(r, w, p.Key)
		if err != nil || current == nil || current.SHA256 != p.Hash {
			return conflict
		}
		fi, err := r.Lstat(current.Name)
		if err != nil {
			return err
		}
		p.Name = current.Name
		p.Target = migrationFileID(fi)
		st.Pending[id] = p
		if err = m.persist(); err != nil {
			return err
		}
		return m.finish(r, id, *current, p, w)
	}
	return m.publish(r, src, f, info, o, p, w)
}
