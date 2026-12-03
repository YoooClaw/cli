package assets

import (
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func voiceLine(id, startedAt, text string) string {
	at, _ := time.Parse(time.RFC3339Nano, startedAt)
	_, offset := at.Zone()
	return fmt.Sprintf(
		`{"id":99,"voice_id":%q,"started_at":%q,"ended_at":%q,"timezone_offset_min":%d,"duration_ms":2500,"platform":"macos","app_id":"com.tencent.xinWeChat","app_name":"WeChat","window_title":"项目群","text":%q,"language":"zh","char_count":%d,"result_status":"success","audio_rel_path":"audio/2026/12/local.wav"}`,
		id, startedAt, startedAt, offset/60, text, len([]rune(text)),
	)
}

func TestVoiceHistoryPaginationProjectionAndTruncation(t *testing.T) {
	s := fixture(t)
	put(t, s, "voice-history", "2026-12-01.jsonl", []byte(strings.Join([]string{
		voiceLine("v-day1-1", "2026-12-01T09:00:00+08:00", "第一条"),
		voiceLine("v-day1-2", "2026-12-01T10:00:00+08:00", strings.Repeat("字", 9000)),
		`{"voice_id":"","started_at":"2026-12-01T10:05:00+08:00","ended_at":"2026-12-01T10:05:02+08:00","duration_ms":2000,"char_count":2,"text":"旧行","audio_rel_path":"audio/2026/12/legacy-stem.wav"}`,
		`{"voice_id":"bad-time","started_at":"invalid","ended_at":"2026-12-01T10:00:00+08:00","duration_ms":1000,"char_count":1,"text":"bad"}`,
	}, "\n")+"\n"+`{"incomplete":`))
	put(t, s, "voice-history", "2026-11-30.jsonl", []byte(voiceLine("v-day0-1", "2026-11-30T18:00:00+08:00", "昨天口述")+"\n"))

	page1 := get(t, s, "voice-history", url.Values{"limit": {"2"}})
	if len(page1.Items) != 2 || page1.NextCursor == nil {
		t.Fatalf("page1 unexpected: count=%d cursor=%v", len(page1.Items), page1.NextCursor)
	}
	if warning(page1, "INCOMPLETE_TAIL_SKIPPED") != 1 || warning(page1, "INVALID_RECORD_SKIPPED") != 1 {
		t.Fatalf("expected tail & invalid warnings, got: %+v", page1.Warnings)
	}
	if str(page1.Items[0].Data, "voiceId") != "legacy-stem" || str(page1.Items[1].Data, "voiceId") != "v-day1-2" {
		t.Fatalf("unexpected reverse order: %+v %+v", page1.Items[0].Data, page1.Items[1].Data)
	}
	if page1.Items[1].Data["audio_rel_path"] != nil || page1.Items[1].Data["id"] != nil {
		t.Fatalf("unexpected leaked local fields: %+v", page1.Items[1].Data)
	}
	if len([]rune(str(page1.Items[1].Data, "text"))) != 8192 || len(page1.Items[1].TruncatedFields) != 1 || page1.Items[1].TruncatedFields[0] != "text" {
		t.Fatalf("text truncation failed: len=%d truncated=%v", len([]rune(str(page1.Items[1].Data, "text"))), page1.Items[1].TruncatedFields)
	}

	page2 := get(t, s, "voice-history", nextValues(page1, 2))
	if len(page2.Items) != 1 || str(page2.Items[0].Data, "voiceId") != "v-day1-1" || page2.NextCursor == nil {
		t.Fatalf("page2 unexpected: %+v", page2)
	}

	page3 := get(t, s, "voice-history", nextValues(page2, 2))
	if len(page3.Items) != 1 || str(page3.Items[0].Data, "voiceId") != "v-day0-1" || *page3.Items[0].StorageDate != "2026-11-30" || page3.NextCursor != nil {
		t.Fatalf("page3 unexpected: %+v", page3)
	}

	assertError(t, s, "voice-history", url.Values{"limit": {"101"}}, "INVALID_PARAMS", 400)
}

func TestVoiceHistoryOrdersAcrossDevicesAndPages(t *testing.T) {
	const kind = "voice-history"
	s := fixture(t)
	// Dec 2 at UTC+14 overlaps Dec 1 at UTC−8. The two tie records represent the same instant.
	path := put(t, s, kind, "2026-12-02.jsonl", []byte(strings.Join([]string{
		voiceLine("latest", "2026-12-02T15:00:00Z", ""),
		voiceLine("tie-a", "2026-12-02T04:00:00+14:00", ""),
		voiceLine("oldest", "2026-12-02T01:00:00+14:00", ""),
	}, "\n")+"\n"))
	put(t, s, kind, "2026-12-01.jsonl", []byte(strings.Join([]string{
		voiceLine("middle", "2026-12-01T05:00:00-08:00", ""),
		voiceLine("tie-z", "2026-12-01T06:00:00-08:00", ""),
	}, "\n")+"\n"))

	first := get(t, s, kind, url.Values{"limit": {"1"}})
	if len(first.Items) != 1 || first.Items[0].Data["voiceId"] != "latest" {
		t.Fatal(first)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(voiceLine("backfill", "2026-12-02T03:00:00+14:00", "") + "\n")
	if closeErr := f.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	// The cursor must also retain its original order after in-memory index eviction.
	s.voiceOrders = nil
	collect := func(page Response) []string {
		var ids []string
		for n := 0; n < 20; n++ {
			for _, it := range page.Items {
				ids = append(ids, it.Data["voiceId"].(string))
			}
			if page.NextCursor == nil {
				return ids
			}
			page = get(t, s, kind, nextValues(page, 2))
		}
		t.Fatal("cursor failed to reach end")
		return nil
	}
	if ids := collect(first); !slices.Equal(ids, []string{"latest", "tie-z", "tie-a", "middle", "oldest"}) {
		t.Fatal(ids)
	}
	if ids := collect(get(t, s, kind, nil)); !slices.Equal(ids, []string{"latest", "tie-z", "tie-a", "middle", "backfill", "oldest"}) {
		t.Fatal(ids)
	}
}

func TestVoiceHistoryScansLargeDayBeforeEmittingItems(t *testing.T) {
	const kind = "voice-history"
	s := fixture(t)
	var data strings.Builder
	text := strings.Repeat("x", 200_000)
	for i := 25; i >= 0; i-- {
		data.WriteString(voiceLine(fmt.Sprintf("v-%02d", i), fmt.Sprintf("2026-12-02T10:%02d:00Z", i), text))
		data.WriteByte('\n')
	}
	put(t, s, kind, "2026-12-02.jsonl", []byte(data.String()))
	page := get(t, s, kind, url.Values{"limit": {"3"}})
	if len(page.Items) != 0 || page.NextCursor == nil || warning(page, "SCAN_BUDGET_REACHED") != 1 {
		t.Fatalf("cold scan = %d items, warnings %v", len(page.Items), page.Warnings)
	}
	count := 0
	for i := 0; i < 20 && page.NextCursor != nil; i++ {
		page = get(t, s, kind, nextValues(page, 5))
		for _, it := range page.Items {
			if want := fmt.Sprintf("v-%02d", 25-count); it.Data["voiceId"] != want {
				t.Fatalf("got %v, want %v", it.Data["voiceId"], want)
			}
			count++
		}
	}
	if count != 26 || page.NextCursor != nil {
		t.Fatalf("read %d/26 records", count)
	}
}

func TestVoiceHistoryOrdersOversizedPlaceholderByStart(t *testing.T) {
	const kind = "voice-history"
	s := fixture(t)
	put(t, s, kind, "2026-12-02.jsonl", []byte(strings.Join([]string{
		voiceLine("afternoon", "2026-12-02T15:00:00Z", ""),
		voiceLine("morning", "2026-12-02T09:00:00Z", ""),
		voiceLine("noon", "2026-12-02T12:00:00Z", strings.Repeat("x", ScanLimit+LineLimit)),
	}, "\n")+"\n"))
	p := get(t, s, kind, nil)
	if p.NextCursor == nil || len(p.Items) != 0 {
		t.Fatalf("expected incomplete scan, got %d items", len(p.Items))
	}
	p = get(t, s, kind, nextValues(p, 10))
	if len(p.Items) != 3 || p.Items[0].Data["voiceId"] != "afternoon" || p.Items[1].Status != "oversized" || p.Items[2].Data["voiceId"] != "morning" || p.NextCursor != nil {
		t.Fatalf("oversized row lost its chronological position: %+v", p)
	}
}

func TestVoiceSummaryUsesListTieBreakAndLegacyDefaults(t *testing.T) {
	s, stores := summaryFixture(t)
	const day = "2026-12-02"
	const stamp = day + "T12:00:00Z"
	legacy := fmt.Sprintf(`{"audio_rel_path":"audio/z.wav","started_at":%q,"ended_at":%q}`, stamp, stamp)
	put(t, s, "voice-history", day+".jsonl", []byte(legacy+"\n"+voiceLine("a", stamp, "")+"\n"))
	page := get(t, s, "voice-history", nil)
	summary := getSummary(t, s, stores, url.Values{"date": {day}, "types": {"voice-history"}}).Assets["voice-history"]
	if len(page.Items) != 2 || summary.Count == nil || *summary.Count != 2 || summary.Latest == nil {
		t.Fatalf("page=%+v summary=%+v", page, summary)
	}
	for _, it := range []Item{page.Items[0], *summary.Latest} {
		if it.Data["voiceId"] != "z" || it.Data["text"] != "" || fmt.Sprint(it.Data["durationMs"]) != "0" || fmt.Sprint(it.Data["charCount"]) != "0" {
			t.Fatal(it)
		}
	}
}

func TestVoiceIndexLimitNeverReturnsPartialOrder(t *testing.T) {
	s := fixture(t)
	const date = "2026-12-02"
	put(t, s, "voice-history", date+".jsonl", []byte(voiceLine("new", date+"T12:00:00Z", "")+"\n"))
	// Seed an almost full cached index and advance through the normal list entry point.
	run, e := s.openVoiceDay(dayFile{date, date + ".jsonl"}, voicePosition{})
	if e != nil {
		t.Fatal(e)
	}
	run.snap.file.Close()
	run.order.idBytes = voiceOrderLimit - 1
	for range 2 {
		assertError(t, s, "voice-history", nil, "SOURCE_TOO_LARGE", 503)
	}
}
