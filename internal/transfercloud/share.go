package transfercloud

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Pixiu uses unwrapped JSON, independent of the device migration API.
type ShareClient struct {
	client *Client
	base   string
}

func NewShareClient(apiKey, host string) *ShareClient {
	c := New(apiKey, host)
	return &ShareClient{client: c, base: strings.TrimSuffix(c.baseURL, apiPath) + "/pixiu/agent/v1"}
}

type Targets struct {
	Scope string   `json:"share_scope"`
	To    []string `json:"share_to,omitempty"`
}

type ShareRequest struct {
	ExpectedSHA256 string `json:"-"` // Optional digest of the selected Context record.
	Targets
	RequestID string `json:"request_id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
}

type Accepted struct {
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
	Challenge string `json:"challenge"`
}

type TextReceipt struct {
	RequestID string `json:"request_id"`
	ID        string `json:"id"`
	Created   string `json:"created_at"`
}

type shareUpload struct {
	Bucket      string `json:"bucket"`
	Region      string `json:"region"`
	ObjectKey   string `json:"object_key"`
	Endpoint    string `json:"endpoint"`
	Credentials struct {
		AccessKeyID     string `json:"access_key_id"`
		AccessKeySecret string `json:"access_key_secret"`
		SecurityToken   string `json:"security_token"`
		Expiration      string `json:"expiration"`
	} `json:"credentials"`
}

type fileDecision struct {
	ID        string       `json:"id"`
	RequestID string       `json:"request_id"`
	Status    string       `json:"status"`
	Required  bool         `json:"upload_required"`
	Upload    *shareUpload `json:"upload"`
}

type ShareError string

func (e ShareError) Error() string { return string(e) }

const unknown = ShareError("SHARE_RESULT_UNKNOWN")
const rejected = ShareError("SHARE_REJECTED")
const invalid = ShareError("CONTENT_INVALID")
const uploadFailed = ShareError("UPLOAD_FAILED")

var errIncomplete = errors.New("object incomplete")
var errShareRefreshStopped = errors.New("Pixiu upload credentials cannot be renewed")
var errShareFinalized = errors.New("share already finalized by Pixiu")
var uploadID = regexp.MustCompile("^ast_[A-Za-z0-9_-]{1,36}$")

func (c *ShareClient) post(ctx context.Context, path string, body, out any) error {
	if c.client.apiKey == "" {
		return ShareError("AUTH_REQUIRED")
	}
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return invalid
		}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+path, &buf)
	if err != nil {
		return ShareError("SERVICE_UNAVAILABLE")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key-Id", c.client.apiKey)
	res, err := c.client.http.Do(req)
	if err != nil {
		return unknown
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 200, 201, 202:
		if out != nil && json.NewDecoder(io.LimitReader(res.Body, 1<<17)).Decode(out) != nil {
			return unknown
		}
		return nil
	case 401:
		return ShareError("AUTH_REQUIRED")
	case 403:
		var reason struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&reason) == nil && reason.Code == "member_sharing_off" {
			return ShareError("MEMBER_SHARING_OFF")
		}
		return ShareError("FORBIDDEN")
	case 404, 409:
		if strings.HasSuffix(path, "/refresh") {
			return errShareRefreshStopped
		}
		if res.StatusCode == http.StatusNotFound {
			if strings.HasSuffix(path, "/reshare") {
				return ShareError("RESHARE_UNAVAILABLE")
			}
			if path == "/share-tasks" {
				return ShareError("METHOD_NOT_FOUND")
			}
			return ShareError("SERVICE_UNAVAILABLE")
		}
		if strings.HasSuffix(path, "/complete") {
			return errIncomplete
		}
		return ShareError("REQUEST_CONFLICT")
	case 503:
		return ShareError("SERVICE_UNAVAILABLE")
	case 400:
		return rejected
	default:
		return unknown
	}
}

func (c *ShareClient) ShareSummary(ctx context.Context, rid, title, text string, to Targets) (TextReceipt, error) {
	var out TextReceipt
	body := struct {
		Targets
		RequestID string `json:"request_id"`
		Kind      string `json:"kind"`
		Source    string `json:"source_agent"`
		Title     string `json:"title,omitempty"`
		Content   string `json:"content"`
	}{Targets: to, RequestID: rid, Kind: "share", Source: "cli", Title: strings.TrimSpace(title), Content: text}
	err := c.post(ctx, "/assets", body, &out)
	if err == nil && (out.RequestID != rid || !uploadID.MatchString(out.ID) || out.Created == "") {
		err = unknown
	}
	return out, err
}

func (c *ShareClient) Accept(ctx context.Context, in ShareRequest) (Accepted, error) {
	var out Accepted
	first, cancel := context.WithTimeout(ctx, 12*time.Second)
	err := c.post(first, "/share-tasks", in, &out)
	cancel()
	if errors.Is(err, unknown) && ctx.Err() == nil {
		// A lost receipt must not leave the task stranded in processing.
		out = Accepted{}
		err = c.post(ctx, "/share-tasks", in, &out)
	}
	if err != nil {
		return out, err
	}
	if out.RequestID != in.RequestID {
		return out, unknown
	}
	switch out.Status {
	case "processing":
		if b, e := hex.DecodeString(out.Challenge); e != nil || len(b) != 16 {
			return out, unknown
		}
	case "completed", "failed", "uploading", "waiting":
	default:
		return out, unknown
	}
	return out, nil
}

// Snapshot the authorized open descriptor once. The SDK reopens a path for
// every attempt, so never hand it the caller-controlled original path.
func (c *ShareClient) RunShare(ctx context.Context, in ShareRequest, a Accepted, f *os.File) {
	err := c.sendFile(ctx, in, a, f)
	if err == nil || errors.Is(err, unknown) || errors.Is(err, ShareError("REQUEST_CONFLICT")) {
		return
	}
	code := uploadFailed
	if errors.Is(err, invalid) {
		code = invalid
	} else if errors.Is(err, rejected) {
		code = rejected
	}
	report, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = c.post(report, "/share-tasks/"+in.RequestID+"/fail", map[string]string{"error_code": string(code)}, nil)
}

func (c *ShareClient) sendFile(ctx context.Context, in ShareRequest, a Accepted, f *os.File) error {
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() != in.Size {
		return invalid
	}
	dir, err := os.MkdirTemp("", "yoooclaw-share-*")
	if err != nil {
		return uploadFailed
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "content")
	tmp, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return uploadFailed
	}
	sum, secret := sha256.New(), sha512.New512_256()
	n, err := io.Copy(io.MultiWriter(tmp, sum, secret), io.LimitReader(f, in.Size+1))
	if closeErr := tmp.Close(); err != nil || closeErr != nil || n != in.Size {
		return invalid
	}
	after, err := f.Stat()
	if err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return invalid
	}
	if in.ExpectedSHA256 != "" && hex.EncodeToString(sum.Sum(nil)) != in.ExpectedSHA256 {
		return invalid
	}
	mac := hmac.New(sha256.New, secret.Sum(nil))
	mac.Write([]byte(a.Challenge))
	contentType := mime.TypeByExtension(filepath.Ext(in.Name))
	if contentType == "" || len(contentType) > 127 {
		contentType = "application/octet-stream"
	}
	body := struct {
		ShareRequest
		SHA         string `json:"sha256"`
		Proof       string `json:"proof"`
		ContentType string `json:"content_type"`
		Kind        string `json:"kind"`
		Source      string `json:"source_agent"`
	}{in, hex.EncodeToString(sum.Sum(nil)), hex.EncodeToString(mac.Sum(nil)), contentType, "share", "cli"}
	var result fileDecision
	var submitErr error
	err = retry(ctx, func() error {
		result = fileDecision{}
		submitErr = c.post(ctx, "/files", body, &result)
		if errors.Is(submitErr, unknown) || errors.Is(submitErr, ShareError("SERVICE_UNAVAILABLE")) {
			return submitErr
		}
		return nil
	})
	if submitErr != nil {
		return submitErr
	}
	if err != nil {
		return err
	}
	if result.RequestID != in.RequestID {
		return unknown
	}
	switch result.Status {
	case "completed", "waiting":
		if result.Required || result.Upload != nil || (result.Status == "completed" && result.ID == "") {
			return unknown
		}
		return nil
	case "uploading":
		if !result.Required {
			return unknown
		}
	default:
		return unknown
	}
	task, err := result.uploadTask()
	if err != nil {
		return err
	}
	base := "/files/" + task.TaskID
	var uncertain bool
	_, err = c.client.uploadFile(ctx, path, uploadFilePlan{
		kind: "share", contentType: contentType,
		create: func(context.Context, string) (*UploadTask, error) { return task, nil },
		refresh: func(ctx context.Context, old *UploadTask) (*UploadTask, error) {
			var response fileDecision
			e := c.post(ctx, base+"/refresh", nil, &response)
			if errors.Is(e, errShareRefreshStopped) {
				// Another request may already have finalized this upload.
				if progress, statusErr := c.ShareStatus(ctx, in.RequestID); statusErr == nil && progress.terminal() {
					return nil, errShareFinalized
				}
			}
			if e != nil {
				return nil, e
			}
			next, e := response.uploadTask()
			if e != nil || response.RequestID != in.RequestID || next.TaskID != old.TaskID || next.Bucket != old.Bucket || next.Region != old.Region || next.ObjectKey != old.ObjectKey || next.Endpoint != old.Endpoint {
				return nil, uploadFailed
			}
			return next, nil
		},
		complete: func(ctx context.Context, id, key string) (*uploadCompletion, error) {
			var receipt struct {
				ID   string `json:"id"`
				File struct {
					Size int64 `json:"size"`
				} `json:"file"`
			}
			e := c.post(ctx, base+"/complete", nil, &receipt)
			uncertain = errors.Is(e, unknown) || errors.Is(e, ShareError("SERVICE_UNAVAILABLE"))
			if e != nil {
				// A 409 can mean either missing bytes or a permanent checksum failure.
				// A lost response may also hide a successful commit.
				progress, statusErr := c.ShareStatus(ctx, in.RequestID)
				if statusErr != nil {
					// A conflict alone cannot distinguish missing bytes from a finished task.
					uncertain = true
					return nil, unknown
				}
				if progress.terminal() {
					return nil, errShareFinalized
				}
				return nil, e
			}
			if receipt.ID != id || receipt.File.Size != in.Size {
				uncertain = true
				return nil, unknown
			}
			return &uploadCompletion{taskID: id, objectKey: key, fileSize: receipt.File.Size}, nil
		},
		completeHint:       func(*UploadTask) string { return "Share confirmation pending" },
		invalidFileMessage: "File unavailable", sizeMismatchMessage: "File size mismatch",
	})
	if errors.Is(err, errShareFinalized) {
		return nil // Pixiu already owns the final outcome, including the failure reason.
	}
	if err != nil && uncertain {
		return unknown
	}
	return err
}

func (d fileDecision) uploadTask() (*UploadTask, error) {
	u := d.Upload
	if u == nil || !uploadID.MatchString(d.ID) || !bucketRE.MatchString(u.Bucket) || !regionRE.MatchString(u.Region) || !endpointRE.MatchString(u.Endpoint) || !strings.HasPrefix(u.ObjectKey, "share-staging/") || !strings.HasSuffix(u.ObjectKey, "/"+d.ID) || strings.Contains(u.ObjectKey, "..") {
		return nil, uploadFailed
	}
	cr := u.Credentials
	expiry, e := time.Parse(time.RFC3339, cr.Expiration)
	if e != nil || !expiry.After(time.Now()) || cr.AccessKeyID == "" || cr.AccessKeySecret == "" || cr.SecurityToken == "" {
		return nil, uploadFailed
	}
	t := &UploadTask{TaskID: d.ID, Region: u.Region, Bucket: u.Bucket, ObjectKey: u.ObjectKey, Endpoint: u.Endpoint}
	t.Credentials.AccessKeyID = cr.AccessKeyID
	t.Credentials.AccessKeySecret = cr.AccessKeySecret
	t.Credentials.SecurityToken = cr.SecurityToken
	t.Credentials.Expiration = cr.Expiration
	return t, nil
}
