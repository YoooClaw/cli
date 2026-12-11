package cli

import (
	"os"
	"strconv"
	"strings"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/notif"
	"github.com/YoooClaw/cli/internal/summaryjob"
	"github.com/spf13/cobra"
)

func newSummaryJobCmd() *cobra.Command {
	c := &cobra.Command{Use: "summary-job", Short: "Summarize large notification sets in chunks and merge the results 🟢"}

	create := &cobra.Command{Use: "create", Short: "Create a chunked notification summary job", Args: cobra.NoArgs, RunE: run(summaryJobCreate)}
	addQueryFlagsWithLimit(create, strconv.Itoa(summaryjob.DefaultJobLimit))
	create.Flags().String("chunk-size", strconv.Itoa(summaryjob.DefaultChunkSize), "Notifications per chunk")
	create.Flags().String("max-content", strconv.Itoa(summaryjob.DefaultMaxContent), "Maximum characters per notification title or body in a chunk")

	status := &cobra.Command{Use: "status <id>", Short: "Show job status", Args: cobra.ExactArgs(1), RunE: run(summaryJobStatus)}
	next := &cobra.Command{Use: "next <id>", Short: "Claim or retry the next chunk", Args: cobra.ExactArgs(1), RunE: run(summaryJobNext)}

	commit := &cobra.Command{Use: "commit <id>", Short: "Submit a summary and mark the chunk complete", Args: cobra.ExactArgs(1), RunE: run(summaryJobCommit)}
	commit.Flags().String("chunk-id", "", "Chunk ID returned by next (required)")
	commit.Flags().String("summary", "", "Chunk summary text")
	commit.Flags().String("summary-file", "", "Read the chunk summary from a file")

	runc := &cobra.Command{Use: "run <id>", Short: "Summarize pending chunks using extractive summaries (no model required)", Args: cobra.ExactArgs(1), RunE: run(summaryJobRun)}
	runc.Flags().String("max-chunks", strconv.Itoa(summaryjob.DefaultRunMaxChunks), "Maximum chunks to process in this run")
	runc.Flags().Bool("include-result", false, "Include Markdown results when complete")

	result := &cobra.Command{Use: "result <id>", Short: "Merge submitted chunk summaries and return results", Args: cobra.ExactArgs(1), RunE: run(summaryJobResult)}
	cancel := &cobra.Command{Use: "cancel <id>", Short: "Cancel the job and retain persisted chunks and summaries", Args: cobra.ExactArgs(1), RunE: run(summaryJobCancel)}

	c.AddCommand(create, status, next, commit, runc, result, cancel)
	return c
}

func parsePositiveInt(cmd *cobra.Command, flag string, def int) (int, error) {
	raw := flagStr(cmd, flag)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || strconv.Itoa(n) != raw {
		return 0, errs.Newf(errs.CodeInvalidArgument, "--%s must be a positive integer", flag)
	}
	return n, nil
}

func summaryJobCreate(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	raw, err := rawQueryFromCmd(cmd)
	if err != nil {
		return nil, err
	}
	if raw.Limit == "" {
		raw.Limit = strconv.Itoa(summaryjob.DefaultJobLimit)
	}
	opts, err := notif.BuildQueryOptions(raw, summaryjob.DefaultJobLimit)
	if err != nil {
		return nil, err
	}
	chunkSize, err := parsePositiveInt(cmd, "chunk-size", summaryjob.DefaultChunkSize)
	if err != nil {
		return nil, err
	}
	maxContent, err := parsePositiveInt(cmd, "max-content", summaryjob.DefaultMaxContent)
	if err != nil {
		return nil, err
	}
	return summaryjob.Create(ctx.Paths.Notifications, summaryjob.CreateParams{
		Query: opts,
		Meta: summaryjob.QueryMeta{
			From: raw.From, To: raw.To, App: raw.App, Sender: raw.Sender,
			ConversationType: raw.ConversationType, Keyword: raw.Keyword, Limit: opts.Limit,
		},
		ChunkSize: chunkSize, MaxContent: maxContent,
	})
}

func summaryJobStatus(ctx *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	return summaryjob.Status(ctx.Paths.Notifications, args[0])
}

func summaryJobNext(ctx *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	return summaryjob.Next(ctx.Paths.Notifications, args[0])
}

func summaryJobCommit(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	chunkID := flagStr(cmd, "chunk-id")
	if chunkID == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "--chunk-id is required")
	}
	text, err := resolveSummaryText(cmd)
	if err != nil {
		return nil, err
	}
	return summaryjob.Commit(ctx.Paths.Notifications, args[0], chunkID, text)
}

func resolveSummaryText(cmd *cobra.Command) (string, error) {
	summary := flagStr(cmd, "summary")
	summaryFile := flagStr(cmd, "summary-file")
	if summary != "" && summaryFile != "" {
		return "", errs.New(errs.CodeInvalidArgument, "Choose either --summary or --summary-file")
	}
	if summary == "" && summaryFile == "" {
		return "", errs.New(errs.CodeInvalidArgument, "Provide --summary or --summary-file")
	}
	if summary != "" {
		return summary, nil
	}
	raw, err := os.ReadFile(summaryFile)
	if err != nil {
		return "", errs.Newf(errs.CodeNotFound, "Cannot read --summary-file: %s", summaryFile)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return "", errs.New(errs.CodeInvalidArgument, "Chunk summary cannot be empty")
	}
	return string(raw), nil
}

func summaryJobRun(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	maxChunks, err := parsePositiveInt(cmd, "max-chunks", summaryjob.DefaultRunMaxChunks)
	if err != nil {
		return nil, err
	}
	return summaryjob.Run(ctx.Paths.Notifications, args[0], maxChunks, flagBool(cmd, "include-result"))
}

func summaryJobResult(ctx *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	return summaryjob.Result(ctx.Paths.Notifications, args[0])
}

func summaryJobCancel(ctx *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	return summaryjob.Cancel(ctx.Paths.Notifications, args[0])
}
