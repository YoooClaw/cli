package cli

import (
	"context"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/capturerecording"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/prompt"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/spf13/cobra"
)

func newRecordingCmd() *cobra.Command {
	c := &cobra.Command{Use: "recording", Short: "Query recordings and configure ASR 🟢"}

	list := &cobra.Command{Use: "list", Short: "List recordings 🟢", Args: cobra.NoArgs, RunE: run(recordingList)}
	list.Flags().String("status", "", "Filter by recording source status")
	list.Flags().String("client", "", "Filter by clientLabel (all includes every client)")
	list.Flags().String("from", "", "Inclusive start (ISO 8601 or local YYYY-MM-DD)")
	list.Flags().String("to", "", "Exclusive end (ISO 8601 or local YYYY-MM-DD)")
	addLastDaysFlag(list)
	list.Flags().String("source", "all", "Recording source: all | mobile_app | capture_app (smart_hardware aliases mobile_app)")
	status := &cobra.Command{Use: "status <id>", Short: "Show recording details 🟢", Args: cobra.ExactArgs(1), RunE: run(recordingStatusCmd)}
	status.Flags().String("source", "all", "Recording source: all | mobile_app | capture_app (smart_hardware aliases mobile_app)")
	storagePath := &cobra.Command{Use: "storage-path", Short: "Print the absolute recording storage directory 🟢", Args: cobra.NoArgs, RunE: run(recordingStoragePath)}

	setupAsr := &cobra.Command{Use: "setup-asr", Short: "Configure ASR transcription interactively 🟢", Args: cobra.NoArgs, RunE: run(recordingSetupAsr)}
	setupAsr.Flags().String("mode", "", "api | local (defaults to api)")
	setupAsr.Flags().String("api-key", "", "API mode: optional; defaults to the account ock- key")
	setupAsr.Flags().String("endpoint", "", "API mode: custom model-proxy endpoint")
	setupAsr.Flags().String("language", "", "API mode: language hint such as auto / zh / zh-CN / zh-TW / zh-Hant / en")
	setupAsr.Flags().String("model", "", "Local mode: Whisper model name")
	setupAsr.Flags().Bool("non-interactive", false, "Build configuration from arguments without the wizard")

	events := &cobra.Command{Use: "events", Short: "Read recording status events (JSONL)", Args: cobra.NoArgs, RunE: run(recordingEvents)}
	events.Flags().String("id", "", "Filter events by recording")
	events.Flags().String("since", "", "Lookback window, such as 10m / 1h / 24h")
	events.Flags().Bool("watch", false, "Follow new events (this build returns a snapshot)")
	events.Flags().String("limit", "200", "Maximum number of results")

	latest := &cobra.Command{Use: "+latest", Short: "Show the latest recording", Args: cobra.NoArgs, RunE: run(recordingLatest)}
	latest.Flags().String("source", "all", "Recording source: all | mobile_app | capture_app (smart_hardware aliases mobile_app)")
	today := &cobra.Command{Use: "+today", Short: "List recordings for the current local calendar day", Args: cobra.NoArgs, RunE: run(recordingToday)}
	today.Flags().String("status", "", "Filter by recording source status")
	today.Flags().String("client", "", "Filter by clientLabel (all includes every client)")
	today.Flags().String("source", "all", "Recording source: all | mobile_app | capture_app (smart_hardware aliases mobile_app)")

	deleteCmd := &cobra.Command{Use: "delete <id>", Short: "Delete a recording, its index entry and local files", Args: cobra.ExactArgs(1), RunE: run(recordingDelete)}
	deleteCmd.Flags().String("source", recordingSourceMobileApp, "Recording source: mobile_app | capture_app (smart_hardware aliases mobile_app)")
	deleteCmd.Flags().Bool("local-only", false, "Remove only local files and retain the index for download")
	deleteCmd.Flags().Bool("yes", false, "Skip deletion confirmation (required for non-interactive calls)")

	c.AddCommand(list, status, storagePath, setupAsr, events, latest, today, deleteCmd)
	return c
}

