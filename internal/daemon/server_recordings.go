package daemon

import (
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/capturerecording"
	"github.com/YoooClaw/cli/internal/clientlabel"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/diagnostics"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/YoooClaw/cli/internal/relay"
)

type recordingIDBody struct {
	RecordingID string               `json:"recordingId"`
	SourceType  string               `json:"sourceType,omitempty"`
	ASR         *recording.AsrConfig `json:"asr,omitempty"`
}

func (s *server) recoverRecordingAudio() int {
	count := 0
	for _, store := range []*recording.Storage{s.recordingStorage, s.captureRecordingStorage} {
		if store != nil {
			count += recording.RecoverMissingResultAudio(store, s.logger, recording.SyncOptions{
				OnContentCommit: s.notifyRecordingContent,
				NotifyStatus:    s.notifyRecordingStatus,
				URLRefresher:    s.recordingURLRefresher,
			})
		}
	}
	return count
}

func (s *server) activeRecordingDownloads() int64 {
	var count int64
	for _, store := range []*recording.Storage{s.recordingStorage, s.captureRecordingStorage} {
		if store != nil {
			count += store.ActiveDownloads()
		}
	}
	return count
}

func (s *server) recordingStore(w http.ResponseWriter, source, method string) (*recording.Storage, bool) {
	var store *recording.Storage
	switch strings.TrimSpace(source) {
	case "", recording.SourceMobileApp:
		store = s.recordingStorage
	case recording.SourceCaptureApp:
		store = s.captureRecordingStorage
	default:
		gatewayErr(w, "INVALID_PARAMS", "sourceType must be mobile_app or capture_app; all is read-only")
		return nil, false
	}
	if store == nil {
		gatewayErr(w, "INTERNAL_ERROR", "recording storage unavailable")
		return nil, false
	}
	// 索引损坏/缺失且有资产时只降级对应的录音来源，不阻止另一来源继续工作。
	if err := store.LoadError(); err != nil {
		switch method {
		case "recordings.result.write", "recordings.retranscribe", "recordings.rename", "recordings.delete":
			gatewayErr(w, "RECORDING_STORAGE_UNAVAILABLE", "recording storage unavailable")
		default:
			gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "recording storage unavailable")
		}
		return nil, false
	}
	return store, true
}

type recordingListSource struct {
	source string
	store  *recording.Storage
}

// recordingReadSources preserves missing stores so callers can distinguish
// unavailable sources from empty indexes. An omitted source selects
// mobile_app, matching every other recordings method; SourceAll explicitly
// selects both stores for merged reads.
func (s *server) recordingReadSources(w http.ResponseWriter, source string) ([]recordingListSource, bool) {
	switch strings.TrimSpace(source) {
	case "", recording.SourceMobileApp:
		return []recordingListSource{{recording.SourceMobileApp, s.recordingStorage}}, true
	case recording.SourceCaptureApp:
		return []recordingListSource{{recording.SourceCaptureApp, s.captureRecordingStorage}}, true
	case recording.SourceAll:
		return []recordingListSource{{recording.SourceMobileApp, s.recordingStorage}, {recording.SourceCaptureApp, s.captureRecordingStorage}}, true
	default:
		gatewayErr(w, "INVALID_PARAMS", "sourceType must be mobile_app, capture_app or all")
		return nil, false
	}
}

