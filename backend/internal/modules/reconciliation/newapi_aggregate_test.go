package reconciliation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
)

func hourlyFixture(t *testing.T, h http.HandlerFunc) (*Client, upstream.Session) {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	c := NewClient()
	c.statsInterval = 0
	return c, upstream.Session{Platform: upstream.PlatformNewAPI, BaseURL: server.URL, QuotaPerUnit: 500000}
}
func requestWindow(r *http.Request) (int64, int64) {
	a, _ := strconv.ParseInt(r.URL.Query().Get("start_timestamp"), 10, 64)
	b, _ := strconv.ParseInt(r.URL.Query().Get("end_timestamp"), 10, 64)
	return a, b
}
func TestHourlyAggregatesCoverExactDaysAndDivideOnlyOnce(t *testing.T) {
	first := dayStart(time.Now()).AddDate(0, 0, -2)
	next := first.Unix()
	calls := 0
	var active atomic.Int32
	c, s := hourlyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/log/self/stat" || r.URL.Query().Get("token_name") != "scoped-key" || r.URL.Query().Get("type") != "2" {
			t.Error("query scope changed")
		}
		if active.Add(1) != 1 {
			t.Error("parallel source calls")
		}
		defer active.Add(-1)
		a, b := requestWindow(r)
		if a != next || b-a != 3599 {
			t.Errorf("gap or overlap: %d %d expected %d", a, b, next)
		}
		next = b + 1
		calls++
		w.Write([]byte(`{"data":{"quota":1}}`))
	})
	s.QuotaPerUnit = 3
	progress := 0
	out, err := c.newAPIAggregate(context.Background(), s, "scoped-key", dayText(first), dayText(first.AddDate(0, 0, 1)), time.Second, func(done, total int) error {
		if total != 48 || done != progress+1 {
			t.Error("bad progress")
		}
		progress = done
		return nil
	})
	if err != nil || calls != 48 || next != first.AddDate(0, 0, 2).Unix() || out.Amount == nil || *out.Amount != "16.000000000000" || out.Segments != 48 || progress != 48 {
		t.Fatal(out, err, calls, next)
	}
}
func TestHourlyTimeoutSubdividesWithoutDoubleCounting(t *testing.T) {
	first := dayStart(time.Now()).AddDate(0, 0, -1)
	next := first.Unix()
	calls, leaves := 0, 0
	c, s := hourlyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		a, b := requestWindow(r)
		calls++
		if a < first.Unix()+3600 && b-a+1 > 300 {
			w.Write([]byte(`{"success":false,"message":"查询超时，请缩小时间范围后重试"}`))
			return
		}
		if a != next {
			t.Error("overlap or omission", a, next)
		}
		next = b + 1
		leaves++
		fmt.Fprintf(w, `{"data":{"quota":%d}}`, b-a+1)
	})
	out, err := c.newAPIAggregate(context.Background(), s, "key", dayText(first), dayText(first), time.Second, nil)
	if err != nil || out.Amount == nil || *out.Amount != "0.172800000000" || out.Segments != 35 || leaves != 35 || calls != 42 || next != first.AddDate(0, 0, 1).Unix() {
		t.Fatal(out, err, calls, leaves)
	}
}
func TestHourlyFailureNeverReturnsPartialMoney(t *testing.T) {
	for _, mode := range []string{"timeout", "auth", "rate_limit", "missing", "generic"} {
		t.Run(mode, func(t *testing.T) {
			first := dayStart(time.Now()).AddDate(0, 0, -1)
			calls, progress := 0, 0
			c, s := hourlyFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				a, _ := requestWindow(r)
				if a == first.Unix() {
					w.Write([]byte(`{"data":{"quota":10}}`))
					return
				}
				switch mode {
				case "timeout":
					w.Write([]byte(`{"success":false,"message":"query timed out"}`))
				case "auth":
					w.WriteHeader(401)
				case "rate_limit":
					w.WriteHeader(429)
				case "missing":
					w.Write([]byte(`{"data":{"rpm":10}}`))
				default:
					w.Write([]byte(`{"success":false,"message":"internal sk-do-not-display"}`))
				}
			})
			out, err := c.newAPIAggregate(context.Background(), s, "key", dayText(first), dayText(first), time.Second, func(done, total int) error { progress = done; return nil })
			if err == nil || out.Amount != nil || progress != 1 || strings.Contains(err.Error(), "sk-do-not-display") {
				t.Fatal("partial result leaked", out, err)
			}
			if mode == "timeout" {
				if !errors.Is(err, errBillingQueryTimeout) || calls != 5 {
					t.Fatal("timeout recursion", calls, err)
				}
			} else if calls != 2 {
				t.Fatal("non-timeout retried", calls)
			}
		})
	}
}
func TestHourlyPerRequestTimeoutAndCancellation(t *testing.T) {
	first := dayStart(time.Now()).AddDate(0, 0, -1)
	var calls atomic.Int32
	c, s := hourlyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(3 * time.Millisecond)
		w.Write([]byte(`{"data":{"quota":0}}`))
	})
	out, err := c.newAPIAggregate(context.Background(), s, "key", dayText(first), dayText(first), 50*time.Millisecond, nil)
	if err != nil || out.Amount == nil || *out.Amount != "0.000000000000" || calls.Load() != 24 {
		t.Fatal("timeout applied to whole day", out, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	before := calls.Load()
	cancel()
	out, err = c.newAPIAggregate(ctx, s, "key", dayText(first), dayText(first), time.Second, nil)
	if !errors.Is(err, context.Canceled) || out.Amount != nil || calls.Load() != before {
		t.Fatal("cancelled request continued", out, err)
	}
}
func TestHourlyTodayCutoffAndBounds(t *testing.T) {
	now := time.Now().In(shanghai)
	today := dayText(now)
	a, b, err := newAPIRange(today, today, now)
	if err != nil || a != dayStart(now).Unix() || b != now.Unix() || newAPIHourCount(today, today, now) != now.Hour()+1 {
		t.Fatal(a, b, err)
	}
	if _, _, err = newAPIRange("2026-01-01", "2026-03-01", now); err == nil {
		t.Fatal("unbounded dates")
	}
	if _, _, err = newAPIRange("2026-02-30", "2026-02-30", now); err == nil {
		t.Fatal("invalid dates")
	}
	for _, m := range []string{"查询超时，请缩小时间范围后重试", "context deadline exceeded", "statement timeout"} {
		if !errors.Is(billingRejection(map[string]any{"message": m}), errBillingQueryTimeout) {
			t.Fatal(m)
		}
	}
}
func TestPostgresHourlyWorkerPersistsOnlyCompleteTotal(t *testing.T) {
	r := integrationRepo(t)
	ctx := context.Background()
	first := dayStart(time.Now()).AddDate(0, 0, -1)
	statCalls := 0
	c, session := hourlyFixture(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/api/v1/admin/accounts":
			w.Write([]byte(`{"data":{"items":[{"id":7,"type":"apikey","name":"A","schedulable":true,"credentials":{"base_url":"http://fixture"}}],"page_size":100,"total":1}}`))
		case "/api/v1/admin/usage/stats":
			w.Write([]byte(`{"data":{"total_actual_cost":3,"total_requests":24}}`))
		case "/api/token/":
			w.Write([]byte(`{"data":{"items":[{"id":9,"name":"hourly-key"}],"page_size":100,"total":1}}`))
		case "/api/log/self/stat":
			statCalls++
			a, b := requestWindow(req)
			if a != first.Unix()+int64(statCalls-1)*3600 || b-a != 3599 {
				t.Error("hour window")
			}
			var raw []byte
			r.DB.QueryRow(ctx, `SELECT result FROM reconciliation_summary_queries WHERE status='running' LIMIT 1`).Scan(&raw)
			var current SummaryResult
			json.Unmarshal(raw, &current)
			if len(current.Rows) != 1 || current.Rows[0].Upstream != nil || current.Totals.Cost != nil {
				t.Error("partial total published")
			}
			fmt.Fprint(w, `{"data":{"quota":10000}}`)
		default:
			t.Error("unexpected source path", req.URL.Path)
			w.WriteHeader(404)
		}
	})
	client := session
	client.Platform = upstream.PlatformSub2API
	site := &upstream.Site{ID: "site", Name: "Provider", UserID: "u1", AdminAccountID: "w1", Platform: upstream.PlatformNewAPI, Session: &session}
	svc := NewService(r, fixtureSessions{client}, fixtureSites{site}, fixtureWorkspaces{})
	svc.Client = c
	if err := r.SaveInventory(ctx, "w1", []Account{{ID: "7", Name: "A", Eligible: true, Endpoint: "http://fixture", Multiplier: "1"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Bind(ctx, "w1", Binding{AccountID: "7", SiteID: "site"}, Key{ID: "9", Name: "hourly-key"}); err != nil {
		t.Fatal(err)
	}
	id, err := r.SubmitSummary(ctx, "u1", "w1", SummaryRequest{Start: dayText(first), End: dayText(first)})
	if err != nil {
		t.Fatal(err)
	}
	svc.tickSummaries(ctx)
	saved, err := r.Summary(ctx, "u1", "w1", id)
	if err != nil || saved.Status != "success" || saved.Result.Rows[0].Upstream.Segments != 24 || *saved.Result.Totals.Cost != "0.480000000000" || *saved.Result.Totals.Profit != "2.520000000000" || !strings.Contains(saved.Result.Rows[0].Note, "24 / 24") {
		t.Fatal(saved, err)
	}
	var records int
	r.DB.QueryRow(ctx, `SELECT count(*) FROM reconciliation_records`).Scan(&records)
	if records != 0 {
		t.Fatal("logs copied")
	}
}

func TestHourlyLocalRequestDeadlineAlsoSplits(t *testing.T) {
	first := dayStart(time.Now()).AddDate(0, 0, -1)
	calls := 0
	c, session := hourlyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		a, b := requestWindow(r)
		calls++
		if a == first.Unix() && b-a+1 > 1800 {
			<-r.Context().Done()
			return
		}
		fmt.Fprintf(w, `{"data":{"quota":%d}}`, b-a+1)
	})
	out, err := c.newAPIAggregate(context.Background(), session, "key", dayText(first), dayText(first), 20*time.Millisecond, nil)
	if err != nil || out.Amount == nil || *out.Amount != "0.172800000000" || out.Segments != 25 || calls != 26 {
		t.Fatal(out, err, calls)
	}
}
