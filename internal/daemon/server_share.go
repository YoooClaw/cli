package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/clientlabel"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/YoooClaw/cli/internal/shareintent"
	"github.com/YoooClaw/cli/internal/transfercloud"
)

type shareParams struct {
	local          *shareintent.Request
	RequestID      string          `json:"requestId"`
	FilePath       string          `json:"filePath"`
	ArtifactPrefix string          `json:"artifactPrefix"`
	RecordingID    string          `json:"recordingId"`
	SourceType     string          `json:"sourceType"`
	ShareTo        json.RawMessage `json:"shareTo"`
	ShareScope     string          `json:"shareScope"`
}

var shareUUID = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

// Clients may encode an empty audience as null or []. Omit it on the Pixiu request.
func (p shareParams) targets() (transfercloud.Targets, bool) {
	to := transfercloud.Targets{Scope: p.ShareScope}
	switch p.ShareScope {
	case "organization", "all":
		var empty []string
		return to, p.ShareTo == nil || (json.Unmarshal(p.ShareTo, &empty) == nil && len(empty) == 0)
	case "members":
		if json.Unmarshal(p.ShareTo, &to.To) != nil || len(to.To) == 0 {
			return to, false
		}
	default:
		return to, false
	}
	for i, v := range to.To {
		to.To[i] = strings.TrimSpace(v)
		if to.To[i] == "" {
			return to, false
		}
	}
	return to, true
}

type shareCloud interface {
	Accept(context.Context, transfercloud.ShareRequest) (transfercloud.Accepted, error)
	RunShare(context.Context, transfercloud.ShareRequest, transfercloud.Accepted, *os.File)
	ShareSummary(context.Context, string, string, string, transfercloud.Targets) (transfercloud.TextReceipt, error)
}

