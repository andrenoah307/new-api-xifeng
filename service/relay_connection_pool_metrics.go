package service

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/QuantumNous/new-api/common"
)

const relayPoolMetricsTTL = 24 * time.Hour

type relayPoolOriginSnapshot struct {
	Origin                string `json:"origin"`
	Protocol              string `json:"protocol"`
	Retired               bool   `json:"retired"`
	Total                 int    `json:"total"`
	Spare                 int    `json:"spare"`
	Dialing               int64  `json:"dialing"`
	Waiters               int64  `json:"waiters"`
	DialAttempts          uint64 `json:"dial_attempts"`
	DialErrors            uint64 `json:"dial_errors"`
	SpareHits             uint64 `json:"spare_hits"`
	UnhealthyClosed       uint64 `json:"unhealthy_closed"`
	RoundTrips            uint64 `json:"round_trips"`
	HTTPReusedAssignments uint64 `json:"http_reused_assignments"`
	SpareBackoffSeconds   int64  `json:"spare_backoff_seconds"`
	NextSpareWarmAt       int64  `json:"next_spare_warm_at"`
	LastUnhealthyReason   string `json:"last_unhealthy_reason,omitempty"`
	LastUnhealthyAgeMS    int64  `json:"last_unhealthy_age_ms"`
}

type relayPoolSnapshot struct {
	Instance    string                    `json:"instance"`
	Node        string                    `json:"node"`
	CollectedAt int64                     `json:"collected_at"`
	GlobalTotal int                       `json:"global_total"`
	GlobalLimit int                       `json:"global_limit"`
	OriginLimit int                       `json:"origin_limit"`
	Minimum     int                       `json:"minimum"`
	IdleTarget  int                       `json:"idle_target"`
	Origins     []relayPoolOriginSnapshot `json:"origins"`
}

// Snapshot gauges are approximate across origins. Transport-owned sockets
// include busy AND idle connections; they must not be labelled active requests.
func (m *relayConnectionManager) metricsSnapshot(now time.Time) relayPoolSnapshot {
	s := relayPoolSnapshot{Instance: m.instance, Node: common.GetNodeIdentity().Name, CollectedAt: now.Unix(),
		GlobalTotal: len(m.budget), GlobalLimit: cap(m.budget), OriginLimit: m.cfg.max,
		Minimum: m.cfg.min, IdleTarget: m.cfg.idle, Origins: make([]relayPoolOriginSnapshot, 0)}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for origin, tr := range m.entries {
		p := tr.pool
		p.mu.Lock()
		r := relayPoolOriginSnapshot{Origin: origin, Retired: tr.retired.Load(), Total: p.total, Spare: len(p.spare)}
		r.SpareBackoffSeconds = int64(p.spareBackoff / time.Second)
		if !p.nextSpareWarm.IsZero() {
			r.NextSpareWarmAt = p.nextSpareWarm.Unix()
		}
		r.LastUnhealthyReason = p.lastUnhealthyReason
		r.LastUnhealthyAgeMS = p.lastUnhealthyAge.Milliseconds()
		p.mu.Unlock()
		r.Protocol = "https_alpn"
		if tr.cleartext {
			r.Protocol = "unknown"
			if tr.protocol.Load() == 1 {
				r.Protocol = "http1"
			}
			if tr.protocol.Load() == 2 {
				r.Protocol = "h2c"
			}
		}
		r.Dialing = p.dialing.Load()
		r.Waiters = p.waiters.Load()
		r.DialAttempts = p.dials.Load()
		r.DialErrors = p.dialErrors.Load()
		r.SpareHits = p.spareHits.Load()
		r.UnhealthyClosed = p.unhealthy.Load()
		r.RoundTrips = tr.requests.Load()
		r.HTTPReusedAssignments = tr.reused.Load()
		s.Origins = append(s.Origins, r)
	}
	sort.Slice(s.Origins, func(i, j int) bool { return s.Origins[i].Origin < s.Origins[j].Origin })
	return s
}

func (m *relayConnectionManager) publishMetrics(ctx context.Context, now time.Time) error {
	if !common.RedisEnabled || common.RDB == nil {
		return nil
	}
	data, err := common.Marshal(m.metricsSnapshot(now))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	// Per-start identity prevents replicas or restarts from overwriting history.
	key := "new-api:relay_tcp:v1:{" + m.instance + "}:"
	pipe := common.RDB.WithTimeout(time.Second).TxPipeline()
	pipe.Set(ctx, key+"latest", data, relayPoolMetricsTTL)
	pipe.Set(ctx, fmt.Sprintf("%sminute:%d", key, now.Unix()/60), data, relayPoolMetricsTTL)
	_, err = pipe.Exec(ctx)
	return err
}

// Independent of both requests and warm-up: a slow Redis or origin cannot
// stall forwarding or suppress samples of another origin's congestion.
func (m *relayConnectionManager) collectMetrics(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var lastError time.Time
	for {
		now := time.Now()
		if err := m.publishMetrics(ctx, now); err != nil && ctx.Err() == nil && (lastError.IsZero() || now.Sub(lastError) >= time.Minute) {
			common.SysError("relay TCP metrics publication failed")
			lastError = now
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
