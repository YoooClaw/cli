package cli

import (
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/spf13/cobra"
)

func newUpdateCmd() *cobra.Command {
	c := &cobra.Command{Use: "update", Short: "Check CLI version 🟢"}
	self := &cobra.Command{Use: "self", Short: "Check rollout-eligible versions without updating", Args: cobra.NoArgs, RunE: run(updateSelf)}
	self.Flags().Bool("beta", false, "Legacy option. The rollout service determines version eligibility")
	self.Flags().Bool("json", false, "Print version information as JSON")
	c.AddCommand(self)
	addRolloutCommands(c)
	return c
}

func updateSelf(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	return updateCheck(ctx, cmd, args)
}
