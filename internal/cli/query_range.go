package cli

import (
	"math"
	"strconv"
	"time"

	"github.com/YoooClaw/cli/internal/errs"
	"github.com/spf13/cobra"
)

func addLastDaysFlag(cmd *cobra.Command) {
	cmd.Flags().String("last-days", "", "Last `N` days (positive integer). Uses elapsed 24-hour periods ending now, inclusive start and exclusive end. Conflicts with explicit date ranges")
}

func lastDaysWindow(cmd *cobra.Command) (time.Duration, error) {
	if !cmd.Flags().Changed("last-days") {
		return 0, nil
	}
	days, err := strconv.ParseInt(flagStr(cmd, "last-days"), 10, 64)
	const day = 24 * time.Hour
	if days > math.MaxInt64/int64(day) {
		return 0, errs.New(errs.CodeInvalidArgument, "--last-days is too large. Use fewer days")
	}
	if err != nil || days <= 0 {
		return 0, errs.New(errs.CodeInvalidArgument, "--last-days must be a positive integer")
	}
	for _, flag := range []string{"from", "to", "date", "from-date", "to-date"} {
		if cmd.Flags().Changed(flag) {
			return 0, errs.Newf(errs.CodeInvalidArgument, "--last-days conflicts with --%s", flag)
		}
	}
	if flagBool(cmd, "all") {
		return 0, errs.New(errs.CodeInvalidArgument, "--last-days conflicts with --all")
	}
	return time.Duration(days) * day, nil
}

func queryBoundaryFlags(cmd *cobra.Command) (string, string, error) {
	window, err := lastDaysWindow(cmd)
	if err != nil {
		return "", "", err
	}
	if window == 0 {
		return flagStr(cmd, "from"), flagStr(cmd, "to"), nil
	}
	// Notification queries accept millisecond precision. Use the same precision across sources.
	end := contextQueryNow().In(time.Local).Truncate(time.Millisecond)
	return end.Add(-window).Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), nil
}

func parseQueryBounds(cmd *cobra.Command, parse func(string, string) (*time.Time, error)) (*time.Time, *time.Time, error) {
	start, end, err := queryBoundaryFlags(cmd)
	if err != nil {
		return nil, nil, err
	}
	from, err := parse(start, "--from")
	if err != nil {
		return nil, nil, err
	}
	to, err := parse(end, "--to")
	return from, to, err
}
