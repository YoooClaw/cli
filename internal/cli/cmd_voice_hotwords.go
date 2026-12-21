package cli

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/creds"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/output"
	"github.com/YoooClaw/cli/internal/voice"
	"github.com/spf13/cobra"
)

const (
	hotwordNonASCIIMaxChars = 15
	hotwordASCIIMaxChars    = 50
	hotwordASCIIMaxSegments = 7
)

const hotwordBatchHelp = `Separate terms with spaces. Quote terms containing spaces. Terms are submitted in order.
A conflict (409) or validation failure (422) does not stop the batch. Authentication (401/403), network and service errors stop further submissions.
Successful changes persist. A partial failure exits with a nonzero code. Each result has status ok, error or not_attempted.`

func newVoiceHotwordsCmd() *cobra.Command {
	group := &cobra.Command{
		Use:   "hotwords",
		Short: "Manage cloud speech-recognition hotwords for the current account",
		Long:  "List, add or delete cloud hotwords for the current account.\n\n" + hotwordBatchHelp,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
		Example: `  yoooclaw voice hotwords list --format json
  yoooclaw voice hotwords add "Starbridge" "YoooClaw Capture"
  yoooclaw voice hotwords delete "Starbridge" "YoooClaw Capture"`,
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List active hotwords by page",
		Args:  cobra.NoArgs,
		RunE:  run(voiceHotwordList),
		Long:  "JSON returns count and items for this page. Each item's text is the original term. To fetch the next page, pass next_cursor unchanged to --cursor. The last page omits next_cursor. Sum count across pages for a dictionary total. NDJSON emits only the current page's terms.",
		Example: `  yoooclaw voice hotwords list --limit 20 --format json
  yoooclaw voice hotwords list --limit 20 --cursor 42 --format json`,
	}
	list.Flags().Int("limit", 50, "Terms per page (1–100)")
	list.Flags().Int64("cursor", 0, "next_cursor from the previous page (omit for the first page)")
	add := &cobra.Command{
		Use:   "add <term> [term...]",
		Short: "Add one or more hotwords",
		Args:  cobra.MinimumNArgs(1),
		RunE:  run(voiceHotwordMutate),
		Long: fmt.Sprintf("Add terms as written. A term with non-ASCII characters may contain up to %d Unicode code points including spaces. An ASCII-only term may contain up to %d characters including spaces and %d whitespace-separated segments.\nBlank or oversized terms are skipped and reported with correction hints. Split or shorten oversized terms before retrying. Adding an existing term also succeeds.\n\n",
			hotwordNonASCIIMaxChars, hotwordASCIIMaxChars, hotwordASCIIMaxSegments) + hotwordBatchHelp,
		Example: `  yoooclaw voice hotwords add "Starbridge" "YoooClaw Capture"`,
	}
	del := &cobra.Command{
		Use:     "delete <term> [term...]",
		Aliases: []string{"remove"},
		Short:   "Delete one or more hotwords",
		Args:    cobra.MinimumNArgs(1),
		RunE:    run(voiceHotwordMutate),
		Long:    "Delete cloud terms for this account by exact text. Deleting an absent term also succeeds.\n\n" + hotwordBatchHelp,
		Example: `  yoooclaw voice hotwords delete "Starbridge" "YoooClaw Capture"`,
	}
	group.AddCommand(list, add, del)
	return group
}

func voiceHotwordClient(ctx *clictx.Context) voice.HotwordClient {
	return voice.HotwordClient{Host: cloudHost(ctx), APIKey: creds.ResolveAPIKey().Value}
}

