package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/transfer"
	"github.com/YoooClaw/cli/internal/transfercloud"
	"github.com/spf13/cobra"
)

// maxIssueRows 是输出里逐条列出的冲突/失败记录上限；完整明细在 report.json。
const maxIssueRows = 50

func newTransferCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "transfer",
		Short: "Transfer data via OSS task or local package (compatible with OpenClaw ntf transfer)",
	}
	capabilities := &cobra.Command{
		Use:   "capabilities",
		Short: "Read migration capabilities from the running target daemon 🟡",
		Args:  cobra.NoArgs,
		RunE:  run(transferCapabilities),
	}
	capabilities.Flags().String("out", "", "Save capabilities for export --target-capabilities on the source")

	export := &cobra.Command{
		Use:   "export",
		Short: "Export a package. Use --via oss to upload and return a migration taskId 🟢",
		Args:  cobra.NoArgs,
		RunE:  run(transferExport),
	}
	export.Flags().String("via", "local", "Transfer method: oss uploads to the cloud, local saves locally")
	export.Flags().String("out", "", "New output path. Use .tar.gz/.tgz for an archive, otherwise a package directory")
	export.Flags().Bool("dry-run", false, "Preview without creating a package")
	export.Flags().String("include", "", "Comma-separated: notifications,recordings,web-pages,images (defaults to the first three)")
	export.Flags().String("from", "", "Inclusive start timestamp with offset, such as 2026-01-01T00:00:00Z")
	export.Flags().String("to", "", "Exclusive end timestamp with offset")
	export.Flags().Bool("with-audio", false, "Include downloaded recording audio")
	export.Flags().Bool("with-images", false, "Include images")
	export.Flags().Bool("with-html", false, "Include archived HTML")
	export.Flags().String("target-capabilities", "", "Target capabilities file for compatibility checks before export")

	imp := &cobra.Command{
		Use:   "import",
		Short: "Import via --task, preview with --file, or execute with --local and --plan 🟡",
		Args:  cobra.NoArgs,
		RunE:  run(transferImport),
	}
	imp.Flags().String("task", "", "Migration taskId to download, validate, and import. Cloud packages expire after 24 hours")
	imp.Flags().String("transfer-id", "", "Fulfillment transferId (requires --task and a configured progress endpoint)")
	imp.Flags().String("file", "", "Local .tar.gz or package directory to stage, validate, and preview")
	imp.Flags().Bool("dry-run", false, "Download and preview --task only; --file always previews")
	imp.Flags().String("local", "", "localTransferId from the preview")
	imp.Flags().String("plan", "", "planId from the preview")
	imp.Flags().Bool("resume", false, "Resume an interrupted or PARTIAL import")

	complete := &cobra.Command{Use: "complete", Short: "Retry confirmation of an uploaded migration package", Args: cobra.NoArgs, RunE: run(transferComplete)}
	complete.Flags().String("task", "", "Migration taskId")
	complete.Flags().String("object-key", "", "objectKey returned at task creation")
	c.AddCommand(capabilities, export, imp, complete)
	return c
}

func transferError(err error) error {
	if code := transfer.ErrorCode(err); code != "" {
		return errs.New("YOOOCLAW_TRANSFER_"+code, err.Error())
	}
	return err
}

// transferRequest 把动作交给运行中的 daemon：导入必须经 daemon 串行写入存储。
func transferRequest(ctx *clictx.Context, req transfer.Request) (map[string]any, error) {
	c, err := daemonProxy(ctx)
	if err != nil {
		return nil, err
	}
	status, body, err := c.WithTimeout(transfer.Timeout()).Request("POST", "/transfer", req)
	if err != nil {
		return nil, err
	}
	m, _ := body.(map[string]any)
	if status == 404 {
		return nil, errs.New("YOOOCLAW_TRANSFER_UNSUPPORTED", "Running daemon is too old to support migration").
			WithHint("Run yoooclaw daemon restart to use the current CLI version")
	}
	if status != 200 {
		if e, ok := m["error"].(map[string]any); ok {
			code, _ := e["code"].(string)
			msg, _ := e["message"].(string)
			if code == "" {
				code = "YOOOCLAW_TRANSFER_FAILED"
			}
			return nil, errs.New(code, msg)
		}
		return nil, errs.Newf("YOOOCLAW_TRANSFER_FAILED", "Daemon returned %d", status)
	}
	return m, nil
}

