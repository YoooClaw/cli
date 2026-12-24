package cli

import (
	"fmt"
	"strconv"
	"time"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/notif"
	"github.com/spf13/cobra"
)

// maxLimit 充当 summary/stats 的"全部"上限（对齐 TS 的 MAX_SAFE_INTEGER 语义）。
const maxLimit = 1 << 60

func addQueryFlags(cmd *cobra.Command) { addQueryFlagsWithLimit(cmd, "100") }

func addQueryFlagsWithLimit(cmd *cobra.Command, defaultLimit string) {
	f := cmd.Flags()
	f.String("from", "", "Start timestamp including offset, such as 2026-03-01T09:00:00Z")
	f.String("to", "", "End timestamp")
	addLastDaysFlag(cmd)
	f.String("app", "", "Filter by app (English and Chinese aliases supported)")
	f.String("sender", "", "Filter by sender or title")
	f.String("conversation-type", "", "Conversation type: group|private")
	f.String("keyword", "", "Search titles, content, senders, and conversation names")
	f.String("client", "", "Filter by clientLabel (all includes every client)")
	f.String("limit", defaultLimit, "Maximum results")
}

func rawQueryFromCmd(cmd *cobra.Command) (notif.RawQueryOpts, error) {
	from, to, err := queryBoundaryFlags(cmd)
	if err != nil {
		return notif.RawQueryOpts{}, err
	}
	return notif.RawQueryOpts{
		From: from, To: to, ToExclusive: cmd.Flags().Changed("last-days"), App: flagStr(cmd, "app"),
		Sender: flagStr(cmd, "sender"), ConversationType: flagStr(cmd, "conversation-type"),
		Keyword: flagStr(cmd, "keyword"), Client: flagStr(cmd, "client"), Limit: flagStr(cmd, "limit"),
	}, nil
}

func newNotificationCmd() *cobra.Command {
	c := &cobra.Command{Use: "notification", Short: "Query notifications 🟢"}

	search := &cobra.Command{Use: "search", Short: "Search notifications, newest first", Args: cobra.NoArgs, RunE: run(notificationSearch)}
	addQueryFlags(search)

	summary := &cobra.Command{Use: "summary", Short: "Aggregate notifications and sample recent entries for summarization", Args: cobra.NoArgs, RunE: run(notificationSummary)}
	addQueryFlags(summary)
	summary.Flags().String("sample", "30", "Number of recent samples")
	summary.Flags().String("top", "10", "Number of ranked entries")

	stats := &cobra.Command{Use: "stats", Short: "Aggregate by dimension", Args: cobra.NoArgs, RunE: run(notificationStats)}
	stats.Flags().String("from", "", "YYYY-MM-DD or ISO 8601 (defaults to seven days ago)")
	stats.Flags().String("to", "", "YYYY-MM-DD or ISO 8601 (defaults to today)")
	addLastDaysFlag(stats)
	stats.Flags().String("app", "", "Include only this app")
	stats.Flags().String("sender", "", "Include only this sender or title")
	stats.Flags().String("client", "", "Filter by clientLabel (all includes every client)")
	stats.Flags().String("dim", "all", "date|app|sender|hour|client|all")

	storagePath := &cobra.Command{Use: "storage-path", Short: "Print the absolute notifications directory", Args: cobra.NoArgs, RunE: run(notificationStoragePath)}

	today := &cobra.Command{Use: "+today", Short: "Show today's notifications", Args: cobra.NoArgs, RunE: run(notificationToday)}
	today.Flags().String("client", "", "Filter by clientLabel (all includes every client)")
	recent := &cobra.Command{Use: "+recent", Short: "Show notifications from the last hour", Args: cobra.NoArgs, RunE: run(notificationRecent)}
	recent.Flags().String("client", "", "Filter by clientLabel (all includes every client)")
	unread := &cobra.Command{Use: "+unread", Short: "Reserved: unread notifications", Args: cobra.NoArgs, RunE: run(notificationUnread)}

	c.AddCommand(search, summary, newSummaryJobCmd(), stats, storagePath, today, recent, unread)
	return c
}

func notificationSearch(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	raw, err := rawQueryFromCmd(cmd)
	if err != nil {
		return nil, err
	}
	opts, err := notif.BuildQueryOptions(raw, 100)
	if err != nil {
		return nil, err
	}
	return toAnySlice(notif.Query(ctx.Paths.Notifications, opts)), nil
}

func notificationSummary(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	sample := atoiDefault(flagStr(cmd, "sample"), 30)
	top := atoiDefault(flagStr(cmd, "top"), 10)
	raw, err := rawQueryFromCmd(cmd)
	if err != nil {
		return nil, err
	}
	// 显式传 --limit 时聚合最近 N 条（供「总结约 X 条」场景）；
	// 不传时维持原行为：聚合范围内全部通知。
	limitRaw := raw.Limit
	raw.Limit = ""
	opts, err := notif.BuildQueryOptions(raw, maxLimit)
	if err != nil {
		return nil, err
	}
	if cmd.Flags().Changed("limit") {
		n, err := strconv.Atoi(limitRaw)
		if err != nil || n <= 0 {
			return nil, errs.New(errs.CodeInvalidArgument, "--limit must be a positive integer")
		}
		opts.Limit = n
	}
	items := notif.Query(ctx.Paths.Notifications, opts)
	return map[string]any{
		"ok":         true,
		"total":      len(items),
		"range":      map[string]any{"from": nilIfEmpty(raw.From), "to": nilIfEmpty(raw.To)},
		"topApps":    notif.TopCounts(items, notif.AppLabel, top),
		"topSenders": notif.TopCounts(items, notif.SenderLabel, top),
		"sample":     toAnySlice(sliceN(items, sample)),
	}, nil
}

