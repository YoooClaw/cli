package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/YoooClaw/cli/internal/relay"
	"github.com/YoooClaw/cli/internal/shareintent"
	"github.com/YoooClaw/cli/internal/transfercloud"
)

// LocalShare is accepted only by the local CLI endpoint. No local fields
// are added to the App's gateway/files.share or gateway/recordings.share.
type LocalShare struct {
	shareintent.Request
	DataID      string `json:"dataId,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	Artifact    string `json:"artifact,omitempty"`
	RecordingID string `json:"recordingId,omitempty"`
	SourceType  string `json:"sourceType,omitempty"`
}

func (p LocalShare) ValidSource() bool {
	count := 0
	for _, v := range []string{p.DataID, p.Artifact, p.RecordingID} {
		if v != "" {
			count++
		}
	}
	if count != 1 || (p.SHA256 != "" && p.DataID == "") {
		return false
	}
	if p.RecordingID != "" {
		return p.SourceType == recording.SourceMobileApp || p.SourceType == recording.SourceCaptureApp
	}
	return p.SourceType == "" && (p.Artifact == "" || artifactRelativePath(p.Artifact) != "")
}

func (s *server) handleLocalShare(w http.ResponseWriter, r *http.Request, auth authResult) {
	if (auth.authKind != "local" && auth.authKind != "gateway-token") || r.Header.Get(relay.InternalHTTPHeader) != "" || !isLoopbackRemote(r) {
		writeJSON(w, 403, errBody(errs.CodeUnauthorized, "Only the local CLI can share desktop records"))
		return
	}
	var in LocalShare
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || !in.ValidSource() || in.Validate() != nil {
		gatewayErr(w, "INVALID_PARAMS", "Choose one source and a valid share audience")
		return
	}
	set := s.snapshotCreds()
	entry := set.DefaultEntry
	host := config.ResolveCloudHost(s.cfg)
	if entry == nil || entry.Key == "" || !secretEqual(in.Owner, shareintent.Owner(entry.Label, entry.Key, host)) {
		gatewayErr(w, "AUTH_REQUIRED", "The CLI and daemon must use the same account and environment. Reload the daemon and select the source again")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	client := transfercloud.NewShareClient(entry.Key, host)
	p := shareParams{local: &in.Request, RequestID: in.RequestID, FilePath: in.Artifact, RecordingID: in.RecordingID, SourceType: in.SourceType}
	switch {
	case in.RecordingID != "":
		s.shareRecording(ctx, w, authResult{clientLabel: entry.Label, authKind: "local"}, p, client, in.Targets)
	case in.Artifact != "":
		s.acceptArtifact(ctx, w, client, p, in.Targets, s.artifactPrefix())
	default:
		store := s.dataStore()
		if dir := recordWorkspaceDir(s.cfg); dir != "" {
			store.Workspace = &data.Workspace{Dir: dir, Label: entry.Label, Identity: in.Owner, Cache: s.recordCache, PrivateWrites: len(set.Entries) > 1}
		}
		s.shareDataFile(ctx, w, client, store, entry.Label, in)
	}
}

func (s *server) bindLocalShare(w http.ResponseWriter, r *shareintent.Request, kind string, snapshot ...string) bool {
	if err := r.Bind(s.ctx.Paths.State, kind, snapshot...); err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			gatewayErr(w, e.Code, e.Message)
		} else {
			gatewayErr(w, "STORAGE_UNAVAILABLE", "Cannot save this share for retry")
		}
		return false
	}
	return true
}

func (s *server) shareDataFile(ctx context.Context, w http.ResponseWriter, c shareCloud, store *data.Store, label string, in LocalShare) {
	o, err := store.Show(in.DataID, label)
	if err != nil || o.Source != data.RecordSource || o.ClientLabel != label {
		if in.Gateway {
			recordShareError(w, err, "NOT_FOUND", "Record not found")
		} else {
			gatewayErr(w, "NOT_FOUND", "Choose an available file from the current account's upload history")
		}
		return
	}
	text := o.IsTextRecord()
	if in.Gateway && o.SizeBytes <= 0 {
		gatewayErr(w, "CONTENT_INVALID", "Record is empty")
		return
	}
	if len(o.SHA256) != 64 || (!text && (o.Name == "" || filepath.Base(o.Name) != o.Name)) {
		gatewayErr(w, "CONTENT_INVALID", "Invalid record metadata")
		return
	}
	if in.SHA256 != "" && o.SHA256 != in.SHA256 {
		gatewayErr(w, "RECORD_CONFLICT", "The selected file changed. Select it again")
		return
	}
	f, err := store.OpenLocal(o)
	if err != nil {
		recordShareError(w, err, "FILE_ACCESS_DENIED", "The selected file changed or is unavailable")
		return
	}
	if text {
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, o.SizeBytes+1))
		hash := sha256.Sum256(raw)
		if err != nil || int64(len(raw)) != o.SizeBytes || hex.EncodeToString(hash[:]) != o.SHA256 {
			gatewayErr(w, "RECORD_CONFLICT", "The selected text changed. Select it again")
			return
		}
		if !utf8.Valid(raw) || strings.TrimSpace(string(raw)) == "" {
			gatewayErr(w, "CONTENT_INVALID", "Choose a nonempty UTF-8 text record")
			return
		}
		title := strings.TrimSpace(o.Title)
		if !s.bindLocalShare(w, &in.Request, "record-text", in.DataID, title, o.SHA256) {
			return
		}
		receipt, err := c.ShareSummary(ctx, in.RequestID, title, string(raw), in.Targets)
		if err != nil {
			shareGatewayError(w, err)
			return
		}
		if in.Gateway {
			if _, err := time.Parse(time.RFC3339, receipt.Created); err != nil {
				shareGatewayError(w, transfercloud.ShareError("SHARE_RESULT_UNKNOWN"))
				return
			}
		}
		gatewayOK(w, map[string]string{"requestId": receipt.RequestID, "assetId": receipt.ID, "category": "text", "status": "completed", "createdAt": receipt.Created})
		return
	}
	if !s.bindLocalShare(w, &in.Request, "data", in.DataID, o.Name, o.SHA256) {
		f.Close()
		return
	}
	s.acceptShareFile(ctx, w, c, transfercloud.ShareRequest{RequestID: in.RequestID, Targets: in.Targets, Name: o.Name, Size: o.SizeBytes, ExpectedSHA256: o.SHA256}, f)
}
