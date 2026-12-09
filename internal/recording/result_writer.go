package recording

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/YoooClaw/cli/internal/diagnostics"
	"github.com/YoooClaw/cli/internal/fsutil"
)

// ResultTranscriptSource 是 result.write 入参里转写的上游来源。
type ResultTranscriptSource struct {
	Extra     map[string]json.RawMessage `json:"-"`
	Provider  string                     `json:"provider,omitempty"`
	TaskID    string                     `json:"taskId,omitempty"`
	RequestID string                     `json:"requestId,omitempty"`
	Status    string                     `json:"status,omitempty"`
}

// ResultTranscriptSegment 是 result.write 入参里的转写分段。
type ResultTranscriptSegment struct {
	Extra       map[string]json.RawMessage `json:"-"`
	Text        string                     `json:"text"`
	StartMS     *float64                   `json:"startMs,omitempty"`
	EndMS       *float64                   `json:"endMs,omitempty"`
	SpeakerID   *int                       `json:"speakerId,omitempty"`
	SpeakerName string                     `json:"speakerName,omitempty"`
}

// ResultTranscript 是 result.write 写入的转写结果。
type ResultTranscript struct {
	Extra       map[string]json.RawMessage `json:"-"`
	GeneratedAt string                     `json:"generatedAt,omitempty"`
	Source      *ResultTranscriptSource    `json:"source,omitempty"`
	Title       string                     `json:"title,omitempty"`
	Category    string                     `json:"category,omitempty"`
	Brief       string                     `json:"brief,omitempty"`
	Text        string                     `json:"text,omitempty"`
	Segments    []ResultTranscriptSegment  `json:"segments,omitempty"`
	// Markdown, when supplied, is authoritative to preserve App formatting.
	// Callers changing segments/speaker names must regenerate it or omit it.
	Markdown string `json:"markdown,omitempty"`
}

// ResultSummary 是 result.write 写入的总结结果。
type ResultSummary struct {
	Extra       map[string]json.RawMessage `json:"-"`
	GeneratedAt string                     `json:"generatedAt,omitempty"`
	Format      string                     `json:"format,omitempty"`
	Markdown    string                     `json:"markdown,omitempty"`
	Structured  json.RawMessage            `json:"structured,omitempty"`
}

// ResultWriteParams 是 recordings.result.write 的入参。
type ResultWriteParams struct {
	Extra          map[string]json.RawMessage `json:"-"`
	OssTaskID      *string                    `json:"ossTaskId,omitempty"`
	RecordingID    string                     `json:"recordingId"`
	SourceType     string                     `json:"sourceType,omitempty"`
	OssURL         string                     `json:"ossUrl,omitempty"`
	DurationMillis *float64                   `json:"durationMillis,omitempty"`
	Recording      *Metadata                  `json:"recording,omitempty"`
	CreatedAt      string                     `json:"createdAt,omitempty"`
	CreatedAtSnake string                     `json:"created_at,omitempty"`
	Transcript     *ResultTranscript          `json:"transcript,omitempty"`
	Summary        *ResultSummary             `json:"summary,omitempty"`
}

// ResultWriteStored 记录 result.write 落盘的相对路径。
type ResultWriteStored struct {
	TranscriptDataFile string `json:"transcriptDataFile,omitempty"`
	TranscriptFile     string `json:"transcriptFile,omitempty"`
	SummaryFile        string `json:"summaryFile,omitempty"`
}

// ResultWriteResult 是 recordings.result.write 的返回。
type ResultWriteResult struct {
	OssTaskID      string            `json:"ossTaskId,omitempty"`
	OK             bool              `json:"ok"`
	RecordingID    string            `json:"recordingId"`
	SourceType     string            `json:"sourceType"`
	TransferStatus string            `json:"transfer_status"`
	AudioStatus    string            `json:"audio_status,omitempty"`
	Stored         ResultWriteStored `json:"stored"`
}

