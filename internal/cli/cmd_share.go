package cli

import (
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/transfercloud"
	"github.com/spf13/cobra"
)

func newShareCmd() *cobra.Command {
	root := &cobra.Command{Use: "share", Short: "Browse enterprise shares, read text and download files (no daemon required)"}
	for _, spec := range []struct{ use, short string }{
		{"overview", "Group shares by received, sent and other shares visible to administrators"},
		{"list", "List matching shares, newest first"},
		{"count", "Count all matching shares"},
		{"get <assetId>", "Read shared text or file details"},
		{"download <assetId>", "Download and verify a shared file"},
		{"status <requestId>", "Check the status of a file share you initiated"},
	} {
		cmd := &cobra.Command{Use: spec.use, Short: spec.short, Args: cobra.ExactArgs(1), RunE: run(shareRun)}
		f := cmd.Flags()
		switch cmd.Name() {
		case "list", "count", "overview":
			cmd.Args = cobra.NoArgs
			if cmd.Name() == "overview" {
				f.Bool("count-only", false, "Return only the deduplicated total and counts by group")
			} else {
				f.String("scope", "received", "Scope: received, direct, sent, public, or organization (administrators only)")
			}
			f.String("category", "", "Use file for file shares or text for text shares. Omit to include both")
			f.String("sender", "", "Match part of the sender's display name")
			f.String("keyword", "", "Search titles, senders and text bodies, excluding file contents (up to 100 characters)")
			f.String("date", "", "today, yesterday or YYYY-MM-DD")
			f.String("from", "", "Inclusive start in YYYY-MM-DD or RFC3339 format")
			f.String("to", "", "Exclusive end in YYYY-MM-DD or RFC3339 format")
			f.String("tz", "", "Time zone for calendar dates, e.g. Asia/Shanghai (defaults to local time)")
			addLastDaysFlag(cmd)
			if cmd.Name() != "count" {
				suffix := ""
				if cmd.Name() == "overview" {
					suffix = " per group"
				}
				f.Int("limit", 20, "Maximum number of matches to return"+suffix)
				f.Int("offset", 0, "Number of matches to skip"+suffix)
				f.Bool("all", false, "Return all matching shares")
			}
		case "get", "download":
			f.Bool("organization", false, "Access a share from --scope organization (administrators only)")
			if cmd.Name() == "get" {
				f.Bool("recipients", false, "Show only the visible scope and recipient names")
			} else {
				f.String("output", "", "Save to a new file (defaults to a private temporary file)")
			}
		}
		root.AddCommand(cmd)
	}
	return root
}

func shareFilter(cmd *cobra.Command, now time.Time) (transfercloud.ShareFilter, error) {
	f := transfercloud.ShareFilter{Scope: flagStr(cmd, "scope"), Category: flagStr(cmd, "category"), Sender: strings.TrimSpace(flagStr(cmd, "sender")), Keyword: strings.TrimSpace(flagStr(cmd, "keyword"))}
	bad := func(msg string) (transfercloud.ShareFilter, error) { return f, errs.New(errs.CodeInvalidArgument, msg) }
	if flagBool(cmd, "count-only") {
		if cmd.Flags().Changed("limit") || cmd.Flags().Changed("offset") || flagBool(cmd, "all") {
			return bad("--count-only cannot be combined with --limit, --offset or --all")
		}
	} else if cmd.Name() == "list" || cmd.Name() == "overview" {
		f.Limit, _ = cmd.Flags().GetInt("limit")
		f.Offset, _ = cmd.Flags().GetInt("offset")
		if f.Limit < 1 || f.Offset < 0 {
			return bad("--limit must be positive and --offset cannot be negative")
		}
		if flagBool(cmd, "all") {
			if cmd.Flags().Changed("limit") {
				return bad("Choose either --all or --limit")
			}
			f.Limit = 0
		}
	}
	loc := now.Location()
	if tz := flagStr(cmd, "tz"); tz != "" {
		var err error
		loc, err = time.LoadLocation(tz)
		if err != nil {
			return bad("Enter a valid time zone name")
		}
	}
	span, err := lastDaysWindow(cmd)
	if err != nil {
		return f, err
	}
	if span > 0 {
		f.From = now.Add(-span)
		f.To = now
		return f, nil
	}
	if cmd.Flags().Changed("date") {
		if cmd.Flags().Changed("from") || cmd.Flags().Changed("to") {
			return bad("--date cannot be combined with --from or --to")
		}
		day := flagStr(cmd, "date")
		switch day {
		case "today":
			day = now.In(loc).Format(time.DateOnly)
		case "yesterday":
			day = now.In(loc).AddDate(0, 0, -1).Format(time.DateOnly)
		}
		f.From, err = time.ParseInLocation(time.DateOnly, day, loc)
		if err != nil {
			return bad("--date requires today, yesterday or YYYY-MM-DD")
		}
		f.To = f.From.AddDate(0, 0, 1)
	} else {
		for k, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
			if !cmd.Flags().Changed(k) {
				continue
			}
			raw := flagStr(cmd, k)
			*dst, err = time.ParseInLocation(time.DateOnly, raw, loc)
			if err != nil {
				*dst, err = time.Parse(time.RFC3339, raw)
			}
			if err != nil {
				return bad("Use YYYY-MM-DD or RFC3339 with a time zone offset for time boundaries")
			}
		}
	}
	if !f.From.IsZero() && !f.To.IsZero() && !f.From.Before(f.To) {
		return bad("--from must be earlier than --to")
	}
	return f, nil
}

func shareRun(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	c := transfercloud.NewShareClient(creds.ResolveAPIKey().Value, cloudHost(ctx))
	admin := flagBool(cmd, "organization")
	switch cmd.Name() {
	case "get":
		return c.GetShare(cmd.Context(), args[0], admin, flagBool(cmd, "recipients"))
	case "download":
		if cmd.Flags().Changed("output") && strings.TrimSpace(flagStr(cmd, "output")) == "" {
			return nil, errs.New(errs.CodeInvalidArgument, "Specify a destination filename")
		}
		path, err := c.DownloadShare(cmd.Context(), args[0], admin, flagStr(cmd, "output"))
		if err != nil {
			return nil, err
		}
		return map[string]string{"path": path}, nil
	case "status":
		return c.ShareStatus(cmd.Context(), args[0])
	}
	f, err := shareFilter(cmd, time.Now())
	if err != nil {
		return nil, err
	}
	if cmd.Name() == "overview" {
		return c.Overview(cmd.Context(), f, flagBool(cmd, "count-only"))
	}
	if cmd.Name() == "count" {
		n, err := c.CountShares(cmd.Context(), f)
		if err != nil {
			return nil, err
		}
		return map[string]int{"count": n}, nil
	}
	return c.ListShares(cmd.Context(), f)
}
