// Package recording 读取/写入录音索引（recordings/index.json）与状态事件流
// （recordings/state/events.jsonl）。
package recording

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/diagnostics"
	"github.com/YoooClaw/cli/internal/fsutil"
)

const (
	SourceMobileApp  = "mobile_app"
	SourceCaptureApp = "capture_app"
	// SourceAll selects both stores for read and export methods. It is a query
	// selector only and is never persisted on an entry.
	SourceAll             = "all"
	audioDirName          = "audio"
	transcriptDataDirName = "transcript-data"
	transcriptsDirName    = "transcripts"
	summariesDirName      = "summaries"
	indexFileName         = "index.json"
)

// Logger 是存储/同步层依赖的最小日志接口。
type Logger interface {
	Info(string)
	Warn(string)
	Error(string)
}

// Marker 是录音关键点标记。
type Marker struct {
	Extra       map[string]json.RawMessage `json:"-"`
	Index       int                        `json:"index"`
	TimestampMS float64                    `json:"timestamp_ms"`
}

const (
	RecordingTypeNormal = "normal"
	RecordingTypeCall   = "call"
)

// Metadata 是录音元数据（index.json entry.metadata）。
type Metadata struct {
	Extra           map[string]json.RawMessage `json:"-"`
	Name            string                     `json:"name"`
	DurationSec     float64                    `json:"duration_sec"`
	DurationDisplay string                     `json:"duration_display"`
	FileSizeDisplay string                     `json:"file_size_display,omitempty"`
	CreatedAt       string                     `json:"created_at"`
	Status          string                     `json:"transfer_status,omitempty"`
	Location        any                        `json:"location,omitempty"`
	OssAudioURL     string                     `json:"oss_audio_url"`
	OssSrtURL       string                     `json:"oss_srt_url,omitempty"`
	Markers         []Marker                   `json:"markers,omitzero"` // omitzero：保留 [] 与缺省的区别（迁移包按此区分）
	// RecordingType 只在请求显式携带时写入。nil 表示未提供（历史数据或
	// update 省略），读取时按 normal 输出；空串及其他值在写入入口拒绝。
	RecordingType *string `json:"recording_type,omitempty"`
}

// NormalizeRecordingType 返回对外展示的类型；缺失或历史空值按 normal 兼容。
func NormalizeRecordingType(value *string) string {
	if value == nil || strings.TrimSpace(*value) == "" {
		return RecordingTypeNormal
	}
	return *value
}

// ValidateRecordingType 校验显式传入的类型；nil 表示未提供，保留已有值。
func ValidateRecordingType(value *string) error {
	if value == nil {
		return nil
	}
	if *value == RecordingTypeNormal || *value == RecordingTypeCall {
		return nil
	}
	return errors.New("recording_type must be normal or call")
}

const (
	ExportStatePreparing = "preparing"
	ExportStateUploading = "uploading"
	ExportStateReady     = "ready"
	ExportStateFailed    = "failed"
	ExportStateExpired   = "expired"

	maxExportHistory = 8
)

// ExportRecord is one export attempt. Signed URLs and STS credentials are
// intentionally absent: they are short-lived and live in memory only.
type ExportRecord struct {
	ExportID      string               `json:"exportId"`
	RequestID     string               `json:"requestId"`
	ScopeKey      string               `json:"scopeKey"`
	State         string               `json:"state"`
	CreatedAt     string               `json:"createdAt"`
	UpdatedAt     string               `json:"updatedAt"`
	SourceVersion string               `json:"sourceVersion,omitempty"`
	TaskID        string               `json:"taskId,omitempty"`
	ObjectKey     string               `json:"objectKey,omitempty"`
	SizeBytes     int64                `json:"sizeBytes,omitempty"`
	SHA256        string               `json:"sha256,omitempty"`
	FileName      string               `json:"fileName,omitempty"`
	MimeType      string               `json:"mimeType,omitempty"`
	ErrorCode     string               `json:"errorCode,omitempty"`
	ErrorMessage  string               `json:"errorMessage,omitempty"`
	ErrorScope    string               `json:"errorScope,omitempty"`
	ErrorSource   string               `json:"errorSource,omitempty"`
	Retryable     bool                 `json:"retryable,omitempty"`
	Audio         *ExportAudioIdentity `json:"audio,omitempty"`
}

