package daemon

import (
	"fmt"
	"net/http"
	"time"

	"github.com/YoooClaw/cli/internal/contextevent"
	"github.com/YoooClaw/cli/internal/relay"
	"github.com/YoooClaw/cli/internal/voice"
)

// handleVoiceHistoryIngest 接收 Capture 经 messageBridge/send 转发的口述历史批量上报。
// 外层请求体不合法或缺少 items 数组返回 400；单条格式错误逐条跳过计入 invalid 并返回 200。
func (s *server) handleVoiceHistoryIngest(w http.ResponseWriter, r *http.Request) {
	var body voice.Payload
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Items == nil {
		writeJSON(w, http.StatusBadRequest, errBody("INVALID_PARAMS", "items must be a JSON array"))
		return
	}
	result := s.voiceStorage.Ingest(body.Items)
	if result.Ingested > 0 {
		s.st.mu.Lock()
		s.st.lastIngest = time.Now().UTC().Format(time.RFC3339)
		s.st.ingestCount += result.Ingested
		s.st.mu.Unlock()
		s.publishContext(
			"voice",
			"append",
			"",
			result.Ingested,
			result.Failed > 0 || result.Invalid > 0,
			"records",
			contextevent.Details{ChangedDates: result.ChangedDates},
		)
	}
	reqID := r.Header.Get(relay.InternalRequestIDHeader)
	logReceipt := s.logger.Info
	if result.Failed > 0 {
		logReceipt = s.logger.Error
	} else if result.SkippedHistoryDays > 0 {
		logReceipt = s.logger.Warn
	}
	logReceipt(fmt.Sprintf(
		"[voice-history] requestId=%s received=%d ingested=%d deduped=%d invalid=%d failed=%d skippedHistoryDays=%d",
		reqID, result.Received, result.Ingested, result.Deduped, result.Invalid, result.Failed, result.SkippedHistoryDays,
	))
	writeJSON(w, http.StatusOK, result)
}
