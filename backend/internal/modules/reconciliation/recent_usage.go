package reconciliation

import (
	"context"
	"net/url"
	"strconv"
	"time"
	"transithub/backend/internal/modules/upstream"
)

// RecentUsage is a bounded administrator read shared with the monitor TPS card.
// It uses the same serial rate limiter as billing synchronization.
func (c *Client) RecentUsage(ctx context.Context, session upstream.Session, group, model string, count int) ([]map[string]any, error) {
	values := url.Values{"group_id": {group}, "model": {model}, "page": {"1"}, "page_size": {strconv.Itoa(count)}, "sort_by": {"created_at"}, "sort_order": {"desc"}, "exact_total": {"false"}, "timezone": {"Asia/Shanghai"}, "start_date": {dayText(time.Now().AddDate(0, 0, -6))}, "end_date": {dayText(time.Now())}}
	data, err := c.get(ctx, session, "/api/v1/admin/usage?"+values.Encode(), true, "")
	if err != nil {
		return nil, err
	}
	page, err := decodePage(data, count)
	if err != nil {
		return nil, err
	}
	filtered := make([]map[string]any, 0, len(page.Items))
	for _, row := range page.Items {
		effective := text(row["requested_model"])
		if effective == "" {
			effective = text(row["model"])
		}
		if text(row["group_id"]) != group || effective != model {
			continue
		}
		filtered = append(filtered, row)
	}
	return filtered, nil
}
