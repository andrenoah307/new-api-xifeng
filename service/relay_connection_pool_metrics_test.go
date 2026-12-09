package service

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRelayPoolRedisHistoryAndExpiry(t *testing.T) {
	r := miniredis.RunT(t)
	usePressureCoolingRuntimeRedis(t, r)
	cfg := relayPoolConfig{max: 4, idle: 2, globalMax: 8}
	budget := make(chan struct{}, 8)
	tr := newManagedRelayTransport(cfg, "example.test:80", budget)
	tr.cleartext = true
	tr.protocol.Store(2)
	client, peer := net.Pipe()
	t.Cleanup(func() { tr.pool.close(); client.Close(); peer.Close() })
	tr.pool.dial = func(context.Context, string, string) (net.Conn, error) {
		if tr.pool.dials.Load() == 1 {
			return client, nil
		}
		conn, other := net.Pipe()
		t.Cleanup(func() { _ = other.Close() })
		return conn, nil
	}
	tr.pool.maintain(context.Background())
	m := &relayConnectionManager{instance: "instance-a", cfg: cfg, budget: budget, entries: map[string]*managedRelayTransport{"http://example.test:80": tr}}
	now := time.Unix(6000, 0)
	require.NoError(t, m.publishMetrics(context.Background(), now))
	latest := "new-api:relay_tcp:v1:{instance-a}:latest"
	oldMinute := "new-api:relay_tcp:v1:{instance-a}:minute:100"
	raw, err := r.Get(latest)
	require.NoError(t, err)
	var snapshot relayPoolSnapshot
	require.NoError(t, common.UnmarshalJsonStr(raw, &snapshot))
	assert.EqualValues(t, 6000, snapshot.CollectedAt)
	assert.Equal(t, 1, snapshot.GlobalTotal)
	require.Len(t, snapshot.Origins, 1)
	assert.Equal(t, 1, snapshot.Origins[0].Spare)
	assert.Equal(t, "h2c", snapshot.Origins[0].Protocol)
	assert.EqualValues(t, 1, snapshot.Origins[0].DialAttempts)
	assert.Equal(t, 24*time.Hour, r.TTL(latest))
	assert.Equal(t, 24*time.Hour, r.TTL(oldMinute))
	tr.pool.maintain(context.Background())
	require.NoError(t, peer.Close())
	tr.pool.maintain(context.Background())
	require.NoError(t, m.publishMetrics(context.Background(), now.Add(time.Second)))
	raw, err = r.Get(latest)
	require.NoError(t, err)
	require.NoError(t, common.UnmarshalJsonStr(raw, &snapshot))
	assert.Equal(t, "deadline_error", snapshot.Origins[0].LastUnhealthyReason) // net.Pipe rejects deadlines after peer closure.
	assert.EqualValues(t, 1, snapshot.Origins[0].UnhealthyClosed)
	assert.EqualValues(t, 5, snapshot.Origins[0].SpareBackoffSeconds)
	assert.Positive(t, snapshot.Origins[0].NextSpareWarmAt)
	assert.Equal(t, 1, snapshot.Origins[0].Total)
	r.FastForward(time.Minute)
	tr.pool.close()
	require.NoError(t, m.publishMetrics(context.Background(), now.Add(time.Minute)))
	old, err := r.Get(oldMinute)
	require.NoError(t, err)
	assert.Equal(t, raw, old)
	assert.True(t, r.Exists("new-api:relay_tcp:v1:{instance-a}:minute:101"))
	m.instance = "instance-b"
	require.NoError(t, m.publishMetrics(context.Background(), now.Add(time.Minute)))
	assert.True(t, r.Exists(latest), "another process must not overwrite this process")
	r.FastForward(24 * time.Hour)
	assert.Empty(t, r.Keys(), "all latest and historical snapshots must expire")
}

func TestRelayPoolRedisFailureDoesNotBlockBorrowing(t *testing.T) {
	r := miniredis.RunT(t)
	usePressureCoolingRuntimeRedis(t, r)
	tr := newManagedRelayTransport(relayPoolConfig{max: 1, idle: 1}, "example.test:80", make(chan struct{}, 1))
	client, peer := net.Pipe()
	t.Cleanup(func() { tr.pool.close(); client.Close(); peer.Close() })
	tr.pool.dial = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	tr.pool.maintain(context.Background())
	m := &relayConnectionManager{instance: "failure", budget: tr.pool.budget, entries: map[string]*managedRelayTransport{"http://example.test:80": tr}}
	r.SetError("ERR unavailable")
	require.Error(t, m.publishMetrics(context.Background(), time.Now()))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := tr.pool.DialContext(ctx, "tcp", tr.pool.address)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}
