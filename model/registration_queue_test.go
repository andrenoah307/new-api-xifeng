package model

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRegistrationBurstWaitsOutsideSQL(t *testing.T) {
	f := newRefundFinanceFixture(t)
	t.Cleanup(func() {
		require.NoError(t, DB.Where("request_id = ?", "burst").Delete(&RefundLiability{}).Error)
	})
	old := registrationBudget
	registrationBudget = newDBBudget(2, 1)
	defer func() { registrationBudget = old }()
	id := f.user.Id
	release := registrationBudget.Try(id)
	require.NotNil(t, release)
	result := make(chan error, 1)
	go func() { _, err := BeginRefundLiabilityContext(context.Background(), id, "burst"); result <- err }()
	require.Eventually(t, func() bool { return registrationBudget.waiting.Load() == 1 || len(result) > 0 }, time.Second, time.Millisecond)
	pressure := MainDBPressure()
	other := registrationBudget.Try(id + 1)
	release()
	require.NoError(t, <-result)
	require.NotNil(t, other)
	other()
	require.Zero(t, pressure.InUse)
	require.EqualValues(t, 1, pressure.Classes["registration"].Waiting)
	var rows []RefundLiability
	require.NoError(t, DB.Where("request_id = ?", "burst").Find(&rows).Error)
	require.Len(t, rows, 1)
	require.Zero(t, registrationBudget.waiting.Load())
	require.Zero(t, registrationBudget.rejected.Load())
}

func TestLargeRegistrationBurstDrainsWithoutRejection(t *testing.T) {
	f := newRefundFinanceFixture(t)
	old := registrationBudget
	registrationBudget = newDBBudget(2, 1)
	defer func() { registrationBudget = old }()
	id := f.user.Id
	release := registrationBudget.Try(id)
	t.Cleanup(func() { require.NoError(t, DB.Where("request_id LIKE ?", "burst-%").Delete(&RefundLiability{}).Error) })
	const requests = 160
	result := make(chan error, requests)
	for i := range requests {
		go func() {
			_, err := BeginRefundLiabilityContext(context.Background(), id, fmt.Sprintf("burst-%d", i))
			result <- err
		}()
	}
	require.Eventually(t, func() bool { return registrationBudget.waiting.Load()+int64(len(result)) == requests }, 3*time.Second, time.Millisecond)
	release()
	var first error
	for range requests {
		if err := <-result; err != nil && first == nil {
			first = err
		}
	}
	require.NoError(t, first)
	var count int64
	require.NoError(t, DB.Model(&RefundLiability{}).Where("user_id = ? AND request_id LIKE ?", id, "burst-%").Distinct("request_id").Count(&count).Error)
	require.EqualValues(t, requests, count)
	require.Zero(t, registrationBudget.rejected.Load())
}

func TestRegistrationCanceledWhileQueuedReleasesPermits(t *testing.T) {
	for _, global := range []bool{false, true} {
		b := newDBBudget(1, 1)
		held := 1
		if global {
			held = 2
		}
		release := b.Try(held)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan func(), 1)
		go func() { done <- b.acquire(1, ctx) }()
		require.Eventually(t, func() bool { return b.waiting.Load() == 1 }, time.Second, time.Millisecond)
		cancel()
		require.Nil(t, <-done)
		release()
		require.Empty(t, b.keys)
		require.Zero(t, b.waiting.Load())
		require.Zero(t, b.rejected.Load())
		require.EqualValues(t, 1, b.canceled.Load())
		again := b.Try(1)
		require.NotNil(t, again)
		again()
	}
}

func TestRegistrationRechecksRefundAfterWaiting(t *testing.T) {
	f := newRefundFinanceFixture(t)
	cfg, err := GetInvoiceTaxConfig(DB)
	require.NoError(t, err)
	cfg.RefundSettlementGuardEnabled = true
	require.NoError(t, SaveInvoiceTaxConfig(cfg))
	old := registrationBudget
	registrationBudget = newDBBudget(2, 1)
	defer func() { registrationBudget = old }()
	release := registrationBudget.Try(f.user.Id)
	result := make(chan error, 1)
	go func() { _, err := BeginRefundLiability(f.user.Id, "new-freeze"); result <- err }()
	require.Eventually(t, func() bool { return registrationBudget.waiting.Load() == 1 }, time.Second, time.Millisecond)
	err = DB.Create(&TicketRefund{UserId: f.user.Id, TicketId: 1, RefundStatus: RefundStatusPending}).Error
	release()
	admissionErr := <-result
	require.NoError(t, err)
	require.ErrorIs(t, admissionErr, ErrRefundConsumptionFrozen)
	var count int64
	require.NoError(t, DB.Model(&RefundLiability{}).Where("request_id = ?", "new-freeze").Count(&count).Error)
	require.Zero(t, count)
}