// parseRecordingDeleteSource 只接受可写的两种来源；删除不像查询那样有 all。
func parseRecordingDeleteSource(raw string) (string, error) {
	switch source := strings.ToLower(strings.TrimSpace(raw)); source {
	case "", recordingSourceMobileApp, recordingSourceSmartHardware:
		return recordingSourceMobileApp, nil
	case capturerecording.SourceType:
		return capturerecording.SourceType, nil
	default:
		return "", errs.Newf(errs.CodeInvalidArgument,
			"--source must be mobile_app or capture_app (smart_hardware aliases mobile_app; got %q)", raw)
	}
}

// recordingDelete 通过 daemon 的 recordings.delete 删除录音。索引与文件由 daemon
// 在同一把锁内更新，避免直接改 index.json 后被内存快照覆盖。
func recordingDelete(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	source, err := parseRecordingDeleteSource(flagStr(cmd, "source"))
	if err != nil {
		return nil, err
	}
	localOnly := flagBool(cmd, "local-only")
	if !flagBool(cmd, "yes") {
		question := "Delete recording `" + args[0] + "` and its local files and index entry?"
		if localOnly {
			question = "Clear local files for recording `" + args[0] + "` and retain its index entry for download?"
		}
		ok, err := prompt.Confirm(question, false)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errs.New(errs.CodeConfirmationRequired, "Cancelled")
		}
	}
	if err := daemon.AssertRunning(ctx.Paths); err != nil {
		return nil, err
	}
	status, result, err := daemon.NewClient(ctx.Paths).Request("POST", "/gateway/recordings.delete", map[string]any{
		"recordingId":  args[0],
		"sourceType":   source,
		"deleteRemote": !localOnly,
	})
	if err != nil {
		return nil, err
	}
	return daemon.CheckedResponse(status, result)
}

func recToListItem(r recording.Entry, sourceType string) map[string]any {
	return map[string]any{
		"id": r.ID, "source_type": sourceType,
		"source_name": recordingSourceName(sourceType),
		"clientLabel": labelOrLegacy2(r.ClientLabel), "name": r.Metadata.Name,
		"title":        nilIfEmpty(r.Title),
		"duration_ms":  int64(r.Metadata.DurationSec * 1000),
		"duration_sec": r.Metadata.DurationSec, "duration_display": recording.FormatDurationDisplay(r.Metadata.DurationSec),
		"status":            r.Status,
		"file_size_display": firstNonEmpty(r.Metadata.FileSizeDisplay, "--"),
		"audio_status":      r.AudioStatus,
		"has_audio":         r.AudioFile != "", "has_srt": r.SrtFile != "",
		"has_transcript": r.TranscriptFile != "", "has_summary": r.SummaryFile != "",
		"missing_artifacts": []string{},
		"created_at":        r.Metadata.CreatedAt, "updated_at": r.UpdatedAt, "error": nilIfEmpty(r.LastError),
	}
}

const (
	recordingSourceAll               = "all"
	recordingSourceMobileApp         = "mobile_app"
	recordingSourceSmartHardware     = "smart_hardware" // 兼容旧参数的别名，内部统一为 mobile_app
	recordingSourceSmartHardwareName = "YoooClaw smart hardware"
)

func recordingSourceName(sourceType string) string {
	if sourceType == capturerecording.SourceType {
		return capturerecording.SourceName
	}
	return recordingSourceSmartHardwareName
}

type recordingQueryItem struct {
	id         string
	sourceType string
	occurredAt time.Time
	hasTime    bool
	list       map[string]any
	detail     map[string]any
}

func parseRecordingSource(raw string) (string, error) {
	source := strings.ToLower(strings.TrimSpace(raw))
	if source == "" {
		source = recordingSourceAll
	}
	switch source {
	case recordingSourceAll, recordingSourceMobileApp, capturerecording.SourceType:
		return source, nil
	case recordingSourceSmartHardware:
		// 旧参数保留为别名，查询与输出统一使用网关枚举。
		return recordingSourceMobileApp, nil
	default:
		return "", errs.Newf(errs.CodeInvalidArgument,
			"--source must be all, mobile_app, or capture_app (smart_hardware aliases mobile_app; got %q)", raw)
	}
}

