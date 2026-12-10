package reconciliation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
)

func row(s string) map[string]any {
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	_ = d.Decode(&m)
	return m
}
func TestAccountCostUsesHistoricalSnapshotAndZero(t *testing.T) {
	for _, tc := range []struct{ body, want string }{{`{"total_cost":0.2115,"actual_cost":0.027495,"account_rate_multiplier":0.07}`, "0.014805000000"}, {`{"total_cost":1,"account_rate_multiplier":0}`, "0.000000000000"}, {`{"total_cost":1,"account_rate_multiplier":0.1,"account_stats_cost":0.02}`, "0.020000000000"}, {`{"total_cost":1}`, "1.000000000000"}} {
		got := accountCost(row(tc.body))
		if got == nil || *got != tc.want {
			t.Fatalf("%v want %s", got, tc.want)
		}
	}
	if accountCost(row(`{"actual_cost":1}`)) != nil {
		t.Fatal("missing base cost became zero")
	}
}
func TestNewAPIDisplayIDsDoNotCauseDuplicateBilling(t *testing.T) {
	day := dayStart(time.Now())
	p := Progress{Day: day, Source: Source{Side: "upstream", Platform: "newapi", KeyID: "7", KeyName: "key"}}
	m := row(`{"id":1,"type":2,"token_id":7,"token_name":"key","request_id":"req1","quota":50000,"model_name":"gpt","prompt_tokens":10,"completion_tokens":20}`)
	m["created_at"] = json.Number(strconv.FormatInt(day.Add(time.Hour).Unix(), 10))
	m["created_at"] = json.Number(strings.TrimSpace(timeToUnix(day.Add(time.Hour))))
	a, keep, e := parseRecord(m, p, 500000)
	if e != nil || !keep {
		t.Fatal(e)
	}
	m["id"] = json.Number("999")
	b, _, _ := parseRecord(m, p, 500000)
	if a.ID != b.ID || a.Amount == nil || *a.Amount != "0.100000000000" {
		t.Fatalf("identity or quota conversion %v", a)
	}
	m["type"] = json.Number("6")
	refund, _, _ := parseRecord(m, p, 500000)
	if refund.ID == a.ID || *refund.Amount != "-0.100000000000" {
		t.Fatal("refund sign/identity")
	}
	m["request_id"] = ""
	if _, _, e = parseRecord(m, p, 500000); e == nil {
		t.Fatal("missing stable ID accepted")
	}
}
func timeToUnix(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }
func TestClientRejectsIgnoredFilters(t *testing.T) {
	p := Progress{Day: dayStart(time.Now()), Source: Source{Side: "client", AccountID: "7"}}
	m := row(`{"id":1,"account_id":8,"actual_cost":0.1,"total_cost":1}`)
	m["created_at"] = time.Now().Format(time.RFC3339Nano)
	if _, _, e := parseRecord(m, p, 0); e == nil {
		t.Fatal("account filter ignored")
	}
	m["account_id"] = json.Number("7")
	m["billing_type"] = json.Number("1")
	v, _, e := parseRecord(m, p, 0)
	if e != nil || v.Amount != nil {
		t.Fatal("subscription units counted as balance revenue")
	}
}
func TestReadClientRejectsErrorsAndCrossOriginRedirect(t *testing.T) {
	targetCalls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalls++; w.Write([]byte(`{}`)) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/denied":
			w.Write([]byte(`{"success":false,"message":"secret"}`))
		case "/redirect":
			http.Redirect(w, r, target.URL, 302)
		default:
			w.Write([]byte(`<html>error</html>`))
		}
	}))
	defer server.Close()
	c := NewClient()
	session := upstream.Session{BaseURL: server.URL, AccessToken: "secret"}
	for _, path := range []string{"/denied", "/redirect", "/html"} {
		if _, e := c.get(context.Background(), session, path, false, ""); e == nil || strings.Contains(e.Error(), "secret") {
			t.Fatal("unsafe error handling")
		}
	}
	if targetCalls != 0 {
		t.Fatal("credential redirected to another host")
	}
}
func TestNewAPIRequestWindowAndReadOnlyPaths(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/log/self" || r.URL.Query().Get("token_name") != "a+b" || r.URL.Query().Get("end_timestamp") != "123" {
			t.Errorf("unexpected request %s", r.URL)
		}
		w.Write([]byte(`{"success":true,"data":{"items":[],"total":0,"page_size":100}}`))
	}))
	defer srv.Close()
	p := Progress{Source: Source{Platform: "newapi", KeyName: "a+b"}, Page: 1, Size: 100, Start: 1, End: 123}
	if _, e := NewClient().Usage(context.Background(), upstream.Session{BaseURL: srv.URL, Platform: upstream.PlatformNewAPI}, p); e != nil {
		t.Fatal(e)
	}
}
func TestSettingsAndInvalidEnvelopes(t *testing.T) {
	s := DefaultSettings()
	if s.Validate() != nil {
		t.Fatal("default settings")
	}
	s.Concurrency = 0
	if s.Validate() == nil {
		t.Fatal("invalid concurrency")
	}
	if _, e := decodePage(row(`{"data":{"error":"missing"}}`), 100); e == nil {
		t.Fatal("missing page treated as empty")
	}
}
func TestUnauthenticatedReconciliationRoutes(t *testing.T) {
	mux := http.NewServeMux()
	RegisterRoutes(mux, &Service{})
	for _, method := range []string{"GET", "PUT", "POST"} {
		path := "/api/reconciliation/state"
		if method == "PUT" {
			path = "/api/reconciliation/settings"
		}
		if method == "POST" {
			path = "/api/reconciliation/run"
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != 401 {
			t.Fatal(w.Code)
		}
	}
}
func TestClientRejectsAllSourceMutations(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.Write([]byte(`{}`)) }))
	defer server.Close()
	c := NewClient()
	session := upstream.Session{BaseURL: server.URL}
	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		if _, err := c.get(context.Background(), session, "/api/v1/admin/accounts", true, method); err == nil {
			t.Fatal("write permitted")
		}
	}
	if calls != 0 {
		t.Fatal("source received a mutation")
	}
}
