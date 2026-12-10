package connection_health

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

func TestTPSUsesArithmeticMeanAndTotalDuration(t *testing.T) {
	rows := []map[string]any{{"output_tokens": json.Number("100"), "duration_ms": json.Number("1000"), "first_token_ms": json.Number("900")}, {"output_tokens": json.Number("200"), "duration_ms": json.Number("4000")}}
	got := calculateTPS(rows, 10)
	if got.Average == nil || *got.Average != 75 || got.Samples != 2 {
		t.Fatalf("unexpected TPS %+v", got)
	}
	one := calculateTPS(rows, 1)
	if one.Average == nil || *one.Average != 100 {
		t.Fatal("sample count not applied")
	}
}
func TestTPSRejectsInvalidAndNonTextRows(t *testing.T) {
	rows := []map[string]any{{"output_tokens": 100, "duration_ms": 0}, {"output_tokens": 0, "duration_ms": 1000}, {"output_tokens": 100, "duration_ms": 1000, "image_count": 1}, {"output_tokens": 100, "duration_ms": 1000, "request_type": "live"}}
	got := calculateTPS(rows, 10)
	if got.Average != nil || got.Samples != 0 {
		t.Fatal("invalid data became TPS")
	}
}
func TestTPSCacheDoesNotMixModelsOrWorkspaces(t *testing.T) {
	now := time.Now()
	v := 75.0
	s := &EmbedMonitorService{tps: &embedTPSCache{entries: map[tpsCacheKey]tpsCacheEntry{}}}
	s.tps.entries[tpsCacheKey{"u", "w", "g", "a", 10}] = tpsCacheEntry{Result: EmbedTPSResult{Average: &v, Samples: 10}, Next: now.Add(time.Hour)}
	s.tps.entries[tpsCacheKey{"u", "w", "g", "b", 10}] = tpsCacheEntry{Result: EmbedTPSResult{Samples: 0}, Next: now.Add(time.Hour)}
	board := EmbedMonitorBoard{Cards: []EmbedMonitorCard{{Monitor: EmbedMonitor{GroupID: "g", Model: "a"}}, {Monitor: EmbedMonitor{GroupID: "g", Model: "b"}}}}
	s.attachTPS("u", "w", &board)
	if board.Cards[0].TPS.Average == nil || board.Cards[1].TPS.Average != nil {
		t.Fatal("cache scope leaked")
	}
}
func TestTPSSettingDefaultsAndPersistsWithoutChangingTarget(t *testing.T) {
	m := embedTestMonitor()
	if err := m.validate(); err != nil || m.TPSSampleCount != 10 {
		t.Fatal("TPS default")
	}
	for _, n := range []int{-1, 101} {
		v := m
		v.TPSSampleCount = n
		if v.validate() == nil {
			t.Fatal("TPS bound")
		}
	}
	r := embedTestRepository(t)
	ctx := context.Background()
	if err := r.save(ctx, &m); err != nil {
		t.Fatal(err)
	}
	before := m.TargetRevision
	m.TPSSampleCount = 25
	if err := r.save(ctx, &m); err != nil {
		t.Fatal(err)
	}
	got, err := r.monitor(ctx, m.UserID, m.WorkspaceID, m.ID)
	if err != nil || got.TPSSampleCount != 25 || got.TargetRevision != before {
		t.Fatal("TPS persistence changed target", err)
	}
}

func TestTPSMatchesUsageListEligibility(t *testing.T) {
	for _, kind := range []string{"", "sync", "stream", "ws_v2", "cyber"} {
		t.Run(kind, func(t *testing.T) {
			got := calculateTPS([]map[string]any{{"output_tokens": 1000, "duration_ms": 20000, "first_token_ms": 10000, "request_type": kind}}, 10)
			if got.Average == nil || *got.Average != 50 || got.Samples != 1 {
				t.Fatalf("usage-list rate differs: %+v", got)
			}
		})
	}
	for _, fields := range []map[string]any{{"image_count": 1}, {"image_output_tokens": 100}, {"billing_mode": "image"}, {"request_type": "unknown"}, {"request_type": "live"}, {"output_tokens": math.Inf(1)}, {"duration_ms": math.Inf(1)}, {"duration_ms": math.NaN()}} {
		row := map[string]any{"output_tokens": 1000, "duration_ms": 20000}
		for k, v := range fields {
			row[k] = v
		}
		got := calculateTPS([]map[string]any{row}, 10)
		if got.Average != nil || got.Samples != 0 {
			t.Fatalf("usage-list unavailable rate included: %+v", fields)
		}
	}
}