func (s *server) handleShare(w http.ResponseWriter, r *http.Request, auth authResult) {
	var p shareParams
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF {
		gatewayErr(w, "INVALID_PARAMS", "Invalid share request format")
		return
	}
	if !shareUUID.MatchString(p.RequestID) {
		gatewayErr(w, "INVALID_PARAMS", "requestId is required and must be a UUID")
		return
	}
	to, valid := p.targets()
	if !valid {
		gatewayErr(w, "INVALID_PARAMS", "shareScope must be organization, members or all. Provide a nonempty shareTo only for members")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	key := s.shareKey(auth)
	c := transfercloud.NewShareClient(key, config.ResolveCloudHost(s.cfg))
	if r.URL.Path == "/gateway/recordings.share" {
		if p.ArtifactPrefix != "" {
			gatewayErr(w, "INVALID_PARAMS", "artifactPrefix applies only to files.share")
			return
		}
		s.shareRecording(ctx, w, auth, p, c, to)
		return
	}
	if artifactRelativePath(p.FilePath) == "" {
		gatewayErr(w, "INVALID_PARAMS", "A valid filePath is required")
		return
	}
	if key == "" {
		gatewayErr(w, "AUTH_REQUIRED", "Configure your organization credentials first")
		return
	}
	prefix := p.ArtifactPrefix
	if prefix == "" {
		prefix = s.artifactPrefix()
	}
	s.acceptArtifact(ctx, w, c, p, to, prefix)
}

func (s *server) artifactPrefix() string {
	if prefix := s.cfg.Data.ArtifactPrefix; prefix != "" {
		return prefix
	}
	// If the home is unknown, openArtifact rejects the empty prefix.
	home, _ := os.UserHomeDir()
	return home
}

func (s *server) acceptArtifact(ctx context.Context, w http.ResponseWriter, c shareCloud, p shareParams, to transfercloud.Targets, home string) {
	file, size, code := openArtifact(home, p.FilePath)
	if code != "" {
		gatewayErr(w, code, "Cannot read the specified artifact")
		return
	}
	if p.local != nil {
		info, err := file.Stat()
		if err != nil {
			file.Close()
			gatewayErr(w, "FILE_ACCESS_DENIED", "Cannot inspect the artifact")
			return
		}
		if !s.bindLocalShare(w, p.local, "artifact", p.FilePath, strconv.FormatInt(size, 10), info.ModTime().UTC().Format(time.RFC3339Nano)) {
			file.Close()
			return
		}
	}
	s.acceptShareFile(ctx, w, c, transfercloud.ShareRequest{Targets: to, RequestID: p.RequestID, Name: path.Base(artifactRelativePath(p.FilePath)), Size: size}, file)
}

// Remote requests use the authenticated connection's key, even on a multi-key host.
// Only local invocations without a client identity use the configured default.
func (s *server) shareKey(auth authResult) string {
	set := s.snapshotCreds()
	if label := auth.scope(); label != "" {
		for _, entry := range set.Entries {
			if entry.Label == label {
				return entry.Key
			}
		}
	} else if (auth.authKind == "local" || auth.authKind == "gateway-token") && set.DefaultEntry != nil {
		return set.DefaultEntry.Key
	}
	return ""
}

// acceptShareFile takes ownership of the file, including rejected and duplicate requests.
func (s *server) acceptShareFile(ctx context.Context, w http.ResponseWriter, c shareCloud, in transfercloud.ShareRequest, file *os.File) {
	accepted, err := c.Accept(ctx, in)
	if err != nil {
		file.Close()
		shareGatewayError(w, err)
		return
	}
	if accepted.Status == "processing" {
		// The server's random challenge is unique to this account and request.
		if _, loaded := s.runningShares.LoadOrStore(accepted.Challenge, true); !loaded {
			go func() {
				defer s.runningShares.Delete(accepted.Challenge)
				defer file.Close()
				// Transfer lifetime is independent of the accepting RPC. Individual
				// requests still use the transport's own timeouts and retry policy.
				c.RunShare(context.Background(), in, accepted, file)
			}()
		} else {
			file.Close()
		}
	} else {
		file.Close()
	}
	gatewayOK(w, map[string]string{"requestId": in.RequestID, "status": accepted.Status})
}

func shareGatewayError(w http.ResponseWriter, err error) {
	var code transfercloud.ShareError
	if !errors.As(err, &code) {
		code = "SERVICE_UNAVAILABLE"
	}
	message := "Could not confirm the share. Check your session, recipients and share status"
	switch code {
	case "METHOD_NOT_FOUND":
		message = "File share tasks are unavailable. Ask your administrator to check or upgrade Pixiu"
	case "REQUEST_CONFLICT":
		message = "This requestId was used with different parameters. Check the original share"
	case "SHARE_RESULT_UNKNOWN":
		message = "Share status unknown. Check again with the original requestId"
	case "MEMBER_SHARING_OFF":
		message = "Member sharing is disabled by your organization"
	case "SHARE_REJECTED":
		message = "Check the recipients and shared content"
	}
	gatewayErr(w, string(code), message)
}

// Clean a relative path so that an attempted escape stays visible to os.Root
// instead of silently selecting a different file inside the home directory.
func artifactRelativePath(p string) string {
	p = filepath.ToSlash(p)
	if strings.Contains(p, "://") || strings.Contains(p, "\\") || strings.ContainsFunc(p, unicode.IsControl) || !utf8.ValidString(p) {
		return ""
	}
	rel := path.Clean(strings.TrimLeft(p, "/"))
	if rel == "." {
		return ""
	}
	return rel
}

func openArtifact(home, p string) (*os.File, int64, string) {
	if strings.Contains("/"+filepath.ToSlash(home)+"/", "/../") {
		return nil, 0, "INVALID_PARAMS"
	}
	home = filepath.Clean(home)
	if !filepath.IsAbs(home) {
		return nil, 0, "INVALID_PARAMS"
	}
	// Accept both an App suffix and an already-prefixed path on a component boundary.
	base := filepath.ToSlash(home)
	p = filepath.ToSlash(p)
	if p == base {
		return nil, 0, "INVALID_PARAMS"
	}
	p = strings.TrimPrefix(p, strings.TrimSuffix(base, "/")+"/")
	clean := artifactRelativePath(p)
	if clean == "" {
		return nil, 0, "INVALID_PARAMS"
	}
	const denied = "FILE_ACCESS_DENIED"
	rel := filepath.FromSlash(clean)
	if !filepath.IsLocal(rel) {
		return nil, 0, denied
	}
	// Follow links to regular files inside the prefix, then pin the resolved
	// directories so replacing a link cannot redirect an in-flight upload.
	baseDir, err := filepath.EvalSymlinks(home)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, "NOT_FOUND"
		}
		return nil, 0, denied
	}
	target, err := filepath.EvalSymlinks(filepath.Join(baseDir, rel))
	if os.IsNotExist(err) {
		return nil, 0, "NOT_FOUND"
	}
	if err != nil {
		return nil, 0, denied
	}
	rel, err = filepath.Rel(baseDir, target)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, 0, denied
	}
	root, err := openArtifactParent(baseDir, filepath.Dir(rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, "NOT_FOUND"
	}
	if err != nil {
		return nil, 0, denied
	}
	defer root.Close()
	name := filepath.Base(rel)
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, "NOT_FOUND"
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, 0, denied
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, 0, denied
	}
	actual, err := f.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) || actual.Size() != info.Size() {
		f.Close()
		return nil, 0, denied
	}
	return f, actual.Size(), ""
}

