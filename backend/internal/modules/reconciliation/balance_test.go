package reconciliation

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
)

func TestCachedBillingBalanceDoesNotInventOrLeakData(t *testing.T) {
	stamp := time.Date(2026, 12, 11, 9, 0, 0, 0, shanghai).UnixMilli()
	for _, tc := range []struct {
		value *float64
		want  string
	}{{nil, "null"}, {floatptr(0), `"0.000000000000"`}, {floatptr(12.34), `"12.340000000000"`}, {floatptr(-1), `"-1.000000000000"`}, {floatptr(math.NaN()), "null"}, {floatptr(math.Inf(1)), "null"}} {
		site := upstream.Response{ID: "site", Name: "Provider", Status: upstream.StatusError, LastSyncedAt: &stamp, Account: "private-login", Metrics: upstream.Metrics{Balance: upstream.MetricValue{Value: tc.value}}}
		out := billingSiteView(site)
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]json.RawMessage
		json.Unmarshal(raw, &result)
		if string(result["balance"]) != tc.want || string(result["balanceStale"]) != "true" || string(result["balanceUpdatedAt"]) != `"2026-12-11T01:00:00Z"` {
			t.Fatal(string(raw))
		}
		if strings.Contains(string(raw), "private-login") {
			t.Fatal("private account exposed")
		}
	}
	out := billingSiteView(upstream.Response{ID: "site", Status: upstream.StatusConnected})
	raw, _ := json.Marshal(out)
	if !strings.Contains(string(raw), `"balanceUpdatedAt":null`) || !strings.Contains(string(raw), `"balance":null`) {
		t.Fatal(string(raw))
	}
}
func floatptr(v float64) *float64 { return &v }
