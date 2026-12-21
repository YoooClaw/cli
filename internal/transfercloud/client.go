// Package transfercloud implements the migration task API. Credentials and signed
// URLs stay in memory; only task IDs are returned to agents or persisted in plans.
package transfercloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/envhost"
	"github.com/YoooClaw/cli/internal/errs"
)

const (
	apiPath = "/api/device/file/plugin"
	// maxHTTPErrorBody 是失败响应正文的读取上限，够覆盖服务端错误码与
	// Retry-After 提示即可，避免把大响应整个读进内存。
	maxHTTPErrorBody = 1024
	// maxHTTPErrorRunes 限制写入日志的正文摘要长度，防止污染日志行。
	maxHTTPErrorRunes = 300
)

var taskRE = regexp.MustCompile(`^[a-f0-9]{32}$`)
var bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
var regionRE = regexp.MustCompile(`^(?:oss-)?[a-z0-9-]+$`)
var endpointRE = regexp.MustCompile(`^https://oss-[a-z0-9-]+\.aliyuncs\.com/?$`)
var objectKeyRE = regexp.MustCompile(`^users/data-transfer/[0-9]{8}/([a-f0-9]{32})\.tar\.gz$`)
var codeRE = regexp.MustCompile(`^[0-9]{3,6}$`)
var ossHostRE = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9-]*\.)?oss-[a-z0-9-]+\.aliyuncs\.com$`)

func ValidTaskID(id string) bool         { return taskRE.MatchString(id) }
func failure(code, message string) error { return errs.New("YOOOCLAW_TRANSFER_"+code, message) }

// HTTPStatusError preserves a non-2xx status while keeping the structured
// error code/message for existing consumers.
type HTTPStatusError struct {
	StatusCode int
	Err        *errs.Error
	// Detail 是只进本地日志的失败上下文（有限长度的响应体摘要）。它刻意不
	// 进入 Error()：该错误会返回客户端并写入导出记录，而服务端可能在响应
	// 里回显凭据或签名地址。
	Detail string
}

func (e *HTTPStatusError) Error() string { return e.Err.Error() }
func (e *HTTPStatusError) Unwrap() error { return e.Err }

// Diagnostic returns local-only failure detail for daemon logs.
func (e *HTTPStatusError) Diagnostic() string { return e.Detail }

// IsTaskGone reports the file-service taskId lookup semantics: 404 means the
// record does not exist, 409 means it is unfinished or deleted. C-005 uses
// both for an object that can no longer be signed.
func IsTaskGone(err error) bool {
	var statusErr *HTTPStatusError
	return errors.As(err, &statusErr) &&
		(statusErr.StatusCode == http.StatusNotFound || statusErr.StatusCode == http.StatusConflict)
}

// Number accepts the decimal strings used by the server's Java Long serializer.
type Number int64

func (n *Number) UnmarshalJSON(b []byte) error {
	s := string(b)
	if len(s) > 0 && s[0] == '"' {
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return fmt.Errorf("invalid nonnegative integer")
	}
	*n = Number(v)
	return nil
}

type UploadTask struct {
	FileType    string `json:"fileType"`
	FileName    string `json:"fileName"`
	TaskID      string `json:"taskId"`
	ObjectKey   string `json:"objectKey"`
	Bucket      string `json:"bucket"`
	Endpoint    string `json:"endpoint"`
	Region      string `json:"region"`
	Credentials struct {
		AccessKeyID     string `json:"accessKeyId"`
		AccessKeySecret string `json:"accessKeySecret"`
		SecurityToken   string `json:"securityToken"`
		Expiration      string `json:"expiration"`
	} `json:"credentials"`
}
type Receipt struct {
	ObjectKey string `json:"objectKey"`
	TaskID    string `json:"taskId"`
	FileSize  Number `json:"fileSize"`
	Status    string `json:"status"`
}
type Client struct {
	apiKey, baseURL string
	http            *http.Client
}

func New(apiKey, host string) *Client {
	host = envhost.Normalize(host)
	if host == "" {
		host = envhost.Host()
	}
	return &Client{apiKey: strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(apiKey), "Bearer ")), baseURL: "https://" + host + apiPath, http: secureHTTPClient()}
}
func secureHTTPClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (c *Client) CheckAuth() error {
	if c.apiKey == "" {
		return failure("API_KEY_REQUIRED", "Configure the CLI API key first")
	}
	return nil
}
func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	if err := c.CheckAuth(); err != nil {
		return err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return failure("CLOUD_REQUEST_INVALID", "Invalid migration request")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return failure("CLOUD_REQUEST_INVALID", "Invalid migration service address")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key-Id", c.apiKey)
	// Scope belongs to the API key; no scope header is sent.
	resp, err := c.http.Do(req)
	if err != nil {
		return failure("CLOUD_REQUEST_FAILED", "Migration service request failed. Check connectivity and retry")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message, detail := httpFailure(req, resp, c.apiKey)
		return &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Err:        errs.New("YOOOCLAW_TRANSFER_CLOUD_HTTP_ERROR", message),
			Detail:     detail,
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return failure("CLOUD_RESPONSE_INVALID", "Invalid migration service response")
	}
	var envelope struct {
		Code json.RawMessage `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(data, &envelope) != nil {
		return failure("CLOUD_RESPONSE_INVALID", "Invalid migration service response")
	}
	var code string
	if json.Unmarshal(envelope.Code, &code) != nil {
		code = string(envelope.Code)
	}
	if code != "000000" {
		if !codeRE.MatchString(code) {
			code = "unknown"
		}
		return failure("CLOUD_API_ERROR", "Migration request failed with code "+code)
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" || json.Unmarshal(envelope.Data, out) != nil {
		return failure("CLOUD_RESPONSE_INVALID", "Invalid migration service data")
	}
	return nil
}

