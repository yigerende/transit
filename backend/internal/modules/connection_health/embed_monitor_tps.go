package connection_health

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"sync"
	"time"
	"transithub/backend/internal/modules/upstream"
)

type TPSUsageReader interface {
	RecentUsage(context.Context, upstream.Session, string, string, int) ([]map[string]any, error)
}
type EmbedTPSResult struct {
	Average   *float64  `json:"average"`
	Samples   int       `json:"samples"`
	Requested int       `json:"requested"`
	CheckedAt time.Time `json:"checkedAt"`
	Error     string    `json:"error,omitempty"`
	Loading   bool      `json:"loading,omitempty"`
}
type tpsCacheKey struct {
	User, Workspace, Group, Model string
	Count                         int
}
type tpsCacheEntry struct {
	Result  EmbedTPSResult
	Next    time.Time
	Running bool
}
type embedTPSCache struct {
	mu      sync.Mutex
	reader  TPSUsageReader
	entries map[tpsCacheKey]tpsCacheEntry
}

func (s *EmbedMonitorService) SetTPSUsageReader(reader TPSUsageReader) {
	s.tps = &embedTPSCache{reader: reader, entries: make(map[tpsCacheKey]tpsCacheEntry)}
}
func sampleNumber(v any) float64 {
	switch n := v.(type) {
	case json.Number:
		f, _ := n.Float64()
		return f
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	}
	return 0
}
func calculateTPS(rows []map[string]any, count int) EmbedTPSResult {
	result := EmbedTPSResult{Requested: count, CheckedAt: time.Now()}
	sum := 0.0
	for i, row := range rows {
		if i >= count {
			break
		}
		output, duration := sampleNumber(row["output_tokens"]), sampleNumber(row["duration_ms"])
		// Match Sub2API usage-list eligibility and output-rate calculation.
		requestType, _ := row["request_type"].(string)
		validType := requestType == "" || requestType == "sync" || requestType == "stream" || requestType == "ws_v2" || requestType == "cyber"
		if output <= 0 || duration <= 0 || math.IsNaN(output) || math.IsInf(output, 0) || math.IsNaN(duration) || math.IsInf(duration, 0) || sampleNumber(row["image_count"]) > 0 || sampleNumber(row["image_output_tokens"]) > 0 || row["billing_mode"] == "image" || !validType {
			continue
		}
		rate := output / (duration / 1000)
		if math.IsNaN(rate) || math.IsInf(rate, 0) {
			continue
		}
		sum += rate
		result.Samples++
	}
	if result.Samples > 0 {
		v := sum / float64(result.Samples)
		result.Average = &v
	}
	return result
}
func (s *EmbedMonitorService) attachTPS(user, workspace string, board *EmbedMonitorBoard) {
	if s.tps == nil {
		return
	}
	for i := range board.Cards {
		m := board.Cards[i].Monitor
		count := m.TPSSampleCount
		if count == 0 {
			count = 10
		}
		key := tpsCacheKey{user, workspace, m.GroupID, m.Model, count}
		cache := s.tps
		now := time.Now()
		cache.mu.Lock()
		entry := cache.entries[key]
		if !entry.Running && now.After(entry.Next) {
			entry.Running = true
			entry.Result.Loading = true
			entry.Result.Requested = count
			cache.entries[key] = entry
			go s.refreshTPS(key)
		}
		result := entry.Result
		result.Requested = count
		board.Cards[i].TPS = &result
		cache.mu.Unlock()
	}
}
func (s *EmbedMonitorService) refreshTPS(key tpsCacheKey) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result := EmbedTPSResult{Requested: key.Count, CheckedAt: time.Now()}
	session, err := s.health.mySites.RequireSession(ctx, key.User, key.Workspace)
	if err == nil {
		var rows []map[string]any
		rows, err = s.tps.reader.RecentUsage(ctx, session, key.Group, key.Model, key.Count)
		if err == nil {
			result = calculateTPS(rows, key.Count)
		}
	}
	if err != nil {
		result.Error = "日志读取暂不可用"
	}
	cache := s.tps
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.entries[key] = tpsCacheEntry{Result: result, Next: time.Now().Add(time.Minute)}
	if len(cache.entries) > 500 {
		for k, v := range cache.entries {
			if !v.Running && time.Since(v.Next) > time.Hour {
				delete(cache.entries, k)
			}
		}
	}
}
