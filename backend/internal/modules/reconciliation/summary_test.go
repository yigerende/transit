package reconciliation

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

func TestAggregateEndpointsAreScopedReadOnlyAndExact(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("source write %s", r.Method)
		}
		paths = append(paths, r.URL.Path)
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v1/admin/usage/stats":
			if q.Get("account_id") != "7" || q.Get("start_date") != "2026-12-09" || q.Get("end_date") != "2026-12-09" || q.Get("timezone") != "Asia/Shanghai" || q.Get("billing_type") != "0" || q.Get("api_key_id") != "" {
				t.Error("client scope changed", q)
			}
			w.Write([]byte(`{"data":{"total_actual_cost":0.027495,"total_account_cost":0.014805,"total_requests":2}}`))
		case "/api/v1/usage/stats":
			if q.Get("api_key_id") != "9" || q.Get("billing_type") != "0" {
				t.Error("provider key filter missing")
			}
			w.Write([]byte(`{"data":{"total_actual_cost":0,"total_requests":0}}`))
		case "/api/log/self/stat":
			first, _ := strconv.ParseInt(q.Get("start_timestamp"), 10, 64)
			last, _ := strconv.ParseInt(q.Get("end_timestamp"), 10, 64)
			if q.Get("token_name") != "key" || q.Get("type") != "2" || first < 1796745600 || last > 1796831999 || last-first != 3599 {
				t.Error("New API date/key scope", q)
			}
			w.Write([]byte(`{"success":true,"data":{"quota":12345,"rpm":999,"tpm":9999}}`))
		default:
			t.Errorf("unexpected source endpoint %s", r.URL.Path)
		}
	}))
	defer server.Close()
	c := NewClient()
	c.statsInterval = 0
	session := upstream.Session{BaseURL: server.URL, Platform: upstream.PlatformSub2API}
	a, err := c.Aggregate(context.Background(), session, "client", "7", "", "", "2026-12-09", "2026-12-09")
	if err != nil || a.Amount == nil || *a.Amount != "0.027495000000" || a.AccountCost == nil || *a.AccountCost != "0.014805000000" {
		t.Fatal(a, err)
	}
	a, err = c.Aggregate(context.Background(), session, "upstream", "", "9", "key", "2026-12-09", "2026-12-09")
	if err != nil || a.Amount == nil || *a.Amount != "0.000000000000" {
		t.Fatal("zero must be valid", a, err)
	}
	session.Platform = upstream.PlatformNewAPI
	session.QuotaPerUnit = 500000
	a, err = c.Aggregate(context.Background(), session, "upstream", "", "9", "key", "2026-12-09", "2026-12-09")
	if err != nil || a.Amount == nil || *a.Amount != "0.592560000000" || a.Requests != nil || a.Basis != "consumption_excludes_refunds" {
		t.Fatal(a, err)
	}
	if len(paths) != 26 || a.Segments != 24 {
		t.Fatal(paths)
	}
}
func TestAggregateMissingCostCannotBecomeZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"data":{"total_cost":12}}`)) }))
	defer server.Close()
	_, err := NewClient().Aggregate(context.Background(), upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: server.URL}, "client", "7", "", "", "2026-12-09", "2026-12-09")
	if err == nil {
		t.Fatal("standard cost used as actual cost")
	}
}
func TestSummaryExactProfitAndIncompleteTotals(t *testing.T) {
	rows := []SummaryRow{{Status: "success", Client: &Aggregate{Amount: strptr("0.027495")}, Upstream: &Aggregate{Amount: strptr("0.014805")}}}
	got := aggregateTotals(rows)
	if got.Profit == nil || *got.Profit != "0.012690000000" {
		t.Fatal(got)
	}
	rows = append(rows, SummaryRow{Status: "partial", Client: &Aggregate{Amount: strptr("1")}})
	got = aggregateTotals(rows)
	if got.Cost != nil || got.Profit != nil || got.Revenue == nil || *got.Revenue != "1.027495000000" {
		t.Fatal("failed sources counted as zero", got)
	}
	p, m := profitAndMargin(strptr("0"), strptr("1"))
	if p == nil || *p != "-1.000000000000" || m != nil {
		t.Fatal("zero revenue handling")
	}
}
func TestSummarySharedKeyIsGroupedBeforeFiltering(t *testing.T) {
	a := []Account{{ID: "1", Eligible: true, BindingState: "bound", SiteID: "s", KeyID: "k"}, {ID: "2", Eligible: true, BindingState: "bound", SiteID: "s", KeyID: "k"}, {ID: "3", Eligible: true}, {ID: "4", Eligible: false, BindingState: "bound", SiteID: "s", KeyID: "k"}}
	groups, err := summaryGroups(a, "")
	if err != nil || len(groups) != 2 {
		t.Fatal(groups, err)
	}
	groups, err = summaryGroups(a, "2")
	if err != nil || len(groups) != 1 || len(groups[0]) != 2 {
		t.Fatal("shared key would be charged twice", groups, err)
	}
	if _, err = summaryGroups(a, "4"); err == nil {
		t.Fatal("disabled account accepted")
	}
	if (SummaryRequest{Start: "2026-10-01", End: "2026-12-01"}).validate() == nil {
		t.Fatal("unbounded range accepted")
	}
}
func TestPostgresSummaryQueriesDeduplicateAndIsolate(t *testing.T) {
	r := integrationRepo(t)
	ctx := context.Background()
	q := SummaryRequest{Start: dayText(time.Now().AddDate(0, 0, -1)), End: dayText(time.Now())}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ids := []int64{}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, e := r.SubmitSummary(ctx, "u1", "w1", q)
			mu.Lock()
			defer mu.Unlock()
			if e != nil {
				t.Error(e)
			}
			ids = append(ids, id)
		}()
	}
	wg.Wait()
	if len(ids) != 8 {
		t.Fatal(ids)
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatal("duplicate upstream queries", ids)
		}
	}
	different := q
	different.AccountID = "another"
	if _, e := r.SubmitSummary(ctx, "u1", "w1", different); e == nil {
		t.Fatal("simultaneous workspace queries accepted")
	}
	if _, e := r.Summary(ctx, "u2", "w1", ids[0]); e != pgx.ErrNoRows {
		t.Fatal("cross-user snapshot exposed", e)
	}
	if _, e := r.Summary(ctx, "u1", "w2", ids[0]); e != pgx.ErrNoRows {
		t.Fatal("cross-workspace snapshot exposed", e)
	}
	if _, e := r.SubmitSummary(ctx, "u2", "w1", q); e == nil {
		t.Fatal("foreign workspace submission accepted")
	}
	h, e := r.SummaryHistory(ctx, "u1", "w1")
	if e != nil || len(h) != 1 || h[0].Status != "queued" {
		t.Fatal(h, e)
	}
	r.DB.Exec(ctx, `DELETE FROM admin_accounts WHERE id='w1'`)
	var n int
	r.DB.QueryRow(ctx, `SELECT count(*) FROM reconciliation_summary_queries`).Scan(&n)
	if n != 0 {
		t.Fatal("workspace deletion left summaries")
	}
}
func TestPostgresManualSummaryOnlyAndPersistence(t *testing.T) {
	r := integrationRepo(t)
	ctx := context.Background()
	calls := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls = append(calls, req.URL.Path)
		if req.Method != "GET" {
			t.Error("upstream mutation")
		}
		switch req.URL.Path {
		case "/api/v1/admin/accounts":
			w.Write([]byte(`{"data":{"items":[{"id":7,"name":"Account","type":"apikey","schedulable":true,"credentials":{"base_url":"http://fixture"}}],"total":1,"page_size":100}}`))
		case "/api/v1/keys":
			w.Write([]byte(`{"data":{"items":[{"id":9,"name":"Key"}],"total":1,"page_size":100}}`))
		case "/api/v1/admin/usage/stats":
			w.Write([]byte(`{"data":{"total_actual_cost":2.5,"total_account_cost":1.2,"total_requests":50}}`))
		case "/api/v1/usage/stats":
			w.Write([]byte(`{"data":{"total_actual_cost":1.5,"total_requests":50}}`))
		default:
			t.Error("usage-log endpoint called", req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: server.URL}
	site := &upstream.Site{ID: "site", Name: "Provider", UserID: "u1", AdminAccountID: "w1", Platform: upstream.PlatformSub2API, Session: &session}
	svc := NewService(r, fixtureSessions{session}, fixtureSites{site}, fixtureWorkspaces{})
	cfg := DefaultSettings()
	cfg.Enabled = true
	if err := r.SaveSettings(ctx, "u1", "w1", cfg); err != nil {
		t.Fatal(err)
	}
	if err := r.RequestRun(ctx, "u1", "w1"); err != nil {
		t.Fatal(err)
	}
	svc.tickSummaries(ctx)
	if len(calls) != 0 {
		t.Fatal("old schedule triggered source query")
	}
	if err := r.SaveInventory(ctx, "w1", []Account{{ID: "7", Name: "Account", Eligible: true, Endpoint: "http://fixture", Multiplier: "1"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Bind(ctx, "w1", Binding{AccountID: "7", SiteID: "site"}, Key{ID: "9", Name: "Key"}); err != nil {
		t.Fatal(err)
	}
	q := SummaryRequest{Start: dayText(time.Now()), End: dayText(time.Now())}
	id, err := r.SubmitSummary(ctx, "u1", "w1", q)
	if err != nil {
		t.Fatal(err)
	}
	svc.tickSummaries(ctx)
	saved, err := r.Summary(ctx, "u1", "w1", id)
	if err != nil || saved.Status != "success" || saved.Result.Totals.Profit == nil || *saved.Result.Totals.Profit != "1.000000000000" || saved.Completed != 1 {
		t.Fatalf("bad summary: %+v err=%v", saved, err)
	}
	if len(calls) != 4 {
		t.Fatal("unneeded source calls", calls)
	}
	svc.tickSummaries(ctx)
	r.SummaryHistory(ctx, "u1", "w1")
	r.Summary(ctx, "u1", "w1", id)
	if len(calls) != 4 {
		t.Fatal("reading saved data queries sources")
	}
	var records, progress int
	r.DB.QueryRow(ctx, `SELECT count(*) FROM reconciliation_records`).Scan(&records)
	r.DB.QueryRow(ctx, `SELECT count(*) FROM reconciliation_progress`).Scan(&progress)
	if records != 0 || progress != 0 {
		t.Fatal("manual summary created log sync data")
	}
	mux := http.NewServeMux()
	RegisterRoutes(mux, svc)
	call := func(method, path, user, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if user != "" {
			req = req.WithContext(authctx.WithUserID(ctx, user))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	if w := call("POST", "/api/reconciliation/queries", "", `{}`); w.Code != 401 {
		t.Fatal("summary missing authentication", w.Code)
	}
	if w := call("POST", "/api/reconciliation/run", "u1", `{}`); w.Code != 410 {
		t.Fatal("legacy sync endpoint enabled", w.Code)
	}
	if w := call("GET", "/api/reconciliation/queries", "u2", ""); w.Code != 200 || strings.Contains(w.Body.String(), "Provider") {
		t.Fatal("history leaked to another workspace")
	}
	if w := call("GET", "/api/reconciliation/queries/1", "u1", ""); w.Code != 200 {
		t.Fatal("snapshot read failed", w.Code)
	}
	b, _ := json.Marshal(cfg)
	w := call("PUT", "/api/reconciliation/settings", "u1", string(b))
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	config, _ := r.Settings(ctx, "u1", "w1")
	if config.Enabled {
		t.Fatal("old settings re-enabled sync")
	}
}

func TestPostgresSummarySharedKeyAndSourceFailures(t *testing.T) {
	for _, mode := range []string{"shared", "upstream_error", "duplicate_key_name"} {
		t.Run(mode, func(t *testing.T) {
			r := integrationRepo(t)
			ctx := context.Background()
			upstreamCalls := 0
			clientCalls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/api/v1/admin/accounts":
					w.Write([]byte(`{"data":{"items":[{"id":7,"name":"A","type":"apikey","schedulable":true,"credentials":{"base_url":"http://fixture"}},{"id":8,"name":"B","type":"apikey","schedulable":true,"credentials":{"base_url":"http://fixture"}}],"page_size":100,"total":2}}`))
				case "/api/v1/keys":
					w.Write([]byte(`{"data":{"items":[{"id":9,"name":"shared"}],"page_size":100,"total":1}}`))
				case "/api/token/":
					w.Write([]byte(`{"data":{"items":[{"id":9,"name":"shared"},{"id":10,"name":"shared"}],"page_size":100,"total":2}}`))
				case "/api/v1/admin/usage/stats":
					clientCalls++
					w.Write([]byte(`{"data":{"total_actual_cost":2.5,"total_requests":10}}`))
				case "/api/v1/usage/stats", "/api/log/self/stat":
					upstreamCalls++
					if mode == "upstream_error" {
						w.WriteHeader(502)
					} else {
						w.Write([]byte(`{"data":{"total_actual_cost":1.5}}`))
					}
				default:
					t.Error("unexpected source call", req.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: server.URL}
			provider := session
			if mode == "duplicate_key_name" {
				provider.Platform = upstream.PlatformNewAPI
				provider.QuotaPerUnit = 500000
			}
			site := &upstream.Site{ID: "site", Name: "Provider", UserID: "u1", AdminAccountID: "w1", Platform: provider.Platform, Session: &provider}
			svc := NewService(r, fixtureSessions{session}, fixtureSites{site}, fixtureWorkspaces{})
			if err := r.SaveInventory(ctx, "w1", []Account{{ID: "7", Name: "A", Endpoint: "http://fixture", Eligible: true, Multiplier: "1"}, {ID: "8", Name: "B", Endpoint: "http://fixture", Eligible: true, Multiplier: "1"}}); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"7", "8"} {
				if err := r.Bind(ctx, "w1", Binding{AccountID: id, SiteID: "site"}, Key{ID: "9", Name: "shared"}); err != nil {
					t.Fatal(err)
				}
			}
			q := SummaryRequest{Start: dayText(time.Now()), End: dayText(time.Now()), AccountID: "7"}
			id, err := r.SubmitSummary(ctx, "u1", "w1", q)
			if err != nil {
				t.Fatal(err)
			}
			svc.tickSummaries(ctx)
			saved, err := r.Summary(ctx, "u1", "w1", id)
			if err != nil || len(saved.Result.Rows) != 1 || len(saved.Result.Rows[0].Accounts) != 2 || clientCalls != 2 {
				t.Fatalf("shared key lost account: %+v err=%v", saved, err)
			}
			if saved.Result.Totals.Revenue == nil || *saved.Result.Totals.Revenue != "5.000000000000" {
				t.Fatal("income incomplete", saved.Result.Totals)
			}
			if mode == "shared" {
				if upstreamCalls != 1 || saved.Status != "success" || saved.Result.Totals.Profit == nil || *saved.Result.Totals.Profit != "3.500000000000" {
					t.Fatal("shared provider double charged", saved.Result.Totals, upstreamCalls)
				}
			} else {
				if saved.Status != "partial" || saved.Result.Totals.Profit != nil || saved.Result.Totals.Cost != nil || saved.Result.Rows[0].Error == "" {
					t.Fatal("failed upstream became profit", saved)
				}
				if mode == "duplicate_key_name" && upstreamCalls != 0 {
					t.Fatal("ambiguous key was queried")
				}
			}
		})
	}
}

func TestPostgresRowRefreshPreservesSnapshotAndOnlyQueriesSelectedChannel(t *testing.T) {
	r := integrationRepo(t)
	ctx := context.Background()
	calls := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls = append(calls, req.URL.Path+"?"+req.URL.RawQuery)
		switch req.URL.Path {
		case "/api/v1/admin/accounts":
			w.Write([]byte(`{"data":{"items":[{"id":7,"name":"A","type":"apikey","schedulable":true,"credentials":{"base_url":"http://fixture"}},{"id":8,"name":"B","type":"apikey","schedulable":true,"credentials":{"base_url":"http://fixture"}}],"page_size":100,"total":2}}`))
		case "/api/v1/keys":
			w.Write([]byte(`{"data":{"items":[{"id":9,"name":"K9"},{"id":10,"name":"K10"}],"page_size":100,"total":2}}`))
		case "/api/v1/admin/usage/stats":
			if req.URL.Query().Get("account_id") != "7" {
				t.Error("unrelated channel queried")
			}
			w.Write([]byte(`{"data":{"total_actual_cost":3,"total_requests":10}}`))
		case "/api/v1/usage/stats":
			if req.URL.Query().Get("api_key_id") != "9" {
				t.Error("unrelated upstream key queried")
			}
			w.Write([]byte(`{"data":{"total_actual_cost":1}}`))
		default:
			t.Error("unexpected source call", req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: server.URL}
	site := &upstream.Site{ID: "site", Name: "Provider", UserID: "u1", AdminAccountID: "w1", Platform: upstream.PlatformSub2API, Session: &session}
	svc := NewService(r, fixtureSessions{session}, fixtureSites{site}, fixtureWorkspaces{})
	accounts := []Account{{ID: "7", Name: "A", Endpoint: "http://fixture", Eligible: true, Multiplier: "1"}, {ID: "8", Name: "B", Endpoint: "http://fixture", Eligible: true, Multiplier: "1"}}
	if err := r.SaveInventory(ctx, "w1", accounts); err != nil {
		t.Fatal(err)
	}
	for i, a := range accounts {
		key := []string{"9", "10"}[i]
		if err := r.Bind(ctx, "w1", Binding{AccountID: a.ID, SiteID: "site"}, Key{ID: key, Name: "K" + key}); err != nil {
			t.Fatal(err)
		}
	}
	day := dayText(time.Now().AddDate(0, 0, -1))
	id, err := r.SubmitSummary(ctx, "u1", "w1", SummaryRequest{Start: day, End: day})
	if err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-time.Hour)
	original := []SummaryRow{{ID: "7", Accounts: []SummaryAccount{{ID: "7", Name: "A"}}, SiteID: "site", KeyID: "9", Status: "success", Client: &Aggregate{Amount: strptr("2"), FetchedAt: oldTime}, Upstream: &Aggregate{Amount: strptr("1"), FetchedAt: oldTime}, Profit: strptr("1")}, {ID: "8", Accounts: []SummaryAccount{{ID: "8", Name: "B"}}, SiteID: "site", KeyID: "10", Status: "success", Client: &Aggregate{Amount: strptr("5"), FetchedAt: oldTime}, Upstream: &Aggregate{Amount: strptr("2"), FetchedAt: oldTime}, Profit: strptr("3")}}
	r.DB.Exec(ctx, `UPDATE reconciliation_summary_queries SET status='running' WHERE id=$1`, id)
	if err = r.saveSummary(ctx, "w1", id, original, "success", "", 2); err != nil {
		t.Fatal(err)
	}
	before, err := r.Summary(ctx, "u1", "w1", id)
	if err != nil {
		t.Fatal(err)
	}
	request := SummaryRequest{Start: day, End: day, AccountID: "7", BaseQueryID: id}
	child, err := r.SubmitSummary(ctx, "u1", "w1", request)
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.SubmitSummary(ctx, "u1", "w1", request)
	if err != nil || again != child {
		t.Fatal("row refresh not coalesced", err)
	}
	svc.tickSummaries(ctx)
	got, err := r.Summary(ctx, "u1", "w1", child)
	if err != nil || got.Status != "success" || got.AccountID != "" || got.Total != 1 || got.Completed != 1 || got.Result.BaseQueryID != id || got.Result.RefreshAccountID != "7" || len(got.Result.Rows) != 2 {
		t.Fatalf("bad child: %+v %v", got, err)
	}
	if got.Result.Totals.Profit == nil || *got.Result.Totals.Profit != "5.000000000000" {
		t.Fatal("combined totals not recalculated", got.Result.Totals)
	}
	if !reflect.DeepEqual(before.Result.Rows[1], got.Result.Rows[1]) {
		t.Fatal("unrelated saved row was changed")
	}
	after, _ := r.Summary(ctx, "u1", "w1", id)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("original snapshot overwritten")
	}
	if len(calls) != 4 {
		t.Fatal("row refresh fetched unrelated data", calls)
	}
	for _, change := range []SummaryRequest{{Start: day, End: day, AccountID: "not-in-parent", BaseQueryID: id}, {Start: dayText(time.Now()), End: dayText(time.Now()), AccountID: "7", BaseQueryID: id}} {
		if _, err = r.SubmitSummary(ctx, "u1", "w1", change); err == nil {
			t.Fatal("invalid row refresh accepted")
		}
	}
	if _, err = r.SubmitSummary(ctx, "u2", "w2", request); err == nil {
		t.Fatal("foreign snapshot reused")
	}
	// A key reassignment cannot mix new costs into an old combined-key snapshot.
	if err = r.Bind(ctx, "w1", Binding{AccountID: "7", SiteID: "site"}, Key{ID: "10", Name: "K10"}); err != nil {
		t.Fatal(err)
	}
	next, err := r.SubmitSummary(ctx, "u1", "w1", request)
	if err != nil {
		t.Fatal(err)
	}
	count := len(calls)
	svc.tickSummaries(ctx)
	failed, _ := r.Summary(ctx, "u1", "w1", next)
	if failed.Status != "failed" || !strings.Contains(failed.Error, "绑定关系") || len(calls) != count+1 || failed.Result.Totals.Profit != nil {
		t.Fatal("changed key group was queried or treated as valid", failed)
	}
	if !reflect.DeepEqual(before.Result.Rows[1], failed.Result.Rows[1]) {
		t.Fatal("failure changed other row")
	}
}