func voiceHotwordList(ctx *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	limit, _ := cmd.Flags().GetInt("limit")
	cursor, _ := cmd.Flags().GetInt64("cursor")
	if limit < 1 || limit > 100 || cursor < 0 {
		return nil, errs.New(errs.CodeInvalidArgument, "--limit must be an integer from 1 to 100 and --cursor must be a nonnegative integer")
	}
	page, err := voiceHotwordClient(ctx).List(cmd.Context(), limit, cursor)
	if err != nil {
		return nil, err
	}
	rows := make([]any, 0, len(page.Items))
	for _, word := range page.Items {
		rows = append(rows, map[string]any{"text": word.Text})
	}
	if ctx.Format == output.NDJSON {
		return rows, nil
	}
	result := map[string]any{"ok": true, "count": len(rows), "items": rows}
	if page.NextCursor != nil {
		result["next_cursor"] = *page.NextCursor
	}
	return result, nil
}

func validateNewHotword(word string) *errs.Error {
	const hint = "Split the term into separate hotwords or shorten it before retrying."
	if strings.TrimSpace(word) == "" {
		return errs.New(errs.CodeInvalidArgument, "Hotword cannot be empty or whitespace").WithHint("Remove blank entries or provide the intended term.")
	}
	if strings.ContainsFunc(word, func(r rune) bool { return r >= utf8.RuneSelf }) {
		if count := utf8.RuneCountInString(word); count > hotwordNonASCIIMaxChars {
			return errs.Newf(errs.CodeInvalidArgument, "Hotword %q contains non-ASCII text and has %d Unicode code points (limit %d).", word, count, hotwordNonASCIIMaxChars).WithHint(hint)
		}
		return nil
	}
	var violations []string
	if len(word) > hotwordASCIIMaxChars {
		violations = append(violations, fmt.Sprintf("%d characters (limit %d)", len(word), hotwordASCIIMaxChars))
	}
	if segments := len(strings.Fields(word)); segments > hotwordASCIIMaxSegments {
		violations = append(violations, fmt.Sprintf("%d segments (limit %d)", segments, hotwordASCIIMaxSegments))
	}
	if len(violations) > 0 {
		return errs.Newf(errs.CodeInvalidArgument, "ASCII hotword %q exceeds the limits: %s.", word, strings.Join(violations, ", ")).WithHint(hint)
	}
	return nil
}

func voiceHotwordMutate(ctx *clictx.Context, cmd *cobra.Command, words []string) (any, error) {
	action := cmd.Name()
	if action == "delete" {
		for _, word := range words {
			if strings.TrimSpace(word) == "" {
				return nil, errs.New(errs.CodeInvalidArgument, "Hotword cannot be empty or whitespace")
			}
		}
	}

	client := voiceHotwordClient(ctx)
	results := make([]any, 0, len(words))
	var batchErr *errs.Error
	stopIndex := -1
	var succeeded, notAttempted int
	for i, word := range words {
		var failure *errs.Error
		if action == "add" {
			failure = validateNewHotword(word)
		}
		if failure == nil {
			if stopIndex >= 0 {
				results = append(results, map[string]any{"text": word, "status": "not_attempted"})
				notAttempted++
				continue
			}
			failure = client.Mutate(cmd.Context(), action, word)
		}
		if failure == nil {
			results = append(results, map[string]any{"text": word, "status": "ok"})
			succeeded++
			continue
		}
		results = append(results, map[string]any{"text": word, "status": "error", "error": failure.Payload()})
		if stopIndex < 0 {
			batchErr = failure
			if failure.Code != errs.CodeInvalidArgument && failure.Code != errs.CodeAlreadyExists {
				stopIndex = i
			}
		}
	}
	if batchErr != nil {
		if action == "add" && len(words) > 1 {
			summary := fmt.Sprintf("Batch add finished: %d succeeded, %d failed, %d not attempted.", succeeded, len(words)-succeeded-notAttempted, notAttempted)
			if stopIndex >= 0 {
				summary += fmt.Sprintf(" Stopped at hotword %q: %s", words[stopIndex], batchErr.Message)
			} else {
				batchErr.WithHint("Check the errors and hints in results. Retry only the affected terms.")
			}
			batchErr.Message = summary
		}
		batchErr.Details["results"] = results
		return nil, batchErr
	}
	if ctx.Format == output.NDJSON {
		return results, nil
	}
	return map[string]any{"ok": true, "action": action, "results": results}, nil
}