// ValidateResultWrite checks request-only constraints without reading or writing
// storage. Gateways call it before registering historical entries; the writer
// repeats it for non-gateway callers.
func (s *Storage) ValidateResultWrite(params ResultWriteParams) error {
	recordingID := strings.TrimSpace(params.RecordingID)
	if recordingID == "" {
		return errors.New("recordingId is required")
	}
	// 兜底（daemon 入口已校验）：recordingID 会拼进落盘文件名。
	if !fsutil.IsSafeName(recordingID) || strings.ContainsFunc(params.RecordingID, unicode.IsControl) {
		return errors.New("recordingId is invalid")
	}
	oss := resultOssURL(params)
	hasResult := params.Transcript != nil || params.Summary != nil
	if !hasResult && (!s.capture || oss == "") {
		return errors.New("transcript or summary is required")
	}

	if params.OssTaskID != nil {
		taskID := strings.TrimSpace(*params.OssTaskID)
		if taskID == "" || len(taskID) > 256 || oss == "" {
			return errors.New("ossTaskId requires a nonempty task ID (max 256 bytes) and ossUrl")
		}
	}
	if params.Recording != nil {
		if err := ValidateRecordingType(params.Recording.RecordingType); err != nil {
			return err
		}
	}
	return nil
}

// HandleRecordingResultWrite 处理 recordings.result.write：写入 App / 云端生成的
// 转录与总结，覆盖同一录音的 transcript-data/transcripts/summaries 文件。
// 找不到录音时按占位元数据 upsert 新建；
// 可选 ossUrl 时在后台下载并覆盖本地音频。不触发插件侧 ASR。
func HandleRecordingResultWrite(params ResultWriteParams, storage *Storage, logger Logger, opts SyncOptions) (ResultWriteResult, error) {
	finish := observeContent(storage, params.RecordingID, opts.OnContentCommit)
	success := false
	defer func() { finish(success) }()
	if err := storage.ValidateResultWrite(params); err != nil {
		return ResultWriteResult{}, err
	}
	recordingID := strings.TrimSpace(params.RecordingID)
	oss := resultOssURL(params)
	hasResult := params.Transcript != nil || params.Summary != nil
	taskID := ""
	if params.OssTaskID != nil {
		taskID = strings.TrimSpace(*params.OssTaskID)
	}
	entry, found := storage.FindByID(recordingID)
	clientLabel := strings.TrimSpace(opts.ClientLabel)
	if !found {
		metadata, timeSource := buildPlaceholderMetadata(recordingID, params)
		if _, err := storage.Ingest(recordingID, metadata, clientLabel); err != nil {
			return ResultWriteResult{}, err
		}
		var ok bool
		entry, ok = storage.FindByID(recordingID)
		if !ok {
			return ResultWriteResult{}, fmt.Errorf("Recording not found: %s", recordingID)
		}
		logger.Info(diagnostics.SafeLogText("[recording-result] recording missing; created from result: " + recordingID +
			", client=" + entry.ClientLabel))
		logger.Info(diagnostics.SafeLogText("[recording-result] recorded time saved: " + recordingID +
			", created_at=" + entry.Metadata.CreatedAt + ", source=" + timeSource))
	} else {
		// 已有录音：来源 label 以本次推送为准，顺带把早期写成 default 的老数据纠回来。
		if clientLabel != "" && entry.ClientLabel != clientLabel {
			if err := storage.updateEntry(recordingID, func(current *Entry) {
				current.ClientLabel = clientLabel
			}); err != nil {
				return ResultWriteResult{}, err
			}
			entry, _ = storage.FindByID(recordingID)
			logger.Info(diagnostics.SafeLogText("[recording-result] recording source updated: " + recordingID + ", client=" + clientLabel))
		}
		if merged, timeSource, changed := mergeResultMetadata(entry.Metadata, params); changed {
			if err := storage.updateEntry(recordingID, func(current *Entry) {
				current.Metadata = merged
			}); err != nil {
				return ResultWriteResult{}, err
			}
			entry, _ = storage.FindByID(recordingID)
			if timeSource != "" {
				logger.Info(diagnostics.SafeLogText("[recording-result] recorded time updated: " + recordingID +
					", created_at=" + entry.Metadata.CreatedAt + ", source=" + timeSource))
			}
		}
	}

	var transcript []TranscriptItem
	title := firstNonEmpty(entry.Title, entry.Metadata.Name, recordingID)
	var summaryText string

	if params.Transcript != nil {
		t, items, err := writeResultTranscript(recordingID, entry.Metadata, *params.Transcript, storage, logger)
		if err != nil {
			return ResultWriteResult{}, err
		}
		title = t
		transcript = items
	}

	if params.Summary != nil {
		st, err := writeResultSummary(recordingID, *params.Summary, storage, logger)
		if err != nil {
			return ResultWriteResult{}, err
		}
		summaryText = st
	}

	if len(params.Extra) > 0 || params.Summary != nil {
		if err := storage.updateEntry(recordingID, func(current *Entry) {
			current.ResultExtra = mergeMetadataExtra(current.ResultExtra, params.Extra)
			if params.Summary != nil {
				current.SummaryData = mergeSummaryData(current.SummaryData, params.Summary)
			}
		}); err != nil {
			return ResultWriteResult{}, err
		}
	}

	updated := entry
	if hasResult {
		var err error
		updated, err = storage.MarkResultWritten(recordingID)
		if err != nil {
			return ResultWriteResult{}, err
		}
	}

	if oss != "" {
		if err := storage.SetResultAudioPending(recordingID, oss, taskID); err != nil {
			return ResultWriteResult{}, err
		}
		updated, _ = storage.FindByID(recordingID)
	}

	if summaryText == "" {
		summaryText = readSummaryFile(storage, recordingID)
	}
	emitResultStatus(recordingID, storage, logger, opts.NotifyStatus, transcript, summaryText, title)

	if oss != "" && updated.AudioStatus != AudioStatusDownloaded {
		storage.backgroundJobs.Add(1)
		go func() {
			defer storage.backgroundJobs.Add(-1)
			downloadResultAudio(recordingID, oss, storage, logger, opts)
		}()
	}

	success = true
	return ResultWriteResult{
		OK:             true,
		RecordingID:    recordingID,
		SourceType:     updated.RecordingSource(),
		TransferStatus: updated.Status,
		AudioStatus:    updated.AudioStatus,
		OssTaskID:      updated.OssTaskID,
		Stored: ResultWriteStored{
			TranscriptDataFile: updated.TranscriptDataFile,
			TranscriptFile:     updated.TranscriptFile,
			SummaryFile:        updated.SummaryFile,
		},
	}, nil
}

