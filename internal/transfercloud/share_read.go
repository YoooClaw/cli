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

	"github.com/YoooClaw/cli/internal/errs"
)

// Keep the Pixiu wire format private. Only explicit projections below cross
// the CLI boundary, even when upstream adds fields.
type shareAsset struct {
	CanReshare bool   `json:"can_reshare"`
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Preview    string `json:"preview"`
	Category   string `json:"category"`
	Sender     string `json:"uploader"`
	Mine       bool   `json:"mine"`
	Created    string `json:"created_at"`
	Received   string `json:"shared_at"`
	Content    string `json:"content"`
	Audience   string `json:"share_scope"`
	To         []struct {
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
	CanReshare bool   `json:"canReshare"`
	ID         string `json:"id"`
	Title      string `json:"title,omitempty"`
	Preview    string `json:"preview,omitempty"`
	Sender     string `json:"sender,omitempty"`
	Time       string `json:"time"`
	Category   string `json:"category"`
	FileName   string `json:"fileName,omitempty"`
}
type ShareList struct {
	Items []ShareItem `json:"items"`
	More  bool        `json:"more,omitempty"`
}

// Bound receipts and list pages. Asset detail carries the complete shared text.
const maxShareResponseBytes = 64 << 20

func decodeShareResponse(body io.Reader, out any) bool {
	var bounded *io.LimitedReader
	if _, detail := out.(*shareAsset); !detail {
		bounded = &io.LimitedReader{R: body, N: maxShareResponseBytes + 1}
		body = bounded
	}
	dec := json.NewDecoder(body)
	return dec.Decode(out) == nil && dec.Decode(new(any)) == io.EOF && (bounded == nil || bounded.N > 0)
}

func badShareResponse() error {
	return errs.New("YOOOCLAW_SHARE_INVALID_RESPONSE", "The share service returned an incomplete response. Check the service version")
}

func (c *ShareClient) read(ctx context.Context, path string, out any) error {
	if c.client.apiKey == "" {
		return errs.New(errs.CodeCredentialMissing, "Configure your organization credentials first")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return errs.New(errs.CodeConfigInvalid, "Invalid share service address")
	}
	req.Header.Set("X-Api-Key-Id", c.client.apiKey)
	res, err := c.client.http.Do(req)
	if err != nil {
		return errs.New(errs.CodeNetworkError, "Could not connect to the share service. Try again later")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 200:
		if !decodeShareResponse(res.Body, out) {
			return badShareResponse()
		}
		return nil
	case 400:
		return errs.New(errs.CodeInvalidArgument, "Invalid share query. Check the scope and time range")
	case 401:
		return errs.New(errs.CodeUnauthorized, "Your organization session expired. Sign in again")
	case 403:
		var reason struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&reason)
		switch reason.Error {
		case "需要本组织管理员身份":
			return errs.New(shareAdminRequired, "An organization administrator is required to view all shares")
		case "当前账号未加入任何组织":
			return errs.New("YOOOCLAW_SHARE_NO_ORGANIZATION", "Join an organization and activate your digital employee before viewing shares")
		}
		return errs.New("YOOOCLAW_SHARE_FORBIDDEN", "Access denied. Check your organization membership and share scope")
	case 404:
		if strings.HasPrefix(path, "/share-targets?") {
			return errs.New("YOOOCLAW_SHARE_UNSUPPORTED", "Ask your administrator to upgrade Pixiu to search recipients")
		}
		return errs.New(errs.CodeNotFound, "No accessible share or task was found")
	case 405:
		return errs.New("YOOOCLAW_SHARE_UNSUPPORTED", "This service version does not support this query")
	default:
		return errs.New(errs.CodeNetworkError, "The share service is temporarily unavailable. Try again later")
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
		return errs.New(errs.CodeInvalidArgument, "Invalid share scope")
	}
	if f.Category != "" && f.Category != "file" && f.Category != "text" {
		return errs.New(errs.CodeInvalidArgument, "--category must be text or file")
	}
	q := url.Values{"scope": {f.Scope}, "limit": {"100"}}
	if keyword := strings.TrimSpace(f.Keyword); keyword != "" {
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
				return errs.New("YOOOCLAW_SHARE_FORBIDDEN", "Organization permissions changed during the query. Run it again")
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
			item := ShareItem{CanReshare: a.CanReshare, ID: a.ID, Title: a.Title, Sender: a.Sender, Category: a.Category, Time: a.Created}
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
		return a, errs.New(errs.CodeInvalidArgument, "Use an asset ID from the share list")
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
	CanReshare bool     `json:"canReshare"`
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
	d := ShareDetail{CanReshare: a.CanReshare, Title: a.Title, Sender: a.Sender, Content: a.Content}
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
		return ShareProgress{}, errs.New(errs.CodeInvalidArgument, "The file share request ID must be a UUID")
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
		out.Reason = map[string]string{"SHARE_REJECTED": "Share rejected", "CONTENT_INVALID": "Invalid file contents", "FILE_ACCESS_DENIED": "File access denied", "UPLOAD_FAILED": "Upload failed", "TASK_TIMEOUT": "Task timed out"}[task.Code]
		if out.Reason == "" {
			out.Reason = "File sharing failed"
		}
	case "processing", "waiting", "uploading":
	default:
		return ShareProgress{}, badShareResponse()
	}
	return out, nil
}