func recordingList(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	from, to, err := parseQueryBounds(cmd, parseRecordingBoundary)
	if err != nil {
		return nil, err
	}
	if from != nil && to != nil && !from.Before(*to) {
		return nil, errs.New(errs.CodeInvalidArgument, "--from must be earlier than --to")
	}
	return recordingListRange(cmd.Context(), ctx, flagStr(cmd, "status"), flagStr(cmd, "client"), flagStr(cmd, "source"), from, to)
}

// captureToListItem builds legacy Capture fallback entries through the same
// schema as gateway-index entries, then adds the legacy-only extras.
func captureToListItem(item capturerecording.Item) map[string]any {
	entry := recording.Entry{
		ID: item.ID,
		Metadata: recording.Metadata{
			Name: item.Title, CreatedAt: item.RecordedAt,
			DurationSec: float64(item.DurationMS) / 1000,
		},
		Status:         item.Status,
		AudioFile:      stringOrEmpty(item.AudioRelPath),
		TranscriptFile: stringOrEmpty(item.TranscriptRelPath),
		SummaryFile:    stringOrEmpty(item.SummaryRelPath),
		Title:          item.Title,
	}
	list := recToListItem(entry, capturerecording.SourceType)
	// Legacy items carry file facts rather than index paths; keep the actual
	// presence flags instead of the rel-path approximation.
	list["has_audio"], list["has_transcript"], list["has_summary"] = item.HasAudio, item.HasTranscript, item.HasSummary
	list["missing_artifacts"] = nonNilStrings(item.MissingArtifacts)
	list["recorded_at"] = item.RecordedAt
	list["diagnostics"] = nonNilStrings(item.Diagnostics)
	return list
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func captureDetail(item capturerecording.Item) map[string]any {
	detail := captureToListItem(item)
	// Fill the same detail schema as recordingDetail; legacy entries have no
	// markers/SRT/ingest state, but consumers must not see missing keys.
	detail["location"] = nil
	detail["markers"] = []any{}
	detail["srtFile"] = nil
	detail["transcriptDataFile"] = nil
	detail["ingestedAt"] = ""
	detail["updatedAt"] = ""
	detail["audioFile"] = stringPointerValue(item.AudioRelPath)
	detail["transcriptFile"] = stringPointerValue(item.TranscriptRelPath)
	detail["summaryFile"] = stringPointerValue(item.SummaryRelPath)
	detail["audio_path"] = stringPointerValue(item.AudioPath)
	detail["transcript_path"] = stringPointerValue(item.TranscriptPath)
	detail["summary_path"] = stringPointerValue(item.SummaryPath)
	return detail
}

func queryRecordings(queryCtx context.Context, ctx *clictx.Context, status, client, source string, from, to *time.Time) ([]recordingQueryItem, error) {
	source, err := parseRecordingSource(source)
	if err != nil {
		return nil, err
	}
	items := make([]recordingQueryItem, 0)
	appendEntries := func(entries []recording.Entry, sourceType string) {
		for _, entry := range entries {
			if entry.LegacyCaptureDeleted {
				continue
			}
			if status != "" && entry.Status != status ||
				client != "" && client != "all" && labelOrLegacy2(entry.ClientLabel) != client {
				continue
			}
			occurredAt, hasTime := recording.EffectiveTime(entry)
			if (from != nil || to != nil) && !hasTime ||
				from != nil && occurredAt.Before(*from) || to != nil && !occurredAt.Before(*to) {
				continue
			}
			list, detail := recToListItem(entry, sourceType), recordingDetail(entry, sourceType)
			if sourceType == capturerecording.SourceType {
				addCaptureUploadPaths(capturerecording.RecordingsPath(ctx.Paths.Voice), entry, list, detail)
			}
			items = append(items, recordingQueryItem{
				id: entry.ID, sourceType: sourceType,
				occurredAt: occurredAt, hasTime: hasTime, list: list, detail: detail,
			})
		}
	}
	// The gateway index is authoritative for any ID it knows. The legacy daily
	// index only fills in recordings that were never migrated, so an uploaded
	// recording can never be overridden by stale local state.
	uploadedCaptureIDs := map[string]bool{}
	if source == recordingSourceAll || source == recordingSourceMobileApp {
		appendEntries(recording.ReadIndex(ctx.Paths.Recordings), recordingSourceMobileApp)
	}
	if source == recordingSourceAll || source == capturerecording.SourceType {
		entries := recording.ReadIndex(capturerecording.RecordingsPath(ctx.Paths.Voice))
		for _, entry := range entries {
			uploadedCaptureIDs[entry.ID] = true
		}
		appendEntries(entries, capturerecording.SourceType)
	}
	// Legacy Capture entries have no clientLabel, so they cannot satisfy a
	// --client filter; skip the legacy source instead of returning mismatches.
	if (source == recordingSourceAll || source == capturerecording.SourceType) && (client == "" || client == "all") {
		legacy, err := capturerecording.List(queryCtx, ctx.Paths.Voice, capturerecording.Query{From: from, To: to, Status: status})
		if err != nil {
			return nil, err
		}
		for _, item := range legacy {
			if uploadedCaptureIDs[item.ID] {
				continue
			}
			items = append(items, recordingQueryItem{
				id: item.ID, sourceType: capturerecording.SourceType,
				occurredAt: item.RecordedTime, hasTime: true,
				list: captureToListItem(item), detail: captureDetail(item),
			})
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].hasTime != items[j].hasTime {
			return items[i].hasTime
		}
		if !items[i].occurredAt.Equal(items[j].occurredAt) {
			return items[i].occurredAt.After(items[j].occurredAt)
		}
		if items[i].id != items[j].id {
			return items[i].id > items[j].id
		}
		return items[i].sourceType < items[j].sourceType
	})
	return items, nil
}