// buildPlaceholderMetadata 在找不到录音时，用请求里能拿到的信息拼一份占位元数据。
func buildPlaceholderMetadata(recordingID string, params ResultWriteParams) (Metadata, string) {
	metadata := Metadata{}
	if params.Recording != nil {
		metadata = *params.Recording
	}
	name := recordingID
	if t := strings.TrimSpace(metadata.Name); t != "" {
		name = t
	}
	if name == recordingID && params.Transcript != nil {
		if t := strings.TrimSpace(params.Transcript.Title); t != "" {
			name = t
		}
	}

	createdAt, timeSource := nowISO(), "ingested_at"
	if value, source, ok := providedResultCreatedAt(params); ok {
		createdAt, timeSource = value, source
	}
	metadata.Name = name
	if durationSec, ok := providedResultDurationSec(params); ok {
		metadata.DurationSec = durationSec
	}
	metadata.CreatedAt = createdAt
	metadata.OssAudioURL = resultOssURL(params)
	metadata.Status = StatusSynced
	return metadata, timeSource
}

func providedResultCreatedAt(params ResultWriteParams) (string, string, bool) {
	var nested string
	if params.Recording != nil {
		nested = params.Recording.CreatedAt
	}
	for _, candidate := range []struct {
		value  string
		source string
	}{
		{nested, "recording.created_at"},
		{params.CreatedAt, "createdAt"},
		{params.CreatedAtSnake, "created_at"},
	} {
		value := strings.TrimSpace(candidate.value)
		if value == "" {
			continue
		}
		if _, ok := parseRecordingTime(value); ok {
			return value, candidate.source, true
		}
	}
	return "", "", false
}

