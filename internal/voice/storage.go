package voice

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/YoooClaw/cli/internal/fsutil"
)

// Payload 是 POST /voice-history 的批量上报请求体。
// Items 保持原始 JSON 切片，使单条格式异常只计入 invalid 而不阻断同批正常记录。
type Payload struct {
	Items []json.RawMessage `json:"items"`
}

// IngestResult 是单次批量口述上报的统计回执。
type IngestResult struct {
	OK           bool     `json:"ok"`
	Received     int      `json:"received"`
	Ingested     int      `json:"ingested"`
	Deduped      int      `json:"deduped"`
	Invalid      int      `json:"invalid"`
	Failed       int      `json:"failed"`
	ChangedDates []string `json:"-"`
}

type dayIDCache struct {
	size    int64
	modTime int64
	ids     map[string]struct{}
}

type appendFile interface {
	Stat() (os.FileInfo, error)
	ReadAt(b []byte, off int64) (int, error)
	Write(b []byte) (int, error)
	Truncate(size int64) error
	Sync() error
	Close() error
}

// Storage 负责向 profile/voice/audio-jsonl/YYYY-MM-DD.jsonl 串行追加口述历史，
// 并按 voice_id 做幂等去重，确保与 Repository 读取契约完全一致。
type Storage struct {
	dir        string
	historyDir string
	mu         sync.Mutex
	seenByDate map[string]*dayIDCache
	openAppend func(path string) (appendFile, error)
}

// NewStorage 构造口述历史写入存储；dir 为 profile 的 voice 根目录。
func NewStorage(dir string) *Storage {
	return &Storage{
		dir:        dir,
		historyDir: filepath.Join(dir, historyDirName),
		seenByDate: map[string]*dayIDCache{},
	}
}

// HistoryDir 返回每日 JSONL 历史目录路径（voice/audio-jsonl）。
func (s *Storage) HistoryDir() string {
	return s.historyDir
}

// WithReadView 在写锁下协调只读资产快照获取，避免与并发追加混读。
// 回调内不得调用其他 Storage 方法，且需自行关闭打开的句柄。
func (s *Storage) WithReadView(read func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return read()
}

type storedHistoryItem struct {
	VoiceID           string  `json:"voice_id"`
	StartedAt         string  `json:"started_at"`
	EndedAt           string  `json:"ended_at"`
	TimezoneOffsetMin int     `json:"timezone_offset_min"`
	DurationMS        int64   `json:"duration_ms"`
	Platform          string  `json:"platform"`
	AppID             *string `json:"app_id"`
	AppName           *string `json:"app_name"`
	WindowTitle       *string `json:"window_title"`
	Text              string  `json:"text"`
	Language          *string `json:"language"`
	CharCount         int64   `json:"char_count"`
	ResultStatus      string  `json:"result_status"`
	AudioRelPath      *string `json:"audio_rel_path"`
}

type rawIngestItem struct {
	VoiceID           *string `json:"voice_id"`
	StartedAt         *string `json:"started_at"`
	EndedAt           *string `json:"ended_at"`
	TimezoneOffsetMin *int    `json:"timezone_offset_min"`
	DurationMS        *int64  `json:"duration_ms"`
	Platform          *string `json:"platform"`
	AppID             *string `json:"app_id"`
	AppName           *string `json:"app_name"`
	WindowTitle       *string `json:"window_title"`
	Text              *string `json:"text"`
	Language          *string `json:"language"`
	CharCount         *int64  `json:"char_count"`
	ResultStatus      *string `json:"result_status"`
}

type parsedIngestItem struct {
	date string
	item storedHistoryItem
}

func parseIngestItem(raw json.RawMessage) (parsedIngestItem, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return parsedIngestItem{}, false
	}
	var in rawIngestItem
	if err := json.Unmarshal(trimmed, &in); err != nil {
		return parsedIngestItem{}, false
	}
	if in.VoiceID == nil || in.StartedAt == nil || in.EndedAt == nil ||
		in.TimezoneOffsetMin == nil || in.DurationMS == nil ||
		in.Platform == nil || in.Text == nil || in.CharCount == nil || in.ResultStatus == nil {
		return parsedIngestItem{}, false
	}
	voiceID := strings.TrimSpace(*in.VoiceID)
	if voiceID == "" || len(voiceID) > 256 {
		return parsedIngestItem{}, false
	}
	startedAt := strings.TrimSpace(*in.StartedAt)
	endedAt := strings.TrimSpace(*in.EndedAt)
	started, err := time.Parse(time.RFC3339Nano, startedAt)
	if err != nil {
		return parsedIngestItem{}, false
	}
	if _, err := time.Parse(time.RFC3339Nano, endedAt); err != nil {
		return parsedIngestItem{}, false
	}
	tzOffset := *in.TimezoneOffsetMin
	if tzOffset < -840 || tzOffset > 840 {
		return parsedIngestItem{}, false
	}
	if *in.DurationMS < 0 || *in.CharCount < 0 {
		return parsedIngestItem{}, false
	}
	platform := strings.TrimSpace(*in.Platform)
	status := strings.TrimSpace(*in.ResultStatus)
	if platform == "" || status == "" {
		return parsedIngestItem{}, false
	}

	date := started.In(time.FixedZone("", tzOffset*60)).Format("2006-01-02")
	return parsedIngestItem{
		date: date,
		item: storedHistoryItem{
			VoiceID:           voiceID,
			StartedAt:         startedAt,
			EndedAt:           endedAt,
			TimezoneOffsetMin: tzOffset,
			DurationMS:        *in.DurationMS,
			Platform:          platform,
			AppID:             in.AppID,
			AppName:           in.AppName,
			WindowTitle:       in.WindowTitle,
			Text:              *in.Text,
			Language:          in.Language,
			CharCount:         *in.CharCount,
			ResultStatus:      status,
			AudioRelPath:      nil,
		},
	}, true
}

