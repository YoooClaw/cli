package cli

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/capturerecording"
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/clientlabel"
	"github.com/YoooClaw/cli/internal/daemon"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/YoooClaw/cli/internal/shareintent"
	"github.com/YoooClaw/cli/internal/transfercloud"
	"github.com/spf13/cobra"
)

type shareInput struct {
	daemon.LocalShare
	AssetID             string
	kind, query, sender string
	recipients          []string
}

func parseShareInput(cmd *cobra.Command, args []string) (shareInput, error) {
	f := cmd.Flags()
	var in shareInput
	in.Request = shareintent.Request{RequestID: flagStr(cmd, "request-id"), ConfirmAll: flagBool(cmd, "confirm-all"), Retry: f.Changed("request-id")}
	if !in.Retry {
		in.RequestID = shareintent.NewID()
	}
	in.Targets.Scope = flagStr(cmd, "scope")
	if f.Changed("to") {
		in.Targets.To, _ = f.GetStringArray("to")
		if len(in.Targets.To) == 0 {
			return in, errs.New(errs.CodeInvalidArgument, "Provide a member ID for --to")
		}
	}
	in.recipients, _ = f.GetStringArray("to-name")
	if !f.Changed("scope") && (f.Changed("to") || f.Changed("to-name")) {
		in.Targets.Scope = "members"
	}
	if f.Changed("to-name") {
		if in.Targets.Scope != "members" || in.ConfirmAll || len(in.recipients) == 0 || len(in.recipients) > 100 {
			return in, errs.New(errs.CodeInvalidArgument, "Use --to-name for up to 100 colleagues with members scope")
		}
		for i, name := range in.recipients {
			in.recipients[i] = strings.TrimSpace(name)
			if in.recipients[i] == "" {
				return in, errs.New(errs.CodeInvalidArgument, "Provide a colleague name for --to-name")
			}
		}
		slices.Sort(in.recipients)
		in.recipients = slices.Compact(in.recipients)
	} else if err := in.Validate(); err != nil {
		return in, err
	}

	if cmd.Name() == "reshare" {
		in.sender = strings.TrimSpace(flagStr(cmd, "sender"))
		if f.Changed("sender") && (in.sender == "" || !f.Changed("title")) {
			return in, errs.New(errs.CodeInvalidArgument, "Use --sender with a name and --title")
		}
		if len(args) == 1 && !f.Changed("title") && strings.TrimSpace(args[0]) != "" {
			in.AssetID = args[0]
		} else if len(args) == 0 && strings.TrimSpace(flagStr(cmd, "title")) != "" {
			in.kind, in.query = "share", strings.TrimSpace(flagStr(cmd, "title"))
		} else {
			return in, errs.New(errs.CodeInvalidArgument, "Choose either --title or one received asset ID")
		}
		return in, nil
	}

	invalid := errs.New(errs.CodeInvalidArgument, "Choose one file (--file-name or --data-id), --artifact, one recording (--recording-name or --recording-id with --source-type), or --text-stdin with an optional --title")
	count := 0
	for _, key := range []string{"file-name", "data-id", "artifact", "recording-name", "recording-id"} {
		if f.Changed(key) {
			if strings.TrimSpace(flagStr(cmd, key)) == "" {
				return in, invalid
			}
			count++
		}
	}
	if flagBool(cmd, "text-stdin") {
		count++
	} else if f.Changed("title") {
		return in, invalid
	}
	if count != 1 || (f.Changed("sha256") && !f.Changed("data-id")) ||
		(f.Changed("source-type") && !f.Changed("recording-id") && !f.Changed("recording-name")) {
		return in, invalid
	}
	in.DataID, in.SHA256 = flagStr(cmd, "data-id"), flagStr(cmd, "sha256")
	in.Artifact = flagStr(cmd, "artifact")
	in.RecordingID, in.SourceType = flagStr(cmd, "recording-id"), flagStr(cmd, "source-type")
	switch {
	case f.Changed("file-name"):
		in.kind, in.query = "file", flagStr(cmd, "file-name")
	case f.Changed("recording-name"):
		if f.Changed("source-type") && in.SourceType != recording.SourceCaptureApp && in.SourceType != recording.SourceMobileApp {
			return in, invalid
		}
		in.kind, in.query = "recording", strings.TrimSpace(flagStr(cmd, "recording-name"))
	case !flagBool(cmd, "text-stdin") && !in.ValidSource():
		return in, invalid
	}
	return in, nil
}