func openArtifactParent(home, dir string) (*os.Root, error) {
	root, err := os.OpenRoot(home)
	if err != nil || dir == "." {
		return root, err
	}
	for _, component := range strings.Split(dir, string(filepath.Separator)) {
		info, err := root.Lstat(component)
		if err != nil {
			root.Close()
			return nil, err
		}
		if !info.IsDir() {
			root.Close()
			return nil, os.ErrPermission
		}
		child, err := root.OpenRoot(component)
		root.Close()
		if err != nil {
			return nil, err
		}
		actual, err := child.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			child.Close()
			return nil, os.ErrPermission
		}
		root = child
	}
	return root, nil
}

func (s *server) shareRecording(ctx context.Context, w http.ResponseWriter, auth authResult, p shareParams, c shareCloud, to transfercloud.Targets) {
	if (p.SourceType != recording.SourceMobileApp && p.SourceType != recording.SourceCaptureApp) || strings.TrimSpace(p.RecordingID) == "" {
		gatewayErr(w, "INVALID_PARAMS", "recordingId is required and sourceType must be mobile_app or capture_app")
		return
	}
	store, ok := s.recordingStore(w, p.SourceType, "recordings.share")
	if !ok {
		return
	}
	e, found, err := store.LookupSourceByID(ctx, p.RecordingID)
	if err != nil {
		gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "Recording index unavailable")
		return
	}
	if !found || e.LegacyCaptureDeleted || !clientlabel.Visible(e.ClientLabel, auth.scope()) || (p.local != nil && !clientlabel.Shared(e.ClientLabel) && e.ClientLabel != auth.clientLabel) {
		gatewayErr(w, "NOT_FOUND", "Recording not found")
		return
	}
	if e.SummaryFile == "" {
		gatewayErr(w, "SUMMARY_NOT_READY", "Generate a summary first")
		return
	}
	raw, err := readSummary(filepath.Dir(store.SummariesDir()), e.SummaryFile)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(strings.TrimSpace(string(raw))) == 0) {
		gatewayErr(w, "SUMMARY_NOT_READY", "Generate a summary first")
		return
	}
	if err != nil || !utf8.Valid(raw) {
		gatewayErr(w, "CONTENT_INVALID", "The summary is unreadable")
		return
	}
	title := strings.TrimSpace(e.Title)
	if title == "" {
		title = strings.TrimSpace(e.Metadata.Name)
	}
	if p.local != nil && !s.bindLocalShare(w, p.local, "recording", p.SourceType, p.RecordingID, title, string(raw)) {
		return
	}
	receipt, err := c.ShareSummary(ctx, p.RequestID, title, string(raw), to)
	if err != nil {
		shareGatewayError(w, err)
		return
	}
	gatewayOK(w, map[string]string{"requestId": receipt.RequestID, "assetId": receipt.ID, "category": "text", "createdAt": receipt.Created})
}

func readSummary(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(f)
}