// summarize 把逐条的 decisions/results 折叠成计数，只保留冲突与失败的明细。
func summarize(result map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range result {
		out[k] = v
	}
	if rows, ok := out["workspaceResults"].([]any); ok {
		counts := map[string]int{}
		for _, raw := range rows {
			if row, ok := raw.(map[string]any); ok {
				outcome, _ := row["outcome"].(string)
				counts[outcome]++
			}
		}
		out["workspaceCounts"] = counts
		delete(out, "workspaceResults") // Full paths remain in migrationIndex or the partial report.
	}
	for _, key := range []string{"decisions", "results"} {
		rows, ok := result[key].([]any)
		if !ok {
			continue
		}
		delete(out, key)
		counts := map[string]int{}
		issues := []any{}
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			label, _ := row["action"].(string)
			if label == "" {
				label, _ = row["outcome"].(string)
			}
			counts[label]++
			if (label == transfer.OutcomeConflict || label == transfer.OutcomeFailed) && len(issues) < maxIssueRows {
				issues = append(issues, row)
			}
		}
		out["counts"] = counts
		if len(issues) > 0 {
			out["issues"] = issues
		}
	}
	return out
}

func transferCapabilities(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	result, err := transferRequest(ctx, transfer.Request{Action: "capabilities"})
	if err != nil {
		return nil, err
	}
	if out := flagStr(cmd, "out"); out != "" {
		abs, _ := filepath.Abs(out)
		raw, _ := json.MarshalIndent(result, "", "  ")
		if err := fsutil.WriteAtomic(abs, raw, fsutil.SecretFileMode); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func transferExport(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	via := flagStr(cmd, "via")
	if via != "local" && via != "oss" {
		return nil, errs.New(errs.CodeInvalidArgument, "--via must be local or oss")
	}
	if via == "oss" && flagStr(cmd, "out") != "" {
		return nil, errs.New(errs.CodeInvalidArgument, "--via oss packages automatically and does not require --out")
	}
	targetFile := flagStr(cmd, "target-capabilities")
	if targetFile != "" {
		raw, err := os.ReadFile(targetFile)
		if err != nil {
			return nil, errs.New(errs.CodeInvalidArgument, "Cannot read --target-capabilities: "+err.Error())
		}
		var caps map[string]any
		if json.Unmarshal(raw, &caps) != nil {
			return nil, errs.New(errs.CodeInvalidArgument, "--target-capabilities must be valid JSON")
		}
		if err := transfer.CheckCapabilities(caps); err != nil {
			return nil, transferError(err)
		}
		if via == "oss" || transfer.IsArchivePath(flagStr(cmd, "out")) {
			if err := transfer.CheckArchiveSupport(caps); err != nil {
				return nil, transferError(err)
			}
		}
	}
	dryRun := flagBool(cmd, "dry-run")
	out := flagStr(cmd, "out")
	var cloud *transfercloud.Client
	if via == "oss" && !dryRun {
		cloud = transferCloudClient(ctx)
		if err := cloud.CheckAuth(); err != nil {
			return nil, err
		}
		dir, err := os.MkdirTemp("", "yoooclaw-export-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		out = filepath.Join(dir, "migration.tar.gz")
	}
	if !dryRun && out == "" {
		return nil, errs.New("YOOOCLAW_TRANSFER_OUTPUT_REQUIRED", "Provide --out <new path, e.g. ./pkg.tar.gz> or use --dry-run to preview")
	}
	output := ""
	if !dryRun {
		output, _ = filepath.Abs(out)
	}
	roots := transfer.Roots{
		transfer.TypeNotifications: ctx.Paths.Notifications,
		transfer.TypeRecordings:    ctx.Paths.Recordings,
		transfer.TypeWebPages:      ctx.Paths.WebPages,
		transfer.TypeImages:        ctx.Paths.Images,
	}
	opts := transfer.ExportOptions{
		Include: flagStr(cmd, "include"), From: flagStr(cmd, "from"), To: flagStr(cmd, "to"),
		WithAudio: flagBool(cmd, "with-audio"), WithImages: flagBool(cmd, "with-images"), WithHTML: flagBool(cmd, "with-html"),
	}
	archive := output != "" && transfer.IsArchivePath(output)
	var (
		m            *transfer.Manifest
		archiveBytes int64
		err          error
	)
	if archive {
		m, archiveBytes, err = transfer.ExportArchive(roots, output, opts)
	} else {
		m, err = transfer.Export(roots, output, opts)
	}
	if err != nil {
		return nil, transferError(err)
	}
	counts := map[string]int{}
	var bytes int64
	for _, r := range m.Records {
		counts[r.Type]++
		for _, a := range r.Assets {
			bytes += a.Bytes
		}
	}
	result := map[string]any{
		"packageId": m.PackageID, "records": len(m.Records), "recordsByType": counts, "bytes": bytes,
		"warnings": m.Warnings, "plaintext": true, "targetVerified": targetFile != "",
		"dryRun": dryRun, "capabilities": transfer.Capabilities(),
	}
	if output != "" {
		result["path"] = output
		result["packageFormat"] = "directory"
		if archive {
			result["packageFormat"] = "tar.gz"
			result["archiveBytes"] = archiveBytes
		}
	}
	if cloud != nil {
		uploadCtx, cancel := context.WithTimeout(cmd.Context(), transfer.Timeout())
		defer cancel()
		receipt, err := cloud.Upload(uploadCtx, output)
		if err != nil {
			return nil, err
		}
		delete(result, "path")
		for k, v := range transferTaskResult(receipt) {
			result[k] = v
		}
	}
	return result, nil
}

func transferImport(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	file, local, plan := flagStr(cmd, "file"), flagStr(cmd, "local"), flagStr(cmd, "plan")
	if task := flagStr(cmd, "task"); task != "" {
		if file != "" || local != "" || plan != "" || flagBool(cmd, "resume") {
			return nil, errs.New(errs.CodeInvalidArgument, "--task conflicts with --file, --local, --plan, and --resume")
		}
		return transferImportTask(ctx, cmd, task)
	}
	if flagStr(cmd, "transfer-id") != "" {
		return nil, errs.New(errs.CodeInvalidArgument, "--transfer-id requires --task")
	}
	if file != "" && local != "" {
		return nil, errs.New("YOOOCLAW_TRANSFER_FILE_OR_LOCAL", "Choose either --file or --local")
	}
	var req transfer.Request
	if file != "" {
		// --file 永远只到预览为止；计划属于它自己的 staging 副本，合并走 --local。
		if plan != "" {
			return nil, errs.New("YOOOCLAW_TRANSFER_USE_LOCAL_PLAN", "Use the --local and --plan values from the preview")
		}
		abs, _ := filepath.Abs(file)
		req = transfer.Request{Action: "preview", File: abs}
	} else {
		if local == "" || plan == "" || flagBool(cmd, "dry-run") {
			return nil, errs.New("YOOOCLAW_TRANSFER_LOCAL_AND_PLAN_REQUIRED", "Use --file <package or directory> to preview, or --local and --plan to execute")
		}
		req = transfer.Request{Action: "import", LocalTransferID: local, PlanID: plan, Resume: flagBool(cmd, "resume")}
	}
	result, err := transferRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	return summarize(result), nil
}

func transferCloudClient(ctx *clictx.Context) *transfercloud.Client {
	return transfercloud.New(creds.ResolveAPIKey().Value, cloudHost(ctx))
}
func transferTaskResult(receipt *transfercloud.Receipt) map[string]any {
	return map[string]any{"taskId": receipt.TaskID, "fileSize": int64(receipt.FileSize), "status": receipt.Status, "importPrompt": "Import this migration package for me: " + receipt.TaskID, "nextCommand": "yoooclaw transfer import --task " + receipt.TaskID}
}
func transferComplete(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	reqCtx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
	defer cancel()
	receipt, err := transferCloudClient(ctx).Complete(reqCtx, flagStr(cmd, "task"), flagStr(cmd, "object-key"))
	if err != nil {
		return nil, err
	}
	return transferTaskResult(receipt), nil
}
func transferImportTask(ctx *clictx.Context, cmd *cobra.Command, id string) (any, error) {
	if !transfercloud.ValidTaskID(id) {
		return nil, errs.New("YOOOCLAW_TRANSFER_INVALID_TASK", "Invalid migration taskId")
	}
	cloud := transferCloudClient(ctx)
	if err := cloud.CheckAuth(); err != nil {
		return nil, err
	}
	var progress *transfercloud.ProgressOptions
	if transferID := flagStr(cmd, "transfer-id"); transferID != "" {
		o := transfercloud.ProgressOptions{TransferID: transferID, BaseURL: cloud.ReportBaseURL(os.Getenv("YOOOCLAW_TRANSFER_REPORT_BASE_URL"))}
		if raw := os.Getenv("YOOOCLAW_TRANSFER_PROGRESS_INTERVAL"); raw != "" {
			var e error
			o.Interval, e = time.ParseDuration(raw)
			if e != nil {
				return nil, errs.New(errs.CodeInvalidArgument, "Invalid YOOOCLAW_TRANSFER_PROGRESS_INTERVAL")
			}
		}
		if e := cloud.ValidateProgress(o); e != nil {
			return nil, e
		}
		progress = &o
	}
	// Refuse older daemons before download: they do not support OSS task provenance.
	caps, err := transferRequest(ctx, transfer.Request{Action: "capabilities"})
	if err != nil {
		return nil, err
	}
	transports, _ := caps["transport"].([]any)
	supported := false
	for _, v := range transports {
		if v == "oss-task" {
			supported = true
		}
	}
	if !supported {
		return nil, errs.New("YOOOCLAW_TRANSFER_UNSUPPORTED", "Running daemon does not support cloud migration. Run yoooclaw daemon restart")
	}
	dir, err := os.MkdirTemp("", "yoooclaw-import-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	downloadCtx, cancel := context.WithTimeout(cmd.Context(), transfer.Timeout())
	defer cancel()
	path := filepath.Join(dir, "migration.tar.gz")
	var progressErr error
	if progress == nil {
		err = cloud.Download(downloadCtx, id, path)
	} else {
		err, progressErr = cloud.DownloadWithProgress(downloadCtx, id, path, *progress)
	}
	if err != nil {
		return nil, err
	}
	preview, err := transferRequest(ctx, transfer.Request{Action: "preview", File: path, CloudTaskID: id})
	if err != nil {
		return nil, err
	}
	// The daemon has retained verified staging data. Drop only our temporary download.
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if flagBool(cmd, "dry-run") {
		if progressErr != nil {
			preview["progressWarning"] = progressErr.Error()
		}
		return summarize(preview), nil
	}
	local, _ := preview["localTransferId"].(string)
	plan, _ := preview["planId"].(string)
	if local == "" || plan == "" {
		return nil, errs.New("YOOOCLAW_TRANSFER_PLAN_REQUIRED", "Daemon did not return a valid import plan")
	}
	result, err := transferRequest(ctx, transfer.Request{Action: "import", LocalTransferID: local, PlanID: plan})
	if err != nil {
		return nil, err
	}
	result["taskId"] = id
	if progressErr != nil {
		result["progressWarning"] = progressErr.Error()
	}
	if result["state"] != "SUCCEEDED" {
		result["nextCommand"] = "yoooclaw transfer import --local " + local + " --plan " + plan + " --resume"
	}
	return summarize(result), nil
}