// IDs and file digests stay inside the CLI. Only the public choice fields
// below are returned when the caller needs to disambiguate a name.
type shareMatch struct {
	ID, Name, Source, Time, Sender, Digest string
	Restricted                             bool
}

type shareLookup struct {
	Kind, Query string
	Matches     []shareMatch
}

func (in *shareInput) resolve(ctx *clictx.Context, cmd *cobra.Command, c *transfercloud.ShareClient, label string) error {
	var groups []shareLookup
	if in.kind != "" {
		matches, err := in.sourceMatches(cmd.Context(), ctx, c, label)
		if err != nil {
			return err
		}
		groups = append(groups, shareLookup{in.kind, in.query, matches})
	}
	for _, name := range in.recipients {
		matches, err := memberMatches(cmd.Context(), c, name)
		if err != nil {
			return err
		}
		groups = append(groups, shareLookup{"member", name, matches})
	}
	picks, _ := cmd.Flags().GetStringArray("pick")
	if cmd.Flags().Changed("pick") && len(picks) == 0 {
		return errs.New(errs.CodeInvalidArgument, "Provide a choice code for --pick")
	}
	selected, err := in.selectMatches(groups, picks)
	if err != nil {
		return err
	}
	for i, m := range selected {
		switch groups[i].Kind {
		case "member":
			in.Targets.To = append(in.Targets.To, m.ID)
		case "file":
			in.DataID, in.SHA256 = m.ID, m.Digest
		case "recording":
			in.RecordingID, in.SourceType = m.ID, m.Source
		case "share":
			if m.Restricted {
				return errs.New("YOOOCLAW_SHARE_RESHARE_UNAVAILABLE", "This received item cannot be forwarded")
			}
			in.AssetID = m.ID
		}
	}
	if (in.kind == "file" || in.kind == "recording") && !in.ValidSource() {
		return errs.New(errs.CodeInvalidArgument, "Invalid selected source")
	}
	return in.Validate()
}

func (in shareInput) sourceMatches(call context.Context, ctx *clictx.Context, c *transfercloud.ShareClient, label string) ([]shareMatch, error) {
	var matches []shareMatch
	switch in.kind {
	case "file":
		store, err := localData(ctx, true)
		if err != nil {
			return nil, err
		}
		files, err := store.RecordFilesByName(in.query)
		if err != nil {
			return nil, err
		}
		for _, o := range files {
			if len(o.SHA256) != sha256.Size*2 {
				return nil, errs.New("YOOOCLAW_SHARE_CONTENT_INVALID", "Cannot verify the selected upload")
			}
			matches = append(matches, shareMatch{ID: o.ID, Name: o.Name, Digest: o.SHA256, Time: o.CreatedAt.Format(time.RFC3339)})
		}
	case "recording":
		for _, source := range []string{recording.SourceMobileApp, recording.SourceCaptureApp} {
			if in.SourceType != "" && in.SourceType != source {
				continue
			}
			store := recording.NewStorage(ctx.Paths.Recordings, nil)
			if source == recording.SourceCaptureApp {
				store = recording.NewCaptureStorage(capturerecording.RecordingsPath(ctx.Paths.Voice), nil)
			}
			entries, err := store.ReadSourceSnapshot(call, capturerecording.Query{})
			if err != nil {
				return nil, errs.New("YOOOCLAW_SHARE_RECORDING_LIST_UNAVAILABLE", "Cannot check the recording index")
			}
			for _, e := range entries {
				if e.LegacyCaptureDeleted || !clientlabel.Shared(e.ClientLabel) && e.ClientLabel != label {
					continue
				}
				title, name := strings.TrimSpace(e.Title), strings.TrimSpace(e.Metadata.Name)
				if !strings.EqualFold(title, in.query) && !strings.EqualFold(name, in.query) {
					continue
				}
				matches = append(matches, shareMatch{ID: e.ID, Name: firstNonEmpty(title, name), Source: source, Time: e.Metadata.CreatedAt})
			}
		}
	case "share":
		filter := transfercloud.ShareFilter{Scope: "received", Keyword: in.query}
		if len([]rune(in.query)) > 100 {
			filter.Keyword = string([]rune(in.query)[:100])
		}
		list, err := c.ListShares(call, filter)
		if err != nil {
			return nil, err
		}
		for _, a := range list.Items {
			// Pixiu searches sender and body too. Only a title can select a forward.
			if strings.EqualFold(strings.TrimSpace(a.Title), in.query) && (in.sender == "" || shareNameMatches(a.Sender, in.sender)) {
				matches = append(matches, shareMatch{ID: a.ID, Name: a.Title, Time: a.Time, Sender: a.Sender, Restricted: !a.CanReshare})
			}
		}
	}
	return matches, nil
}

