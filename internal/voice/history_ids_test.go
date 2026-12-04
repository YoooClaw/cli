package voice

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIngestIsolatesUnreadableDay(t *testing.T) {
	s := NewStorage(t.TempDir())
	if r := s.Ingest([]json.RawMessage{historyUpload("existing", 0)}); r.Ingested != 1 {
		t.Fatal(r)
	}
	bad := s.dayPath("2026-12-01")
	s.openHistory = func(path string) (*os.File, error) {
		if path == bad {
			return nil, os.ErrPermission
		}
		return os.Open(path)
	}
	r := s.Ingest([]json.RawMessage{historyUpload("blocked", 0), historyUpload("new", 480)})
	if r.OK || r.SkippedHistoryDays != 1 || r.Failed != 1 || r.Ingested != 1 || r.Deduped != 0 {
		t.Fatal(r)
	}
	r = s.Ingest([]json.RawMessage{historyUpload("another", 480)})
	if !r.OK || r.SkippedHistoryDays != 1 || r.Failed != 0 || r.Ingested != 1 {
		t.Fatal(r)
	}
	s.openHistory = os.Open
	r = s.Ingest([]json.RawMessage{historyUpload("existing", 480), historyUpload("blocked", 0), historyUpload("new", 480)})
	if !r.OK || r.SkippedHistoryDays != 0 || r.Ingested != 1 || r.Deduped != 2 {
		t.Fatal(r)
	}
}

func TestIngestFailsWhenHistoryDirectoryCannotBeListed(t *testing.T) {
	s := NewStorage(t.TempDir())
	if err := os.WriteFile(s.HistoryDir(), nil, 0600); err != nil {
		t.Fatal(err)
	}
	r := s.Ingest([]json.RawMessage{historyUpload("new", 0), rawJSON("null")})
	if r.OK || r.Failed != 1 || r.Invalid != 1 || r.Ingested != 0 || r.SkippedHistoryDays != 0 {
		t.Fatal(r)
	}
}

func TestHistoryScanAllowsReadViewAndSerializesUploads(t *testing.T) {
	s := NewStorage(t.TempDir())
	if r := s.Ingest([]json.RawMessage{historyUpload("existing", 0)}); r.Ingested != 1 {
		t.Fatal(r)
	}
	scanning, resume := make(chan struct{}), make(chan struct{})
	first := true
	s.openHistory = func(path string) (*os.File, error) {
		if first {
			first = false
			close(scanning)
			<-resume
		}
		return os.Open(path)
	}
	results := make(chan IngestResult, 2)
	upload := func() { results <- s.Ingest([]json.RawMessage{historyUpload("same", 480)}) }
	go upload()
	select {
	case <-scanning:
	case r := <-results:
		t.Fatalf("expected a cold history scan, got %+v", r)
	case <-time.After(5 * time.Second):
		close(resume)
		t.Fatal("history scan did not start")
	}
	go upload()
	viewDone := make(chan error, 1)
	go func() {
		viewDone <- s.WithReadView(func() error {
			_, err := os.Stat(s.dayPath("2026-12-01"))
			return err
		})
	}()
	select {
	case err := <-viewDone:
		close(resume)
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(resume)
		t.Fatal("a history scan blocked the asset snapshot")
	}
	a, b := <-results, <-results
	if !a.OK || !b.OK || a.Ingested+b.Ingested != 1 || a.Deduped+b.Deduped != 1 {
		t.Fatalf("%+v %+v", a, b)
	}
}

func TestDedupOnlyDoesNotRecreateDeletedDay(t *testing.T) {
	s := NewStorage(t.TempDir())
	if r := s.Ingest([]json.RawMessage{historyUpload("existing", 0)}); r.Ingested != 1 {
		t.Fatal(r)
	}
	found, err := s.findHistoryIDs(map[string]int{"existing": 1})
	if err != nil {
		t.Fatal(err)
	}
	date := found.dates["existing"]
	if date != "2026-12-01" || found.files[date] == nil {
		t.Fatal(found)
	}
	path := s.dayPath(date)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, before := range []os.FileInfo{found.files[date], nil} {
		if err := s.appendDayLocked(date, nil, before); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("append error=%v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("day recreated: %v", err)
		}
	}
}

func TestGrowingDayFilterRetainsEarlierIDs(t *testing.T) {
	s := NewStorage(t.TempDir())
	if r := s.Ingest([]json.RawMessage{historyUpload("first", 0)}); r.Ingested != 1 {
		t.Fatal(r)
	}
	date := "2026-12-01"
	if _, err := s.findHistoryIDs(map[string]int{"missing": 1}); err != nil {
		t.Fatal(err)
	}
	initialWords := len(s.seenByDate[date].bits)
	f, err := os.OpenFile(s.dayPath(date), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		if _, err := fmt.Fprintln(f, string(historyUpload(fmt.Sprintf("extra-%d", i), 0))); err != nil {
			f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	found, err := s.findHistoryIDs(map[string]int{"first": 1, "extra-99": 1})
	if err != nil || found.dates["first"] != date || found.dates["extra-99"] != date || len(s.seenByDate[date].bits) <= initialWords {
		t.Fatalf("resized lookup: %+v, err=%v", found, err)
	}
	// A subsequent lookup goes through the resized filter with an unchanged file.
	found, err = s.findHistoryIDs(map[string]int{"first": 1})
	if err != nil || found.dates["first"] != date {
		t.Fatal(found, err)
	}
}

func BenchmarkHistoryBatchLookup(b *testing.B) {
	s := NewStorage(b.TempDir())
	if err := os.MkdirAll(s.HistoryDir(), 0700); err != nil {
		b.Fatal(err)
	}
	for day := 1; day <= 30; day++ {
		date := fmt.Sprintf("2026-11-%02d", day)
		f, err := os.Create(s.dayPath(date))
		if err != nil {
			b.Fatal(err)
		}
		w := bufio.NewWriter(f)
		for i := 0; i < 1000; i++ {
			line := strings.ReplaceAll(string(historyUpload(fmt.Sprintf("%s-%d", date, i), 0)), "2026-12-01", date)
			if _, err := fmt.Fprintln(w, line); err != nil {
				b.Fatal(err)
			}
		}
		if err := w.Flush(); err != nil {
			b.Fatal(err)
		}
		if err := f.Close(); err != nil {
			b.Fatal(err)
		}
	}
	wanted := make(map[string]int)
	for i := range 256 {
		wanted[fmt.Sprintf("new-%d", i)] = 1
	}
	if _, err := s.findHistoryIDs(wanted); err != nil {
		b.Fatal(err)
	}
	reads := 0
	s.openHistory = func(path string) (*os.File, error) {
		reads++
		return os.Open(path)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		found, err := s.findHistoryIDs(wanted)
		if err != nil || len(found.dates) != 0 || len(found.unavailable) != 0 {
			b.Fatal(found, err)
		}
	}
	b.ReportMetric(float64(reads)/float64(b.N), "files-read/op")
}
