package model

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestRefundOrderReservationSurvivesConsumptionAndRecharge(t *testing.T) {
	f := newRefundFinanceFixture(t)
	first := seedRefundFinanceOrder(t, f.user.Id, 10000, 10000, 0, 1)
	require.NoError(t, DB.Model(&f.user).Updates(map[string]any{"quota": 10000, "used_quota": 0}).Error)
	p := CreateRefundTicketParams{OriginalWorkflow: true, UserId: f.user.Id, Username: f.user.Username, RefundQuota: 6000, PayeeType: "alipay", PayeeName: "payee", PayeeAccount: "account", Contact: "contact", RequestKey: uuid.NewString()}
	ticket, _, _, err := CreateRefundTicket(p)
	require.NoError(t, err)
	second := seedRefundFinanceOrder(t, f.user.Id, 10000, 10000, 0, 2)
	// Consume all unreserved credit from the old order, then part of the new one.
	require.NoError(t, DB.Model(&f.user).Updates(map[string]any{"quota": 6000, "used_quota": 8000}).Error)
	plan, err := SaveRefundInvoiceExport(ticket.Id, f.finance.Id)
	require.NoError(t, err)
	require.Len(t, plan.Payments, 1)
	assert.Equal(t, first.Id, plan.Payments[0].OrderID)
	assert.Equal(t, int64(6000), plan.Payments[0].RefundQuota)
	assert.Equal(t, int64(6000), plan.CashCents)
	orders, _, err := loadRefundPaymentSources(DB, f.user.Id)
	require.NoError(t, err)
	lots, err := refundCreditLotsTx(DB, f.user.Id, orders)
	require.NoError(t, err)
	assert.Equal(t, int64(4000), lots[first.Id].UsedPaid)
	assert.Equal(t, int64(4000), lots[second.Id].UsedPaid)
	available, err := adjustInvoiceOrdersForRefunds(DB, []*TopUp{second})
	require.NoError(t, err)
	require.Len(t, available, 1)
	_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{OriginalWorkflow: true, TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRefunded})
	require.NoError(t, err)
	var rows []RefundOrderAllocation
	require.NoError(t, DB.Where("refund_ticket_id = ? AND status = ?", ticket.Id, "committed").Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, first.Id, rows[0].TopUpID)
	var owner User
	require.NoError(t, DB.First(&owner, f.user.Id).Error)
	assert.Equal(t, 6000, owner.Quota)
}

func TestRefundOrderReservationFailureRollsBackApplication(t *testing.T) {
	f := newRefundFinanceFixture(t)
	seedRefundFinanceOrder(t, f.user.Id, 10000, 10000, 0, 1)
	require.NoError(t, DB.Model(&f.user).Update("quota", 10000).Error)
	injected := errors.New("reservation storage unavailable")
	const callback = "test:refund_reservation_failure"
	require.NoError(t, DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "refund_order_allocations" {
			tx.AddError(injected)
		}
	}))
	t.Cleanup(func() { require.NoError(t, DB.Callback().Create().Remove(callback)) })
	params := financeRefundParams(f.user, 6000)
	params.OriginalWorkflow = true
	_, _, _, err := CreateRefundTicket(params)
	require.ErrorIs(t, err, injected)
	var owner User
	require.NoError(t, DB.First(&owner, f.user.Id).Error)
	assert.Equal(t, 10000, owner.Quota)
	for _, table := range []any{&TicketRefund{}, &RefundOrderAllocation{}, &RefundInvoiceExport{}, &Ticket{}} {
		var count int64
		require.NoError(t, DB.Model(table).Where("user_id = ?", f.user.Id).Count(&count).Error)
		assert.Zero(t, count)
	}
}

func TestRefundOrderReservationUnreconciledRespectsConsumptionGuard(t *testing.T) {
	f := newRefundFinanceFixture(t)
	seedRefundFinanceOrder(t, f.user.Id, 10000, 10000, 0, 1)
	// The historical wallet contains unclassified credit, so no reliable order hold exists.
	require.NoError(t, DB.Model(&f.user).Update("quota", 12000).Error)
	ticket, refund, _, err := CreateRefundTicket(financeRefundParams(f.user, 6000))
	require.NoError(t, err)
	assert.Equal(t, 6000, refund.FrozenQuota)
	assert.Equal(t, -1, refund.OrderReservationVersion)
	var owner User
	require.NoError(t, DB.First(&owner, f.user.Id).Error)
	assert.Equal(t, 6000, owner.Quota)
	config, err := GetInvoiceTaxConfig(DB)
	require.NoError(t, err)
	config.RefundSettlementGuardEnabled = false
	require.NoError(t, SaveInvoiceTaxConfig(config))
	liability, err := BeginRefundLiability(f.user.Id, "unreconciled-refund")
	require.NoError(t, err)
	require.NoError(t, DecreaseUserQuota(f.user.Id, 1000, true))
	FinishRefundLiabilityRequest(liability.ID)
	config.RefundSettlementGuardEnabled = true
	require.NoError(t, SaveInvoiceTaxConfig(config))
	_, err = BeginRefundLiability(f.user.Id, "protected-refund")
	require.ErrorIs(t, err, ErrRefundConsumptionFrozen)
	config.RefundSettlementGuardEnabled = false
	require.NoError(t, SaveInvoiceTaxConfig(config))
	liability, err = BeginRefundLiability(f.user.Id, "unprotected-refund")
	require.NoError(t, err)
	FinishRefundLiabilityRequest(liability.ID)
	require.NoError(t, DB.First(&owner, f.user.Id).Error)
	assert.Equal(t, 5000, owner.Quota)
	require.NoError(t, DB.First(refund, refund.Id).Error)
	assert.Equal(t, 6000, refund.FrozenQuota)
	_, all, err := pendingRefundInvoiceOrders(DB, f.user.Id)
	require.NoError(t, err)
	assert.True(t, all)
	_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRejected})
	require.NoError(t, err)
	require.NoError(t, DB.First(&owner, f.user.Id).Error)
	assert.Equal(t, 11000, owner.Quota)
	config.RefundSettlementGuardEnabled = true
	require.NoError(t, SaveInvoiceTaxConfig(config))
	liability, err = BeginRefundLiability(f.user.Id, "released-refund")
	require.NoError(t, err)
	FinishRefundLiabilityRequest(liability.ID)
}