// Pixiu labels occupied digital employees as 数字员工（姓名）.
func shareNameMatches(display, name string) bool {
	display = strings.TrimSpace(display)
	if strings.EqualFold(display, name) {
		return true
	}
	digital, holder, ok := strings.Cut(display, "（")
	if !ok || !strings.HasSuffix(holder, "）") {
		return false
	}
	return strings.EqualFold(digital, name) || strings.EqualFold(strings.TrimSuffix(holder, "）"), name)
}

func memberMatches(ctx context.Context, c *transfercloud.ShareClient, name string) ([]shareMatch, error) {
	var matches []shareMatch
	seen := map[string]bool{}
	for page := 1; ; page++ {
		resp, err := c.ShareTargets(ctx, name, page)
		if err != nil {
			return nil, err
		}
		before := len(seen)
		for _, m := range resp.Members {
			if seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			if shareNameMatches(m.Name, name) {
				matches = append(matches, shareMatch{ID: m.ID, Name: m.Name})
			}
		}
		if !resp.More {
			return matches, nil
		}
		if len(seen) == before {
			return nil, errs.New("YOOOCLAW_SHARE_TARGETS_UNAVAILABLE", "Cannot verify the complete member list")
		}
	}
}

// Recompute choices from the current snapshot. A position in a page is not
// a stable selection: a new item, replacement file or account switch must
// invalidate a prior choice instead of silently selecting the remaining row.
func (in shareInput) selectMatches(groups []shareLookup, picks []string) ([]shareMatch, error) {
	selected := make([]shareMatch, len(groups))
	ambiguous := false
	for i, g := range groups {
		switch len(g.Matches) {
		case 0:
			return nil, errs.New("YOOOCLAW_SHARE_NO_MATCH", "No exact match. Check the name before sharing", map[string]any{"kind": g.Kind, "query": g.Query})
		case 1:
			selected[i] = g.Matches[0]
		default:
			ambiguous = true
			slices.SortFunc(g.Matches, func(a, b shareMatch) int {
				if a.Source != b.Source {
					return strings.Compare(a.Source, b.Source)
				}
				return strings.Compare(a.ID, b.ID)
			})
		}
	}
	if !ambiguous && len(picks) == 0 {
		return selected, nil
	}
	invalid := errs.New("YOOOCLAW_SHARE_INVALID_PICK", "Selection changed or is invalid. Check the current choices before sending")
	raw, _ := json.Marshal([]any{in.Owner, in.Targets, in.AssetID, in.DataID, in.SHA256, in.Artifact, in.RecordingID, in.SourceType, in.sender, groups})
	snapshot := sha256.Sum256(raw)
	known := map[string]bool{}
	var choices []map[string]any
	for i, g := range groups {
		if len(g.Matches) < 2 {
			continue
		}
		start := len(choices)
		for j, m := range g.Matches {
			digest := sha256.Sum256([]byte(fmt.Sprintf("%x/%d/%d", snapshot, i, j)))
			code := fmt.Sprintf("%08d", binary.BigEndian.Uint32(digest[:4])%100000000)
			if known[code] {
				return nil, invalid
			}
			known[code] = true
			if slices.Contains(picks, code) {
				if selected[i].ID != "" {
					return nil, invalid
				}
				selected[i] = m
			}
			option := map[string]any{"kind": g.Kind, "query": g.Query, "pick": code, "name": m.Name}
			if m.Time != "" {
				option["time"] = m.Time
			}
			if m.Source != "" {
				option["sourceType"] = m.Source
			}
			if m.Sender != "" {
				option["sender"] = m.Sender
			}
			if m.Restricted {
				option["canReshare"] = false
			}
			if g.Kind == "member" && len(m.ID) > 8 {
				option["suffix"] = m.ID[len(m.ID)-4:]
			}
			choices = append(choices, option)
		}
		if selected[i].ID != "" {
			choices = choices[:start]
		}
	}
	for _, code := range picks {
		if !known[code] {
			return nil, invalid
		}
		delete(known, code)
	}
	if len(choices) > 0 {
		return nil, errs.New("YOOOCLAW_SHARE_AMBIGUOUS", "Ask which match to use. Repeat the command with --pick CODE for each choice", map[string]any{"choices": choices})
	}
	return selected, nil
}