func mergeResultMetadata(current Metadata, params ResultWriteParams) (Metadata, string, bool) {
	merged := current
	changed := false
	if incoming := params.Recording; incoming != nil {
		if len(incoming.Extra) > 0 {
			merged.Extra = mergeMetadataExtra(current.Extra, incoming.Extra)
			changed = !metadataExtrasEqual(current.Extra, merged.Extra)
		}
		if value := strings.TrimSpace(incoming.Name); value != "" && value != merged.Name {
			merged.Name, changed = value, true
		}
		if value := strings.TrimSpace(incoming.FileSizeDisplay); value != "" && value != merged.FileSizeDisplay {
			merged.FileSizeDisplay, changed = value, true
		}
		if incoming.Location != nil {
			merged.Location, changed = incoming.Location, true
		}
		if incoming.Markers != nil {
			merged.Markers, changed = incoming.Markers, true
		}
		if value := strings.TrimSpace(incoming.OssSrtURL); value != "" && value != merged.OssSrtURL {
			merged.OssSrtURL, changed = value, true
		}
		if incoming.RecordingType != nil {
			value := *incoming.RecordingType
			if merged.RecordingType == nil || *merged.RecordingType != value {
				merged.RecordingType, changed = &value, true
			}
		}
	}
	if durationSec, ok := providedResultDurationSec(params); ok && durationSec != merged.DurationSec {
		merged.DurationSec, changed = durationSec, true
	}
	durationDisplay := FormatDurationDisplay(merged.DurationSec)
	if merged.DurationDisplay != durationDisplay {
		merged.DurationDisplay, changed = durationDisplay, true
	}
	timeSource := ""
	if value, source, ok := providedResultCreatedAt(params); ok && value != merged.CreatedAt {
		merged.CreatedAt, timeSource, changed = value, source, true
	}
	if oss := resultOssURL(params); oss != "" && oss != merged.OssAudioURL {
		merged.OssAudioURL, changed = oss, true
	}
	return merged, timeSource, changed
}

// providedResultDurationSec 把 App 顶层 durationMillis 向下截断为整数秒。
// 若没有毫秒字段，则兼容 recording.duration_sec，并统一向下取整。
func providedResultDurationSec(params ResultWriteParams) (float64, bool) {
	if params.DurationMillis != nil && *params.DurationMillis >= 0 {
		return math.Floor(*params.DurationMillis / 1000), true
	}
	if params.Recording != nil && params.Recording.DurationSec > 0 {
		return math.Floor(params.Recording.DurationSec), true
	}
	return 0, false
}

func resultOssURL(params ResultWriteParams) string {
	if oss := strings.TrimSpace(params.OssURL); oss != "" {
		return oss
	}
	if params.Recording != nil {
		return strings.TrimSpace(params.Recording.OssAudioURL)
	}
	return ""
}

func writeResultTranscript(recordingID string, meta Metadata, t ResultTranscript, storage *Storage, logger Logger) (string, []TranscriptItem, error) {
	title := firstNonEmpty(strings.TrimSpace(t.Title), strings.TrimSpace(meta.Name), recordingID)
	segments := normalizeResultSegments(t.Segments)
	text := firstNonEmpty(normalizeMultiline(t.Text), joinSegmentTexts(segments), normalizeMultiline(t.Markdown))

	source := TranscriptSource{Provider: "app", Delivery: "result-write"}
	if t.Source != nil {
		if p := strings.TrimSpace(t.Source.Provider); p != "" {
			source.Provider = p
		}
		source.Extra = mergeMetadataExtra(nil, t.Source.Extra)
		source.TaskID = strings.TrimSpace(t.Source.TaskID)
		source.RequestID = strings.TrimSpace(t.Source.RequestID)
		source.Status = strings.TrimSpace(t.Source.Status)
	}

	doc := BuildTranscriptDocument(recordingID, source, title, strings.TrimSpace(t.Category), normalizeMultiline(t.Brief), text, segments, nil)
	doc.ResultExtra = mergeMetadataExtra(nil, t.Extra)
	if g := strings.TrimSpace(t.GeneratedAt); g != "" {
		doc.GeneratedAt = g
	}

	dataBytes, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", nil, err
	}
	dataName := TranscriptDataFilename(recordingID)
	if err := fsutil.WriteAtomic(filepath.Join(storage.TranscriptDataDir(), dataName), dataBytes, fsutil.ConfigFileMode); err != nil {
		return "", nil, err
	}
	if err := storage.SetTranscriptDataFile(recordingID, dataName); err != nil {
		return "", nil, err
	}

	markdown := normalizeMultiline(t.Markdown)
	if strings.TrimSpace(markdown) == "" {
		markdown = buildResultTranscriptMarkdown(meta, title, text, segments)
	}
	mdName := TranscriptFilename(recordingID, title, meta.CreatedAt)
	if err := fsutil.WriteAtomic(filepath.Join(storage.TranscriptsDir(), mdName), []byte(ensureTrailingNewline(markdown)), fsutil.ConfigFileMode); err != nil {
		return "", nil, err
	}
	if err := storage.SetTranscriptFile(recordingID, mdName); err != nil {
		return "", nil, err
	}
	if err := storage.SetTitle(recordingID, title); err != nil {
		return "", nil, err
	}
	logger.Info(diagnostics.SafeLogText("[recording-result] transcript written: " + recordingID))

	return title, ExtractSourceTextListFromDocument(doc), nil
}

