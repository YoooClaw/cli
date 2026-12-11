package recording

import (
	"context"
	"fmt"

	"github.com/YoooClaw/cli/internal/diagnostics"
)

// SyncOptions 控制录音后台流程（转写、result.write 音频下载）。
type SyncOptions struct {
	OnContentCommit func(Entry, bool)
	URLRefresher    func(label, taskID string) func(context.Context) (DownloadLink, error)
	NotifyStatus    func(StatusEvent)
	DownloadOptions DownloadOptions
	// ClientLabel 是本次调用的来源客户端 label（daemon 侧鉴权解析，非请求体字段）；
	// 留空按 "default" 入库。
	ClientLabel string
}

// TriggerTranscription 触发 ASR 转写。
func TriggerTranscription(recordingID string, storage *Storage, asr AsrConfig, logger Logger, opts SyncOptions) error {
	finish := observeContent(storage, recordingID, opts.OnContentCommit)
	success := false
	defer func() { finish(success) }()
	entry, ok := storage.FindByID(recordingID)
	if !ok {
		logger.Warn(diagnostics.SafeLogText("[asr-trigger] recording not found: " + recordingID))
		return nil
	}
	if !CanStartTranscription(entry.Status) {
		logger.Warn(diagnostics.SafeLogText("[asr-trigger] current status prevents transcription: " + recordingID + " (status=" + entry.Status + ")"))
		return nil
	}
	if _, err := storage.UpdateStatus(recordingID, StatusTranscribing); err != nil {
		return err
	}
	_ = storage.SetLastError(recordingID, "")
	emitRecordingStatus(recordingID, storage, logger, opts.NotifyStatus, "", nil)

	entry, _ = storage.FindByID(recordingID)
	result := RunTranscriptionWorkflow(storage, entry, asr, logger)
	if !result.OK {
		message := "Transcription failed: " + result.Error
		logger.Error(diagnostics.SafeLogText("[asr-trigger] " + message + ": " + recordingID))
		_, _ = storage.UpdateStatus(recordingID, StatusTranscribeFailed)
		_ = storage.SetLastError(recordingID, message)
		emitRecordingStatus(recordingID, storage, logger, opts.NotifyStatus, message, nil)
		return nil
	}
	if err := storage.SetTranscriptDataFile(recordingID, result.TranscriptDataFilename); err != nil {
		return err
	}
	if err := storage.SetTranscriptFile(recordingID, result.TranscriptFilename); err != nil {
		return err
	}
	if result.SummaryFilename != "" {
		if err := storage.SetSummaryFile(recordingID, result.SummaryFilename); err != nil {
			return err
		}
	}
	if err := storage.SetTitle(recordingID, result.Title); err != nil {
		return err
	}
	if _, err := storage.UpdateStatus(recordingID, StatusTranscribed); err != nil {
		return err
	}
	_ = storage.SetLastError(recordingID, "")
	success = true
	logger.Info(diagnostics.SafeLogText("[asr-trigger] transcription complete: " + recordingID + ", summary=\"" + result.Title + "\""))
	emitRecordingStatus(recordingID, storage, logger, opts.NotifyStatus, "", &StatusEvent{
		Transcript: result.Transcript,
		Summary:    result.Summary,
		Title:      result.Title,
	})
	return nil
}

func emitRecordingStatus(recordingID string, storage *Storage, logger Logger, notify func(StatusEvent), errMessage string, extras *StatusEvent) {
	if notify == nil {
		return
	}
	entry, ok := storage.FindByID(recordingID)
	if !ok {
		return
	}
	title := entry.Title
	if extras != nil && extras.Title != "" {
		title = extras.Title
	}
	if title == "" {
		title = entry.Metadata.Name
	}
	if title == "" {
		title = entry.ID
	}
	persistedErr := entry.LastError
	if errMessage == "" {
		errMessage = persistedErr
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
		Title:              title,
		UpdatedAt:          entry.UpdatedAt,
		Error:              errMessage,
	}
	if extras != nil {
		event.Transcript = extras.Transcript
		event.Summary = extras.Summary
	}
	defer func() {
		if rec := recover(); rec != nil {
			logger.Error(diagnostics.SafeLogText(fmt.Sprintf("[recording-status] event delivery failed: %s, %v", recordingID, rec)))
		}
	}()
	notify(event)
}
