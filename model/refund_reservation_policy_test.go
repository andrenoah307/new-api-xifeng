package model

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestRefundReservationUsesLargerVerifiedWalletPlan(t *testing.T) {
	for _, action := range []string{"cancel", "application_balance", "discount_recovery"} {
		t.Run(action, func(t *testing.T) {
			f := newRefundFinanceFixture(t)
			require.NoError(t, DB.AutoMigrate(&RefundAdjustment{}))
			require.NoError(t, DB.Where("1=1").Delete(&RefundAdjustment{}).Error)
			t.Cleanup(func() { require.NoError(t, DB.Where("1=1").Delete(&RefundAdjustment{}).Error) })
			first := seedRefundFinanceOrder(t, f.user.Id, 90000, 9000, 0, 1)
			second := seedRefundFinanceOrder(t, f.user.Id, 90000, 9000, 0, 2)
			seedRefundGift(t, first, 50000)
			seedRefundGift(t, second, 1000)
			config, err := GetInvoiceTaxConfig(DB)
			require.NoError(t, err)
			config.RefundGiftRecoveryPolicy = RefundGiftProportional
			config.RefundSettlementGuardEnabled = false
			require.NoError(t, SaveInvoiceTaxConfig(config))
			// An unexplained 20000 credit is not itself an authorized recovery.
			require.NoError(t, DB.Model(&f.user).Updates(map[string]any{"quota": 156000, "used_quota": 95000}).Error)
			params := financeRefundParams(f.user, 45000)
			params.OriginalWorkflow = true
			ticket, refund, _, err := CreateRefundTicket(params)
			require.NoError(t, err)
			// Recorded usage recovers 500 gifts; application balance preserves them.
			assert.Equal(t, int64(500), refund.RefundGiftQuota)
			assert.Equal(t, 45500, refund.FrozenQuota)
			var owner User
			require.NoError(t, DB.First(&owner, f.user.Id).Error)
			assert.Equal(t, 110500, owner.Quota)
			liability, err := BeginRefundLiability(f.user.Id, "remaining-wallet")
			require.NoError(t, err)
			FinishRefundLiabilityRequest(liability.ID)
			if action == "cancel" {
				_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{OriginalWorkflow: true, TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRejected})
				require.NoError(t, err)
				require.NoError(t, DB.First(&owner, f.user.Id).Error)
				assert.Equal(t, 156000, owner.Quota)
				return
			}
			basis := ""
			if action == RefundBasisApplicationBalance {
				basis = action
			}
			preview, err := ManageRefundAdjustment(ticket.Id, f.finance.Id, nil, basis)
			require.NoError(t, err)
			require.True(t, preview.CanApply)
			input := &RefundAdjustmentInput{CalculationMethod: action, Revision: preview.Revision}
			injected := errors.New("reservation receipt failed")
			const callback = "test:refund_reservation_receipt"
			require.NoError(t, DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "refund_adjustments" {
					tx.AddError(injected)
				}
			}))
			_, err = ManageRefundAdjustment(ticket.Id, f.finance.Id, input)
			require.NoError(t, DB.Callback().Create().Remove(callback))
			require.ErrorIs(t, err, injected)
			require.NoError(t, DB.First(refund, refund.Id).Error)
			require.NoError(t, DB.First(&owner, f.user.Id).Error)
			assert.Equal(t, 45500, refund.FrozenQuota)
			assert.Equal(t, 110500, owner.Quota)
			var original []RefundOrderAllocation
			require.NoError(t, DB.Where("refund_ticket_id=? AND status=?", ticket.Id, "held").Find(&original).Error)
			require.Len(t, original, 1)
			assert.Equal(t, second.Id, original[0].TopUpID)
			_, err = ManageRefundAdjustment(ticket.Id, f.finance.Id, input)
			require.NoError(t, err)
			require.NoError(t, DB.First(refund, refund.Id).Error)
			require.NoError(t, DB.First(&owner, f.user.Id).Error)
			if action == RefundBasisApplicationBalance {
				assert.Equal(t, 45000, refund.FrozenQuota)
				assert.Equal(t, 111000, owner.Quota)
			} else {
				assert.Equal(t, 45500, refund.FrozenQuota)
				assert.Equal(t, 90500, owner.Quota, "release excess gifts and debit only the confirmed 20000")
			}
			balance := owner.Quota
			_, err = ManageRefundAdjustment(ticket.Id, f.finance.Id, input)
			require.NoError(t, err)
			_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{OriginalWorkflow: true, TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRefunded})
			require.NoError(t, err)
			require.NoError(t, DB.First(&owner, f.user.Id).Error)
			assert.Equal(t, balance, owner.Quota, "completion must not debit the reservation again")
		})
	}
}

func TestRefundReservationKeepsTaxOutsideWalletHold(t *testing.T) {
	f := newRefundFinanceFixture(t)
	seedRefundFinanceOrder(t, f.user.Id, 94000, 10000, 600, 1)
	require.NoError(t, DB.Model(&f.user).Update("quota", 94000).Error)
	params := financeRefundParams(f.user, 47000)
	params.OriginalWorkflow = true
	ticket, refund, _, err := CreateRefundTicket(params)
	require.NoError(t, err)
	assert.Equal(t, 47000, refund.FrozenQuota)
	plan, err := SaveRefundInvoiceExport(ticket.Id, f.finance.Id)
	require.NoError(t, err)
	assert.Equal(t, int64(5000), plan.CashCents)
	require.Len(t, plan.Payments, 1)
	assert.Equal(t, int64(300), plan.Payments[0].RefundTaxCents)
	var owner User
	require.NoError(t, DB.First(&owner, f.user.Id).Error)
	assert.Equal(t, 47000, owner.Quota)
}

func TestRefundAdjustmentPinsNewlyConfirmedOrderShares(t *testing.T) {
	f, ticket, _ := newRefundAdjustmentFixture(t)
	preview, err := ManageRefundAdjustment(ticket.Id, f.finance.Id, nil, RefundBasisApplicationBalance)
	require.NoError(t, err)
	_, err = ManageRefundAdjustment(ticket.Id, f.finance.Id, &RefundAdjustmentInput{CalculationMethod: RefundBasisApplicationBalance, Revision: preview.Revision})
	require.NoError(t, err)
	var refund TicketRefund
	require.NoError(t, DB.Where("ticket_id=?", ticket.Id).First(&refund).Error)
	assert.Equal(t, 1, refund.OrderReservationVersion)
	var allocations []RefundOrderAllocation
	require.NoError(t, DB.Where("refund_ticket_id=? AND status=?", ticket.Id, "held").Find(&allocations).Error)
	require.NotEmpty(t, allocations)
	newOrder := seedRefundFinanceOrder(t, f.user.Id, 5000000, 1000, 0, 2)
	require.NoError(t, DB.Model(&f.user).Updates(map[string]any{"quota": 500000, "used_quota": 13500000}).Error)
	plan, err := SaveRefundInvoiceExport(ticket.Id, f.finance.Id)
	require.NoError(t, err)
	for _, p := range plan.Payments {
		assert.NotEqual(t, newOrder.Id, p.OrderID)
	}
}
