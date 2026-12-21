package cli

import (
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/contextdata"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/healthdata"
	"github.com/spf13/cobra"
	"time"
)

var contextQueryNow = time.Now

func newContextDataCmd(name, source string) *cobra.Command {
	root := &cobra.Command{Use: name, Short: "Query locally synced data"}
	modes := []string{"list", "get"}
	if source == "health-data" {
		modes = append(modes, "series")
		schema := &cobra.Command{Use: "schema", Args: cobra.NoArgs, Short: "Describe health fields (works without synced data)", RunE: run(func(ctx *clictx.Context, c *cobra.Command, args []string) (any, error) {
			types, _ := c.Flags().GetStringSlice("type")
			value, err := healthdata.Semantics(types...)
			if err != nil {
				return nil, errs.New(errs.CodeInvalidArgument, err.Error())
			}
			return map[string]any{"ok": true, "sourceSemantics": value}, nil
		})}
		schema.Flags().StringSlice("type", nil, "Return selected types and shared definitions. Repeat or separate with commas. Defaults to all")
		root.AddCommand(schema)
	}
	for _, mode := range modes {
		use := mode
		args := cobra.NoArgs
		if mode == "get" && source != "health-data" {
			use += " <id>"
			args = cobra.ExactArgs(1)
		}
		c := &cobra.Command{Use: use, Args: args, Short: "Read synced data and its coverage", RunE: run(func(ctx *clictx.Context, c *cobra.Command, args []string) (any, error) {
			limit, e := contextdata.ParseLimit(flagStr(c, "limit"))
			if e != nil {
				return nil, errs.New(errs.CodeInvalidArgument, e.Error())
			}
			o := contextdata.Options{All: flagBool(c, "all"), Date: flagStr(c, "date"), From: flagStr(c, "from-date"), To: flagStr(c, "to-date"), Limit: limit, Cursor: flagStr(c, "cursor"), Metric: flagStr(c, "metric")}
			o.Window, e = lastDaysWindow(c)
			if e != nil {
				return nil, e
			}
			if mode == "get" && source == "health-data" && o.Date == "" {
				return nil, errs.New(errs.CodeInvalidArgument, "--date is required")
			}
			if mode == "series" && o.Metric == "" {
				return nil, errs.New(errs.CodeInvalidArgument, "--metric is required")
			}
			id := ""
			if len(args) > 0 {
				id = args[0]
			}
			return contextdata.Query(ctx.Paths, source, mode, id, o, contextQueryNow())
		})}
		if name == "calendar" && mode == "list" {
			c.Short = "List upcoming events. Use --all to include all synced events"
			addLastDaysFlag(c)
		}
		c.Flags().Bool("all", false, "Include all synced data, past, ongoing, and future. Conflicts with date filters")
		c.Flags().String("date", "", "Source date YYYY-MM-DD (receipt date for locations)")
		c.Flags().String("from-date", "", "First date, inclusive")
		c.Flags().String("to-date", "", "Last date, inclusive")
		c.Flags().String("limit", "100", "Items per page (1–500)")
		c.Flags().String("cursor", "", "Previous nextCursor. Keep the query filters identical")
		if mode == "series" {
			c.Flags().String("metric", "", "Metric identifier, such as steps")
		}
		root.AddCommand(c)
	}
	return root
}