func recordingListRange(queryCtx context.Context, ctx *clictx.Context, status, client, source string, from, to *time.Time) (map[string]any, error) {
	source, err := parseRecordingSource(source)
	if err != nil {
		return nil, err
	}
	items, err := queryRecordings(queryCtx, ctx, status, client, source, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]any, len(items))
	for i := range items {
		out[i] = items[i].list
	}
	return map[string]any{"ok": true, "source": source, "total": len(out), "recordings": out}, nil
}

func parseRecordingBoundary(raw, flagName string) (*time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parsed, ok := recording.ParseTime(raw)
	if !ok {
		return nil, errs.Newf(errs.CodeInvalidArgument,
			"%s must be an ISO 8601 timestamp or YYYY-MM-DD (got %q)", flagName, raw)
	}
	return &parsed, nil
}

func recordingDetail(r recording.Entry, sourceType string) map[string]any {
	var markers any = r.Metadata.Markers
	if markers == nil {
		markers = []any{}
	}
	return map[string]any{
		"id": r.ID, "source_type": sourceType,
		"source_name": recordingSourceName(sourceType),
		"clientLabel": labelOrLegacy2(r.ClientLabel), "name": r.Metadata.Name,
		"recorded_at":       r.Metadata.CreatedAt,
		"duration_ms":       int64(r.Metadata.DurationSec * 1000),
		"duration_sec":      r.Metadata.DurationSec,
		"duration_display":  recording.FormatDurationDisplay(r.Metadata.DurationSec),
		"file_size_display": firstNonEmpty(r.Metadata.FileSizeDisplay, "--"),
		"status":            r.Status, "created_at": r.Metadata.CreatedAt, "location": r.Metadata.Location,
		"audio_status": r.AudioStatus,
		"has_audio":    r.AudioFile != "", "has_srt": r.SrtFile != "",
		"has_transcript": r.TranscriptFile != "", "has_summary": r.SummaryFile != "",
		"missing_artifacts": []string{},
		"markers":           markers, "audioFile": nilIfEmpty(r.AudioFile), "srtFile": nilIfEmpty(r.SrtFile),
		"transcriptDataFile": nilIfEmpty(r.TranscriptDataFile), "transcriptFile": nilIfEmpty(r.TranscriptFile),
		"summaryFile": nilIfEmpty(r.SummaryFile), "title": nilIfEmpty(r.Title), "error": nilIfEmpty(r.LastError),
		"ingestedAt": r.IngestedAt, "updatedAt": r.UpdatedAt, "updated_at": r.UpdatedAt,
	}
}