// prepareRecordingMutation resolves history under the same visibility rules as
// reads, then registers only the selected record for existing storage mutations.
func prepareRecordingMutation(w http.ResponseWriter, r *http.Request, auth authResult, store *recording.Storage, id string, allowMissing bool) (recording.Entry, bool) {
	if !fsutil.IsSafeName(id) {
		gatewayErr(w, "INVALID_PARAMS", "recordingId contains invalid characters")
		return recording.Entry{}, false
	}
	entry, found, err := store.LookupSourceByID(r.Context(), id)
	if err != nil {
		gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "recording storage unavailable")
		return recording.Entry{}, false
	}
	if !found {
		if allowMissing {
			return recording.Entry{}, true
		}
		gatewayErr(w, "NOT_FOUND", "Recording not found: "+id)
		return recording.Entry{}, false
	}
	if !clientlabel.Visible(entry.ClientLabel, auth.scope()) {
		gatewayErr(w, "NOT_FOUND", "Recording not found: "+id)
		return recording.Entry{}, false
	}
	if entry.LegacyCapture {
		entry, err = store.AdoptCaptureHistory(entry)
		if err != nil {
			recordingIndexWriteErr(w, err)
			return recording.Entry{}, false
		}
		// A current row may have won the race with adoption.
		if entry.LegacyCaptureDeleted || !clientlabel.Visible(entry.ClientLabel, auth.scope()) {
			gatewayErr(w, "NOT_FOUND", "Recording not found: "+id)
			return recording.Entry{}, false
		}
	}
	return entry, true
}

