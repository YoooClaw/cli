package cli

import (
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/knowledge"
	"github.com/spf13/cobra"
)

func newKnowledgeCmd() *cobra.Command {
	root := &cobra.Command{Use: "knowledge", Short: "Search the organization's knowledge base (read-only, no daemon required)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	root.AddCommand(
		&cobra.Command{
			Use:     "query <question>",
			Short:   "Ask a question and get a sourced answer (up to two minutes)",
			Example: `  yoooclaw knowledge query "What is the deadline for requesting a refund?" --format json`,
			Args:    cobra.ExactArgs(1),
			RunE: run(func(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
				return knowledgeClient(ctx).Query(cmd.Context(), args[0])
			}),
		},
		&cobra.Command{
			Use:   "documents",
			Short: "List indexed knowledge base documents",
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
