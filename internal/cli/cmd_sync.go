package cli

import (
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/contextdata"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/notif"
	"github.com/spf13/cobra"
)

func newSyncCmd() *cobra.Command {
	c := &cobra.Command{Use: "sync", Short: "Deliver synced data to memory in batches (defaults to notifications) 🟢"}

	scan := &cobra.Command{
		Use: "scan", Short: "Scan pending data for the source (defaults to today locally; reminders include all current changes)",
		Args: cobra.NoArgs, RunE: run(syncScan),
	}
	addScopeFlags(scan)

	next := &cobra.Command{
		Use: "next", Short: "Return the next batch and acknowledgment parameters (index for notifications, token otherwise)",
		Args: cobra.NoArgs, RunE: run(syncNext),
	}
	addScopeFlags(next)

	fetch := &cobra.Command{
		Use: "fetch", Short: "Get pending notifications for a date",
		Args: cobra.NoArgs, RunE: run(syncFetch),
	}
	fetch.Flags().String("date", "", "Notification date (YYYY-MM-DD)")
	fetch.Flags().String("max-end-index", "", "Maximum endIndex for this snapshot")

	commit := &cobra.Command{
		Use: "commit", Short: "Acknowledge the current batch for a date",
		Args: cobra.NoArgs, RunE: run(syncCommit),
	}
	commit.Flags().String("date", "", "Notification date (YYYY-MM-DD)")
	commit.Flags().String("end-index", "", "endIndex returned by fetch for this batch")

	c.PersistentFlags().String("source", "notifications", "notifications|calendars|locations|health-data|web-pages|reminders")
	commit.Flags().String("token", "", "Exact batch token from next (sources other than notifications)")
	c.AddCommand(scan, next, fetch, commit)
	return c
}

// addScopeFlags 给 scan / next 挂上统一的日期范围筛选 flags。
func addScopeFlags(c *cobra.Command) {
	c.Flags().Bool("all", false, "Process unacknowledged data and revisions for all dates")
	c.Flags().String("date", "", "Process only this date (YYYY-MM-DD)")
	c.Flags().String("from-date", "", "Process dates on or after YYYY-MM-DD")
	c.Flags().String("to-date", "", "Process dates on or before YYYY-MM-DD")
}

// resolveScope defaults date-based sources to today and reminders to current revisions.
func resolveScope(cmd *cobra.Command) (notif.SyncScope, error) {
	if flagStr(cmd, "source") == "reminders" && !cmd.Flags().Changed("all") && !cmd.Flags().Changed("date") && !cmd.Flags().Changed("from-date") && !cmd.Flags().Changed("to-date") {
		return notif.ResolveScanScope(notif.SyncScopeOptions{All: true})
	}
	return notif.ResolveScanScope(notif.SyncScopeOptions{
		All:      flagBool(cmd, "all"),
		Date:     flagStr(cmd, "date"),
		FromDate: flagStr(cmd, "from-date"),
		ToDate:   flagStr(cmd, "to-date"),
	})
}

func syncScan(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if source := flagStr(cmd, "source"); source != "notifications" {
		scope, err := resolveScope(cmd)
		if err != nil {
			return nil, err
		}
		return syncSourceNext(ctx, source, contextdata.Options{All: scope.Mode == "all", From: scope.FromDate, To: scope.ToDate}, true)
	}
	scope, err := resolveScope(cmd)
	if err != nil {
		return nil, err
	}
	return notif.ScanSync(ctx.Paths.Notifications, scope), nil
}

func syncNext(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if source := flagStr(cmd, "source"); source != "notifications" {
		scope, err := resolveScope(cmd)
		if err != nil {
			return nil, err
		}
		return syncSourceNext(ctx, source, contextdata.Options{All: scope.Mode == "all", From: scope.FromDate, To: scope.ToDate}, false)
	}
	scope, err := resolveScope(cmd)
	if err != nil {
		return nil, err
	}
	return notif.NextSync(ctx.Paths.Notifications, scope), nil
}

func syncFetch(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if flagStr(cmd, "source") != "notifications" {
		return nil, errs.New(errs.CodeInvalidArgument, "snapshot sources use sync next")
	}
	date := flagStr(cmd, "date")
	if date == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "--date is required (YYYY-MM-DD)")
	}
	return notif.FetchSync(ctx.Paths.Notifications, date, flagStr(cmd, "max-end-index"))
}

func syncCommit(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	if source := flagStr(cmd, "source"); source != "notifications" {
		if flagStr(cmd, "date") != "" || flagStr(cmd, "end-index") != "" {
			return nil, errs.New(errs.CodeInvalidArgument, "snapshot commit requires only --token")
		}
		return contextdata.Commit(ctx.Paths, source, flagStr(cmd, "token"))
	}
	if flagStr(cmd, "token") != "" {
		return nil, errs.New(errs.CodeInvalidArgument, "notification commit requires --date and --end-index")
	}
	date := flagStr(cmd, "date")
	if date == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "--date is required (YYYY-MM-DD)")
	}
	return notif.CommitSync(ctx.Paths.Notifications, date, flagStr(cmd, "end-index"))
}
