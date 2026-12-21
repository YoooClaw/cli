// Package knowledge 查询当前账号所在组织的知识库（Pixiu agent API，只读）。
package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/errs"
)

const (
	// The server gives one question up to 120 seconds.
	queryTimeout = 150 * time.Second
	listTimeout  = 25 * time.Second

	maxQuestionRunes = 500

	codeBusy        = "YOOOCLAW_KNOWLEDGE_BUSY"
	codeForbidden   = "YOOOCLAW_KNOWLEDGE_FORBIDDEN"
	codeUnavailable = "YOOOCLAW_KNOWLEDGE_UNAVAILABLE"
	codeUnsupported = "YOOOCLAW_KNOWLEDGE_UNSUPPORTED"
	codeBadResponse = "YOOOCLAW_KNOWLEDGE_INVALID_RESPONSE"
)

// Client 的组织由服务端按 API Key 判定，请求中没有组织参数。
type Client struct {
	Host      string
	APIKey    string
	Transport http.RoundTripper // nil 用默认
}

// Citation 是已由服务端核对过原文的出处。
type Citation struct {
	File   string `json:"file"`
	Quote  string `json:"quote,omitempty"`
	Source string `json:"source,omitempty"`
	AsOf   string `json:"as_of,omitempty"`
}

type Answer struct {
	Found      bool       `json:"found"`
	Answer     string     `json:"answer"`
	Confidence string     `json:"confidence"`
	Needed     string     `json:"needed,omitempty"`
	Citations  []Citation `json:"citations"`
}

type Document struct {
	Filename  string `json:"filename"`
	UpdatedAt string `json:"updated_at"`
}

// Query 提一个问题。每次提问相互独立，服务端不保留上文。
func (c Client) Query(ctx context.Context, question string) (Answer, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return Answer{}, errs.New(errs.CodeInvalidArgument, "Enter a question")
	}
	if utf8.RuneCountInString(question) > maxQuestionRunes {
		return Answer{}, errs.Newf(errs.CodeInvalidArgument, "Limit the question to %d characters or split it into smaller questions", maxQuestionRunes)
	}
	body, err := json.Marshal(map[string]string{"question": question})
	if err != nil {
		return Answer{}, errs.New(errs.CodeInvalidArgument, err.Error())
	}
	var out struct {
		Found *bool `json:"found"`
		Answer
	}
	if err := c.call(ctx, http.MethodPost, "query", body, queryTimeout, &out); err != nil {
		return Answer{}, err
	}
	if out.Found == nil || out.Answer.Answer == "" || *out.Found && len(out.Citations) == 0 {
		return Answer{}, badResponse()
	}
	out.Answer.Found = *out.Found
	if out.Citations == nil {
		out.Citations = []Citation{}
	}
	return out.Answer, nil
}

// Documents 列出已归档的文档，最新上传的在前。
func (c Client) Documents(ctx context.Context) ([]Document, error) {
	var out struct {
		Documents []Document `json:"documents"`
	}
	if err := c.call(ctx, http.MethodGet, "documents", nil, listTimeout, &out); err != nil {
		return nil, err
	}
	if out.Documents == nil {
		return nil, badResponse()
	}
	return out.Documents, nil
}

func badResponse() error {
	return errs.New(codeBadResponse, "The knowledge service returned an incomplete response. Check the service version")
}

func (c Client) call(ctx context.Context, method, path string, body []byte, timeout time.Duration, out any) error {
	key := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(c.APIKey), "Bearer "))
	if key == "" {
		return errs.New(errs.CodeCredentialMissing, "Configure your organization credentials first").
			WithHint("Run yoooclaw auth set-api-key - to configure the default API key")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "https://"+c.Host+"/pixiu/agent/v1/knowledge/"+path, bytes.NewReader(body))
	if err != nil {
		return errs.New(errs.CodeConfigInvalid, "Invalid knowledge service address. Check yoooclaw env show")
	}
	req.Header.Set("X-Api-Key-Id", key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// A redirect would carry the key to another host.
	client := http.Client{Transport: c.Transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		return requestFailure(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return statusFailure(res, key)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return requestFailure(err)
	}
	if json.Unmarshal(raw, out) != nil {
		return badResponse()
	}
	return nil
}

func requestFailure(err error) error {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		return errs.New(codeUnavailable, "The knowledge query timed out. Narrow your question and retry")
	}
	return errs.New(errs.CodeNetworkError, "Could not connect to the knowledge service. Check your network and retry")
}

// statusFailure 保留服务端给出的原因：未配置模型、繁忙、未加入组织等都由它说明。
func statusFailure(res *http.Response, key string) error {
	var body struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&body)
	reason := strings.ReplaceAll(strings.TrimSpace(body.Error), key, "[redacted]")
	fail := func(code, fallback string) error {
		if reason == "" {
			reason = fallback
		}
		return errs.New(code, reason, map[string]any{"http_status": res.StatusCode})
	}
	switch res.StatusCode {
	case http.StatusBadRequest:
		return fail(errs.CodeInvalidArgument, "Invalid question format")
	case http.StatusUnauthorized:
		reason = ""
		return fail(errs.CodeUnauthorized, "Your organization session expired. Sign in again")
	case http.StatusForbidden:
		return fail(codeForbidden, "Your account cannot query this knowledge base. Check your membership")
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		reason = ""
		return fail(codeUnsupported, "This service version does not support knowledge queries")
	case http.StatusTooManyRequests:
		return fail(codeBusy, "The knowledge service is busy. Try again later")
	case http.StatusServiceUnavailable:
		return fail(codeUnavailable, "The knowledge service is temporarily unavailable. Try again later")
	case http.StatusGatewayTimeout:
		reason = ""
		return fail(codeUnavailable, "The knowledge query timed out. Narrow your question and retry")
	}
	reason = ""
	return fail(errs.CodeNetworkError, "Knowledge service error. Try again later")
}
