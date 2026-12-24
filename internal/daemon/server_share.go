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
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/YoooClaw/cli/internal/shareintent"
	"github.com/YoooClaw/cli/internal/transfercloud"
)

type shareParams struct {
	local       *shareintent.Request
	RequestID   string          `json:"requestId"`
	FilePath    string          `json:"filePath"`
	RecordingID string          `json:"recordingId"`
	SourceType  string          `json:"sourceType"`
	ShareTo     json.RawMessage `json:"shareTo"`
	ShareScope  string          `json:"shareScope"`
}

var shareUUID = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")
var sharePhone = regexp.MustCompile("^1[0-9]{10}$")

// RawMessage preserves the difference between an omitted list and explicit null.
func (p shareParams) targets() (transfercloud.Targets, bool) {
	to := transfercloud.Targets{Scope: p.ShareScope}
	switch p.ShareScope {
	case "organization", "all":
		return to, p.ShareTo == nil
	case "members":
		if json.Unmarshal(p.ShareTo, &to.To) != nil || len(to.To) == 0 || len(to.To) > 100 {
			return to, false
		}
	default:
		return to, false
	}
	for _, v := range to.To {
		if strings.TrimSpace(v) != v || (!sharePhone.MatchString(v) && (!strings.HasPrefix(v, "mem_") || len(v) <= 4)) {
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
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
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
	key := s.recordingKeyForLabel(auth.clientLabel)
	c := transfercloud.NewShareClient(key, config.ResolveCloudHost(s.cfg))
	if r.URL.Path == "/gateway/recordings.share" {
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
	// Only the bound client may share artifacts when credentials are shared.
	set := s.snapshotCreds()
	if auth.scope() != "" && !artifactAllowed(auth.clientLabel, len(set.Entries)) {
		gatewayErr(w, "FILE_ACCESS_DENIED", "Artifact sharing is not enabled for this client")
		return
	}
	s.acceptArtifact(ctx, w, c, p, to, "/home/admin")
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
	s.acceptShareFile(ctx, w, c, transfercloud.ShareRequest{Targets: to, RequestID: p.RequestID, Name: filepath.Base(file.Name()), Size: size}, file)
}

func artifactAllowed(label string, count int) bool {
	configured := os.Getenv("YOOOCLAW_SHARE_LABEL")
	return configured == label && configured != "" || configured == "" && count == 1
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
				bg, done := context.WithTimeout(context.Background(), 110*time.Minute)
				defer done()
				c.RunShare(bg, in, accepted, file)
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
	if !strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsFunc(p, unicode.IsControl) || !utf8.ValidString(p) {
		return ""
	}
	rel := path.Clean(strings.TrimLeft(p, "/"))
	if rel == "." || rel == "home/admin" || strings.HasPrefix(rel, "home/admin/") {
		return ""
	}
	return rel
}

// The App supplies the path after /home/admin. Pin the parent and open the
// same regular file we inspected, without following links to other locations.
func openArtifact(home, p string) (*os.File, int64, string) {
	clean := artifactRelativePath(p)
	if clean == "" {
		return nil, 0, "INVALID_PARAMS"
	}
	const denied = "FILE_ACCESS_DENIED"
	rel := filepath.FromSlash(clean)
	if !filepath.IsLocal(rel) {
		return nil, 0, denied
	}
	// Context records have their own account-bound share path. Hidden files
	// and directories include the daemon's credentials and private settings.
	if clean == "Context" || strings.HasPrefix(clean, "Context/") || strings.Contains("/"+clean, "/.") {
		return nil, 0, denied
	}
	root, err := openArtifactParent(home, filepath.Dir(rel))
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
	if info.Size() < 1 || info.Size() > 1<<30 || utf8.RuneCountInString(name) > 255 || strings.TrimSpace(name) != name {
		return nil, 0, "CONTENT_INVALID"
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, 0, denied
	}
	actual, err := f.Stat()
	if err != nil || !actual.Mode().IsRegular() || fsutil.LinkCount(actual) > 1 || !os.SameFile(info, actual) || actual.Size() != info.Size() {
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
	if (p.SourceType != recording.SourceMobileApp && p.SourceType != recording.SourceCaptureApp) || !fsutil.IsSafeName(p.RecordingID) {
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
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(raw) <= 1<<20 && len(strings.TrimSpace(string(raw))) == 0) {
		gatewayErr(w, "SUMMARY_NOT_READY", "Generate a summary first")
		return
	}
	if err != nil || len(raw) > 1<<20 || !utf8.Valid(raw) {
		gatewayErr(w, "CONTENT_INVALID", "The summary is unreadable or exceeds 1 MiB")
		return
	}
	title := strings.TrimSpace(e.Title)
	if title == "" {
		title = strings.TrimSpace(e.Metadata.Name)
	}
	if utf8.RuneCountInString(title) > 200 {
		title = string([]rune(title)[:200])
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
	if !strings.EqualFold(filepath.Ext(name), ".md") {
		return nil, os.ErrInvalid
	}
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
	return io.ReadAll(io.LimitReader(f, (1<<20)+1))
}