func recordingStatusCmd(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	source, err := parseRecordingSource(flagStr(cmd, "source"))
	if err != nil {
		return nil, err
	}
	items, err := queryRecordings(cmd.Context(), ctx, "", "", source, nil, nil)
	if err != nil {
		return nil, err
	}
	matches := make([]recordingQueryItem, 0, 2)
	for _, item := range items {
		if item.id == args[0] {
			matches = append(matches, item)
		}
	}
	if len(matches) == 0 {
		return nil, errs.New(errs.CodeNotFound, "Recording not found: "+args[0])
	}
	if len(matches) > 1 && source == recordingSourceAll {
		sources := make([]string, len(matches))
		for i := range matches {
			sources[i] = matches[i].sourceType
		}
		return nil, errs.New(errs.CodeInvalidArgument, "Recording ID exists in multiple sources. Select one with --source",
			map[string]any{"id": args[0], "sources": sources})
	}
	return map[string]any{"ok": true, "recording": matches[0].detail}, nil
}

func recordingStoragePath(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	return map[string]any{
		"ok": true, "path": ctx.Paths.Recordings,
		"sources": map[string]any{
			recordingSourceMobileApp: map[string]any{
				"path": ctx.Paths.Recordings, "index": filepath.Join(ctx.Paths.Recordings, "index.json"),
			},
			capturerecording.SourceType: map[string]any{
				"path":    capturerecording.RecordingsPath(ctx.Paths.Voice),
				"index":   filepath.Join(capturerecording.RecordingsPath(ctx.Paths.Voice), "index.json"),
				"history": capturerecording.HistoryPath(ctx.Paths.Voice),
			},
		},
	}, nil
}

func recordingLatest(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	source, err := parseRecordingSource(flagStr(cmd, "source"))
	if err != nil {
		return nil, err
	}
	items, err := queryRecordings(cmd.Context(), ctx, "", "", source, nil, nil)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return map[string]any{"ok": true, "recording": nil}, nil
	}
	return map[string]any{"ok": true, "recording": items[0].detail}, nil
}

var recordingQueryNow = time.Now

func recordingToday(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	now := recordingQueryNow().In(time.Local)
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	to := from.AddDate(0, 0, 1)
	result, err := recordingListRange(cmd.Context(), ctx, flagStr(cmd, "status"), flagStr(cmd, "client"), flagStr(cmd, "source"), &from, &to)
	if err != nil {
		return nil, err
	}
	result["date"] = from.Format("2006-01-02")
	result["from"] = from.Format(time.RFC3339)
	result["to"] = to.Format(time.RFC3339)
	return result, nil
}

var sinceRE = regexp.MustCompile(`^(\d+)([smhd])$`)

func parseSince(input string) (*time.Time, error) {
	if input == "" {
		return nil, nil
	}
	m := sinceRE.FindStringSubmatch(strings.TrimSpace(input))
	if m == nil {
		return nil, errs.Newf(errs.CodeInvalidArgument, `--since must use a number followed by s/m/h/d (got "%s")`, input)
	}
	n, _ := strconv.Atoi(m[1])
	unit := map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	t := time.Now().Add(-time.Duration(n) * unit)
	return &t, nil
}