func writeResultSummary(recordingID string, sm ResultSummary, storage *Storage, logger Logger) (string, error) {
	markdown := normalizeMultiline(sm.Markdown)
	if strings.TrimSpace(markdown) == "" {
		markdown = buildStructuredSummaryMarkdown(sm.Structured)
	}
	if strings.TrimSpace(markdown) == "" {
		return "", nil
	}
	// 摘要文件名要带标题和时间，而这两者都在索引条目上：transcript 先写，SetTitle
	// 已经落过标题；只写摘要时回退到录音名。查不到条目就退化成裸 ID 命名。
	entry, _ := storage.FindByID(recordingID)
	name := SummaryFilename(recordingID, firstNonEmpty(entry.Title, entry.Metadata.Name), entry.Metadata.CreatedAt)
	if err := fsutil.WriteAtomic(filepath.Join(storage.SummariesDir(), name), []byte(ensureTrailingNewline(markdown)), fsutil.ConfigFileMode); err != nil {
		return "", err
	}
	if err := storage.SetSummaryFile(recordingID, name); err != nil {
		return "", err
	}
	logger.Info(diagnostics.SafeLogText("[recording-result] summary written: " + recordingID))
	return strings.TrimSpace(markdown), nil
}

func downloadResultAudio(recordingID, ossURL string, storage *Storage, logger Logger, opts SyncOptions) {
	unlock := storage.lockAudioDownload(recordingID)
	defer unlock()

	current, err := storage.SetResultAudioDownloading(recordingID, ossURL)
	if err != nil {
		logger.Error(diagnostics.SafeLogText("[recording-result] cannot save audio download status: " + err.Error() + ": " + recordingID))
		return
	}
	if !current {
		logger.Info(diagnostics.SafeLogText("[recording-result] audio exists or OSS URL changed; skipping duplicate job: " + recordingID))
		return
	}
	dest := storage.AudioFilePath(recordingID, ossURL)
	staged := dest + ".incoming"
	defer os.Remove(staged)
	logger.Info(diagnostics.SafeLogText("[recording-result] downloading audio: " + recordingID))
	downloadOpts := opts.DownloadOptions
	entry, _ := storage.FindByID(recordingID)
	isCurrent := func() bool {
		now, ok := storage.FindByID(recordingID)
		return ok && now.Metadata.OssAudioURL == ossURL && now.OssTaskID == entry.OssTaskID && now.ClientLabel == entry.ClientLabel
	}
	if entry.OssTaskID != "" && opts.URLRefresher != nil {
		refresh := opts.URLRefresher(entry.ClientLabel, entry.OssTaskID)
		refreshLink := func(ctx context.Context) (DownloadLink, error) {
			if !isCurrent() {
				return DownloadLink{}, errors.New("recording download superseded")
			}
			next, err := refresh(ctx)
			if err != nil {
				return DownloadLink{}, err
			}
			if !isCurrent() {
				return DownloadLink{}, errors.New("recording download superseded")
			}
			return next, nil
		}
		downloadOpts.RefreshLink = refreshLink
		// Fetch an initial link up front so the downloader knows the actual
		// expiry and can refresh before a range fails, not only after a 403.
		// If this lookup fails, keep the App-provided URL as fallback.
		initialCtx, initialDone := context.WithTimeout(context.Background(), downloadLinkRefreshTimeout)
		initial, initialErr := refreshLink(initialCtx)
		initialDone()
		if initialErr == nil && (initial.ExpiresAt.IsZero() || initial.ExpiresAt.After(time.Now().Add(downloadLinkRefreshWindow))) {
			downloadOpts.InitialLink = &initial
		} else if initialErr == nil {
			logger.Warn(diagnostics.SafeLogText("[recording-result] signed URL expires too soon; using original URL: " + recordingID))
		} else {
			logger.Warn(diagnostics.SafeLogText("[recording-result] signed URL refresh failed; using original URL: " + safeDownloadError(initialErr) + ": " + recordingID))
		}
	}
	result := DownloadFile(ossURL, staged, logger, downloadOpts)
	if !isCurrent() {
		return
	}
	if !result.OK {
		message := "Audio download failed: " + result.Error
		logger.Error(diagnostics.SafeLogText("[recording-result] " + message + ": " + recordingID))
		applied, setErr := storage.SetResultAudioFailedWithCode(recordingID, ossURL, message, result.ErrorCode)
		if setErr != nil {
			logger.Error(diagnostics.SafeLogText("[recording-result] cannot save audio failure status: " + setErr.Error() + ": " + recordingID))
			return
		}
		if !applied {
			logger.Info(diagnostics.SafeLogText("[recording-result] OSS URL changed; ignoring stale audio failure: " + recordingID))
			return
		}
		emitResultDownloadStatus(recordingID, storage, logger, opts.NotifyStatus)
		return
	}
	applied, setErr := storage.CommitResultAudioDownloaded(
		recordingID, ossURL, staged, AudioFilename(recordingID, ossURL),
	)
	if setErr != nil {
		logger.Error(diagnostics.SafeLogText("[recording-result] cannot save audio success status: " + setErr.Error() + ": " + recordingID))
		return
	}
	if !applied {
		logger.Info(diagnostics.SafeLogText("[recording-result] OSS URL changed; ignoring stale audio success: " + recordingID))
		return
	}
	logger.Info(diagnostics.SafeLogText("[recording-result] audio updated: " + recordingID))
	emitResultDownloadStatus(recordingID, storage, logger, opts.NotifyStatus)
}

