package transfercloud

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/errs"
)

// Keep the Pixiu wire format private. Only explicit projections below cross
// the CLI boundary, even when upstream adds fields.
type shareAsset struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Preview  string `json:"preview"`
	Category string `json:"category"`
	Sender   string `json:"uploader"`
	Mine     bool   `json:"mine"`
	Created  string `json:"created_at"`
	Received string `json:"shared_at"`
	Content  string `json:"content"`
	Audience string `json:"share_scope"`
	To       []struct {
		Name string `json:"name"`
	} `json:"share_to"`
	File *struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
		URL    string `json:"download_url"`
	} `json:"file"`
}

type ShareFilter struct {
	Scope, Category, Sender, Keyword string
	From, To                         time.Time
	Offset, Limit                    int
}

type ShareItem struct {
	ID       string `json:"id"`
	Title    string `json:"title,omitempty"`
	Preview  string `json:"preview,omitempty"`
	Sender   string `json:"sender,omitempty"`
	Time     string `json:"time"`
	Category string `json:"category"`
	FileName string `json:"fileName,omitempty"`
}
type ShareList struct {
	Items []ShareItem `json:"items"`
	More  bool        `json:"more,omitempty"`
}

func badShareResponse() error {
	return errs.New("YOOOCLAW_SHARE_INVALID_RESPONSE", "分享服务返回的数据不完整，请检查服务版本")
}

func (c *ShareClient) read(ctx context.Context, path string, out any) error {
	if c.client.apiKey == "" {
		return errs.New(errs.CodeCredentialMissing, "请先配置企业账号凭据")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return errs.New(errs.CodeConfigInvalid, "分享服务地址无效")
	}
	req.Header.Set("X-Api-Key-Id", c.client.apiKey)
	res, err := c.client.http.Do(req)
	if err != nil {
		return errs.New(errs.CodeNetworkError, "连接分享服务失败，请稍后重试")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 200:
		// Up to 1 MiB of UTF-8 text may expand when JSON-escaped.
		dec := json.NewDecoder(io.LimitReader(res.Body, 8<<20))
		if dec.Decode(out) != nil || dec.Decode(new(any)) != io.EOF {
			return badShareResponse()
		}
		return nil
	case 400:
		return errs.New(errs.CodeInvalidArgument, "分享查询参数无效，请检查范围或时间")
	case 401:
		return errs.New(errs.CodeUnauthorized, "企业登录已失效，请重新登录")
	case 403:
		var reason struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&reason)
		switch reason.Error {
		case "需要本组织管理员身份":
			return errs.New(shareAdminRequired, "查看全组织分享需要本组织管理员权限")
		case "当前账号未加入任何组织":
			return errs.New("YOOOCLAW_SHARE_NO_ORGANIZATION", "当前账号未加入任何组织，请先加入企业并激活数字员工")
		}
		return errs.New("YOOOCLAW_SHARE_FORBIDDEN", "当前账号无权访问，请检查成员状态和查看范围")
	case 404:
		return errs.New(errs.CodeNotFound, "未找到有权查看的分享或任务")
	case 405:
		return errs.New("YOOOCLAW_SHARE_UNSUPPORTED", "当前服务版本不支持此查询")
	default:
		return errs.New(errs.CodeNetworkError, "分享服务暂不可用，请稍后重试")
	}
}

func (a shareAsset) valid() bool {
	return uploadID.MatchString(a.ID) && a.Kind == "share" && (a.Audience == "members" || a.Audience == "all" || a.Audience == "organization") &&
		((a.Category == "text" && a.File == nil) || (a.Category == "file" && a.File != nil && a.File.Name != ""))
}

// Walk server cursors internally, counting after sender and keyword filters.
// Stop after observing the next matching item for bounded lists.
func (c *ShareClient) walkShares(ctx context.Context, f ShareFilter, visit func(ShareItem) bool) error {
	switch f.Scope {
	case "received", "direct", "sent", "public", "organization":
	default:
		return errs.New(errs.CodeInvalidArgument, "分享范围无效")
	}
	if f.Category != "" && f.Category != "file" && f.Category != "text" {
		return errs.New(errs.CodeInvalidArgument, "--category 仅支持 text 或 file")
	}
	q := url.Values{"scope": {f.Scope}, "limit": {"100"}}
	if keyword := strings.TrimSpace(f.Keyword); keyword != "" {
		if utf8.RuneCountInString(keyword) > 100 {
			return errs.New(errs.CodeInvalidArgument, "--keyword 不能超过 100 个字符")
		}
		q.Set("keyword", keyword)
	}
	if f.Category != "" {
		q.Set("category", f.Category)
	}
	if !f.From.IsZero() {
		q.Set("from", f.From.UTC().Format(time.RFC3339Nano))
	}
	if !f.To.IsZero() {
		q.Set("to", f.To.UTC().Format(time.RFC3339Nano))
	}
	if f.Offset == 0 && f.Limit > 0 && f.Limit < 100 && f.Sender == "" {
		q.Set("limit", strconv.Itoa(f.Limit+1))
	}
	seen := map[string]bool{}
	sender := strings.ToLower(f.Sender)
	for {
		var page struct {
			Scope  string       `json:"scope"`
			Assets []shareAsset `json:"assets"`
			More   *bool        `json:"has_more"`
			Cursor string       `json:"next_cursor"`
		}
		if err := c.read(ctx, "/assets?"+q.Encode(), &page); err != nil {
			if len(seen) > 0 && adminRequired(err) {
				return errs.New("YOOOCLAW_SHARE_FORBIDDEN", "查询期间组织权限发生变化，请重新查询")
			}
			return err
		}
		// A legacy server may silently ignore scope. Never interpret its mixed list as an inbox.
		if page.Scope != f.Scope || page.Assets == nil || page.More == nil {
			return badShareResponse()
		}
		for _, a := range page.Assets {
			if !a.valid() || (f.Scope == "sent" && !a.Mine) || ((f.Scope == "received" || f.Scope == "direct") && a.Mine) {
				return badShareResponse()
			}
			filename := ""
			if a.File != nil {
				filename = a.File.Name
			}
			item := ShareItem{ID: a.ID, Title: a.Title, Sender: a.Sender, Category: a.Category, Time: a.Created}
			if a.Category == "text" {
				item.Preview = a.Preview
			}
			if !strings.Contains(strings.ToLower(a.Sender), sender) {
				continue
			}
			if f.Scope == "sent" {
				item.Sender = ""
			}
			if (f.Scope == "received" || f.Scope == "direct") && a.Received != "" {
				item.Time = a.Received
			}
			if filename != a.Title {
				item.FileName = filename
			}
			if !visit(item) {
				return nil
			}
		}
		if !*page.More {
			return nil
		}
		if page.Cursor == "" || seen[page.Cursor] || len(page.Assets) == 0 {
			return badShareResponse()
		}
		seen[page.Cursor] = true
		q.Set("cursor", page.Cursor)
	}
}

