package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/YoooClaw/cli/internal/config"
	"github.com/YoooClaw/cli/internal/data"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/shareintent"
	"github.com/YoooClaw/cli/internal/transfercloud"
)

// data.share accepts only a record ID and an explicit App selection. Never
// decode a remote request into LocalShare (paths, owner, retry flags, etc.).
func parseRecordShare(r *http.Request) (LocalShare, bool) {
	var fields map[string]json.RawMessage
	if parseDataBody(r, &fields, 64<<10) != nil {
		return LocalShare{}, false
	}
	var in LocalShare
	if json.Unmarshal(fields["requestId"], &in.RequestID) != nil || !shareUUID.MatchString(in.RequestID) ||
		json.Unmarshal(fields["dataId"], &in.DataID) != nil || strings.TrimSpace(in.DataID) == "" ||
		json.Unmarshal(fields["shareScope"], &in.Targets.Scope) != nil {
		return LocalShare{}, false
	}
	switch in.Targets.Scope {
	case "organization":
		if len(fields) != 3 {
			return LocalShare{}, false
		}
	case "members":
		if len(fields) != 4 || json.Unmarshal(fields["shareTo"], &in.Targets.To) != nil || len(in.Targets.To) < 1 || len(in.Targets.To) > 100 {
			return LocalShare{}, false
		}
		for _, id := range in.Targets.To {
			if !strings.HasPrefix(id, "mem_") || len(id) == len("mem_") || strings.IndexFunc(id, unicode.IsSpace) >= 0 {
				return LocalShare{}, false
			}
		}
		slices.Sort(in.Targets.To)
		in.Targets.To = slices.Compact(in.Targets.To)
	default:
		return LocalShare{}, false
	}
	in.Gateway = true
	return in, true
}

func (s *server) handleDataShare(w http.ResponseWriter, r *http.Request, a authResult, store *data.Store) {
	in, ok := parseRecordShare(r)
	if !ok {
		gatewayErr(w, "INVALID_PARAMS", "Invalid record share request")
		return
	}
	key := s.shareKey(a)
	if key == "" || a.clientLabel == "" {
		gatewayErr(w, "AUTH_REQUIRED", "Configure your organization credentials first")
		return
	}
	host := config.ResolveCloudHost(s.cfg)
	in.Owner = shareintent.Owner(a.clientLabel, key, host)
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	s.shareDataFile(ctx, w, transfercloud.NewShareClient(key, host), store, a.clientLabel, in)
}

func recordShareError(w http.ResponseWriter, err error, code, message string) {
	var e *errs.Error
	if errors.As(err, &e) {
		switch e.Code {
		case "YOOOCLAW_DATA_RECORD_CONFLICT":
			code, message = "RECORD_CONFLICT", "The selected record changed. Select it again"
		}
	}
	gatewayErr(w, code, message)
}