// RecoverMissingResultAudio 在 daemon 启动时顺序补偿索引中缺失的音频。任务来源
// 和最新 OSS URL 都持久化在 index.json，因此进程退出后不会永久丢失。
func RecoverMissingResultAudio(storage *Storage, logger Logger, opts SyncOptions) int {
	entries := storage.ListMissingAudio()
	if len(entries) == 0 {
		return 0
	}
	storage.backgroundJobs.Add(1)
	go func() {
		defer storage.backgroundJobs.Add(-1)
		for _, entry := range entries {
			ossURL := strings.TrimSpace(entry.Metadata.OssAudioURL)
			if ossURL == "" {
				continue
			}
			retry, err := storage.prepareResultAudioRecovery(entry)
			if err != nil {
				logger.Error(diagnostics.SafeLogText("[recording-recovery] cannot save recovery status: " + entry.ID + ", " + err.Error()))
				continue
			}
			if !retry {
				continue
			}
			logger.Info(diagnostics.SafeLogText("[recording-recovery] recovering missing audio: " + entry.ID))
			downloadResultAudio(entry.ID, ossURL, storage, logger, opts)
		}
	}()
	return len(entries)
}

func emitResultDownloadStatus(recordingID string, storage *Storage, logger Logger, notify func(StatusEvent)) {
	entry, ok := storage.FindByID(recordingID)
	if !ok {
		return
	}
	title := firstNonEmpty(entry.Title, entry.Metadata.Name, recordingID)
	emitResultStatus(recordingID, storage, logger, notify, nil, readSummaryFile(storage, recordingID), title)
}