// httpFailure 汇总服务端排查所需的上下文。message 会进入客户端错误与导出
// 记录，因此只放方法、主机、路径和 Retry-After；响应体可能回显凭据，只放进
// detail 供本地日志使用。
func httpFailure(req *http.Request, resp *http.Response, apiKey string) (message, detail string) {
	message = fmt.Sprintf("Migration service returned HTTP %d", resp.StatusCode)
	if req != nil && req.URL != nil {
		message += ": " + req.Method + " " + req.URL.Host + req.URL.Path
	}
	if retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After")); retryAfter != "" {
		message += ", Retry-After=" + retryAfter
	}
	if resp.Body == nil {
		return message, ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPErrorBody+1))
	if err != nil {
		return message, ""
	}
	if excerpt := errorBodyExcerpt(raw, apiKey); excerpt != "" {
		detail = "body=" + excerpt
	}
	return message, detail
}

func errorBodyExcerpt(raw []byte, apiKey string) string {
	return redactDiagnostic(string(raw), apiKey)
}

func validateOSSURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") || !ossHostRE.MatchString(u.Hostname()) {
		return nil, failure("CLOUD_URL_INVALID", "Invalid OSS address from migration service")
	}
	return u, nil
}
func (c *Client) Create(ctx context.Context, name string) (*UploadTask, error) {
	if !strings.HasSuffix(name, ".tar.gz") || len(name) > 255 || strings.ContainsAny(name, "/\\\r\n") {
		return nil, failure("CLOUD_FILE_INVALID", "Migration package must be a tar.gz file")
	}
	var task UploadTask
	// Creating a task consumes quota: never automatically retry this operation.
	if err := c.call(ctx, http.MethodPost, "/create", map[string]string{"fileType": "DATA_TRANSFER", "fileName": name}, &task); err != nil {
		return nil, err
	}
	if err := validateUploadTask(&task); err != nil {
		return nil, err
	}
	return &task, nil
}

func validateUploadTask(task *UploadTask) error {
	u, err := validateOSSURL(task.Endpoint)
	exp, expErr := time.Parse(time.RFC3339, task.Credentials.Expiration)
	if err != nil || u.RawQuery != "" || (u.Path != "" && u.Path != "/") || !ValidTaskID(task.TaskID) || !validObjectKey(task.TaskID, task.ObjectKey) || !bucketRE.MatchString(task.Bucket) || !regionRE.MatchString(task.Region) || !endpointRE.MatchString(task.Endpoint) || task.Credentials.AccessKeyID == "" || task.Credentials.AccessKeySecret == "" || task.Credentials.SecurityToken == "" || expErr != nil || !exp.After(time.Now()) {
		return failure("CLOUD_RESPONSE_INVALID", "Migration upload credentials invalid or expired")
	}
	return nil
}

// Refresh is internal to the uploader; no command exposes temporary credentials.
func (c *Client) Refresh(ctx context.Context, original *UploadTask) (*UploadTask, error) {
	var next UploadTask
	if err := c.call(ctx, http.MethodPost, "/refresh", map[string]string{"taskId": original.TaskID}, &next); err != nil {
		return nil, err
	}
	if err := validateUploadTask(&next); err != nil {
		return nil, err
	}
	if next.TaskID != original.TaskID || next.ObjectKey != original.ObjectKey || next.Bucket != original.Bucket || next.Endpoint != original.Endpoint || next.Region != original.Region || next.FileType != original.FileType || next.FileName != original.FileName {
		return nil, failure("CLOUD_RESPONSE_INVALID", "Migration upload task mismatch")
	}
	return &next, nil
}

