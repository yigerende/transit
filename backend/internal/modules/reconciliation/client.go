package reconciliation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
)

type Client struct {
	HTTP          *http.Client
	adminGate     chan struct{}
	lastAdmin     time.Time
	statsInterval time.Duration
}

func NewClient() *Client {
	return &Client{adminGate: make(chan struct{}, 1), statsInterval: 200 * time.Millisecond, HTTP: &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 || req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return errors.New("cross-origin billing redirect rejected")
		}
		return nil
	}}}
}
func (c *Client) get(ctx context.Context, session upstream.Session, path string, admin bool, method string) (map[string]any, error) {
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet {
		return nil, errors.New("billing connectors only permit read queries")
	}
	if admin {
		select {
		case c.adminGate <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		defer func() { c.lastAdmin = time.Now(); <-c.adminGate }()
		if delay := time.Second - time.Since(c.lastAdmin); delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}

	base, err := url.Parse(session.BaseURL)
	if err != nil || base.Host == "" || base.User != nil || (base.Scheme != "http" && base.Scheme != "https") {
		return nil, errors.New("invalid billing endpoint")
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(session.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, errors.New("invalid billing request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", upstream.BrowserUserAgent)
	if admin && session.AdminAPIKey != "" {
		req.Header.Set("x-api-key", session.AdminAPIKey)
	} else if session.AccessToken != "" {
		typ := session.TokenType
		if typ == "" {
			typ = "Bearer"
		}
		req.Header.Set("Authorization", typ+" "+session.AccessToken)
	}
	if session.Platform == upstream.PlatformNewAPI {
		if session.Cookie != "" {
			req.Header.Set("Cookie", session.Cookie)
		}
		if session.UserID != "" {
			req.Header.Set("New-Api-User", session.UserID)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, errBillingQueryTimeout
		}
		return nil, errors.New("账单接口网络连接失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusGatewayTimeout {
		return nil, errBillingQueryTimeout
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("billing endpoint HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || len(body) > 32*1024*1024 {
		return nil, errors.New("billing response too large or unreadable")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		return nil, errors.New("billing endpoint returned invalid JSON")
	}
	if success, ok := value["success"].(bool); ok && !success {
		return nil, billingRejection(value)
	}
	if code, ok := value["code"]; ok && text(code) != "0" && text(code) != "200" && text(code) != "" {
		return nil, billingRejection(value)
	}
	return value, nil
}
func decodePage(value map[string]any, size int) (Page, error) {
	d := value
	if nested, ok := value["data"].(map[string]any); ok {
		d = nested
	}
	var list []any
	found := false
	for _, k := range []string{"items", "list", "records", "data"} {
		if a, ok := d[k].([]any); ok {
			list = a
			found = true
			break
		}
	}
	if !found {
		return Page{}, errors.New("billing page is missing its record list")
	}
	p := Page{Size: size}
	if n := number(d["page_size"]); n > 0 {
		p.Size = int(n)
	}
	if n := number(d["size"]); n > 0 {
		p.Size = int(n)
	}
	if v, ok := d["total"]; ok && decimal(v) != nil {
		p.Total = number(v)
		p.TotalKnown = true
	}
	for _, v := range list {
		m, ok := v.(map[string]any)
		if !ok {
			return Page{}, errors.New("invalid billing record")
		}
		p.Items = append(p.Items, m)
	}
	return p, nil
}
func (c *Client) Accounts(ctx context.Context, session upstream.Session) ([]Account, error) {
	if session.Platform != upstream.PlatformSub2API {
		return nil, errors.New("the client workspace must be Sub2API")
	}
	out := []Account{}
	for page := 1; page <= 1000; page++ {
		raw, err := c.get(ctx, session, "/api/v1/admin/accounts?type=apikey&page_size=100&page="+strconv.Itoa(page), true, "")
		if err != nil {
			return nil, err
		}
		result, err := decodePage(raw, 100)
		if err != nil {
			return nil, err
		}
		for _, m := range result.Items {
			if text(m["type"]) != "apikey" {
				continue
			}
			creds := object(m["credentials"])
			eligible, _ := m["schedulable"].(bool)
			names := []string{}
			if groups, ok := m["groups"].([]any); ok {
				for _, g := range groups {
					if n := text(object(g)["name"]); n != "" {
						names = append(names, n)
					}
				}
			}
			sort.Strings(names)
			rate := text(m["rate_multiplier"])
			if rate == "" {
				rate = "1"
			}
			out = append(out, Account{ID: text(m["id"]), Name: text(m["name"]), Endpoint: text(creds["base_url"]), Key: text(creds["api_key"]), Eligible: eligible, Groups: strings.Join(names, ", "), Multiplier: rate})
		}
		if len(result.Items) < result.Size || (result.TotalKnown && int64(page*result.Size) >= result.Total) {
			return out, nil
		}
	}
	return nil, errors.New("account list exceeded page limit")
}
func (c *Client) Keys(ctx context.Context, session upstream.Session) ([]Key, error) {
	out := []Key{}
	seen := map[string]bool{}
	for page := 1; page <= 100; page++ {
		path := "/api/v1/keys?page_size=100&page=" + strconv.Itoa(page)
		if session.Platform == upstream.PlatformNewAPI {
			path = "/api/token/?page_size=100&p=" + strconv.Itoa(page)
		}
		raw, err := c.get(ctx, session, path, false, "")
		if err != nil {
			return nil, err
		}
		result, err := decodePage(raw, 100)
		if err != nil {
			return nil, err
		}
		for _, m := range result.Items {
			id := text(m["id"])
			if id == "" || seen[id] {
				return nil, errors.New("upstream returned repeated or invalid key identifiers")
			}
			seen[id] = true
			k := Key{ID: id, Name: text(m["name"]), Group: text(m["group_id"]), Secret: text(m["key"])}
			if k.Group == "" {
				k.Group = text(m["group"])
			}
			if k.Secret == "" {
				k.Secret = text(m["token"])
			}

			out = append(out, k)
		}
		if len(result.Items) < result.Size || (result.TotalKnown && int64(page*result.Size) >= result.Total) {
			return out, nil
		}
	}
	return nil, errors.New("upstream key list exceeded page limit")
}
func (c *Client) Usage(ctx context.Context, session upstream.Session, p Progress) (Page, error) {
	values := url.Values{}
	values.Set("page_size", strconv.Itoa(p.Size))
	var path string
	if p.Source.Platform == "newapi" {
		path = "/api/log/self"
		values.Set("p", strconv.Itoa(p.Page))
		values.Set("type", "0")
		values.Set("token_name", p.Source.KeyName)
		values.Set("start_timestamp", strconv.FormatInt(p.Start, 10))
		values.Set("end_timestamp", strconv.FormatInt(p.End, 10))
	} else {
		path = "/api/v1/usage"
		if p.Source.Side == "client" {
			path = "/api/v1/admin/usage"
			values.Set("account_id", p.Source.AccountID)
		} else {
			values.Set("api_key_id", p.Source.KeyID)
		}
		values.Set("page", strconv.Itoa(p.Page))
		values.Set("sort_by", "id")
		values.Set("sort_order", "asc")
		values.Set("timezone", "Asia/Shanghai")
		values.Set("start_date", dayText(p.Day))
		values.Set("end_date", dayText(p.Day))
		values.Set("exact_total", "false")
	}
	data, err := c.get(ctx, session, path+"?"+values.Encode(), p.Source.Side == "client", "")
	if err != nil {
		return Page{}, err
	}
	return decodePage(data, p.Size)
}
func parseRecord(m map[string]any, p Progress, quotaUnit float64) (Record, bool, error) {
	r := Record{ID: text(m["id"]), RequestID: requestID(m["request_id"]), UpstreamRequestID: requestID(m["upstream_request_id"]), AccountID: p.Source.AccountID, SiteID: p.Source.SiteID, KeyID: p.Source.KeyID, Model: text(m["model"]), Tier: text(m["service_tier"]), Input: number(m["input_tokens"]), Output: number(m["output_tokens"]), Cache: number(m["cache_read_tokens"]), BillingType: int(number(m["billing_type"])), EventType: 2}
	if r.Tier == "" || r.Tier == "default" {
		r.Tier = "standard"
	}
	if p.Source.Platform == "newapi" {
		r.EventType = int(number(m["type"]))
		if r.EventType != 2 && r.EventType != 6 {
			return r, false, nil
		}
		if id := text(m["token_id"]); id != "" && id != "0" && id != p.Source.KeyID {
			return r, false, errors.New("upstream token identifier does not match binding")
		}
		if name := text(m["token_name"]); name != "" && name != p.Source.KeyName {
			return r, false, errors.New("upstream ignored token name filter")
		}
		r.At = time.Unix(number(m["created_at"]), 0)
		if p.Start > 0 && (r.At.Unix() < p.Start || r.At.Unix() > p.End) {
			return r, false, errors.New("upstream ignored billing time window")
		}
		r.Model = text(m["model_name"])
		r.Input = number(m["prompt_tokens"])
		r.Output = number(m["completion_tokens"])
		if r.RequestID == "" {
			return r, false, errors.New("upstream hides stable request IDs; bill requires manual reconciliation")
		}
		// New API renumbers user-facing IDs on every page. A stable content identity is required.
		identity := []any{p.Source.KeyID, r.RequestID, r.EventType, text(m["created_at"]), r.Model, text(m["quota"]), r.Input, r.Output}
		b, _ := json.Marshal(identity)
		h := sha256.Sum256(b)
		r.ID = hex.EncodeToString(h[:])
		if quotaUnit <= 0 {
			return r, false, errors.New("upstream quota unit unavailable")
		}
		r.Amount = divide(m["quota"], json.Number(strconv.FormatFloat(quotaUnit, 'f', -1, 64)))
		if r.EventType == 6 && r.Amount != nil {
			v := strings.TrimPrefix(*r.Amount, "-")
			v = "-" + v
			r.Amount = &v
		}
		var other map[string]any
		if raw := text(m["other"]); raw != "" {
			d := json.NewDecoder(strings.NewReader(raw))
			d.UseNumber()
			_ = d.Decode(&other)
		}
		r.Cache = number(other["cache_tokens"])
		if v := text(other["service_tier"]); v != "" {
			r.Tier = v
		} else if v := text(other["reported_service_tier"]); v != "" {
			r.Tier = v
		}
	} else {
		var err error
		r.At, err = time.Parse(time.RFC3339Nano, text(m["created_at"]))
		if err != nil {
			return r, false, errors.New("invalid billing timestamp")
		}
		r.Amount = decimal(m["actual_cost"])
		if p.Source.Side == "client" {
			if text(m["account_id"]) != p.Source.AccountID {
				return r, false, errors.New("client ignored account filter")
			}
			r.CustomerID = text(m["user_id"])
			u := object(m["user"])
			r.CustomerName = text(u["email"])
			if r.CustomerName == "" {
				r.CustomerName = r.CustomerID
			}
			r.GroupID = text(m["group_id"])
			r.GroupName = text(object(m["group"])["name"])
			r.Cost = accountCost(m)
			r.Multiplier = decimal(m["account_rate_multiplier"])
			if r.Multiplier == nil {
				r.Multiplier = decimal(json.Number("1"))
			}
			if r.BillingType != 0 {
				r.Amount = nil
			}
		} else if text(m["api_key_id"]) != p.Source.KeyID {
			return r, false, errors.New("upstream ignored API key filter")
		}
	}
	if r.ID == "" || r.At.IsZero() || dayText(r.At) != dayText(p.Day) {
		return r, false, errors.New("billing record outside requested scope")
	}
	if r.Amount == nil && r.BillingType == 0 {
		return r, false, errors.New("billing amount missing")
	}
	return r, true, nil
}
