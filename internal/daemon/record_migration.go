package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/YoooClaw/cli/internal/data"
)

// Coalesce startup, credential reload and late legacy commits. No goroutine
// or polling timer survives a completed migration.
func (s *server) startRecordMigration() func() {
	if runtime.GOOS != "linux" {
		return func() {}
	}
	if s.recordCache == nil {
		s.recordCache = new(data.RecordCache)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var wg sync.WaitGroup
	var timer *time.Timer
	var running, again bool
	s.wakeRecordMigration = func() {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil || s.recordCache.MigrationComplete() {
			return
		}
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		if running {
			again = true
			return
		}
		running = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				retry := s.migrateRecords(ctx)
				mu.Lock()
				if ctx.Err() == nil && again {
					again = false
					mu.Unlock()
					continue
				}
				running = false
				if ctx.Err() == nil && !retry.IsZero() {
					timer = time.AfterFunc(max(time.Second, time.Until(retry)), s.wakeRecordMigration)
				}
				mu.Unlock()
				return
			}
		}()
	}
	s.wakeRecordMigration()
	return func() {
		mu.Lock()
		cancel()
		if timer != nil {
			timer.Stop()
		}
		mu.Unlock()
		wg.Wait()
	}
}

func (s *server) migrateRecords(ctx context.Context) time.Time {
	set := s.snapshotCreds()
	if len(set.Entries) != 1 {
		return time.Time{}
	}
	entry := set.Entries[0]
	if entry.Label == "" || entry.Key == "" {
		return time.Time{}
	}
	store := s.dataStore()
	s.bindRecordWorkspace(store, authResult{authKind: "relay-api-key", clientLabel: entry.Label})
	if store.Workspace == nil || store.Workspace.Identity == "" {
		return time.Time{}
	}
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
	result, err := store.MigrateRecords(ctx, opts)
	if errors.Is(err, context.Canceled) {
		return time.Time{}
	}
	if errors.Is(err, data.ErrMigrationOwnerChanged) {
		s.logger.Warn("[context-migration] paused: desktop binding changed")
		return time.Time{}
	}
	if err != nil {
		s.logger.Warn("[context-migration] paused: workspace binding or index unavailable")
		return time.Now().Add(5 * time.Minute)
	}
	if result.Moved+result.Copied+result.Recovered+result.Failed > 0 {
		s.logger.Info(fmt.Sprintf("[context-migration] moved=%d copied=%d recovered=%d failed=%d reasons=%v", result.Moved, result.Copied, result.Recovered, result.Failed, result.Reasons))
	}
	return result.RetryAt
}