func TestRefundOrderReservationRejectsInvalidPaymentBasis(t *testing.T) {
	f := newRefundFinanceFixture(t)
	seedRefundFinanceOrder(t, f.user.Id, 10000, 10000, 0, 1)
	require.NoError(t, DB.Model(&f.user).Update("quota", 10000).Error)
	params := financeRefundParams(f.user, 6000)
	params.OriginalWorkflow = true
	ticket, _, _, err := CreateRefundTicket(params)
	require.NoError(t, err)
	require.NoError(t, DB.Model(&RefundOrderAllocation{}).Where("refund_ticket_id = ?", ticket.Id).Update("original_quota", 0).Error)
	_, err = SaveRefundInvoiceExport(ticket.Id, f.finance.Id)
	require.ErrorIs(t, err, ErrRefundFinanceReview)
	_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{OriginalWorkflow: true, TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRefunded, QuotaMode: RefundQuotaModeSubtract, ActualRefundQuota: 5000})
	require.ErrorIs(t, err, ErrRefundFinanceReview)
	var refund TicketRefund
	require.NoError(t, DB.Where("ticket_id = ?", ticket.Id).First(&refund).Error)
	assert.Equal(t, RefundStatusPending, refund.RefundStatus)
	assert.Equal(t, 6000, refund.FrozenQuota)
}

func TestRefundOrderReservationConfirmationAndRelease(t *testing.T) {
	for _, original := range []bool{false, true} {
		t.Run(map[bool]string{false: "confirmation", true: "original"}[original], func(t *testing.T) {
			f := newRefundFinanceFixture(t)
			first := seedRefundFinanceOrder(t, f.user.Id, 10000, 10000, 0, 1)
			require.NoError(t, DB.Model(&f.user).Update("quota", 10000).Error)
			params := financeRefundParams(f.user, 6000)
			params.OriginalWorkflow = original
			ticket, refund, _, err := CreateRefundTicket(params)
			require.NoError(t, err)
			_, replay, _, err := CreateRefundTicket(params)
			require.NoError(t, err)
			assert.True(t, replay.CreationReplayed)
			seedRefundFinanceOrder(t, f.user.Id, 10000, 10000, 0, 2)
			require.NoError(t, DB.Model(&f.user).Updates(map[string]any{"quota": 6000, "used_quota": 8000}).Error)
			liability, err := BeginRefundLiability(f.user.Id, "reservation-usage")
			require.NoError(t, err)
			if !original {
				quote, err := QuoteRefundFinance(f.user.Id, 6000, ticket.Id)
				require.NoError(t, err)
				assert.Empty(t, quote.QuoteToken)
				FinishRefundLiabilityRequest(liability.ID)
				quote, err = QuoteRefundFinance(f.user.Id, 6000, ticket.Id)
				require.NoError(t, err)
				require.Len(t, quote.Allocations, 1)
				assert.Equal(t, first.Id, quote.Allocations[0].TopUpID)
				refund, err = ConfirmRefundFinance(f.user.Id, ticket.Id, 6000, quote.QuoteToken)
				require.NoError(t, err)
				assert.Equal(t, 6000, refund.FrozenQuota)
			} else {
				_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{OriginalWorkflow: true, TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRefunded})
				require.ErrorIs(t, err, ErrRefundSettlementUnconfirmed)
				FinishRefundLiabilityRequest(liability.ID)
			}
			_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{OriginalWorkflow: original, TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRejected})
			require.NoError(t, err)
			var owner User
			require.NoError(t, DB.First(&owner, f.user.Id).Error)
			assert.Equal(t, 12000, owner.Quota)
			var held int64
			require.NoError(t, DB.Model(&RefundOrderAllocation{}).Where("refund_ticket_id = ? AND status IN ?", ticket.Id, []string{"held", "reserved"}).Count(&held).Error)
			assert.Zero(t, held)
			_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{OriginalWorkflow: original, TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRejected})
			require.ErrorIs(t, err, ErrTicketRefundNotPending)
		})
	}
}