// ExportAudioIdentity is the cheap file identity used to detect source
// replacement without hashing a multi-gigabyte file on every status query.
type ExportAudioIdentity struct {
	Device  uint64 `json:"device,omitempty"`
	Inode   uint64 `json:"inode,omitempty"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
}

// Entry 是一条录音索引项。
type Entry struct {
	LegacyCaptureDeleted    bool   `json:"legacyCaptureDeleted,omitempty"`
	LegacyCapture           bool   `json:"legacyCapture,omitempty"`
	LegacyCaptureTranscript string `json:"legacyCaptureTranscript,omitempty"`
	// ContextRevision is populated only for the committed-content callback.
	ContextRevision    string                     `json:"-"`
	ResultExtra        map[string]json.RawMessage `json:"resultExtra,omitempty"`
	SummaryData        *ResultSummary             `json:"summaryData,omitempty"`
	OssTaskID          string                     `json:"ossTaskId,omitempty"`
	ID                 string                     `json:"id"`
	SourceType         string                     `json:"sourceType,omitempty"`
	ClientLabel        string                     `json:"clientLabel,omitempty"`
	Metadata           Metadata                   `json:"metadata"`
	Status             string                     `json:"status"`
	AudioStatus        string                     `json:"audioStatus,omitempty"`
	AudioSourceURL     string                     `json:"audioSourceUrl,omitempty"`
	AudioFile          string                     `json:"audioFile,omitempty"`
	SrtFile            string                     `json:"srtFile,omitempty"`
	TranscriptDataFile string                     `json:"transcriptDataFile,omitempty"`
	TranscriptFile     string                     `json:"transcriptFile,omitempty"`
	SummaryFile        string                     `json:"summaryFile,omitempty"`
	Title              string                     `json:"title,omitempty"`
	LastError          string                     `json:"lastError,omitempty"`
	// ErrorCode 是可选的可分类错误；成功或新尝试开始时清除，旧客户端可忽略。
	ErrorCode  string `json:"errorCode,omitempty"`
	IngestedAt string `json:"ingestedAt"`
	UpdatedAt  string `json:"updatedAt"`
	// Transfer 只在经 `yoooclaw transfer import` 迁入的录音上出现，记录原始来源。
	Transfer *TransferMark `json:"transfer,omitempty"`
	// Exports 保留有限次导出尝试；最新一次在末尾。导出不得改写 Entry.UpdatedAt。
	Exports []ExportRecord `json:"exports,omitempty"`
}

// RecordingSource defaults legacy index entries to the mobile source.
func (e Entry) RecordingSource() string {
	if e.SourceType == SourceCaptureApp {
		return SourceCaptureApp
	}
	return SourceMobileApp
}

// TransferMark 记录迁入条目的原始来源（与 phone-notifications 插件字段一致）。
type TransferMark struct {
	Origin   string `json:"origin"`
	RecordID string `json:"recordId"`
}

type indexWrapper struct {
	Recordings []Entry `json:"recordings"`
}

// Storage 是 recordings/ 目录的写侧存储。
type Storage struct {
	backgroundJobs    atomic.Int64
	dir               string
	audioDir          string
	transcriptDataDir string
	transcriptsDir    string
	summariesDir      string
	indexPath         string
	capture           bool
	logger            Logger
	mu                sync.Mutex
	index             indexWrapper
	loadErr           error
	audioLocks        map[string]*sync.Mutex
	// indexStamp 记录 daemon 上次读写 index.json 时的文件身份。写操作前用它
	// 发现外部进程（人工修复、迁移脚本等）对索引的修改，避免用内存快照覆盖。
	indexStamp    indexStamp
	indexStampSet bool
	// writeIndex 是索引原子写边界；测试可注入磁盘错误，生产保持 nil。
	writeIndex func(path string, v any, mode os.FileMode) error
}

type indexStamp struct {
	modTime time.Time
	size    int64
}

// NewStorage 构造录音存储；dir 为 recordings 目录。
func NewStorage(dir string, logger Logger) *Storage {
	return &Storage{
		dir:               dir,
		audioDir:          filepath.Join(dir, audioDirName),
		transcriptDataDir: filepath.Join(dir, transcriptDataDirName),
		transcriptsDir:    filepath.Join(dir, transcriptsDirName),
		summariesDir:      filepath.Join(dir, summariesDirName),
		indexPath:         filepath.Join(dir, indexFileName),
		logger:            logger,
		index:             indexWrapper{Recordings: []Entry{}},
		audioLocks:        map[string]*sync.Mutex{},
	}
}

// NewCaptureStorage uses a separate index and artifact root for Capture uploads.
func NewCaptureStorage(dir string, logger Logger) *Storage {
	s := NewStorage(dir, logger)
	s.capture = true
	return s
}

// Init 准备目录并加载索引。索引损坏时只降级录音域，不阻止 daemon 其他域启动。
func (s *Storage) Init() error {
	for _, dir := range []string{s.audioDir, s.transcriptDataDir, s.transcriptsDir, s.summariesDir} {
		if err := fsutil.EnsureDir(dir, fsutil.DirMode); err != nil {
			// 录音目录不可用时只降级录音域，不阻断其他 daemon 域启动。
			s.loadErr = err
			s.logger.Error(diagnostics.SafeLogText("Recording directory initialization failed; storage degraded: " + err.Error()))
			return nil
		}
	}
	if err := s.loadIndex(); err != nil {
		s.loadErr = err
		s.logger.Error(diagnostics.SafeLogText("Recording index read failed; storage degraded: " + err.Error()))
		return nil
	}
	s.logger.Info("Recording storage initialized: " + s.dir)
	return nil
}

// LoadError 返回启动时发现的录音索引错误；非 nil 时录音域进入降级模式。
func (s *Storage) LoadError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

func (s *Storage) ensureWritableLocked() error {
	if s.loadErr != nil {
		return ErrStorageUnavailable
	}
	return nil
}

// ErrStorageUnavailable 表示录音索引损坏/缺失且有实际资产，录音域拒绝改写。
var ErrStorageUnavailable = errors.New("recording storage unavailable")

// Close 当前无需额外清理。
func (s *Storage) Close() error { return nil }

func (s *Storage) loadIndex() error {
	wrapper, exists, err := readRecordingIndex(s.indexPath)
	if err != nil {
		s.index = indexWrapper{Recordings: []Entry{}}
		return err
	}
	if !exists {
		s.index = indexWrapper{Recordings: []Entry{}}
		if s.hasRecordingAssets() {
			return errors.New("recording index missing but recording assets exist")
		}
		s.rememberIndexStampLocked()
		return nil
	}
	needsRewrite := s.normalizeIndexLocked(&wrapper)
	s.index = wrapper
	s.rememberIndexStampLocked()
	if needsRewrite {
		return s.saveIndexLocked()
	}
	return nil
}

// readRecordingIndex 读取磁盘索引，不修改内存状态。exists=false 表示文件不存在。
func readRecordingIndex(path string) (indexWrapper, bool, error) {
	var wrapper indexWrapper
	exists, err := fsutil.ReadJSON(path, &wrapper)
	if err != nil {
		return indexWrapper{}, false, err
	}
	if !exists {
		return indexWrapper{Recordings: []Entry{}}, false, nil
	}
	if wrapper.Recordings == nil {
		return indexWrapper{}, true, errors.New("invalid recording index")
	}
	return wrapper, true, nil
}

// normalizeIndexLocked 把旧版/异常条目归一到当前语义，返回是否需要写回磁盘。
func (s *Storage) normalizeIndexLocked(wrapper *indexWrapper) bool {
	needsRewrite := false
	now := nowISO()
	for i := range wrapper.Recordings {
		entry := &wrapper.Recordings[i]
		if entry.LegacyCaptureDeleted {
			continue
		}
		// 条目来源由所在索引决定：Capture 索引归一到 capture_app；移动端索引
		// 出现 capture_app 或未知值时清空，由 RecordingSource 回落 mobile_app，
		// 避免列表/状态/事件路由/导出载荷读到与存储位置不符的来源。
		if s.capture {
			if entry.SourceType != SourceCaptureApp {
				entry.SourceType = SourceCaptureApp
				needsRewrite = true
			}
		} else if entry.SourceType != "" && entry.SourceType != SourceMobileApp {
			entry.SourceType = ""
			needsRewrite = true
		}
		durationSec := normalizeDurationSeconds(entry.Metadata.DurationSec)
		durationDisplay := FormatDurationDisplay(durationSec)
		if entry.Metadata.DurationSec != durationSec || entry.Metadata.DurationDisplay != durationDisplay {
			entry.Metadata.DurationSec = durationSec
			entry.Metadata.DurationDisplay = durationDisplay
			needsRewrite = true
		}
		switch wrapper.Recordings[i].Status {
		case "transcribing":
			wrapper.Recordings[i].Status = "transcribe_failed"
			if strings.TrimSpace(wrapper.Recordings[i].LastError) == "" {
				wrapper.Recordings[i].LastError = "Transcription interrupted. Request a new transcription"
			}
			wrapper.Recordings[i].UpdatedAt = now
			needsRewrite = true
		case "syncing_openclaw", "sync_failed":
			// 旧版 recordings.sync 遗留的中间态，sync 已移除，归一到 synced。
			wrapper.Recordings[i].Status = StatusSynced
			wrapper.Recordings[i].UpdatedAt = now
			needsRewrite = true
		}
		if entry.AudioFile != "" {
			audioPath := filepath.Join(s.dir, entry.AudioFile)
			if info, err := os.Stat(audioPath); err == nil && !info.IsDir() {
				display := FormatShortFileSize(info.Size())
				if entry.Metadata.FileSizeDisplay != display {
					entry.Metadata.FileSizeDisplay = display
					needsRewrite = true
				}
				if entry.AudioSourceURL == "" {
					entry.AudioSourceURL = strings.TrimSpace(entry.Metadata.OssAudioURL)
					needsRewrite = true
				}
				if entry.AudioStatus == "" {
					entry.AudioStatus = AudioStatusDownloaded
					needsRewrite = true
				}
			} else {
				// 索引不能继续声称一个不存在的文件可用。保留 OSS URL，
				// recovery 会重新下载。
				entry.AudioFile = ""
				entry.AudioSourceURL = ""
				entry.AudioStatus = AudioStatusPending
				entry.Metadata.FileSizeDisplay = ""
				if strings.TrimSpace(entry.LastError) == "" {
					entry.LastError = "Local audio missing; awaiting download"
				}
				entry.UpdatedAt = now
				needsRewrite = true
			}
		} else if strings.TrimSpace(entry.Metadata.OssAudioURL) != "" && entry.AudioStatus == "" {
			// 兼容旧索引：历史版本会把下载错误清掉，只留下空 audioFile。
			entry.AudioStatus = AudioStatusPending
			needsRewrite = true
		}
	}
	return needsRewrite
}

func (s *Storage) currentIndexStampLocked() (indexStamp, bool) {
	info, err := os.Stat(s.indexPath)
	if err != nil || info.IsDir() {
		return indexStamp{}, false
	}
	return indexStamp{modTime: info.ModTime(), size: info.Size()}, true
}

func (s *Storage) rememberIndexStampLocked() {
	if stamp, ok := s.currentIndexStampLocked(); ok {
		s.indexStamp = stamp
		s.indexStampSet = true
	}
}

// refreshIndexLocked 在读写前对齐磁盘索引：若 index.json 在本次进程上次读写
// 之后被其他进程修改，先按磁盘内容重新加载，避免随后的整份写回用旧内存快照
// 覆盖外部变更（例如人工修复或删除），也让 status 与直接读盘的 list 一致。
// 解析失败或文件消失时保留内存索引并记录错误，既不丢数据，也不把无法理解的
// 外写当成删除。
func (s *Storage) refreshIndexLocked() {
	stamp, ok := s.currentIndexStampLocked()
	if !ok {
		return
	}
	if !s.indexStampSet {
		s.indexStamp, s.indexStampSet = stamp, true
		return
	}
	if stamp == s.indexStamp {
		return
	}
	wrapper, exists, err := readRecordingIndex(s.indexPath)
	if err != nil {
		s.logger.Error(diagnostics.SafeLogText("Cannot parse externally modified recording index. Retaining memory index: " + err.Error()))
		return
	}
	if !exists {
		s.logger.Error("Recording index removed externally. Retaining memory index until rebuild: " + s.indexPath)
		return
	}
	needsRewrite := s.normalizeIndexLocked(&wrapper)
	s.index = wrapper
	s.rememberIndexStampLocked()
	s.logger.Info("External change detected; reloaded recording index from disk: " + s.indexPath)
	if needsRewrite {
		if err := s.saveIndexLocked(); err != nil {
			s.logger.Error(diagnostics.SafeLogText("Cannot normalize reloaded recording index: " + err.Error()))
		}
	}
}

// prepareWriteLocked 是所有写操作的统一入口：先对齐外部修改，再检查存储可用性。
func (s *Storage) prepareWriteLocked() error {
	s.refreshIndexLocked()
	return s.ensureWritableLocked()
}

// hasRecordingAssets 区分“首次使用的空目录”与“索引丢失但仍有真实资产”。
// 只有实际普通文件才算资产，空目录不触发降级。
func (s *Storage) hasRecordingAssets() bool {
	dirs := []string{s.audioDir, s.transcriptDataDir, s.transcriptsDir, s.summariesDir, filepath.Join(s.dir, "files")}
	for _, dir := range dirs {
		found := false
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d == nil {
				return nil
			}
			if path != dir && d.Type().IsRegular() {
				found = true
				return fs.SkipAll
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}

func (s *Storage) saveIndexLocked() error {
	if err := s.ensureWritableLocked(); err != nil {
		return err
	}
	var err error
	if s.writeIndex != nil {
		err = s.writeIndex(s.indexPath, s.index, fsutil.ConfigFileMode)
	} else {
		err = fsutil.WriteJSON(s.indexPath, s.index, fsutil.ConfigFileMode)
	}
	if err == nil {
		s.rememberIndexStampLocked()
	}
	return err
}

func nowISO() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// AudioDir 返回 audio/ 绝对路径。
func (s *Storage) AudioDir() string { return s.audioDir }

// TranscriptDataDir 返回 transcript-data/ 绝对路径。
func (s *Storage) TranscriptDataDir() string { return s.transcriptDataDir }

// TranscriptsDir 返回 transcripts/ 绝对路径。
func (s *Storage) TranscriptsDir() string { return s.transcriptsDir }

// SummariesDir 返回 summaries/ 绝对路径。
func (s *Storage) SummariesDir() string { return s.summariesDir }

// Ingest 写入/更新录音元数据（result.write 新建录音时调用）。
func (s *Storage) Ingest(recordingID string, metadata Metadata, clientLabel string) (Entry, error) {
	if clientLabel == "" {
		clientLabel = "default"
	}
	if err := ValidateRecordingType(metadata.RecordingType); err != nil {
		return Entry{}, err
	}
	metadata.DurationSec = normalizeDurationSeconds(metadata.DurationSec)
	metadata.DurationDisplay = FormatDurationDisplay(metadata.DurationSec)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return Entry{}, err
	}

	now := nowISO()
	if idx := s.findIndexLocked(recordingID); idx >= 0 {
		entry := &s.index.Recordings[idx]
		entry.LegacyCaptureDeleted = false
		metadata.Extra = mergeMetadataExtra(entry.Metadata.Extra, metadata.Extra)
		if metadata.RecordingType == nil {
			metadata.RecordingType = entry.Metadata.RecordingType
		}
		canPreserveState := entry.Metadata.OssAudioURL == metadata.OssAudioURL && entry.AudioFile != ""
		if canPreserveState {
			entry.Metadata = metadata
			entry.ClientLabel = clientLabel
			entry.UpdatedAt = now
			if err := s.saveIndexLocked(); err != nil {
				return Entry{}, err
			}
			s.logger.Info(diagnostics.SafeLogText("Recording metadata updated: " + recordingID + " (same audio; retaining status " + entry.Status + ")"))
			return *entry, nil
		}

		s.removeRelativeLocked(entry.TranscriptDataFile)
		s.removeRelativeLocked(entry.TranscriptFile)
		s.removeRelativeLocked(entry.SummaryFile)
		s.removeRelativeLocked(entry.LegacyCaptureTranscript)
		entry.Metadata = metadata
		entry.ClientLabel = clientLabel
		entry.Status = StatusSynced
		if strings.TrimSpace(metadata.OssAudioURL) != "" {
			entry.AudioStatus = AudioStatusPending
		}
		entry.TranscriptDataFile = ""
		entry.TranscriptFile = ""
		entry.SummaryFile = ""
		entry.SummaryData = nil
		entry.LegacyCaptureTranscript = ""
		entry.ResultExtra = nil
		entry.Title = ""
		entry.LastError = ""
		entry.UpdatedAt = now
		if err := s.saveIndexLocked(); err != nil {
			return Entry{}, err
		}
		s.logger.Info(diagnostics.SafeLogText("Recording metadata updated: " + recordingID))
		return *entry, nil
	}

	entry := Entry{
		ID:          recordingID,
		ClientLabel: clientLabel,
		Metadata:    metadata,
		Status:      StatusSynced,
		AudioStatus: func() string {
			if strings.TrimSpace(metadata.OssAudioURL) != "" {
				return AudioStatusPending
			}
			return ""
		}(),
		IngestedAt: now,
		UpdatedAt:  now,
	}
	if s.capture {
		entry.SourceType = SourceCaptureApp
	}
	s.index.Recordings = append(s.index.Recordings, entry)
	if err := s.saveIndexLocked(); err != nil {
		s.index.Recordings = s.index.Recordings[:len(s.index.Recordings)-1]
		return Entry{}, err
	}
	s.logger.Info(diagnostics.SafeLogText("Recording metadata saved: " + recordingID))
	return entry, nil
}

func (s *Storage) removeRelativeLocked(rel string) {
	if rel == "" {
		return
	}
	_ = os.Remove(filepath.Join(s.dir, rel))
}

// FindByID 查询单条录音，返回副本。
func (s *Storage) FindByID(id string) (Entry, bool) {
	entry, found, _ := s.LookupByID(id)
	return entry, found
}

// LookupByID checks availability and searches under the same lock.
// A missing or degraded store is not an empty, healthy index.
func (s *Storage) LookupByID(id string) (Entry, bool, error) {
	if s == nil {
		return Entry{}, false, ErrStorageUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// 读取前对齐外部修改，使 status 与直接读盘的 list 看到同一份索引。
	s.refreshIndexLocked()
	if s.loadErr != nil {
		return Entry{}, false, ErrStorageUnavailable
	}
	idx := s.findIndexLocked(id)
	if idx < 0 {
		return Entry{}, false, nil
	}
	if s.index.Recordings[idx].LegacyCaptureDeleted {
		return Entry{}, false, nil
	}
	return s.index.Recordings[idx], true, nil
}

func (s *Storage) findIndexLocked(id string) int {
	for i, r := range s.index.Recordings {
		if r.ID == id {
			return i
		}
	}
	return -1
}

// Exportable 报告该条目是否具备导出条件：稳定状态、音频已落盘，且索引
// 指向的音频仍是录音根目录内可读的普通文件。
func (s *Storage) Exportable(entry Entry) bool {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return false
	}
	defer root.Close()
	return exportableWithRoot(root, entry)
}

// ExportSourceSize 返回源音频当前字节数，供 export.start 与 preparing/
// uploading 状态的预估字段使用。它只做一次 stat，不计算 SHA-256；文件
// 不可读或超过导出上限时返回 0，由异步导出给出最终状态。导出就绪后以
// 记录中重新 stat 的 result.transfer.sizeBytes 为准。
func (s *Storage) ExportSourceSize(entry Entry) int64 {
	if entry.AudioFile == "" || entry.AudioStatus != AudioStatusDownloaded {
		return 0
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return 0
	}
	defer root.Close()
	f, err := root.Open(entry.AudioFile)
	if err != nil {
		return 0
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > MaxAudioExportBytes {
		return 0
	}
	return info.Size()
}

// ExportableEntries 计算整页列表的导出条件，只打开一次录音根目录。
func (s *Storage) ExportableEntries(entries []Entry) map[string]bool {
	out := make(map[string]bool, len(entries))
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return out
	}
	defer root.Close()
	for _, entry := range entries {
		out[entry.ID] = exportableWithRoot(root, entry)
	}
	return out
}

func exportableWithRoot(root *os.Root, entry Entry) bool {
	switch entry.Status {
	case StatusSynced, StatusTranscribed, StatusTranscribeFailed:
	default:
		return false
	}
	if entry.AudioStatus != AudioStatusDownloaded || entry.AudioFile == "" {
		return false
	}
	f, err := root.Open(entry.AudioFile)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	return err == nil && info.Mode().IsRegular()
}

// ListAll 返回按 created_at 倒序排列的录音副本。
func (s *Storage) ListAll() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshIndexLocked()
	out := make([]Entry, 0, len(s.index.Recordings))
	for _, entry := range s.index.Recordings {
		if !entry.LegacyCaptureDeleted {
			out = append(out, entry)
		}
	}
	SortByCreatedDesc(out)
	return out
}

// ListByStatus 按状态过滤。
func (s *Storage) ListByStatus(status string) []Entry {
	all := s.ListAll()
	out := all[:0]
	for _, entry := range all {
		if entry.Status == status {
			out = append(out, entry)
		}
	}
	return out
}

// Rename 更新录音名称。
func (s *Storage) Rename(recordingID, name string) (Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return Entry{}, false, err
	}
	idx := s.findIndexLocked(recordingID)
	if idx < 0 {
		return Entry{}, false, nil
	}
	entry := s.index.Recordings[idx]
	entry.Metadata.Name = name
	entry.Title = name
	entry.UpdatedAt = nowISO()
	if err := s.replaceEntryLocked(idx, entry); err != nil {
		return Entry{}, false, err
	}
	return entry, true, nil
}

// Delete 删除录音。localOnly 为 true 时保留索引，仅清掉本地文件引用。
func (s *Storage) Delete(recordingID string, localOnly bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return false, err
	}
	idx := s.findIndexLocked(recordingID)
	if idx < 0 {
		return false, nil
	}
	entry := &s.index.Recordings[idx]
	for _, rel := range []string{entry.AudioFile, entry.SrtFile, entry.TranscriptDataFile, entry.TranscriptFile, entry.SummaryFile, entry.LegacyCaptureTranscript} {
		s.removeRelativeLocked(rel)
	}
	if localOnly {
		entry.AudioFile = ""
		entry.AudioSourceURL = ""
		entry.Metadata.FileSizeDisplay = ""
		if strings.TrimSpace(entry.Metadata.OssAudioURL) != "" {
			entry.AudioStatus = AudioStatusPending
		} else {
			entry.AudioStatus = ""
		}
		entry.SrtFile = ""
		entry.TranscriptDataFile = ""
		entry.TranscriptFile = ""
		entry.SummaryFile = ""
		entry.LegacyCaptureTranscript = ""
		entry.SummaryData = nil
		entry.ResultExtra = nil
		entry.UpdatedAt = nowISO()
	} else if entry.LegacyCapture {
		// Retain only a shadow ID so immutable daily history cannot resurrect it.
		*entry = Entry{ID: recordingID, SourceType: SourceCaptureApp, LegacyCapture: true, LegacyCaptureDeleted: true}
	} else {
		s.index.Recordings = append(s.index.Recordings[:idx], s.index.Recordings[idx+1:]...)
	}
	if err := s.saveIndexLocked(); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateStatus 按状态机校验并更新状态。
func (s *Storage) UpdateStatus(recordingID, newStatus string) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return Entry{}, err
	}
	idx := s.findIndexLocked(recordingID)
	if idx < 0 {
		return Entry{}, os.ErrNotExist
	}
	entry := s.index.Recordings[idx]
	if err := ValidateTransition(entry.Status, newStatus); err != nil {
		return Entry{}, err
	}
	entry.Status = newStatus
	entry.UpdatedAt = nowISO()
	if err := s.replaceEntryLocked(idx, entry); err != nil {
		return Entry{}, err
	}
	s.logger.Info(diagnostics.SafeLogText("Recording status updated: " + recordingID + " -> " + newStatus))
	return entry, nil
}

// MarkResultWritten 在外部结果（result.write）写入后直接置为 transcribed。
// 与插件 storage.markResultWritten 一致：绕过状态机校验，因为 synced/syncing →
// transcribed 不是状态机的合法边，但这是带外（out-of-band）写入的预期终态。
func (s *Storage) MarkResultWritten(recordingID string) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return Entry{}, err
	}
	idx := s.findIndexLocked(recordingID)
	if idx < 0 {
		return Entry{}, os.ErrNotExist
	}
	entry := s.index.Recordings[idx]
	entry.Status = StatusTranscribed
	if entry.AudioStatus != AudioStatusFailed {
		entry.LastError = ""
		entry.ErrorCode = ""
	}
	entry.UpdatedAt = nowISO()
	if err := s.replaceEntryLocked(idx, entry); err != nil {
		return Entry{}, err
	}
	s.logger.Info(diagnostics.SafeLogText("Recording result written: " + recordingID))
	return entry, nil
}

// SetAudioFile 记录本地音频文件。
func (s *Storage) SetAudioFile(recordingID, filename string) error {
	display := ""
	if info, err := os.Stat(filepath.Join(s.audioDir, filename)); err == nil && !info.IsDir() {
		display = FormatShortFileSize(info.Size())
	}
	return s.updateEntry(recordingID, func(entry *Entry) {
		next := audioDirName + "/" + filename
		if entry.AudioFile != "" && entry.AudioFile != next {
			s.removeRelativeLocked(entry.AudioFile)
		}
		entry.AudioFile = next
		entry.AudioSourceURL = strings.TrimSpace(entry.Metadata.OssAudioURL)
		entry.AudioStatus = AudioStatusDownloaded
		entry.Metadata.FileSizeDisplay = display
		entry.LastError = ""
		entry.ErrorCode = ""
	})
}

// SetResultAudioPending 持久化 result.write 携带的最新 OSS URL；已有本地音频
// 时直接复用，否则标记为待下载。传 taskID（包括空串）替换任务关联；
// 恢复已有下载时省略 taskID，保留原关联。
func (s *Storage) SetResultAudioPending(recordingID, ossURL string, taskID ...string) error {
	return s.updateEntry(recordingID, func(entry *Entry) {
		if len(taskID) > 0 {
			entry.OssTaskID = taskID[0]
		}
		s.markResultAudioPending(entry, strings.TrimSpace(ossURL))
	})
}

func (s *Storage) markResultAudioPending(entry *Entry, nextURL string) {
	entry.Metadata.OssAudioURL = nextURL
	entry.ErrorCode = ""
	if entry.AudioFile != "" {
		if info, err := os.Stat(filepath.Join(s.dir, entry.AudioFile)); err == nil && !info.IsDir() && info.Size() > 0 {
			entry.AudioSourceURL = nextURL
			entry.AudioStatus = AudioStatusDownloaded
			entry.Metadata.FileSizeDisplay = FormatShortFileSize(info.Size())
			entry.LastError = ""
			return
		}
	}
	entry.AudioStatus = AudioStatusPending
	if strings.HasPrefix(entry.LastError, "Audio download failed:") ||
		strings.HasPrefix(entry.LastError, "音频下载失败:") ||
		entry.LastError == "本地音频文件缺失，等待重新下载" ||
		entry.LastError == "Local audio missing; awaiting download" {
		entry.LastError = ""
	}
}

// Recovery starts from a snapshot. Only retry if an upload has not since replaced it.
func (s *Storage) prepareResultAudioRecovery(snapshot Entry) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return false, err
	}
	idx := s.findIndexLocked(snapshot.ID)
	if idx < 0 {
		return false, nil
	}
	entry := s.index.Recordings[idx]
	if entry.Metadata.OssAudioURL != snapshot.Metadata.OssAudioURL ||
		entry.OssTaskID != snapshot.OssTaskID || entry.ClientLabel != snapshot.ClientLabel {
		return false, nil
	}
	s.markResultAudioPending(&entry, strings.TrimSpace(entry.Metadata.OssAudioURL))
	entry.UpdatedAt = nowISO()
	if err := s.replaceEntryLocked(idx, entry); err != nil {
		return false, err
	}
	return entry.AudioStatus != AudioStatusDownloaded, nil
}

// SetResultAudioDownloading 标记当前 OSS URL 正在下载。URL 已被更新时忽略旧任务，
// 防止迟到的 goroutine 覆盖新结果的状态。
func (s *Storage) SetResultAudioDownloading(recordingID, ossURL string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return false, err
	}
	idx := s.findIndexLocked(recordingID)
	if idx < 0 {
		return false, os.ErrNotExist
	}
	entry := s.index.Recordings[idx]
	if strings.TrimSpace(entry.Metadata.OssAudioURL) != strings.TrimSpace(ossURL) {
		return false, nil
	}
	if entry.AudioStatus == AudioStatusDownloaded && entry.AudioFile != "" {
		if info, statErr := os.Stat(filepath.Join(s.dir, entry.AudioFile)); statErr == nil && !info.IsDir() {
			return false, nil
		}
	}
	entry.AudioStatus = AudioStatusDownloading
	entry.ErrorCode = ""
	entry.UpdatedAt = nowISO()
	if err := s.replaceEntryLocked(idx, entry); err != nil {
		return false, err
	}
	return true, nil
}

// SetResultAudioFailed 只更新仍指向同一个 OSS URL 的任务，避免旧请求覆盖新状态。
func (s *Storage) SetResultAudioFailed(recordingID, ossURL, message string) (bool, error) {
	return s.SetResultAudioFailedWithCode(recordingID, ossURL, message, "")
}

// SetResultAudioFailedWithCode 在失败状态上保存可分类错误码。
func (s *Storage) SetResultAudioFailedWithCode(recordingID, ossURL, message, code string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return false, err
	}
	idx := s.findIndexLocked(recordingID)
	if idx < 0 {
		return false, os.ErrNotExist
	}
	entry := s.index.Recordings[idx]
	if strings.TrimSpace(entry.Metadata.OssAudioURL) != strings.TrimSpace(ossURL) {
		return false, nil
	}
	entry.AudioStatus = AudioStatusFailed
	entry.LastError = strings.TrimSpace(message)
	entry.ErrorCode = strings.TrimSpace(code)
	entry.UpdatedAt = nowISO()
	if err := s.replaceEntryLocked(idx, entry); err != nil {
		// 磁盘满时索引通常也写不进去，replaceEntryLocked 会回滚到 downloading。
		// 但本次失败状态就是 App 停止同步的依据，必须保留在当前进程内存中；
		// 持久化仍失败，返回错误由调用方记录。
		if storageErrorCode(err) != "" {
			s.index.Recordings[idx] = entry
		}
		return false, err
	}
	return true, nil
}

// CommitResultAudioDownloaded 在确认 OSS URL 仍是最新版本后，把同目录的暂存文件
// 原子替换到正式路径并更新索引。旧任务即使较晚完成，也不能覆盖新音频。
func (s *Storage) CommitResultAudioDownloaded(recordingID, ossURL, stagedPath, filename string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return false, err
	}
	idx := s.findIndexLocked(recordingID)
	if idx < 0 {
		return false, os.ErrNotExist
	}
	entry := s.index.Recordings[idx]
	if strings.TrimSpace(entry.Metadata.OssAudioURL) != strings.TrimSpace(ossURL) {
		return false, nil
	}
	if filepath.Base(filename) != filename {
		return false, os.ErrInvalid
	}
	info, err := os.Stat(stagedPath)
	if err != nil {
		return false, err
	}
	if info.IsDir() {
		return false, os.ErrInvalid
	}
	next := audioDirName + "/" + filename
	destPath := filepath.Join(s.audioDir, filename)
	if err := os.Rename(stagedPath, destPath); err != nil {
		// 空间不足时状态落盘可能也失败；先改内存索引，保证当前进程查询能
		// 看到 audio_status=failed/errorCode=STORAGE_FULL。
		entry.AudioStatus = AudioStatusFailed
		entry.LastError = "Cannot save audio: " + err.Error()
		entry.ErrorCode = storageErrorCode(err)
		entry.UpdatedAt = nowISO()
		// entry 是索引条目的值拷贝，必须先写回内存索引再持久化，
		// 否则查询仍会看到 downloading。
		s.index.Recordings[idx] = entry
		if saveErr := s.saveIndexLocked(); saveErr != nil {
			s.logger.Error(diagnostics.SafeLogText("Cannot save recording audio failure status: " + saveErr.Error()))
		}
		return false, err
	}
	_ = os.Chmod(destPath, 0o600)
	previous := entry.AudioFile
	entry.AudioFile = next
	entry.AudioSourceURL = strings.TrimSpace(ossURL)
	entry.AudioStatus = AudioStatusDownloaded
	entry.Metadata.FileSizeDisplay = FormatShortFileSize(info.Size())
	entry.LastError = ""
	entry.ErrorCode = ""
	entry.UpdatedAt = nowISO()
	if err := s.replaceEntryLocked(idx, entry); err != nil {
		if code := storageErrorCode(err); code != "" {
			entry.AudioStatus = AudioStatusFailed
			entry.LastError = "Cannot save audio status: " + err.Error()
			entry.ErrorCode = code
			// 状态落盘失败时也先更新内存索引，保证当前进程查询可见。
			s.index.Recordings[idx] = entry
		}
		return false, err
	}
	if previous != "" && previous != next {
		s.removeRelativeLocked(previous)
	}
	return true, nil
}

// ImportEntry 在索引锁内合并一条迁入录音（供 transfer 包使用）。
//
// merge 拿到当前条目（不存在为 nil），返回要写入的新条目；返回 nil 表示不改动。
// 正在接收/转写或下载音频的录音拒绝迁入（TARGET_BUSY），避免与进行中的流程互相覆盖。
func (s *Storage) ImportEntry(recordingID string, merge func(current *Entry) (*Entry, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return err
	}
	idx := s.findIndexLocked(recordingID)
	var current *Entry
	if idx >= 0 {
		copied := s.index.Recordings[idx]
		if copied.Status == StatusReceiving || copied.Status == StatusTranscribing || copied.AudioStatus == AudioStatusDownloading {
			return errTargetBusy
		}
		current = &copied
	}
	next, err := merge(current)
	if err != nil || next == nil {
		return err
	}
	if current != nil {
		next.Metadata.Extra = mergeMetadataExtra(current.Metadata.Extra, next.Metadata.Extra)
	}
	if current != nil && next.Metadata.RecordingType == nil {
		next.Metadata.RecordingType = current.Metadata.RecordingType
	}
	if err := ValidateRecordingType(next.Metadata.RecordingType); err != nil {
		return err
	}
	previous := append([]Entry(nil), s.index.Recordings...)
	if idx >= 0 {
		s.index.Recordings[idx] = *next
	} else {
		s.index.Recordings = append(s.index.Recordings, *next)
	}
	if err := s.saveIndexLocked(); err != nil {
		s.index.Recordings = previous
		return err
	}
	return nil
}

var errTargetBusy = errors.New("TARGET_BUSY")

// ListMissingAudio 返回索引中有 OSS URL、但本地文件为空或已经丢失的录音。
func (s *Storage) ListMissingAudio() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Entry, 0)
	for _, entry := range s.index.Recordings {
		if strings.TrimSpace(entry.Metadata.OssAudioURL) == "" {
			continue
		}
		missing := entry.AudioFile == ""
		if !missing {
			info, err := os.Stat(filepath.Join(s.dir, entry.AudioFile))
			missing = err != nil || info.IsDir()
		}
		sourceOutdated := strings.TrimSpace(entry.AudioSourceURL) != strings.TrimSpace(entry.Metadata.OssAudioURL)
		if missing || sourceOutdated || entry.AudioStatus == AudioStatusFailed {
			out = append(out, entry)
		}
	}
	return out
}

// lockAudioDownload 把同一 recordingId 的下载串行化，避免重复 result.write 并发
// 写同一个目标文件。不同录音仍可并行。
func (s *Storage) lockAudioDownload(recordingID string) func() {
	s.mu.Lock()
	lock := s.audioLocks[recordingID]
	if lock == nil {
		lock = &sync.Mutex{}
		s.audioLocks[recordingID] = lock
	}
	s.mu.Unlock()
	lock.Lock()
	return lock.Unlock
}

// SetTranscriptDataFile 记录转写 JSON 文件。
func (s *Storage) SetTranscriptDataFile(recordingID, filename string) error {
	return s.updateEntry(recordingID, func(entry *Entry) {
		next := transcriptDataDirName + "/" + filename
		if entry.TranscriptDataFile != "" && entry.TranscriptDataFile != next {
			s.removeRelativeLocked(entry.TranscriptDataFile)
		}
		entry.TranscriptDataFile = next
	})
}

// SetTranscriptFile 记录转写 Markdown 文件。
func (s *Storage) SetTranscriptFile(recordingID, filename string) error {
	return s.updateEntry(recordingID, func(entry *Entry) {
		next := transcriptsDirName + "/" + filename
		if entry.TranscriptFile != "" && entry.TranscriptFile != next {
			s.removeRelativeLocked(entry.TranscriptFile)
		}
		entry.TranscriptFile = next
	})
}

// SetSummaryFile 记录摘要文件。
func (s *Storage) SetSummaryFile(recordingID, filename string) error {
	return s.updateEntry(recordingID, func(entry *Entry) {
		next := summariesDirName + "/" + filename
		if entry.SummaryFile != "" && entry.SummaryFile != next {
			s.removeRelativeLocked(entry.SummaryFile)
		}
		entry.SummaryFile = next
	})
}

// SetTitle 记录转写标题。
func (s *Storage) SetTitle(recordingID, title string) error {
	return s.updateEntry(recordingID, func(entry *Entry) {
		entry.Title = strings.TrimSpace(title)
	})
}

// SetLastError 记录或清除最近错误；错误码随消息一起清除，调用方需用
// SetLastErrorCode 写入可分类错误。
func (s *Storage) SetLastError(recordingID, message string) error {
	return s.updateEntry(recordingID, func(entry *Entry) {
		entry.LastError = strings.TrimSpace(message)
		entry.ErrorCode = ""
	})
}

// SetLastErrorCode 记录可分类错误；磁盘满等失败即使状态落盘失败也先更新
// 内存索引，保证当前进程查询可见。
func (s *Storage) SetLastErrorCode(recordingID, code, message string) error {
	return s.updateEntry(recordingID, func(entry *Entry) {
		entry.LastError = strings.TrimSpace(message)
		entry.ErrorCode = strings.TrimSpace(code)
	})
}

func (s *Storage) updateEntry(recordingID string, mutate func(*Entry)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.prepareWriteLocked(); err != nil {
		return err
	}
	idx := s.findIndexLocked(recordingID)
	if idx < 0 {
		return os.ErrNotExist
	}
	entry := s.index.Recordings[idx]
	mutate(&entry)
	entry.UpdatedAt = nowISO()
	return s.replaceEntryLocked(idx, entry)
}

func (s *Storage) replaceEntryLocked(idx int, entry Entry) error {
	previous := s.index.Recordings[idx]
	s.index.Recordings[idx] = entry
	if err := s.saveIndexLocked(); err != nil {
		s.index.Recordings[idx] = previous
		return err
	}
	return nil
}

// ValidID checks the logical ID. Only its filename representation needs a byte budget.
func ValidID(id string) bool {
	return id != "" && id != "." && id != ".." && utf8.ValidString(id) && !strings.ContainsAny(id, `/\:`) && !strings.ContainsFunc(id, unicode.IsControl)
}

// Keep the full ID in the index. Reserve a namespace for stems of long IDs.
func recordingStem(id string) string {
	if len(id) <= 200 && !strings.HasPrefix(id, "~yc-id-") {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "~yc-id-" + hex.EncodeToString(sum[:])
}

// AudioFilename 生成音频文件名。
func AudioFilename(recordingID, ossURL string) string {
	return recordingStem(recordingID) + extractAudioExt(ossURL)
}

// TranscriptDataFilename 生成转写 JSON 文件名。
func TranscriptDataFilename(recordingID string) string { return recordingStem(recordingID) + ".json" }

// TranscriptFilename 生成转写 Markdown 文件名。
func TranscriptFilename(recordingID, title, createdAt string) string {
	return artifactFilename(recordingID, title, createdAt)
}

// SummaryFilename 生成摘要文件名。
func SummaryFilename(recordingID, title, createdAt string) string {
	return artifactFilename(recordingID, title, createdAt)
}

// artifactFilename 按 <YYYYMMDDHH>_<标题>_<ID>.md 组装文件名：时间和标题在前，
// 按文件名排序即按时间排序，搜索时打头的也是有区分度的字段；ID 收尾，仍能把文件
// 对回 index.json 里的条目。时间戳取宿主本地时区，小时粒度用于区分同一天的多场会议。
//
// 注意这只是写入时的命名，读取一律以 entry.TranscriptFile / entry.SummaryFile 为准，
// 没有任何地方反解析文件名。时间无法解析或标题为空时各自省略该段，最差退回 <ID>.md。
func artifactFilename(recordingID, title, createdAt string) string {
	parts := make([]string, 0, 3)
	if parsed, ok := parseRecordingTime(createdAt); ok {
		parts = append(parts, parsed.In(time.Local).Format("2006010215"))
	}
	stem := recordingStem(recordingID)
	safe := sanitizeFilename(title)
	// Leave space for the separators, timestamp, stem and .md extension.
	budget := 255 - len(stem) - len(".md") - 1
	if len(parts) > 0 {
		budget -= len(parts[0]) + 1
	}
	for len(safe) > budget {
		_, n := utf8.DecodeLastRuneInString(safe)
		safe = safe[:len(safe)-n]
	}
	if safe != "" {
		parts = append(parts, safe)
	}
	parts = append(parts, stem)
	return strings.Join(parts, "_") + ".md"
}

// AudioFilePath 返回音频文件绝对路径。
func (s *Storage) AudioFilePath(recordingID, ossURL string) string {
	return filepath.Join(s.audioDir, AudioFilename(recordingID, ossURL))
}

func extractAudioExt(rawURL string) string {
	if rawURL != "" {
		if u, err := url.Parse(rawURL); err == nil {
			if ext := filepath.Ext(u.Path); validExt(ext) {
				return strings.ToLower(ext)
			}
		}
		if ext := filepath.Ext(strings.Split(rawURL, "?")[0]); validExt(ext) {
			return strings.ToLower(ext)
		}
	}
	return ".ogg"
}

var extRE = regexp.MustCompile(`^\.[A-Za-z0-9]+$`)

func validExt(ext string) bool {
	if ext == "" || len(ext) > 12 {
		return false
	}
	return extRE.MatchString(ext)
}

var badFilenameChars = strings.NewReplacer("/", "", "\\", "", ":", "", "*", "", "?", "", `"`, "", "<", "", ">", "", "|", "")

// sanitizeFilename 剥掉文件名非法字符和控制字符，并按码点（而非字节）截断，
// 实际字节预算由 artifactFilename 按 ID 和时间戳长度计算。
func sanitizeFilename(s string) string {
	out := strings.TrimSpace(badFilenameChars.Replace(s))
	runes := make([]rune, 0, len(out))
	for _, r := range out {
		if unicode.IsControl(r) {
			continue
		}
		runes = append(runes, r)
		if len(runes) == 60 {
			break
		}
	}
	return strings.TrimSpace(string(runes))
}

// ReadIndex 读取 recordings/index.json 的 recordings[]；目录/文件不存在返回空。
func ReadIndex(recordingsDir string) []Entry {
	raw, err := os.ReadFile(filepath.Join(recordingsDir, indexFileName))
	if err != nil {
		return nil
	}
	var wrapper indexWrapper
	if json.Unmarshal(raw, &wrapper) != nil {
		return nil
	}
	return wrapper.Recordings
}

var recordingTimeLayoutsWithZone = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999Z0700",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999Z0700",
	"2006-01-02 15:04:05.999999999 Z07:00",
	"2006-01-02 15:04:05.999999999 Z0700",
}