func TestEmbedMonitorTPSVisibilityPersistsAndOnlyAffectsPublic(t *testing.T) {
	r := embedTestRepository(t)
	ctx := context.Background()
	m := embedTestMonitor()
	if err := r.save(ctx, &m); err != nil {
		t.Fatal(err)
	}
	health := newAdminGroupsService(&fakeGroupProbeProvider{}, fakeMySitesReader{session: upstream.Session{Platform: upstream.PlatformSub2API}}, newFakeRepository())
	value := 75.5
	key := tpsCacheKey{m.UserID, m.WorkspaceID, m.GroupID, m.Model, 10}
	service := &EmbedMonitorService{repo: r, health: health, tps: &embedTPSCache{entries: map[tpsCacheKey]tpsCacheEntry{key: {Result: EmbedTPSResult{Average: &value, Samples: 10}, Next: time.Now().Add(time.Hour)}}}}
	mux := http.NewServeMux()
	RegisterEmbedMonitorRoutes(mux, service)
	cfg, err := r.settings(ctx, m.UserID, m.WorkspaceID)
	if err != nil || cfg.ShowTPS == nil || !*cfg.ShowTPS {
		t.Fatal("existing boards must keep TPS visible", err)
	}
	cfg.Enabled = true
	cfg.VisibleMonitorIDs = []string{m.ID}
	before, err := r.board(ctx, m.UserID, m.WorkspaceID, cfg.Title, false)
	if err != nil {
		t.Fatal(err)
	}
	read := func(public bool) EmbedMonitorBoard {
		t.Helper()
		path := "/api/group-quality/board"
		if public {
			path = "/api/embed/group-quality"
		}
		req := httptest.NewRequest("GET", path, nil)
		if public {
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
		} else {
			req = req.WithContext(authctx.WithUserID(req.Context(), m.UserID))
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		var out EmbedMonitorBoard
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &out) != nil || len(out.Cards) != 1 {
			t.Fatalf("board response: %d %s", response.Code, response.Body.String())
		}
		return out
	}
	cfg, err = service.saveSettings(ctx, m.UserID, m.WorkspaceID, cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if out := read(true); !out.ShowTPS || out.Cards[0].TPS == nil {
		t.Fatal("default public TPS missing")
	}
	hidden := false
	cfg.ShowTPS = &hidden
	cfg, err = service.saveSettings(ctx, m.UserID, m.WorkspaceID, cfg, false)
	if err != nil || cfg.ShowTPS == nil || *cfg.ShowTPS {
		t.Fatal("hide setting not persisted", err)
	}
	if out := read(true); out.ShowTPS || out.Cards[0].TPS != nil {
		t.Fatal("hidden TPS leaked through public API")
	}
	if out := read(false); !out.ShowTPS || out.Cards[0].TPS == nil || *out.Cards[0].TPS.Average != value {
		t.Fatal("public hide affected admin TPS")
	}
	// Old clients, link rotation and repeated migrations must not re-enable TPS.
	legacy := cfg
	legacy.ShowTPS = nil
	for _, rotate := range []bool{false, true} {
		cfg, err = service.saveSettings(ctx, m.UserID, m.WorkspaceID, legacy, rotate)
		if err != nil || cfg.ShowTPS == nil || *cfg.ShowTPS {
			t.Fatal("legacy save or rotation reset visibility", err)
		}
	}
	migration, err := os.ReadFile("../../database/migrations/000040_embed_monitor_show_tps.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.db.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	cfg, err = r.settings(ctx, m.UserID, m.WorkspaceID)
	if err != nil || cfg.ShowTPS == nil || *cfg.ShowTPS {
		t.Fatal("migration reset saved flag", err)
	}
	other, err := r.settings(ctx, m.UserID, "other-workspace")
	if err != nil || other.ShowTPS == nil || !*other.ShowTPS {
		t.Fatal("visibility leaked across workspaces", err)
	}
	after, err := r.board(ctx, m.UserID, m.WorkspaceID, cfg.Title, false)
	if err != nil || !reflect.DeepEqual(before.Cards, after.Cards) {
		t.Fatal("display flag changed monitoring state", err)
	}
	// Invalid payload cannot silently turn a string into a boolean.
	req := httptest.NewRequest("PUT", "/api/group-quality/settings", strings.NewReader(`{"title":"Board","enabled":true,"showTps":"false"}`))
	req = req.WithContext(authctx.WithUserID(req.Context(), m.UserID))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	if response.Code != 400 {
		t.Fatal("invalid boolean accepted", response.Code)
	}
	shown := true
	cfg.ShowTPS = &shown
	cfg, err = service.saveSettings(ctx, m.UserID, m.WorkspaceID, cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if out := read(true); !out.ShowTPS || out.Cards[0].TPS == nil {
		t.Fatal("re-enable did not restore cached TPS")
	}
}