func recordingEvents(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	paths := map[string]string{
		recordingSourceMobileApp:    filepath.Join(ctx.Paths.Recordings, "state", "events.jsonl"),
		capturerecording.SourceType: filepath.Join(capturerecording.RecordingsPath(ctx.Paths.Voice), "state", "events.jsonl"),
	}
	limit := atoiDefault(flagStr(cmd, "limit"), 200)
	since, err := parseSince(flagStr(cmd, "since"))
	if err != nil {
		return nil, err
	}
	id := flagStr(cmd, "id")
	type timedEvent struct {
		event recording.Event
		at    time.Time
		valid bool
	}
	merged := make([]timedEvent, 0)
	// 默认合并两个来源的事件流；每条事件自带 sourceType，合并后仍可区分来源。
	for _, source := range []string{recordingSourceMobileApp, capturerecording.SourceType} {
		for _, e := range recording.ReadEvents(paths[source]) {
			if value, _ := e["sourceType"].(string); value == "" {
				// 旧版本事件没有 sourceType，按所在文件补齐。
				e["sourceType"] = source
			}
			if id != "" && e["recordingId"] != id {
				continue
			}
			tsStr, _ := e["ts"].(string)
			ts, ok := parseEventTime(tsStr)
			if since != nil && (!ok || ts.Before(*since)) {
				continue
			}
			merged = append(merged, timedEvent{event: e, at: ts, valid: ok})
		}
	}
	// 时间不可解析的事件按原始顺序排在最前，避免它们挤掉最近的事件。
	sort.SliceStable(merged, func(i, j int) bool {
		if merged[i].valid != merged[j].valid {
			return !merged[i].valid
		}
		if !merged[i].valid {
			return false
		}
		return merged[i].at.Before(merged[j].at)
	})
	if len(merged) > limit {
		merged = merged[len(merged)-limit:]
	}
	events := make([]any, 0, len(merged))
	for _, item := range merged {
		events = append(events, item.event)
	}
	return map[string]any{"ok": true, "paths": paths, "total": len(events), "events": events}, nil
}

func parseEventTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func recordingSetupAsr(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	mode := strings.ToLower(firstNonEmpty(flagStr(cmd, "mode"), "api"))
	apiKey := flagStr(cmd, "api-key")
	endpoint := flagStr(cmd, "endpoint")
	language := flagStr(cmd, "language")
	model := flagStr(cmd, "model")

	if !flagBool(cmd, "non-interactive") && prompt.IsInteractive() {
		var err error
		if mode, err = prompt.Ask("ASR mode（api / local）", mode); err != nil {
			return nil, err
		}
		mode = strings.ToLower(mode)
		if mode == "api" {
			if apiKey, err = prompt.Ask("API key (leave blank to use the account ock- key)", apiKey); err != nil {
				return nil, err
			}
			if endpoint, err = prompt.Ask("Model-proxy endpoint (leave blank for default)", endpoint); err != nil {
				return nil, err
			}
			if language, err = prompt.Ask("Language hint (auto / zh / zh-CN / zh-TW / zh-Hant / en)", firstNonEmpty(language, "auto")); err != nil {
				return nil, err
			}
		} else if mode == "local" {
			if model, err = prompt.Ask("Whisper model (leave blank for recommended value)", model); err != nil {
				return nil, err
			}
		}
	}
	if mode != "api" && mode != "local" {
		return nil, errs.Newf(errs.CodeInvalidArgument, `--mode must be api or local (got "%s")`, mode)
	}

	cfg := buildAsrConfig(mode, apiKey, endpoint, language, model)
	if err := fsutil.EnsureDir(ctx.Paths.Recordings, fsutil.DirMode); err != nil {
		return nil, err
	}
	path := filepath.Join(ctx.Paths.Recordings, "asr-config.json")
	if err := fsutil.WriteJSON(path, cfg, fsutil.ConfigFileMode); err != nil {
		return nil, err
	}
	var keyConfigured any = "n/a"
	if mode == "api" {
		if apiKey != "" {
			keyConfigured = true
		} else {
			keyConfigured = "fallback-to-account"
		}
	}
	return map[string]any{"ok": true, "path": path, "mode": mode, "keyConfigured": keyConfigured}, nil
}

func buildAsrConfig(mode, apiKey, endpoint, language, model string) map[string]any {
	if mode == "api" {
		api := map[string]any{}
		if apiKey != "" {
			api["apiKey"] = apiKey
		}
		if endpoint != "" {
			api["endpoint"] = endpoint
		}
		if language != "" {
			api["language"] = language
		}
		if len(api) > 0 {
			return map[string]any{"mode": mode, "api": api}
		}
		return map[string]any{"mode": mode}
	}
	local := map[string]any{}
	if model != "" {
		local["model"] = model
	}
	if len(local) > 0 {
		return map[string]any{"mode": mode, "local": local}
	}
	return map[string]any{"mode": mode}
}

func labelOrLegacy2(label string) string {
	if label == "" {
		return "legacy"
	}
	return label
}
