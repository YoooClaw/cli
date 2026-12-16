package transfercloud

import (
	"context"
	"errors"

	"github.com/YoooClaw/cli/internal/errs"
)

const shareAdminRequired = "YOOOCLAW_SHARE_ADMIN_REQUIRED"

func adminRequired(err error) bool {
	var failure *errs.Error
	return errors.As(err, &failure) && failure.Code == shareAdminRequired
}

type ShareGroup struct {
	Count int         `json:"count"`
	Items []ShareItem `json:"items,omitempty"`
	More  bool        `json:"more,omitempty"`
}

type ShareOverview struct {
	Total    int         `json:"total"`
	Received ShareGroup  `json:"received"`
	Sent     ShareGroup  `json:"sent"`
	Others   *ShareGroup `json:"others,omitempty"`
}

// Overview counts the union of the caller's inbox, outbox and permitted
// organization shares. Received uses delivery time, which can be later than
// creation. Walk personal views first so overlapping rows keep their context.
func (c *ShareClient) Overview(ctx context.Context, f ShareFilter, countOnly bool) (ShareOverview, error) {
	var result ShareOverview
	seen := make(map[string]bool)
	limit, offset := f.Limit, f.Offset
	f.Limit, f.Offset = 0, 0 // Page the output only after deduplication.
	collect := func(scope string, group *ShareGroup) error {
		f.Scope = scope
		return c.walkShares(ctx, f, func(item ShareItem) bool {
			if seen[item.ID] {
				return true
			}
			seen[item.ID] = true
			group.Count++
			if !countOnly && group.Count > offset {
				if limit > 0 && len(group.Items) >= limit {
					group.More = true
				} else {
					group.Items = append(group.Items, item)
				}
			}
			return true
		})
	}
	if err := collect("received", &result.Received); err != nil {
		return ShareOverview{}, err
	}
	if err := collect("sent", &result.Sent); err != nil {
		return ShareOverview{}, err
	}
	var others ShareGroup
	if err := collect("organization", &others); err == nil {
		result.Others = &others
	} else if !adminRequired(err) {
		return ShareOverview{}, err
	}
	result.Total = len(seen)
	return result, nil
}
