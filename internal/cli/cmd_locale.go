package cli

import (
	"github.com/YoooClaw/cli/internal/applocale"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/spf13/cobra"
)

func newLocaleCmd() *cobra.Command {
	c := &cobra.Command{Use: "language", Short: "Inspect the App language for this profile"}
	c.AddCommand(&cobra.Command{
		Use:   "get",
		Short: "Read the last synced App language (null before the first sync)",
		Args:  cobra.NoArgs,
		RunE:  run(localeGet),
	})
	return c
}

func localeGet(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	tag, err := applocale.Read(ctx.Paths.State)
	if err != nil {
		return nil, err
	}
	return applocale.Result(tag), nil
}
