package cli

import (
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/initiallocale"
	"github.com/YoooClaw/cli/internal/paths"
	"github.com/spf13/cobra"
)

func newInitialLocaleCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "initial-locale",
		Short: "Manage the pre-install App language hint for Thread",
	}
	c.AddCommand(&cobra.Command{
		Use:   "set <locale>",
		Short: "Write the App language (en / en-US / zh / zh-CN / zh-Hans)",
		Args:  cobra.ExactArgs(1),
		RunE:  run(initialLocaleSet),
	})
	c.AddCommand(&cobra.Command{
		Use:   "get",
		Short: "Read the current App language hint",
		Args:  cobra.NoArgs,
		RunE:  run(initialLocaleGet),
	})
	c.AddCommand(&cobra.Command{
		Use:   "clear",
		Short: "Remove the App language hint",
		Args:  cobra.NoArgs,
		RunE:  run(initialLocaleClear),
	})
	return c
}

func initialLocaleSet(_ *clictx.Context, _ *cobra.Command, args []string) (any, error) {
	if initiallocale.Normalize(args[0]) == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "expected en or zh-CN, or a common variant")
	}
	root := paths.RootDir()
	state, changed, err := initiallocale.Write(root, args[0])
	if err != nil {
		return nil, errs.New(errs.CodeStorageUnavailable, err.Error())
	}
	return map[string]any{
		"ok": true, "locale": state.Locale, "changed": changed,
		"path": initiallocale.Path(root), "updatedAt": state.UpdatedAt,
	}, nil
}

func initialLocaleGet(_ *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	root := paths.RootDir()
	state, found, err := initiallocale.Read(root)
	if err != nil {
		return nil, errs.New(errs.CodeStorageUnavailable, err.Error())
	}
	result := map[string]any{"ok": true, "locale": nil, "path": initiallocale.Path(root)}
	if found {
		result["locale"] = state.Locale
		result["updatedAt"] = state.UpdatedAt
	}
	return result, nil
}

func initialLocaleClear(_ *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	root := paths.RootDir()
	if err := initiallocale.Clear(root); err != nil {
		return nil, errs.New(errs.CodeStorageUnavailable, err.Error())
	}
	return map[string]any{"ok": true, "cleared": true, "path": initiallocale.Path(root)}, nil
}
