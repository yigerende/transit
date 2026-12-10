package connection_health

import (
	"context"
	"encoding/json"
	"testing"
	"time"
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
