package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rawJSON(s string) json.RawMessage { return json.RawMessage(s) }

func TestStorageIngestMultiDateAndReadableByRepository(t *testing.T) {
	dir := t.TempDir()
	store := NewStorage(dir)

	items := []json.RawMessage{
		rawJSON(`{"id":99,"voice_id":"v-dec-1","started_at":"2026-12-01T15:49:12+08:00","ended_at":"2026-12-01T15:49:15+08:00","timezone_offset_min":480,"duration_ms":3000,"platform":"macos","app_id":"com.tencent.xinWeChat","app_name":"WeChat","window_title":"工作群","text":"今天同步口述历史","language":"zh","char_count":8,"result_status":"success","audio_rel_path":"audio/2026/12/local.wav"}`),
		rawJSON(`{"voice_id":"v-utc-cross","started_at":"2026-11-30T16:30:00Z","ended_at":"2026-11-30T16:30:02Z","timezone_offset_min":480,"duration_ms":2000,"platform":"windows","app_id":"Code.exe","app_name":"Code","window_title":null,"text":"跨零点按本地日分片","language":"zh","char_count":9,"result_status":"success","audio_rel_path":null}`),
		rawJSON(`{"voice_id":"v-nov-30","started_at":"2026-11-30T09:00:00+08:00","ended_at":"2026-11-30T09:00:01+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","app_id":"com.apple.Notes","app_name":"Notes","window_title":"备忘","text":"昨天那条","language":"zh","char_count":4,"result_status":"success"}`),
	}
	res := store.Ingest(items)
	if !res.OK || res.Received != 3 || res.Ingested != 3 || res.Deduped != 0 || res.Invalid != 0 || res.Failed != 0 {
		t.Fatalf("unexpected ingest result: %+v", res)
	}
	if len(res.ChangedDates) != 2 || res.ChangedDates[0] != "2026-11-30" || res.ChangedDates[1] != "2026-12-01" {
		t.Fatalf("unexpected changed dates: %+v", res.ChangedDates)
	}

	// Cross-midnight UTC 2026-11-30T16:30:00Z with +08:00 belongs to 2026-12-01.jsonl.
	repo, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer repo.Close()

	list, err := repo.List(context.Background(), Query{})
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("got %d items, want 3", len(list))
	}
	for _, item := range list {
		if item.HasAudio || item.AudioPath != nil {
			t.Fatalf("expected text-only without audio_rel_path, got: %+v", item)
		}
	}
	shown, err := repo.Show(context.Background(), "v-dec-1")
	if err != nil || shown.Text != "今天同步口述历史" || shown.AppName != "WeChat" {
		t.Fatalf("Show mismatch: %+v %v", shown, err)
	}
	apps, err := repo.Apps(context.Background(), Query{})
	if err != nil || len(apps) != 3 {
		t.Fatalf("Apps mismatch: %+v %v", apps, err)
	}
}