func emitResultStatus(recordingID string, storage *Storage, logger Logger, notify func(StatusEvent), transcript []TranscriptItem, summary, title string) {
	if notify == nil {
		return
	}
	entry, ok := storage.FindByID(recordingID)
	if !ok {
		return
	}
	if title == "" {
		title = firstNonEmpty(entry.Title, entry.Metadata.Name, recordingID)
	}
	event := StatusEvent{
		RecordingID:        entry.ID,
		SourceType:         entry.RecordingSource(),
		OssTaskID:          entry.OssTaskID,
		TransferStatus:     entry.Status,
		AudioStatus:        entry.AudioStatus,
		AudioFile:          entry.AudioFile,
		SrtFile:            entry.SrtFile,
		TranscriptDataFile: entry.TranscriptDataFile,
		TranscriptFile:     entry.TranscriptFile,
		SummaryFile:        entry.SummaryFile,
		Transcript:         transcript,
		Summary:            summary,
		Title:              title,
		UpdatedAt:          entry.UpdatedAt,
		Error:              entry.LastError,
	}
	defer func() {
		if rec := recover(); rec != nil {
			logger.Error(diagnostics.SafeLogText(fmt.Sprintf("[recording-result] event delivery failed: %s, %v", recordingID, rec)))
		}
	}()
	notify(event)
}

func normalizeResultSegments(segments []ResultTranscriptSegment) []TranscriptSegment {
	out := make([]TranscriptSegment, 0, len(segments))
	for _, seg := range segments {
		out = append(out, TranscriptSegment{
			Extra:       mergeMetadataExtra(nil, seg.Extra),
			Text:        strings.TrimSpace(seg.Text),
			StartMS:     seg.StartMS,
			EndMS:       seg.EndMS,
			SpeakerID:   seg.SpeakerID,
			SpeakerName: strings.TrimSpace(seg.SpeakerName),
		})
	}
	return out
}

func joinSegmentTexts(segments []TranscriptSegment) string {
	parts := make([]string, 0, len(segments))
	for _, seg := range segments {
		if t := strings.TrimSpace(seg.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func buildResultTranscriptMarkdown(meta Metadata, title, text string, segments []TranscriptSegment) string {
	var lines []string
	lines = append(lines, "# "+title, "")
	lines = append(lines, "> Recording: "+meta.Name)
	lines = append(lines, "> Duration: "+formatDuration(meta.DurationSec))
	lines = append(lines, "> Created: "+meta.CreatedAt)
	if len(meta.Markers) > 0 {
		lines = append(lines, fmt.Sprintf("> Key points: %d", len(meta.Markers)))
	}
	lines = append(lines, "", "---", "")

	if len(segments) > 0 {
		for _, seg := range segments {
			prefix := ""
			if seg.StartMS != nil {
				prefix = "[" + formatTimestamp(*seg.StartMS) + "] "
			}
			prefix += transcriptSpeakerPrefix(seg, false)
			lines = append(lines, strings.TrimSpace(prefix+seg.Text), "")
		}
	} else {
		lines = append(lines, text, "")
	}

	return strings.Join(lines, "\n")
}

func buildStructuredSummaryMarkdown(raw json.RawMessage) string {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case map[string]any:
		lines := []string{"# Summary", ""}
		appendSummarySection(&lines, "Conclusions", val["decisions"])
		appendSummarySection(&lines, "Todos", val["todos"])
		appendSummarySection(&lines, "Risks", val["risks"])
		appendSummarySection(&lines, "Open questions", val["openQuestions"])
		if len(lines) == 2 {
			pretty, _ := json.MarshalIndent(v, "", "  ")
			lines = append(lines, "```json", string(pretty), "```")
		}
		return strings.Join(lines, "\n")
	default:
		return fmt.Sprintf("%v", val)
	}
}

func appendSummarySection(lines *[]string, title string, value any) {
	arr, ok := value.([]any)
	if !ok || len(arr) == 0 {
		return
	}
	*lines = append(*lines, "## "+title, "")
	for _, item := range arr {
		if str, ok := item.(string); ok {
			*lines = append(*lines, "- "+str)
			continue
		}
		b, _ := json.Marshal(item)
		*lines = append(*lines, "- "+string(b))
	}
	*lines = append(*lines, "")
}

// readSummaryFile 以索引里记录的 entry.SummaryFile 为准，而不是按 ID 重算文件名，
// 这样摘要文件改名后仍能读到内容。
func readSummaryFile(storage *Storage, recordingID string) string {
	entry, ok := storage.FindByID(recordingID)
	if !ok || entry.SummaryFile == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(storage.dir, entry.SummaryFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func normalizeMultiline(v string) string {
	return strings.ReplaceAll(v, "\r\n", "\n")
}

func ensureTrailingNewline(v string) string {
	if strings.HasSuffix(v, "\n") {
		return v
	}
	return v + "\n"
}
