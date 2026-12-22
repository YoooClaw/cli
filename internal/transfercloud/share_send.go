package transfercloud

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/YoooClaw/cli/internal/errs"
)

type ShareMember struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ShareCandidates struct {
	Organization string        `json:"organization"`
	Members      []ShareMember `json:"members"`
	More         bool          `json:"more,omitempty"`
}

func (c *ShareClient) ShareTargets(ctx context.Context, query string, page int) (ShareCandidates, error) {
	query = strings.TrimSpace(query)
	if page < 1 || !utf8.ValidString(query) || utf8.RuneCountInString(query) > 100 {
		return ShareCandidates{}, errs.New(errs.CodeInvalidArgument, "Use a positive page and a name of at most 100 characters")
	}
	q := url.Values{"q": {query}, "page": {strconv.Itoa(page)}, "page_size": {"20"}}
	var r struct {
		Organization string        `json:"org_name"`
		Members      []ShareMember `json:"members"`
		Page         int           `json:"page"`
		More         *bool         `json:"has_more"`
	}
	if err := c.read(ctx, "/share-targets?"+q.Encode(), &r); err != nil {
		return ShareCandidates{}, err
	}
	if r.Page != page || r.Members == nil || r.More == nil || r.Organization == "" || (*r.More && len(r.Members) == 0) {
		return ShareCandidates{}, badShareResponse()
	}
	for _, m := range r.Members {
		if m.ID == "" || m.Name == "" {
			return ShareCandidates{}, badShareResponse()
		}
	}
	return ShareCandidates{Organization: r.Organization, Members: r.Members, More: *r.More}, nil
}

type ReshareReceipt struct {
	TextReceipt
	Added *int `json:"added_count"`
}

func (c *ShareClient) Reshare(ctx context.Context, rid, id string, to Targets) (ReshareReceipt, error) {
	var out ReshareReceipt
	if !uploadID.MatchString(id) {
		return out, errs.New(errs.CodeInvalidArgument, "Use an asset ID from the received shares")
	}
	body := struct {
		Targets
		RequestID string `json:"request_id"`
	}{to, rid}
	err := c.post(ctx, "/assets/"+id+"/reshare", body, &out)
	if err == nil && (out.RequestID != rid || !uploadID.MatchString(out.ID) || out.ID == id || out.Created == "" || out.Added == nil || *out.Added < 0) {
		return ReshareReceipt{}, unknown
	}
	return out, err
}
