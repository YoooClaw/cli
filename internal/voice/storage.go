package voice

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	OK                 bool     `json:"ok"`
	Received           int      `json:"received"`
	Ingested           int      `json:"ingested"`
	Deduped            int      `json:"deduped"`
	Invalid            int      `json:"invalid"`
	Failed             int      `json:"failed"`
	SkippedHistoryDays int      `json:"skippedHistoryDays,omitempty"`
	ChangedDates       []string `json:"-"`
}

type appendFile interface {
	Stat() (os.FileInfo, error)
	ReadAt(b []byte, off int64) (int, error)
	Write(b []byte) (int, error)
	Sync() error
	Close() error
}

// Storage 负责向 profile/voice/audio-jsonl/YYYY-MM-DD.jsonl 串行追加口述历史，
// 并按 voice_id 做幂等去重，确保与 Repository 读取契约完全一致。
type Storage struct {
	hashSeed    maphash.Seed
	historyDir  string
	ingestMu    sync.Mutex   // Serializes daemon uploads and owns the ID cache.
	viewMu      sync.RWMutex // Protects only opening a snapshot or committing a day file.
	openHistory func(string) (*os.File, error)
	seenByDate  map[string]*dayIDCache
	openAppend  func(path string) (appendFile, error)
}

// NewStorage 构造口述历史写入存储；dir 为 profile 的 voice 根目录。
func NewStorage(dir string) *Storage {
	return &Storage{
		hashSeed:    maphash.MakeSeed(),
		openHistory: os.Open,
		historyDir:  filepath.Join(dir, historyDirName),
		seenByDate:  map[string]*dayIDCache{},
	}
}

// HistoryDir 返回每日 JSONL 历史目录路径（voice/audio-jsonl）。
func (s *Storage) HistoryDir() string {
	return s.historyDir
}

// WithReadView 在读锁内取得资产快照，与日文件提交互斥，可与历史查重扫描并行。
// 回调内不得调用其他 Storage 方法，且需自行关闭打开的句柄。
func (s *Storage) WithReadView(read func() error) error {
	s.viewMu.RLock()
	defer s.viewMu.RUnlock()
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
	if ended, err := time.Parse(time.RFC3339Nano, endedAt); err != nil || ended.Before(started) {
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

	unique := make([]parsedIngestItem, 0, len(items))
	copies := make(map[string]int)
	for _, raw := range items {
		parsed, ok := parseIngestItem(raw)
		if !ok {
			result.Invalid++
			continue
		}
		id := parsed.item.VoiceID
		if copies[id] == 0 {
			unique = append(unique, parsed)
		}
		copies[id]++
	}
	if len(unique) == 0 {
		return result
	}
	s.ingestMu.Lock()
	defer s.ingestMu.Unlock()
	existing, err := s.findHistoryIDs(copies)
	if err != nil {
		result.OK = false
		result.Failed = len(items) - result.Invalid
		return result
	}

	result.SkippedHistoryDays = len(existing.unavailable)

	type dayBatch struct {
		newItems []storedHistoryItem
		count    int
	}
	days := make(map[string]*dayBatch)
	for _, parsed := range unique {
		id := parsed.item.VoiceID
		date, found := existing.dates[id]
		if !found {
			date = parsed.date
			if existing.unavailable[date] {
				result.Failed += copies[id]
				continue
			}
		}
		batch := days[date]
		if batch == nil {
			batch = &dayBatch{}
			days[date] = batch
		}
		batch.count += copies[id]
		if !found {
			batch.newItems = append(batch.newItems, parsed.item)
		}
	}

	for _, date := range slices.Sorted(maps.Keys(days)) {
		batch := days[date]
		if err := s.appendDayLocked(date, batch.newItems, existing.files[date]); err != nil {
			result.Failed += batch.count
			continue
		}
		result.Deduped += batch.count - len(batch.newItems)
		result.Ingested += len(batch.newItems)
		if len(batch.newItems) > 0 {
			result.ChangedDates = append(result.ChangedDates, date)
		}
	}
	result.OK = result.Failed == 0
	return result
}

func (s *Storage) dayPath(date string) string {
	return filepath.Join(s.historyDir, date+".jsonl")
}

// Capture can append through a different file handle. Never truncate shared history.
// A retry must sync even a duplicate before acknowledging a previously failed write.
func (s *Storage) appendDayLocked(date string, items []storedHistoryItem, before os.FileInfo) error {
	if before == nil && len(items) == 0 {
		return os.ErrNotExist
	}
	var buf bytes.Buffer
	for _, item := range items {
		encoded, err := json.Marshal(item)
		if err != nil {
			return err
		}
		buf.Write(encoded)
		buf.WriteByte('\n')
	}
	lines := buf.Bytes()

	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	if err := fsutil.EnsureDir(s.historyDir, fsutil.DirMode); err != nil {
		return err
	}
	path := s.dayPath(date)
	open := s.openAppend
	if open == nil {
		open = func(p string) (appendFile, error) {
			flags := os.O_RDWR | os.O_APPEND
			if before == nil {
				flags |= os.O_CREATE | os.O_EXCL
			}
			return os.OpenFile(p, flags, fsutil.SecretFileMode)
		}
	}
	f, err := open(path)
	if err != nil {
		return err
	}
	return writeAndSync(f, lines, before)
}

func writeAndSync(f appendFile, lines []byte, before os.FileInfo) (err error) {
	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	// A change between the ID lookup and opening the destination requires a
	// fresh lookup. A retry can then recognize the other writer's IDs.
	if before == nil && info.Size() != 0 || before != nil && (!os.SameFile(before, info) ||
		before.Size() != info.Size() || !before.ModTime().Equal(info.ModTime())) {
		return os.ErrInvalid
	}
	if info.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], info.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			lines = append([]byte{'\n'}, lines...)
		}
	}
	if len(lines) > 0 {
		n, err := f.Write(lines)
		if n > 0 && n < len(lines) && lines[n-1] != '\n' {
			// Isolate a torn tail from the next independent Capture append.
			_, _ = f.Write([]byte{'\n'})
		}
		if err != nil {
			return err
		}
		if n != len(lines) {
			return io.ErrShortWrite
		}
	}
	return f.Sync()
}
