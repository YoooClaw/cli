package cli

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/shareintent"
	"github.com/YoooClaw/cli/internal/transfercloud"
	"github.com/spf13/cobra"
)

func addShareWrites(root *cobra.Command) {
	targets := &cobra.Command{Use: "targets", Short: "Find eligible colleagues by display name", Args: cobra.NoArgs, RunE: run(shareTargets)}
	targets.Flags().String("query", "", "Filter by display name")
	targets.Flags().Int("page", 1, "Page number (20 members per page)")
	send := &cobra.Command{Use: "send", Short: "Share one upload, artifact, recording summary or text. Administrators can review every share", Args: cobra.NoArgs, RunE: run(shareWrite)}
	f := send.Flags()
	f.String("data-id", "", "File ID from data list --source harness-records")
	f.String("sha256", "", "Verify the selected upload against the SHA-256 from data list")
	f.String("artifact", "", "Path under the configured artifact directory, starting with / and omitting /home/admin")
	f.String("recording-id", "", "Recording ID for an existing summary")
	f.String("source-type", "", "Recording source: mobile_app or capture_app")
	f.Bool("text-stdin", false, "Read the exact UTF-8 text to share from stdin (up to 1 MiB)")
	f.String("title", "", "Optional title for stdin text")
	reshare := &cobra.Command{Use: "reshare <assetId>", Short: "Forward an enterprise share you received without downloading it", Args: cobra.ExactArgs(1), RunE: run(shareWrite)}
	for _, c := range []*cobra.Command{send, reshare} {
		c.Flags().StringArray("to", nil, "Member ID from share targets (repeat per recipient)")
		c.Flags().String("scope", "", "Audience: members (implied by --to), organization (administrators), all (everyone)")
		c.Flags().Bool("confirm-all", false, "Confirm that the user approved this content for all members")
		c.Flags().String("request-id", "", "Retry an unchanged share using its original request UUID")
	}
	root.AddCommand(targets, send, reshare)
}

func shareTargets(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	page, _ := cmd.Flags().GetInt("page")
	client := transfercloud.NewShareClient(creds.ResolveAPIKey().Value, cloudHost(ctx))
	return client.ShareTargets(cmd.Context(), flagStr(cmd, "query"), page)
}

func shareRequest(cmd *cobra.Command) (shareintent.Request, error) {
	r := shareintent.Request{RequestID: flagStr(cmd, "request-id"), ConfirmAll: flagBool(cmd, "confirm-all"), Retry: cmd.Flags().Changed("request-id")}
	if !r.Retry {
		r.RequestID = shareintent.NewID()
	}
	r.Targets.Scope = flagStr(cmd, "scope")
	if cmd.Flags().Changed("to") {
		r.Targets.To, _ = cmd.Flags().GetStringArray("to")
		if !cmd.Flags().Changed("scope") {
			r.Targets.Scope = "members"
		}
	}
	err := r.Validate()
	return r, err
}

type shareReceipt struct {
	RequestID string `json:"requestId"`
	transfercloud.ShareProgress
	Added *int `json:"addedCount,omitempty"`
}

func shareWrite(ctx *clictx.Context, cmd *cobra.Command, args []string) (any, error) {
	r, err := shareRequest(cmd)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(ctx.Paths)
	if err != nil {
		return nil, err
	}
	host := config.ResolveCloudHost(cfg)
	entry := creds.ResolveAPIKey()
	if entry.Value == "" {
		return nil, errs.New(errs.CodeCredentialMissing, "Configure your organization account first")
	}
	r.Owner = shareintent.Owner(entry.Label, entry.Value, host)
	c := transfercloud.NewShareClient(entry.Value, host)
	result, err := submitShare(ctx, cmd, args, c, r)
	if err != nil {
		return nil, shareWriteError(err, r.RequestID)
	}
	return result, nil
}

