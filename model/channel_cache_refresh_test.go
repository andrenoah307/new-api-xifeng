package model

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func seedChannelRefresh(t *testing.T) *Channel {
	t.Helper()
	withMemoryCache(t, true)
	truncateTables(t)
	require.NoError(t, DB.Exec("DELETE FROM abilities").Error)
	require.NoError(t, DB.Exec("DELETE FROM channels").Error)
	channel := &Channel{Name: "refresh-fixture", Key: "fixture", Status: common.ChannelStatusEnabled, Group: "default", Models: "refresh-model"}
	channel.SetSetting(dto.ChannelSettings{ErrorFilterRules: []dto.ErrorFilterRule{{Action: "retry", MessageContains: []string{"busy"}}}})
	require.NoError(t, channel.Insert())
	InitChannelCache()
	return channel
}

func TestChannelCacheRefreshCannotOverwriteNewerSettings(t *testing.T) {
	channel := seedChannelRefresh(t)
	oldRead, resumeOld, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	var resume sync.Once
	const callback = "test:pause-old-channel-refresh"
	require.NoError(t, DB.Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "channels" && first.CompareAndSwap(false, true) {
			close(oldRead)
			<-resumeOld
		}
	}))
	go func() { defer close(done); InitChannelCache() }()
	t.Cleanup(func() {
		resume.Do(func() { close(resumeOld) })
		<-done
		DB.Callback().Query().Remove(callback)
	})
	<-oldRead
	updated := dto.ChannelSettings{
		ErrorFilterRules:   []dto.ErrorFilterRule{{Action: "retry", StatusCodes: []int{503}, MessageContains: []string{"quota", "balance"}}},
		ExcludedUserGroups: []string{"blocked-fixture"},
	}
	channel.SetSetting(updated)
	require.NoError(t, DB.Model(channel).Update("setting", channel.Setting).Error)
	// A save-triggered refresh finishes while an older periodic refresh is paused.
	InitChannelCache()
	cached, err := CacheGetChannel(channel.Id)
	require.NoError(t, err)
	require.Equal(t, updated, cached.GetSetting())
	resume.Do(func() { close(resumeOld) })
	<-done
	cached, err = CacheGetChannel(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, updated, cached.GetSetting())
	candidates, err := GetSatisfiedChannelCandidates("default", "refresh-model", 0, "", "blocked-fixture")
	require.NoError(t, err)
	assert.Empty(t, candidates, "an older refresh must not restore excluded routing")
}

func TestChannelCacheRefreshKeepsSnapshotOnReadFailure(t *testing.T) {
	for _, table := range []string{"channels", "abilities"} {
		t.Run(table, func(t *testing.T) {
			channel := seedChannelRefresh(t)
			previous := channel.GetSetting()
			channel.SetSetting(dto.ChannelSettings{StripRequestId: true})
			require.NoError(t, DB.Model(channel).Update("setting", channel.Setting).Error)
			callback := "test:fail-channel-refresh-" + table
			require.NoError(t, DB.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					tx.AddError(errors.New("fixture read unavailable"))
				}
			}))
			t.Cleanup(func() { DB.Callback().Query().Remove(callback) })
			InitChannelCache()
			cached, err := CacheGetChannel(channel.Id)
			require.NoError(t, err)
			assert.Equal(t, previous, cached.GetSetting(), "failed reads must not publish empty or partial settings")
			candidates, err := GetSatisfiedChannelCandidates("default", "refresh-model", 0, "", "")
			require.NoError(t, err)
			require.Len(t, candidates, 1)
			assert.Equal(t, channel.Id, candidates[0].Id)
			require.NoError(t, DB.Callback().Query().Remove(callback))
			InitChannelCache()
			cached, err = CacheGetChannel(channel.Id)
			require.NoError(t, err)
			assert.Equal(t, channel.GetSetting(), cached.GetSetting(), "a later successful refresh must recover")
		})
	}
}

func TestChannelCacheRefreshWithMissingAbilities(t *testing.T) {
	channel := seedChannelRefresh(t)
	require.NoError(t, DB.Where("channel_id = ?", channel.Id).Delete(&Ability{}).Error)
	InitChannelCache()
	candidates, err := GetSatisfiedChannelCandidates("default", "refresh-model", 0, "", "")
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	assert.Equal(t, channel.Id, candidates[0].Id, "memory routing is built from enabled channel models and groups")
}

func TestChannelCacheRefreshPublishesClearedSettingsAndDeletedChannels(t *testing.T) {
	channel := seedChannelRefresh(t)
	require.NoError(t, DB.Model(channel).Update("setting", "{}").Error)
	InitChannelCache()
	cached, err := CacheGetChannel(channel.Id)
	require.NoError(t, err)
	assert.Empty(t, cached.GetSetting().ErrorFilterRules)
	require.NoError(t, DB.Delete(channel).Error)
	require.NoError(t, DB.Where("channel_id = ?", channel.Id).Delete(&Ability{}).Error)
	InitChannelCache()
	_, err = CacheGetChannel(channel.Id)
	assert.Error(t, err, "a successful empty query must remove stale channels")
	candidates, err := GetSatisfiedChannelCandidates("default", "refresh-model", 0, "", "")
	require.NoError(t, err)
	assert.Empty(t, candidates)
}