func (s *server) handleRecordingGateway(w http.ResponseWriter, r *http.Request, auth authResult, path string) {
	method := strings.TrimPrefix(path, "/gateway/")
	switch method {
	case "recordings.result.write":
		defer s.beginRecordingWrite()()
		var body recording.ResultWriteParams
		stage, reason := "decode", ""
		observed := &recordingWriteResponse{ResponseWriter: w}
		w = observed
		defer func() {
			if observed.code != "" && stage != "write" {
				s.logRecordingWriteRejection(r, observed.code, stage, reason, body.RecordingID, body.SourceType)
			}
		}()
		if !decodeRecordingWrite(w, r, &body, &reason) {
			return
		}
		stage, reason = "recording_id", "recordingId_required"
		recordingID := strings.TrimSpace(body.RecordingID)
		if recordingID == "" {
			gatewayErr(w, "INVALID_PARAMS", "recordingId is required")
			return
		}
		// recordingID 直接拼进 transcript/summary/audio 的落盘文件名，
		// 必须在入口挡掉 ../ 之类的穿越。
		if !fsutil.IsSafeName(recordingID) || strings.ContainsFunc(body.RecordingID, unicode.IsControl) {
			reason = "recordingId_unsafe"
			gatewayErr(w, "INVALID_PARAMS", "recordingId contains invalid characters such as path separators")
			return
		}
		stage, reason = "source", "sourceType_invalid"
		switch strings.TrimSpace(body.SourceType) {
		case "", recording.SourceMobileApp, recording.SourceCaptureApp:
			reason = "recording_storage_unavailable"
		}
		store, ok := s.recordingStore(w, body.SourceType, method)
		if !ok {
			return
		}
		if err := store.ValidateResultWrite(body); err != nil {
			stage, reason = "validate", recordingValidationReason(err)
			gatewayErr(w, "INVALID_PARAMS", err.Error())
			return
		}
		// Check and write under the same lock so concurrent uploads cannot create
		// the same ID in both stores. The asynchronous downloads have their own locks.
		s.recordingResultMu.Lock()
		defer s.recordingResultMu.Unlock()
		other := s.captureRecordingStorage
		label := auth.clientLabel
		if store == s.captureRecordingStorage {
			other = s.recordingStorage
			if existing, found := store.FindByID(recordingID); found {
				if !clientlabel.Visible(existing.ClientLabel, auth.scope()) {
					stage, reason = "visibility", "recording_not_visible_to_caller"
					gatewayErr(w, "NOT_FOUND", "Recording not found: "+recordingID)
					return
				}
				label = existing.ClientLabel
			}
		}
		if other != nil {
			if existing, found := other.FindByID(recordingID); found {
				if !clientlabel.Visible(existing.ClientLabel, auth.scope()) {
					stage, reason = "visibility", "recording_not_visible_to_caller"
					gatewayErr(w, "NOT_FOUND", "Recording not found: "+recordingID)
					return
				}
				stage, reason = "source_conflict", "recordingId_exists_in_other_source"
				gatewayErr(w, "SOURCE_CONFLICT", "recordingId already belongs to a different sourceType")
				return
			}
		}
		if store == s.captureRecordingStorage {
			stage, reason = "capture_prepare", "capture_lookup_visibility_or_adoption_failed"
			existing, ok := prepareRecordingMutation(w, r, auth, store, recordingID, true)
			if !ok {
				return
			}
			if existing.ID != "" {
				label = existing.ClientLabel
			}
		}
		stage = "write"
		body.RecordingID = recordingID
		result, err := recording.HandleRecordingResultWrite(body, store, s.logger, recording.SyncOptions{
			OnContentCommit: s.notifyRecordingContent,
			NotifyStatus:    s.notifyRecordingStatus,
			URLRefresher:    s.recordingURLRefresher,
			ClientLabel:     label,
		})
		if err != nil {
			s.logRecordingWriteFailure(recordingID, r.Header.Get(relay.InternalRequestIDHeader), err)
			// 空间不足必须是独立错误码：App 依 STORAGE_FULL 停止整批同步，
			// 不能退化成通用写失败让客户端反复重试。
			if recording.IsStorageFull(err) {
				gatewayErr(w, "STORAGE_FULL", recording.StorageFullMessage)
				return
			}
			code := "RESULT_WRITE_FAILED"
			switch {
			case strings.HasPrefix(err.Error(), "Recording not found:"):
				code = "NOT_FOUND"
			case strings.HasPrefix(err.Error(), "ossTaskId") || err.Error() == "recordingId is required" ||
				err.Error() == "transcript or summary is required" || strings.Contains(err.Error(), "recording_type"):
				code = "INVALID_PARAMS"
			}
			gatewayErr(w, code, err.Error())
			return
		}
		s.logger.Info(diagnostics.SafeLogText("[recording-result] write accepted: recordingId=" + recordingID +
			", sourceType=" + result.SourceType + ", audio_status=" + result.AudioStatus +
			", relay=" + r.Header.Get(relay.InternalRequestIDHeader)))
		gatewayOK(w, result)

	case "recordings.export.start", "recordings.export.status":
		// 导出按 sourceType 选择存储；降级模式下与列表一致返回该来源不可用。
		if method == "recordings.export.start" {
			s.handleRecordingExportStart(w, r, auth, method)
		} else {
			s.handleRecordingExportStatus(w, r, auth, method)
		}

	case "recordings.retranscribe":
		var body recordingIDBody
		if !decodeBody(w, r, &body) {
			return
		}
		recordingID := strings.TrimSpace(body.RecordingID)
		if recordingID == "" {
			gatewayErr(w, "INVALID_PARAMS", "recordingId is required")
			return
		}
		if !fsutil.IsSafeName(recordingID) || strings.ContainsFunc(body.RecordingID, unicode.IsControl) {
			gatewayErr(w, "INVALID_PARAMS", "recordingId contains invalid characters such as path separators")
			return
		}
		if body.ASR != nil {
			if errMsg := recording.ValidateAsrConfig(body.ASR); errMsg != "" {
				gatewayErr(w, "ASR_NOT_CONFIGURED", errMsg)
				return
			}
		}
		asr := s.resolveConfiguredASR(body.ASR)
		if errMsg := recording.ValidateAsrConfig(asr); errMsg != "" {
			gatewayErr(w, "ASR_NOT_CONFIGURED", errMsg)
			return
		}
		store, ok := s.recordingStore(w, body.SourceType, method)
		if !ok {
			return
		}
		entry, found, err := store.LookupSourceByID(r.Context(), recordingID)
		if err != nil {
			gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "recording storage unavailable")
			return
		}
		if !found || !clientlabel.Visible(entry.ClientLabel, auth.scope()) {
			gatewayErr(w, "NOT_FOUND", "Recording not found: "+recordingID)
			return
		}
		// Historical Capture only supplies local artifacts; current ASR requires
		// an uploaded cloud URL and the standard audio layout. Adoption alone
		// cannot supply that transport contract.
		if entry.LegacyCapture {
			gatewayErr(w, "SOURCE_UNREADABLE", "Retranscribe historical Capture recordings in Capture, then sync again")
			return
		}
		if !recording.CanStartTranscription(entry.Status) {
			gatewayErr(w, "INVALID_STATE", "Recording status does not allow retranscribe: "+entry.Status)
			return
		}
		if body.ASR == nil {
			s.logger.Info(diagnostics.SafeLogText("[recording-retranscribe] using local asr-config.json (mode=" + asr.Mode + maskedKeyLog(asr) + ")"))
		}
		finishRecording := s.beginRecordingWrite()
		go func() {
			defer finishRecording()
			if err := recording.TriggerTranscription(recordingID, store, *asr, s.logger, recording.SyncOptions{
				OnContentCommit: s.notifyRecordingContent,
				NotifyStatus:    s.notifyRecordingStatus,
			}); err != nil {
				s.logger.Error(diagnostics.SafeLogText("[recording-retranscribe] retry failed: " + recordingID + ", " + err.Error()))
			}
		}()
		gatewayOK(w, map[string]any{"ok": true, "recordingId": recordingID, "message": "Transcription requested again"})

	case "recordings.asr.init":
		defer s.beginRecordingWrite()()
		var body struct {
			ASR *recording.AsrConfig `json:"asr"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		asr := s.resolveConfiguredASR(body.ASR)
		result := recording.InitializeAsr(asr)
		if !result.OK {
			gatewayErr(w, "ASR_INIT_FAILED", result.Error)
			return
		}
		gatewayOK(w, result)

	case "recordings.list":
		var body struct {
			Keyword    string `json:"keyword"`
			Status     string `json:"status"`
			SourceType string `json:"sourceType"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		keyword := strings.ToLower(strings.TrimSpace(body.Keyword))
		if utf8.RuneCountInString(keyword) > 100 {
			gatewayErr(w, "INVALID_PARAMS", "keyword cannot exceed 100 characters")
			return
		}
		status := strings.TrimSpace(body.Status)
		if status != "" && !recording.IsRecordingStatus(status) {
			gatewayErr(w, "INVALID_PARAMS", "invalid recording status: "+status)
			return
		}
		sources, ok := s.recordingReadSources(w, body.SourceType)
		if !ok {
			return
		}
		scope := auth.scope()
		entries := make([]recording.Entry, 0)
		exportableBySource := make(map[string]map[string]bool, len(sources))
		indexedBySource := make([]string, 0, len(sources))
		for _, source := range sources {
			// 完整清单语义：所选来源索引降级或读取失败时整体返回不可用，
			// 不返回部分集合。省略 sourceType 时只读 mobile_app；Capture 需
			// 显式指定，传 all 时合并两个来源并按时间倒序。
			if source.store == nil {
				gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "recording storage unavailable")
				return
			}
			if err := source.store.LoadError(); err != nil {
				s.logger.Warn(diagnostics.SafeLogText("[recording-list] " + source.source + " index unavailable: " + err.Error()))
				gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "recording list unavailable")
				return
			}
			snapshot, err := source.store.ReadSourceSnapshot(r.Context(), capturerecording.Query{})
			if err != nil {
				s.logger.Warn(diagnostics.SafeLogText("[recording-list] " + source.source + " index read failed: " + err.Error()))
				gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "recording list unavailable")
				return
			}
			indexedBySource = append(indexedBySource, source.source+"="+strconv.Itoa(len(snapshot)))
			exportableBySource[source.source] = source.store.ExportableEntries(snapshot)
			for _, entry := range snapshot {
				if status != "" && entry.Status != status {
					continue
				}
				if !clientlabel.Visible(entry.ClientLabel, scope) {
					continue
				}
				if keyword != "" && !strings.Contains(strings.ToLower(entry.Metadata.Name), keyword) {
					continue
				}
				// 来源由所在存储决定，避免历史索引里误标的 sourceType 影响结果。
				entry.SourceType = source.source
				entries = append(entries, entry)
			}
		}
		recording.SortByCreatedDesc(entries)
		items := make([]map[string]any, 0, len(entries))
		for _, entry := range entries {
			items = append(items, recordingListItem(entry, exportableBySource[entry.RecordingSource()][entry.ID]))
		}
		// 诊断：只记录过滤参数与条目数，不打印条目内容（响应体可能含签名 URL）。
		logStatus := status
		if logStatus == "" {
			logStatus = "all"
		}
		s.logger.Info(diagnostics.SafeLogText("[recording-list] indexed " + strings.Join(indexedBySource, " ") +
			", status=" + logStatus + ", returned=" + strconv.Itoa(len(items))))
		gatewayOK(w, map[string]any{"total": len(items), "recordings": items})

	case "recordings.status":
		var body recordingIDBody
		if !decodeBody(w, r, &body) {
			return
		}
		recordingID := strings.TrimSpace(body.RecordingID)
		if recordingID == "" {
			gatewayErr(w, "INVALID_PARAMS", "recordingId is required")
			return
		}
		// 省略 sourceType 时只查 mobile_app；Capture 需显式指定，传 all 时
		// 合并查询两个来源。先按客户端可见性过滤，避免把隐藏记录当作匹配。
		sources, ok := s.recordingReadSources(w, body.SourceType)
		if !ok {
			return
		}
		var match *recording.Entry
		unavailable := false
		for _, source := range sources {
			entry, found, err := source.store.LookupSourceByID(r.Context(), recordingID)
			if err != nil {
				unavailable = true
				continue
			}
			if !found || !clientlabel.Visible(entry.ClientLabel, auth.scope()) {
				continue
			}
			if match != nil {
				gatewayErr(w, "SOURCE_CONFLICT", "recordingId exists in multiple sources; specify sourceType")
				return
			}
			entry.SourceType = source.source
			match = &entry
		}
		if match != nil {
			gatewayOK(w, recordingDetail(*match))
		} else if unavailable {
			// 无法读取的来源可能包含该 UUID，不能把不可用误报为不存在。
			gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "recording storage unavailable")
		} else {
			gatewayErr(w, "NOT_FOUND", "Recording not found: "+recordingID)
		}

	case "recordings.rename":
		defer s.beginRecordingWrite()()
		var body struct {
			RecordingID string `json:"recordingId"`
			Name        string `json:"name"`
			SourceType  string `json:"sourceType,omitempty"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		recordingID := strings.TrimSpace(body.RecordingID)
		name := strings.TrimSpace(body.Name)
		if recordingID == "" || name == "" {
			gatewayErr(w, "INVALID_PARAMS", "recordingId and name are required")
			return
		}
		store, ok := s.recordingStore(w, body.SourceType, method)
		if !ok {
			return
		}
		if _, ok := prepareRecordingMutation(w, r, auth, store, recordingID, false); !ok {
			return
		}
		entry, ok, err := store.Rename(recordingID, name)
		if err != nil {
			recordingIndexWriteErr(w, err)
			return
		}
		if !ok {
			gatewayErr(w, "NOT_FOUND", "Recording not found: "+recordingID)
			return
		}
		gatewayOK(w, recordingDetail(entry))

	case "recordings.delete":
		defer s.beginRecordingWrite()()
		var body struct {
			RecordingID  string `json:"recordingId"`
			SourceType   string `json:"sourceType"`
			DeleteRemote bool   `json:"deleteRemote"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		recordingID := strings.TrimSpace(body.RecordingID)
		if recordingID == "" {
			gatewayErr(w, "INVALID_PARAMS", "recordingId is required")
			return
		}
		source := strings.TrimSpace(body.SourceType)
		if source == "" {
			source = recording.SourceMobileApp
		}
		store, ok := s.recordingStore(w, source, method)
		if !ok {
			return
		}
		if _, ok := prepareRecordingMutation(w, r, auth, store, recordingID, false); !ok {
			return
		}
		deleted, err := store.Delete(recordingID, !body.DeleteRemote)
		if err != nil {
			recordingIndexWriteErr(w, err)
			return
		}
		if !deleted {
			gatewayErr(w, "NOT_FOUND", "Recording not found: "+recordingID)
			return
		}
		if body.DeleteRemote {
			s.logger.Info(diagnostics.SafeLogText("Recording deleted: " + recordingID + ", sourceType=" + source))
		} else {
			s.logger.Info(diagnostics.SafeLogText("Local recording files cleared: " + recordingID + ", sourceType=" + source))
		}
		gatewayOK(w, map[string]any{"ok": true, "recordingId": recordingID, "sourceType": source, "deletedRemote": body.DeleteRemote})

	default:
		writeJSON(w, 404, errBody("YOOOCLAW_NOT_FOUND", "Unknown path: "+path))
	}
}

