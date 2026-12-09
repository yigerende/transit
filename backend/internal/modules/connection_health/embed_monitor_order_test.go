package connection_health

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

func TestEmbedMonitorOrder(t *testing.T) {
	r := embedTestRepository(t)
	ctx := context.Background()
	for i, id := range []string{"a", "b", "c", "foreign-workspace", "foreign-user"} {
		m := embedTestMonitor()
		m.ID = id
		if i == 3 {
			m.WorkspaceID = "ws2"
		}
		if i == 4 {
			m.UserID = "user2"
		}
		if err := r.save(ctx, &m); err != nil {
			t.Fatal(err)
		}
		if _, err := r.db.Exec(ctx, `INSERT INTO embed_group_monitor_samples(id,monitor_id,kind,started_at,sample) VALUES($1,$1,'health',now(),jsonb_build_object('id',$1::text,'kind','health','result','passed'))`, id); err != nil {
			t.Fatal(err)
		}
	}
	// Legacy rows all have position zero. Their original order remains stable.
	if _, err := r.db.Exec(ctx, `UPDATE embed_group_monitors SET sort_order=0,created_at='2026-01-01'::timestamptz + CASE id WHEN 'a' THEN interval '1 second' WHEN 'b' THEN interval '2 seconds' ELSE interval '3 seconds' END,published=(id<>'b')`); err != nil {
		t.Fatal(err)
	}
	boardIDs := func(public bool) []string {
		t.Helper()
		b, err := r.board(ctx, "user1", "ws1", "test", public)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, card := range b.Cards {
			ids = append(ids, card.Monitor.ID)
		}
		return ids
	}
	assertOrder := func(public bool, want ...string) {
		t.Helper()
		if got := boardIDs(public); !reflect.DeepEqual(got, want) {
			t.Fatalf("order: %v want %v", got, want)
		}
	}
	assertOrder(false, "a", "b", "c")
	snapshot := func() string {
		t.Helper()
		var data string
		if err := r.db.QueryRow(ctx, `SELECT jsonb_build_array(
          (SELECT jsonb_agg(to_jsonb(m)-'sort_order' ORDER BY id) FROM embed_group_monitors m),
          (SELECT jsonb_agg(to_jsonb(j) ORDER BY monitor_id,kind) FROM embed_group_monitor_jobs j),
          (SELECT jsonb_agg(to_jsonb(s) ORDER BY id) FROM embed_group_monitor_samples s),
          (SELECT jsonb_agg(to_jsonb(b) ORDER BY user_id,admin_account_id) FROM embed_group_monitor_boards b))::text`).Scan(&data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	service := &EmbedMonitorService{repo: r, health: newAdminGroupsService(&fakeGroupProbeProvider{}, fakeMySitesReader{session: upstream.Session{Platform: upstream.PlatformSub2API}}, newFakeRepository())}
	config, err := r.settings(ctx, "user1", "ws1")
	if err != nil {
		t.Fatal(err)
	}
	config.Enabled = true
	config.VisibleMonitorIDs = []string{"a", "c"}
	config, err = service.saveSettings(ctx, "user1", "ws1", config, false)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	RegisterEmbedMonitorRoutes(mux, service)
	call := func(method, path, user, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if user != "" {
			req = req.WithContext(authctx.WithUserID(ctx, user))
		}
		req.Header.Set("Authorization", "Bearer "+config.Token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	before := snapshot()
	if w := call("PUT", "/api/group-quality/order", "", `{"monitorIds":["c","b","a"]}`); w.Code != 401 {
		t.Fatal("public token reordered private configuration", w.Code)
	}
	if w := call("PUT", "/api/embed/group-quality/order", "", `{}`); w.Code == 200 {
		t.Fatal("public reorder endpoint exists")
	}
	if w := call("PUT", "/api/group-quality/order", "user1", `{"monitorIds":["c","b","a"]}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	assertOrder(false, "c", "b", "a")
	assertOrder(true, "c", "a")
	if snapshot() != before {
		t.Fatal("sorting modified configuration, jobs, history, or board settings")
	}
	// Read-only public API and selection settings use the same persisted order.
	w := call("GET", "/api/embed/group-quality", "", "")
	var board EmbedMonitorBoard
	if err = json.Unmarshal(w.Body.Bytes(), &board); err != nil || w.Code != 200 || board.Cards[0].Monitor.ID != "c" {
		t.Fatal("public order", err, w.Code)
	}
	settings, err := r.settings(ctx, "user1", "ws1")
	if err != nil || !reflect.DeepEqual(settings.VisibleMonitorIDs, []string{"c", "a"}) {
		t.Fatal("visible order", err)
	}
	for _, ids := range [][]string{nil, {}, {"a", "a", "c"}, {"a", "c"}, {"a", "b", "missing"}, {"a", "b", "foreign-workspace"}, {"a", "b", "foreign-user"}, {"", "b", "c"}} {
		if r.reorder(ctx, "user1", "ws1", ids) == nil {
			t.Fatal("invalid order accepted", ids)
		}
		assertOrder(false, "c", "b", "a")
	}
	if snapshot() != before {
		t.Fatal("invalid requests changed data")
	}
	// Editing, migration reapplication, and visibility changes cannot reset order.
	m, err := r.monitor(ctx, "user1", "ws1", "a")
	if err != nil {
		t.Fatal(err)
	}
	m.Name = "edited"
	if err = r.save(ctx, &m); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile("../../database/migrations/000039_embed_monitor_order.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.db.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	config.VisibleMonitorIDs = []string{"a", "b", "c"}
	if _, err = service.saveSettings(ctx, "user1", "ws1", config, false); err != nil {
		t.Fatal(err)
	}
	assertOrder(false, "c", "b", "a")
	assertOrder(true, "c", "b", "a")
	m.ID = "new"
	if err = r.save(ctx, &m); err != nil {
		t.Fatal(err)
	}
	assertOrder(false, "c", "b", "a", "new")
	if r.reorder(ctx, "user1", "ws1", []string{"a", "b", "c"}) == nil {
		t.Fatal("stale list accepted after creation")
	}
	if _, err = r.db.Exec(ctx, `DELETE FROM embed_group_monitors WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	if r.reorder(ctx, "user1", "ws1", []string{"c", "b", "a", "new"}) == nil {
		t.Fatal("deleted monitor accepted")
	}
	assertOrder(false, "c", "a", "new")
	if err = r.reorder(ctx, "user1", "empty", []string{}); err != nil {
		t.Fatal("empty workspace", err)
	}
}