func notificationStats(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	fromRaw, toRaw, err := queryBoundaryFlags(cmd)
	if err != nil {
		return nil, err
	}
	if fromRaw == "" {
		fromRaw = localDaysAgo(7)
	}
	if toRaw == "" {
		toRaw = localToday()
	}
	from, err := notif.ParseStatsBoundary(fromRaw, "--from")
	if err != nil {
		return nil, err
	}
	to, err := notif.ParseStatsBoundary(toRaw, "--to")
	if err != nil {
		return nil, err
	}
	if from.StartTs.After(to.EndTs) {
		return nil, errs.New(errs.CodeInvalidArgument, "--from must not be later than --to")
	}
	dim := flagStr(cmd, "dim")
	if dim == "" {
		dim = "all"
	}
	allowed := map[string]bool{"date": true, "app": true, "sender": true, "hour": true, "client": true, "all": true}
	if !allowed[dim] {
		return nil, errs.New(errs.CodeInvalidArgument, "--dim must be date|app|sender|hour|client|all")
	}
	opts := notif.QueryOptions{
		App: flagStr(cmd, "app"), Sender: flagStr(cmd, "sender"), Client: flagStr(cmd, "client"),
		Limit: maxLimit, FromTs: from.ExactTs, ToTs: to.ExactTs, ToExclusive: cmd.Flags().Changed("last-days"),
		FromDateKey: from.MinDateKey, ToDateKey: to.MaxDateKey,
	}
	items := notif.Query(ctx.Paths.Notifications, opts)

	dims := map[string]any{
		"date":   notif.TopCounts(items, func(n notif.StoredNotification) string { return notif.TsLocalDate(n.Timestamp) }, maxLimit),
		"app":    notif.TopCounts(items, notif.AppLabel, maxLimit),
		"sender": notif.TopCounts(items, notif.SenderLabel, maxLimit),
		"hour":   notif.TopCounts(items, func(n notif.StoredNotification) string { return notif.TsLocalHour(n.Timestamp) }, maxLimit),
		"client": notif.TopCounts(items, notif.ClientLabelOf, maxLimit),
	}
	out := map[string]any{
		"ok": true, "total": len(items),
		"range": map[string]any{"from": from.Raw, "to": to.Raw}, "dim": dim,
	}
	if dim == "all" {
		for k, v := range dims {
			out[k] = v
		}
	} else {
		out[dim] = dims[dim]
	}
	return out, nil
}

func notificationStoragePath(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	return map[string]any{"ok": true, "path": ctx.Paths.Notifications}, nil
}

func notificationToday(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	now := contextQueryNow().In(time.Local)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	end := start.AddDate(0, 0, 1)
	opts := notif.QueryOptions{
		FromTs: &start, ToTs: &end, ToExclusive: true, Limit: maxLimit,
		FromDateKey: start.Format(time.DateOnly), ToDateKey: start.Format(time.DateOnly),
		Client: flagStr(cmd, "client"),
	}
	return toAnySlice(notif.Query(ctx.Paths.Notifications, opts)), nil
}

func notificationRecent(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	fromTime := time.Now().Add(-time.Hour)
	opts := notif.QueryOptions{
		Limit: maxLimit, Client: flagStr(cmd, "client"), FromTs: &fromTime,
		FromDateKey: fromTime.In(time.Local).Format("2006-01-02"),
	}
	return toAnySlice(notif.Query(ctx.Paths.Notifications, opts)), nil
}

func notificationUnread(_ *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	return nil, errs.New(errs.CodeNotImplemented, "+unread is reserved until notification read status is supported")
}

// ── helpers ──
// 注：聚合原语 TopCounts / AppLabel / SenderLabel / ClientLabelOf / TsLocalDate /
// TsLocalHour / ParseStatsBoundary 已下沉到 internal/notif（CLI 与 yclib 共用，
// 见 arc-cli-library-integration §6 单一真相源）。

func toAnySlice(items []notif.StoredNotification) []any {
	out := make([]any, 0, len(items))
	for _, it := range items {
		out = append(out, it)
	}
	return out
}

func sliceN(items []notif.StoredNotification, n int) []notif.StoredNotification {
	if n < len(items) {
		return items[:n]
	}
	return items
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	var n int
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil {
		return def
	}
	return n
}

func localToday() string        { return time.Now().Format("2006-01-02") }
func localDaysAgo(n int) string { return time.Now().AddDate(0, 0, -n).Format("2006-01-02") }
