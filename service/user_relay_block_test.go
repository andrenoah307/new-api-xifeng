package service

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupUserRelayBlockRedis(t *testing.T) func() {
	t.Helper()
	server := miniredis.RunT(t)
	previousEnabled := common.RedisEnabled
	previousClient := common.RDB
	common.RedisEnabled = true
	common.RDB = redis.NewClient(&redis.Options{Addr: server.Addr()})
	return func() {
		common.RedisEnabled = previousEnabled
		common.RDB = previousClient
	}
}

func TestUserRelayBlockLifecycleUsesRedisExpiry(t *testing.T) {
	cleanup := setupUserRelayBlockRedis(t)
	defer cleanup()

	expiresAt := time.Now().Add(2 * time.Minute).Unix()
	require.NoError(t, SetUserRelayBlock(42, expiresAt))

	block, err := GetUserRelayBlock(42)
	require.NoError(t, err)
	require.NotNil(t, block)
	assert.Equal(t, expiresAt, block.ExpiresAt)

	require.NoError(t, ClearUserRelayBlock(42))
	block, err = GetUserRelayBlock(42)
	require.NoError(t, err)
	assert.Nil(t, block)
}

func TestUserRelayBlockRejectsPastExpiry(t *testing.T) {
	cleanup := setupUserRelayBlockRedis(t)
	defer cleanup()

	err := SetUserRelayBlock(42, time.Now().Add(-time.Minute).Unix())
	assert.ErrorIs(t, err, ErrRelayBlockStoreUnavailable)
}