// Ingest 逐条校验并按采集本地日追加写入 JSONL；同 voice_id 幂等去重，单条格式错计入 Invalid。
func (s *Storage) Ingest(items []json.RawMessage) IngestResult {
	result := IngestResult{
		OK:       true,
		Received: len(items),
	}
	if len(items) == 0 {
		return result
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	grouped := map[string][]storedHistoryItem{}
	dateOrder := make([]string, 0, 4)
	batchSeen := map[string]map[string]struct{}{}

	for _, raw := range items {
		parsed, ok := parseIngestItem(raw)
		if !ok {
			result.Invalid++
			continue
		}
		existing, err := s.loadDayIDsLocked(parsed.date)
		if err != nil {
			result.Failed++
			continue
		}
		if _, dup := existing[parsed.item.VoiceID]; dup {
			result.Deduped++
			continue
		}
		inBatch := batchSeen[parsed.date]
		if inBatch == nil {
			inBatch = map[string]struct{}{}
			batchSeen[parsed.date] = inBatch
		}
		if _, dup := inBatch[parsed.item.VoiceID]; dup {
			result.Deduped++
			continue
		}
		inBatch[parsed.item.VoiceID] = struct{}{}
		if _, exists := grouped[parsed.date]; !exists {
			dateOrder = append(dateOrder, parsed.date)
		}
		grouped[parsed.date] = append(grouped[parsed.date], parsed.item)
	}

	sort.Strings(dateOrder)
	for _, date := range dateOrder {
		pending := grouped[date]
		committed, err := s.appendDayLocked(date, pending)
		if err != nil {
			result.Failed += len(pending)
			continue
		}
		if committed > 0 {
			result.Ingested += committed
			result.ChangedDates = append(result.ChangedDates, date)
		}
	}

	result.OK = result.Failed == 0
	return result
}

func (s *Storage) dayPath(date string) string {
	return filepath.Join(s.historyDir, date+".jsonl")
}

func (s *Storage) loadDayIDsLocked(date string) (map[string]struct{}, error) {
	path := s.dayPath(date)
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		delete(s.seenByDate, date)
		return map[string]struct{}{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	modNano := info.ModTime().UnixNano()
	if cached := s.seenByDate[date]; cached != nil && cached.size == info.Size() && cached.modTime == modNano {
		return cached.ids, nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	ids := map[string]struct{}{}
	lines := bytes.Split(raw, []byte{'\n'})
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		lines = lines[:len(lines)-1]
	}
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var item sourceHistoryItem
		if json.Unmarshal(line, &item) == nil && validSourceHistory(&item) {
			ids[item.VoiceID] = struct{}{}
		}
	}
	s.seenByDate[date] = &dayIDCache{size: info.Size(), modTime: modNano, ids: ids}
	return ids, nil
}

func (s *Storage) appendDayLocked(date string, items []storedHistoryItem) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	var buf bytes.Buffer
	for _, item := range items {
		encoded, err := json.Marshal(item)
		if err != nil {
			return 0, err
		}
		buf.Write(encoded)
		buf.WriteByte('\n')
	}
	lines := buf.Bytes()

	if err := fsutil.EnsureDir(s.historyDir, fsutil.DirMode); err != nil {
		return 0, err
	}
	path := s.dayPath(date)
	open := s.openAppend
	if open == nil {
		open = func(p string) (appendFile, error) {
			return os.OpenFile(p, os.O_CREATE|os.O_RDWR|os.O_APPEND, fsutil.SecretFileMode)
		}
	}
	f, err := open(path)
	if err != nil {
		return 0, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	initialSize := info.Size()
	if initialSize > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], initialSize-1); err != nil {
			return 0, err
		}
		if last[0] != '\n' {
			lines = append([]byte{'\n'}, lines...)
		}
	}

	n, writeErr := f.Write(lines)
	var syncErr error
	if writeErr != nil || n != len(lines) {
		// Roll back a partial/torn write so subsequent retries cannot resurrect a duplicate line.
		_ = f.Truncate(initialSize)
	} else {
		syncErr = f.Sync()
		if syncErr != nil {
			// Roll back un-synced bytes so retries never treat failed-sync rows as durably persisted.
			_ = f.Truncate(initialSize)
		}
	}
	closed = true
	closeErr := f.Close()

	if writeErr != nil {
		delete(s.seenByDate, date)
		return 0, writeErr
	}
	if n != len(lines) {
		delete(s.seenByDate, date)
		return 0, io.ErrShortWrite
	}
	if syncErr != nil {
		delete(s.seenByDate, date)
		return 0, syncErr
	}
	if closeErr != nil {
		delete(s.seenByDate, date)
		return 0, closeErr
	}

	// Update per-day ID cache to match the new file stat so subsequent writes avoid full re-reads.
	if newInfo, statErr := os.Stat(path); statErr == nil {
		cached := s.seenByDate[date]
		if cached == nil {
			cached = &dayIDCache{ids: map[string]struct{}{}}
			s.seenByDate[date] = cached
		}
		for _, item := range items {
			cached.ids[item.VoiceID] = struct{}{}
		}
		cached.size = newInfo.Size()
		cached.modTime = newInfo.ModTime().UnixNano()
	} else {
		delete(s.seenByDate, date)
	}
	return len(items), nil
}
