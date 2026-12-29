package cli

import (
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/transfer"
	"github.com/spf13/cobra"
)

func dataMigrateContext(ctx *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	c, err := daemonProxy(ctx)
	if err != nil {
		return nil, err
	}
	status, body, err := c.WithTimeout(transfer.Timeout()).Request("POST", "/data/migrate-context", struct{}{})
	if err != nil {
		return nil, err
	}
	if status == 404 {
		return nil, errs.New("YOOOCLAW_DATA_MIGRATION_UNSUPPORTED", "Running daemon does not support manual Context migration").WithHint("Run yc daemon restart with the updated CLI")
	}
	result, err := daemon.CheckedResponse(status, body)
	if err != nil {
		return nil, err
	}
	summary, ok := result.(map[string]any)
	if !ok || summary["status"] == nil {
		return nil, errs.New(errs.CodeNetworkError, "Missing Context migration result")
	}
	if summary["status"] != "completed" {
		return nil, errs.New("YOOOCLAW_DATA_MIGRATION_INCOMPLETE", "Some records still need attention", map[string]any{"summary": summary}).WithHint("Resolve the reported issues and rerun yc data migrate-context")
	}
	return summary, nil
}
