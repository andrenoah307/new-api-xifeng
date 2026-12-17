package model

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestDBBudgetIsolatesHotAccountAndReleasesCapacity(t *testing.T) {
	b := newDBBudget(2, 1)
	release := b.Try(17)
	require.NotNil(t, release)
	require.Nil(t, b.Try(17))
	other := b.Try(18)
	require.NotNil(t, other)
	require.Nil(t, b.Try(19))
	release()
	again := b.Try(17)
	require.NotNil(t, again)
	again()
	other()
}

func TestDBBudgetBlockedWalletDoesNotDropDebit(t *testing.T) {
	f := newRefundFinanceFixture(t)
	old := walletBudget
	walletBudget = newDBBudget(2, 1)
	defer func() { walletBudget = old }()
	require.NoError(t, DB.Model(&User{}).Where("id = ?", f.user.Id).Update("quota", 100).Error)
	release := walletBudget.wait(f.user.Id)
	done := make(chan error, 1)
	go func() { done <- decreaseUserQuota(f.user.Id, 30) }()
	other := walletBudget.Try(f.user.Id + 1)
	release()
	require.NoError(t, <-done)
	require.NotNil(t, other)
	other()
	var u User
	require.NoError(t, DB.First(&u, f.user.Id).Error)
	require.Equal(t, 70, u.Quota)
}
