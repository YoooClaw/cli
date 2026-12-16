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
	root := &cobra.Command{Use: "share", Short: "查询企业分享、阅读正文和下载附件（无需 daemon）"}
	for _, spec := range []struct{ use, short string }{
		{"overview", "分组汇总我收到的、我发出的和管理员可见的其他分享"},
		{"list", "按时间从新到旧列出分享"},
		{"count", "统计全部匹配分享的条数"},
		{"get <assetId>", "阅读一条分享的正文或文件说明"},
		{"download <assetId>", "下载并校验一个分享文件"},
		{"status <requestId>", "查询本人发起的文件分享进度"},
	} {
		cmd := &cobra.Command{Use: spec.use, Short: spec.short, Args: cobra.ExactArgs(1), RunE: run(shareRun)}
		f := cmd.Flags()
		switch cmd.Name() {
		case "list", "count", "overview":
			cmd.Args = cobra.NoArgs
			if cmd.Name() == "overview" {
				f.Bool("count-only", false, "只返回去重后的总数和各组条数")
			} else {
				f.String("scope", "received", "received 收到、direct 定向收到、sent 已发送、public 全员可见、organization 本组织全部分享（仅管理员）")
			}
			f.String("category", "", "text 或 file")
			f.String("sender", "", "发送人显示名包含的文字")
			f.String("keyword", "", "搜索标题、分享人或文本正文，不搜文件内容，最多 100 个字符")
			f.String("date", "", "today、yesterday 或 YYYY-MM-DD")
			f.String("from", "", "起点（含），YYYY-MM-DD 或 RFC3339")
			f.String("to", "", "终点（不含），YYYY-MM-DD 或 RFC3339")
			f.String("tz", "", "日历日期所在时区，如 Asia/Shanghai，默认本机时区")
			addLastDaysFlag(cmd)
			if cmd.Name() != "count" {
				prefix := ""
				if cmd.Name() == "overview" {
					prefix = "每组"
				}
				f.Int("limit", 20, prefix+"最多返回的条数")
				f.Int("offset", 0, prefix+"跳过已匹配的条数")
				f.Bool("all", false, "返回全部匹配项")
			}
		case "get", "download":
			f.Bool("organization", false, "读取 --scope organization 查到的分享（仅管理员）")
			if cmd.Name() == "get" {
				f.Bool("recipients", false, "仅查看可见的分享范围和接收人姓名，省略正文")
			} else {
				f.String("output", "", "保存到新文件，默认生成私有临时文件")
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
			return bad("--count-only 不能和 --limit、--offset 或 --all 同时使用")
		}
	} else if cmd.Name() == "list" || cmd.Name() == "overview" {
		f.Limit, _ = cmd.Flags().GetInt("limit")
		f.Offset, _ = cmd.Flags().GetInt("offset")
		if f.Limit < 1 || f.Offset < 0 {
			return bad("--limit 须为正整数，--offset 不能为负")
		}
		if flagBool(cmd, "all") {
			if cmd.Flags().Changed("limit") {
				return bad("--all 和 --limit 只能选择一个")
			}
			f.Limit = 0
		}
	}
	loc := now.Location()
	if tz := flagStr(cmd, "tz"); tz != "" {
		var err error
		loc, err = time.LoadLocation(tz)
		if err != nil {
			return bad("请提供有效的时区名称")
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
			return bad("--date 不能和 --from 或 --to 同时使用")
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
			return bad("--date 需要 today、yesterday 或 YYYY-MM-DD")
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
				return bad("时间边界需要 YYYY-MM-DD 或带时区的 RFC3339")
			}
		}
	}
	if !f.From.IsZero() && !f.To.IsZero() && !f.From.Before(f.To) {
		return bad("--from 必须早于 --to")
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
			return nil, errs.New(errs.CodeInvalidArgument, "请指定目标文件名")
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
