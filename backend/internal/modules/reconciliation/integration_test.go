package reconciliation

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
)

func integrationRepo(t *testing.T) *Repository {
	t.Helper()
	dsn := os.Getenv("RECONCILIATION_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated Postgres required")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "reconciliation_test_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		admin.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		admin.Close()
	})
	_, err = db.Exec(ctx, `CREATE TABLE admin_accounts(id text PRIMARY KEY,user_id text);INSERT INTO admin_accounts VALUES('w1','u1'),('w2','u2');CREATE TABLE upstream_sites(id text PRIMARY KEY,admin_account_id text,name text,platform text);INSERT INTO upstream_sites VALUES('site','w1','Provider','sub2api')`)
	if err != nil {
		t.Fatal(err)
	}
	repo := &Repository{DB: db}
	if err = repo.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	return repo
}
func strptr(v string) *string { return &v }
func TestPostgresExactAmountsIdempotenceAndIsolation(t *testing.T) {
	r := integrationRepo(t)
	ctx := context.Background()
	cfg := DefaultSettings()
	cfg.HistoryDays = 1
	if err := r.SaveSettings(ctx, "u1", "w1", cfg); err != nil {
		t.Fatal(err)
	}
	accounts := []Account{{ID: "a", Name: "Account", Eligible: true, Multiplier: "0.07"}}
	if err := r.SaveInventory(ctx, "w1", accounts); err != nil {
		t.Fatal(err)
	}
	if err := r.Bind(ctx, "w1", Binding{AccountID: "a", SiteID: "site"}, Key{ID: "key", Name: "Key"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	day := dayStart(now)
	client := Source{ID: "client:a", Side: "client", AccountID: "a", SiteID: "site", KeyID: "key", Platform: "sub2api"}
	provider := Source{ID: "upstream:site:key", Side: "upstream", SiteID: "site", KeyID: "key", Platform: "sub2api"}
	if err := r.PrepareSources(ctx, "w1", []Source{client, provider}, cfg, now); err != nil {
		t.Fatal(err)
	}
	c := Record{ID: "1", At: day.Add(time.Hour), RequestID: "r1", AccountID: "a", SiteID: "site", KeyID: "key", CustomerID: "c", CustomerName: "customer@example.test", Model: "model", Tier: "standard", Amount: strptr("0.027495"), Cost: strptr("0.014805"), Multiplier: strptr("0.07"), EventType: 2}
	p := Progress{Source: client, Day: day, Page: 1, Size: 1}
	page := Page{Items: []map[string]any{{"id": "1"}}, Size: 1}
	for i := 0; i < 2; i++ {
		if err := r.SavePage(ctx, "w1", p, []Record{c}, page, true, cfg, now, true); err != nil {
			t.Fatal(err)
		}
	}
	u := Record{ID: "up1", At: c.At, RequestID: "r1", SiteID: "site", KeyID: "key", Model: "model", Tier: "standard", Amount: strptr("0.014805"), EventType: 2}
	p.Source = provider
	if err := r.SavePage(ctx, "w1", p, []Record{u}, page, true, cfg, now, true); err != nil {
		t.Fatal(err)
	}
	for _, tab := range []string{"overview", "accounts", "models", "customers", "exceptions", "upstreams", "records"} {
		report, err := r.Report(ctx, "w1", ReportQuery{Start: dayText(now), End: dayText(now), Tab: tab, Page: 1})
		if err != nil {
			t.Fatalf("%s: %v", tab, err)
		}
		summary := report["summary"].(map[string]any)
		if summary["profit"] != "0.012690000000" || summary["requests"] != float64(1) || summary["matched"] != float64(1) {
			t.Fatalf("%s: %+v", tab, summary)
		}
	}
	other, err := r.Report(ctx, "w2", ReportQuery{Start: dayText(now), End: dayText(now), Tab: "overview"})
	if err != nil {
		t.Fatal(err)
	}
	if other["summary"].(map[string]any)["requests"] != float64(0) {
		t.Fatal("workspace leak")
	}
	if _, err = r.State(ctx, "u1", "w1"); err != nil {
		t.Fatal(err)
	}
	// A failing row must not commit any part of the page or its cursor.
	bad := c
	bad.ID = "bad"
	bad.Cost = strptr("invalid")
	p.Source = client
	p.Page = 2
	if err = r.SavePage(ctx, "w1", p, []Record{c, bad}, page, false, cfg, now, false); err == nil {
		t.Fatal("invalid page committed")
	}
	var count int
	r.DB.QueryRow(ctx, `SELECT count(*) FROM reconciliation_records WHERE workspace_id='w1'`).Scan(&count)
	if count != 2 {
		t.Fatal("non-atomic page")
	}
	if _, err = r.DB.Exec(ctx, `DELETE FROM admin_accounts WHERE id='w1'`); err != nil {
		t.Fatal(err)
	}
	r.DB.QueryRow(ctx, `SELECT count(*) FROM reconciliation_records`).Scan(&count)
	if count != 0 {
		t.Fatal("workspace delete left billing data")
	}
}

type fixtureSessions struct{ session upstream.Session }

func (f fixtureSessions) RequireSession(context.Context, string, string) (upstream.Session, error) {
	return f.session, nil
}

type fixtureSites struct{ site *upstream.Site }

func (f fixtureSites) ListForAccount(context.Context, string, string) []upstream.Response {
	return []upstream.Response{{ID: f.site.ID}}
}
func (f fixtureSites) GetSite(context.Context, string) (*upstream.Site, error) { return f.site, nil }

type fixtureWorkspaces struct{}

func (fixtureWorkspaces) RequireCurrentID(_ context.Context, user string) (string, error) {
	if user == "u2" {
		return "w2", nil
	}
	return "w1", nil
}
func TestPostgresFullWorkerAndResume(t *testing.T) {
	r := integrationRepo(t)
	ctx := context.Background()
	day := dayStart(time.Now())
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" {
			t.Errorf("unexpected source write: %s", req.Method)
		}
		if req.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("missing auth")
		}
		var items []map[string]any
		total := 2
		switch req.URL.Path {
		case "/api/v1/admin/accounts":
			items = []map[string]any{{"id": 7, "type": "apikey", "name": "Account", "schedulable": true, "rate_multiplier": 0.2, "credentials": map[string]any{"base_url": "http://fixture"}}}
			total = 1
		case "/api/v1/keys":
			items = []map[string]any{{"id": 9, "name": "Key", "key": "sk-fixture-never-logged"}}
			total = 1
		case "/api/v1/admin/usage", "/api/v1/usage":
			calls++
			n, _ := strconv.Atoi(req.URL.Query().Get("page"))
			if n <= 2 {
				v := map[string]any{"id": n, "request_id": "client:r" + strconv.Itoa(n), "account_id": 7, "api_key_id": 9, "created_at": day.Add(time.Duration(n) * time.Minute).Format(time.RFC3339Nano), "model": "model", "actual_cost": 0.1, "total_cost": 0.1, "account_rate_multiplier": 0.2}
				if req.URL.Path == "/api/v1/usage" {
					v["actual_cost"] = 0.02
				}
				items = []map[string]any{v}
			}
		default:
			t.Errorf("unexpected source path %s", req.URL.Path)
		}
		if items == nil {
			items = []map[string]any{}
		}
		size := 1
		if req.URL.Path == "/api/v1/admin/accounts" || req.URL.Path == "/api/v1/keys" {
			size = 100
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": items, "total": total, "page_size": size}})
	}))
	defer server.Close()
	session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: server.URL, AccessToken: "fixture"}
	site := &upstream.Site{ID: "site", UserID: "u1", AdminAccountID: "w1", Platform: upstream.PlatformSub2API, Session: &session}
	service := NewService(r, fixtureSessions{session}, fixtureSites{site}, fixtureWorkspaces{})
	cfg := DefaultSettings()
	cfg.HistoryDays = 1
	cfg.BatchSize = 1
	cfg.Enabled = true
	if err := r.SaveSettings(ctx, "u1", "w1", cfg); err != nil {
		t.Fatal(err)
	}
	if err := service.Inventory(ctx, "u1", "w1"); err != nil {
		t.Fatal(err)
	}
	if err := service.Bind(ctx, "u1", "w1", Binding{AccountID: "7", SiteID: "site", KeyID: "9", Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	if err := service.RunRound(ctx, "u1", "w1"); err != nil {
		t.Fatal(err)
	}
	report, err := r.Report(ctx, "w1", ReportQuery{Start: dayText(day), End: dayText(day), Tab: "overview"})
	if err != nil {
		t.Fatal(err)
	}
	summary := report["summary"].(map[string]any)
	if summary["requests"] != float64(2) || summary["profit"] != "0.160000000000" || summary["matched"] != float64(2) {
		t.Fatalf("bad round: %+v", summary)
	}
	// Force a current-day incremental pass; unchanged final pages must not fail or duplicate.
	r.DB.Exec(ctx, `UPDATE reconciliation_progress SET next_attempt_at=now() WHERE workspace_id='w1'`)
	if err = service.RunRound(ctx, "u1", "w1"); err != nil {
		t.Fatal(err)
	}
	var count, errors int
	r.DB.QueryRow(ctx, `SELECT count(*) FROM reconciliation_records`).Scan(&count)
	r.DB.QueryRow(ctx, `SELECT count(*) FROM reconciliation_progress WHERE error<>''`).Scan(&errors)
	if count != 4 || errors != 0 || calls < 4 {
		t.Fatalf("resume count=%d errors=%d calls=%d", count, errors, calls)
	}
}
func TestPostgresNewAPIWindowsOnlyCompleteAtDayBoundary(t *testing.T) {
	r := integrationRepo(t)
	ctx := context.Background()
	cfg := DefaultSettings()
	cfg.HistoryDays = 2
	now := time.Now()
	day := dayStart(now).AddDate(0, 0, -1)
	src := Source{ID: "upstream:site:key", Side: "upstream", SiteID: "site", KeyID: "key", Platform: "newapi"}
	if err := r.PrepareSources(ctx, "w1", []Source{src}, cfg, now); err != nil {
		t.Fatal(err)
	}
	p, full := prepareWindow(Progress{Source: src, Day: day, Page: 1, Size: 100}, cfg, now)
	if p.End-p.Start != 3599 {
		t.Fatal("expected bounded New API window")
	}
	if err := r.SavePage(ctx, "w1", p, nil, Page{Size: 100}, true, cfg, now, full); err != nil {
		t.Fatal(err)
	}
	var complete bool
	var start, end int64
	r.DB.QueryRow(ctx, `SELECT complete,window_start,window_end FROM reconciliation_progress WHERE workspace_id='w1' AND day=$1`, dayText(day)).Scan(&complete, &start, &end)
	if complete || start != p.End+1 || end-start != 3599 {
		t.Fatalf("premature completion %v %d %d", complete, start, end)
	}
	p.Start = day.Add(23 * time.Hour).Unix()
	p.End = day.Add(24*time.Hour).Unix() - 1
	if err := r.SavePage(ctx, "w1", p, nil, Page{Size: 100}, true, cfg, now, true); err != nil {
		t.Fatal(err)
	}
	r.DB.QueryRow(ctx, `SELECT complete FROM reconciliation_progress WHERE workspace_id='w1' AND day=$1`, dayText(day)).Scan(&complete)
	if !complete {
		t.Fatal("last window incomplete")
	}
}
func TestPostgresBudgetCancellationResumesWithoutSourceFailure(t *testing.T) {
	r := integrationRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/v1/admin/accounts" {
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []any{map[string]any{"id": 7, "type": "apikey", "name": "A", "schedulable": true, "credentials": map[string]any{"base_url": "http://fixture"}}}, "page_size": 100, "total": 1}})
			return
		}
		<-req.Context().Done()
	}))
	defer server.Close()
	session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: server.URL, AccessToken: "fixture"}
	svc := NewService(r, fixtureSessions{session}, fixtureSites{}, fixtureWorkspaces{})
	cfg := DefaultSettings()
	cfg.HistoryDays = 1
	cfg.RoundSeconds = 5
	if err := r.SaveSettings(ctx, "u1", "w1", cfg); err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(2*time.Second, cancel)
	defer timer.Stop()
	if err := svc.RunRound(ctx, "u1", "w1"); err != nil {
		t.Fatal(err)
	}
	var failures int
	if err := r.DB.QueryRow(context.Background(), `SELECT count(*) FROM reconciliation_progress WHERE error<>''`).Scan(&failures); err != nil || failures != 0 {
		t.Fatal("budget marked as source failure", err, failures)
	}
}
