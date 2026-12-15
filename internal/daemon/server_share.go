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
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/clientlabel"
	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/fsutil"
	"github.com/YoooClaw/cli/internal/recording"
	"github.com/YoooClaw/cli/internal/transfercloud"
)

type shareParams struct {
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
		gatewayErr(w, "INVALID_PARAMS", "分享请求格式错误")
		return
	}
	if !shareUUID.MatchString(p.RequestID) {
		gatewayErr(w, "INVALID_PARAMS", "requestId 必填，格式为 UUID")
		return
	}
	to, valid := p.targets()
	if !valid {
		gatewayErr(w, "INVALID_PARAMS", "shareScope 仅支持 organization、members、all，仅 members 必须传非空 shareTo")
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
	if !validArtifactPath(p.FilePath) {
		gatewayErr(w, "INVALID_PARAMS", "需要有效的 filePath")
		return
	}
	if key == "" {
		gatewayErr(w, "AUTH_REQUIRED", "请先配置企业凭据")
		return
	}
	// A tenant-specific artifact root must not be shared across unrelated profiles.
	set := s.snapshotCreds()
	label := os.Getenv("YOOOCLAW_SHARE_LABEL")
	if (label != "" && auth.scope() != "" && auth.clientLabel != label) || (label == "" && len(set.Entries) > 1 && auth.scope() != "") {
		gatewayErr(w, "FILE_ACCESS_DENIED", "当前客户端未绑定产物目录")
		return
	}
	s.acceptArtifact(ctx, w, c, p, to, "/home/admin", os.Getenv("YOOOCLAW_SHARE_ROOT"))
}

func (s *server) acceptArtifact(ctx context.Context, w http.ResponseWriter, c shareCloud, p shareParams, to transfercloud.Targets, home, allowed string) {
	file, size, code := openArtifact(home, allowed, p.FilePath)
	if code != "" {
		gatewayErr(w, code, "无法读取指定产物")
		return
	}
	in := transfercloud.ShareRequest{Targets: to, RequestID: p.RequestID, Name: path.Base(p.FilePath), Size: size}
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
	gatewayOK(w, map[string]string{"requestId": p.RequestID, "status": accepted.Status})
}

func shareGatewayError(w http.ResponseWriter, err error) {
	var code transfercloud.ShareError
	if !errors.As(err, &code) {
		code = "SERVICE_UNAVAILABLE"
	}
	message := "分享请求未能确认，请检查登录、接收人或分享状态"
	switch code {
	case "METHOD_NOT_FOUND":
		message = "当前服务未提供文件分享任务接口，请联系管理员检查或升级 Pixiu 服务"
	case "REQUEST_CONFLICT":
		message = "requestId 已用于其他分享参数，请核对原分享"
	case "SHARE_RESULT_UNKNOWN":
		message = "分享结果未知，请使用原 requestId 确认结果"
	case "SHARE_REJECTED":
		message = "请检查接收人和分享内容"
	}
	gatewayErr(w, string(code), message)
}

func validArtifactPath(p string) bool {
	return len(p) > 1 && p[0] == '/' && p == path.Clean(p) && p != "/home/admin" && !strings.HasPrefix(p, "/home/admin/") &&
		!strings.Contains(p, "\\") && !strings.ContainsFunc(p, unicode.IsControl) && utf8.ValidString(p)
}

// Open relative to a pinned directory. A symlink cannot redirect an upload
// outside the configured artifact tree, even if it changes after validation.
func openArtifact(home, allowed, p string) (*os.File, int64, string) {
	if !validArtifactPath(p) {
		return nil, 0, "INVALID_PARAMS"
	}
	const denied = "FILE_ACCESS_DENIED"
	if !filepath.IsAbs(allowed) || filepath.Clean(allowed) != allowed || home == allowed {
		return nil, 0, denied
	}
	dir, err := filepath.Rel(home, allowed)
	if err != nil || !filepath.IsLocal(dir) {
		return nil, 0, denied
	}
	rel, err := filepath.Rel(allowed, filepath.Join(home, filepath.FromSlash(p[1:])))
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, 0, denied
	}
	root, err := openArtifactRoot(home, dir)
	if err != nil {
		return nil, 0, denied
	}
	defer root.Close()
	info, err := root.Stat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, "NOT_FOUND"
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, 0, denied
	}
	name := filepath.Base(rel)
	if info.Size() < 1 || info.Size() > 1<<30 || utf8.RuneCountInString(name) > 255 || strings.TrimSpace(name) != name {
		return nil, 0, "CONTENT_INVALID"
	}
	f, err := root.Open(rel)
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

// Pin the allowlisted directory one component at a time. Opening the
// entire path relative to home would follow a symlink to a sibling tree.
func openArtifactRoot(home, dir string) (*os.Root, error) {
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	for _, component := range strings.Split(dir, string(filepath.Separator)) {
		info, err := root.Lstat(component)
		if err != nil || !info.IsDir() {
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
		gatewayErr(w, "INVALID_PARAMS", "需要 recordingId，sourceType 仅支持 mobile_app 或 capture_app")
		return
	}
	store, ok := s.recordingStore(w, p.SourceType, "recordings.share")
	if !ok {
		return
	}
	e, found, err := store.LookupSourceByID(ctx, p.RecordingID)
	if err != nil {
		gatewayErr(w, "RECORDING_LIST_UNAVAILABLE", "录音索引不可用")
		return
	}
	if !found || e.LegacyCaptureDeleted || !clientlabel.Visible(e.ClientLabel, auth.scope()) {
		gatewayErr(w, "NOT_FOUND", "未找到录音")
		return
	}
	if e.SummaryFile == "" {
		gatewayErr(w, "SUMMARY_NOT_READY", "请先生成总结")
		return
	}
	raw, err := readSummary(filepath.Dir(store.SummariesDir()), e.SummaryFile)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(raw) <= 1<<20 && len(strings.TrimSpace(string(raw))) == 0) {
		gatewayErr(w, "SUMMARY_NOT_READY", "请先生成总结")
		return
	}
	if err != nil || len(raw) > 1<<20 || !utf8.Valid(raw) {
		gatewayErr(w, "CONTENT_INVALID", "总结不可读或超过 1 MiB")
		return
	}
	title := strings.TrimSpace(e.Title)
	if title == "" {
		title = strings.TrimSpace(e.Metadata.Name)
	}
	if utf8.RuneCountInString(title) > 200 {
		title = string([]rune(title)[:200])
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