func (c *Client) Complete(ctx context.Context, id, key string) (*Receipt, error) {
	if !ValidTaskID(id) || !validObjectKey(id, key) {
		return nil, failure("INVALID_TASK", "A valid taskId and objectKey are required")
	}
	var receipt Receipt
	if err := c.call(ctx, http.MethodPost, "/complete", map[string]string{"taskId": id, "objectKey": key}, &receipt); err != nil {
		return nil, err
	}
	if receipt.TaskID != id || receipt.ObjectKey != key || receipt.Status != "COMPLETED" || receipt.FileSize <= 0 {
		return nil, failure("CLOUD_RESPONSE_INVALID", "Invalid migration upload confirmation")
	}
	return &receipt, nil
}

type downloadLink struct {
	TaskID    string `json:"taskId"`
	SignedURL string `json:"signedUrl"`
	ExpiresAt Number `json:"expiresAt"`
}

func (c *Client) downloadLink(ctx context.Context, id string) (downloadLink, error) {
	var result downloadLink
	if !ValidTaskID(id) {
		return result, failure("INVALID_TASK", "Invalid migration taskId")
	}
	if err := c.call(ctx, http.MethodPost, "/download-url", map[string]string{"taskId": id}, &result); err != nil {
		return result, err
	}
	if result.TaskID != id {
		return result, failure("CLOUD_RESPONSE_INVALID", "Migration task mismatch")
	}
	if _, err := validateOSSURL(result.SignedURL); err != nil {
		return result, err
	}
	if int64(result.ExpiresAt) <= time.Now().UnixMilli() {
		return result, failure("CLOUD_RESPONSE_INVALID", "Migration download URL expiration missing or expired")
	}
	return result, nil
}
func validObjectKey(id, key string) bool {
	match := objectKeyRE.FindStringSubmatch(key)
	return len(match) == 2 && match[1] == id
}

// DownloadLink is a signed OSS URL together with its expiry.
type DownloadLink struct {
	URL       string
	ExpiresAt time.Time
}

// RecordingDownloadURL refreshes a recording task without imposing migration ID syntax.
func (c *Client) RecordingDownloadURL(ctx context.Context, id string) (string, error) {
	link, err := c.RecordingDownloadLink(ctx, id)
	if err != nil {
		return "", err
	}
	return link.URL, nil
}

// RecordingDownloadLink returns the signed URL and expiry for a recording task.
func (c *Client) RecordingDownloadLink(ctx context.Context, id string) (DownloadLink, error) {
	return c.FileDownloadLink(ctx, id)
}

// FileDownloadURL reuses the existing file-service task lookup for uploaded objects.
// The service authorizes the task against this client's API key.
func (c *Client) FileDownloadURL(ctx context.Context, id string) (string, error) {
	link, err := c.FileDownloadLink(ctx, id)
	if err != nil {
		return "", err
	}
	return link.URL, nil
}

// FileDownloadLink returns the signed URL and expiry so callers can renew
// before a long download starts failing range requests.
func (c *Client) FileDownloadLink(ctx context.Context, id string) (DownloadLink, error) {
	if strings.TrimSpace(id) == "" || len(id) > 256 {
		return DownloadLink{}, failure("INVALID_TASK", "Invalid recording taskId")
	}
	var result struct {
		TaskID    string `json:"taskId"`
		SignedURL string `json:"signedUrl"`
		ExpiresAt Number `json:"expiresAt"`
	}
	if err := c.call(ctx, http.MethodPost, "/download-url", map[string]string{"taskId": id}, &result); err != nil {
		return DownloadLink{}, err
	}
	if result.TaskID != id || int64(result.ExpiresAt) <= time.Now().UnixMilli() {
		return DownloadLink{}, failure("CLOUD_RESPONSE_INVALID", "Recording signing task mismatched or expired")
	}
	u, err := validateOSSURL(result.SignedURL)
	if err != nil {
		return DownloadLink{}, err
	}
	if u.Port() != "" || !strings.Contains(u.Hostname(), ".oss-") {
		return DownloadLink{}, failure("CLOUD_URL_INVALID", "Invalid recording OSS address")
	}
	return DownloadLink{URL: result.SignedURL, ExpiresAt: time.UnixMilli(int64(result.ExpiresAt))}, nil
}