// recordingIndexWriteErr 统一索引写盘失败的映射：空间不足必须单独成码，
// 其余情况保持通用内部错误。rename/delete 都只改索引，失败原因一致。
func recordingIndexWriteErr(w http.ResponseWriter, err error) {
	if recording.IsStorageFull(err) {
		gatewayErr(w, "STORAGE_FULL", recording.StorageFullMessage)
		return
	}
	gatewayErr(w, "INTERNAL_ERROR", err.Error())
}

func (s *server) notifyRecordingStatus(event recording.StatusEvent) {
	message := "[recording-status] " + event.RecordingID + " -> " + event.TransferStatus +
		", sourceType=" + event.SourceType + ", audio_status=" + event.AudioStatus
	if event.Error != "" {
		message += " err=" + event.Error
	}
	s.logger.Info(diagnostics.SafeLogText(message))
	store, eventLog := s.recordingStorage, s.recordingEventLog
	if event.SourceType == recording.SourceCaptureApp {
		store, eventLog = s.captureRecordingStorage, s.captureRecordingEventLog
	}
	if eventLog != nil {
		if err := eventLog.Append(event); err != nil {
			s.logger.Warn(diagnostics.SafeLogText("[recording-status] cannot persist event: " + err.Error()))
		}
	}
	// 事件只回给这条录音的来源客户端；来源不明的历史数据（label 空/default）
	// 仍旧广播，否则老录音的转写进度谁都收不到。
	label := ""
	if store != nil {
		if entry, ok := store.FindByID(event.RecordingID); ok && !clientlabel.Shared(entry.ClientLabel) {
			label = entry.ClientLabel
		}
	}
	if egress := s.currentEgress(); egress != nil {
		if err := egress.PushEventTo(label, "recording.status", event); err != nil {
			s.logger.Warn(diagnostics.SafeLogText("[recording-status] outbound delivery failed: " + err.Error()))
		}
	}
}

