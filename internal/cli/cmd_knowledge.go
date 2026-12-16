package cli

import (
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/knowledge"
	"github.com/spf13/cobra"
)

func newKnowledgeCmd() *cobra.Command {
	root := &cobra.Command{Use: "knowledge", Short: "查询本组织的知识库（只读，无需 daemon）", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	root.AddCommand(
		&cobra.Command{
			Use:     "query <question>",
			Short:   "用知识库回答一个问题并给出出处，最长约 2 分钟",
			Example: `  yoooclaw knowledge query "退款要在几天内提出？" --format json`,
			Args:    cobra.ExactArgs(1),
			RunE: run(func(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
				return knowledgeClient(ctx).Query(cmd.Context(), args[0])
			}),
		},
		&cobra.Command{
			Use:   "documents",
			Short: "列出知识库已归档的文档",
			Args:  cobra.NoArgs,
			RunE: run(func(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
				docs, err := knowledgeClient(ctx).Documents(cmd.Context())
				if err != nil {
					return nil, err
				}
				return map[string]any{"documents": docs}, nil
			}),
		},
	)
	return root
}

func knowledgeClient(ctx *clictx.Context) knowledge.Client {
	return knowledge.Client{Host: cloudHost(ctx), APIKey: creds.ResolveAPIKey().Value}
}