func submitShare(ctx *clictx.Context, cmd *cobra.Command, args []string, c *transfercloud.ShareClient, r shareintent.Request) (shareReceipt, error) {
	out := shareReceipt{RequestID: r.RequestID}
	call, cancel := context.WithTimeout(cmd.Context(), 25*time.Second)
	defer cancel()
	if cmd.Name() == "reshare" {
		id := args[0]
		if err := r.Bind(ctx.Paths.State, "reshare", id); err != nil {
			return out, err
		}
		receipt, err := c.Reshare(call, r.RequestID, id, r.Targets)
		if err != nil {
			return out, err
		}
		out.Status, out.AssetID, out.Added = "completed", receipt.ID, receipt.Added
		return out, nil
	}
	local := daemon.LocalShare{Request: r, DataID: flagStr(cmd, "data-id"), SHA256: flagStr(cmd, "sha256"), Artifact: flagStr(cmd, "artifact"), RecordingID: flagStr(cmd, "recording-id"), SourceType: flagStr(cmd, "source-type")}
	invalid := errs.New(errs.CodeInvalidArgument, "Choose one of --data-id, --artifact /path/under/home, --recording-id with --source-type mobile_app or capture_app, or --text-stdin with an optional --title")
	if flagBool(cmd, "text-stdin") {
		if local.DataID != "" || local.Artifact != "" || local.RecordingID != "" || local.SourceType != "" || local.SHA256 != "" {
			return out, invalid
		}
		title := strings.TrimSpace(flagStr(cmd, "title"))
		body, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), (1<<20)+1))
		if err != nil || len(body) > 1<<20 || !utf8.Valid(body) || strings.TrimSpace(string(body)) == "" || !utf8.ValidString(title) || utf8.RuneCountInString(title) > 200 {
			return out, errs.New(errs.CodeInvalidArgument, "Provide nonempty UTF-8 text up to 1 MiB and a title of at most 200 characters")
		}
		if err := r.Bind(ctx.Paths.State, "text", title, string(body)); err != nil {
			return out, err
		}
		receipt, err := c.ShareSummary(call, r.RequestID, title, string(body), r.Targets)
		if err != nil {
			return out, err
		}
		out.Status, out.AssetID = "completed", receipt.ID
		return out, nil
	}
	if !local.ValidSource() || cmd.Flags().Changed("title") {
		return out, invalid
	}
	client := daemon.NewClient(ctx.Paths).WithTimeout(30 * time.Second)
	status, body, err := client.Request("POST", "/local/share", local)
	if err != nil {
		return out, err
	}
	out, err = localShareReceipt(status, body, local)
	if err == nil && local.RecordingID == "" && out.Status != "failed" && out.Status != "completed" {
		out = waitShare(cmd.Context(), c, out)
	}
	return out, err
}

// The daemon owns the upload. Return the last known state when a short poll
// times out, so an accepted share never looks like a failed submission.
func waitShare(ctx context.Context, c *transfercloud.ShareClient, out shareReceipt) shareReceipt {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, delay := range []time.Duration{250 * time.Millisecond, 750 * time.Millisecond, time.Second} {
		select {
		case <-ctx.Done():
			return out
		case <-time.After(delay):
		}
		status, err := c.ShareStatus(ctx, out.RequestID)
		if err != nil {
			return out
		}
		out.ShareProgress = status
		if status.Status == "completed" || status.Status == "failed" {
			break
		}
	}
	return out
}

func localShareReceipt(status int, body any, in daemon.LocalShare) (shareReceipt, error) {
	out := shareReceipt{RequestID: in.RequestID}
	if status == 404 || status == 405 {
		return out, errs.New("YOOOCLAW_SHARE_UNSUPPORTED", "Upgrade and restart the local daemon to send shares")
	}
	envelope, _ := body.(map[string]any)
	if e, ok := envelope["error"].(map[string]any); ok {
		code, _ := e["code"].(string)
		message, _ := e["message"].(string)
		if code != "" && message != "" {
			if !strings.HasPrefix(code, "YOOOCLAW_") {
				code = "YOOOCLAW_SHARE_" + strings.TrimPrefix(code, "SHARE_")
			}
			return out, errs.New(code, message)
		}
	}
	data, _ := envelope["data"].(map[string]any)
	unknown := transfercloud.ShareError("SHARE_RESULT_UNKNOWN")
	if status != 200 || envelope["ok"] != true || data["requestId"] != in.RequestID {
		return out, unknown
	}
	if in.RecordingID != "" {
		id, _ := data["assetId"].(string)
		if !strings.HasPrefix(id, "ast_") {
			return out, unknown
		}
		out.Status, out.AssetID = "completed", id
	} else {
		out.Status, _ = data["status"].(string)
		switch out.Status {
		case "processing", "uploading", "waiting", "completed", "failed":
		default:
			return out, unknown
		}
	}
	return out, nil
}

func shareWriteError(err error, rid string) error {
	var e *errs.Error
	if errors.As(err, &e) {
		if e.Details == nil {
			e.Details = map[string]any{}
		}
		e.Details["requestId"] = rid
		return e
	}
	var code transfercloud.ShareError
	if !errors.As(err, &code) {
		code = "SHARE_RESULT_UNKNOWN"
	}
	message := map[transfercloud.ShareError]string{
		"AUTH_REQUIRED":       "Check your organization credentials",
		"FORBIDDEN":           "Check your membership and permission to share this content",
		"MEMBER_SHARING_OFF":  "Member sharing is disabled by your organization",
		"RESHARE_UNAVAILABLE": "The share is unavailable or the server needs an upgrade. Do not re-upload it",
		"SHARE_REJECTED":      "Check the content and selected recipients",
		"REQUEST_CONFLICT":    "Check sent shares before starting another request",
		"SERVICE_UNAVAILABLE": "The share service is unavailable. Retry with the same request ID",
	}[code]
	if message == "" {
		message = "Could not confirm the result. Check sent shares and retry only with the same request ID"
	}
	return errs.New("YOOOCLAW_SHARE_"+strings.TrimPrefix(string(code), "SHARE_"), message, map[string]any{"requestId": rid})
}