var recordingTimeLayoutsLocal = []string{
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

// parseRecordingTime 兼容标准 RFC3339 和历史客户端上报的无时区/空格格式。
// 无时区时间按运行 CLI 的本地时区解释，与客户端界面展示的本地录音时间一致。
func parseRecordingTime(raw string) (time.Time, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range recordingTimeLayoutsWithZone {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	for _, layout := range recordingTimeLayoutsLocal {
		if parsed, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// ParseTime 是录音时间解析的导出入口，供 CLI 的 --from/--to 自然日筛选复用。
func ParseTime(raw string) (time.Time, bool) {
	return parseRecordingTime(raw)
}

// recordingSortTime 优先使用录音创建时间；历史脏数据无法解析时，依次回退到
// 入库时间和更新时间，避免单条无效 created_at 固定占据 latest。
func recordingSortTime(entry Entry) (time.Time, bool) {
	for _, value := range []string{entry.Metadata.CreatedAt, entry.IngestedAt, entry.UpdatedAt} {
		if parsed, ok := parseRecordingTime(value); ok {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// EffectiveTime 返回录音用于查询和排序的有效时间。正常数据取真实 created_at；
// 历史脏数据才依次回退到 ingestedAt、updatedAt。
func EffectiveTime(entry Entry) (time.Time, bool) {
	return recordingSortTime(entry)
}

// SortByCreatedDesc 按真实时间点倒序排序，而不是按 created_at 原始字符串排序。
func SortByCreatedDesc(entries []Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		left, leftOK := recordingSortTime(entries[i])
		right, rightOK := recordingSortTime(entries[j])
		if leftOK != rightOK {
			return leftOK
		}
		if !leftOK || left.Equal(right) {
			return false
		}
		return left.After(right)
	})
}

// Event 是录音状态事件（events.jsonl 一行），保留全部原始字段。
type Event = map[string]any

// ReadEvents 读取 events.jsonl；损坏行跳过。
func ReadEvents(eventsPath string) []Event {
	raw, err := os.ReadFile(eventsPath)
	if err != nil {
		return nil
	}
	var out []Event
	for _, line := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		var e Event
		if json.Unmarshal([]byte(t), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

// ActiveDownloads includes queued recovery jobs, not just network requests.
func (s *Storage) ActiveDownloads() int64 { return s.backgroundJobs.Load() }
