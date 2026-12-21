package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/YoooClaw/cli/internal/errs"
)

type HotwordClient struct {
	Host   string
	APIKey string
}

type Hotword struct {
	Text string `json:"text"`
}

type HotwordPage struct {
	Items      []Hotword `json:"items"`
	NextCursor *int64    `json:"next_cursor,omitempty"`
}

func (c HotwordClient) List(ctx context.Context, limit int, cursor int64) (HotwordPage, error) {
	query := url.Values{"limit": {strconv.Itoa(limit)}}
	if cursor > 0 {
		query.Set("cursor", strconv.FormatInt(cursor, 10))
	}
	resp, err := c.request(ctx, http.MethodGet, "?"+query.Encode(), nil, http.StatusOK)
	if err != nil {
		return HotwordPage{}, err
	}
	defer resp.Body.Close()
	var page HotwordPage
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&page); err != nil {
		return HotwordPage{}, errs.Newf(errs.CodeNetworkError, "Cannot decode hotword list JSON (%v)", err)
	}
	if page.Items == nil {
		return HotwordPage{}, errs.New(errs.CodeNetworkError, "Invalid hotword list response: expected an items array")
	}
	return page, nil
}

// Mutate sends one word. Janus acknowledges both changes and idempotent no-ops with 204.
func (c HotwordClient) Mutate(ctx context.Context, action, text string) *errs.Error {
	body, err := json.Marshal(struct {
		Action string `json:"action"`
		Text   string `json:"text"`
	}{action, text})
	if err != nil {
		return errs.New(errs.CodeInvalidArgument, err.Error())
	}
	resp, requestErr := c.request(ctx, http.MethodPost, "", bytes.NewReader(body), http.StatusNoContent)
	if requestErr != nil {
		switch requestErr.Code {
		case errs.CodeAlreadyExists:
			requestErr.WithHint("Check the spelling and surrounding spaces with yoooclaw voice hotwords list before resolving the conflict.")
		case errs.CodeInvalidArgument:
			requestErr.WithHint("Check the term and dictionary capacity against the service error before retrying this term.")
		case errs.CodeCredentialMissing:
			requestErr.WithHint("Set the default key for the current test or production environment with yoooclaw auth set-api-key - and retry.")
		case errs.CodeConfigInvalid:
			requestErr.WithHint("Check the service address with yoooclaw env show, correct the configuration and retry.")
		case errs.CodeNetworkError:
			switch requestErr.Details["http_status"] {
			case http.StatusBadRequest:
				requestErr.WithHint("Check the request parameters against the service error and retry.")
			case http.StatusNotFound:
				requestErr.WithHint("Check the service address with yoooclaw env show and verify the hotword endpoint is configured.")
			case http.StatusTooManyRequests:
				requestErr.WithHint("The service is rate limiting hotword requests. Retry later.")
			default:
				requestErr.WithHint("After recovery, check whether the term took effect with yoooclaw voice hotwords list before retrying.")
			}
		}
		return requestErr
	}
	resp.Body.Close()
	return nil
}

func (c HotwordClient) request(ctx context.Context, method, query string, body io.Reader, want int) (*http.Response, *errs.Error) {
	key := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(c.APIKey), "Bearer "))
	if key == "" {
		return nil, errs.New(errs.CodeCredentialMissing, "Configure the default API key with yoooclaw auth set-api-key -")
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+c.Host+"/unauth/janus/asr/v1/words"+query, body)
	if err != nil {
		return nil, errs.New(errs.CodeConfigInvalid, "Invalid hotword service address. Check yoooclaw env show")
	}
	req.Header.Set("X-Api-Key-Id", key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errs.New(errs.CodeNetworkError, "No response from hotword service. Check connectivity and verify writes using list")
	}
	if resp.StatusCode == want {
		return resp, nil
	}
	defer resp.Body.Close()
	code := errs.CodeNetworkError
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		code = errs.CodeUnauthorized
	case http.StatusConflict:
		code = errs.CodeAlreadyExists
	case http.StatusUnprocessableEntity:
		code = errs.CodeInvalidArgument
	}
	var envelope struct {
		Detail string `json:"detail"`
	}
	message := fmt.Sprintf("Hotword service returned HTTP %d", resp.StatusCode)
	if json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&envelope) == nil && envelope.Detail != "" {
		message += ": " + strings.ReplaceAll(envelope.Detail, key, "[redacted]")
	}
	failure := errs.New(code, message, map[string]any{"http_status": resp.StatusCode})
	if code == errs.CodeUnauthorized {
		failure.WithHint("Check the environment with yoooclaw env show and the default key with yoooclaw auth status")
	}
	return nil, failure
}