func (c *ShareClient) ListShares(ctx context.Context, f ShareFilter) (ShareList, error) {
	result := ShareList{Items: []ShareItem{}}
	err := c.walkShares(ctx, f, func(v ShareItem) bool {
		if f.Offset > 0 {
			f.Offset--
			return true
		}
		if f.Limit > 0 && len(result.Items) >= f.Limit {
			result.More = true
			return false
		}
		result.Items = append(result.Items, v)
		return true
	})
	if err != nil {
		return ShareList{}, err
	}
	return result, nil
}

func (c *ShareClient) CountShares(ctx context.Context, f ShareFilter) (int, error) {
	n := 0
	err := c.walkShares(ctx, f, func(ShareItem) bool { n++; return true })
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (c *ShareClient) asset(ctx context.Context, id string, admin bool) (shareAsset, error) {
	var a shareAsset
	if !uploadID.MatchString(id) {
		return a, errs.New(errs.CodeInvalidArgument, "请使用分享列表中的资产 ID")
	}
	path := "/assets/" + id
	if admin {
		path += "?scope=organization"
	}
	if err := c.read(ctx, path, &a); err != nil {
		return shareAsset{}, err
	}
	if a.ID != id || !a.valid() {
		return shareAsset{}, badShareResponse()
	}
	return a, nil
}

type ShareDetail struct {
	Title      string   `json:"title,omitempty"`
	Sender     string   `json:"sender,omitempty"`
	Content    string   `json:"content,omitempty"`
	FileName   string   `json:"fileName,omitempty"`
	Size       int64    `json:"sizeBytes,omitempty"`
	Audience   string   `json:"audience,omitempty"`
	Recipients []string `json:"recipients,omitempty"`
}

func (c *ShareClient) GetShare(ctx context.Context, id string, admin, recipients bool) (ShareDetail, error) {
	a, err := c.asset(ctx, id, admin)
	if err != nil {
		return ShareDetail{}, err
	}
	d := ShareDetail{Title: a.Title, Sender: a.Sender, Content: a.Content}
	if a.File != nil {
		d.FileName = a.File.Name
		d.Size = a.File.Size
	}
	if recipients {
		d.Content, d.FileName, d.Size = "", "", 0
		d.Audience = a.Audience
		if a.Audience == "members" {
			for _, m := range a.To {
				if m.Name != "" {
					d.Recipients = append(d.Recipients, m.Name)
				}
			}
		}
	}
	return d, nil
}

var shareTaskID = regexp.MustCompile("^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$")

type ShareProgress struct {
	Status  string `json:"status"`
	AssetID string `json:"assetId,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func (p ShareProgress) terminal() bool {
	return p.Status == "completed" || p.Status == "failed"
}

func (c *ShareClient) ShareStatus(ctx context.Context, id string) (ShareProgress, error) {
	if !shareTaskID.MatchString(id) {
		return ShareProgress{}, errs.New(errs.CodeInvalidArgument, "文件分享请求 ID 必须是 UUID")
	}
	var task struct {
		ID      string `json:"request_id"`
		Status  string `json:"status"`
		AssetID string `json:"asset_id"`
		Code    string `json:"error_code"`
	}
	if err := c.read(ctx, "/share-tasks/"+id, &task); err != nil {
		return ShareProgress{}, err
	}
	if task.ID != id {
		return ShareProgress{}, badShareResponse()
	}
	out := ShareProgress{Status: task.Status}
	switch task.Status {
	case "completed":
		if !uploadID.MatchString(task.AssetID) {
			return ShareProgress{}, badShareResponse()
		}
		out.AssetID = task.AssetID
	case "failed":
		out.Reason = map[string]string{"SHARE_REJECTED": "分享被拒绝", "CONTENT_INVALID": "文件内容无效", "FILE_ACCESS_DENIED": "文件不可访问", "UPLOAD_FAILED": "上传失败", "TASK_TIMEOUT": "任务超时"}[task.Code]
		if out.Reason == "" {
			out.Reason = "文件分享失败"
		}
	case "processing", "waiting", "uploading":
	default:
		return ShareProgress{}, badShareResponse()
	}
	return out, nil
}