func TestStorageDedupAndExternalFileChange(t *testing.T) {
	dir := t.TempDir()
	store := NewStorage(dir)

	line1 := `{"voice_id":"v-1","started_at":"2026-12-01T10:00:00+08:00","ended_at":"2026-12-01T10:00:02+08:00","timezone_offset_min":480,"duration_ms":2000,"platform":"macos","app_id":"a","app_name":"A","window_title":null,"text":"hello","language":"en","char_count":5,"result_status":"success"}`
	line2 := `{"voice_id":"v-2","started_at":"2026-12-01T10:05:00+08:00","ended_at":"2026-12-01T10:05:02+08:00","timezone_offset_min":480,"duration_ms":2000,"platform":"macos","app_id":"a","app_name":"A","window_title":null,"text":"world","language":"en","char_count":5,"result_status":"success"}`

	// Duplicate inside the same batch.
	res1 := store.Ingest([]json.RawMessage{rawJSON(line1), rawJSON(line1)})
	if !res1.OK || res1.Ingested != 1 || res1.Deduped != 1 {
		t.Fatalf("in-batch dedup failed: %+v", res1)
	}
	// Repeat call dedupes against persisted IDs.
	res2 := store.Ingest([]json.RawMessage{rawJSON(line1)})
	if !res2.OK || res2.Ingested != 0 || res2.Deduped != 1 || len(res2.ChangedDates) != 0 {
		t.Fatalf("repeat dedup failed: %+v", res2)
	}

	// Simulate an external writer (e.g. co-located Capture) appending v-2 directly without trailing newline.
	dayPath := filepath.Join(dir, historyDirName, "2026-12-01.jsonl")
	f, err := os.OpenFile(dayPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line2 + "\n" + `{"truncated":`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// Storage must notice external size change, dedupe v-2, and safely terminate half-line before writing v-3.
	line3 := `{"voice_id":"v-3","started_at":"2026-12-01T10:10:00+08:00","ended_at":"2026-12-01T10:10:02+08:00","timezone_offset_min":480,"duration_ms":2000,"platform":"macos","app_id":"a","app_name":"A","window_title":null,"text":"third","language":"en","char_count":5,"result_status":"success"}`
	res3 := store.Ingest([]json.RawMessage{rawJSON(line2), rawJSON(line3)})
	if !res3.OK || res3.Ingested != 1 || res3.Deduped != 1 {
		t.Fatalf("external change dedup/append failed: %+v", res3)
	}

	repo, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	list, err := repo.List(context.Background(), Query{})
	if err != nil || len(list) != 3 {
		t.Fatalf("expected 3 unique items after half-line recovery, got %d err=%v", len(list), err)
	}
}

func TestStorageSkipsInvalidItemsAndIngestsValidSiblings(t *testing.T) {
	dir := t.TempDir()
	store := NewStorage(dir)

	valid := `{"voice_id":"v-good","started_at":"2026-12-01T11:00:00+08:00","ended_at":"2026-12-01T11:00:01+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","app_id":"a","app_name":"A","window_title":null,"text":"ok","language":"zh","char_count":2,"result_status":"success"}`
	items := []json.RawMessage{
		rawJSON(valid),
		rawJSON(`null`),
		rawJSON(`123`),
		rawJSON(`{"voice_id":"","started_at":"2026-12-01T11:00:00+08:00","ended_at":"2026-12-01T11:00:01+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","text":"x","char_count":1,"result_status":"success"}`),
		rawJSON(`{"voice_id":"v-bad-time","started_at":"not-a-time","ended_at":"2026-12-01T11:00:01+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","text":"x","char_count":1,"result_status":"success"}`),
		rawJSON(`{"voice_id":"v-neg","started_at":"2026-12-01T11:00:00+08:00","ended_at":"2026-12-01T11:00:01+08:00","timezone_offset_min":480,"duration_ms":-1,"platform":"macos","text":"x","char_count":1,"result_status":"success"}`),
		rawJSON(`{"voice_id":"v-wrong-type","started_at":"2026-12-01T11:00:00+08:00","ended_at":"2026-12-01T11:00:01+08:00","timezone_offset_min":480,"duration_ms":"bad","platform":"macos","text":"x","char_count":1,"result_status":"success"}`),
	}
	res := store.Ingest(items)
	if !res.OK || res.Received != 7 || res.Ingested != 1 || res.Invalid != 6 || res.Failed != 0 {
		t.Fatalf("unexpected partial invalid result: %+v", res)
	}
}

type faultAppendFile struct {
	*os.File
	shortWrite bool
	syncErr    error
	closeErr   error
	synced     bool
}

func (f *faultAppendFile) Write(b []byte) (int, error) {
	if f.shortWrite && len(b) > 1 {
		return f.File.Write(b[:len(b)-1])
	}
	return f.File.Write(b)
}

func (f *faultAppendFile) Sync() error {
	f.synced = true
	if f.syncErr != nil {
		return f.syncErr
	}
	return f.File.Sync()
}

func (f *faultAppendFile) Close() error {
	err := f.File.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

func TestStorageFailsReceiptOnSyncCloseOrShortWriteError(t *testing.T) {
	line1 := `{"voice_id":"v-dur-1","started_at":"2026-12-01T12:00:00+08:00","ended_at":"2026-12-01T12:00:01+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","text":"one","char_count":3,"result_status":"success"}`
	line2 := `{"voice_id":"v-dur-2","started_at":"2026-12-01T12:01:00+08:00","ended_at":"2026-12-01T12:01:01+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","text":"two","char_count":3,"result_status":"success"}`
	batch := []json.RawMessage{rawJSON(line1), rawJSON(line2)}

	cases := []struct {
		name       string
		shortWrite bool
		syncErr    error
		closeErr   error
		wantSynced bool
	}{
		{name: "sync error blocks ok receipt", syncErr: errors.New("sync failed"), wantSynced: true},
		{name: "close error blocks ok receipt even after full write", closeErr: errors.New("close failed"), wantSynced: true},
		{name: "short write blocks ok receipt", shortWrite: true, wantSynced: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			store := NewStorage(dir)
			var lastFile *faultAppendFile
			store.openAppend = func(p string) (appendFile, error) {
				raw, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
				if err != nil {
					return nil, err
				}
				lastFile = &faultAppendFile{
					File:       raw,
					shortWrite: tc.shortWrite,
					syncErr:    tc.syncErr,
					closeErr:   tc.closeErr,
				}
				return lastFile, nil
			}

			res := store.Ingest(batch)
			if res.OK || res.Failed != 2 || res.Ingested != 0 || len(res.ChangedDates) != 0 {
				t.Fatalf("expected failed receipt, got %+v", res)
			}
			if lastFile == nil || lastFile.synced != tc.wantSynced {
				t.Fatalf("synced=%v want %v", lastFile != nil && lastFile.synced, tc.wantSynced)
			}

			// Recover normal file IO: retry succeeds cleanly without duplicating any already-written rows.
			store.openAppend = nil
			retry := store.Ingest(batch)
			if !retry.OK || retry.Failed != 0 || retry.Ingested+retry.Deduped != 2 {
				t.Fatalf("retry after recovery failed: %+v", retry)
			}
			repo, err := Open(context.Background(), dir)
			if err != nil {
				t.Fatal(err)
			}
			list, err := repo.List(context.Background(), Query{})
			if err != nil || len(list) != 2 {
				t.Fatalf("expected 2 deduplicated items after recovery, got %d err=%v", len(list), err)
			}
		})
	}
}

func TestStoragePersistentSyncFailureNeverReportsSuccessOnRetry(t *testing.T) {
	dir := t.TempDir()
	line := `{"voice_id":"v-persist-sync-fail","started_at":"2026-12-01T12:10:00+08:00","ended_at":"2026-12-01T12:10:01+08:00","timezone_offset_min":480,"duration_ms":1000,"platform":"macos","text":"must-sync","char_count":9,"result_status":"success"}`
	batch := []json.RawMessage{rawJSON(line)}

	syncCalls := 0
	failingOpen := func(p string) (appendFile, error) {
		raw, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
		if err != nil {
			return nil, err
		}
		return &countingSyncFailFile{File: raw, onSync: func() error {
			syncCalls++
			return errors.New("persistent sync failure")
		}}, nil
	}

	store := NewStorage(dir)
	store.openAppend = failingOpen

	// Attempt 1 fails.
	res1 := store.Ingest(batch)
	if res1.OK || res1.Failed != 1 || res1.Deduped != 0 || syncCalls != 1 {
		t.Fatalf("attempt 1 unexpected: res=%+v syncCalls=%d", res1, syncCalls)
	}
	// Attempt 2 on same Storage must still call Sync and fail (never dedupe un-synced row).
	res2 := store.Ingest(batch)
	if res2.OK || res2.Failed != 1 || res2.Deduped != 0 || syncCalls != 2 {
		t.Fatalf("attempt 2 unexpected: res=%+v syncCalls=%d", res2, syncCalls)
	}
	// Attempt 3 on a brand new Storage instance must also call Sync and fail.
	recreated := NewStorage(dir)
	recreated.openAppend = failingOpen
	res3 := recreated.Ingest(batch)
	if res3.OK || res3.Failed != 1 || res3.Deduped != 0 || syncCalls != 3 {
		t.Fatalf("attempt 3 (new Storage) unexpected: res=%+v syncCalls=%d", res3, syncCalls)
	}

	// Once Sync recovers, ingest succeeds cleanly.
	recreated.openAppend = nil
	res4 := recreated.Ingest(batch)
	// The original append is already present. Only the successful re-sync confirms it.
	if !res4.OK || res4.Ingested != 0 || res4.Deduped != 1 || res4.Failed != 0 {
		t.Fatalf("attempt 4 (recovered) unexpected: res=%+v", res4)
	}
}

type countingSyncFailFile struct {
	*os.File
	onSync func() error
}

func (f *countingSyncFailFile) Sync() error { return f.onSync() }

func historyUpload(id string, offset int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"voice_id":%q,"started_at":"2026-12-01T20:00:00Z","ended_at":"2026-12-01T20:00:01Z","timezone_offset_min":%d,"duration_ms":1000,"platform":"macos","text":"test","char_count":4,"result_status":"success"}`, id, offset))
}

func TestStorageRetainsIndependentAppendsAndRecognizesRetries(t *testing.T) {
	for _, failSync := range []bool{false, true} {
		t.Run(fmt.Sprintf("syncFailure=%t", failSync), func(t *testing.T) {
			dir := t.TempDir()
			store := NewStorage(dir)
			if result := store.Ingest([]json.RawMessage{historyUpload("first", 0)}); result.Ingested != 1 {
				t.Fatal(result)
			}
			store.openAppend = func(path string) (appendFile, error) {
				f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0600)
				if err != nil {
					return nil, err
				}
				return &countingSyncFailFile{File: f, onSync: func() error {
					other, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = fmt.Fprintln(other, string(historyUpload("capture", 0))); err != nil {
						t.Fatal(err)
					}
					if err = other.Sync(); err != nil {
						t.Fatal(err)
					}
					if err = other.Close(); err != nil {
						t.Fatal(err)
					}
					if failSync {
						return errors.New("injected sync failure")
					}
					return f.Sync()
				}}, nil
			}
			if result := store.Ingest([]json.RawMessage{historyUpload("daemon", 0)}); result.OK == failSync {
				t.Fatal(result)
			}
			store.openAppend = nil
			// Both IDs remain committed only once, even when a retry reports a different local date.
			retry := store.Ingest([]json.RawMessage{historyUpload("capture", 480), historyUpload("daemon", 0)})
			if !retry.OK || retry.Deduped != 2 || retry.Ingested != 0 {
				t.Fatal(retry)
			}
			repo, err := Open(context.Background(), dir)
			if err != nil {
				t.Fatal(err)
			}
			items, err := repo.List(context.Background(), Query{})
			if err != nil || len(items) != 3 {
				t.Fatalf("history=%v err=%v", items, err)
			}
		})
	}
}

func TestStorageDeduplicatesUnterminatedTailAndAcrossDates(t *testing.T) {
	dir := t.TempDir()
	store := NewStorage(dir)
	if err := os.MkdirAll(store.HistoryDir(), 0700); err != nil {
		t.Fatal(err)
	}
	path := store.dayPath("2026-12-01")
	if err := os.WriteFile(path, historyUpload("tail", 0), 0600); err != nil {
		t.Fatal(err)
	}
	r := store.Ingest([]json.RawMessage{historyUpload("tail", 480)})
	if !r.OK || r.Deduped != 1 || r.Ingested != 0 {
		t.Fatal(r)
	}
	tail, err := os.ReadFile(path)
	if err != nil || string(tail) != string(historyUpload("tail", 0))+"\n" {
		t.Fatalf("tail=%q, err=%v", tail, err)
	}
	r = store.Ingest([]json.RawMessage{historyUpload("once", 0), historyUpload("once", 480)})
	if !r.OK || r.Deduped != 1 || r.Ingested != 1 {
		t.Fatal(r)
	}
	r = NewStorage(dir).Ingest([]json.RawMessage{historyUpload("once", 480)})
	if !r.OK || r.Deduped != 1 || r.Ingested != 0 {
		t.Fatal(r)
	}
	if _, err := os.Stat(store.dayPath("2026-12-02")); !os.IsNotExist(err) {
		t.Fatalf("unexpected additional day: %v", err)
	}
}

func TestStorageRejectsReversedTime(t *testing.T) {
	row := strings.Replace(string(historyUpload("time", 0)), "20:00:01Z", "19:00:01Z", 1)
	if r := NewStorage(t.TempDir()).Ingest([]json.RawMessage{json.RawMessage(row)}); r.Invalid != 1 || r.Ingested != 0 {
		t.Fatal(r)
	}
}