func recordingListItem(entry recording.Entry, exportable bool) map[string]any {
	result := map[string]any{
		"recordingId":        entry.ID,
		"sourceType":         entry.RecordingSource(),
		"name":               entry.Metadata.Name,
		"duration_sec":       entry.Metadata.DurationSec,
		"duration_display":   recording.FormatDurationDisplay(entry.Metadata.DurationSec),
		"file_size_display":  firstNonEmptyStr(entry.Metadata.FileSizeDisplay, "--"),
		"created_at":         entry.Metadata.CreatedAt,
		"recording_type":     recording.NormalizeRecordingType(entry.Metadata.RecordingType),
		"transfer_status":    entry.Status,
		"audio_status":       entry.AudioStatus,
		"marker_count":       len(entry.Metadata.Markers),
		"has_audio":          entry.AudioFile != "",
		"has_srt":            entry.SrtFile != "",
		"has_transcript":     entry.TranscriptFile != "" || entry.LegacyCaptureTranscript != "",
		"has_summary":        entry.SummaryFile != "",
		"exportable":         exportable,
		"audioFile":          nilIfEmptyStr(entry.AudioFile),
		"transcriptDataFile": nilIfEmptyStr(entry.TranscriptDataFile),
		"transcriptFile":     nilIfEmptyStr(entry.TranscriptFile),
		"summaryFile":        nilIfEmptyStr(entry.SummaryFile),
		"updatedAt":          entry.UpdatedAt,
		"error":              nilIfEmptyStr(entry.LastError),
		"errorCode":          nilIfEmptyStr(entry.ErrorCode),
	}
	for key, value := range entry.Metadata.Extra {
		if _, reserved := result[key]; !reserved && key != "ossTaskId" {
			result[key] = value
		}
	}
	if entry.OssTaskID != "" {
		result["ossTaskId"] = entry.OssTaskID
	}
	return result
}

