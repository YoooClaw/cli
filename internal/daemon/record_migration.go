package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime"

	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/relay"
)

// Only a local operator may publish historical private uploads into Context.
// Use the daemon's normal store locks and never start a background worker.
func (s *server) handleRecordMigration(w http.ResponseWriter, r *http.Request, auth authResult, store *data.Store) {
	if (auth.authKind != "local" && auth.authKind != "gateway-token") ||
		r.Header.Get("Origin") != "" || r.Header.Get(relay.InternalHTTPHeader) != "" || !isLoopbackRemote(r) {
		writeJSON(w, 403, errBody(errs.CodeUnauthorized, "Context migration is only available to the local CLI"))
		return
	}
	dir := recordWorkspaceDir(s.cfg)
	if runtime.GOOS != "linux" || dir == "" {
		writeJSON(w, 409, errBody("YOOOCLAW_DATA_MIGRATION_UNAVAILABLE", "Context migration requires an enabled Linux workspace"))
		return
	}
	if !s.recordMigrationActive.CompareAndSwap(false, true) {
		writeJSON(w, 409, errBody("YOOOCLAW_DATA_MIGRATION_BUSY", "A Context migration is already running"))
		return
	}
	defer s.recordMigrationActive.Store(false)
	set := s.snapshotCreds()
	if len(set.Entries) != 1 || set.Entries[0].Key == "" || set.Entries[0].Label == "" {
		writeJSON(w, 409, errBody("YOOOCLAW_DATA_MIGRATION_UNAVAILABLE", "Context migration requires exactly one configured account"))
		return
	}
	entry := set.Entries[0]
	store.Workspace = &data.Workspace{Dir: dir, Label: entry.Label, Identity: dataIdentity(entry.Label, entry.Key, s.cfg), Cache: s.recordCache}
	opts := data.RecordMigration{Current: func() bool {
		entries := s.snapshotCreds().Entries
		return len(entries) == 1 && entries[0] == entry && store.Workspace.Identity == s.dataImportIdentity(entry.Label)
	}}
	// Old single-key "default" inline objects have no identity journal.
	// Only accept records newer than this user's unchanged credential file.
	if entry.Source == "file" && set.Location != "" {
		if info, err := os.Lstat(set.Location); err == nil && info.Mode().IsRegular() {
			opts.BoundSince = credentialChangeTime(info)
		}
	}
	result, err := store.MigrateRecords(r.Context(), opts)
	if errors.Is(err, data.ErrMigrationOwnerChanged) || errors.Is(err, context.Canceled) {
		writeJSON(w, 409, errBody("YOOOCLAW_DATA_MIGRATION_INTERRUPTED", "Migration interrupted or workspace owner changed. Check the original account and profile before retrying"))
		return
	}
	if err != nil {
		writeJSON(w, 500, errBody("YOOOCLAW_DATA_MIGRATION_FAILED", "Cannot migrate records. Check the workspace and data index"))
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok": result.Status == "completed", "status": result.Status, "moved": result.Moved, "copied": result.Copied,
		"recovered": result.Recovered, "failed": result.Failed, "reasons": result.Reasons, "queued": result.Queued,
	})
}