func recordingDetail(entry recording.Entry) map[string]any {
	title := firstNonEmptyStr(entry.Title, entry.Metadata.Name, entry.ID)
	result := map[string]any{
		"recordingId":        entry.ID,
		"sourceType":         entry.RecordingSource(),
		"name":               entry.Metadata.Name,
		"duration_sec":       entry.Metadata.DurationSec,
		"duration_display":   recording.FormatDurationDisplay(entry.Metadata.DurationSec),
		"file_size_display":  firstNonEmptyStr(entry.Metadata.FileSizeDisplay, "--"),
		"created_at":         entry.Metadata.CreatedAt,
		"recording_type":     recording.NormalizeRecordingType(entry.Metadata.RecordingType),
		"location":           entry.Metadata.Location,
		"oss_audio_url":      entry.Metadata.OssAudioURL,
		"oss_srt_url":        nilIfEmptyStr(entry.Metadata.OssSrtURL),
		"markers":            entry.Metadata.Markers,
		"transfer_status":    entry.Status,
		"audio_status":       entry.AudioStatus,
		"audioFile":          nilIfEmptyStr(entry.AudioFile),
		"srtFile":            nilIfEmptyStr(entry.SrtFile),
		"transcriptDataFile": nilIfEmptyStr(entry.TranscriptDataFile),
		"transcriptFile":     nilIfEmptyStr(entry.TranscriptFile),
		"summaryFile":        nilIfEmptyStr(entry.SummaryFile),
		"title":              title,
		"ingestedAt":         entry.IngestedAt,
		"updatedAt":          entry.UpdatedAt,
		"error":              nilIfEmptyStr(entry.LastError),
		"errorCode":          nilIfEmptyStr(entry.ErrorCode),
	}
	for key, value := range entry.Metadata.Extra {
		if _, reserved := result[key]; !reserved && key != "ossTaskId" {
			result[key] = value
		}
	}
	if entry.OssTaskID != "" {
		result["ossTaskId"] = entry.OssTaskID
	}
	return result
}

func (s *server) resolveConfiguredASR(caller *recording.AsrConfig) *recording.AsrConfig {
	fallback := ""
	if set := s.snapshotCreds(); set.DefaultEntry != nil {
		fallback = set.DefaultEntry.Key
	}
	return recording.ResolveAsrConfig(caller, recording.LoadLocalAsrConfig(s.ctx.Paths.Recordings), fallback,
		config.ResolveCloudHost(s.cfg))
}

func maskedKeyLog(asr *recording.AsrConfig) string {
	if asr != nil && asr.API != nil && strings.TrimSpace(asr.API.APIKey) != "" {
		return ", key=ock-***"
	}
	return ""
}
